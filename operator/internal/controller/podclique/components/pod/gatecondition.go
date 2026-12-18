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

package pod

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/utils"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The scheduler owns PodScheduled. This condition only explains Grove's gate.
const schedulingGated corev1.PodConditionType = "grove.io/SchedulingGated"

// A zero gateHold means Grove can release the Pod.
type gateHold struct {
	reason  string
	message string
}

// appendGateConditionTask queues only changes. A waiting Pod is checked again
// every few seconds, so a steady hold must not write status or emit another event.
func (r _resource) appendGateConditionTask(tasks []utils.Task, pod *corev1.Pod, hold gateHold) []utils.Task {
	if pod.DeletionTimestamp != nil {
		return tasks
	}
	idx := -1
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == schedulingGated {
			idx = i
			break
		}
	}
	if idx < 0 && hold.reason == "" {
		return tasks
	}
	if idx >= 0 && hold.reason != "" {
		current := &pod.Status.Conditions[idx]
		if current.Status == corev1.ConditionTrue && current.Reason == hold.reason && current.Message == hold.message && !current.LastTransitionTime.IsZero() {
			return tasks
		}
	}
	return append(tasks, utils.Task{
		Name: "UpdateGateCondition-" + pod.Name,
		Fn: func(ctx context.Context) error {
			// Removal may have failed or been skipped by the slow start batch.
			if hold.reason == "" && hasPodGangSchedulingGate(pod) {
				return nil
			}
			return r.patchGateCondition(ctx, pod, idx, hold)
		},
	})
}

// Apply status changes after spec patches. A status conflict on one Pod must
// not stop the remaining Pods from being released.
func syncGateConditions(ctx context.Context, logger logr.Logger, tasks []utils.Task) error {
	// A Pod may have changed since the last read. Continue independent updates
	// on conflicts, but stop sending batches if the API server rejects writes.
	const batchSize = 8
	var errs []error
	for batch := range slices.Chunk(tasks, batchSize) {
		result := utils.RunConcurrentlyAndWait(ctx, logger, batch)
		if !result.HasErrors() {
			continue
		}
		errs = append(errs, result.GetAggregatedError())
		if slices.ContainsFunc(result.FailedTasks, func(f utils.FailedTask) bool { return !apierrors.IsConflict(f.Err) }) {
			break
		}
	}
	return groveerr.WrapError(errors.Join(errs...), errCodeUpdateGateCondition, component.OperationSync,
		"failed to update Pod scheduling gate conditions")
}

func (r _resource) patchGateCondition(ctx context.Context, pod *corev1.Pod, idx int, hold gateHold) error {
	updated := pod.DeepCopy()
	if hold.reason == "" {
		// The spec patch response may have a different condition order.
		updated.Status.Conditions = slices.DeleteFunc(updated.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == schedulingGated
		})
		if len(updated.Status.Conditions) == len(pod.Status.Conditions) {
			return nil
		}
	} else {
		condition := corev1.PodCondition{
			Type:               schedulingGated,
			Status:             corev1.ConditionTrue,
			Reason:             hold.reason,
			Message:            hold.message,
			LastTransitionTime: metav1.Now(),
		}
		if idx >= 0 {
			previous := pod.Status.Conditions[idx]
			if previous.Status == condition.Status && !previous.LastTransitionTime.IsZero() {
				condition.LastTransitionTime = previous.LastTransitionTime
			}
			updated.Status.Conditions[idx] = condition
		} else {
			updated.Status.Conditions = append(updated.Status.Conditions, condition)
		}
	}
	// Conditions merge by type. Reject a stale snapshot if another reconcile
	// has already released the gate or recorded this explanation.
	patch := client.StrategicMergeFrom(pod, client.MergeFromWithOptimisticLock{})
	if err := r.client.Status().Patch(ctx, updated, patch); err != nil {
		return client.IgnoreNotFound(fmt.Errorf("patch scheduling gate condition on Pod %s: %w", client.ObjectKeyFromObject(pod), err))
	}
	if hold.reason != "" && r.eventRecorder != nil {
		r.eventRecorder.Event(updated, corev1.EventTypeNormal, hold.reason, hold.message)
	}
	return nil
}
