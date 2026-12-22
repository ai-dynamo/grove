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

package podgangmap

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/go-logr/logr"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, testPCSUID).Build()

	testCases := []struct {
		name                                        string
		pgms                                        []client.Object
		wantPCSReplicaIndicesWithRemainingResources []int
		wantErrorCode                               grovecorev1beta1.ErrorCode
	}{
		{
			name: "no PodGangMaps",
		},
		{
			name: "returns sorted requested indices without duplicates",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 4).Build(),
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).Build(),
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 3).Build(),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1, 4},
		},
		{
			name: "counts populated map without referenced resources",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).
					WithEntries(testutils.NewAnchorEntry(testGenHash, "100", testPCSGName, 0)).
					Build(),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name: "terminating PodGangMap remains present",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						pgm.DeletionTimestamp = new(metav1.NewTime(time.Unix(1, 0)))
						pgm.Finalizers = []string{"test.grove.io/hold"}
					}).
					Build(),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name: "missing replica label prevents confirmation despite valid spec index",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						delete(pgm.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}).
					Build(),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "malformed replica label prevents confirmation",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						pgm.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
					}).
					Build(),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "excludes previous PCS owner before validating labels",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, "previous-pcs-uid", 1).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						delete(pgm.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}).
					Build(),
			},
		},
		{
			name: "excludes non-controller owner reference",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						pgm.OwnerReferences[0].Controller = new(false)
					}).
					Build(),
			},
		},
		{
			name: "excludes missing owner reference",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						pgm.OwnerReferences = nil
					}).
					Build(),
			},
		},
		{
			name: "excludes another namespace",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, "other-namespace", pcs.UID, 1).Build(),
			},
		},
		{
			name: "excludes another component",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						pgm.Labels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodGang
					}).
					Build(),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := testutils.NewTestClientBuilder().WithObjects(tc.pgms...).Build()
			operator := New(cl, cl.Scheme(), nil, clocktesting.NewFakeClock(time.Unix(1, 0)))
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsToObserve := pcs.DeepCopy()
			originalPCS := pcsToObserve.DeepCopy()
			pcsReplicaIndices := []int{4, 0, 1, 4}
			originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

			pgmsBeforeObservation := &grovecorev1beta1.PodGangMapList{}
			require.NoError(t, cl.List(t.Context(), pgmsBeforeObservation))

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsToObserve, pcsReplicaIndices,
			)

			pgmsAfterObservation := &grovecorev1beta1.PodGangMapList{}
			require.NoError(t, cl.List(t.Context(), pgmsAfterObservation))
			assert.Equal(t, pgmsBeforeObservation, pgmsAfterObservation)
			assert.Equal(t, originalPCS, pcsToObserve)
			assert.Equal(t, originalPCSReplicaIndices, pcsReplicaIndices)

			if tc.wantErrorCode != "" {
				var observationError *groveerr.GroveError
				require.ErrorAs(t, err, &observationError)
				assert.Equal(t, tc.wantErrorCode, observationError.Code)
				assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
				assert.NotNil(t, observationError.Cause)
				assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
				return
			}

			require.NoError(t, err)
			if len(tc.wantPCSReplicaIndicesWithRemainingResources) == 0 {
				assert.Empty(t, pcsReplicaIndicesWithRemainingResources)
				return
			}
			assert.Equal(t, tc.wantPCSReplicaIndicesWithRemainingResources, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

func TestReplicaIndicesWithRemainingResourcesSkipsListingForEmptyPCSReplicaIndices(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name              string
		pcsReplicaIndices []int
	}{
		{name: "nil PCS replica indices"},
		{name: "empty PCS replica indices", pcsReplicaIndices: []int{}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, testPCSUID).Build()
			listError := apierrors.NewServiceUnavailable("PodGangMap listing failed")
			cl := testutils.NewTestClientBuilder().
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					grovecorev1beta1.SchemeGroupVersion.WithKind("PodGangMapList"),
					nil,
					listError,
				).
				Build()
			operator := New(cl, cl.Scheme(), nil, clocktesting.NewFakeClock(time.Unix(1, 0)))
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, tc.pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

func TestReplicaIndicesWithRemainingResourcesPropagatesListError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, testPCSUID).Build()
	listError := apierrors.NewServiceUnavailable("PodGangMap listing failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			grovecorev1beta1.SchemeGroupVersion.WithKind("PodGangMapList"),
			nil,
			listError,
		).
		Build()
	operator := New(cl, cl.Scheme(), nil, clocktesting.NewFakeClock(time.Unix(1, 0)))
	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{0},
	)

	var observationError *groveerr.GroveError
	require.ErrorAs(t, err, &observationError)
	assert.Equal(t, errCodeListPodGangMaps, observationError.Code)
	assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
	assert.Same(t, listError, observationError.Cause)
	assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
}

func TestSyncReportsListAndGroupingErrors(t *testing.T) {
	t.Parallel()

	listError := apierrors.NewServiceUnavailable("PodGangMap listing failed")
	testCases := []struct {
		name          string
		pgms          []client.Object
		listError     *apierrors.StatusError
		wantErrorCode grovecorev1beta1.ErrorCode
	}{
		{
			name:          "listing failure",
			listError:     listError,
			wantErrorCode: errCodeListPodGangMaps,
		},
		{
			name: "missing replica label prevents grouping despite valid spec index",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(testPCSName, testNamespace, testPCSUID, 0).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						delete(pgm.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}).
					Build(),
			},
			wantErrorCode: errCodeGroupPodGangMapsByPCSReplicaIndex,
		},
		{
			name: "malformed replica label prevents grouping",
			pgms: []client.Object{
				testutils.NewPodGangMapBuilder(testPCSName, testNamespace, testPCSUID, 0).
					WithOptions(func(pgm *grovecorev1beta1.PodGangMap) {
						pgm.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
					}).
					Build(),
			},
			wantErrorCode: errCodeGroupPodGangMapsByPCSReplicaIndex,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, testPCSUID).
				WithReplicas(1).
				WithStandaloneCliqueReplicas("worker", 1).
				WithPodCliqueSetGenerationHash(new(testGenHash)).
				Build()
			originalPCS := pcs.DeepCopy()
			cl := testutils.NewTestClientBuilder().
				WithObjects(tc.pgms...).
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					grovecorev1beta1.SchemeGroupVersion.WithKind("PodGangMapList"),
					nil,
					tc.listError,
				).
				Build()
			operator := New(cl, cl.Scheme(), nil, clocktesting.NewFakeClock(time.Unix(1, 0)))
			state := &pcssync.State{
				ExpectedReplicaIndices: []int{0},
				ScaleInReplicaIndices:  []int{1},
			}

			result, err := operator.Sync(t.Context(), logr.Discard(), pcs, state)

			var syncError *groveerr.GroveError
			require.ErrorAs(t, err, &syncError)
			assert.Equal(t, tc.wantErrorCode, syncError.Code)
			assert.Equal(t, component.OperationSync, syncError.Operation)
			assert.NotNil(t, syncError.Cause)
			if tc.listError != nil {
				assert.Same(t, tc.listError, syncError.Cause)
			}
			assert.Equal(t, pcssync.Result{}, result)
			assert.Equal(t, originalPCS, pcs)
			assert.Equal(t, []int{0}, state.ExpectedReplicaIndices)
			assert.Equal(t, []int{1}, state.ScaleInReplicaIndices)
		})
	}
}

func TestSyncBootstrapsPodGangMapForFreshReplica(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithScalingGroupConfig("sg", []string{"c"}, 4, 2).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	pgm := getPodGangMap(t, cl, "pcs-0")
	assert.Equal(t, int32(0), pgm.Spec.PodCliqueSetReplicaIndex)
	assert.Equal(t, []grovecorev1beta1.PodGangEntryRole{
		grovecorev1beta1.PodGangEntryRoleAnchor,
		grovecorev1beta1.PodGangEntryRoleTail,
		grovecorev1beta1.PodGangEntryRoleScaleOut,
	}, testutils.RolesOf(pgm.Spec.Entries))

	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	assert.Equal(t, []int32{0, 1}, anchor.PCSGReplicaIndices["sg"])
	assert.Nil(t, anchor.DependsOn)

	tail := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleTail)
	assert.Equal(t, []int32{2, 3}, tail.PCSGReplicaIndices["sg"])
	assert.Equal(t, []string{anchor.Epoch}, tail.DependsOn)

	scaleOut := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleScaleOut)
	assert.Empty(t, scaleOut.PCSGReplicaIndices["sg"])
	assert.Equal(t, []string{anchor.Epoch}, scaleOut.DependsOn)
}

func TestSyncReusesEpochFromExistingPodGangsWhenPodGangMapIsMissing(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithStandaloneCliqueReplicas("clq-a", 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()

	// The PodGangMap for replica 0 is gone, but its anchor PodGang still carries the epoch its pods use.
	anchorPodGang := podGangForReplica(t, "pcs-0-1500", 0, "1500", grovecorev1beta1.PodGangEntryRoleAnchor)

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, anchorPodGang})
	// A clock at 9999 would assign a different epoch, so reusing 1500 proves the epoch came from the PodGang.
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 9999)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	pgm := getPodGangMap(t, cl, "pcs-0")
	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	assert.Equal(t, "1500", anchor.Epoch)
}

func TestSyncReconstructsScaledOutPCSGWhenPodGangMapIsMissing(t *testing.T) {
	// A PCSG scaled out to 2 while its PodGangMap was deleted. Reconstruction must reflect the live
	// PCSG replica count, not the template count of 1, so the scaled-out replica keeps a PodGang.
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithScalingGroupConfig("sg", []string{"c"}, 1, 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", "pcs", 0).
		WithReplicas(2).
		WithOwnerReference(constants.KindPodCliqueSet, testPCSName, testPCSUID).
		Build()
	// The PodGangMap is gone, but the anchor and scale-out PodGangs still carry their epochs.
	anchorPodGang := podGangForReplica(t, "pcs-0-1500", 0, "1500", grovecorev1beta1.PodGangEntryRoleAnchor)
	scaleOutPodGang := podGangForReplica(t, "pcs-0-1502-sg-1", 0, "1502", grovecorev1beta1.PodGangEntryRoleScaleOut)

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, pcsg, anchorPodGang, scaleOutPodGang})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 9999)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	pgm := getPodGangMap(t, cl, "pcs-0")
	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	assert.Equal(t, []int32{0}, anchor.PCSGReplicaIndices["sg"])
	scaleOut := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleScaleOut)
	assert.Equal(t, []int32{1}, scaleOut.PCSGReplicaIndices["sg"])
	// The scale-out epoch is reused from the existing scale-out PodGang, not minted from the clock.
	assert.Equal(t, "1502", scaleOut.Epoch)
}

func TestSyncReconstructsScaledOutPCSGWithoutExistingScaleOutPodGang(t *testing.T) {
	// A PCSG scaled out to 2 while its PodGangMap was deleted, and the scale-out PodGang was never
	// materialized (only the anchor exists). Reconstruction must still place index 1 in the ScaleOut
	// entry. This exercises the ordering that ensures the ScaleOut entry exists before the PCSG index
	// diff runs, so the scaled-out index has a place to land.
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithScalingGroupConfig("sg", []string{"c"}, 1, 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", "pcs", 0).
		WithReplicas(2).
		WithOwnerReference(constants.KindPodCliqueSet, testPCSName, testPCSUID).
		Build()
	anchorPodGang := podGangForReplica(t, "pcs-0-1500", 0, "1500", grovecorev1beta1.PodGangEntryRoleAnchor)

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, pcsg, anchorPodGang})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 9999)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	pgm := getPodGangMap(t, cl, "pcs-0")
	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	assert.Equal(t, []int32{0}, anchor.PCSGReplicaIndices["sg"])
	scaleOut := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleScaleOut)
	assert.Equal(t, []int32{1}, scaleOut.PCSGReplicaIndices["sg"])
}

func TestSyncReconstructsScaledStandalonePCLQWhenPodGangMapIsMissing(t *testing.T) {
	// A standalone PodClique scaled to 4 while its PodGangMap was deleted. Reconstruction must reflect
	// the live PodClique replica count, not the template count of 1.
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithStandaloneCliqueReplicas("clq-a", 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()
	pclq := testutils.NewPodCliqueBuilder("pcs", types.UID("uid"), "clq-a", "default", 0).
		WithReplicas(4).
		Build()
	anchorPodGang := podGangForReplica(t, "pcs-0-1500", 0, "1500", grovecorev1beta1.PodGangEntryRoleAnchor)

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, pclq, anchorPodGang})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 9999)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	pgm := getPodGangMap(t, cl, "pcs-0")
	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	assert.Equal(t, int32(4), anchor.PodCliques["clq-a"])
}

func TestSyncIgnoresLegacyPodGangsWithoutEpochLabelWhenPodGangMapIsMissing(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithStandaloneCliqueReplicas("clq-a", 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()

	// A legacy PodGang from before the epoch scheme carries no grove.io/epoch or replica-index label.
	// It must be skipped, not error the sync, so migration can proceed.
	legacyPodGang := testutils.NewPodGangBuilder("pcs-0", "default").
		WithLabels(componentutils.GetPodGangSelectorLabels(metav1.ObjectMeta{Name: "pcs"})).
		Build()

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, legacyPodGang})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	// The PodGangMap is created from the spec, assigning a new epoch since no epoch-scheme PodGang exists.
	pgm := getPodGangMap(t, cl, "pcs-0")
	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	assert.Equal(t, "1000", anchor.Epoch)
}

func TestSyncRebuildsAnchorWhenPodGangMapHasNoEntries(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithStandaloneCliqueReplicas("clq-a", 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()

	// A PodGangMap can end up with no entries when every entry drained to empty. The sync rebuilds it
	// from the spec instead of failing, so the replica recovers.
	emptyPGM := testutils.NewPodGangMapBuilder("pcs", "default", types.UID("uid"), 0).Build()

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, emptyPGM})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	pgm := getPodGangMap(t, cl, "pcs-0")
	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	assert.Equal(t, "1000", anchor.Epoch)
	assert.Equal(t, int32(1), anchor.PodCliques["clq-a"])
}

func TestSyncDeletesOrphanedPodGangMaps(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(1).
		WithStandaloneCliqueReplicas("clq-a", 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()

	// A PodGangMap for replica 1 exists but the PCS is now scaled to a single replica.
	orphan := testutils.NewPodGangMapBuilder("pcs", "default", types.UID("uid"), 1).
		WithEntries(testutils.NewPodGangEntryBuilder("hash1", "100").
			WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).Build()).
		Build()

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, orphan})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	assertPodGangMapExists(t, cl, "pcs-0")
	assertPodGangMapAbsent(t, cl, "pcs-1")
}

func TestSyncUsesSparsePCSReplicaIndices(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(3).
		WithStandaloneCliqueReplicas("clq-a", 1).
		WithPodCliqueSetGenerationHash(ptr.To("hash1")).
		Build()
	scaleInPGM := testutils.NewPodGangMapBuilder("pcs", "default", types.UID("uid"), 1).
		WithEntries(testutils.NewPodGangEntryBuilder("hash1", "100").WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).Build()).
		Build()
	highIndexPGM := testutils.NewPodGangMapBuilder("pcs", "default", types.UID("uid"), 4).
		WithEntries(testutils.NewPodGangEntryBuilder("hash1", "400").WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).Build()).
		Build()
	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, scaleInPGM, highIndexPGM})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))
	state := &pcssync.State{ExpectedReplicaIndices: []int{0, 2, 4}, ScaleInReplicaIndices: []int{1}}

	result, err := operator.Sync(context.Background(), logr.Discard(), pcs, state)

	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)
	assertPodGangMapExists(t, cl, "pcs-0")
	assertPodGangMapExists(t, cl, "pcs-2")
	assertPodGangMapExists(t, cl, "pcs-4")
	assertPodGangMapAbsent(t, cl, "pcs-1")
	assertPodGangMapAbsent(t, cl, "pcs-3")

	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{0, 1, 2, 4},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0, 2, 4}, pcsReplicaIndicesWithRemainingResources)

	assert.Equal(t, []int{0, 2, 4}, state.ExpectedReplicaIndices)
	assert.Equal(t, []int{1}, state.ScaleInReplicaIndices)
}

func TestSyncAdvancesGenerationHashForAllReplicas(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithReplicas(2).
		WithStandaloneCliqueReplicas("clq-a", 1).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}).
		WithPodCliqueSetGenerationHash(ptr.To("new-hash")).
		WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
		}).
		Build()

	// Both replicas have an existing PodGangMap carrying the OLD generation hash.
	existing0 := oldHashPodGangMap("pcs", "default", 0)
	existing1 := oldHashPodGangMap("pcs", "default", 1)

	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, existing0, existing1})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))

	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
	require.NoError(t, err)

	// RollingRecreate preserves PodGangs, so every replica's entries advance to the current hash,
	// not only the replica listed in CurrentlyUpdating.
	pgm0 := getPodGangMap(t, cl, "pcs-0")
	assert.Equal(t, "new-hash", pgm0.Spec.Entries[0].PodCliqueSetGenerationHash)

	pgm1 := getPodGangMap(t, cl, "pcs-1")
	assert.Equal(t, "new-hash", pgm1.Spec.Entries[0].PodCliqueSetGenerationHash)
}

func TestDeleteRemovesAllPodGangMapsOfPCS(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").Build()
	pgm0 := testutils.NewPodGangMapBuilder("pcs", "default", types.UID("uid"), 0).Build()
	pgm1 := testutils.NewPodGangMapBuilder("pcs", "default", types.UID("uid"), 1).Build()

	cl := testutils.CreateDefaultFakeClient([]client.Object{pgm0, pgm1})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))

	err := operator.Delete(context.Background(), logr.Discard(), pcs.ObjectMeta)
	require.NoError(t, err)

	assertPodGangMapAbsent(t, cl, "pcs-0")
	assertPodGangMapAbsent(t, cl, "pcs-1")
}

func TestGetExistingResourceNames(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").Build()
	pgm0 := testutils.NewPodGangMapBuilder("pcs", "default", types.UID("uid"), 0).Build()
	otherPGM := testutils.NewPodGangMapBuilder("other-pcs", "default", types.UID("other-uid"), 0).Build()

	cl := testutils.CreateDefaultFakeClient([]client.Object{pgm0, otherPGM})
	operator := New(cl, groveclientscheme.Scheme, nil, clocktesting.NewFakeClock(time.Unix(0, 1000)))

	actual, err := operator.GetExistingResourceNames(context.Background(), logr.Discard(), pcs.ObjectMeta)
	require.NoError(t, err)
	assert.Equal(t, []string{"pcs-0"}, actual)
}

func oldHashPodGangMap(pcsName, namespace string, replicaIndex int) *grovecorev1beta1.PodGangMap {
	return testutils.NewPodGangMapBuilder(pcsName, namespace, types.UID("uid"), replicaIndex).
		WithEntries(testutils.NewPodGangEntryBuilder("old-hash", "100").
			WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
			WithPodCliques(map[string]int32{"clq-a": 1}).Build()).
		Build()
}

// podGangForReplica builds a PodGang for a PCS replica carrying the labels the PodGangMap component
// selects, groups, and reads epochs on: the PodGang selector labels, the replica index, the epoch, and
// the role.
//
//nolint:unparam // replicaIndex is a genuine label dimension; current tests only need replica 0.
func podGangForReplica(t *testing.T, name string, replicaIndex int, epoch string, role grovecorev1beta1.PodGangEntryRole) *groveschedulerv1alpha1.PodGang {
	t.Helper()
	labels := lo.Assign(
		componentutils.GetPodGangSelectorLabels(metav1.ObjectMeta{Name: testPCSName}),
		map[string]string{
			apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(replicaIndex),
			apicommon.LabelEpoch:                    epoch,
			apicommon.LabelPodGangRole:              string(role),
		},
	)
	return testutils.NewPodGangBuilder(name, testNamespace).
		WithLabels(labels).
		WithOwnerReference(constants.KindPodCliqueSet, testPCSName, testPCSUID).
		Build()
}

func getPodGangMap(t *testing.T, cl client.Client, name string) *grovecorev1beta1.PodGangMap {
	t.Helper()
	pgm := &grovecorev1beta1.PodGangMap{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: name}, pgm))
	return pgm
}

func assertPodGangMapExists(t *testing.T, cl client.Client, name string) {
	t.Helper()
	err := cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: name}, &grovecorev1beta1.PodGangMap{})
	assert.NoError(t, err)
}

func assertPodGangMapAbsent(t *testing.T, cl client.Client, name string) {
	t.Helper()
	err := cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: name}, &grovecorev1beta1.PodGangMap{})
	assert.True(t, apierrors.IsNotFound(err))
}
