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
	"fmt"
	"slices"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestPodGateConditionLifecycle(t *testing.T) {
	ctx := t.Context()
	gangName := podGangNameForEpoch(testTailEpoch)
	pod := gatedPod("worker", gangName)
	foreign := corev1.PodSchedulingGate{Name: "example.org/admission"}
	pod.Spec.SchedulingGates = append(pod.Spec.SchedulingGates, foreign)
	scheduled := corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonSchedulingGated}
	pod.Status.Conditions = []corev1.PodCondition{scheduled}
	cl := testutils.NewTestClientBuilder().WithObjects(pod).Build()
	recorder := record.NewFakeRecorder(8)
	r := _resource{client: cl, eventRecorder: recorder}
	key := client.ObjectKeyFromObject(pod)
	reconcile := func(held bool) {
		t.Helper()
		require.NoError(t, cl.Get(ctx, key, pod))
		skipped, err := r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), gateRemovalSnapshot([]*corev1.Pod{pod}, twoEpochPGM()))
		require.NoError(t, err)
		require.NoError(t, cl.Get(ctx, key, pod))
		assert.Equal(t, held, hasPodGangSchedulingGate(pod))
		if held {
			assert.Equal(t, []string{pod.Name}, skipped)
		} else {
			assert.Empty(t, skipped)
		}
		assert.Contains(t, pod.Spec.SchedulingGates, foreign)
		assert.Contains(t, pod.Status.Conditions, scheduled)
	}
	condition := func() *corev1.PodCondition {
		t.Helper()
		idx := slices.IndexFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool { return c.Type == schedulingGated })
		require.NotEqual(t, -1, idx)
		return &pod.Status.Conditions[idx]
	}
	checkHold := func(reason, detail string) {
		t.Helper()
		require.Len(t, pod.Status.Conditions, 2)
		cond := condition()
		assert.Equal(t, corev1.ConditionTrue, cond.Status)
		assert.Equal(t, reason, cond.Reason)
		assert.Contains(t, cond.Message, detail)
		assert.False(t, cond.LastTransitionTime.IsZero())
		require.Len(t, recorder.Events, 1)
		assert.Equal(t, "Normal "+reason+" "+cond.Message, <-recorder.Events)

		// Replaying the snapshot must not write status or repeat the event.
		version := pod.ResourceVersion
		reconcile(true)
		assert.Equal(t, version, pod.ResourceVersion)
		assert.Empty(t, recorder.Events)
	}

	reconcile(true)
	checkHold(constants.ReasonWaitingForPodGang, gangName)
	// A change of reason does not change the True status of the condition.
	since := metav1.NewTime(time.Unix(1700000000, 0))
	condition().LastTransitionTime = since
	require.NoError(t, cl.Status().Update(ctx, pod))
	tail := testutils.NewPodGangBuilder(gangName, testNamespace).
		WithLabels(map[string]string{apicommon.LabelEpoch: testTailEpoch}).
		WithPodGroupPods(testCliqueName, pod.Name).Build()
	require.NoError(t, cl.Create(ctx, tail))
	reconcile(true)
	checkHold(constants.ReasonWaitingForDependency, testAnchor0Epoch)
	assert.True(t, since.Equal(&condition().LastTransitionTime))

	anchor := testutils.NewPodGangBuilder(podGangNameForEpoch(testAnchor0Epoch), testNamespace).
		WithLabels(map[string]string{
			apicommon.LabelPartOfKey:                testPCSName,
			apicommon.LabelPodCliqueSetReplicaIndex: "0",
			apicommon.LabelEpoch:                    testAnchor0Epoch,
		}).WithLastScheduled().Build()
	require.NoError(t, cl.Create(ctx, anchor))
	reconcile(false)
	assert.Equal(t, []corev1.PodCondition{scheduled}, pod.Status.Conditions)
	assert.Empty(t, recorder.Events)
}

func TestPodGateCleanupRetriesAfterRelease(t *testing.T) {
	ctx := t.Context()
	name := podGangNameForEpoch(testAnchor0Epoch)
	pod := gatedPod("worker", name)
	pod.Status.Conditions = []corev1.PodCondition{{Type: schedulingGated, Status: corev1.ConditionTrue}}
	gang := testutils.NewPodGangBuilder(name, testNamespace).
		WithLabels(map[string]string{apicommon.LabelEpoch: testAnchor0Epoch}).
		WithPodGroupPods(testCliqueName, pod.Name).Build()
	key := client.ObjectKeyFromObject(pod)
	cl := testutils.NewTestClientBuilder().WithObjects(pod, gang).
		RecordErrorForObjectsNTimes(testutils.ClientMethodPatch, apierrors.NewConflict(corev1.Resource("pods"), pod.Name, nil), 1, key).
		RecordErrorForObjectsNTimes(testutils.ClientMethodStatusPatch, apierrors.NewTooManyRequests("busy", 1), 1, key).Build()
	r := _resource{client: cl}
	ss := gateRemovalSnapshot([]*corev1.Pod{pod}, twoEpochPGM())

	// A spec patch conflict must leave the explanation in place and report the Pod as still gated.
	skipped, err := r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), ss)
	require.NoError(t, err)
	require.Equal(t, []string{pod.Name}, skipped)
	require.NoError(t, cl.Get(ctx, key, pod))
	require.True(t, hasPodGangSchedulingGate(pod))
	require.Len(t, pod.Status.Conditions, 1)

	// The next spec patch succeeds, but the status patch is throttled.
	_, err = r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), ss)
	require.ErrorContains(t, err, "busy")
	require.NoError(t, cl.Get(ctx, key, pod))
	require.False(t, hasPodGangSchedulingGate(pod))
	require.Len(t, pod.Status.Conditions, 1)

	// No gated Pods remain, but the stale condition must still be removed.
	skipped, err = r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), ss)
	require.NoError(t, err)
	require.Empty(t, skipped)
	require.NoError(t, cl.Get(ctx, key, pod))
	assert.Empty(t, pod.Status.Conditions)
}

// A read failure for a different Pod must not strand an old hold on an ungated Pod.
func TestGateCleanupDuringPodGangReadFailure(t *testing.T) {
	ctx := t.Context()
	released := testutils.NewPodBuilder("released", testNamespace).
		WithCondition(corev1.PodCondition{Type: schedulingGated, Status: corev1.ConditionTrue}).Build()
	other := gatedPod("other", "other-gang")
	cl := testutils.NewTestClientBuilder().WithObjects(other, released).
		RecordErrorForObjects(testutils.ClientMethodGet, apierrors.NewServiceUnavailable("offline"),
			client.ObjectKey{Namespace: testNamespace, Name: "other-gang"}).Build()
	r := _resource{client: cl}
	ss := gateRemovalSnapshot([]*corev1.Pod{other, released}, twoEpochPGM())

	_, err := r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), ss)
	require.ErrorContains(t, err, "offline")
	require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(released), released))
	assert.Empty(t, released.Status.Conditions)
}

// No gated Pod is left to requeue the PodClique, so the conflict itself must do it.
func TestGateCleanupRetriesAfterConflict(t *testing.T) {
	ctx := t.Context()
	pod := testutils.NewPodBuilder("released", testNamespace).
		WithCondition(corev1.PodCondition{Type: schedulingGated, Status: corev1.ConditionTrue}).Build()
	key := client.ObjectKeyFromObject(pod)
	cl := testutils.NewTestClientBuilder().WithObjects(pod).
		RecordErrorForObjectsNTimes(testutils.ClientMethodStatusPatch, apierrors.NewConflict(corev1.Resource("pods"), pod.Name, nil), 1, key).Build()
	r := _resource{client: cl}

	for _, want := range [][]string{{pod.Name}, nil} {
		require.NoError(t, cl.Get(ctx, key, pod))
		pending, err := r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), gateRemovalSnapshot([]*corev1.Pod{pod}, twoEpochPGM()))
		require.NoError(t, err)
		assert.Equal(t, want, pending)
	}
	require.NoError(t, cl.Get(ctx, key, pod))
	assert.Empty(t, pod.Status.Conditions)
}

func TestGateConditionConflictDoesNotSuppressOtherHolds(t *testing.T) {
	ctx := t.Context()
	// Use enough Pods to span multiple status batches.
	builder := testutils.NewTestClientBuilder()
	var pods []*corev1.Pod
	for i := range 12 {
		pod := gatedPod(fmt.Sprintf("worker-%d", i), "missing")
		builder.WithObjects(pod)
		pods = append(pods, pod)
	}
	first := pods[0]
	cl := builder.RecordErrorForObjects(testutils.ClientMethodStatusPatch,
		apierrors.NewConflict(corev1.Resource("pods"), first.Name, nil), client.ObjectKeyFromObject(first)).Build()
	recorder := record.NewFakeRecorder(len(pods))
	r := _resource{client: cl, eventRecorder: recorder}
	ss := gateRemovalSnapshot(pods, twoEpochPGM())

	// Held Pods are pending, which requeues the PodClique without reporting an error.
	pending, err := r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), ss)
	require.NoError(t, err)
	require.Contains(t, pending, first.Name)
	require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(first), first))
	assert.Empty(t, first.Status.Conditions)
	for _, pod := range pods[1:] {
		require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(pod), pod))
		require.Len(t, pod.Status.Conditions, 1)
		assert.Equal(t, constants.ReasonWaitingForPodGang, pod.Status.Conditions[0].Reason)
	}
	assert.Len(t, recorder.Events, len(pods)-1)
}

// A stale Pod must neither fail the reconcile nor keep the remaining Pods gated.
func TestGateReleaseConflictDoesNotBlockOtherPods(t *testing.T) {
	ctx := t.Context()
	name := podGangNameForEpoch(testAnchor0Epoch)
	builder := testutils.NewTestClientBuilder()
	var pods []*corev1.Pod
	var names []string
	for i := range 4 {
		pod := gatedPod(fmt.Sprintf("worker-%d", i), name)
		builder.WithObjects(pod)
		pods = append(pods, pod)
		names = append(names, pod.Name)
	}
	stale := pods[0]
	cl := builder.WithObjects(testutils.NewPodGangBuilder(name, testNamespace).
		WithLabels(map[string]string{apicommon.LabelEpoch: testAnchor0Epoch}).
		WithPodGroupPods(testCliqueName, names...).Build()).
		RecordErrorForObjects(testutils.ClientMethodPatch,
			apierrors.NewConflict(corev1.Resource("pods"), stale.Name, nil), client.ObjectKeyFromObject(stale)).Build()
	r := _resource{client: cl}

	skipped, err := r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), gateRemovalSnapshot(pods, twoEpochPGM()))
	require.NoError(t, err)
	assert.Equal(t, []string{stale.Name}, skipped)
	for _, pod := range pods {
		require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(pod), pod))
		assert.Equal(t, pod.Name == stale.Name, hasPodGangSchedulingGate(pod), pod.Name)
	}
}

// Short holds are normal while a PodGang catches up with new Pods. They must not cost extra writes.
func TestGateConditionSkipsNewPods(t *testing.T) {
	ctx := t.Context()
	pod := gatedPod("worker", "missing")
	pod.CreationTimestamp = metav1.Now()
	cl := testutils.NewTestClientBuilder().WithObjects(pod).Build()
	recorder := record.NewFakeRecorder(1)
	r := _resource{client: cl, eventRecorder: recorder}
	reconcile := func() {
		t.Helper()
		require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(pod), pod))
		// The Pod must be reported as gated either way, so that the PodClique is requeued.
		skipped, err := r.checkAndRemovePodSchedulingGates(ctx, logr.Discard(), gateRemovalSnapshot([]*corev1.Pod{pod}, twoEpochPGM()))
		require.NoError(t, err)
		require.Equal(t, []string{pod.Name}, skipped)
		require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(pod), pod))
	}

	reconcile()
	assert.Empty(t, pod.Status.Conditions)
	assert.Empty(t, recorder.Events)

	pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-gateHoldReportDelay))
	require.NoError(t, cl.Update(ctx, pod))
	reconcile()
	require.Len(t, pod.Status.Conditions, 1)
	assert.Equal(t, constants.ReasonWaitingForPodGang, pod.Status.Conditions[0].Reason)
	assert.Len(t, recorder.Events, 1)
}
