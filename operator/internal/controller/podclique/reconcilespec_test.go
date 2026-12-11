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
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsreplicacomponent "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podcliquesetreplica"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/tools/record"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// TestReconcileSpecLastErrors verifies error recovery, failed clearing, and steady-state writes.
func TestReconcileSpecLastErrors(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").Build()
	pclq := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "worker", pcs.Namespace, 0).Build()
	pclq.Finalizers = []string{apiconstants.FinalizerPodClique}
	pclq.Generation = 3
	pclq.Status.ObservedGeneration = new(int64(3))
	pclq.Status.UpdatedReplicas = 2
	wantStatus := pclq.Status.DeepCopy()

	var clearErr error
	var statusPatches int
	cl := interceptor.NewClient(testutils.SetupFakeClient(pcs, pclq), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cl client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			statusPatches++
			if clearErr != nil && len(obj.(*grovecorev1beta1.PodClique).Status.LastErrors) == 0 {
				return clearErr
			}
			return cl.SubResource(subResource).Patch(ctx, obj, patch, opts...)
		},
	})
	operator := &reconcileSpecTestOperator{}
	registry := component.NewOperatorRegistry[grovecorev1beta1.PodClique, component.EmptyState, component.NoResult]()
	for _, kind := range getOrderedKindsForSync() {
		registry.Register(kind, operator)
	}
	r := &Reconciler{
		client:                  cl,
		operatorRegistry:        registry,
		reconcileStatusRecorder: ctrlcommon.NewReconcileErrorRecorder(cl),
	}
	firstFailure := &groveerr.GroveError{
		Code: "ERR_TEST_SYNC", Operation: component.OperationSync,
		Message: "first attempt failed", ObservedAt: time.Unix(100, 0).UTC(),
	}
	retryFailure := &groveerr.GroveError{
		Code: "ERR_TEST_RETRY", Operation: component.OperationSync,
		Message: "retry failed", ObservedAt: time.Unix(200, 0).UTC(),
	}
	clearFailure := errors.New("status patch failed")

	// These are consecutive attempts on the same resource, not independent test cases.
	for _, attempt := range []struct {
		name        string
		syncErr     error
		clearErr    error
		wantPatches int
	}{
		{name: "records failure", syncErr: firstFailure, wantPatches: 1},
		{name: "records a failing retry", syncErr: retryFailure, wantPatches: 1},
		{name: "clears errors after success", wantPatches: 1},
		{name: "records another failure", syncErr: firstFailure, wantPatches: 1},
		{name: "returns a failed clear without losing stored errors", clearErr: clearFailure, wantPatches: 1},
		{name: "retries clearing errors", wantPatches: 1},
		{name: "skips clearing an empty list"},
	} {
		operator.err = attempt.syncErr
		clearErr = attempt.clearErr
		statusPatches = 0
		fresh := &grovecorev1beta1.PodClique{}
		require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pclq), fresh))

		step := r.reconcileSpec(t.Context(), logr.Discard(), fresh)

		_, err := step.Result()
		switch {
		case attempt.syncErr != nil:
			require.ErrorIs(t, err, attempt.syncErr, attempt.name)
			wantStatus.LastErrors = groveerr.MapToLastErrors(step.GetErrors())
		case attempt.clearErr != nil:
			require.ErrorIs(t, err, attempt.clearErr, attempt.name)
		default:
			require.NoError(t, err, attempt.name)
			wantStatus.LastErrors = nil
		}
		assert.Equal(t, err != nil, step.NeedsRequeue(), attempt.name)
		assert.Equal(t, err != nil, ctrlcommon.ShortCircuitReconcileFlow(step), attempt.name)
		stored := &grovecorev1beta1.PodClique{}
		require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pclq), stored))
		if diff := cmp.Diff(*wantStatus, stored.Status); diff != "" {
			t.Errorf("%s: persisted status mismatch (-want +got):\n%s", attempt.name, diff)
		}
		assert.Equal(t, attempt.wantPatches, statusPatches, attempt.name)
	}
}

type reconcileSpecTestOperator struct {
	component.Operator[grovecorev1beta1.PodClique, component.EmptyState, component.NoResult]
	err error
}

func (o *reconcileSpecTestOperator) Sync(context.Context, logr.Logger, *grovecorev1beta1.PodClique, *component.EmptyState) (component.NoResult, error) {
	return component.NoResult{}, o.err
}

// TestProcessUpdateAfterLegacyPCSReconciliation exercises the real PCS replica component and PCLQ
// update processing. Initializing scheduling metadata or finishing a legacy update must not cause a
// later format-only identity change that starts another child update.
func TestProcessUpdateAfterLegacyPCSReconciliation(t *testing.T) {
	t.Parallel()
	// This is the released workload hash for the worker template below, pinned in the replica hash tests.
	const legacyHash = "58fdfc6fb659d4f6c595"
	startedAt := metav1.NewTime(time.Unix(100, 0).UTC())
	tests := []struct {
		name     string
		progress *grovecorev1beta1.PodCliqueSetUpdateProgress
	}{
		{name: "idle legacy PCS"},
		{name: "completed legacy update", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: startedAt, UpdateEndedAt: &startedAt}},
		{name: "active legacy update finishes without later conversion", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
			UpdateStartedAt:   startedAt,
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, UpdateStartedAt: startedAt}},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithReplicas(1).WithObservedGeneration(new(int64(1))).WithTerminationDelay(time.Minute).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(3).WithMinAvailable(2).Build()).
				WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}).
				WithPodCliqueSetGenerationHash(new(legacyHash)).WithUpdateProgress(tc.progress.DeepCopy()).Build()
			podTemplateHash := componentutils.ComputePCLQPodTemplateHash(pcs.Spec.Template.Cliques[0], pcs.Spec.Template.PriorityClassName)
			pclq := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "worker", pcs.Namespace, 0).
				WithReplicas(3).WithMinAvailable(2).
				WithLabels(map[string]string{apicommon.LabelPodTemplateHash: podTemplateHash, apicommon.LabelPodCliqueSetGenerationHash: legacyHash}).
				WithOptions(func(pclq *grovecorev1beta1.PodClique) {
					pclq.Status.CurrentPodCliqueSetGenerationHash = new(legacyHash)
					pclq.Status.CurrentPodTemplateHash = new(podTemplateHash)
					pclq.Status.UpdatedReplicas = 3
					pclq.Status.ReadyReplicas = 3
				}).Build()
			cl := testutils.SetupFakeClient(pcs, pclq)
			generationExpectations := &pcsexpectations.GenerationHashes{}
			replicaOperator := pcsreplicacomponent.New(cl, record.NewFakeRecorder(20), &pcsexpectations.ScalingProgress{},
				&pcsexpectations.CurrentlyUpdating{}, generationExpectations, clocktesting.NewFakeClock(time.Unix(1000, 0).UTC()))
			pclqReconciler := &Reconciler{client: cl}
			for pass := range 3 {
				freshPCS := &grovecorev1beta1.PodCliqueSet{}
				require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), freshPCS))
				require.True(t, generationExpectations.ClearIfSatisfied(freshPCS.ObjectMeta, freshPCS.Status.CurrentGenerationHash, freshPCS.Status.AppliedSchedulingConfigurationHash, freshPCS.Status.UpdateRevision))

				syncResult, err := replicaOperator.Sync(t.Context(), logr.Discard(), freshPCS, &pcssync.State{})

				if pass == 0 || (pass == 1 && tc.progress != nil && tc.progress.UpdateEndedAt == nil) {
					require.NoError(t, err)
					assert.Equal(t, pcssync.Result{RequeueAfter: new(constants.InformerCacheSyncRetryInterval), StopAndRequeue: true}, syncResult)
				} else {
					require.NoError(t, err)
				}
				assert.Equal(t, new(legacyHash), freshPCS.Status.CurrentGenerationHash, "pass %d must preserve legacy identity", pass)
				if pass > 0 && tc.progress != nil {
					require.NotNil(t, freshPCS.Status.UpdateProgress.UpdateEndedAt)
					assert.True(t, startedAt.Equal(&freshPCS.Status.UpdateProgress.UpdateStartedAt), "the original start time must be preserved")
				}
				freshPCLQ := &grovecorev1beta1.PodClique{}
				require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pclq), freshPCLQ))

				result := pclqReconciler.processUpdate(t.Context(), logr.Discard(), freshPCLQ)

				require.Empty(t, result.GetErrors())
				assert.False(t, result.NeedsRequeue(), "unchanged legacy identity must not initialize a child update")
				storedPCLQ := &grovecorev1beta1.PodClique{}
				require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pclq), storedPCLQ))
				assert.Nil(t, storedPCLQ.Status.UpdateProgress)
				assert.Equal(t, new(legacyHash), storedPCLQ.Status.CurrentPodCliqueSetGenerationHash)
			}
		})
	}
}

// TestShouldCheckPendingUpdatesForPCLQ verifies that standalone PCLQs can
// evaluate their own update state when the owning PCS has a current generation,
// even before a PCS replica is actively selected for rolling update.
func TestShouldCheckPendingUpdatesForPCLQ(t *testing.T) {
	replicas := int32(1)
	minAvailable := int32(1)
	tests := []struct {
		// Test case description
		name                string
		pcsUpdateProgress   *grovecorev1beta1.PodCliqueSetUpdateProgress
		pclqPCSReplicaIndex int32
		pcsgOwned           bool
		// expected is the expected result
		expected bool
	}{
		{
			name:                "standalone_without_pcs_update_progress",
			pclqPCSReplicaIndex: 0,
			expected:            true,
		},
		{
			name: "standalone_matching_active_pcs_replica",
			pcsUpdateProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
			},
			pclqPCSReplicaIndex: 0,
			expected:            true,
		},
		{
			name: "standalone_matching_second_active_pcs_replica",
			pcsUpdateProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}, {ReplicaIndex: 1}},
			},
			pclqPCSReplicaIndex: 1,
			expected:            true,
		},
		{
			name:                "standalone_active_pcs_update_without_selected_replica",
			pcsUpdateProgress:   &grovecorev1beta1.PodCliqueSetUpdateProgress{},
			pclqPCSReplicaIndex: 0,
			expected:            false,
		},
		{
			name: "standalone_nonmatching_active_pcs_replica",
			pcsUpdateProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 1}},
			},
			pclqPCSReplicaIndex: 0,
			expected:            false,
		},
		{
			name:                "pcsg_owned_pclq",
			pclqPCSReplicaIndex: 0,
			pcsgOwned:           true,
			expected:            false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcsUID := uuid.NewUUID()
			pcsBuilder := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
				WithReplicas(2).
				WithPodCliqueParameters("worker", 1, nil).
				WithPodCliqueSetGenerationHash(ptr.To("current-hash"))
			if tc.pcsUpdateProgress != nil {
				pcsBuilder.WithUpdateProgress(tc.pcsUpdateProgress)
			}
			if tc.pcsgOwned {
				pcsBuilder.WithPodCliqueScalingGroupConfig(grovecorev1beta1.PodCliqueScalingGroupConfig{
					Name:         "group",
					CliqueNames:  []string{"worker"},
					Replicas:     &replicas,
					MinAvailable: &minAvailable,
				})
			}
			pcs := pcsBuilder.Build()
			pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, tc.pclqPCSReplicaIndex).Build()
			if tc.pcsgOwned {
				pclq = testutils.NewPCSGPodCliqueBuilder(testPCSName+"-0-worker-0", testNamespace, testPCSName, "group", 0, 0).Build()
			}

			result, err := shouldCheckPendingUpdatesForPCLQ(logr.Discard(), pcs, pclq)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestGetOrderedKindsForSync tests the getOrderedKindsForSync function
func TestGetOrderedKindsForSync(t *testing.T) {
	kinds := getOrderedKindsForSync()
	assert.Equal(t, 2, len(kinds))
	assert.Equal(t, component.KindResourceClaim, kinds[0], "ResourceClaim must be synced before Pod")
	assert.Equal(t, component.KindPod, kinds[1])
}

// TestShouldResetOrTriggerUpdate tests the shouldResetOrTriggerUpdate function for PodClique
func TestShouldResetOrTriggerUpdate(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		pclq     *grovecorev1beta1.PodClique
		expected bool
	}{
		{
			name: "waits_for_pcs_current_generation_hash_before_first_ever_update",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: nil,
				},
			},
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress:                    nil,
					CurrentPodCliqueSetGenerationHash: ptr.To("old-hash"),
				},
			},
			expected: false,
		},
		{
			name: "carried_forward_hash_resets_an_update_of_the_same_generation",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{CurrentGenerationHash: ptr.To("gen")},
			},
			pclq: &grovecorev1beta1.PodClique{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
					apicommon.LabelPodCliqueSetGenerationHash: "gen",
					apicommon.LabelPodTemplateHash:            "carried-hash",
				}},
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						UpdateStartedAt:            metav1.Now(),
						PodCliqueSetGenerationHash: "gen",
						PodTemplateHash:            "computed-hash",
					},
				},
			},
			expected: true,
		},
		{
			name: "update_of_the_current_generation_and_hash_continues",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{CurrentGenerationHash: ptr.To("gen")},
			},
			pclq: &grovecorev1beta1.PodClique{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
					apicommon.LabelPodCliqueSetGenerationHash: "gen",
					apicommon.LabelPodTemplateHash:            "carried-hash",
				}},
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						UpdateStartedAt:            metav1.Now(),
						PodCliqueSetGenerationHash: "gen",
						PodTemplateHash:            "carried-hash",
					},
				},
			},
			expected: false,
		},
		{
			name: "first_ever_update_required",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("new-hash"),
				},
			},
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress:                    nil,
					CurrentPodCliqueSetGenerationHash: ptr.To("old-hash"),
				},
			},
			expected: true,
		},
		{
			name: "bootstrap_is_not_an_update",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("new-hash"),
				},
			},
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress:                    nil,
					CurrentPodCliqueSetGenerationHash: nil,
				},
			},
			expected: false,
		},
		{
			name: "in_progress_update_not_stale_same_hash",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("current-hash"),
				},
			},
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						PodCliqueSetGenerationHash: "current-hash",
						UpdateStartedAt:            metav1.Now(),
						UpdateEndedAt:              nil, // in progress
					},
				},
			},
			expected: false,
		},
		{
			name: "in_progress_update_stale_different_hash",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("new-hash"),
				},
			},
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						PodCliqueSetGenerationHash: "old-hash",
						UpdateStartedAt:            metav1.Now(),
						UpdateEndedAt:              nil, // in progress
					},
				},
			},
			expected: true,
		},
		{
			name: "last_completed_update_not_stale_same_hash",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("current-hash"),
				},
			},
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						PodCliqueSetGenerationHash: "current-hash",
						UpdateStartedAt:            metav1.Now(),
						UpdateEndedAt:              ptr.To(metav1.Now()), // completed
					},
				},
			},
			expected: false,
		},
		{
			name: "last_completed_update_stale_different_hash",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("new-hash"),
				},
			},
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						PodCliqueSetGenerationHash: "old-hash",
						UpdateStartedAt:            metav1.Now(),
						UpdateEndedAt:              ptr.To(metav1.Now()), // completed
					},
				},
			},
			expected: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := shouldResetOrTriggerUpdate(tc.pcs, tc.pclq)
			assert.Equal(t, tc.expected, result)
		})
	}
}

const (
	testNamespace = "test-namespace"
	testPCSName   = "test-pcs"
)

func TestProcessUpdateInitializesProgressWithoutActivePCSUpdate(t *testing.T) {
	pcsUID := uuid.NewUUID()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
		WithReplicas(1).
		WithPodCliqueParameters("worker", 1, nil).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
			Type: grovecorev1beta1.RollingRecreateStrategy,
		}).
		WithPodCliqueSetGenerationHash(ptr.To("new-generation-hash")).
		Build()
	pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
	pclq.Status = grovecorev1beta1.PodCliqueStatus{
		CurrentPodCliqueSetGenerationHash: ptr.To("old-generation-hash"),
		CurrentPodTemplateHash:            ptr.To("old-template-hash"),
		UpdatedReplicas:                   1,
	}

	fakeClient := testutils.SetupFakeClient(pcs, pclq)
	reconciler := &Reconciler{client: fakeClient}

	result := reconciler.processUpdate(context.Background(), logr.Discard(), pclq)

	ctrlResult, err := result.Result()
	require.NoError(t, err)
	assert.Equal(t, constants.InformerCacheSyncRetryInterval, ctrlResult.RequeueAfter)
	updatedPCLQ := &grovecorev1beta1.PodClique{}
	require.NoError(t, fakeClient.Get(context.Background(), client.ObjectKeyFromObject(pclq), updatedPCLQ))
	require.NotNil(t, updatedPCLQ.Status.UpdateProgress)
	assert.Nil(t, updatedPCLQ.Status.UpdateProgress.UpdateEndedAt)
	assert.Equal(t, "new-generation-hash", updatedPCLQ.Status.UpdateProgress.PodCliqueSetGenerationHash)
	assert.NotEmpty(t, updatedPCLQ.Status.UpdateProgress.PodTemplateHash)
	assert.Equal(t, int32(0), updatedPCLQ.Status.UpdatedReplicas)
}

// TestProcessUpdateResetsPCLQProgressToSelectedPCSGeneration verifies that processUpdate replaces
// progress for an older PCS generation after the PCS selects this standalone PCLQ's replica.
//
// The PCLQ previously completed generation-1, then started generation-2. Before generation-2
// completed, the PCS changed back to generation-1 and selected this replica. processUpdate must
// replace the active generation-2 progress with a new generation-1 update.
func TestProcessUpdateResetsPCLQProgressToSelectedPCSGeneration(t *testing.T) {
	const (
		currentGeneration    = "generation-1"
		supersededGeneration = "generation-2"
	)

	pcsUID := uuid.NewUUID()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
		WithReplicas(1).
		WithPodCliqueParameters("worker", 1, nil).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}).
		WithPodCliqueSetGenerationHash(ptr.To(currentGeneration)).
		WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
			UpdateStartedAt: metav1.Now(),
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{
				{
					ReplicaIndex:    0,
					UpdateStartedAt: metav1.Now(),
				},
			},
		}).
		Build()

	pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
	pclq.Status.CurrentPodCliqueSetGenerationHash = ptr.To(currentGeneration)
	pclq.Status.CurrentPodTemplateHash = ptr.To("generation-1-template")
	pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{
		UpdateStartedAt:            metav1.Now(),
		PodCliqueSetGenerationHash: supersededGeneration,
		PodTemplateHash:            "generation-2-template",
	}
	pclq.Status.UpdatedReplicas = 1

	fakeClient := testutils.SetupFakeClient(pcs, pclq)
	reconciler := &Reconciler{client: fakeClient}

	result := reconciler.processUpdate(t.Context(), logr.Discard(), pclq)

	require.False(t, result.HasErrors())
	ctrlResult, err := result.Result()
	require.NoError(t, err)
	assert.Equal(t, constants.InformerCacheSyncRetryInterval, ctrlResult.RequeueAfter)
	updatedPCLQ := &grovecorev1beta1.PodClique{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(pclq), updatedPCLQ))
	require.NotNil(t, updatedPCLQ.Status.UpdateProgress)
	expectedTemplateHash, err := componentutils.GetExpectedPCLQPodTemplateHash(pcs, updatedPCLQ.ObjectMeta)
	require.NoError(t, err)
	assert.Equal(t, currentGeneration, updatedPCLQ.Status.UpdateProgress.PodCliqueSetGenerationHash)
	assert.Equal(t, expectedTemplateHash, updatedPCLQ.Status.UpdateProgress.PodTemplateHash)
	assert.Nil(t, updatedPCLQ.Status.UpdateProgress.UpdateEndedAt)
	assert.Zero(t, updatedPCLQ.Status.UpdatedReplicas)
}

// TestInitOrResetUpdate tests the initOrResetUpdate function for both OnDelete and RollingRecreate strategies
func TestInitOrResetUpdate(t *testing.T) {
	tests := []struct {
		name                   string
		setupPCS               func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet
		setupPCLQ              func(pcsUID types.UID) *grovecorev1beta1.PodClique
		expectUpdateEndedAtSet bool
	}{
		{
			name: "rolling_recreate_strategy_does_not_set_update_ended_at",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithPodCliqueParameters("worker", 1, nil).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.RollingRecreateStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("current-hash")).
					Build()
			},
			setupPCLQ: func(pcsUID types.UID) *grovecorev1beta1.PodClique {
				pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				pclq.Status.UpdatedReplicas = 3 // should be reset to 0
				return pclq
			},
			expectUpdateEndedAtSet: false,
		},
		{
			name: "nil_update_strategy_does_not_set_update_ended_at",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithPodCliqueParameters("worker", 1, nil).
					WithPodCliqueSetGenerationHash(ptr.To("current-hash")).
					Build()
			},
			setupPCLQ: func(pcsUID types.UID) *grovecorev1beta1.PodClique {
				pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				pclq.Status.UpdatedReplicas = 2 // should be reset to 0
				return pclq
			},
			expectUpdateEndedAtSet: false,
		},
		{
			name: "on_delete_strategy_sets_update_ended_at_immediately",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithPodCliqueParameters("worker", 1, nil).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.OnDeleteStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("current-hash")).
					Build()
			},
			setupPCLQ: func(pcsUID types.UID) *grovecorev1beta1.PodClique {
				pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				pclq.Status.UpdatedReplicas = 5 // should be reset to 0
				return pclq
			},
			expectUpdateEndedAtSet: true,
		},
		{
			name: "existing_rollingrecreate_in_progress_is_reset_when_hash_changes",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(3).
					WithPodCliqueParameters("worker", 1, nil).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.RollingRecreateStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("new-hash")).
					Build()
			},
			setupPCLQ: func(pcsUID types.UID) *grovecorev1beta1.PodClique {
				updateStartedAt := metav1.Now()

				pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				// Simulate an existing update in progress
				pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{
					UpdateStartedAt:            updateStartedAt,
					PodCliqueSetGenerationHash: "old-hash",
					PodTemplateHash:            "old-pod-template-hash",
				}
				pclq.Status.UpdatedReplicas = 2
				return pclq
			},
			expectUpdateEndedAtSet: false,
		},
		{
			name: "existing_on_delete_update_is_reset_when_hash_changes",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(3).
					WithPodCliqueParameters("worker", 1, nil).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.OnDeleteStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("new-hash")).
					Build()
			},
			setupPCLQ: func(pcsUID types.UID) *grovecorev1beta1.PodClique {
				updateStartedAt := metav1.Now()
				updateEndedAt := metav1.Now()

				pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				// Simulate an existing update that was completed
				pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{
					UpdateStartedAt:            updateStartedAt,
					UpdateEndedAt:              ptr.To(updateEndedAt),
					PodCliqueSetGenerationHash: "old-hash",
					PodTemplateHash:            "old-pod-template-hash",
				}
				pclq.Status.UpdatedReplicas = 1
				return pclq
			},
			expectUpdateEndedAtSet: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcsUID := uuid.NewUUID()
			pcs := tt.setupPCS(pcsUID)
			pclq := tt.setupPCLQ(pcsUID)

			fakeClient := testutils.SetupFakeClient(pcs, pclq)
			reconciler := &Reconciler{client: fakeClient}

			err := reconciler.initOrResetUpdate(context.Background(), pcs, pclq)
			require.NoError(t, err, "initOrResetUpdate should not return errors")

			// Fetch the updated PCLQ from the fake client
			updatedPCLQ := &grovecorev1beta1.PodClique{}
			err = fakeClient.Get(context.Background(), client.ObjectKeyFromObject(pclq), updatedPCLQ)
			require.NoError(t, err)

			// Verify UpdateProgress is set
			require.NotNil(t, updatedPCLQ.Status.UpdateProgress, "UpdateProgress should be set")
			assert.NotEmpty(t, updatedPCLQ.Status.UpdateProgress.UpdateStartedAt, "UpdateStartedAt should be set")

			// Verify UpdateEndedAt based on strategy
			if tt.expectUpdateEndedAtSet {
				require.NotNil(t, updatedPCLQ.Status.UpdateProgress.UpdateEndedAt, "UpdateEndedAt should be set for OnDelete strategy")
			} else {
				assert.Nil(t, updatedPCLQ.Status.UpdateProgress.UpdateEndedAt, "UpdateEndedAt should be nil for non-OnDelete strategy")
			}

			assert.Equal(t, *pcs.Status.CurrentGenerationHash, updatedPCLQ.Status.UpdateProgress.PodCliqueSetGenerationHash, "PodCliqueSetGenerationHash should match PCS CurrentGenerationHash")
			assert.NotEmpty(t, updatedPCLQ.Status.UpdateProgress.PodTemplateHash, "PodTemplateHash should be set")
			assert.Equal(t, int32(0), updatedPCLQ.Status.UpdatedReplicas, "UpdatedReplicas should be reset to 0")
		})
	}

	t.Run("sets UpdateRevision from revision label without changing CurrentRevision", func(t *testing.T) {
		pcsUID := uuid.NewUUID()
		pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
			WithReplicas(1).
			WithStandaloneClique("worker").
			WithPodCliqueSetGenerationHash(ptr.To("gen-b")).
			Build()
		pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).
			WithLabels(map[string]string{apicommon.LabelPodCliqueSetRevision: "pcs-rev-b"}).
			Build()
		pclq.Status.CurrentRevision = "pcs-rev-a"
		pclq.Status.UpdateRevision = "pcs-rev-a"

		fakeClient := testutils.SetupFakeClient(pcs, pclq)
		reconciler := &Reconciler{client: fakeClient}
		require.NoError(t, reconciler.initOrResetUpdate(t.Context(), pcs, pclq))

		updatedPCLQ := &grovecorev1beta1.PodClique{}
		require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(pclq), updatedPCLQ))
		assert.Equal(t, "pcs-rev-b", updatedPCLQ.Status.UpdateRevision)
		assert.Equal(t, "pcs-rev-a", updatedPCLQ.Status.CurrentRevision)
	})
}

// TestUpdateObservedGeneration tests the updateObservedGeneration function for PodClique
func TestUpdateObservedGeneration(t *testing.T) {
	tests := []struct {
		name               string
		setupPCLQ          func() *grovecorev1beta1.PodClique
		expectPatchSkipped bool
		expectedGeneration int64
	}{
		{
			name: "patch_skipped_when_observed_equals_generation",
			setupPCLQ: func() *grovecorev1beta1.PodClique {
				pclq := testutils.NewPodCliqueBuilder(testPCSName, uuid.NewUUID(), "worker", testNamespace, 0).Build()
				pclq.Generation = 5
				pclq.Status.ObservedGeneration = ptr.To(int64(5))
				return pclq
			},
			expectPatchSkipped: true,
			expectedGeneration: 5,
		},
		{
			name: "patch_made_when_observed_is_nil",
			setupPCLQ: func() *grovecorev1beta1.PodClique {
				pclq := testutils.NewPodCliqueBuilder(testPCSName, uuid.NewUUID(), "worker", testNamespace, 0).Build()
				pclq.Generation = 3
				pclq.Status.ObservedGeneration = nil
				return pclq
			},
			expectPatchSkipped: false,
			expectedGeneration: 3,
		},
		{
			name: "patch_made_when_observed_differs_from_generation",
			setupPCLQ: func() *grovecorev1beta1.PodClique {
				pclq := testutils.NewPodCliqueBuilder(testPCSName, uuid.NewUUID(), "worker", testNamespace, 0).Build()
				pclq.Generation = 7
				pclq.Status.ObservedGeneration = ptr.To(int64(4))
				return pclq
			},
			expectPatchSkipped: false,
			expectedGeneration: 7,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pclq := tt.setupPCLQ()
			originalObservedGen := pclq.Status.ObservedGeneration

			fakeClient := testutils.SetupFakeClient(pclq)
			reconciler := &Reconciler{client: fakeClient}

			result := reconciler.updateObservedGeneration(context.Background(), logr.Discard(), pclq)

			require.False(t, result.HasErrors(), "updateObservedGeneration should not return errors")

			// Verify the result continues reconciliation
			_, err := result.Result()
			assert.NoError(t, err)

			// Fetch the updated object from the fake client
			updatedPCLQ := &grovecorev1beta1.PodClique{}
			err = fakeClient.Get(context.Background(), client.ObjectKeyFromObject(pclq), updatedPCLQ)
			require.NoError(t, err)

			// Verify ObservedGeneration is set correctly
			require.NotNil(t, updatedPCLQ.Status.ObservedGeneration, "ObservedGeneration should not be nil after update")
			assert.Equal(t, tt.expectedGeneration, *updatedPCLQ.Status.ObservedGeneration)

			if tt.expectPatchSkipped {
				// If patch was skipped, the ObservedGeneration should remain unchanged
				assert.Equal(t, originalObservedGen, updatedPCLQ.Status.ObservedGeneration)
			}
		})
	}
}
