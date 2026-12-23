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
	"strconv"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsgexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliquescalinggroup/expectations"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// updateWork categorizes a PodCliqueScalingGroup's replicas for a rolling update and captures the
// counts that drive the disruption budget and the completion check. A replica is a group of member
// PodCliques at a given index, and is Ready only when every member has at least MinAvailable Ready
// Pods.
type updateWork struct {
	// oldReplicaDisruptionInfos are the old-configuration replicas eligible for replacement, each with
	// its index and health state, ordered worst-off first at selection time.
	oldReplicaDisruptionInfos []componentutils.PCSGReplicaDisruptionInfo
	// existingReplicas is every present, non-terminating replica slot whose deletion has not already been
	// triggered: ready and not-ready, old-configuration and new-configuration. It anchors the disruption
	// budget to the live replica count rather than a readiness delta.
	existingReplicas int
	// newNotReadyReplicas is the number of new-configuration replicas that have not finished rolling out
	// and become Ready, or whose readiness duration has not elapsed. It is subtracted from the disruption budget so a
	// reconcile does not disrupt more than desired - effectiveMaxUnavailable allows.
	newNotReadyReplicas int
	// numUpdatedReadyReplicas is the number of replicas that are fully updated to the expected
	// configuration and Ready. The rolling update is complete only when this reaches the desired count.
	numUpdatedReadyReplicas int
	stabilizationWait       time.Duration
}

// isComplete reports whether every desired replica is fully updated and Ready.
func (uw *updateWork) isComplete(desiredReplicas int) bool {
	return uw.numUpdatedReadyReplicas == desiredReplicas
}

// processPendingUpdates advances the rolling update of a PodCliqueScalingGroup by one reconcile step.
//
// It replaces old-configuration replicas worst-off first (pending, then unavailable, then Ready), up to
// the disruption budget (see computeDisruptionBudget). The update completes only when the
// desired number of replicas are fully updated and Ready.
func (r _resource) processPendingUpdates(ctx context.Context, logger logr.Logger, sc *syncSnapshot) error {
	uw, err := r.computePendingUpdateWork(ctx, sc)
	if err != nil {
		return groveerr.WrapError(err,
			errCodeComputePendingPodCliqueScalingGroupUpdateWork,
			component.OperationSync,
			fmt.Sprintf("failed to compute pending update work for PodCliqueScalingGroup %v", client.ObjectKeyFromObject(sc.pcsg)))
	}

	desiredReplicas := int(sc.pcsg.Spec.Replicas)
	if uw.isComplete(desiredReplicas) {
		return r.markUpdateEnd(ctx, logger, sc.pcsg)
	}

	replicaIndicesToUpdate, err := selectReplicasToUpdate(sc, uw)
	if err != nil {
		if uw.stabilizationWait > 0 {
			message := fmt.Sprintf("Waiting %s for replacement replicas to stabilize", uw.stabilizationWait.Round(time.Second))
			r.eventRecorder.Event(sc.pcsg, corev1.EventTypeNormal, componentutils.ReasonRolloutStabilizing, message)
			return groveerr.NewRequeueAfter(component.OperationSync, message, uw.stabilizationWait)
		}
		return err
	}

	return r.deleteSelectedReplicasForUpdate(ctx, logger, sc, replicaIndicesToUpdate)
}

// selectReplicasToUpdate returns the old-configuration replicas that may be disrupted in this reconcile.
// It returns a requeue error when the disruption budget is exhausted or all remaining replacements are in flight.
func selectReplicasToUpdate(sc *syncSnapshot, uw *updateWork) ([]int, error) {
	// Bound disruption against the live replica count and the minimum that must stay available, not a
	// readiness delta, so the budget does not collapse to 0 when replicas are already unavailable.
	effectiveMaxUnavailable := componentutils.EffectiveMaxUnavailable(rollingUpdateConfigForPCSG(sc), componentutils.ResolveUpdateStrategyType(sc.pcs), lo.FromPtrOr(sc.pcsg.Spec.MinAvailable, 1))
	disruptionBudget := computeDisruptionBudget(uw.existingReplicas, int(sc.pcsg.Spec.Replicas), effectiveMaxUnavailable, uw.newNotReadyReplicas)
	if disruptionBudget <= 0 {
		return nil, groveerr.NewContinueReconcileAndRequeue(
			component.OperationSync,
			fmt.Sprintf("rolling update of PodCliqueScalingGroup %v has no disruption headroom this reconcile (availability minimum or in-flight replacements), re-queuing", client.ObjectKeyFromObject(sc.pcsg)),
		)
	}

	// Order old-configuration replicas worst-off first (pending, then unavailable, then Ready), with
	// ascending replica index within each state, via the shared disruption ordering helper.
	replicaIndicesToUpdate := componentutils.OrderPCSGReplicaIndicesForDisruption(uw.oldReplicaDisruptionInfos)
	if len(replicaIndicesToUpdate) == 0 {
		// Every old-configuration replica is an in-flight replacement. Requeue and wait for them to become Ready.
		return nil, groveerr.NewContinueReconcileAndRequeue(
			component.OperationSync,
			fmt.Sprintf("rolling update of PodCliqueScalingGroup %v waiting for in-flight replacement replicas to become Ready, requeuing", client.ObjectKeyFromObject(sc.pcsg)),
		)
	}
	replicaIndicesToUpdate = replicaIndicesToUpdate[:min(disruptionBudget, len(replicaIndicesToUpdate))]
	return replicaIndicesToUpdate, nil
}

// deleteSelectedReplicasForUpdate triggers deletion of the selected old-configuration replicas and requeues
// reconciliation to observe their replacements.
func (r _resource) deleteSelectedReplicasForUpdate(ctx context.Context, logger logr.Logger, sc *syncSnapshot, replicaIndicesToUpdate []int) error {
	replicaIndicesToUpdateStr := lo.Map(replicaIndicesToUpdate, func(index int, _ int) string {
		return strconv.Itoa(index)
	})
	logger.Info("triggering deletion of old-configuration replicas for rolling update", "replicaIndices", replicaIndicesToUpdate)
	deleteTasks, err := r.createDeleteTasks(logger, sc, replicaIndicesToUpdateStr, "deleting old-configuration replicas for rolling update")
	if err != nil {
		return err
	}
	if err := r.triggerDeletionOfPodCliques(ctx, logger, client.ObjectKeyFromObject(sc.pcsg), deleteTasks); err != nil {
		return err
	}
	return groveerr.NewContinueReconcileAndRequeue(
		component.OperationSync,
		fmt.Sprintf("deleted %d replica(s) for rolling update of PodCliqueScalingGroup %v, requeuing", len(replicaIndicesToUpdate), client.ObjectKeyFromObject(sc.pcsg)),
	)
}

// rollingUpdateConfigForPCSG returns the RollingUpdate configuration for the PodCliqueScalingGroup
// from its PodCliqueSet config, or nil when the config or the field is absent.
func rollingUpdateConfigForPCSG(sc *syncSnapshot) *grovecorev1beta1.RollingUpdateConfiguration {
	if sc.pcsgConfig == nil {
		return nil
	}
	return sc.pcsgConfig.RollingUpdate
}

// computeDisruptionBudget returns how many old-configuration replicas may be disrupted this reconcile.
// It is the live replica count minus the number that must stay available (desired -
// effectiveMaxUnavailable) minus the in-flight new-but-not-ready replicas, so it does not collapse to 0
// when replicas are already unavailable while still capping how many are taken down at once. It may be
// negative; callers treat a value <= 0 as no headroom.
func computeDisruptionBudget(existing, desired, effectiveMaxUnavailable, newNotReady int) int {
	return existing - (desired - effectiveMaxUnavailable) - newNotReady
}

// markUpdateEnd atomically records that the update ended and that the PCSG fully realized its target generation.
// Setting CurrentPodCliqueSetGenerationHash from UpdateProgress is safe only because reconcileInProgressUpdate
// first requeues when the PCSG update target differs from the current PCS generation. That guard ensures the
// completion checks were evaluated against the same generation recorded here; it must remain in place for every
// strategy that calls markUpdateEnd.
func (r _resource) markUpdateEnd(ctx context.Context, logger logr.Logger, pcsg *grovecorev1beta1.PodCliqueScalingGroup) error {
	patch := client.MergeFrom(pcsg.DeepCopy())

	pcsg.Status.UpdateProgress.UpdateEndedAt = ptr.To(metav1.Now())
	pcsg.Status.CurrentPodCliqueSetGenerationHash = ptr.To(pcsg.Status.UpdateProgress.PodCliqueSetGenerationHash)

	if err := r.client.Status().Patch(ctx, pcsg, patch); err != nil {
		return groveerr.WrapError(
			err,
			errCodeUpdateStatus,
			component.OperationSync,
			fmt.Sprintf("failed to mark end of rolling update in status of PodCliqueScalingGroup: %v", client.ObjectKeyFromObject(pcsg)),
		)
	}
	logger.Info("Marked the end of rolling update of PodCliqueScalingGroup")
	return groveerr.NewContinueReconcileAndRequeue(
		component.OperationSync,
		fmt.Sprintf("rolling update of PodCliqueScalingGroup %v has ended, requeuing for status convergence", client.ObjectKeyFromObject(pcsg)),
	)
}

// computePendingUpdateWork categorizes replicas by configuration and Ready state and records the
// counts that drive the disruption budget and the completion check.
func (r _resource) computePendingUpdateWork(ctx context.Context, ss *syncSnapshot) (*updateWork, error) {
	uw := &updateWork{}
	window := componentutils.MinReadyDuration(rollingUpdateConfigForPCSG(ss))
	now := time.Now()
	existingPCLQsByReplicaIndex, err := componentutils.GroupPCLQsByPCSGReplicaIndex(ss.existingPCLQs)
	if err != nil {
		return nil, err
	}
	pcsgexpectations.SyncPCSGReplicaDeleteExpectations(r.expectationsStore, ss.expectationsStoreKey, ss.existingPCLQs)
	for pcsgReplicaIndex := range int(ss.pcsg.Spec.Replicas) {
		memberPCLQs := existingPCLQsByReplicaIndex[pcsgReplicaIndex]

		// A replica with no PodCliques, all terminating, or whose disruption we already triggered
		// (delete expectation recorded, cache not yet caught up) is mid-replacement: not a live replica
		// and not a disruption candidate.
		if len(memberPCLQs) == 0 || allPodCliquesTerminating(memberPCLQs) || pcsgexpectations.HasPCSGReplicaDisruptionBeenTriggered(r.expectationsStore, ss.expectationsStoreKey, memberPCLQs) {
			continue
		}
		uw.existingReplicas++

		labeled, err := isReplicaLabeledWithExpectedHash(ss, memberPCLQs)
		if err != nil {
			return nil, err
		}
		state := componentutils.ComputePCSGReplicaState(memberPCLQs, len(ss.pcsg.Spec.CliqueNames))
		if !labeled {
			// Old configuration: a replacement candidate, recorded with its state for worst-off-first ordering.
			uw.oldReplicaDisruptionInfos = append(uw.oldReplicaDisruptionInfos, componentutils.PCSGReplicaDisruptionInfo{
				Index: pcsgReplicaIndex,
				State: state,
			})
			continue
		}

		// Completion uses confirmed rollout and current readiness. Budget eligibility additionally
		// requires the readiness duration, without adding a wait at PCS replica handoff.
		if isReplicaUpdated(ss, pcsgReplicaIndex, memberPCLQs) && state == componentutils.PCSGReplicaStateReady {
			uw.numUpdatedReadyReplicas++
			if window <= 0 {
				continue
			}
			observation, err := componentutils.ObservePCSGReplicaReadiness(ctx, r.client, ss.pcs, ss.pcsg, pcsgReplicaIndex, memberPCLQs, "", now)
			if err != nil {
				return nil, err
			}
			if since := componentutils.ReplicaReadySince(observation); !since.IsZero() {
				remaining := since.Add(window).Sub(now)
				if remaining <= 0 {
					continue
				}
				uw.stabilizationWait = componentutils.EarliestRolloutWait(uw.stabilizationWait, remaining)
			}
		}
		uw.newNotReadyReplicas++
	}
	return uw, nil
}

// isReplicaLabeledWithExpectedHash reports whether every member PodClique carries the expected pod
// template hash label, i.e. the replica already holds the new configuration. This is the old-vs-new
// discriminator and is intentionally label-only: a freshly recreated replica carries the label
// immediately while its status hashes lag, so a status-based check would misclassify it as old and
// re-disrupt it. It returns ErrMissingPodTemplateHashLabel when a member is missing the label, since a
// managed PodClique must always carry it and its absence is a malformed state, not an old replica.
func isReplicaLabeledWithExpectedHash(sc *syncSnapshot, members []grovecorev1beta1.PodClique) (bool, error) {
	for _, pclq := range members {
		podTemplateHash, ok := pclq.Labels[apicommon.LabelPodTemplateHash]
		if !ok {
			return false, groveerr.ErrMissingPodTemplateHashLabel
		}
		if podTemplateHash != sc.expectedPCLQPodTemplateHashMap[pclq.Name] {
			return false, nil
		}
	}
	return true, nil
}

// isReplicaUpdated reports whether an already labeled replica has confirmed its rollout: every expected
// member exists and its status reports the expected pod template and PodCliqueSet generation with at
// least MinAvailable updated Pods. Call only for replicas isReplicaLabeledWithExpectedHash accepts.
func isReplicaUpdated(sc *syncSnapshot, replicaIndex int, members []grovecorev1beta1.PodClique) bool {
	if len(sc.expectedPCLQFQNsPerPCSGReplica[replicaIndex]) != len(members) {
		return false
	}
	return lo.EveryBy(members, func(pclq grovecorev1beta1.PodClique) bool {
		expectedPodTemplateHash := sc.expectedPCLQPodTemplateHashMap[pclq.Name]
		return expectedPodTemplateHash != "" &&
			pclq.Status.CurrentPodTemplateHash != nil && *pclq.Status.CurrentPodTemplateHash == expectedPodTemplateHash &&
			sc.pcs.Status.CurrentGenerationHash != nil &&
			pclq.Status.CurrentPodCliqueSetGenerationHash != nil && *pclq.Status.CurrentPodCliqueSetGenerationHash == *sc.pcs.Status.CurrentGenerationHash &&
			pclq.Status.UpdatedReplicas >= *pclq.Spec.MinAvailable
	})
}

// isReplicaUpdatedAndReady reports whether a PodCliqueScalingGroup replica has fully rolled to the
// expected configuration and is Ready: every member carries the expected pod template hash, its
// rollout is confirmed (status hashes and MinAvailable updated Pods), and the replica is Ready. It
// backs the coherent-update convergence check, which must not end an update while any replica is on a
// superseded revision or not yet Ready.
func isReplicaUpdatedAndReady(sc *syncSnapshot, replicaIndex int, members []grovecorev1beta1.PodClique) bool {
	labeled, err := isReplicaLabeledWithExpectedHash(sc, members)
	if err != nil || !labeled {
		return false
	}
	return isReplicaUpdated(sc, replicaIndex, members) && componentutils.ComputePCSGReplicaState(members, len(sc.pcsg.Spec.CliqueNames)) == componentutils.PCSGReplicaStateReady
}

// allPodCliquesTerminating reports whether every member PodClique of a replica is terminating.
func allPodCliquesTerminating(pcsgReplicaPCLQs []grovecorev1beta1.PodClique) bool {
	return lo.EveryBy(pcsgReplicaPCLQs, func(pclq grovecorev1beta1.PodClique) bool {
		return k8sutils.IsResourceTerminating(pclq.ObjectMeta)
	})
}
