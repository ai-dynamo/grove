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

package podcliqueset

import (
	"context"
	"fmt"
	"slices"
	"time"

	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	ctrlutils "github.com/ai-dynamo/grove/operator/internal/controller/utils"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/utils"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	errCodePCSReplicaResourceObserverMissing grovecorev1beta1.ErrorCode = "ERR_PCS_REPLICA_RESOURCE_OBSERVER_MISSING"
	errCodeObservePCSReplicaResources        grovecorev1beta1.ErrorCode = "ERR_OBSERVE_PCS_REPLICA_RESOURCES"
)

// reconcileSpec performs the main reconciliation logic for PodCliqueSet spec changes
func (r *Reconciler) reconcileSpec(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, state *pcssync.State) ctrlcommon.ReconcileStepResult {
	rLog := logger.WithValues("operation", "spec-reconcile")
	syncResources := func(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
		return r.syncPodCliqueSetResources(ctx, logger, pcs, state)
	}
	reconcileStepFns := []ctrlcommon.ReconcileStepFn[grovecorev1beta1.PodCliqueSet]{
		r.ensureFinalizer,
		syncResources,
		r.updateObservedGeneration,
	}

	for _, fn := range reconcileStepFns {
		if stepResult := fn(ctx, rLog, pcs); ctrlcommon.ShortCircuitReconcileFlow(stepResult) {
			return r.recordIncompleteReconcile(ctx, logger, pcs, &stepResult)
		}
	}
	// Clear errors from earlier attempts after all spec reconciliation steps succeed.
	if len(pcs.Status.LastErrors) > 0 {
		if err := r.reconcileStatusRecorder.RecordErrors(ctx, pcs, nil); err != nil {
			return ctrlcommon.ReconcileWithErrors("error clearing last errors", err)
		}
	}
	logger.V(1).Info("Finished spec reconciliation flow", "PodCliqueSet", client.ObjectKeyFromObject(pcs))
	return ctrlcommon.ContinueReconcile()
}

// ensureFinalizer adds the PodCliqueSet finalizer if not already present.
func (r *Reconciler) ensureFinalizer(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
	if !controllerutil.ContainsFinalizer(pcs, apiconstants.FinalizerPodCliqueSet) {
		logger.Info("Adding finalizer", "finalizerName", apiconstants.FinalizerPodCliqueSet)
		if err := ctrlutils.AddAndPatchFinalizer(ctx, r.client, pcs, apiconstants.FinalizerPodCliqueSet); err != nil {
			return ctrlcommon.ReconcileWithErrors("error adding finalizer", fmt.Errorf("failed to add finalizer: %s to PodCliqueSet: %v: %w", apiconstants.FinalizerPodCliqueSet, client.ObjectKeyFromObject(pcs), err))
		}
	}
	return ctrlcommon.ContinueReconcile()
}

// syncPodCliqueSetResources synchronizes managed resources in dependency-ordered
// groups, with concurrent execution within each group. Post-sync observation
// confirms cleanup before a soft component requeue is honored.
func (r *Reconciler) syncPodCliqueSetResources(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, state *pcssync.State) ctrlcommon.ReconcileStepResult {
	var requeueAfter *time.Duration
	for groupIdx, group := range getKindSyncGroups() {
		componentSyncResults, err := r.syncKindGroup(ctx, logger, pcs, state, group, groupIdx)
		if err != nil {
			return ctrlcommon.ReconcileWithErrors("error syncing managed resources", err)
		}
		for _, syncResult := range componentSyncResults {
			if syncResult.StopAndRequeue {
				return ctrlcommon.ReconcileAfter(*syncResult.RequeueAfter, "waiting for PCS component synchronization")
			}
			if delay := syncResult.RequeueAfter; delay != nil {
				if requeueAfter == nil || *delay < *requeueAfter {
					requeueAfter = delay
				}
			}
		}
	}

	// Use one confirmed set for scaling and replacement cleanup. A soft retry
	// must not prevent independently drained PCS replica indices from progressing.
	cleanedUpReplicaIndices, err := r.getCleanedUpPCSReplicaIndices(ctx, pcs, state.ScaleInReplicaIndices)
	if err != nil {
		return ctrlcommon.ReconcileWithErrors("error observing PCS replica cleanup", err)
	}

	originalPCS := pcs.DeepCopy()
	completedScaleInReplicaIndices := removeCompletedScaleInPCSReplicaIndices(logger, pcs, cleanedUpReplicaIndices)
	recordReplacementCleanupWork(logger, pcs, cleanedUpReplicaIndices)

	cleanupStatusChanged, err := r.commitPCSCleanupStatus(ctx, logger, pcs, originalPCS, completedScaleInReplicaIndices)
	if err != nil {
		return ctrlcommon.ReconcileWithErrors("error persisting PodCliqueSet cleanup status", err)
	}
	if cleanupStatusChanged {
		return ctrlcommon.ReconcileAfter(constants.InformerCacheSyncRetryInterval, fmt.Sprintf("waiting for updated cleanup progress to become visible in the informer cache for PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	// Parent resources may disappear before their descendants. Retry observation
	// even when no remaining parent can trigger a PCS reconciliation.
	// Resource synchronization has already run, including creation at other indices.
	cleanupPending := cleanedUpReplicaIndices.Len() < len(state.ScaleInReplicaIndices)
	if cleanupPending {
		cleanupRetryAfter := constants.ComponentSyncRetryInterval
		if requeueAfter != nil {
			cleanupRetryAfter = min(cleanupRetryAfter, *requeueAfter)
		}
		return ctrlcommon.ReconcileAfter(
			cleanupRetryAfter,
			"waiting for PCS replica resource cleanup",
		)
	}
	if requeueAfter != nil {
		return ctrlcommon.ReconcileAfter(*requeueAfter, "waiting for PCS component synchronization")
	}
	return ctrlcommon.ContinueReconcile()
}

// getCleanedUpPCSReplicaIndices returns requested PCS replica indices with no
// remaining resources across the PCS, PCSG, and PCLQ component observers.
// Ordinary scale-in and recreation cleanup use the same observation contract.
// Missing observers and observation errors return no confirmed indices.
// Neither the PCS nor the supplied indices are modified.
func (r *Reconciler) getCleanedUpPCSReplicaIndices(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndices []int) (sets.Set[int32], error) {
	confirmedPCSReplicaIndices := sets.New[int32]()
	if len(pcsReplicaIndices) == 0 {
		return confirmedPCSReplicaIndices, nil
	}

	pcsReplicaResourceObservers := r.getPCSReplicaResourceObservers()
	remainingPCSReplicaIndices := sets.New[int]()
	for _, pcsReplicaResourceObserver := range pcsReplicaResourceObservers {
		if pcsReplicaResourceObserver == nil {
			return nil, groveerr.New(
				errCodePCSReplicaResourceObserverMissing,
				component.OperationObservePCSReplicaResources,
				fmt.Sprintf(
					"required PCS replica resource observer is missing for PodCliqueSet %v", client.ObjectKeyFromObject(pcs),
				),
			)
		}

		pcsReplicaIndicesWithRemainingResources, err := pcsReplicaResourceObserver.ReplicaIndicesWithRemainingResources(ctx, pcs, pcsReplicaIndices)
		if err != nil {
			return nil, groveerr.WrapError(
				err,
				errCodeObservePCSReplicaResources,
				component.OperationObservePCSReplicaResources,
				fmt.Sprintf(
					"failed to observe PCS replica resources for PodCliqueSet %v", client.ObjectKeyFromObject(pcs),
				),
			)
		}
		remainingPCSReplicaIndices.Insert(pcsReplicaIndicesWithRemainingResources...)
	}

	for _, pcsReplicaIndex := range pcsReplicaIndices {
		if !remainingPCSReplicaIndices.Has(pcsReplicaIndex) {
			confirmedPCSReplicaIndices.Insert(int32(pcsReplicaIndex))
		}
	}
	return confirmedPCSReplicaIndices, nil
}

// getPCSReplicaResourceObservers returns the required PCS replica resource
// observers in parent-to-descendant order. Every observer receives the same
// cleanup candidates. Missing dependencies remain in the slice so the caller
// fails closed instead of silently omitting an observation scope.
func (r *Reconciler) getPCSReplicaResourceObservers() []component.PCSReplicaResourceObserver {
	return []component.PCSReplicaResourceObserver{
		r.operatorRegistry,
		r.pcsgResourceObserver,
		r.pclqResourceObserver,
	}
}

// removeCompletedScaleInPCSReplicaIndices removes replica indices whose resources have been cleaned up from the
// in-memory scaling progress and returns the completed indices in ascending order. It does not persist status or
// emit events. The caller persists the mutated PodCliqueSet once for all post-sync cleanup.
func removeCompletedScaleInPCSReplicaIndices(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, cleanedUpReplicaIndices sets.Set[int32]) []int32 {
	if pcs.Status.ScalingProgress == nil || len(pcs.Status.ScalingProgress.ScaleInReplicaIndices) == 0 {
		return nil
	}

	currentScaleInPCSReplicaIndices := sets.New(pcs.Status.ScalingProgress.ScaleInReplicaIndices...)
	completedPCSReplicaIndices := currentScaleInPCSReplicaIndices.Intersection(cleanedUpReplicaIndices)
	if completedPCSReplicaIndices.Len() == 0 {
		return nil
	}

	updatedProgress := pcs.Status.ScalingProgress.DeepCopy()
	updatedProgress.ScaleInReplicaIndices = sets.List(currentScaleInPCSReplicaIndices.Difference(completedPCSReplicaIndices))
	if len(updatedProgress.ScaleOutReplicaIndices) == 0 && len(updatedProgress.ScaleInReplicaIndices) == 0 {
		updatedProgress = nil
	}
	pcs.Status.ScalingProgress = updatedProgress

	completed := sets.List(completedPCSReplicaIndices)
	logger.Info("Removed completed scale-in replica indices from scaling progress", "completedPCSReplicaIndices", completed)
	return completed
}

// recordReplacementCleanupWork advances in-memory replacement cleanup from observation-confirmed indices.
// It clears confirmed retired sources, records source cleanup, and removes canceled entries only
// after all their cleanup obligations are satisfied. It never stamps UpdateEndedAt or persists status.
// The caller persists all post-sync cleanup mutations together.
func recordReplacementCleanupWork(
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	cleanedUpReplicaIndices sets.Set[int32]) {
	if pcs.Status.UpdateProgress == nil || len(pcs.Status.UpdateProgress.CurrentlyUpdating) == 0 {
		return
	}

	var removedCanceledReplicaIndices []int32
	currentlyUpdating := pcs.Status.UpdateProgress.CurrentlyUpdating
	for i := range currentlyUpdating {
		replicaProgress := &currentlyUpdating[i]
		if replicaProgress.Replacement == nil || replicaProgress.UpdateEndedAt != nil {
			continue
		}

		canceledCleanupComplete := recordPCSReplicaReplacementCleanup(logger, replicaProgress, cleanedUpReplicaIndices)
		if canceledCleanupComplete {
			removedCanceledReplicaIndices = append(removedCanceledReplicaIndices, replicaProgress.ReplicaIndex)
		}
	}

	if len(removedCanceledReplicaIndices) > 0 {
		removedCanceledReplicaIndexSet := sets.New(removedCanceledReplicaIndices...)
		pcs.Status.UpdateProgress.CurrentlyUpdating = slices.DeleteFunc(currentlyUpdating, func(replicaProgress grovecorev1beta1.PodCliqueSetReplicaUpdateProgress) bool {
			return replicaProgress.Replacement != nil && replicaProgress.Replacement.CanceledAt != nil && removedCanceledReplicaIndexSet.Has(replicaProgress.ReplicaIndex)
		})
	}

	if len(removedCanceledReplicaIndices) > 0 {
		logger.Info("Removed canceled replacements after resource cleanup", "sourcePCSReplicaIndices", removedCanceledReplicaIndices)
	}
}

// recordPCSReplicaReplacementCleanup updates one unfinished replacement from observation-confirmed cleanup.
// It returns whether the canceled entry can be removed. The caller excludes completed entries and entries
// without replacement progress. Recording a new source-cleanup confirmation is logged immediately.
func recordPCSReplicaReplacementCleanup(
	logger logr.Logger,
	replicaProgress *grovecorev1beta1.PodCliqueSetReplicaUpdateProgress,
	cleanedUpReplicaIndices sets.Set[int32]) (canceledCleanupComplete bool) {
	replacement := replicaProgress.Replacement
	replacement.RetiredSourceReplicaIndices = slices.DeleteFunc(
		replacement.RetiredSourceReplicaIndices,
		func(pcsReplicaIndex int32) bool {
			return cleanedUpReplicaIndices.Has(pcsReplicaIndex)
		},
	)

	sourcePCSReplicaIndex := replicaProgress.ReplicaIndex
	if replacement.CanceledAt != nil {
		// Cancellation may follow source cleanup and partial target creation. Preserve any existing
		// barrier, but do not record a new creation barrier while draining canceled resources.
		canceledCleanupComplete = len(replacement.RetiredSourceReplicaIndices) == 0 &&
			cleanedUpReplicaIndices.Has(sourcePCSReplicaIndex) &&
			cleanedUpReplicaIndices.Has(replacement.TargetReplicaIndex)
		return canceledCleanupComplete
	}

	// Record source cleanup only after absence observation, and preserve an existing timestamp.
	// Repeated confirmation while the target is still converging must not cause another status write.
	if replacement.SourceCleanupCompletedAt != nil ||
		!cleanedUpReplicaIndices.Has(sourcePCSReplicaIndex) {
		return false
	}

	cleanupCompletedAt := metav1.Now()
	replacement.SourceCleanupCompletedAt = &cleanupCompletedAt
	logger.Info("Recorded replacement source cleanup completion", "sourcePCSReplicaIndex", sourcePCSReplicaIndex)
	return false
}

// commitPCSCleanupStatus persists post-sync cleanup mutations in a single optimistic-lock status patch.
// Actual differences from originalPCS determine which expectations are recorded. completedScaleInReplicaIndices
// is used only for scale-in completion events. Expectations are forgotten if the patch fails.
// It returns whether anything was persisted.
func (r *Reconciler) commitPCSCleanupStatus(
	ctx context.Context,
	logger logr.Logger,
	pcs, originalPCS *grovecorev1beta1.PodCliqueSet,
	completedScaleInReplicaIndices []int32) (bool, error) {
	scalingProgressChanged := !apiequality.Semantic.DeepEqual(originalPCS.Status.ScalingProgress, pcs.Status.ScalingProgress)
	updateProgressChanged := !apiequality.Semantic.DeepEqual(originalPCS.Status.UpdateProgress, pcs.Status.UpdateProgress)
	if !scalingProgressChanged && !updateProgressChanged {
		return false, nil
	}

	if scalingProgressChanged {
		r.scalingProgressExpectations.Record(pcs.ObjectMeta, pcs.Status.ScalingProgress)
	}
	if updateProgressChanged {
		r.currentlyUpdatingExpectations.Record(pcs.ObjectMeta, pcs.Status.UpdateProgress.CurrentlyUpdating)
	}

	patch := client.MergeFromWithOptions(originalPCS, client.MergeFromWithOptimisticLock{})
	if err := r.client.Status().Patch(ctx, pcs, patch); err != nil {
		if scalingProgressChanged {
			r.scalingProgressExpectations.Forget(pcs.ObjectMeta)
		}
		if updateProgressChanged {
			r.currentlyUpdatingExpectations.Forget(pcs.ObjectMeta)
		}
		return false, fmt.Errorf("failed to persist cleanup status for PodCliqueSet %v: %w", client.ObjectKeyFromObject(pcs), err)
	}

	for _, pcsReplicaIndex := range completedScaleInReplicaIndices {
		r.eventRecorder.Eventf(
			pcs,
			corev1.EventTypeNormal,
			constants.ReasonPodCliqueSetReplicaScaleInCompleted,
			"PCS replica index %d completed scale-in",
			pcsReplicaIndex,
		)
	}
	logger.Info("Persisted PodCliqueSet post-sync cleanup status")
	return true, nil
}

// syncKindGroup executes registered components concurrently and waits for every
// task. Results follow group order. Any failure discards the group's results.
func (r *Reconciler) syncKindGroup(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	state *pcssync.State,
	group []component.Kind,
	groupIndex int,
) ([]pcssync.Result, error) {
	tasks := make([]utils.Task, 0, len(group))
	componentSyncResults := make([]pcssync.Result, 0, len(group))
	for _, kind := range group {
		operator, err := r.operatorRegistry.GetOperator(kind)
		if err != nil {
			logger.V(1).Info("Skipping unregistered operator", "kind", kind)
			continue
		}
		resultIndex := len(componentSyncResults)
		componentSyncResults = append(componentSyncResults, pcssync.Result{})
		tasks = append(tasks, utils.Task{
			Name: fmt.Sprintf("SyncKind-%s", kind),
			Fn: func(ctx context.Context) error {
				var err error
				componentSyncResults[resultIndex], err = syncPCSComponent(ctx, logger, pcs, state, kind, groupIndex, operator)
				return err
			},
		})
	}
	if len(tasks) == 0 {
		return nil, nil
	}

	// Each task owns one slot. The result slice is not resized during execution.
	if runResult := utils.RunConcurrentlyAndWait(ctx, logger, tasks); runResult.HasErrors() {
		return nil, runResult.GetAggregatedError()
	}
	return componentSyncResults, nil
}

// syncPCSComponent synchronizes one component and validates its retry controls.
// A failed synchronization or invalid control result returns no usable result.
func syncPCSComponent(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	state *pcssync.State,
	kind component.Kind,
	groupIndex int,
	operator component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result],
) (pcssync.Result, error) {
	logger.V(1).Info("Syncing PodCliqueSet resource", "kind", kind, "group", groupIndex)
	result, err := operator.Sync(ctx, logger, pcs, state)
	if err != nil {
		return pcssync.Result{}, err
	}
	if result.StopAndRequeue && result.RequeueAfter == nil {
		return pcssync.Result{}, fmt.Errorf("component %s requested StopAndRequeue without RequeueAfter", kind)
	}
	if result.RequeueAfter != nil && *result.RequeueAfter <= 0 {
		return pcssync.Result{}, fmt.Errorf("component %s requested a non-positive RequeueAfter", kind)
	}
	return result, nil
}

// updateObservedGeneration updates the status to reflect the current observed generation.
func (r *Reconciler) updateObservedGeneration(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet) ctrlcommon.ReconcileStepResult {
	if pcs.Status.ObservedGeneration != nil && *pcs.Status.ObservedGeneration == pcs.Generation {
		return ctrlcommon.ContinueReconcile()
	}

	original := pcs.DeepCopy()
	pcs.Status.ObservedGeneration = &pcs.Generation
	if err := r.client.Status().Patch(ctx, pcs, client.MergeFrom(original)); err != nil {
		logger.Error(err, "failed to patch status.ObservedGeneration")
		return ctrlcommon.ReconcileWithErrors("error updating observed generation", err)
	}
	logger.V(1).Info("patched status.ObservedGeneration", "ObservedGeneration", pcs.Generation)
	return ctrlcommon.ContinueReconcile()
}

// recordIncompleteReconcile records errors that occurred during reconciliation.
func (r *Reconciler) recordIncompleteReconcile(ctx context.Context, logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, errResult *ctrlcommon.ReconcileStepResult) ctrlcommon.ReconcileStepResult {
	if err := r.reconcileStatusRecorder.RecordErrors(ctx, pcs, errResult); err != nil {
		logger.Error(err, "failed to record incomplete reconcile operation")
		// combine all errors
		allErrs := append(errResult.GetErrors(), err)
		return ctrlcommon.ReconcileWithErrors("error recording incomplete reconciliation", allErrs...)
	}
	return *errResult
}

// getKindSyncGroups returns the component kinds grouped by dependency. Kinds within the
// same group have no dependencies on one another and can be sync'd concurrently; groups
// are processed in order to respect cross-group dependencies.
func getKindSyncGroups() [][]component.Kind {
	return [][]component.Kind{
		// G0: ControllerRevision runs first so the revision storing spec.template exists in the informer cache
		// and its history is populated in sync.State before PodCliqueSetReplica plans updates or downstream
		// components resolve pod template hashes.
		{
			component.KindControllerRevision,
		},
		// G1: PodCliqueSetReplica runs alone and before replica-scoped resources. It is the only component that
		// writes the PodCliqueSet status back into the shared object mid-reconcile. Status().Patch decodes the
		// server response into the same PodCliqueSet the other components read, so running it alongside
		// any component that reads the PodCliqueSet races that decode. It also produces the update
		// progress that PodGangMap reads, so it must complete before PodGangMap.
		{
			component.KindPodCliqueSetReplica,
		},
		// G2: RBAC + static per-PCS infra (Service, HPA targets by name so no ordering
		// vs PodClique/PCSG needed, ComputeDomain/ResourceClaim are independent add-ons).
		// PodGangMap is computed here — it has no dependency on any other component in this group, and
		// must be ready before PodGang (G5) reads it.
		{
			component.KindServiceAccount,
			component.KindRole,
			component.KindRoleBinding,
			component.KindServiceAccountTokenSecret,
			component.KindHeadlessService,
			component.KindHorizontalPodAutoscaler,
			component.KindComputeDomain,
			component.KindResourceClaim,
			component.KindPodGangMap,
		},
		// G3: migrate a legacy PodCliqueSet to the epoch-based PodGang scheme, using the PodGangMap from G2.
		// This runs before PodClique (G4) and PodGang (G5) so those see a consistent new-scheme world.
		{
			component.KindPodGangMigrator,
		},
		// G4: PodClique must exist before PodGang can reference their pods.
		{
			component.KindPodClique,
		},
		// G5: PCSG and PodGang run concurrently — PCSG creates its own PodCliques via a
		// separate reconciler, and PodGang reads existing PodClique/Pod state.
		{
			component.KindPodCliqueScalingGroup,
			component.KindPodGang,
		},
	}
}
