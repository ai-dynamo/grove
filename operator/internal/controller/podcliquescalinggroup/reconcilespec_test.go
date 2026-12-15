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
	"errors"
	"testing"
	"time"

	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// Test constants
const (
	testNamespacePCSG = "test-namespace"
	testPCSGName      = "test-pcsg"
	testPCSNamePCSG   = "test-pcs"
)

// TestReconcileSpecLastErrors verifies error recovery, failed clearing, and steady-state writes.
func TestReconcileSpecLastErrors(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, "uid").Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, pcs.Namespace, pcs.Name, 0).Build()
	pcsg.Finalizers = []string{apiconstants.FinalizerPodCliqueScalingGroup}
	pcsg.Generation = 3
	pcsg.Status.ObservedGeneration = new(int64(3))
	pcsg.Status.UpdatedReplicas = 2
	wantStatus := pcsg.Status.DeepCopy()

	var clearErr error
	var statusPatches int
	cl := interceptor.NewClient(testutils.SetupFakeClient(pcs, pcsg), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cl client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			statusPatches++
			if clearErr != nil && len(obj.(*grovecorev1beta1.PodCliqueScalingGroup).Status.LastErrors) == 0 {
				return clearErr
			}
			return cl.SubResource(subResource).Patch(ctx, obj, patch, opts...)
		},
	})
	operator := &reconcileSpecTestOperator{}
	registry := component.NewOperatorRegistry[grovecorev1beta1.PodCliqueScalingGroup, component.EmptyState, component.NoResult]()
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
		fresh := &grovecorev1beta1.PodCliqueScalingGroup{}
		require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcsg), fresh))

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
		stored := &grovecorev1beta1.PodCliqueScalingGroup{}
		require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcsg), stored))
		if diff := cmp.Diff(*wantStatus, stored.Status); diff != "" {
			t.Errorf("%s: persisted status mismatch (-want +got):\n%s", attempt.name, diff)
		}
		assert.Equal(t, attempt.wantPatches, statusPatches, attempt.name)
	}
}

type reconcileSpecTestOperator struct {
	component.Operator[grovecorev1beta1.PodCliqueScalingGroup, component.EmptyState, component.NoResult]
	err error
}

func (o *reconcileSpecTestOperator) Sync(context.Context, logr.Logger, *grovecorev1beta1.PodCliqueScalingGroup, *component.EmptyState) (component.NoResult, error) {
	return component.NoResult{}, o.err
}

// TestUpdateObservedGeneration tests the updateObservedGeneration function for PodCliqueScalingGroup
func TestUpdateObservedGeneration(t *testing.T) {
	tests := []struct {
		name               string
		setupPCSG          func() *grovecorev1beta1.PodCliqueScalingGroup
		expectPatchSkipped bool
		expectedGeneration int64
	}{
		{
			name: "patch_skipped_when_observed_equals_generation",
			setupPCSG: func() *grovecorev1beta1.PodCliqueScalingGroup {
				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(1).
					Build()
				pcsg.Generation = 5
				pcsg.Status.ObservedGeneration = ptr.To(int64(5))
				return pcsg
			},
			expectPatchSkipped: true,
			expectedGeneration: 5,
		},
		{
			name: "patch_made_when_observed_is_nil",
			setupPCSG: func() *grovecorev1beta1.PodCliqueScalingGroup {
				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(1).
					Build()
				pcsg.Generation = 3
				pcsg.Status.ObservedGeneration = nil
				return pcsg
			},
			expectPatchSkipped: false,
			expectedGeneration: 3,
		},
		{
			name: "patch_made_when_observed_differs_from_generation",
			setupPCSG: func() *grovecorev1beta1.PodCliqueScalingGroup {
				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(1).
					Build()
				pcsg.Generation = 7
				pcsg.Status.ObservedGeneration = ptr.To(int64(4))
				return pcsg
			},
			expectPatchSkipped: false,
			expectedGeneration: 7,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcsg := tt.setupPCSG()
			originalObservedGen := pcsg.Status.ObservedGeneration

			fakeClient := testutils.SetupFakeClient(pcsg)
			reconciler := &Reconciler{client: fakeClient}

			result := reconciler.updateObservedGeneration(context.Background(), logr.Discard(), pcsg)

			require.False(t, result.HasErrors(), "updateObservedGeneration should not return errors")

			// Verify the result continues reconciliation
			_, err := result.Result()
			assert.NoError(t, err)

			// Fetch the updated object from the fake client
			updatedPCSG := &grovecorev1beta1.PodCliqueScalingGroup{}
			err = fakeClient.Get(context.Background(), client.ObjectKeyFromObject(pcsg), updatedPCSG)
			require.NoError(t, err)

			// Verify ObservedGeneration is set correctly
			require.NotNil(t, updatedPCSG.Status.ObservedGeneration, "ObservedGeneration should not be nil after update")
			assert.Equal(t, tt.expectedGeneration, *updatedPCSG.Status.ObservedGeneration)

			if tt.expectPatchSkipped {
				// If patch was skipped, the ObservedGeneration should remain unchanged
				assert.Equal(t, originalObservedGen, updatedPCSG.Status.ObservedGeneration)
			}
		})
	}
}

// TestGetOrderedKindsForSyncPCSG tests the getOrderedKindsForSync function for PodCliqueScalingGroup
func TestGetOrderedKindsForSyncPCSG(t *testing.T) {
	kinds := getOrderedKindsForSync()

	expectedKinds := []component.Kind{
		component.KindPodClique,
	}

	assert.Equal(t, len(expectedKinds), len(kinds))
	for i, expected := range expectedKinds {
		assert.Equal(t, expected, kinds[i])
	}
}

func TestProcessUpdateStartsForSelectedPCSReplica(t *testing.T) {
	pcsUID := uuid.NewUUID()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
		WithReplicas(1).
		WithScalingGroup(testPCSGName, []string{"worker"}).
		WithPodCliqueSetGenerationHash(ptr.To("new-generation-hash")).
		Build()
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
		CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
	}
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).Build()

	reconciler := &Reconciler{client: testutils.SetupFakeClient(pcs, pcsg)}
	result := reconciler.processUpdate(context.Background(), logr.Discard(), pcsg)
	_, err := result.Result()
	require.NoError(t, err)
	require.NotNil(t, pcsg.Status.UpdateProgress)
	assert.Equal(t, "new-generation-hash", pcsg.Status.UpdateProgress.PodCliqueSetGenerationHash)
}

// TestShouldResetOrTriggerUpdatePCSG tests the shouldResetOrTriggerUpdate function for PodCliqueScalingGroup
func TestShouldResetOrTriggerUpdatePCSG(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		pcsg     *grovecorev1beta1.PodCliqueScalingGroup
		expected bool
	}{
		{
			name: "should_not_trigger_update_until_pcs_current_generation_hash_exists",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: nil,
				},
			},
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
					UpdateProgress: nil,
				},
			},
			expected: false,
		},
		{
			name: "should_trigger_update_when_no_update_progress",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("new-hash"),
				},
			},
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
					UpdateProgress: nil,
				},
			},
			expected: true,
		},
		{
			name: "should_not_trigger_update_when_hash_matches",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("current-hash"),
				},
			},
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{
						PodCliqueSetGenerationHash: "current-hash",
					},
				},
			},
			expected: false,
		},
		{
			name: "should_trigger_update_when_hash_differs",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To("new-hash"),
				},
			},
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{
						PodCliqueSetGenerationHash: "old-hash",
					},
				},
			},
			expected: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := shouldResetOrTriggerUpdate(tc.pcs, tc.pcsg)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestProcessUpdateResetsStaleProgressForSelectedPCSReplica verifies the rollback path where a PCSG's
// last fully realized generation already matches the PCS target, but its active update still targets a
// superseded generation. Once the PCS selects this replica again, processUpdate must reset the PCSG target
// to the current PCS generation so the child update can finish or revert partially updated PodCliques.
func TestProcessUpdateResetsStaleProgressForSelectedPCSReplica(t *testing.T) {
	const (
		currentGeneration    = "generation-a"
		supersededGeneration = "generation-b"
	)

	pcsUID := uuid.NewUUID()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
		WithReplicas(3).
		WithScalingGroup(testPCSGName, []string{"worker"}).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}).
		WithPodCliqueSetGenerationHash(ptr.To(currentGeneration)).
		WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
			UpdateStartedAt: metav1.Now(),
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{
				{ReplicaIndex: 0, UpdateStartedAt: metav1.Now()},
				{ReplicaIndex: 2, UpdateStartedAt: metav1.Now()},
			},
		}).
		Build()

	pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 2).
		WithReplicas(1).
		WithOwnerReference("PodCliqueSet", testPCSNamePCSG, pcsUID).
		Build()
	pcsg.Status.CurrentPodCliqueSetGenerationHash = ptr.To(currentGeneration)
	pcsg.Status.UpdateProgress = &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{
		UpdateStartedAt:            metav1.Now(),
		PodCliqueSetGenerationHash: supersededGeneration,
	}
	pcsg.Status.UpdatedReplicas = 1

	fakeClient := testutils.SetupFakeClient(pcs, pcsg)
	reconciler := &Reconciler{client: fakeClient}

	result := reconciler.processUpdate(t.Context(), logr.Discard(), pcsg)

	require.False(t, result.HasErrors())
	updatedPCSG := &grovecorev1beta1.PodCliqueScalingGroup{}
	require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(pcsg), updatedPCSG))
	require.NotNil(t, updatedPCSG.Status.UpdateProgress)
	assert.Equal(t, currentGeneration, updatedPCSG.Status.UpdateProgress.PodCliqueSetGenerationHash)
	assert.Nil(t, updatedPCSG.Status.UpdateProgress.UpdateEndedAt)
	assert.Zero(t, updatedPCSG.Status.UpdatedReplicas)
}

// TestInitOrResetUpdate tests the initOrResetUpdate function for both OnDelete and RollingRecreate strategies
func TestInitOrResetUpdate(t *testing.T) {
	tests := []struct {
		name                   string
		setupPCS               func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet
		setupPCSG              func(pcsUID types.UID) *grovecorev1beta1.PodCliqueScalingGroup
		expectUpdateEndedAtSet bool
	}{
		{
			name: "rolling_recreate_strategy_does_not_set_update_ended_at",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
					WithReplicas(2).
					WithScalingGroup(testPCSGName, []string{"worker", "router"}).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.RollingRecreateStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("current-hash")).
					Build()
			},
			setupPCSG: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueScalingGroup {
				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(2).
					WithOwnerReference("PodCliqueSet", testPCSNamePCSG, pcsUID).
					Build()
				pcsg.Status.UpdatedReplicas = 3 // should be reset to 0
				return pcsg
			},
			expectUpdateEndedAtSet: false,
		},
		{
			name: "nil_update_strategy_does_not_set_update_ended_at",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
					WithReplicas(2).
					WithScalingGroup(testPCSGName, []string{"worker", "router"}).
					WithPodCliqueSetGenerationHash(ptr.To("current-hash")).
					Build()
			},
			setupPCSG: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueScalingGroup {
				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(2).
					WithOwnerReference("PodCliqueSet", testPCSNamePCSG, pcsUID).
					Build()
				pcsg.Status.UpdatedReplicas = 2 // should be reset to 0
				return pcsg
			},
			expectUpdateEndedAtSet: false,
		},
		{
			name: "on_delete_strategy_sets_update_ended_at_immediately",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
					WithReplicas(2).
					WithScalingGroup(testPCSGName, []string{"worker", "router"}).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.OnDeleteStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("current-hash")).
					Build()
			},
			setupPCSG: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueScalingGroup {
				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(2).
					WithOwnerReference("PodCliqueSet", testPCSNamePCSG, pcsUID).
					Build()
				pcsg.Status.UpdatedReplicas = 5 // should be reset to 0
				return pcsg
			},
			expectUpdateEndedAtSet: true,
		},
		{
			name: "existing_rollingrecreate_in_progress_is_reset_when_hash_changes",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
					WithReplicas(3).
					WithScalingGroup(testPCSGName, []string{"worker", "router"}).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.RollingRecreateStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("new-hash")).
					Build()
			},
			setupPCSG: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueScalingGroup {
				updateStartedAt := metav1.Now()

				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(2).
					WithOwnerReference("PodCliqueSet", testPCSNamePCSG, pcsUID).
					Build()
				// Simulate an existing update in progress
				pcsg.Status.UpdateProgress = &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{
					UpdateStartedAt:            updateStartedAt,
					PodCliqueSetGenerationHash: "old-hash",
				}
				pcsg.Status.UpdatedReplicas = 2
				return pcsg
			},
			expectUpdateEndedAtSet: false,
		},
		{
			name: "existing_on_delete_update_is_reset_when_hash_changes",
			setupPCS: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
					WithReplicas(3).
					WithScalingGroup(testPCSGName, []string{"worker", "router"}).
					WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
						Type: grovecorev1beta1.OnDeleteStrategy,
					}).
					WithPodCliqueSetGenerationHash(ptr.To("new-hash")).
					Build()
			},
			setupPCSG: func(pcsUID types.UID) *grovecorev1beta1.PodCliqueScalingGroup {
				updateStartedAt := metav1.Now()
				updateEndedAt := metav1.Now()

				pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
					WithReplicas(2).
					WithOwnerReference("PodCliqueSet", testPCSNamePCSG, pcsUID).
					Build()
				// Simulate an existing update that was completed
				pcsg.Status.UpdateProgress = &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{
					UpdateStartedAt:            updateStartedAt,
					UpdateEndedAt:              ptr.To(updateEndedAt),
					PodCliqueSetGenerationHash: "old-hash",
				}
				pcsg.Status.UpdatedReplicas = 1
				return pcsg
			},
			expectUpdateEndedAtSet: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcsUID := uuid.NewUUID()
			pcs := tt.setupPCS(pcsUID)
			pcsg := tt.setupPCSG(pcsUID)

			fakeClient := testutils.SetupFakeClient(pcs, pcsg)
			reconciler := &Reconciler{client: fakeClient}

			err := reconciler.initOrResetUpdate(context.Background(), pcs, pcsg)
			require.NoError(t, err, "initOrResetUpdate should not return errors")

			// Fetch the updated PCSG from the fake client
			updatedPCSG := &grovecorev1beta1.PodCliqueScalingGroup{}
			err = fakeClient.Get(context.Background(), client.ObjectKeyFromObject(pcsg), updatedPCSG)
			require.NoError(t, err)

			// Verify UpdateProgress is set
			require.NotNil(t, updatedPCSG.Status.UpdateProgress, "UpdateProgress should be set")
			assert.NotEmpty(t, updatedPCSG.Status.UpdateProgress.UpdateStartedAt, "UpdateStartedAt should be set")

			// Verify UpdateEndedAt based on strategy
			if tt.expectUpdateEndedAtSet {
				require.NotNil(t, updatedPCSG.Status.UpdateProgress.UpdateEndedAt, "UpdateEndedAt should be set for OnDelete strategy")
			} else {
				assert.Nil(t, updatedPCSG.Status.UpdateProgress.UpdateEndedAt, "UpdateEndedAt should be nil for non-OnDelete strategy")
			}

			assert.Equal(t, *pcs.Status.CurrentGenerationHash, updatedPCSG.Status.UpdateProgress.PodCliqueSetGenerationHash, "PodCliqueSetGenerationHash should match PCS CurrentGenerationHash")
			assert.Equal(t, int32(0), updatedPCSG.Status.UpdatedReplicas, "UpdatedReplicas should be reset to 0")
		})
	}

	t.Run("sets UpdateRevision from PCS without changing CurrentRevision", func(t *testing.T) {
		pcsUID := uuid.NewUUID()
		pcs := testutils.NewPodCliqueSetBuilder(testPCSNamePCSG, testNamespacePCSG, pcsUID).
			WithReplicas(1).
			WithScalingGroup(testPCSGName, []string{"worker"}).
			WithPodCliqueSetGenerationHash(ptr.To("gen-b")).
			Build()
		pcs.Status.UpdateRevision = "pcs-rev-b"
		pcsg := testutils.NewPodCliqueScalingGroupBuilder(testPCSGName, testNamespacePCSG, testPCSNamePCSG, 0).
			WithReplicas(1).
			WithOwnerReference("PodCliqueSet", testPCSNamePCSG, pcsUID).
			Build()
		pcsg.Status.CurrentRevision = "pcs-rev-a"
		pcsg.Status.UpdateRevision = "pcs-rev-a"

		fakeClient := testutils.SetupFakeClient(pcs, pcsg)
		reconciler := &Reconciler{client: fakeClient}
		require.NoError(t, reconciler.initOrResetUpdate(t.Context(), pcs, pcsg))

		updatedPCSG := &grovecorev1beta1.PodCliqueScalingGroup{}
		require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(pcsg), updatedPCSG))
		assert.Equal(t, "pcs-rev-b", updatedPCSG.Status.UpdateRevision)
		assert.Equal(t, "pcs-rev-a", updatedPCSG.Status.CurrentRevision)
	})
}
