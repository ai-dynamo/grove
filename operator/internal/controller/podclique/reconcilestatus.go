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
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	internalconstants "github.com/ai-dynamo/grove/operator/internal/constants"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// reconcileStatus updates the PodClique status
func (r *Reconciler) reconcileStatus(ctx context.Context, logger logr.Logger, pclq *grovecorev1beta1.PodClique) ctrlcommon.ReconcileStepResult {
	pcsName := componentutils.GetPodCliqueSetName(pclq.ObjectMeta)
	pclqObjectKey := client.ObjectKeyFromObject(pclq)
	// originalStatus captures the scheduled replica count before the mutators run so the
	// scheduled to zero transition can be detected later. The patch uses an optimistic lock
	// so a write built from a stale cached PodClique is rejected with a conflict instead of
	// overwriting a newer status.
	originalStatus := pclq.Status.DeepCopy()
	patch := client.MergeFromWithOptions(pclq.DeepCopy(), client.MergeFromWithOptimisticLock{})

	pcs, err := componentutils.GetPodCliqueSet(ctx, r.client, pclq.ObjectMeta)
	if err != nil {
		logger.Error(err, "could not get PodCliqueSet for PodClique", "pclqObjectKey", pclqObjectKey)
		return ctrlcommon.ReconcileWithErrors("could not get PodCliqueSet for PodClique", err)
	}

	existingPods, err := componentutils.GetPCLQPods(ctx, r.client, pcsName, pclq)
	if err != nil {
		logger.Error(err, "failed to list pods for PodClique")
		return ctrlcommon.ReconcileWithErrors(fmt.Sprintf("failed to list pods for PodClique: %q", pclqObjectKey), err)
	}

	podCategories := k8sutils.CategorizePodsByConditionType(logger, existingPods)

	// mutate PodClique Status Replicas, ReadyReplicas, ScheduleGatedReplicas and UpdatedReplicas.
	mutateReplicas(pclq, podCategories, len(existingPods))
	mutateUpdatedReplica(pclq, existingPods, podCategories[corev1.PodScheduled])
	// mutate PodClique.Status.CurrentPodTemplateHash and PodClique.Status.CurrentPodCliqueSetGenerationHash
	if err = mutateCurrentHashes(logger, pcs, pclq); err != nil {
		logger.Error(err, "failed to compute PodClique current hashes")
		return ctrlcommon.ReconcileWithErrors("failed to compute PodClique current hashes", err)
	}

	// mutate the conditions only if the PodClique has been successfully reconciled at least once.
	// This prevents prematurely setting incorrect conditions.
	if pclq.Status.ObservedGeneration != nil {
		mutatePodCliqueScheduledCondition(pclq)
		mutateLastScheduled(pclq, originalStatus)
		mutateMinAvailableBreachedCondition(logger, pcs, pclq,
			len(podCategories[k8sutils.PodHasAtleastOneContainerWithNonZeroExitCode]),
			len(podCategories[k8sutils.PodStartedButNotReady]))
		progressDeadline, err := progressDeadlineForPCLQ(pcs, pclq)
		if err != nil {
			logger.Error(err, "could not resolve ProgressDeadline for PodClique, proceeding without a deadline")
		}
		mutateUpdateInProgressCondition(pclq, originalStatus, progressDeadline)
		r.emitAllScheduledReplicasLostIfNeeded(pclq, originalStatus.ScheduledReplicas)
	}

	// mutate the selector that will be used by an autoscaler.
	if err = mutateSelector(pcsName, pclq); err != nil {
		logger.Error(err, "failed to update selector for PodClique")
		return ctrlcommon.ReconcileWithErrors("failed to set selector for PodClique", err)
	}

	// Patch only when the mutators changed the status. The API server no-ops an identical write, but
	// it still receives, decodes and validates the request. Skipping avoids that cost, which matters
	// at scale where pod events drive many reconciles. equality.Semantic is used because the status
	// mixes counters, pointers, conditions and a label-selector map.
	if !equality.Semantic.DeepEqual(*originalStatus, pclq.Status) {
		if err := r.client.Status().Patch(ctx, pclq, patch); err != nil {
			if apierrors.IsConflict(err) {
				return ctrlcommon.ReconcileAfter(internalconstants.ComponentSyncRetryInterval, fmt.Sprintf("409-conflict when updating PodClique status, re-queueing: %v", pclqObjectKey))
			}
			logger.Error(err, "failed to update PodClique status")
			return ctrlcommon.ReconcileWithErrors("failed to update PodClique status", err)
		}
	}

	return ctrlcommon.ContinueReconcile()
}

// mutateCurrentHashes updates the PodClique's current template hash, generation hash, and revision fields when
// updates are accepted or complete.
func mutateCurrentHashes(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) error {
	// Record the accepted UpdateRevision on bootstrap or legacy adoption once the owner has materialized the
	// current generation, without adopting a new target revision prematurely on an unselected legacy replica
	// during a rolling update.
	if pclq.Status.UpdateRevision == "" && componentutils.HasPCLQMaterializedCurrentGeneration(pcs, pclq) {
		if labelRevision := pclq.Labels[apicommon.LabelPodCliqueSetRevision]; labelRevision != "" {
			isBootstrapOrConvergedLegacy := pclq.Status.UpdateProgress == nil &&
				(pclq.Status.CurrentPodCliqueSetGenerationHash == nil ||
					(pcs.Status.CurrentGenerationHash != nil && *pclq.Status.CurrentPodCliqueSetGenerationHash == *pcs.Status.CurrentGenerationHash))
			isMatchingLegacyUpdate := pclq.Status.UpdateProgress != nil &&
				pcs.Status.CurrentGenerationHash != nil &&
				pclq.Status.UpdateProgress.PodCliqueSetGenerationHash == *pcs.Status.CurrentGenerationHash
			if isBootstrapOrConvergedLegacy || isMatchingLegacyUpdate {
				pclq.Status.UpdateRevision = labelRevision
			}
		}
	}
	if componentutils.IsPCLQRollingUpdateInProgress(pclq) || pclq.Status.UpdatedReplicas != pclq.Status.Replicas {
		logger.V(1).Info("PodClique is currently updating, cannot set PodCliqueSet CurrentGenerationHash yet")
		return nil
	}
	// A matching pod-template hash does not establish the scheduling generation. The spec writer
	// records the generation actually applied: frozen old children keep their old marker, while
	// replacements and fresh scale-out children can bootstrap the current generation.
	if componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		if pcs.Status.CurrentGenerationHash == nil ||
			pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash] != *pcs.Status.CurrentGenerationHash {
			return nil
		}
	}
	if pclq.Status.UpdateProgress == nil {
		// A PodClique that keeps an older generation, such as one of a preserved replica, has not converged to the
		// current one, even when its pod template is unchanged.
		if !componentutils.HasPCLQMaterializedCurrentGeneration(pcs, pclq) {
			return nil
		}
		expectedPodTemplateHash, err := componentutils.GetPCLQTargetPodTemplateHash(pcs, pclq)
		if err != nil {
			return err
		}
		if isPodCliqueTemplateHashCurrent(pclq, expectedPodTemplateHash) {
			pclq.Status.CurrentPodTemplateHash = new(expectedPodTemplateHash)
			pclq.Status.CurrentPodCliqueSetGenerationHash = pcs.Status.CurrentGenerationHash
			if labelRevision := pclq.Labels[apicommon.LabelPodCliqueSetRevision]; labelRevision != "" {
				pclq.Status.UpdateRevision = labelRevision
				pclq.Status.CurrentRevision = labelRevision
			}
		}
	} else if componentutils.IsLastPCLQUpdateCompleted(pclq) {
		logger.Info("PodClique update has completed, setting CurrentPodCliqueSetGenerationHash")
		pclq.Status.CurrentPodTemplateHash = new(pclq.Status.UpdateProgress.PodTemplateHash)
		pclq.Status.CurrentPodCliqueSetGenerationHash = new(pclq.Status.UpdateProgress.PodCliqueSetGenerationHash)
		if pclq.Status.UpdateRevision != "" {
			pclq.Status.CurrentRevision = pclq.Status.UpdateRevision
		}
	}
	return nil
}

func isPodCliqueTemplateHashCurrent(pclq *grovecorev1beta1.PodClique, expectedPodTemplateHash string) bool {
	labelPodTemplateHash, ok := pclq.Labels[apicommon.LabelPodTemplateHash]
	return ok && labelPodTemplateHash == expectedPodTemplateHash
}

// mutateReplicas updates the PodClique status with current replica counts based on pod categorization
func mutateReplicas(pclq *grovecorev1beta1.PodClique, podCategories map[corev1.PodConditionType][]*corev1.Pod, numExistingPods int) {
	// mutate the PCLQ status with current number of schedule gated, ready pods and updated pods.
	numNonTerminatingPods := int32(numExistingPods - len(podCategories[k8sutils.TerminatingPod]))
	pclq.Status.Replicas = numNonTerminatingPods
	pclq.Status.ReadyReplicas = int32(len(podCategories[corev1.PodReady]))
	pclq.Status.ScheduleGatedReplicas = int32(len(podCategories[k8sutils.ScheduleGatedPod]))
	pclq.Status.ScheduledReplicas = int32(len(podCategories[corev1.PodScheduled]))
}

// mutateUpdatedReplica calculates and sets the number of pods with the expected template hash, and while
// an update is in progress the number of those pods that are also scheduled.
func mutateUpdatedReplica(pclq *grovecorev1beta1.PodClique, existingPods, scheduledPods []*corev1.Pod) {
	var expectedPodTemplateHash string
	// If UpdateProgress exists (update in progress or recently completed), use the target hash from it.
	// This covers both the active update phase and the window after completion before CurrentPodTemplateHash is synced.
	if pclq.Status.UpdateProgress != nil {
		expectedPodTemplateHash = pclq.Status.UpdateProgress.PodTemplateHash
	} else if labelPodTemplateHash := pclq.Labels[apicommon.LabelPodTemplateHash]; labelPodTemplateHash != "" {
		// The PodClique label is the desired pod template hash propagated by the
		// owner sync. Prefer it over stale current-status bookkeeping so status can
		// recover after a replacement pod already converged to the desired hash.
		expectedPodTemplateHash = labelPodTemplateHash
	} else if pclq.Status.CurrentPodTemplateHash != nil {
		// Steady state: no rolling update tracking exists.
		// Use the stable current hash for pods that have been reconciled.
		expectedPodTemplateHash = *pclq.Status.CurrentPodTemplateHash
	}
	// If expectedPodTemplateHash is empty, it means that the PCLQ has never been successfully reconciled and therefore no pods should be considered as updated.
	// This prevents incorrectly marking all existing pods as updated when the PCLQ is first created.
	// Once the PCLQ is successfully reconciled, the expectedPodTemplateHash will be set and the updated replicas can be calculated correctly.
	if expectedPodTemplateHash != "" {
		pclq.Status.UpdatedReplicas = countPodsAtTemplateHash(existingPods, expectedPodTemplateHash)
		// UpdatedScheduledReplicas lives on UpdateProgress and is meaningful only while an update runs. When no
		// update is in flight the count carries no distinct information over ScheduledReplicas.
		if pclq.Status.UpdateProgress != nil {
			pclq.Status.UpdateProgress.UpdatedScheduledReplicas = countPodsAtTemplateHash(scheduledPods, expectedPodTemplateHash)
		}
	}
}

// countPodsAtTemplateHash counts Pods with the template hash and no deletion timestamp.
func countPodsAtTemplateHash(pods []*corev1.Pod, podTemplateHash string) int32 {
	return int32(lo.CountBy(pods, func(pod *corev1.Pod) bool {
		return !k8sutils.IsResourceTerminating(pod.ObjectMeta) && pod.Labels[apicommon.LabelPodTemplateHash] == podTemplateHash
	}))
}

// mutateSelector publishes the label selector on the PodClique /scale subresource so HPAs can
// target the PodClique. PodCliques that belong to a PodCliqueScalingGroup are scaled via the PCSG
// and must not advertise their own selector.
func mutateSelector(pcsName string, pclq *grovecorev1beta1.PodClique) error {
	if !componentutils.IsStandalonePCLQ(pclq) {
		return nil
	}
	labels := lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelPodClique: pclq.Name,
		},
	)
	selector, err := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{MatchLabels: labels})
	if err != nil {
		return fmt.Errorf("%w: failed to create label selector for PodClique %v", err, client.ObjectKeyFromObject(pclq))
	}
	pclq.Status.Selector = ptr.To(selector.String())
	return nil
}

// emitAllScheduledReplicasLostIfNeeded emits a Warning event when ScheduledReplicas drops from
// non-zero to zero. The MinAvailableBreached condition also flips on this transition, but the
// event gives operators a discrete, log-visible signal that a previously-running workload is
// fully down (and that gang termination is now armed and will fire after TerminationDelay).
func (r *Reconciler) emitAllScheduledReplicasLostIfNeeded(pclq *grovecorev1beta1.PodClique, originalScheduled int32) {
	if originalScheduled > 0 && pclq.Status.ScheduledReplicas == 0 {
		r.eventRecorder.Eventf(pclq, corev1.EventTypeWarning, internalconstants.ReasonAllScheduledReplicasLost,
			"All scheduled pods lost (was %d). Gang termination will fire after TerminationDelay if the PodClique stays below MinAvailable; investigate node availability or capacity.",
			originalScheduled)
	}
}

// mutateMinAvailableBreachedCondition updates the MinAvailableBreached condition based on pod availability
func mutateMinAvailableBreachedCondition(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique, numNotReadyPodsWithContainersInError, numPodsStartedButNotReady int) {
	newCondition := computeMinAvailableBreachedCondition(logger, pcs, pclq, numNotReadyPodsWithContainersInError, numPodsStartedButNotReady)
	if k8sutils.HasConditionChanged(pclq.Status.Conditions, newCondition) {
		meta.SetStatusCondition(&pclq.Status.Conditions, newCondition)
	}
}

// computeMinAvailableBreachedCondition calculates the MinAvailableBreached condition status based on pod availability
func computeMinAvailableBreachedCondition(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique, numPodsHavingAtleastOneContainerWithNonZeroExitCode, numPodsStartedButNotReady int) metav1.Condition {
	// Gang termination is disarmed while a PodClique rolling update is in progress, and while the owning PCS
	// replica is being replaced. Both hold the condition at Unknown so a breach is not acted upon.
	if componentutils.IsPCLQRollingUpdateInProgress(pclq) || isOwningPCSReplicaInReplacement(logger, pcs, pclq) {
		return metav1.Condition{
			Type:    constants.ConditionTypeMinAvailableBreached,
			Status:  metav1.ConditionUnknown,
			Reason:  constants.ConditionReasonUpdateInProgress,
			Message: "Update is in progress",
		}
	}
	// dereferencing is considered safe as MinAvailable will always be set by the defaulting webhook. If this changes in the future,
	// make sure that you check for nil explicitly.
	// A PodClique intentionally scaled to zero has no pods to keep available, so it is not in breach. A
	// non-zero replica count below MinAvailable, or a loss of pods below MinAvailable at an unchanged
	// replica count, is still a breach.
	if pclq.Spec.Replicas == 0 {
		return metav1.Condition{
			Type:               constants.ConditionTypeMinAvailableBreached,
			Status:             metav1.ConditionFalse,
			Reason:             constants.ConditionReasonSufficientReadyPods,
			Message:            "PodClique is scaled to zero, so MinAvailable is not breached",
			LastTransitionTime: metav1.Now(),
		}
	}
	minAvailable := int(*pclq.Spec.MinAvailable)
	scheduledReplicas := int(pclq.Status.ScheduledReplicas)
	now := metav1.Now()

	// scheduledReplicas < MinAvailable always breaches. TerminationDelay (default 4h) is
	// the natural grace window: during a normal startup the breach flickers True briefly
	// and resolves before TerminationDelay; a workload that stays below MinAvailable past
	// TerminationDelay is genuinely stuck and gang-terminating gives the scheduler a fresh
	// PodGang to retry against the current cluster state. This covers both the partial-
	// regression case (0 < scheduled < MinAvailable) and the full-regression case
	// (scheduled == 0 after the workload was once healthy).
	if scheduledReplicas < minAvailable {
		return metav1.Condition{
			Type:               constants.ConditionTypeMinAvailableBreached,
			Status:             metav1.ConditionTrue,
			Reason:             constants.ConditionReasonScheduledReplicasBelowMinAvailable,
			Message:            fmt.Sprintf("Scheduled replicas (%d) below MinAvailable (%d)", scheduledReplicas, minAvailable),
			LastTransitionTime: now,
		}
	}

	readyOrStartingPods := scheduledReplicas - numPodsHavingAtleastOneContainerWithNonZeroExitCode - numPodsStartedButNotReady
	// pclq.Status.ReadyReplicas do not account for Pods which are not yet ready and are in the process of starting/initializing.
	// This allows sufficient time specially for pods that have long-running init containers or slow-to-start main containers.
	// Therefore, we take Pods that are NotReady and at least one of their containers have exited with a non-zero exit code. Kubelet
	// has attempted to start the containers within the Pod at least once and failed. These pods count towards unavailability.
	if readyOrStartingPods < minAvailable {
		return metav1.Condition{
			Type:               constants.ConditionTypeMinAvailableBreached,
			Status:             metav1.ConditionTrue,
			Reason:             constants.ConditionReasonInsufficientReadyPods,
			Message:            fmt.Sprintf("Insufficient ready or starting pods. expected at least: %d, found: %d", minAvailable, readyOrStartingPods),
			LastTransitionTime: now,
		}
	}
	return metav1.Condition{
		Type:               constants.ConditionTypeMinAvailableBreached,
		Status:             metav1.ConditionFalse,
		Reason:             constants.ConditionReasonSufficientReadyPods,
		Message:            fmt.Sprintf("Either sufficient ready or starting pods found. expected at least: %d, found: %d", minAvailable, readyOrStartingPods),
		LastTransitionTime: now,
	}
}

// isOwningPCSReplicaInReplacement reports whether the PodClique's owning PCS replica participates in a
// PCS replica replacement. During PCS replica recreation, a missing or malformed replica-index label is
// treated as in replacement and logged as an error so an unknown identity cannot enable gang termination.
func isOwningPCSReplicaInReplacement(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) bool {
	if !componentutils.IsPCSReplicaRecreationInProgress(pcs) {
		return false
	}
	pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pclq.ObjectMeta)
	if err != nil {
		logger.Error(err, "Could not determine owning PCS replica, keeping gang termination disarmed",
			"pclqObjectKey", client.ObjectKeyFromObject(pclq))
		return true
	}
	return componentutils.IsPCSReplicaInReplacement(pcs, pcsReplicaIndex)
}

// mutatePodCliqueScheduledCondition updates the PodCliqueScheduled condition based on scheduled pod counts
func mutatePodCliqueScheduledCondition(pclq *grovecorev1beta1.PodClique) {
	newCondition := computePodCliqueScheduledCondition(pclq)
	if k8sutils.HasConditionChanged(pclq.Status.Conditions, newCondition) {
		meta.SetStatusCondition(&pclq.Status.Conditions, newCondition)
	}
}

// mutateLastScheduled advances Status.LastScheduled to now when the PodCliqueScheduled condition
// transitions to True in this reconcile, and backfills it when the PodClique is already scheduled
// but has no LastScheduled yet. The backfill covers a PodClique upgraded from a version that
// predates LastScheduled, whose PodCliqueScheduled is already True so no fresh transition occurs.
// It is never reset to nil once set.
func mutateLastScheduled(pclq *grovecorev1beta1.PodClique, originalStatus *grovecorev1beta1.PodCliqueStatus) {
	scheduledNow := meta.IsStatusConditionTrue(pclq.Status.Conditions, constants.ConditionTypePodCliqueScheduled)
	scheduledBefore := meta.IsStatusConditionTrue(originalStatus.Conditions, constants.ConditionTypePodCliqueScheduled)
	freshlyScheduled := scheduledNow && !scheduledBefore
	needsBackfill := scheduledNow && pclq.Status.LastScheduled == nil
	if freshlyScheduled || needsBackfill {
		pclq.Status.LastScheduled = ptr.To(metav1.Now())
	}
}

// computePodCliqueScheduledCondition calculates the PodCliqueScheduled condition based on minimum availability requirements
func computePodCliqueScheduledCondition(pclq *grovecorev1beta1.PodClique) metav1.Condition {
	now := metav1.Now()
	if pclq.Status.ScheduledReplicas < *pclq.Spec.MinAvailable {
		return metav1.Condition{
			Type:               constants.ConditionTypePodCliqueScheduled,
			Status:             metav1.ConditionFalse,
			Reason:             constants.ConditionReasonInsufficientScheduledPods,
			Message:            fmt.Sprintf("Insufficient scheduled pods. expected at least: %d, found: %d", *pclq.Spec.MinAvailable, pclq.Status.ScheduledReplicas),
			LastTransitionTime: now,
		}
	}
	return metav1.Condition{
		Type:               constants.ConditionTypePodCliqueScheduled,
		Status:             metav1.ConditionTrue,
		Reason:             constants.ConditionReasonSufficientScheduledPods,
		Message:            fmt.Sprintf("Sufficient scheduled pods found. expected at least: %d, found: %d", *pclq.Spec.MinAvailable, pclq.Status.ScheduledReplicas),
		LastTransitionTime: now,
	}
}

// progressDeadlineForPCLQ resolves the ProgressDeadline for the PodClique from its PodCliqueSet
// template. It is nil for a PodCliqueScalingGroup member PodClique, whose RollingUpdate lives on the
// owning PodCliqueScalingGroup, and for a standalone PodClique with no ProgressDeadline configured.
func progressDeadlineForPCLQ(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) (*metav1.Duration, error) {
	cliqueName, err := componentutils.GetPodCliqueNameFromPodCliqueFQN(pclq.ObjectMeta)
	if err != nil {
		return nil, err
	}
	templateSpec := componentutils.FindPodCliqueTemplateSpecByName(&pcs.Spec.Template, cliqueName)
	if templateSpec == nil || templateSpec.RollingUpdate == nil {
		return nil, nil
	}
	return templateSpec.RollingUpdate.ProgressDeadline, nil
}

// mutateUpdateInProgressCondition maintains LastProgressedAt and sets the UpdateInProgress
// condition. While a rolling update is in progress LastProgressedAt starts on the first reconcile and advances
// whenever UpdatedReplicas increases, and the condition is True (Progressing) or Unknown
// (ProgressDeadlineExceeded) when no progress has been made within ProgressDeadline. Otherwise, the
// LastProgressedAt is cleared and the condition is False (NoActiveUpdate).
func mutateUpdateInProgressCondition(pclq *grovecorev1beta1.PodClique, originalStatus *grovecorev1beta1.PodCliqueStatus, progressDeadline *metav1.Duration) {
	now := metav1.Now()
	if componentutils.IsPCLQRollingUpdateInProgress(pclq) {
		if pclq.Status.UpdateProgress.LastProgressedAt == nil || pclq.Status.UpdatedReplicas > originalStatus.UpdatedReplicas {
			pclq.Status.UpdateProgress.LastProgressedAt = &now
		}
	} else if pclq.Status.UpdateProgress != nil {
		pclq.Status.UpdateProgress.LastProgressedAt = nil
	}

	newCondition := computeUpdateInProgressCondition(pclq, progressDeadline, now)
	if k8sutils.HasConditionChanged(pclq.Status.Conditions, newCondition) {
		meta.SetStatusCondition(&pclq.Status.Conditions, newCondition)
	}
}

// computeUpdateInProgressCondition returns the UpdateInProgress condition for the PodClique based on
// whether a rolling update is in progress and whether it has progressed within ProgressDeadline.
func computeUpdateInProgressCondition(pclq *grovecorev1beta1.PodClique, progressDeadline *metav1.Duration, now metav1.Time) metav1.Condition {
	if !componentutils.IsPCLQRollingUpdateInProgress(pclq) {
		return metav1.Condition{
			Type:               constants.ConditionTypeUpdateInProgress,
			Status:             metav1.ConditionFalse,
			Reason:             constants.ConditionReasonNoActiveUpdate,
			Message:            "No rolling update is in progress",
			LastTransitionTime: now,
		}
	}
	if progressDeadline != nil && now.Sub(pclq.Status.UpdateProgress.LastProgressedAt.Time) > progressDeadline.Duration {
		return metav1.Condition{
			Type:               constants.ConditionTypeUpdateInProgress,
			Status:             metav1.ConditionUnknown,
			Reason:             constants.ConditionReasonProgressDeadlineExceeded,
			Message:            fmt.Sprintf("Rolling update has not progressed within the progress deadline of %s", progressDeadline.Duration),
			LastTransitionTime: now,
		}
	}
	return metav1.Condition{
		Type:               constants.ConditionTypeUpdateInProgress,
		Status:             metav1.ConditionTrue,
		Reason:             constants.ConditionReasonProgressing,
		Message:            "Rolling update is in progress",
		LastTransitionTime: now,
	}
}
