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
	"fmt"
	"slices"
	"time"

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

// Explaining a hold costs two status patches and an event per Pod. In a large
// PodCliqueSet those writes compete with the patches that release Pods, so Grove
// explains only the holds that outlast a normal rollout.
const gateHoldReportDelay = 30 * time.Second

// A zero gateHold means Grove can release the Pod.
type gateHold struct {
	reason  string
	message string
}

// released reports whether Grove can release the Pod.
func (h gateHold) released() bool { return h.reason == "" }

// matches reports whether cond already shows this hold.
func (h gateHold) matches(cond *corev1.PodCondition) bool {
	return cond != nil && cond.Status == corev1.ConditionTrue &&
		cond.Reason == h.reason && cond.Message == h.message && !cond.LastTransitionTime.IsZero()
}

// condition builds the Pod condition for this hold. It keeps the transition
// time of the previous condition, because the status stays True.
func (h gateHold) condition(previous *corev1.PodCondition, now metav1.Time) corev1.PodCondition {
	cond := corev1.PodCondition{
		Type:               schedulingGated,
		Status:             corev1.ConditionTrue,
		Reason:             h.reason,
		Message:            h.message,
		LastTransitionTime: now,
	}
	if previous != nil && previous.Status == cond.Status && !previous.LastTransitionTime.IsZero() {
		cond.LastTransitionTime = previous.LastTransitionTime
	}
	return cond
}

// findGateCondition returns the index and value of Grove's condition, or -1 and nil.
func findGateCondition(pod *corev1.Pod) (int, *corev1.PodCondition) {
	idx := slices.IndexFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == schedulingGated })
	if idx < 0 {
		return -1, nil
	}
	return idx, &pod.Status.Conditions[idx]
}

// appendGateConditionTask queues only changes. A waiting Pod is checked again
// every few seconds, so a steady hold must not write status or emit another event.
// The task calls retryLater if the Pod changed since it was read.
func (r _resource) appendGateConditionTask(tasks []utils.Task, pod *corev1.Pod, hold gateHold, retryLater func(*corev1.Pod)) []utils.Task {
	if pod.DeletionTimestamp != nil {
		return tasks
	}
	idx, current := findGateCondition(pod)
	if (hold.released() && current == nil) || (!hold.released() && hold.matches(current)) {
		return tasks
	}
	// The PodClique is requeued while a Pod is held, so a longer hold is recorded later.
	if current == nil && time.Since(pod.CreationTimestamp.Time) < gateHoldReportDelay {
		return tasks
	}
	return append(tasks, utils.Task{
		Name: "UpdateGateCondition-" + pod.Name,
		Fn: func(ctx context.Context) error {
			// Removal may have failed or been skipped by the slow start batch.
			if hold.released() && hasPodGangSchedulingGate(pod) {
				return nil
			}
			err := r.patchGateCondition(ctx, pod, idx, hold)
			if apierrors.IsConflict(err) {
				retryLater(pod)
				return nil
			}
			return err
		},
	})
}

// Apply status changes after spec patches, so that they never delay a release.
// Stop sending batches if the API server rejects writes.
func syncGateConditions(ctx context.Context, logger logr.Logger, tasks []utils.Task) error {
	const batchSize = 8
	for batch := range slices.Chunk(tasks, batchSize) {
		if result := utils.RunConcurrentlyAndWait(ctx, logger, batch); result.HasErrors() {
			return groveerr.WrapError(result.GetAggregatedError(), errCodeUpdateGateCondition, component.OperationSync,
				"failed to update Pod scheduling gate conditions")
		}
	}
	return nil
}

func (r _resource) patchGateCondition(ctx context.Context, pod *corev1.Pod, idx int, hold gateHold) error {
	updated := pod.DeepCopy()
	if hold.released() {
		// The spec patch response may have a different condition order.
		updated.Status.Conditions = slices.DeleteFunc(updated.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == schedulingGated
		})
		if len(updated.Status.Conditions) == len(pod.Status.Conditions) {
			return nil
		}
	} else if idx >= 0 {
		updated.Status.Conditions[idx] = hold.condition(&pod.Status.Conditions[idx], metav1.Now())
	} else {
		updated.Status.Conditions = append(updated.Status.Conditions, hold.condition(nil, metav1.Now()))
	}
	// Conditions merge by type. Reject a stale snapshot if another reconcile
	// has already released the gate or recorded this explanation.
	patch := client.StrategicMergeFrom(pod, client.MergeFromWithOptimisticLock{})
	if err := r.client.Status().Patch(ctx, updated, patch); err != nil {
		return client.IgnoreNotFound(fmt.Errorf("patch scheduling gate condition on Pod %s: %w", client.ObjectKeyFromObject(pod), err))
	}
	if !hold.released() && r.eventRecorder != nil {
		r.eventRecorder.Event(updated, corev1.EventTypeNormal, hold.reason, hold.message)
	}
	return nil
}
