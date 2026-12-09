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

package podcliquescalinggroup

import (
	"context"
	"fmt"
	"slices"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	internalconstants "github.com/ai-dynamo/grove/operator/internal/constants"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	ctrlutils "github.com/ai-dynamo/grove/operator/internal/controller/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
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

// reconcileStatus updates the PodCliqueScalingGroup status with current replica counts and conditions
func (r *Reconciler) reconcileStatus(ctx context.Context, logger logr.Logger, pcsgObjectKey client.ObjectKey) ctrlcommon.ReconcileStepResult {
	// It is important that we re-fetch the PodCliqueScalingGroup. In case rolling update has been started during the spec reconciliation,
	// then UpdateInProgress condition will be set. It is essential that this is checked when computing status.
	// It is a possibility that the informer cache does not reflect the changes that are made to status conditions are not immediately reflected.
	// However, it is currently assumed that eventually this condition will be visible eventually. We will think of alleviating this delay
	// in the future.
	pcsg := &grovecorev1beta1.PodCliqueScalingGroup{}
	if result := ctrlutils.GetPodCliqueScalingGroup(ctx, r.client, logger, pcsgObjectKey, pcsg); ctrlcommon.ShortCircuitReconcileFlow(result) {
		return result
	}

	originalStatus := pcsg.Status.DeepCopy()
	patchObj := client.MergeFromWithOptions(pcsg.DeepCopy(), client.MergeFromWithOptimisticLock{})

	pcs, err := componentutils.GetPodCliqueSet(ctx, r.client, pcsg.ObjectMeta)
	if err != nil {
		logger.Error(err, "failed to get owner PodCliqueSet")
		return ctrlcommon.ReconcileWithErrors("failed to get owner PodCliqueSet", err)
	}

	pclqsPerPCSGReplica, err := r.getPodCliquesPerPCSGReplica(ctx, pcs.Name, pcsg.ObjectMeta)
	if err != nil {
		logger.Error(err, "failed to list PodCliques for PodCliqueScalingGroup")
		return ctrlcommon.ReconcileWithErrors(fmt.Sprintf("failed to list PodCliques for PodCliqueScalingGroup: %q", client.ObjectKeyFromObject(pcsg)), err)
	}
	// Prune children that no longer belong to the spec — primarily PCLQs whose name is not in
	// Spec.CliqueNames after a clique-name change. Without this, lingering old-named PCLQs at
	// valid replica indexes would inflate UpdatedPodCliquesCount past TotalPodCliquesCount
	// (which is derived purely from the new spec) while the cascade delete is in flight.
	// Replica-index strays (idx >= Spec.Replicas) are also dropped for hygiene, though
	// mutateReplicas already ignores them via its [0, Spec.Replicas) loop bounds.
	pclqsPerPCSGReplica = pruneStrayPCSGPCLQs(pcsg, pclqsPerPCSGReplica)
	existingPCLQs := lo.Flatten(lo.Values(pclqsPerPCSGReplica))
	// Mutate status fields that depend only on the already-read PCLQ states before resolving historical
	// revisions, so a revision list or decode error cannot stall availability reporting, MinAvailableBreached,
	// or selector updates.
	mutateAvailabilityReplicas(logger, pcsg, pclqsPerPCSGReplica)
	mutateMinAvailableBreachedCondition(logger, pcsg, pclqsPerPCSGReplica)
	r.emitAllScheduledReplicasLostIfNeeded(pcsg, originalStatus.ScheduledReplicas)

	if err = mutateSelector(pcs, pcsg); err != nil {
		logger.Error(err, "failed to update selector for PodCliqueScalingGroup")
		return ctrlcommon.ReconcileWithErrors("failed to update selector for PodCliqueScalingGroup", err)
	}

	var hashErr error
	var hashErrMsg string
	controllerRevisions, err := controllerrevision.ListOwned(ctx, r.client, pcs)
	if err != nil {
		logger.Error(err, "failed to list ControllerRevisions for PodCliqueSet")
		hashErr = err
		hashErrMsg = fmt.Sprintf("failed to list ControllerRevisions for PodCliqueSet: %q", client.ObjectKeyFromObject(pcs))
	} else {
		hashResolution, err := componentutils.ResolvePCSGPodTemplateHashes(controllerRevisions, &pcs.Spec.Template, pcsg, existingPCLQs)
		if err != nil {
			logger.Error(err, "failed to resolve the pod template hashes of PodCliqueScalingGroup members")
			hashErr = err
			hashErrMsg = fmt.Sprintf("failed to resolve the pod template hashes of members of PodCliqueScalingGroup: %q", client.ObjectKeyFromObject(pcsg))
		} else {
			mutateUpdatedReplicas(logger, pcs, pcsg, hashResolution.HashByClique, pclqsPerPCSGReplica)
			progressDeadline, err := progressDeadlineForPCSG(pcs, pcsg)
			if err != nil {
				logger.Error(err, "could not resolve ProgressDeadline for PodCliqueScalingGroup, proceeding without a deadline")
			}
			mutateUpdateInProgressCondition(pcsg, originalStatus, progressDeadline)
			mutateCurrentPodCliqueSetGenerationHash(logger, pcs, pcsg, hashResolution.HashByClique, existingPCLQs)
		}
	}

	// Patch only when the mutators changed the status. The API server no-ops an identical write, but
	// it still receives, decodes and validates the request. Skipping avoids that cost. equality.Semantic
	// is used because the status mixes counters, pointers, conditions and a label-selector map.
	if !equality.Semantic.DeepEqual(*originalStatus, pcsg.Status) {
		if err = r.client.Status().Patch(ctx, pcsg, patchObj); err != nil {
			if apierrors.IsConflict(err) {
				return ctrlcommon.ReconcileAfter(internalconstants.ComponentSyncRetryInterval, fmt.Sprintf("409-conflict when updating PodCliqueScalingGroup status, re-queueing: %v", pcsgObjectKey))
			}
			logger.Error(err, "failed to update PodCliqueScalingGroup status")
			return ctrlcommon.ReconcileWithErrors("failed to update the status with label selector and replicas", err)
		}
	}
	if hashErr != nil {
		return ctrlcommon.ReconcileWithErrors(hashErrMsg, hashErr)
	}

	return ctrlcommon.ContinueReconcile()
}

// mutateReplicas updates the PodCliqueScalingGroup status with replica counts based on constituent PodClique states.
// It also derives child-PCLQ update progress counts when an update is in flight. The iteration is bounded to
// expected replica indexes [0, Spec.Replicas) — the caller has already pruned stray children — so counters stay
// consistent with the spec-derived totals during scale-down. hashByClique holds the expected pod template hash of
// each member clique.
func mutateReplicas(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup, hashByClique map[string]string, pclqsPerPCSGReplica map[int][]grovecorev1beta1.PodClique) {
	mutateAvailabilityReplicas(logger, pcsg, pclqsPerPCSGReplica)
	mutateUpdatedReplicas(logger, pcs, pcsg, hashByClique, pclqsPerPCSGReplica)
}

// mutateAvailabilityReplicas computes Replicas, ScheduledReplicas, and AvailableReplicas solely from constituent
// PodClique states without requiring ControllerRevision lookup or template-hash resolution.
func mutateAvailabilityReplicas(logger logr.Logger, pcsg *grovecorev1beta1.PodCliqueScalingGroup, pclqsPerPCSGReplica map[int][]grovecorev1beta1.PodClique) {
	pcsg.Status.Replicas = pcsg.Spec.Replicas
	var scheduledReplicas, availableReplicas int32
	for replicaIndex := 0; replicaIndex < int(pcsg.Spec.Replicas); replicaIndex++ {
		pclqs := pclqsPerPCSGReplica[replicaIndex]
		isScheduled, isAvailable := computeReplicaAvailability(logger, replicaIndex, len(pcsg.Spec.CliqueNames), pclqs)
		if isScheduled {
			scheduledReplicas++
		}
		if isAvailable {
			availableReplicas++
		}
	}
	pcsg.Status.ScheduledReplicas = scheduledReplicas
	pcsg.Status.AvailableReplicas = availableReplicas
}

// mutateUpdatedReplicas computes UpdatedReplicas and child-PCLQ update progress counts using resolved member hashes.
func mutateUpdatedReplicas(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup, hashByClique map[string]string, pclqsPerPCSGReplica map[int][]grovecorev1beta1.PodClique) {
	var updatedReplicas, updatedPCLQs int32
	cliqueNamesPerReplica := int32(len(pcsg.Spec.CliqueNames))
	currentPCSGenerationHash := pcs.Status.CurrentGenerationHash
	expectedPCLQPodTemplateHashes := componentutils.GetPCLQTemplateHashes(pcsg, hashByClique)
	for replicaIndex := 0; replicaIndex < int(pcsg.Spec.Replicas); replicaIndex++ {
		pclqs := pclqsPerPCSGReplica[replicaIndex]
		_, _, isUpdated := computeReplicaStatus(logger, currentPCSGenerationHash, expectedPCLQPodTemplateHashes, replicaIndex, len(pcsg.Spec.CliqueNames), pclqs)
		if isUpdated {
			updatedReplicas++
		}
		updatedPCLQs += countPCSGReplicaUpdatedPCLQs(currentPCSGenerationHash, expectedPCLQPodTemplateHashes, pclqs)
	}
	totalPCLQs := pcsg.Spec.Replicas * cliqueNamesPerReplica
	logger.V(1).Info("Mutating PodCliqueScalingGroup replicas",
		"pcsg", client.ObjectKeyFromObject(pcsg),
		"scheduledReplicas", pcsg.Status.ScheduledReplicas, "availableReplicas", pcsg.Status.AvailableReplicas, "updatedReplicas", updatedReplicas,
		"updatedPCLQs", updatedPCLQs, "totalPCLQs", totalPCLQs)
	pcsg.Status.UpdatedReplicas = updatedReplicas
	if pcsg.Status.UpdateProgress != nil {
		pcsg.Status.UpdateProgress.UpdatedPodCliquesCount = updatedPCLQs
		pcsg.Status.UpdateProgress.TotalPodCliquesCount = totalPCLQs
	}
}

// computeReplicaAvailability processes a single PodCliqueScalingGroup replica and returns whether it is scheduled and available.
func computeReplicaAvailability(logger logr.Logger, pcsgReplicaIndex int, numPCSGCliqueNames int, pclqs []grovecorev1beta1.PodClique) (isScheduled, isAvailable bool) {
	nonTerminatedPCSGPodCliques := lo.Filter(pclqs, func(pclq grovecorev1beta1.PodClique, _ int) bool {
		return !k8sutils.IsResourceTerminating(pclq.ObjectMeta)
	})
	if len(nonTerminatedPCSGPodCliques) != numPCSGCliqueNames {
		logger.V(1).Info("PCSG replica does not have the expected number of PodCliques",
			"pcsgReplicaIndex", pcsgReplicaIndex,
			"expectedPCSGReplicaPCLQSize", numPCSGCliqueNames,
			"actualPCSGReplicaPCLQSize", len(nonTerminatedPCSGPodCliques))
		return false, false
	}
	isScheduled = lo.EveryBy(nonTerminatedPCSGPodCliques, func(pclq grovecorev1beta1.PodClique) bool {
		return k8sutils.IsConditionTrue(pclq.Status.Conditions, constants.ConditionTypePodCliqueScheduled)
	})
	if isScheduled {
		isAvailable = lo.EveryBy(nonTerminatedPCSGPodCliques, func(pclq grovecorev1beta1.PodClique) bool {
			return pclq.Status.ReadyReplicas >= *pclq.Spec.MinAvailable
		})
	}
	return isScheduled, isAvailable
}

// countPCSGReplicaUpdatedPCLQs counts non-terminating PCLQs in a PCSG replica whose generation
// hash matches the parent PCS hash.
func countPCSGReplicaUpdatedPCLQs(pcsGenerationHash *string, expectedPCLQPodTemplateHashes map[string]string, pclqs []grovecorev1beta1.PodClique) int32 {
	if pcsGenerationHash == nil {
		return 0
	}
	var n int32
	for i := range pclqs {
		pclq := &pclqs[i]
		if k8sutils.IsResourceTerminating(pclq.ObjectMeta) {
			continue
		}
		if isPCSGChildPCLQUpdated(pclq, expectedPCLQPodTemplateHashes, pcsGenerationHash) {
			n++
		}
	}
	return n
}

// computeReplicaStatus processes a single PodCliqueScalingGroup replica and returns whether it is scheduled and available.
func computeReplicaStatus(logger logr.Logger, currentPCSGenerationHash *string, expectedPCLQPodTemplateHashes map[string]string, pcsgReplicaIndex int, numPCSGCliqueNames int, pclqs []grovecorev1beta1.PodClique) (isScheduled, isAvailable, isUpdated bool) {
	nonTerminatedPCSGPodCliques := lo.Filter(pclqs, func(pclq grovecorev1beta1.PodClique, _ int) bool {
		return !k8sutils.IsResourceTerminating(pclq.ObjectMeta)
	})
	if len(nonTerminatedPCSGPodCliques) != numPCSGCliqueNames {
		logger.V(1).Info("PCSG replica does not have the expected number of PodCliques",
			"pcsgReplicaIndex", pcsgReplicaIndex,
			"expectedPCSGReplicaPCLQSize", numPCSGCliqueNames,
			"actualPCSGReplicaPCLQSize", len(nonTerminatedPCSGPodCliques))
		return
	}
	isScheduled = lo.EveryBy(nonTerminatedPCSGPodCliques, func(pclq grovecorev1beta1.PodClique) bool {
		return k8sutils.IsConditionTrue(pclq.Status.Conditions, constants.ConditionTypePodCliqueScheduled)
	})
	// A PodClique is considered available if it schedules at least MinAvailable pods.
	if isScheduled {
		isAvailable = lo.EveryBy(nonTerminatedPCSGPodCliques, func(pclq grovecorev1beta1.PodClique) bool {
			return pclq.Status.ReadyReplicas >= *pclq.Spec.MinAvailable
		})
		isAvailable = isAvailable && len(nonTerminatedPCSGPodCliques) == numPCSGCliqueNames
		isUpdated = isAvailable &&
			currentPCSGenerationHash != nil &&
			lo.EveryBy(nonTerminatedPCSGPodCliques, func(pclq grovecorev1beta1.PodClique) bool {
				return isPCSGChildPCLQUpdated(&pclq, expectedPCLQPodTemplateHashes, currentPCSGenerationHash)
			})
	}
	return
}

func isPCSGChildPCLQUpdated(pclq *grovecorev1beta1.PodClique, expectedPCLQPodTemplateHashes map[string]string, pcsGenerationHash *string) bool {
	if pcsGenerationHash == nil || pclq.Spec.MinAvailable == nil {
		return false
	}
	expectedPodTemplateHash, ok := expectedPCLQPodTemplateHashes[pclq.Name]
	if !ok || expectedPodTemplateHash == "" {
		return false
	}
	return pclq.Labels[apicommon.LabelPodTemplateHash] == expectedPodTemplateHash &&
		pclq.Status.CurrentPodTemplateHash != nil &&
		*pclq.Status.CurrentPodTemplateHash == expectedPodTemplateHash &&
		pclq.Status.CurrentPodCliqueSetGenerationHash != nil &&
		*pclq.Status.CurrentPodCliqueSetGenerationHash == *pcsGenerationHash &&
		pclq.Status.ReadyReplicas >= *pclq.Spec.MinAvailable &&
		pclq.Status.UpdatedReplicas >= *pclq.Spec.MinAvailable
}

// emitAllScheduledReplicasLostIfNeeded emits a Warning event when ScheduledReplicas drops from
// non-zero to zero. The MinAvailableBreached condition also flips on this transition, but the
// event gives operators a discrete, log-visible signal that a previously-running workload is
// fully down (and that gang termination is now armed and will fire after TerminationDelay).
func (r *Reconciler) emitAllScheduledReplicasLostIfNeeded(pcsg *grovecorev1beta1.PodCliqueScalingGroup, originalScheduled int32) {
	if originalScheduled > 0 && pcsg.Status.ScheduledReplicas == 0 {
		r.eventRecorder.Eventf(pcsg, corev1.EventTypeWarning, internalconstants.ReasonAllScheduledReplicasLost,
			"All scheduled replicas lost (was %d). Gang termination will fire after TerminationDelay if the PCSG stays below MinAvailable; investigate node availability or capacity.",
			originalScheduled)
	}
}

// mutateMinAvailableBreachedCondition updates the MinAvailableBreached condition based on replica availability.
//
// Whenever the computed condition is False (the PCSG is healthy) and the GangTerminationInProgress
// condition is present, the latter is removed. The flag is only ever set while the PCSG is in
// breach, so the first False observed with the flag still set is the recovery; clearing it
// re-arms the next breach episode so a fresh regression can be recycled.
func mutateMinAvailableBreachedCondition(logger logr.Logger, pcsg *grovecorev1beta1.PodCliqueScalingGroup, pclqsPerPCSGReplica map[int][]grovecorev1beta1.PodClique) {
	newCondition := computeMinAvailableBreachedCondition(logger, pcsg, pclqsPerPCSGReplica)
	if k8sutils.HasConditionChanged(pcsg.Status.Conditions, newCondition) {
		logger.Info("Updating MinAvailableBreached condition for PodCliqueScalingGroup",
			"pcsg", client.ObjectKeyFromObject(pcsg),
			"type", newCondition.Type,
			"status", newCondition.Status,
			"reason", newCondition.Reason)
		meta.SetStatusCondition(&pcsg.Status.Conditions, newCondition)
	}
	if newCondition.Status == metav1.ConditionFalse &&
		meta.IsStatusConditionTrue(pcsg.Status.Conditions, constants.ConditionTypeGangTerminationInProgress) {
		logger.Info("Clearing GangTerminationInProgress condition — PCSG recovered",
			"pcsg", client.ObjectKeyFromObject(pcsg))
		meta.RemoveStatusCondition(&pcsg.Status.Conditions, constants.ConditionTypeGangTerminationInProgress)
	}
}

// computeMinAvailableBreachedCondition computes the MinAvailableBreached condition for the
// PodCliqueScalingGroup. Definition:
//
//   - A PCSG replica is in breach if at least one of its PodCliques is in breach
//     (MinAvailableBreached=True on the PCLQ).
//   - The PCSG itself is in breach when the number of replicas NOT in breach is less than
//     pcsg.Spec.MinAvailable. Per-replica restart is handled separately by the PCSG sync
//     flow; the condition computed here is the signal the PCS-level gang-termination
//     handler reads to decide whether to restart the whole PCS replica.
//
// Rolling update short-circuits this to Unknown so gang termination doesn't fire mid-update.
func computeMinAvailableBreachedCondition(logger logr.Logger, pcsg *grovecorev1beta1.PodCliqueScalingGroup, pclqsPerPCSGReplica map[int][]grovecorev1beta1.PodClique) metav1.Condition {
	if componentutils.IsPCSGUpdateInProgress(pcsg) {
		return metav1.Condition{
			Type:    constants.ConditionTypeMinAvailableBreached,
			Status:  metav1.ConditionUnknown,
			Reason:  constants.ConditionReasonUpdateInProgress,
			Message: "Update is in progress",
		}
	}

	// A PodCliqueScalingGroup intentionally scaled to zero has no replicas to keep available, so it is not
	// in breach. A non-zero replica count below MinAvailable, or a loss of replicas below MinAvailable at
	// an unchanged replica count, is still a breach.
	if pcsg.Spec.Replicas == 0 {
		return metav1.Condition{
			Type:    constants.ConditionTypeMinAvailableBreached,
			Status:  metav1.ConditionFalse,
			Reason:  constants.ConditionReasonSufficientAvailablePCSGReplicas,
			Message: "PodCliqueScalingGroup is scaled to zero, so MinAvailable is not breached",
		}
	}

	// The apiserver defaults Spec.MinAvailable to 1 (+kubebuilder:default), but objects
	// persisted under an older CRD schema can still read back nil until their next write —
	// dereferencing unguarded would crash-loop the operator off a single legacy object.
	minAvailable := 1
	if pcsg.Spec.MinAvailable != nil {
		minAvailable = int(*pcsg.Spec.MinAvailable)
	} else {
		logger.Info("PCSG has nil Spec.MinAvailable; assuming API default of 1", "pcsg", client.ObjectKeyFromObject(pcsg))
	}
	notInBreachReplicas := computeNotInBreachReplicas(logger, pcsg, pclqsPerPCSGReplica)
	if notInBreachReplicas < minAvailable {
		return metav1.Condition{
			Type:    constants.ConditionTypeMinAvailableBreached,
			Status:  metav1.ConditionTrue,
			Reason:  constants.ConditionReasonInsufficientAvailablePCSGReplicas,
			Message: fmt.Sprintf("PCSG replicas not in breach (%d) below MinAvailable (%d)", notInBreachReplicas, minAvailable),
		}
	}
	return metav1.Condition{
		Type:    constants.ConditionTypeMinAvailableBreached,
		Status:  metav1.ConditionFalse,
		Reason:  constants.ConditionReasonSufficientAvailablePCSGReplicas,
		Message: fmt.Sprintf("PCSG replicas not in breach (%d) meets MinAvailable (%d)", notInBreachReplicas, minAvailable),
	}
}

// computeNotInBreachReplicas counts PCSG replicas that are healthy for the purpose of the PCSG-level
// MinAvailableBreached signal. A replica counts as not-in-breach only when it is *complete* — all
// expected PodCliques (len(Spec.CliqueNames)) exist and are non-terminating — AND none of those
// PodCliques has MinAvailableBreached=True.
//
// Completeness is required because a partially-created replica (e.g. one whose pc-c was deleted and
// not yet recreated) has no breached PodClique yet is still not a valid healthy replica. Counting it
// as not-in-breach would spuriously report the PCSG healthy and would also poison the was-healthy gate,
// which reads a MinAvailableBreached=False as evidence that the PCSG was once healthy. This mirrors
// computeReplicaStatus, which likewise treats a replica as unscheduled/unavailable unless all expected
// PodCliques exist.
//
// Iteration is bounded to expected replica indexes [0, Spec.Replicas) so stale-index children left
// behind during scale-down neither inflate nor deflate the count.
func computeNotInBreachReplicas(logger logr.Logger, pcsg *grovecorev1beta1.PodCliqueScalingGroup, pclqsPerPCSGReplica map[int][]grovecorev1beta1.PodClique) int {
	expectedPCLQsPerReplica := len(pcsg.Spec.CliqueNames)
	var notInBreachReplicas int
	for pcsgReplicaIndex := 0; pcsgReplicaIndex < int(pcsg.Spec.Replicas); pcsgReplicaIndex++ {
		nonTerminatingPCLQs := lo.Filter(pclqsPerPCSGReplica[pcsgReplicaIndex], func(pclq grovecorev1beta1.PodClique, _ int) bool {
			return !k8sutils.IsResourceTerminating(pclq.ObjectMeta)
		})
		if len(nonTerminatingPCLQs) != expectedPCLQsPerReplica {
			logger.Info("PodCliqueScalingGroup replica is incomplete; not counting it as not-in-breach",
				"pcsgReplicaIndex", pcsgReplicaIndex, "expectedPCLQs", expectedPCLQsPerReplica, "actualPCLQs", len(nonTerminatingPCLQs))
			continue
		}
		anyBreached := lo.SomeBy(nonTerminatingPCLQs, func(pclq grovecorev1beta1.PodClique) bool {
			return k8sutils.IsConditionTrue(pclq.Status.Conditions, constants.ConditionTypeMinAvailableBreached)
		})
		if anyBreached {
			logger.Info("PodCliqueScalingGroup replica has at least one PodClique with MinAvailableBreached=True",
				"pcsgReplicaIndex", pcsgReplicaIndex)
			continue
		}
		notInBreachReplicas++
	}
	return notInBreachReplicas
}

// getPodCliquesPerPCSGReplica retrieves controlled PodCliques and groups them by PCSG replica index.
func (r *Reconciler) getPodCliquesPerPCSGReplica(ctx context.Context, pcsName string, pcsgObjectMeta metav1.ObjectMeta) (map[int][]grovecorev1beta1.PodClique, error) {
	selectorLabels := lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
		map[string]string{
			apicommon.LabelPodCliqueScalingGroup: pcsgObjectMeta.Name,
			apicommon.LabelComponentKey:          apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
		},
	)

	pclqs, err := componentutils.GetPCLQsByOwner(ctx, r.client, pcsgObjectMeta, selectorLabels)
	if err != nil {
		return nil, err
	}
	return componentutils.GroupPCLQsByPCSGReplicaIndex(pclqs)
}

// mutateSelector publishes the label selector on the PodCliqueScalingGroup /scale subresource so
// HPAs can target the PCSG.
func mutateSelector(pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup) error {
	pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pcsg.ObjectMeta)
	if err != nil {
		return err
	}
	_, ok := lo.Find(pcs.Spec.Template.PodCliqueScalingGroupConfigs, func(pcsgConfig grovecorev1beta1.PodCliqueScalingGroupConfig) bool {
		pcsgFQN := apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex}, pcsgConfig.Name)
		return pcsgFQN == pcsg.Name
	})
	if !ok {
		// This should ideally never happen but if you find a PCSG that is not defined in PCS then just ignore it.
		return nil
	}
	labels := lo.Assign(
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name),
		map[string]string{
			apicommon.LabelPodCliqueScalingGroup: pcsg.Name,
		},
	)
	selector, err := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{MatchLabels: labels})
	if err != nil {
		return fmt.Errorf("%w: failed to create label selector for PodCliqueScalingGroup %v", err, client.ObjectKeyFromObject(pcsg))
	}
	pcsg.Status.Selector = ptr.To(selector.String())
	return nil
}

// mutateCurrentPodCliqueSetGenerationHash updates the current generation hash and revision fields when all
// PodCliques are updated and no rolling update is in progress.
func mutateCurrentPodCliqueSetGenerationHash(logger logr.Logger, pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup, hashByClique map[string]string, existingPCLQs []grovecorev1beta1.PodClique) {
	// Member convergence cannot advance a group whose own template is still frozen (during replica recreation
	// or while unselected in a coherent update, including when scaled to 0 replicas).
	if pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pcsg.ObjectMeta); err == nil &&
		componentutils.ShouldPreservePCSReplicaRevision(pcs, pcsReplicaIndex) {
		if pcs.Status.CurrentGenerationHash == nil ||
			pcsg.Labels[apicommon.LabelPodCliqueSetGenerationHash] != *pcs.Status.CurrentGenerationHash {
			return
		}
	}
	// Record the accepted UpdateRevision on bootstrap or legacy adoption from the PCSG's revision label, without
	// adopting a new target revision prematurely on an unselected legacy replica during a rolling update.
	if pcsg.Status.UpdateRevision == "" {
		if labelRevision := pcsg.Labels[apicommon.LabelPodCliqueSetRevision]; labelRevision != "" {
			if pcsg.Status.CurrentPodCliqueSetGenerationHash == nil ||
				(pcs.Status.CurrentGenerationHash != nil && *pcsg.Status.CurrentPodCliqueSetGenerationHash == *pcs.Status.CurrentGenerationHash) {
				pcsg.Status.UpdateRevision = labelRevision
			}
		}
	}
	pclqFQNsPendingUpdate := componentutils.GetPCLQsInPCSGPendingUpdate(pcsg, hashByClique, existingPCLQs)
	if len(pclqFQNsPendingUpdate) > 0 {
		logger.V(1).Info("Found PodCliques associated to PodCliqueScalingGroup pending update", "pclqFQNsPendingUpdate", pclqFQNsPendingUpdate)
		return
	}
	if componentutils.IsPCSGUpdateInProgress(pcsg) {
		logger.V(1).Info("PodCliqueScalingGroup is currently updating, cannot set PodCliqueSet CurrentGenerationHash yet")
		return
	}
	if pcs.Status.CurrentGenerationHash == nil {
		return
	}
	if !havePCSGPodCliquesConverged(pcs, pcsg, hashByClique, existingPCLQs) {
		return
	}
	pcsg.Status.CurrentPodCliqueSetGenerationHash = pcs.Status.CurrentGenerationHash
	if targetRevision := pcs.Status.UpdateRevision; targetRevision != "" &&
		(pcsg.Labels[apicommon.LabelPodCliqueSetRevision] == targetRevision || pcsg.Status.UpdateRevision == targetRevision) &&
		havePCSGPodCliquesReachedRevision(pcsg, existingPCLQs, targetRevision) {
		pcsg.Status.UpdateRevision = targetRevision
		pcsg.Status.CurrentRevision = targetRevision
	}
}

// havePCSGPodCliquesReachedRevision reports whether every expected member PodClique has converged to targetRevision.
func havePCSGPodCliquesReachedRevision(pcsg *grovecorev1beta1.PodCliqueScalingGroup, existingPCLQs []grovecorev1beta1.PodClique, targetRevision string) bool {
	if pcsg.Spec.Replicas == 0 || len(pcsg.Spec.CliqueNames) == 0 {
		return true
	}
	existingPCLQsByName := lo.SliceToMap(existingPCLQs, func(pclq grovecorev1beta1.PodClique) (string, grovecorev1beta1.PodClique) {
		return pclq.Name, pclq
	})
	for replicaIndex := range int(pcsg.Spec.Replicas) {
		rnr := apicommon.ResourceNameReplica{Name: pcsg.Name, Replica: replicaIndex}
		for _, cliqueName := range pcsg.Spec.CliqueNames {
			pclqName := apicommon.GeneratePodCliqueName(rnr, cliqueName)
			pclq, ok := existingPCLQsByName[pclqName]
			if !ok || k8sutils.IsResourceTerminating(pclq.ObjectMeta) || pclq.Status.CurrentRevision != targetRevision {
				return false
			}
		}
	}
	return true
}

// havePCSGPodCliquesConverged reports whether every expected PodClique in the
// PodCliqueScalingGroup has reconciled its template and generation hashes to the
// current PodCliqueSet spec.
func havePCSGPodCliquesConverged(pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup, hashByClique map[string]string, existingPCLQs []grovecorev1beta1.PodClique) bool {
	if pcs.Status.CurrentGenerationHash == nil {
		return false
	}
	expectedPCLQPodTemplateHashes := componentutils.GetPCLQTemplateHashes(pcsg, hashByClique)
	if len(expectedPCLQPodTemplateHashes) != int(pcsg.Spec.Replicas)*len(pcsg.Spec.CliqueNames) {
		return false
	}
	existingPCLQsByName := lo.SliceToMap(existingPCLQs, func(pclq grovecorev1beta1.PodClique) (string, grovecorev1beta1.PodClique) {
		return pclq.Name, pclq
	})
	for pclqName, expectedPodTemplateHash := range expectedPCLQPodTemplateHashes {
		pclq, ok := existingPCLQsByName[pclqName]
		if !ok || k8sutils.IsResourceTerminating(pclq.ObjectMeta) {
			return false
		}
		if pclq.Labels[apicommon.LabelPodTemplateHash] != expectedPodTemplateHash {
			return false
		}
		if pclq.Status.CurrentPodTemplateHash == nil || *pclq.Status.CurrentPodTemplateHash != expectedPodTemplateHash {
			return false
		}
		if pclq.Status.CurrentPodCliqueSetGenerationHash == nil || *pclq.Status.CurrentPodCliqueSetGenerationHash != *pcs.Status.CurrentGenerationHash {
			return false
		}
	}
	return true
}

// pruneStrayPCSGPCLQs drops children whose replica index is outside [0, Spec.Replicas) or whose FQN
// is not produced by Spec.CliqueNames at the kept indexes — strays left behind by scale-down or a
// clique-name change that would otherwise inflate replica/progress counters past the spec-derived
// totals. Mutates the input map in place (caller holds the only reference, fresh from grouping).
func pruneStrayPCSGPCLQs(pcsg *grovecorev1beta1.PodCliqueScalingGroup, pclqsPerPCSGReplica map[int][]grovecorev1beta1.PodClique) map[int][]grovecorev1beta1.PodClique {
	expectedReplicas := int(pcsg.Spec.Replicas)
	expectedFQNs := make(map[string]struct{}, expectedReplicas*len(pcsg.Spec.CliqueNames))
	for replicaIndex := range expectedReplicas {
		for _, cliqueName := range pcsg.Spec.CliqueNames {
			expectedFQNs[apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcsg.Name, Replica: replicaIndex}, cliqueName)] = struct{}{}
		}
	}
	for pcsgReplicaIndex, pclqs := range pclqsPerPCSGReplica {
		if pcsgReplicaIndex < 0 || pcsgReplicaIndex >= expectedReplicas {
			delete(pclqsPerPCSGReplica, pcsgReplicaIndex)
			continue
		}
		kept := slices.DeleteFunc(pclqs, func(p grovecorev1beta1.PodClique) bool {
			_, ok := expectedFQNs[p.Name]
			return !ok
		})
		if len(kept) == 0 {
			delete(pclqsPerPCSGReplica, pcsgReplicaIndex)
			continue
		}
		pclqsPerPCSGReplica[pcsgReplicaIndex] = kept
	}
	return pclqsPerPCSGReplica
}

// progressDeadlineForPCSG resolves the ProgressDeadline for the PodCliqueScalingGroup from its
// PodCliqueSet config. It is nil when no ProgressDeadline is configured.
func progressDeadlineForPCSG(pcs *grovecorev1beta1.PodCliqueSet, pcsg *grovecorev1beta1.PodCliqueScalingGroup) (*metav1.Duration, error) {
	pcsReplicaIndex, err := k8sutils.GetPodCliqueSetReplicaIndex(pcsg.ObjectMeta)
	if err != nil {
		return nil, err
	}
	pcsgConfig, ok := lo.Find(pcs.Spec.Template.PodCliqueScalingGroupConfigs, func(cfg grovecorev1beta1.PodCliqueScalingGroupConfig) bool {
		return apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex}, cfg.Name) == pcsg.Name
	})
	if !ok || pcsgConfig.RollingUpdate == nil {
		return nil, nil
	}
	return pcsgConfig.RollingUpdate.ProgressDeadline, nil
}

// isPCSGRollingUpdateInProgress reports whether the PodCliqueScalingGroup is under a rolling update.
func isPCSGRollingUpdateInProgress(pcsg *grovecorev1beta1.PodCliqueScalingGroup) bool {
	return pcsg.Status.UpdateProgress != nil && pcsg.Status.UpdateProgress.UpdateEndedAt == nil
}

// mutateUpdateInProgressCondition maintains LastProgressedAt and sets the UpdateInProgress
// condition. While a rolling update is in progress LastProgressedAt starts on the first reconcile and advances
// whenever UpdatedReplicas increases, and the condition is True (Progressing) or Unknown
// (ProgressDeadlineExceeded) when no progress has been made within ProgressDeadline. Otherwise, the
// LastProgressedAt is cleared and the condition is False (NoActiveUpdate).
func mutateUpdateInProgressCondition(pcsg *grovecorev1beta1.PodCliqueScalingGroup, originalStatus *grovecorev1beta1.PodCliqueScalingGroupStatus, progressDeadline *metav1.Duration) {
	now := metav1.Now()
	if isPCSGRollingUpdateInProgress(pcsg) {
		if pcsg.Status.UpdateProgress.LastProgressedAt == nil || pcsg.Status.UpdatedReplicas > originalStatus.UpdatedReplicas {
			pcsg.Status.UpdateProgress.LastProgressedAt = &now
		}
	} else if pcsg.Status.UpdateProgress != nil {
		pcsg.Status.UpdateProgress.LastProgressedAt = nil
	}

	newCondition := computeUpdateInProgressCondition(pcsg, progressDeadline, now)
	if k8sutils.HasConditionChanged(pcsg.Status.Conditions, newCondition) {
		meta.SetStatusCondition(&pcsg.Status.Conditions, newCondition)
	}
}

// computeUpdateInProgressCondition returns the UpdateInProgress condition for the PodCliqueScalingGroup
// based on whether a rolling update is in progress and whether it has progressed within ProgressDeadline.
func computeUpdateInProgressCondition(pcsg *grovecorev1beta1.PodCliqueScalingGroup, progressDeadline *metav1.Duration, now metav1.Time) metav1.Condition {
	if !isPCSGRollingUpdateInProgress(pcsg) {
		return metav1.Condition{
			Type:               constants.ConditionTypeUpdateInProgress,
			Status:             metav1.ConditionFalse,
			Reason:             constants.ConditionReasonNoActiveUpdate,
			Message:            "No rolling update is in progress",
			LastTransitionTime: now,
		}
	}
	if progressDeadline != nil && now.Sub(pcsg.Status.UpdateProgress.LastProgressedAt.Time) > progressDeadline.Duration {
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
