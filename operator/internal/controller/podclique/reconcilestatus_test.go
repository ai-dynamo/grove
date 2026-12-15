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
	"errors"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	internalconstants "github.com/ai-dynamo/grove/operator/internal/constants"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestMutateUpdatedReplica tests the mutateUpdatedReplica function across different PodClique states
func TestMutateCurrentHashesDuringReplicaRecreation(t *testing.T) {
	cases := []struct {
		name           string
		marker         string
		initialHash    *string
		active         bool
		missingPCSHash bool
		staleTemplate  bool
		unfinishedPods bool
		inFlight       bool
		wantAdvance    bool
	}{
		{name: "fresh S1 scale-out can bootstrap", marker: "current-generation-hash", wantAdvance: true},
		{name: "active S1 replacement can bootstrap", marker: "current-generation-hash", active: true, wantAdvance: true},
		{name: "frozen S0 cannot stamp S1 despite matching pod template", marker: "S0", initialHash: new("S0")},
		{name: "S0 with failed first status write cannot stamp S1", marker: "S0"},
		{name: "missing marker with recorded status is not proof of S1", initialHash: new("S0")},
		{name: "missing marker and status remains unknown"},
		{name: "active target must still carry S1 marker", marker: "S0", active: true},
		{name: "superseded marker cannot stamp current generation", marker: "older", initialHash: new("older")},
		{name: "missing PCS generation waits", marker: "current-generation-hash", missingPCSHash: true},
		{name: "S1 marker records the hash its owner wrote", marker: "current-generation-hash", staleTemplate: true, wantAdvance: true},
		{name: "S1 marker does not bypass pod completion", marker: "current-generation-hash", unfinishedPods: true},
		{name: "S1 marker does not bypass in-flight update", marker: "current-generation-hash", inFlight: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcs, pclq, expectedTemplate := newPodCliqueHashConvergenceFixture(t)
			pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true)}
			if tc.active {
				pcs.Status.UpdateProgress.CurrentlyUpdating = []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 0}}}
			}
			if tc.missingPCSHash {
				pcs.Status.CurrentGenerationHash = nil
			}
			pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash] = tc.marker
			pclq.Status.CurrentPodCliqueSetGenerationHash = tc.initialHash
			pclq.Status.Replicas = 2
			pclq.Status.UpdatedReplicas = 2
			if tc.staleTemplate {
				pclq.Labels[apicommon.LabelPodTemplateHash] = "stale"
			}
			if tc.unfinishedPods {
				pclq.Status.UpdatedReplicas = 1
			}
			if tc.inFlight {
				pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{UpdateStartedAt: metav1.Now()}
			}
			before := pclq.DeepCopy()
			require.NoError(t, mutateCurrentHashes(logr.Discard(), pcs, pclq))
			if tc.wantAdvance {
				assert.Equal(t, pcs.Status.CurrentGenerationHash, pclq.Status.CurrentPodCliqueSetGenerationHash)
				wantTemplate := expectedTemplate
				if tc.staleTemplate {
					wantTemplate = "stale"
				}
				assert.Equal(t, ptr.To(wantTemplate), pclq.Status.CurrentPodTemplateHash)
			} else {
				assert.Equal(t, before.Status, pclq.Status)
			}
		})
	}
}

func TestMutateUpdatedReplica(t *testing.T) {
	tests := []struct {
		name                    string
		pclq                    *grovecorev1beta1.PodClique
		existingPods            []*corev1.Pod
		expectedUpdatedReplicas int32
	}{
		{
			name: "rolling update in progress - count pods with new hash",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						PodTemplateHash: "new-hash-v2",
						UpdateStartedAt: metav1.Time{Time: time.Now()},
						UpdateEndedAt:   nil, // Still in progress
					},
					CurrentPodTemplateHash: ptr.To("old-hash-v1"),
				},
			},
			existingPods: []*corev1.Pod{
				// 3 pods updated to new version
				createPodWithHash("pod-1", "new-hash-v2"),
				createPodWithHash("pod-2", "new-hash-v2"),
				createPodWithHash("pod-3", "new-hash-v2"),
				// 7 pods still on old version
				createPodWithHash("pod-4", "old-hash-v1"),
				createPodWithHash("pod-5", "old-hash-v1"),
				createPodWithHash("pod-6", "old-hash-v1"),
				createPodWithHash("pod-7", "old-hash-v1"),
				createPodWithHash("pod-8", "old-hash-v1"),
				createPodWithHash("pod-9", "old-hash-v1"),
				createPodWithHash("pod-10", "old-hash-v1"),
			},
			expectedUpdatedReplicas: 3, // Only the 3 pods with new hash
		},
		{
			name: "update just completed - use UpdateProgress hash (edge case)",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						PodTemplateHash: "new-hash-v2",
						UpdateStartedAt: metav1.Time{Time: time.Now().Add(-5 * time.Minute)},
						UpdateEndedAt:   &metav1.Time{Time: time.Now()}, // Just completed
					},
					// CurrentPodTemplateHash not updated yet - still has old hash
					CurrentPodTemplateHash: ptr.To("old-hash-v1"),
				},
			},
			existingPods: []*corev1.Pod{
				// All pods updated to new version
				createPodWithHash("pod-1", "new-hash-v2"),
				createPodWithHash("pod-2", "new-hash-v2"),
				createPodWithHash("pod-3", "new-hash-v2"),
				createPodWithHash("pod-4", "new-hash-v2"),
				createPodWithHash("pod-5", "new-hash-v2"),
				createPodWithHash("pod-6", "new-hash-v2"),
				createPodWithHash("pod-7", "new-hash-v2"),
				createPodWithHash("pod-8", "new-hash-v2"),
				createPodWithHash("pod-9", "new-hash-v2"),
				createPodWithHash("pod-10", "new-hash-v2"),
			},
			expectedUpdatedReplicas: 10, // All 10 pods should be counted as updated
		},
		{
			name: "steady state - no rolling update",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress:         nil, // No rolling update
					CurrentPodTemplateHash: ptr.To("stable-hash"),
				},
			},
			existingPods: []*corev1.Pod{
				createPodWithHash("pod-1", "stable-hash"),
				createPodWithHash("pod-2", "stable-hash"),
				createPodWithHash("pod-3", "stable-hash"),
				createPodWithHash("pod-4", "stable-hash"),
				createPodWithHash("pod-5", "stable-hash"),
			},
			expectedUpdatedReplicas: 5, // All pods match current hash
		},
		{
			name: "never reconciled - empty hash",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress:         nil,
					CurrentPodTemplateHash: nil, // Never set
				},
			},
			existingPods: []*corev1.Pod{
				createPodWithHash("pod-1", "some-hash"),
				createPodWithHash("pod-2", "some-hash"),
			},
			expectedUpdatedReplicas: 0, // Should not count any pods when hash is unknown - no rolling update
		},
		{
			name: "mixed state - some pods match, some don't",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress:         nil,
					CurrentPodTemplateHash: ptr.To("current-hash"),
				},
			},
			existingPods: []*corev1.Pod{
				createPodWithHash("pod-1", "current-hash"),
				createPodWithHash("pod-2", "current-hash"),
				createPodWithHash("pod-3", "old-hash"),
				createPodWithHash("pod-4", "old-hash"),
				createPodWithHash("pod-5", "old-hash"),
			},
			expectedUpdatedReplicas: 2, // Only pods with current hash
		},
		{
			name: "desired metadata label overrides stale current status",
			pclq: &grovecorev1beta1.PodClique{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						apicommon.LabelPodTemplateHash: "desired-hash",
					},
				},
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress:         nil,
					CurrentPodTemplateHash: ptr.To("stale-hash"),
				},
			},
			existingPods: []*corev1.Pod{
				createPodWithHash("pod-1", "desired-hash"),
				createPodWithHash("pod-2", "stale-hash"),
			},
			expectedUpdatedReplicas: 1,
		},
		{
			name: "no pods exist",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					CurrentPodTemplateHash: ptr.To("some-hash"),
				},
			},
			existingPods:            []*corev1.Pod{},
			expectedUpdatedReplicas: 0,
		},
		{
			name: "rolling update progress exists but pods have different hash",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						PodTemplateHash: "target-hash",
						UpdateStartedAt: metav1.Time{Time: time.Now()},
					},
					CurrentPodTemplateHash: ptr.To("old-hash"),
				},
			},
			existingPods: []*corev1.Pod{
				createPodWithHash("pod-1", "completely-different-hash"),
				createPodWithHash("pod-2", "another-hash"),
			},
			expectedUpdatedReplicas: 0, // None match the target hash
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Call the function
			mutateUpdatedReplica(tt.pclq, tt.existingPods, nil)

			// Assert the result
			assert.Equal(t, tt.expectedUpdatedReplicas, tt.pclq.Status.UpdatedReplicas,
				"UpdatedReplicas should match expected value")
		})
	}
}

// TestMutateUpdatedScheduledReplicas checks that the new-hash scheduled Pod count is published on
// UpdateProgress only while an update is in progress.
func TestMutateUpdatedScheduledReplicas(t *testing.T) {
	t.Run("counts only new-hash scheduled Pods while an update is in progress", func(t *testing.T) {
		pclq := &grovecorev1beta1.PodClique{
			Status: grovecorev1beta1.PodCliqueStatus{
				UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{PodTemplateHash: "new-hash-v2"},
			},
		}
		existingPods := []*corev1.Pod{
			createPodWithHash("pod-1", "new-hash-v2"),
			createPodWithHash("pod-2", "new-hash-v2"),
			createPodWithHash("pod-3", "new-hash-v2"),
			createPodWithHash("pod-4", "old-hash-v1"),
		}
		// Two of the three new-hash Pods are scheduled, and an old-hash scheduled Pod must not be counted.
		scheduledPods := []*corev1.Pod{
			createPodWithHash("pod-1", "new-hash-v2"),
			createPodWithHash("pod-2", "new-hash-v2"),
			createPodWithHash("pod-4", "old-hash-v1"),
		}

		mutateUpdatedReplica(pclq, existingPods, scheduledPods)

		assert.Equal(t, int32(3), pclq.Status.UpdatedReplicas)
		assert.Equal(t, int32(2), pclq.Status.UpdateProgress.UpdatedScheduledReplicas)
	})

	t.Run("leaves UpdatedScheduledReplicas unset when no update is in progress", func(t *testing.T) {
		pclq := &grovecorev1beta1.PodClique{
			Status: grovecorev1beta1.PodCliqueStatus{CurrentPodTemplateHash: ptr.To("stable-hash")},
		}
		existingPods := []*corev1.Pod{createPodWithHash("pod-1", "stable-hash")}
		scheduledPods := []*corev1.Pod{createPodWithHash("pod-1", "stable-hash")}

		mutateUpdatedReplica(pclq, existingPods, scheduledPods)

		assert.Equal(t, int32(1), pclq.Status.UpdatedReplicas)
		assert.Nil(t, pclq.Status.UpdateProgress)
	})
}

// TestMutateLastScheduled verifies Status.LastScheduled is stamped on a fresh transition of the
// PodCliqueScheduled condition to True, is left unchanged while the PodClique stays scheduled, and
// advances when the PodClique is scheduled again after previously going unscheduled.
func TestMutateLastScheduled(t *testing.T) {
	schedCond := func(status metav1.ConditionStatus) []metav1.Condition {
		return []metav1.Condition{{Type: constants.ConditionTypePodCliqueScheduled, Status: status}}
	}
	earlier := metav1.NewTime(time.Now().Add(-time.Hour))

	tests := []struct {
		name           string
		originalStatus grovecorev1beta1.PodCliqueStatus
		currentStatus  grovecorev1beta1.PodCliqueStatus
		wantSet        bool
		wantAdvanced   bool
	}{
		{
			name:           "not scheduled before or now - stays nil",
			originalStatus: grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionFalse)},
			currentStatus:  grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionFalse)},
			wantSet:        false,
		},
		{
			name:           "transitions to scheduled this reconcile - sets LastScheduled",
			originalStatus: grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionFalse)},
			currentStatus:  grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionTrue)},
			wantSet:        true,
			wantAdvanced:   true,
		},
		{
			name:           "stays scheduled - does not change existing LastScheduled",
			originalStatus: grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionTrue)},
			currentStatus:  grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionTrue), LastScheduled: &earlier},
			wantSet:        true,
			wantAdvanced:   false,
		},
		{
			name:           "scheduled again after previously going unscheduled - advances LastScheduled",
			originalStatus: grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionFalse)},
			currentStatus:  grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionTrue), LastScheduled: &earlier},
			wantSet:        true,
			wantAdvanced:   true,
		},
		{
			name:           "already scheduled with no LastScheduled - backfills on upgrade",
			originalStatus: grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionTrue)},
			currentStatus:  grovecorev1beta1.PodCliqueStatus{Conditions: schedCond(metav1.ConditionTrue)},
			wantSet:        true,
			wantAdvanced:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pclq := &grovecorev1beta1.PodClique{Status: *tc.currentStatus.DeepCopy()}
			mutateLastScheduled(pclq, &tc.originalStatus)
			actual := pclq.Status.LastScheduled
			if !tc.wantSet {
				assert.Nil(t, actual)
				return
			}
			require.NotNil(t, actual)
			if tc.wantAdvanced {
				assert.True(t, actual.After(earlier.Time), "LastScheduled should be a newer time than the pre-existing value")
			} else {
				assert.Equal(t, earlier, *actual, "LastScheduled should be unchanged")
			}
		})
	}
}

// TestReconcileStatusConvergesWhenReadyPodMatchesDesiredHash covers the live
// latch where PCLQ metadata and the Ready pod already carry the desired
// pod-template hash, but Status.CurrentPodTemplateHash is stale and
// UpdateProgress is absent. UpdatedReplicas must be derived from the desired
// hash first so CurrentPodTemplateHash can advance in the same status pass.
func TestReconcileStatusConvergesWhenReadyPodMatchesDesiredHash(t *testing.T) {
	pcs, pclq, templateHash := newPodCliqueHashConvergenceFixture(t)
	pclq.UID = types.UID("pclq-uid")
	pclq.Generation = 2
	pclq.Spec = grovecorev1beta1.PodCliqueSpec{
		Replicas:     1,
		MinAvailable: ptr.To[int32](1),
	}
	pclq.Status = grovecorev1beta1.PodCliqueStatus{
		Replicas:                          1,
		ReadyReplicas:                     1,
		ScheduledReplicas:                 1,
		UpdatedReplicas:                   0,
		ObservedGeneration:                ptr.To[int64](2),
		CurrentPodTemplateHash:            ptr.To("stale-template-hash"),
		CurrentPodCliqueSetGenerationHash: ptr.To("old-generation-hash"),
	}
	pod := createReadyOwnedPodWithHash("ready-current-pod", pclq, templateHash)

	cl := testutils.SetupFakeClient(pcs, pclq, pod)
	r := &Reconciler{
		client:        cl,
		eventRecorder: record.NewFakeRecorder(1),
	}

	result := r.reconcileStatus(context.Background(), logr.Discard(), pclq)

	_, err := result.Result()
	require.NoError(t, err)
	updatedPCLQ := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Name: pclq.Name, Namespace: pclq.Namespace}, updatedPCLQ))
	assert.Equal(t, int32(1), updatedPCLQ.Status.UpdatedReplicas)
	assert.Equal(t, templateHash, *updatedPCLQ.Status.CurrentPodTemplateHash)
	assert.Equal(t, *pcs.Status.CurrentGenerationHash, *updatedPCLQ.Status.CurrentPodCliqueSetGenerationHash)
}

func TestReconcileStatusConvergesWhileReplacedPodIsTerminating(t *testing.T) {
	pcs, pclq, templateHash := newPodCliqueHashConvergenceFixture(t)
	pclq.UID = types.UID("pclq-uid")
	pclq.Generation = 1
	pclq.Spec = grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}
	pclq.Status = grovecorev1beta1.PodCliqueStatus{
		ObservedGeneration:                ptr.To[int64](1),
		CurrentPodTemplateHash:            ptr.To("stale-template-hash"),
		CurrentPodCliqueSetGenerationHash: ptr.To("old-generation-hash"),
	}
	readyPod := createReadyOwnedPodWithHash("replacement", pclq, templateHash)
	terminatingPod := createReadyOwnedPodWithHash("evicted", pclq, templateHash)
	terminatingPod.DeletionTimestamp = ptr.To(metav1.Now())
	terminatingPod.Finalizers = []string{"test.grove.io/retain"}

	cl := testutils.SetupFakeClient(pcs, pclq, readyPod, terminatingPod)
	r := &Reconciler{client: cl, eventRecorder: record.NewFakeRecorder(1)}

	result := r.reconcileStatus(context.Background(), logr.Discard(), pclq)
	_, err := result.Result()
	require.NoError(t, err)

	updated := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(pclq), updated))
	assert.Equal(t, int32(1), updated.Status.Replicas)
	assert.Equal(t, int32(1), updated.Status.ReadyReplicas)
	assert.Equal(t, int32(1), updated.Status.ScheduledReplicas)
	assert.Equal(t, int32(1), updated.Status.UpdatedReplicas)
	assert.Equal(t, ptr.To(templateHash), updated.Status.CurrentPodTemplateHash)
	assert.Equal(t, pcs.Status.CurrentGenerationHash, updated.Status.CurrentPodCliqueSetGenerationHash)
	// The hashes must converge while the evicted Pod remains in the API.
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(terminatingPod), &corev1.Pod{}))
}

// TestReconcileStatusRequeuesWithoutPatchWhenStatusUnchanged verifies that when a reconcile
// recomputes a status identical to what is already persisted, reconcileStatus skips the patch and
// returns without requesting a requeue. The periodic resync that recovers a stale status is applied
// by the top-level Reconcile, not by reconcileStatus.
func TestReconcileStatusRequeuesWithoutPatchWhenStatusUnchanged(t *testing.T) {
	pcs, pclq, templateHash := newPodCliqueHashConvergenceFixture(t)
	pclq.Generation = 1
	pclq.Spec = grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}
	pclq.Status = grovecorev1beta1.PodCliqueStatus{ObservedGeneration: ptr.To[int64](1)}
	pod := createReadyOwnedPodWithHash("ready-pod", pclq, templateHash)

	cl := testutils.NewTestClientBuilder().
		WithObjects(pcs, pclq, pod).
		WithStatusSubresource(pcs, pclq).
		WithIndex(&corev1.Pod{}, ".metadata.controller.uid", func(obj client.Object) []string {
			controllerRef := metav1.GetControllerOfNoCopy(obj)
			if controllerRef == nil {
				return nil
			}
			return []string{string(controllerRef.UID)}
		}).
		Build()
	r := &Reconciler{client: cl, eventRecorder: record.NewFakeRecorder(1)}

	// The first reconcile persists the computed status.
	first := r.reconcileStatus(context.Background(), logr.Discard(), pclq)
	require.False(t, first.HasErrors())

	// Re-fetch so the in-memory object matches what is persisted, then reconcile again. The mutators
	// recompute an identical status, so the equality guard skips the patch.
	refetched := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Name: pclq.Name, Namespace: pclq.Namespace}, refetched))
	rvBefore := refetched.ResourceVersion

	second := r.reconcileStatus(context.Background(), logr.Discard(), refetched)

	require.False(t, second.HasErrors())
	res, err := second.Result()
	require.NoError(t, err)
	assert.Zero(t, res.RequeueAfter, "an unchanged status reconcile should not requeue from reconcileStatus")

	// No patch was issued, so the resourceVersion is unchanged.
	after := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Name: pclq.Name, Namespace: pclq.Namespace}, after))
	assert.Equal(t, rvBefore, after.ResourceVersion, "no status patch should be issued when the status is unchanged")
}

// TestMutateCurrentHashesDoesNotAdvanceWhenTemplateHashIsStale verifies that
// mutateCurrentHashes refuses to advance CurrentPodTemplateHash or
// CurrentPodCliqueSetGenerationHash when the PodClique metadata label has not
// actually converged on the current PodCliqueSet template, even though the
// replica counts (Replicas == UpdatedReplicas) would superficially suggest it has.
func TestMutateCurrentHashesDoesNotAdvanceWhenTemplateHashIsStale(t *testing.T) {
	pcs, pclq, _ := newPodCliqueHashConvergenceFixture(t)
	pclq.Labels[apicommon.LabelPodTemplateHash] = "stale-template-hash"
	pclq.Status.CurrentPodTemplateHash = ptr.To("")
	pclq.Status.CurrentPodCliqueSetGenerationHash = ptr.To("old-generation-hash")
	pclq.Status.Replicas = 2
	pclq.Status.UpdatedReplicas = 2

	err := mutateCurrentHashes(logr.Discard(), pcs, pclq)

	require.NoError(t, err)
	assert.Equal(t, "", *pclq.Status.CurrentPodTemplateHash)
	assert.Equal(t, "old-generation-hash", *pclq.Status.CurrentPodCliqueSetGenerationHash)
}

// TestEmitAllScheduledReplicasLostIfNeeded covers the only explicit signal users have when a
// previously-running PodClique loses every scheduled pod. Gang termination is suppressed in
// that state, so this event must fire on the non-zero to zero transition (and only on that
// transition) for the regression to remain observable.
func TestEmitAllScheduledReplicasLostIfNeeded(t *testing.T) {
	tests := []struct {
		name              string
		originalScheduled int32
		nowScheduled      int32
		wantEvent         bool
	}{
		{name: "non-zero to zero emits event", originalScheduled: 3, nowScheduled: 0, wantEvent: true},
		{name: "zero to zero stays silent (initial startup)", originalScheduled: 0, nowScheduled: 0, wantEvent: false},
		{name: "non-zero to non-zero stays silent (partial regression handled by breach)", originalScheduled: 3, nowScheduled: 2, wantEvent: false},
		{name: "zero to non-zero stays silent (recovery)", originalScheduled: 0, nowScheduled: 3, wantEvent: false},
		{name: "stable non-zero stays silent (steady state)", originalScheduled: 3, nowScheduled: 3, wantEvent: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := record.NewFakeRecorder(2)
			r := &Reconciler{eventRecorder: recorder}
			pclq := &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{ScheduledReplicas: tt.nowScheduled},
			}

			r.emitAllScheduledReplicasLostIfNeeded(pclq, tt.originalScheduled)

			select {
			case ev := <-recorder.Events:
				if !tt.wantEvent {
					t.Fatalf("unexpected event: %s", ev)
				}
				assert.Contains(t, ev, "Warning", "event type should be Warning")
				assert.Contains(t, ev, internalconstants.ReasonAllScheduledReplicasLost, "event reason mismatch")
			default:
				if tt.wantEvent {
					t.Fatal("expected an event, got none")
				}
			}
		})
	}
}

// TestComputeMinAvailableBreachedConditionPartialScheduleRegression covers the
// behaviour where MinAvailableBreached must flip True whenever scheduledReplicas
// drops below MinAvailable. Both partial regression (0 < scheduled < min) and
// full regression to zero produce a breach; TerminationDelay is the natural
// debounce against transient startup flicker.
func TestComputeMinAvailableBreachedConditionPartialScheduleRegression(t *testing.T) {
	pastTransition := metav1.NewTime(time.Now().Add(-10 * time.Minute))

	tests := []struct {
		name                                                string
		pclq                                                *grovecorev1beta1.PodClique
		numPodsHavingAtleastOneContainerWithNonZeroExitCode int
		numPodsStartedButNotReady                           int
		wantStatus                                          metav1.ConditionStatus
		wantReason                                          string
	}{
		{
			name: "0 < scheduled < MinAvailable breaches",
			pclq: &grovecorev1beta1.PodClique{
				Spec: grovecorev1beta1.PodCliqueSpec{
					Replicas:     3,
					MinAvailable: ptr.To(int32(3)),
				},
				Status: grovecorev1beta1.PodCliqueStatus{
					ObservedGeneration: ptr.To(int64(1)),
					Replicas:           3,
					ScheduledReplicas:  1,
					ReadyReplicas:      1,
					Conditions: []metav1.Condition{
						{
							Type:               constants.ConditionTypePodCliqueScheduled,
							Status:             metav1.ConditionTrue,
							Reason:             constants.ConditionReasonSufficientScheduledPods,
							LastTransitionTime: pastTransition,
						},
						{
							Type:               constants.ConditionTypeMinAvailableBreached,
							Status:             metav1.ConditionFalse,
							Reason:             constants.ConditionReasonSufficientReadyPods,
							LastTransitionTime: pastTransition,
						},
					},
				},
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: constants.ConditionReasonScheduledReplicasBelowMinAvailable,
		},
		{
			// scheduled == 0 also breaches now. Gang termination is armed; the
			// downstream TerminationDelay (default 4h) gives the cluster a
			// window to schedule before the workload is recycled.
			name: "previously-healthy PCLQ loses all scheduled pods — breaches",
			pclq: &grovecorev1beta1.PodClique{
				Spec: grovecorev1beta1.PodCliqueSpec{
					Replicas:     2,
					MinAvailable: ptr.To(int32(2)),
				},
				Status: grovecorev1beta1.PodCliqueStatus{
					ObservedGeneration: ptr.To(int64(1)),
					Replicas:           2,
					ScheduledReplicas:  0,
					ReadyReplicas:      0,
					Conditions: []metav1.Condition{
						{
							Type:               constants.ConditionTypePodCliqueScheduled,
							Status:             metav1.ConditionTrue,
							Reason:             constants.ConditionReasonSufficientScheduledPods,
							LastTransitionTime: pastTransition,
						},
					},
				},
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: constants.ConditionReasonScheduledReplicasBelowMinAvailable,
		},
		{
			// A fresh PCLQ that has not yet scheduled any pods still breaches
			// under the always-breach rule. TerminationDelay (4h) is the grace
			// window: if pods schedule in time the breach resolves before any
			// termination action.
			name: "fresh PCLQ never scheduled — also breaches (TerminationDelay is the grace)",
			pclq: &grovecorev1beta1.PodClique{
				Spec: grovecorev1beta1.PodCliqueSpec{
					Replicas:     3,
					MinAvailable: ptr.To(int32(3)),
				},
				Status: grovecorev1beta1.PodCliqueStatus{
					ObservedGeneration: ptr.To(int64(1)),
					Replicas:           3,
					ScheduledReplicas:  0,
					ReadyReplicas:      0,
				},
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: constants.ConditionReasonScheduledReplicasBelowMinAvailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			condition := computeMinAvailableBreachedCondition(logr.Discard(), &grovecorev1beta1.PodCliqueSet{}, tt.pclq,
				tt.numPodsHavingAtleastOneContainerWithNonZeroExitCode,
				tt.numPodsStartedButNotReady)
			assert.Equal(t, constants.ConditionTypeMinAvailableBreached, condition.Type)
			assert.Equal(t, tt.wantStatus, condition.Status, "MinAvailableBreached status mismatch")
			assert.Equal(t, tt.wantReason, condition.Reason, "MinAvailableBreached reason mismatch")
		})
	}
}

// TestComputeMinAvailableBreachedConditionDisarmedForReplacement verifies that the condition is held at
// Unknown when the owning PCS replica participates in a PCS replica replacement, so gang termination is
// not acted upon while replacement drains the replica.
func TestComputeMinAvailableBreachedConditionDisarmedForReplacement(t *testing.T) {
	breachedPCLQ := func(pcsReplicaIndex string) *grovecorev1beta1.PodClique {
		return &grovecorev1beta1.PodClique{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "pcs-worker",
				Labels: map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: pcsReplicaIndex},
			},
			Spec: grovecorev1beta1.PodCliqueSpec{
				Replicas:     3,
				MinAvailable: ptr.To(int32(3)),
			},
			Status: grovecorev1beta1.PodCliqueStatus{
				ObservedGeneration: ptr.To(int64(1)),
				Replicas:           3,
				ScheduledReplicas:  0,
			},
		}
	}
	recreationPCS := func() *grovecorev1beta1.PodCliqueSet {
		return &grovecorev1beta1.PodCliqueSet{
			Status: grovecorev1beta1.PodCliqueSetStatus{
				UpdateProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
					RequiresReplicaRecreation: new(true),
					CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{
						ReplicaIndex: 2,
						Replacement:  &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 1},
					}},
				},
			},
		}
	}

	t.Run("source replica index is disarmed", func(t *testing.T) {
		condition := computeMinAvailableBreachedCondition(logr.Discard(), recreationPCS(), breachedPCLQ("2"), 0, 0)
		assert.Equal(t, metav1.ConditionUnknown, condition.Status)
		assert.Equal(t, constants.ConditionReasonUpdateInProgress, condition.Reason)
	})

	t.Run("target replica index is disarmed", func(t *testing.T) {
		condition := computeMinAvailableBreachedCondition(logr.Discard(), recreationPCS(), breachedPCLQ("1"), 0, 0)
		assert.Equal(t, metav1.ConditionUnknown, condition.Status)
	})

	t.Run("unrelated replica index still breaches", func(t *testing.T) {
		condition := computeMinAvailableBreachedCondition(logr.Discard(), recreationPCS(), breachedPCLQ("0"), 0, 0)
		assert.Equal(t, metav1.ConditionTrue, condition.Status)
		assert.Equal(t, constants.ConditionReasonScheduledReplicasBelowMinAvailable, condition.Reason)
	})

	testCases := []struct {
		name   string
		labels map[string]string
	}{
		{
			name: "missing replica index is disarmed only during recreation",
		},
		{
			name:   "empty replica index is disarmed only during recreation",
			labels: map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: ""},
		},
		{
			name:   "malformed replica index is disarmed only during recreation",
			labels: map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "not-an-index"},
		},
		{
			name:   "overflowing replica index is disarmed only during recreation",
			labels: map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "999999999999999999999999999999999999"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pclq := breachedPCLQ("0")
			pclq.Labels = tc.labels

			condition := computeMinAvailableBreachedCondition(logr.Discard(), recreationPCS(), pclq, 0, 0)
			assert.Equal(t, constants.ConditionTypeMinAvailableBreached, condition.Type)
			assert.Equal(t, metav1.ConditionUnknown, condition.Status, "unknown replica identity must disarm termination during recreation")
			assert.Equal(t, constants.ConditionReasonUpdateInProgress, condition.Reason)

			condition = computeMinAvailableBreachedCondition(logr.Discard(), &grovecorev1beta1.PodCliqueSet{}, pclq, 0, 0)
			assert.Equal(t, metav1.ConditionTrue, condition.Status, "ordinary breach handling must remain enabled outside recreation")
			assert.Equal(t, constants.ConditionReasonScheduledReplicasBelowMinAvailable, condition.Reason)
		})
	}
}

// TestReconcileStatusRequeuesOnConflict verifies that when the optimistic-locked status patch is
// rejected with a conflict, reconcileStatus requeues after ComponentSyncRetryInterval instead of
// surfacing a hard error. A conflict means the PodClique was written by a concurrent reconcile
// after this reconcile read it, so retrying against a fresher PodClique prevents a stale write
// from silently winning. See https://github.com/ai-dynamo/grove/issues/775.
func TestReconcileStatusRequeuesOnConflict(t *testing.T) {
	pcs, pclq, templateHash := newPodCliqueHashConvergenceFixture(t)
	pclq.Generation = 1
	pclq.Spec = grovecorev1beta1.PodCliqueSpec{
		Replicas:     1,
		MinAvailable: ptr.To[int32](1),
	}
	pclq.Status = grovecorev1beta1.PodCliqueStatus{ObservedGeneration: ptr.To[int64](1)}
	pod := createReadyOwnedPodWithHash("ready-pod", pclq, templateHash)

	conflict := apierrors.NewConflict(
		schema.GroupResource{Group: grovecorev1beta1.SchemeGroupVersion.Group, Resource: "podcliques"},
		pclq.Name, errors.New("object was modified"))
	cl := testutils.NewTestClientBuilder().
		WithObjects(pcs, pclq, pod).
		WithStatusSubresource(pcs, pclq).
		WithIndex(&corev1.Pod{}, ".metadata.controller.uid", func(obj client.Object) []string {
			controllerRef := metav1.GetControllerOfNoCopy(obj)
			if controllerRef == nil {
				return nil
			}
			return []string{string(controllerRef.UID)}
		}).
		RecordErrorForObjects(testutils.ClientMethodStatusPatch, conflict, client.ObjectKeyFromObject(pclq)).
		Build()
	r := &Reconciler{client: cl, eventRecorder: record.NewFakeRecorder(1)}

	result := r.reconcileStatus(context.Background(), logr.Discard(), pclq)

	require.False(t, result.HasErrors(), "a conflicting status patch must not surface as a reconcile error")
	res, err := result.Result()
	require.NoError(t, err)
	assert.Equal(t, internalconstants.ComponentSyncRetryInterval, res.RequeueAfter,
		"a conflicting status patch should requeue after ComponentSyncRetryInterval")
}

// TestMutateSelector verifies the /scale selector is published for standalone PodCliques (with or
// without ScaleConfig) and suppressed for PodCliques that belong to a PodCliqueScalingGroup,
// regardless of whether the PodClique itself has ScaleConfig set.
func TestMutateSelector(t *testing.T) {
	const (
		pcsName       = "test-pcs"
		standaloneFQN = "test-pcs-0-frontend"
		pcsgMemberFQN = "test-pcs-0-prefill-0-worker"
		pcsgName      = "test-pcs-0-prefill"
	)
	withScale := &grovecorev1beta1.AutoScalingConfig{MaxReplicas: 5}

	tests := []struct {
		name             string
		pclqName         string
		pcsgMemberLabel  string // empty == standalone
		scaleConfig      *grovecorev1beta1.AutoScalingConfig
		expectSelectorOK bool
	}{
		{name: "standalone, no ScaleConfig", pclqName: standaloneFQN, expectSelectorOK: true},
		{name: "standalone, with ScaleConfig", pclqName: standaloneFQN, scaleConfig: withScale, expectSelectorOK: true},
		{name: "PCSG member, no ScaleConfig", pclqName: pcsgMemberFQN, pcsgMemberLabel: pcsgName, expectSelectorOK: false},
		// PCSG members are scaled through the PCSG; their own ScaleConfig (if any) must not
		// resurrect the selector and re-expose them as an HPA target.
		{name: "PCSG member, with ScaleConfig", pclqName: pcsgMemberFQN, pcsgMemberLabel: pcsgName, scaleConfig: withScale, expectSelectorOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			labels := map[string]string{}
			if tt.pcsgMemberLabel != "" {
				labels[apicommon.LabelPodCliqueScalingGroup] = tt.pcsgMemberLabel
			}
			ownerKind := constants.KindPodCliqueSet
			if tt.pcsgMemberLabel != "" {
				ownerKind = constants.KindPodCliqueScalingGroup
			}
			pclq := &grovecorev1beta1.PodClique{
				ObjectMeta: metav1.ObjectMeta{
					Name:   tt.pclqName,
					Labels: labels,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
						Kind:       ownerKind,
						Controller: ptr.To(true),
					}},
				},
				Spec: grovecorev1beta1.PodCliqueSpec{ScaleConfig: tt.scaleConfig},
			}

			err := mutateSelector(pcsName, pclq)
			assert.NoError(t, err)
			if tt.expectSelectorOK {
				require.NotNil(t, pclq.Status.Selector, "selector should be populated")
				assert.Contains(t, *pclq.Status.Selector, apicommon.LabelPodClique+"="+pclq.Name)
			} else {
				assert.Nil(t, pclq.Status.Selector, "selector should not be populated for PCSG-member PCLQ")
			}
		})
	}
}

func TestMutateUpdateInProgressCondition(t *testing.T) {
	minutesAgo := func(m int) *metav1.Time {
		return ptr.To(metav1.NewTime(time.Now().Add(-time.Duration(m) * time.Minute)))
	}
	tests := []struct {
		description          string
		updateProgress       *grovecorev1beta1.PodCliqueUpdateProgress
		updatedReplicas      int32
		originalUpdated      int32
		progressDeadline     *metav1.Duration
		wantStatus           metav1.ConditionStatus
		wantReason           string
		wantLastProgressed   bool // whether LastProgressedAt should be set after the call
		wantProgressAdvanced bool // whether LastProgressedAt should be more recent than before the call
	}{
		{
			description:        "no update in progress",
			updateProgress:     nil,
			wantStatus:         metav1.ConditionFalse,
			wantReason:         constants.ConditionReasonNoActiveUpdate,
			wantLastProgressed: false,
		},
		{
			description:        "completed update clears LastProgressedAt",
			updateProgress:     &grovecorev1beta1.PodCliqueUpdateProgress{UpdateEndedAt: ptr.To(metav1.Now()), LastProgressedAt: minutesAgo(5)},
			wantStatus:         metav1.ConditionFalse,
			wantReason:         constants.ConditionReasonNoActiveUpdate,
			wantLastProgressed: false,
		},
		{
			description:          "first in-progress reconcile sets LastProgressedAt",
			updateProgress:       &grovecorev1beta1.PodCliqueUpdateProgress{UpdateStartedAt: metav1.Now()},
			wantStatus:           metav1.ConditionTrue,
			wantReason:           constants.ConditionReasonProgressing,
			wantLastProgressed:   true,
			wantProgressAdvanced: true,
		},
		{
			description:          "progress advances LastProgressedAt",
			updateProgress:       &grovecorev1beta1.PodCliqueUpdateProgress{LastProgressedAt: minutesAgo(5)},
			updatedReplicas:      2,
			originalUpdated:      1,
			wantStatus:           metav1.ConditionTrue,
			wantReason:           constants.ConditionReasonProgressing,
			wantLastProgressed:   true,
			wantProgressAdvanced: true,
		},
		{
			description:        "no progress within deadline stays Progressing and keeps LastProgressedAt",
			updateProgress:     &grovecorev1beta1.PodCliqueUpdateProgress{LastProgressedAt: minutesAgo(1)},
			updatedReplicas:    1,
			originalUpdated:    1,
			progressDeadline:   &metav1.Duration{Duration: 10 * time.Minute},
			wantStatus:         metav1.ConditionTrue,
			wantReason:         constants.ConditionReasonProgressing,
			wantLastProgressed: true,
		},
		{
			description:        "no progress past deadline is Unknown",
			updateProgress:     &grovecorev1beta1.PodCliqueUpdateProgress{LastProgressedAt: minutesAgo(10)},
			updatedReplicas:    1,
			originalUpdated:    1,
			progressDeadline:   &metav1.Duration{Duration: time.Minute},
			wantStatus:         metav1.ConditionUnknown,
			wantReason:         constants.ConditionReasonProgressDeadlineExceeded,
			wantLastProgressed: true,
		},
		{
			description:        "no deadline configured never goes Unknown",
			updateProgress:     &grovecorev1beta1.PodCliqueUpdateProgress{LastProgressedAt: minutesAgo(60)},
			updatedReplicas:    1,
			originalUpdated:    1,
			wantStatus:         metav1.ConditionTrue,
			wantReason:         constants.ConditionReasonProgressing,
			wantLastProgressed: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.description, func(t *testing.T) {
			pclq := &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdatedReplicas: tc.updatedReplicas,
					UpdateProgress:  tc.updateProgress,
				},
			}
			originalStatus := &grovecorev1beta1.PodCliqueStatus{UpdatedReplicas: tc.originalUpdated}
			before := metav1.Now()

			mutateUpdateInProgressCondition(pclq, originalStatus, tc.progressDeadline)

			cond := meta.FindStatusCondition(pclq.Status.Conditions, constants.ConditionTypeUpdateInProgress)
			require.NotNil(t, cond)
			assert.Equal(t, tc.wantStatus, cond.Status)
			assert.Equal(t, tc.wantReason, cond.Reason)
			if tc.updateProgress != nil {
				if tc.wantLastProgressed {
					require.NotNil(t, pclq.Status.UpdateProgress.LastProgressedAt)
					if tc.wantProgressAdvanced {
						assert.False(t, pclq.Status.UpdateProgress.LastProgressedAt.Before(&before), "LastProgressedAt should be advanced to now")
					}
				} else {
					assert.Nil(t, pclq.Status.UpdateProgress.LastProgressedAt)
				}
			}
		})
	}
}

// TestMutateCurrentHashesRevisionLifecycle verifies UpdateRevision and CurrentRevision transitions on PodClique.
func TestMutateCurrentHashesRevisionLifecycle(t *testing.T) {
	t.Run("bootstrap records UpdateRevision while pods roll out and CurrentRevision once converged", func(t *testing.T) {
		pcs, pclq, _ := newPodCliqueHashConvergenceFixture(t)
		pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash] = *pcs.Status.CurrentGenerationHash
		pclq.Labels[apicommon.LabelPodCliqueSetRevision] = "pcs-rev-a"
		pclq.Status.Replicas = 2
		pclq.Status.UpdatedReplicas = 1

		require.NoError(t, mutateCurrentHashes(logr.Discard(), pcs, pclq))
		assert.Equal(t, "pcs-rev-a", pclq.Status.UpdateRevision)
		assert.Empty(t, pclq.Status.CurrentRevision)

		pclq.Status.UpdatedReplicas = 2
		require.NoError(t, mutateCurrentHashes(logr.Discard(), pcs, pclq))
		assert.Equal(t, "pcs-rev-a", pclq.Status.UpdateRevision)
		assert.Equal(t, "pcs-rev-a", pclq.Status.CurrentRevision)
	})

	t.Run("active update preserves CurrentRevision until completed", func(t *testing.T) {
		pcs, pclq, templateHash := newPodCliqueHashConvergenceFixture(t)
		pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash] = *pcs.Status.CurrentGenerationHash
		pclq.Labels[apicommon.LabelPodCliqueSetRevision] = "pcs-rev-b"
		pclq.Status.Replicas = 2
		pclq.Status.UpdatedReplicas = 1
		pclq.Status.CurrentRevision = "pcs-rev-a"
		pclq.Status.UpdateRevision = "pcs-rev-b"
		pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{
			UpdateStartedAt:            metav1.Now(),
			PodCliqueSetGenerationHash: *pcs.Status.CurrentGenerationHash,
			PodTemplateHash:            templateHash,
		}

		require.NoError(t, mutateCurrentHashes(logr.Discard(), pcs, pclq))
		assert.Equal(t, "pcs-rev-b", pclq.Status.UpdateRevision)
		assert.Equal(t, "pcs-rev-a", pclq.Status.CurrentRevision)

		pclq.Status.UpdatedReplicas = 2
		pclq.Status.UpdateProgress.UpdateEndedAt = ptr.To(metav1.Now())
		require.NoError(t, mutateCurrentHashes(logr.Discard(), pcs, pclq))
		assert.Equal(t, "pcs-rev-b", pclq.Status.UpdateRevision)
		assert.Equal(t, "pcs-rev-b", pclq.Status.CurrentRevision)
	})

	t.Run("legacy completed update adopts revision label without restarting", func(t *testing.T) {
		pcs, pclq, templateHash := newPodCliqueHashConvergenceFixture(t)
		pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash] = *pcs.Status.CurrentGenerationHash
		pclq.Labels[apicommon.LabelPodCliqueSetRevision] = "pcs-rev-a"
		pclq.Status.Replicas = 2
		pclq.Status.UpdatedReplicas = 2
		pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{
			UpdateStartedAt:            metav1.Now(),
			UpdateEndedAt:              ptr.To(metav1.Now()),
			PodCliqueSetGenerationHash: *pcs.Status.CurrentGenerationHash,
			PodTemplateHash:            templateHash,
		}

		require.NoError(t, mutateCurrentHashes(logr.Discard(), pcs, pclq))
		assert.Equal(t, "pcs-rev-a", pclq.Status.UpdateRevision)
		assert.Equal(t, "pcs-rev-a", pclq.Status.CurrentRevision)
	})
}

func newPodCliqueHashConvergenceFixture(t *testing.T) (*grovecorev1beta1.PodCliqueSet, *grovecorev1beta1.PodClique, string) {
	t.Helper()
	template := &grovecorev1beta1.PodCliqueTemplateSpec{
		Name: "worker",
		Spec: grovecorev1beta1.PodCliqueSpec{
			PodSpec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "main", Image: "main:v1"}},
			},
		},
	}
	generationHash := "current-generation-hash"
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "pcs", Namespace: "default"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{template},
			},
		},
		Status: grovecorev1beta1.PodCliqueSetStatus{
			CurrentGenerationHash: ptr.To(generationHash),
		},
	}
	pclq := &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pcs-0-worker",
			Namespace: "default",
			Labels: map[string]string{
				apicommon.LabelPartOfKey:                "pcs",
				apicommon.LabelPodCliqueSetReplicaIndex: "0",
			},
		},
	}
	templateHash, err := componentutils.GetExpectedPCLQPodTemplateHash(pcs, pclq.ObjectMeta)
	require.NoError(t, err)
	pclq.Labels[apicommon.LabelPodTemplateHash] = templateHash
	return pcs, pclq, templateHash
}

// createPodWithHash creates a test pod with the specified template hash label
func createPodWithHash(name string, templateHash string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				apicommon.LabelPodTemplateHash: templateHash,
			},
		},
	}
}

func createReadyOwnedPodWithHash(name string, owner *grovecorev1beta1.PodClique, templateHash string) *corev1.Pod {
	pod := createPodWithHash(name, templateHash)
	pod.Namespace = owner.Namespace
	pod.Labels[apicommon.LabelPodClique] = owner.Name
	pod.OwnerReferences = []metav1.OwnerReference{
		*metav1.NewControllerRef(owner, grovecorev1beta1.SchemeGroupVersion.WithKind("PodClique")),
	}
	pod.Status.Conditions = []corev1.PodCondition{
		{
			Type:   corev1.PodScheduled,
			Status: corev1.ConditionTrue,
		},
		{
			Type:   corev1.PodReady,
			Status: corev1.ConditionTrue,
		},
	}
	return pod
}
