// Copyright 2025 The Grove Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package podclique

import (
	"context"
	"fmt"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	ctrlutils "github.com/ai-dynamo/grove/operator/internal/controller/utils"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// reconcileSpec performs the main reconciliation logic for PodClique spec changes
func (r *Reconciler) reconcileSpec(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique) ctrlcommon.ReconcileStepResult {
	log := logger.WithValues("operation", "specReconcile")
	reconcileStepFns := []ctrlcommon.ReconcileStepFn[grovecorev1beta1.PodClique]{
		r.ensureFinalizer,
		r.processUpdate,
		r.syncPCLQResources,
		r.updateObservedGeneration,
	}

	for _, fn := range reconcileStepFns {
		if stepResult := fn(ctx, log, pclq); ctrlcommon.ShortCircuitReconcileFlow(stepResult) {
			return r.recordIncompleteReconcile(ctx, logger, pclq, &stepResult)
		}
	}
	// Clear errors from earlier attempts after all spec reconciliation steps succeed.
	if len(pclq.Status.LastErrors) > 0 {
		if err := r.reconcileStatusRecorder.RecordErrors(ctx, pclq, nil); err != nil {
			return ctrlcommon.ReconcileWithErrors("error clearing last errors", err)
		}
	}
	log.V(1).Info("Finished spec reconciliation flow", "PodClique", client.ObjectKeyFromObject(pclq))
	return ctrlcommon.ContinueReconcile()
}

// ensureFinalizer adds the PodClique finalizer if it's not already present
func (r *Reconciler) ensureFinalizer(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique) ctrlcommon.ReconcileStepResult {
	if !controllerutil.ContainsFinalizer(pclq, apiconstants.FinalizerPodClique) {
		logger.Info("Adding finalizer", "PodClique", client.ObjectKeyFromObject(pclq), "finalizerName", apiconstants.FinalizerPodClique)
		if err := ctrlutils.AddAndPatchFinalizer(ctx, r.client, pclq, apiconstants.FinalizerPodClique); err != nil {
			return ctrlcommon.ReconcileWithErrors("error adding finalizer", err)
		}
	}
	return ctrlcommon.ContinueReconcile()
}

// processUpdate handles update logic for PodClique when the owner PodCliqueSet has changes
func (r *Reconciler) processUpdate(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique) ctrlcommon.ReconcileStepResult {
	pclqObjectKey := client.ObjectKeyFromObject(pclq)
	pcs, err := componentutils.GetPodCliqueSet(ctx, r.client, pclq.ObjectMeta)
	if err != nil {
		return ctrlcommon.ReconcileWithErrors(fmt.Sprintf("could not get owner PodCliqueSet for PodClique: %v", pclqObjectKey), err)
	}

	// The owner writes the generation and pod template hash labels together. Until it writes the current
	// generation, the PodClique has no new update target, so starting one would converge to a stale hash.
	if !componentutils.HasPCLQMaterializedCurrentGeneration(pcs, pclq) {
		return ctrlcommon.ContinueReconcile()
	}

	// Handle OnDelete strategy first
	if !componentutils.IsRollingUpdateStrategy(pcs) {
		if shouldResetOrTriggerUpdate(pcs, pclq) {
			if err = r.initOrResetUpdate(ctx, pcs, pclq); err != nil {
				return ctrlcommon.ReconcileWithErrors("could not initialize update for OnDelete", err)
			}
		}
		return ctrlcommon.ContinueReconcile()
	}

	if pcs.Status.CurrentGenerationHash == nil {
		return ctrlcommon.ContinueReconcile()
	}
	shouldEvaluatePCLQForUpdates, err := shouldCheckPendingUpdatesForPCLQ(logger, pcs, pclq)
	if err != nil {
		return ctrlcommon.ReconcileWithErrors("error checking if PodClique should be evaluated for pending updates", err)
	}
	if !shouldEvaluatePCLQForUpdates {
		return ctrlcommon.ContinueReconcile()
	}

	if shouldResetOrTriggerUpdate(pcs, pclq) {
		logger.Info("PodCliqueSet has a new generation hash. Initializing or resetting update for PodClique", "PodCliqueSetGenerationHash", *pcs.Status.CurrentGenerationHash, "CurrentPodCliqueSetGenerationHash", pclq.Status.CurrentPodCliqueSetGenerationHash, "isPCLQRollingUpdateInProgress", componentutils.IsPCLQRollingUpdateInProgress(pclq), "isLastPCLQUpdateCompleted", componentutils.IsLastPCLQUpdateCompleted(pclq))
		if err = r.initOrResetUpdate(ctx, pcs, pclq); err != nil {
			return ctrlcommon.ReconcileWithErrors("could not initialize RollingRecreate update", err)
		}
		return ctrlcommon.ReconcileAfter(
			constants.InformerCacheSyncRetryInterval,
			fmt.Sprintf("waiting for PodClique update progress to become visible in the informer cache: %v", pclqObjectKey),
		)
	}

	return ctrlcommon.ContinueReconcile()
}

// shouldCheckPendingUpdatesForPCLQ determines if this PodClique should be evaluated for updates based on its owner, and the currently updating PodCliqueSet replica index
func shouldCheckPendingUpdatesForPCLQ(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) (bool, error) {
	// PCSG-owned PodCliques are updated by the PCSG controller, which replaces
	// their resources instead of updating their Pods individually.
	if !componentutils.IsStandalonePCLQ(pclq) {
		return false, nil
	}

	// If the PCS is not actively rolling, evaluate standalone PCLQs against
	// their own persisted generation state. This lets status recover when PCLQ
	// UpdateProgress was missed or cleared.
	if pcs.Status.UpdateProgress == nil || pcs.Status.UpdateProgress.UpdateEndedAt != nil {
		return true, nil
	}
	if len(pcs.Status.UpdateProgress.CurrentlyUpdating) == 0 {
		logger.V(1).Info("PodCliqueSet update is active but no replica is currently selected for update. Skipping processing update for this PodClique")
		return false, nil
	}

	pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pclq.ObjectMeta)
	if err != nil {
		return false, fmt.Errorf("could not determine PodCliqueSet replica index for PodClique %v: %w", client.ObjectKeyFromObject(pclq), err)
	}
	if !componentutils.IsPCSReplicaSelectedForUpdate(pcs, pcsReplicaIndex) {
		logger.V(1).Info("PodCliqueSet is under update. Skipping update processing for a PodClique outside the selected replica set", "pcsIndexForPCLQ", pcsReplicaIndex)
		return false, nil
	}

	return true, nil
}

// shouldResetOrTriggerUpdate determines if an update should be started or reset based on generation hash comparison
func shouldResetOrTriggerUpdate(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) bool {
	// Wait for the first reconciliation of the PodCliqueSet
	if pcs.Status.CurrentGenerationHash == nil {
		return false
	}

	// A PodClique with neither an update history nor a recorded generation hash is being bootstrapped,
	// not updated. Its pods are created directly at the current template, so no update is triggered. The
	// status path records the current hashes once those pods exist. Requiring both to be nil avoids
	// swallowing a real in-flight or stale update, which the checks below still evaluate.
	if pclq.Status.UpdateProgress == nil && pclq.Status.CurrentPodCliqueSetGenerationHash == nil {
		return false
	}

	// PCLQ has no update history and its generation hash is already current.
	// This happens for PCLQs scaled out after a rolling update: they are created
	// from the already-updated template, so no rolling update pass is needed.
	if pclq.Status.UpdateProgress == nil &&
		pclq.Status.CurrentPodCliqueSetGenerationHash != nil &&
		*pclq.Status.CurrentPodCliqueSetGenerationHash == *pcs.Status.CurrentGenerationHash {
		return false
	}

	// PCLQ has never been updated yet and PCS has a new generation hash.
	firstEverUpdateRequired := pclq.Status.UpdateProgress == nil && pclq.Status.CurrentPodCliqueSetGenerationHash != nil && *pcs.Status.CurrentGenerationHash != *pclq.Status.CurrentPodCliqueSetGenerationHash
	if firstEverUpdateRequired {
		return true
	}

	// PCLQ is undergoing an update for a different PCS generation hash or pod template hash.
	// Irrespective of whether the pod template hash has changed or not, an update for another generation is stale and
	// needs to be reset in order to set the correct updateProgress.PodCliqueSetGenerationHash. The owner can also
	// carry a different hash forward within a generation, for example when an update is rolled back before it
	// replaced the Pods, so an update that targets another hash is stale too.
	targetsCurrentRevision := pclq.Status.UpdateProgress != nil &&
		pclq.Status.UpdateProgress.PodCliqueSetGenerationHash == *pcs.Status.CurrentGenerationHash &&
		updateTargetsCurrentPodTemplateHash(pcs, pclq) &&
		updateTargetsCurrentRevision(pclq)
	inProgressPCLQUpdateNotStale := componentutils.IsPCLQRollingUpdateInProgress(pclq) && targetsCurrentRevision
	// PCLQ had an update in the past but that was for an older PCS generation hash.
	lastCompletedUpdateIsNotStale := componentutils.IsLastPCLQUpdateCompleted(pclq) && targetsCurrentRevision
	if inProgressPCLQUpdateNotStale || lastCompletedUpdateIsNotStale {
		return false
	}

	return true
}

// updateTargetsCurrentRevision reports whether the PodClique's accepted UpdateRevision matches its revision label.
// An unset UpdateRevision (legacy adoption) or unset label does not restart an update; status reconciliation adopts
// the revision instead.
func updateTargetsCurrentRevision(pclq *grovecorev1beta1.PodClique) bool {
	labelRevision := pclq.Labels[apicommon.LabelPodCliqueSetRevision]
	return labelRevision == "" || pclq.Status.UpdateRevision == "" || pclq.Status.UpdateRevision == labelRevision
}

// updateTargetsCurrentPodTemplateHash reports whether the PodClique's update targets the pod template hash of the
// current generation. A hash that cannot be determined does not make the update stale.
func updateTargetsCurrentPodTemplateHash(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) bool {
	targetPodTemplateHash, err := componentutils.GetPCLQTargetPodTemplateHash(pcs, pclq)
	return err != nil || targetPodTemplateHash == "" || pclq.Status.UpdateProgress.PodTemplateHash == targetPodTemplateHash
}

// initOrResetUpdate initializes or resets the update progress status for the PodClique
func (r *Reconciler) initOrResetUpdate(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) error {
	podTemplateHash, err := componentutils.GetPCLQTargetPodTemplateHash(pcs, pclq)
	if err != nil {
		return fmt.Errorf("could not update PodClique %s status with update progress: %w", client.ObjectKeyFromObject(pclq), err)
	}
	// reset and start the update
	patch := client.MergeFrom(pclq.DeepCopy())
	pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{
		UpdateStartedAt:            metav1.Now(),
		PodCliqueSetGenerationHash: *pcs.Status.CurrentGenerationHash,
		PodTemplateHash:            podTemplateHash,
	}
	if labelRevision := pclq.Labels[apicommon.LabelPodCliqueSetRevision]; labelRevision != "" {
		pclq.Status.UpdateRevision = labelRevision
	}
	// OnDelete strategy sets UpdateEndedAt too, since we do not know when all the pods will manually be deleted, and gang termination is disabled when an update is in progress
	if !componentutils.IsRollingUpdateStrategy(pcs) {
		pclq.Status.UpdateProgress.UpdateEndedAt = ptr.To(metav1.Now())
	}
	// reset the updated replicas count to 0 so that the update can start afresh.
	pclq.Status.UpdatedReplicas = 0
	if err = r.client.Status().Patch(ctx, pclq, patch); err != nil {
		return fmt.Errorf("failed to update PodClique %s status with update progress: %w", client.ObjectKeyFromObject(pclq), err)
	}
	return nil
}

// syncPCLQResources synchronizes all managed resources for the PodClique using registered operators
func (r *Reconciler) syncPCLQResources(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique) ctrlcommon.ReconcileStepResult {
	state := &component.EmptyState{}
	for _, kind := range getOrderedKindsForSync() {
		operator, err := r.operatorRegistry.GetOperator(kind)
		if err != nil {
			return ctrlcommon.ReconcileWithErrors(fmt.Sprintf("error getting operator for kind: %s", kind), err)
		}
		logger.V(1).Info("Syncing PodClique resources", "kind", kind)
		if _, err = operator.Sync(ctx, logger, pclq, state); err != nil {
			if requeueAfter, shouldRequeue := groveerr.GetRequeueAfter(err); shouldRequeue {
				logger.V(1).Info("Retrying sync due to component", "kind", kind, "requeueAfter", requeueAfter, "message", err.Error())
				return ctrlcommon.ReconcileAfter(requeueAfter, err.Error())
			}
			if groveerr.IsContinueReconcileAndRequeue(err) {
				logger.V(1).Info("Retrying sync due to component", "kind", kind, "requeueAfter", constants.ComponentSyncRetryInterval, "message", err.Error())
				return ctrlcommon.ReconcileAfter(constants.ComponentSyncRetryInterval, err.Error())
			}
			logger.Error(err, "failed to sync PodClique resources", "kind", kind)
			return ctrlcommon.ReconcileWithErrors("error syncing managed resources", fmt.Errorf("failed to sync %s: %w", kind, err))
		}
	}
	return ctrlcommon.ContinueReconcile()
}

// updateObservedGeneration updates the PodClique status to reflect the current generation being processed
func (r *Reconciler) updateObservedGeneration(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique) ctrlcommon.ReconcileStepResult {
	if pclq.Status.ObservedGeneration != nil && *pclq.Status.ObservedGeneration == pclq.Generation {
		return ctrlcommon.ContinueReconcile()
	}

	original := pclq.DeepCopy()
	pclq.Status.ObservedGeneration = &pclq.Generation
	if err := r.client.Status().Patch(ctx, pclq, client.MergeFrom(original)); err != nil {
		logger.Error(err, "failed to patch status.ObservedGeneration")
		return ctrlcommon.ReconcileWithErrors("error updating observed generation", err)
	}
	logger.V(1).Info("patched status.ObservedGeneration", "ObservedGeneration", pclq.Generation)
	return ctrlcommon.ContinueReconcile()
}

// recordIncompleteReconcile records errors from failed reconciliation steps in the PodClique status
func (r *Reconciler) recordIncompleteReconcile(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique, errResult *ctrlcommon.ReconcileStepResult) ctrlcommon.ReconcileStepResult {
	if err := r.reconcileStatusRecorder.RecordErrors(ctx, pclq, errResult); err != nil {
		logger.Error(err, "failed to record incomplete reconcile operation")
		// combine all errors
		allErrs := append(errResult.GetErrors(), err)
		return ctrlcommon.ReconcileWithErrors("error recording incomplete reconciliation", allErrs...)
	}
	return *errResult
}

// getOrderedKindsForSync returns the ordered list of resource kinds to synchronize for PodClique.
// ResourceClaims are synced before Pods so that DRA claims exist before pods reference them.
func getOrderedKindsForSync() []component.Kind {
	return []component.Kind{
		component.KindResourceClaim,
		component.KindPod,
	}
}
