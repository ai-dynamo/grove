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
	"time"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	corev1 "k8s.io/api/core/v1"
)

// ReasonRolloutStabilizing identifies a wait for replacement budget eligibility.
const ReasonRolloutStabilizing = "RolloutStabilizing"

// MinReadyDuration returns a component's additional readiness interval.
func MinReadyDuration(config *grovecorev1beta1.RollingUpdateConfiguration) time.Duration {
	if config == nil || config.MinReadyDuration == nil {
		return 0
	}
	return max(0, config.MinReadyDuration.Duration)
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

// EarliestRolloutWait combines waits, with zero meaning no expiry to schedule.
func EarliestRolloutWait(current, next time.Duration) time.Duration {
	if current == 0 || (next > 0 && next < current) {
		return next
	}
	return current
}
