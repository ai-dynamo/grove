// Copyright 2026 The Grove Authors.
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

package component

import (
	"context"
	"slices"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// CoherentReplacementBatchAnnotation stores the last committed coherent sub-step on its PodGangMap.
const CoherentReplacementBatchAnnotation = "grove.io/coherent-replacement-batch"

// ReasonRolloutStabilizing is the event reason for a rollout held by the minimum readiness window.
const ReasonRolloutStabilizing = "RolloutStabilizing"

// RolloutMinReadyDuration returns the configured wait for an automatic rolling update.
func RolloutMinReadyDuration(pcs *grovecorev1beta1.PodCliqueSet) time.Duration {
	if pcs == nil || pcs.Spec.UpdateStrategy == nil || ResolveUpdateStrategyType(pcs) == grovecorev1beta1.OnDeleteStrategy {
		return 0
	}
	return time.Duration(pcs.Spec.UpdateStrategy.MinReadySeconds) * time.Second
}

// PodReadySince returns the beginning of this Pod's current uninterrupted Ready interval.
func PodReadySince(pod *corev1.Pod) time.Time {
	if pod.DeletionTimestamp != nil {
		return time.Time{}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
			return condition.LastTransitionTime.Time
		}
	}
	return time.Time{}
}

// PCSGReplacementReadySince returns the latest of the member PodCliques' readiness thresholds.
func PCSGReplacementReadySince(ctx context.Context, cl client.Client, members []grovecorev1beta1.PodClique, expectedMembers int, gang string) (time.Time, error) {
	if len(members) != expectedMembers {
		return time.Time{}, nil
	}
	var readySince time.Time
	for i := range members {
		member := &members[i]
		if member.DeletionTimestamp != nil || (gang != "" && member.Labels[apicommon.LabelPodGang] != gang) {
			return time.Time{}, nil
		}
		pods, err := GetPCLQPods(ctx, cl, "", member)
		if err != nil {
			return time.Time{}, err
		}
		threshold := ReadyPodThresholdSince(pods, int(ptr.Deref(member.Spec.MinAvailable, 1)), member.Labels[apicommon.LabelPodTemplateHash], gang)
		if threshold.IsZero() {
			return time.Time{}, nil
		}
		if threshold.After(readySince) {
			readySince = threshold
		}
	}
	return readySince, nil
}

// ReadyPodThresholdSince finds when the required number of currently Ready replacement Pods
// had all become Ready. Extra Pods above the threshold need not be Ready. Using the oldest
// qualifying intervals gives a conservative answer even if the controller missed Pod events.
func ReadyPodThresholdSince(pods []*corev1.Pod, required int, templateHash, gang string) time.Time {
	if required <= 0 || templateHash == "" {
		return time.Time{}
	}
	readyTimes := make([]time.Time, 0, len(pods))
	for _, pod := range pods {
		if pod.Labels[apicommon.LabelPodTemplateHash] != templateHash || (gang != "" && pod.Labels[apicommon.LabelPodGang] != gang) {
			continue
		}
		if since := PodReadySince(pod); !since.IsZero() {
			readyTimes = append(readyTimes, since)
		}
	}
	if len(readyTimes) < required {
		return time.Time{}
	}
	slices.SortFunc(readyTimes, time.Time.Compare)
	return readyTimes[required-1]
}

// EarliestRolloutWait combines waits, with zero meaning no expiry to schedule.
func EarliestRolloutWait(current, next time.Duration) time.Duration {
	if current == 0 || (next > 0 && next < current) {
		return next
	}
	return current
}
