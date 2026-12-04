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

package component

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// TestComputePCSReplicaCleanupIndices verifies ordinary and replacement cleanup obligations are combined.
func TestComputePCSReplicaCleanupIndices(t *testing.T) {
	at := metav1.NewTime(time.Unix(100, 0).UTC())

	newProgress := func(source, target int32) *grovecorev1beta1.PodCliqueSetUpdateProgress {
		return &grovecorev1beta1.PodCliqueSetUpdateProgress{
			RequiresReplicaRecreation: new(true),
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{
				ReplicaIndex: source,
				Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
					TargetReplicaIndex: target,
				},
			}},
		}
	}

	sameIndex := newProgress(1, 1)
	sameIndexReady := sameIndex.DeepCopy()
	sameIndexReady.CurrentlyUpdating[0].Replacement.SourceCleanupCompletedAt = &at

	differentIndex := newProgress(2, 1)
	differentIndexCleaned := differentIndex.DeepCopy()
	differentIndexCleaned.CurrentlyUpdating[0].Replacement.SourceCleanupCompletedAt = &at

	canceled := differentIndex.DeepCopy()
	canceled.CurrentlyUpdating[0].Replacement.CanceledAt = &at

	canceledSameIndex := sameIndexReady.DeepCopy()
	canceledSameIndex.CurrentlyUpdating[0].Replacement.CanceledAt = &at

	retired := sameIndexReady.DeepCopy()
	retired.CurrentlyUpdating[0].Replacement.RetiredSourceReplicaIndices = []int32{3, 4}

	ordinaryUpdate := differentIndex.DeepCopy()
	ordinaryUpdate.RequiresReplicaRecreation = new(false)

	ordinarySelection := differentIndex.DeepCopy()
	ordinarySelection.CurrentlyUpdating[0].Replacement = nil

	completedUpdate := canceled.DeepCopy()
	completedUpdate.UpdateEndedAt = &at

	completedEntry := retired.DeepCopy()
	completedEntry.CurrentlyUpdating[0].UpdateEndedAt = &at

	canceledOverlap := sameIndexReady.DeepCopy()
	canceledOverlap.CurrentlyUpdating = append(
		canceledOverlap.CurrentlyUpdating,
		canceled.CurrentlyUpdating[0],
	)
	canceledOverlapReversed := canceledOverlap.DeepCopy()
	slices.Reverse(canceledOverlapReversed.CurrentlyUpdating)

	retiredOverlap := sameIndexReady.DeepCopy()
	retiring := newProgress(2, 0)
	retiring.CurrentlyUpdating[0].Replacement.RetiredSourceReplicaIndices = []int32{1}
	retiredOverlap.CurrentlyUpdating = append(
		retiredOverlap.CurrentlyUpdating,
		retiring.CurrentlyUpdating[0],
	)
	retiredOverlapReversed := retiredOverlap.DeepCopy()
	slices.Reverse(retiredOverlapReversed.CurrentlyUpdating)

	tests := []struct {
		name     string
		scaleIn  []int
		progress *grovecorev1beta1.PodCliqueSetUpdateProgress
		want     []int
	}{
		{name: "no cleanup"},
		{name: "ordinary sparse scale-in", scaleIn: []int{7, 2, 7}, want: []int{2, 7}},
		{name: "ordinary update adds no cleanup", scaleIn: []int{7}, progress: ordinaryUpdate, want: []int{7}},
		{name: "selection without replacement adds no cleanup", progress: ordinarySelection},
		{name: "completed update adds no cleanup", scaleIn: []int{7}, progress: completedUpdate, want: []int{7}},
		{name: "completed entry adds no cleanup", progress: completedEntry},
		{name: "same-index source cleanup", progress: sameIndex, want: []int{1}},
		{name: "same-index target after barrier", progress: sameIndexReady},
		{name: "same-index barrier overrides stale scale-in", scaleIn: []int{1, 7}, progress: sameIndexReady, want: []int{7}},
		{name: "different-index source only", progress: differentIndex, want: []int{2}},
		{name: "different-index source remains cleanup-only after barrier", progress: differentIndexCleaned, want: []int{2}},
		{name: "canceled source and target", progress: canceled, want: []int{1, 2}},
		{name: "canceled same-index target after barrier", progress: canceledSameIndex, want: []int{1}},
		{name: "retired sources and unrelated scale-in", scaleIn: []int{7}, progress: retired, want: []int{3, 4, 7}},
		{name: "canceled cleanup wins", progress: canceledOverlap, want: []int{1, 2}},
		{name: "canceled cleanup wins in reverse order", progress: canceledOverlapReversed, want: []int{1, 2}},
		{name: "retired cleanup wins", progress: retiredOverlap, want: []int{1, 2}},
		{name: "retired cleanup wins in reverse order", progress: retiredOverlapReversed, want: []int{1, 2}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scaleIn := slices.Clone(tc.scaleIn)
			progress := tc.progress.DeepCopy()
			scaleInBefore := slices.Clone(scaleIn)
			progressBefore := progress.DeepCopy()
			pcs := &grovecorev1beta1.PodCliqueSet{
				Status: grovecorev1beta1.PodCliqueSetStatus{UpdateProgress: progress},
			}

			got := ComputePCSReplicaCleanupIndices(pcs, scaleIn)

			assert.Equal(t, sets.New(tc.want...), got)
			got.Insert(99)
			assert.Equal(t, scaleInBefore, scaleIn, "cleanup calculation must not modify scaling selections")
			assert.Equal(t, progressBefore, pcs.Status.UpdateProgress, "cleanup calculation must not modify update progress")
		})
	}
}

// TestShouldPreservePCSReplicaRevision verifies which replicas retain their existing revision during updates.
func TestShouldPreservePCSReplicaRevision(t *testing.T) {
	cases := []struct {
		name     string
		strategy grovecorev1beta1.UpdateStrategyType
		progress *grovecorev1beta1.PodCliqueSetUpdateProgress
		index    int
		want     bool
	}{
		{name: "initial creation has no update"},
		{name: "ordinary rolling update does not freeze spec", strategy: grovecorev1beta1.RollingRecreateStrategy, progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{}},
		{name: "OnDelete does not freeze spec", strategy: grovecorev1beta1.OnDeleteStrategy, progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{}},
		{name: "coherent unselected replica", strategy: grovecorev1beta1.CoherentStrategy, progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{}, want: true},
		{name: "coherent selected replica", strategy: grovecorev1beta1.CoherentStrategy, progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}}}},
		{name: "completed overall update does not freeze", strategy: grovecorev1beta1.CoherentStrategy, progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateEndedAt: new(metav1.Now())}},
		{name: "recreation source is frozen with different target", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true), CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 2}}}}, want: true},
		{name: "different-index replacement target applies revision", index: 2, progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true), CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 2}}}}},
		{name: "recreation overrides coherent selected source", strategy: grovecorev1beta1.CoherentStrategy, progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true), CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 2}}}}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: tc.strategy}).WithUpdateProgress(tc.progress).Build()
			assert.Equal(t, tc.want, ShouldPreservePCSReplicaRevision(pcs, tc.index))
		})
	}
}

func TestGetPCSGFQNsForPCSReplica(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "workers"},
					{Name: "routers"},
				},
			},
		},
	}

	got := GetPCSGFQNsForPCSReplica(pcs, 3)
	assert.Equal(t, []string{"test-pcs-3-workers", "test-pcs-3-routers"}, got)
}

func TestGetPCSGFQNsForPCSReplicaIndices(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "workers"},
					{Name: "routers"},
				},
			},
		},
	}
	replicaIndices := []int{0, 2, 4}

	got := GetPCSGFQNsForPCSReplicaIndices(pcs, replicaIndices)

	assert.Equal(t, map[int][]string{
		0: {"test-pcs-0-workers", "test-pcs-0-routers"},
		2: {"test-pcs-2-workers", "test-pcs-2-routers"},
		4: {"test-pcs-4-workers", "test-pcs-4-routers"},
	}, got)
	assert.Equal(t, []int{0, 2, 4}, replicaIndices)
}

func TestGetStandalonePCLQFQNsForPCSReplicaIndices(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker"},
					{Name: "router"},
				},
			},
		},
	}
	pcsReplicaIndices := []int{0, 2, 4}

	got := GetStandalonePCLQFQNsForPCSReplicaIndices(pcs, pcsReplicaIndices)

	assert.Equal(t, map[int][]string{
		0: {"test-pcs-0-worker", "test-pcs-0-router"},
		2: {"test-pcs-2-worker", "test-pcs-2-router"},
		4: {"test-pcs-4-worker", "test-pcs-4-router"},
	}, got)
	assert.Equal(t, []int{0, 2, 4}, pcsReplicaIndices)
}

// TestGetPodCliqueSetName tests the GetPodCliqueSetName function
func TestGetPodCliqueSetName(t *testing.T) {
	tests := []struct {
		// Test case description
		name string
		// objectMeta is the object metadata
		objectMeta metav1.ObjectMeta
		// expected is the expected PCS name
		expected string
	}{
		{
			// Tests extracting PCS name from labels
			name: "gets_pcs_name_from_label",
			objectMeta: metav1.ObjectMeta{
				Name: "some-object",
				Labels: map[string]string{
					common.LabelPartOfKey: "my-pcs",
				},
			},
			expected: "my-pcs",
		},
		{
			// Tests when label is missing
			name: "missing_label",
			objectMeta: metav1.ObjectMeta{
				Name:   "some-object",
				Labels: map[string]string{},
			},
			expected: "",
		},
		{
			// Tests when labels are nil
			name: "nil_labels",
			objectMeta: metav1.ObjectMeta{
				Name: "some-object",
			},
			expected: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := GetPodCliqueSetName(tc.objectMeta)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestIsRollingUpdateStrategy tests the IsRollingUpdateStrategy function.
func TestIsRollingUpdateStrategy(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		expected bool
	}{
		{
			name:     "nil_pcs",
			pcs:      nil,
			expected: false,
		},
		{
			name: "nil_update_strategy_defaults_to_coherent",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Spec: grovecorev1beta1.PodCliqueSetSpec{},
			},
			expected: true,
		},
		{
			name: "rolling_recreate_is_auto",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					UpdateStrategy: &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy},
				},
			},
			expected: true,
		},
		{
			name: "on_delete_is_not_auto",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					UpdateStrategy: &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.OnDeleteStrategy},
				},
			},
			expected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, IsRollingUpdateStrategy(tc.pcs))
		})
	}
}

// TestResolveUpdateStrategyType tests the ResolveUpdateStrategyType function.
func TestResolveUpdateStrategyType(t *testing.T) {
	withStrategy := func(strategyType grovecorev1beta1.UpdateStrategyType) *grovecorev1beta1.PodCliqueSet {
		pcs := &grovecorev1beta1.PodCliqueSet{}
		pcs.Spec.UpdateStrategy = &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: strategyType}
		return pcs
	}
	testCases := []struct {
		description string
		pcs         *grovecorev1beta1.PodCliqueSet
		want        grovecorev1beta1.UpdateStrategyType
	}{
		{"nil UpdateStrategy resolves to RollingRecreate", &grovecorev1beta1.PodCliqueSet{}, grovecorev1beta1.RollingRecreateStrategy},
		{"empty Type resolves to RollingRecreate", withStrategy(""), grovecorev1beta1.RollingRecreateStrategy},
		{"Coherent stays Coherent", withStrategy(grovecorev1beta1.CoherentStrategy), grovecorev1beta1.CoherentStrategy},
		{"RollingRecreate stays RollingRecreate", withStrategy(grovecorev1beta1.RollingRecreateStrategy), grovecorev1beta1.RollingRecreateStrategy},
		{"OnDelete stays OnDelete", withStrategy(grovecorev1beta1.OnDeleteStrategy), grovecorev1beta1.OnDeleteStrategy},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			assert.Equal(t, tc.want, ResolveUpdateStrategyType(tc.pcs))
		})
	}
}

// TestGetPodCliqueSet tests the GetPodCliqueSet function
func TestIsCoherentStrategy(t *testing.T) {
	withStrategy := func(strategyType grovecorev1beta1.UpdateStrategyType) *grovecorev1beta1.PodCliqueSet {
		pcs := &grovecorev1beta1.PodCliqueSet{}
		pcs.Spec.UpdateStrategy = &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: strategyType}
		return pcs
	}
	testCases := []struct {
		description string
		pcs         *grovecorev1beta1.PodCliqueSet
		want        bool
	}{
		{"nil PodCliqueSet is not Coherent", nil, false},
		{"nil UpdateStrategy defaults to RollingRecreate and is not Coherent", &grovecorev1beta1.PodCliqueSet{}, false},
		{"RollingRecreate is not Coherent", withStrategy(grovecorev1beta1.RollingRecreateStrategy), false},
		{"OnDelete is not Coherent", withStrategy(grovecorev1beta1.OnDeleteStrategy), false},
		{"Coherent is Coherent", withStrategy(grovecorev1beta1.CoherentStrategy), true},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			assert.Equal(t, tc.want, IsCoherentStrategy(tc.pcs))
		})
	}
}

// TestIsCoherentUpdateInProgress verifies active coherent updates exclude replica recreation.
func TestIsCoherentUpdateInProgress(t *testing.T) {
	coherent := &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}
	endedAt := metav1.Now()
	testCases := []struct {
		description string
		strategy    *grovecorev1beta1.PodCliqueSetUpdateStrategy
		progress    *grovecorev1beta1.PodCliqueSetUpdateProgress
		want        bool
	}{
		{"not Coherent", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, false},
		{"Coherent with no UpdateProgress", coherent, nil, false},
		{"Coherent with an in-flight update", coherent, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, true},
		{"Coherent with PCS replica recreation in progress", coherent, &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true)}, false},
		{"Coherent with an ended update", coherent, &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateEndedAt: &endedAt}, false},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{}
			pcs.Spec.UpdateStrategy = tc.strategy
			pcs.Status.UpdateProgress = tc.progress
			assert.Equal(t, tc.want, IsCoherentUpdateInProgress(pcs))
		})
	}
}

// TestIsPCSReplicaRecreationInProgress verifies omitted and false flags do not request recreation.
func TestIsPCSReplicaRecreationInProgress(t *testing.T) {
	endedAt := metav1.Now()
	tests := []struct {
		name     string
		progress *grovecorev1beta1.PodCliqueSetUpdateProgress
		want     bool
	}{
		{name: "no update progress"},
		{name: "omitted recreation flag", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{}},
		{name: "explicit false recreation flag", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(false)}},
		{name: "recreation in progress", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true)}, want: true},
		{name: "completed recreation", progress: &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true), UpdateEndedAt: &endedAt}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{Status: grovecorev1beta1.PodCliqueSetStatus{UpdateProgress: tc.progress}}
			assert.Equal(t, tc.want, IsPCSReplicaRecreationInProgress(pcs))
		})
	}
}

func TestIsRollingUpdateInProgress(t *testing.T) {
	endedAt := metav1.Now()
	testCases := []struct {
		description string
		strategy    *grovecorev1beta1.PodCliqueSetUpdateStrategy
		progress    *grovecorev1beta1.PodCliqueSetUpdateProgress
		want        bool
	}{
		{"OnDelete is not a rolling update", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.OnDeleteStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, false},
		{"rolling update strategy with no UpdateProgress", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, nil, false},
		{"rolling update strategy with an in-flight update", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, true},
		{"a nil UpdateStrategy defaults to a rolling update strategy", nil, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, true},
		{"rolling update strategy with an ended update", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateEndedAt: &endedAt}, false},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{}
			pcs.Spec.UpdateStrategy = tc.strategy
			pcs.Status.UpdateProgress = tc.progress
			assert.Equal(t, tc.want, IsRollingUpdateInProgress(pcs))
		})
	}
}

// TestIsRollingRecreateUpdateInProgress verifies active rolling updates exclude replica recreation.
func TestIsRollingRecreateUpdateInProgress(t *testing.T) {
	testCases := []struct {
		description string
		strategy    *grovecorev1beta1.PodCliqueSetUpdateStrategy
		progress    *grovecorev1beta1.PodCliqueSetUpdateProgress
		want        bool
	}{
		{"RollingRecreate with an in-flight update", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, true},
		{"RollingRecreate with PCS replica recreation in progress", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true)}, false},
		{"a nil UpdateStrategy defaults to RollingRecreate and is RollingRecreate", nil, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, true},
		{"Coherent with an in-flight update is not RollingRecreate", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, false},
		{"OnDelete with an in-flight update is not RollingRecreate", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.OnDeleteStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{}, false},
		{"RollingRecreate with no update in progress", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, nil, false},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{}
			pcs.Spec.UpdateStrategy = tc.strategy
			pcs.Status.UpdateProgress = tc.progress
			assert.Equal(t, tc.want, IsRollingRecreateUpdateInProgress(pcs))
		})
	}
}

func TestPCSReplicaIndicesSelectedForUpdate(t *testing.T) {
	endedAt := metav1.Now()
	pcs := &grovecorev1beta1.PodCliqueSet{Status: grovecorev1beta1.PodCliqueSetStatus{
		UpdateProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{
				{ReplicaIndex: 1},
				{ReplicaIndex: 2, UpdateEndedAt: &endedAt},
				{ReplicaIndex: 3},
			},
		},
	}}

	assert.Equal(t, []int32{1, 3}, PCSReplicaIndicesSelectedForUpdate(pcs))
	assert.True(t, IsPCSReplicaSelectedForUpdate(pcs, 3))
	assert.False(t, IsPCSReplicaSelectedForUpdate(pcs, 2))
	assert.Nil(t, PCSReplicaIndicesSelectedForUpdate(nil))

	pcs.Status.UpdateProgress.UpdateEndedAt = &endedAt
	assert.Nil(t, PCSReplicaIndicesSelectedForUpdate(pcs))
}

func TestHasNewPCSReplicaIndicesSelectedForUpdate(t *testing.T) {
	pcs := func(indices ...int32) *grovecorev1beta1.PodCliqueSet {
		result := &grovecorev1beta1.PodCliqueSet{Status: grovecorev1beta1.PodCliqueSetStatus{UpdateProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{}}}
		for _, index := range indices {
			result.Status.UpdateProgress.CurrentlyUpdating = append(result.Status.UpdateProgress.CurrentlyUpdating, grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{ReplicaIndex: index})
		}
		return result
	}

	assert.True(t, HasNewPCSReplicaIndicesSelectedForUpdate(nil, pcs(4)))
	assert.True(t, HasNewPCSReplicaIndicesSelectedForUpdate(pcs(1), pcs(1, 4)))
	assert.False(t, HasNewPCSReplicaIndicesSelectedForUpdate(pcs(1, 4), pcs(1, 4)))
	assert.False(t, HasNewPCSReplicaIndicesSelectedForUpdate(pcs(1, 4), pcs(4)))
}

func TestIsPCSReplicaUnderCoherentUpdate(t *testing.T) {
	coherent := &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}
	endedAt := metav1.Now()
	currentlyUpdating := func(replicaIndex int32, ended *metav1.Time) []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress {
		return []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: replicaIndex, UpdateEndedAt: ended}}
	}
	testCases := []struct {
		description     string
		strategy        *grovecorev1beta1.PodCliqueSetUpdateStrategy
		progress        *grovecorev1beta1.PodCliqueSetUpdateProgress
		pcsReplicaIndex int
		want            bool
	}{
		{"not a coherent update", &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}, &grovecorev1beta1.PodCliqueSetUpdateProgress{CurrentlyUpdating: currentlyUpdating(0, nil)}, 0, false},
		{"coherent update but replica not selected", coherent, &grovecorev1beta1.PodCliqueSetUpdateProgress{CurrentlyUpdating: currentlyUpdating(1, nil)}, 0, false},
		{"coherent update with the second replica selected and open", coherent, &grovecorev1beta1.PodCliqueSetUpdateProgress{CurrentlyUpdating: append(currentlyUpdating(0, nil), currentlyUpdating(1, nil)...)}, 1, true},
		{"coherent update with the replica selected but closed out", coherent, &grovecorev1beta1.PodCliqueSetUpdateProgress{CurrentlyUpdating: currentlyUpdating(0, &endedAt)}, 0, false},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{}
			pcs.Spec.UpdateStrategy = tc.strategy
			pcs.Status.UpdateProgress = tc.progress
			assert.Equal(t, tc.want, IsPCSReplicaUnderCoherentUpdate(pcs, tc.pcsReplicaIndex))
		})
	}
}

func TestGetPodCliqueSet(t *testing.T) {
	tests := []struct {
		// Test case description
		name string
		// objectMeta is the metadata of the object requesting the PCS
		objectMeta metav1.ObjectMeta
		// existingPCS is the existing PodCliqueSet
		existingPCS *grovecorev1beta1.PodCliqueSet
		// expectedPCSName is the expected PCS name
		expectedPCSName string
		// expectError indicates if an error is expected
		expectError bool
	}{
		{
			// Tests successful retrieval of PodCliqueSet
			name: "successful_retrieval",
			objectMeta: metav1.ObjectMeta{
				Name:      "test-pclq",
				Namespace: "default",
				Labels: map[string]string{
					common.LabelPartOfKey: "test-pcs",
				},
			},
			existingPCS: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
				},
			},
			expectedPCSName: "test-pcs",
			expectError:     false,
		},
		{
			// Tests when PodCliqueSet doesn't exist
			name: "pcs_not_found",
			objectMeta: metav1.ObjectMeta{
				Name:      "test-pclq",
				Namespace: "default",
				Labels: map[string]string{
					common.LabelPartOfKey: "test-pcs",
				},
			},
			existingPCS:     nil,
			expectedPCSName: "",
			expectError:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup scheme
			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))

			// Build runtime objects
			runtimeObjs := []runtime.Object{}
			if tc.existingPCS != nil {
				runtimeObjs = append(runtimeObjs, tc.existingPCS)
			}

			// Create fake client
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithRuntimeObjects(runtimeObjs...).
				Build()

			// Call function
			ctx := context.Background()
			pcs, err := GetPodCliqueSet(ctx, fakeClient, tc.objectMeta)

			// Verify results
			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedPCSName, pcs.Name)
			}
		})
	}
}

// TestGetExpectedPCLQNamesGroupByOwner tests the GetExpectedPCLQNamesGroupByOwner function
func TestGetExpectedPCLQNamesGroupByOwner(t *testing.T) {
	tests := []struct {
		// Test case description
		name string
		// pcs is the PodCliqueSet
		pcs *grovecorev1beta1.PodCliqueSet
		// expectedPCLQNamesForPCS are expected clique names owned by PCS
		expectedPCLQNamesForPCS []string
		// expectedPCLQNamesForPCSG are expected clique names owned by PCSG
		expectedPCLQNamesForPCSG []string
	}{
		{
			// Tests with mixed ownership
			name: "mixed_ownership",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{Name: "standalone1"},
							{Name: "in-sg1"},
							{Name: "standalone2"},
							{Name: "in-sg2"},
						},
						PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
							{
								Name:        "sg1",
								CliqueNames: []string{"in-sg1"},
							},
							{
								Name:        "sg2",
								CliqueNames: []string{"in-sg2"},
							},
						},
					},
				},
			},
			expectedPCLQNamesForPCS:  []string{"standalone1", "standalone2"},
			expectedPCLQNamesForPCSG: []string{"in-sg1", "in-sg2"},
		},
		{
			// Tests with all cliques owned by PCS
			name: "all_owned_by_pcs",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{Name: "clique1"},
							{Name: "clique2"},
						},
					},
				},
			},
			expectedPCLQNamesForPCS:  []string{"clique1", "clique2"},
			expectedPCLQNamesForPCSG: []string{},
		},
		{
			// Tests with all cliques owned by PCSG
			name: "all_owned_by_pcsg",
			pcs: &grovecorev1beta1.PodCliqueSet{
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{Name: "clique1"},
							{Name: "clique2"},
						},
						PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
							{
								Name:        "sg1",
								CliqueNames: []string{"clique1", "clique2"},
							},
						},
					},
				},
			},
			expectedPCLQNamesForPCS:  []string{},
			expectedPCLQNamesForPCSG: []string{"clique1", "clique2"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcsNames, pcsgNames := GetExpectedPCLQNamesGroupByOwner(tc.pcs)
			assert.Equal(t, sets.New(tc.expectedPCLQNamesForPCS...), pcsNames)
			assert.Equal(t, sets.New(tc.expectedPCLQNamesForPCSG...), pcsgNames)
		})
	}
}

func TestCountStandalonePCLQs(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		expected int
	}{
		{
			name: "no standalone clique, only a scaling group",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithScalingGroupConfig("sg", []string{"c"}, 4, 2).Build(),
			expected: 0,
		},
		{
			name: "standalone cliques only",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithStandaloneCliqueReplicas("clq-b", 1).Build(),
			expected: 2,
		},
		{
			name: "standalone clique and scaling group",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithScalingGroupConfig("sg", []string{"c"}, 4, 2).Build(),
			expected: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := CountStandalonePCLQs(tt.pcs)
			assert.Equal(t, tt.expected, actual)
		})
	}
}

func TestGetStandalonePCLQReplicasFromPCSTemplateSpec(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		expected map[string]int32
	}{
		{
			name: "no standalone clique yields empty map",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithScalingGroupConfig("sg", []string{"c"}, 4, 2).Build(),
			expected: map[string]int32{},
		},
		{
			name: "standalone cliques only",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithStandaloneCliqueReplicas("clq-b", 1).Build(),
			expected: map[string]int32{"clq-a": 3, "clq-b": 1},
		},
		{
			name: "excludes scaling group member cliques",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithScalingGroupConfig("sg", []string{"c"}, 4, 2).Build(),
			expected: map[string]int32{"clq-a": 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := GetStandalonePCLQReplicasFromPCSTemplateSpec(tt.pcs)
			assert.Equal(t, tt.expected, actual)
		})
	}
}

func TestIsPCSReplicaAvailable(t *testing.T) {
	availablePCLQ := grovecorev1beta1.PodClique{
		Spec: grovecorev1beta1.PodCliqueSpec{
			Replicas:     1,
			MinAvailable: ptr.To(int32(1)),
		},
		Status: grovecorev1beta1.PodCliqueStatus{ReadyReplicas: 1},
	}
	availablePCSG := grovecorev1beta1.PodCliqueScalingGroup{
		Spec: grovecorev1beta1.PodCliqueScalingGroupSpec{
			Replicas:     1,
			MinAvailable: ptr.To(int32(1)),
		},
		Status: grovecorev1beta1.PodCliqueScalingGroupStatus{AvailableReplicas: 1},
	}
	terminatingPCLQ := availablePCLQ
	terminatingPCLQ.DeletionTimestamp = ptr.To(metav1.Now())
	terminatingPCLQ.Finalizers = []string{"test"}
	terminatingPCSG := availablePCSG
	terminatingPCSG.DeletionTimestamp = ptr.To(metav1.Now())
	terminatingPCSG.Finalizers = []string{"test"}
	unavailablePCLQ := availablePCLQ
	unavailablePCLQ.Status.ReadyReplicas = 0
	unavailablePCSG := availablePCSG
	unavailablePCSG.Status.AvailableReplicas = 0
	zeroPCLQ := unavailablePCLQ
	zeroPCLQ.Spec.Replicas = 0
	zeroPCSG := unavailablePCSG
	zeroPCSG.Spec.Replicas = 0

	tests := []struct {
		name                        string
		expectedStandalonePCLQCount int
		expectedPCSGCount           int
		standalonePCLQs             []grovecorev1beta1.PodClique
		pcsgs                       []grovecorev1beta1.PodCliqueScalingGroup
		want                        bool
	}{
		{
			name:                        "all expected resources are available",
			expectedStandalonePCLQCount: 1,
			expectedPCSGCount:           1,
			standalonePCLQs:             []grovecorev1beta1.PodClique{availablePCLQ},
			pcsgs:                       []grovecorev1beta1.PodCliqueScalingGroup{availablePCSG},
			want:                        true,
		},
		{name: "no resources are expected", want: true},
		{name: "missing standalone PodClique", expectedStandalonePCLQCount: 1},
		{name: "missing PodCliqueScalingGroup", expectedPCSGCount: 1},
		{name: "terminating standalone PodClique", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{terminatingPCLQ}},
		{name: "terminating PodCliqueScalingGroup", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{terminatingPCSG}},
		{name: "standalone PodClique is below min available", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{unavailablePCLQ}},
		{name: "PodCliqueScalingGroup is below min available", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{unavailablePCSG}},
		{name: "standalone PodClique scaled to zero is available", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{zeroPCLQ}, want: true},
		{name: "PodCliqueScalingGroup scaled to zero is available", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{zeroPCSG}, want: true},
		{name: "additional unavailable standalone PodClique makes the replica unavailable", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{availablePCLQ, unavailablePCLQ}},
		{name: "additional terminating standalone PodClique does not affect availability", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{availablePCLQ, terminatingPCLQ}, want: true},
		{name: "additional unavailable PodCliqueScalingGroup makes the replica unavailable", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{availablePCSG, unavailablePCSG}},
		{name: "additional terminating PodCliqueScalingGroup does not affect availability", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{availablePCSG, terminatingPCSG}, want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := IsPCSReplicaAvailable(
				test.expectedStandalonePCLQCount,
				test.expectedPCSGCount,
				test.standalonePCLQs,
				test.pcsgs,
			)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestHasSufficientScheduledReplicasForPCSReplica(t *testing.T) {
	scheduledPCLQ := grovecorev1beta1.PodClique{
		Spec:   grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To(int32(1))},
		Status: grovecorev1beta1.PodCliqueStatus{ScheduledReplicas: 1},
	}
	scheduledPCSG := grovecorev1beta1.PodCliqueScalingGroup{
		Spec:   grovecorev1beta1.PodCliqueScalingGroupSpec{Replicas: 1, MinAvailable: ptr.To(int32(1))},
		Status: grovecorev1beta1.PodCliqueScalingGroupStatus{ScheduledReplicas: 1},
	}
	terminatingPCLQ := scheduledPCLQ
	terminatingPCLQ.DeletionTimestamp = ptr.To(metav1.Now())
	terminatingPCLQ.Finalizers = []string{"test"}
	terminatingPCSG := scheduledPCSG
	terminatingPCSG.DeletionTimestamp = ptr.To(metav1.Now())
	terminatingPCSG.Finalizers = []string{"test"}
	insufficientPCLQ := scheduledPCLQ
	insufficientPCLQ.Status.ScheduledReplicas = 0
	insufficientPCSG := scheduledPCSG
	insufficientPCSG.Status.ScheduledReplicas = 0
	zeroPCLQ := insufficientPCLQ
	zeroPCLQ.Spec.Replicas = 0
	zeroPCSG := insufficientPCSG
	zeroPCSG.Spec.Replicas = 0

	tests := []struct {
		name                        string
		expectedStandalonePCLQCount int
		expectedPCSGCount           int
		standalonePCLQs             []grovecorev1beta1.PodClique
		pcsgs                       []grovecorev1beta1.PodCliqueScalingGroup
		want                        bool
	}{
		{
			name:                        "all expected resources have sufficient scheduled replicas",
			expectedStandalonePCLQCount: 1,
			expectedPCSGCount:           1,
			standalonePCLQs:             []grovecorev1beta1.PodClique{scheduledPCLQ},
			pcsgs:                       []grovecorev1beta1.PodCliqueScalingGroup{scheduledPCSG},
			want:                        true,
		},
		{name: "no resources are expected", want: true},
		{name: "missing standalone PodClique", expectedStandalonePCLQCount: 1},
		{name: "missing PodCliqueScalingGroup", expectedPCSGCount: 1},
		{name: "terminating standalone PodClique", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{terminatingPCLQ}},
		{name: "terminating PodCliqueScalingGroup", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{terminatingPCSG}},
		{name: "standalone PodClique has insufficient scheduled replicas", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{insufficientPCLQ}},
		{name: "PodCliqueScalingGroup has insufficient scheduled replicas", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{insufficientPCSG}},
		{name: "standalone PodClique scaled to zero is sufficient", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{zeroPCLQ}, want: true},
		{name: "PodCliqueScalingGroup scaled to zero is sufficient", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{zeroPCSG}, want: true},
		{name: "additional standalone PodClique prevents an exact match", expectedStandalonePCLQCount: 1, standalonePCLQs: []grovecorev1beta1.PodClique{scheduledPCLQ, scheduledPCLQ}},
		{name: "additional PodCliqueScalingGroup prevents an exact match", expectedPCSGCount: 1, pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{scheduledPCSG, scheduledPCSG}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := HasSufficientScheduledReplicasForPCSReplica(
				test.expectedStandalonePCLQCount,
				test.expectedPCSGCount,
				test.standalonePCLQs,
				test.pcsgs,
			)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestGetPCSGMinAvailableFromPCSTemplateSpec(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		expected map[string]int32
	}{
		{
			name:     "no scaling group yields empty map",
			pcs:      testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").WithStandaloneCliqueReplicas("clq-a", 3).Build(),
			expected: map[string]int32{},
		},
		{
			name: "one entry per scaling group",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithScalingGroupConfig("sg-a", []string{"c1"}, 4, 2).
				WithScalingGroupConfig("sg-b", []string{"c2"}, 3, 1).Build(),
			expected: map[string]int32{"sg-a": 2, "sg-b": 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := GetPCSGMinAvailableFromPCSTemplateSpec(tt.pcs)
			assert.Equal(t, tt.expected, actual)
		})
	}
}

func TestGetPCSGReplicasFromPCSTemplateSpec(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		expected map[string]int32
	}{
		{
			name:     "no scaling group yields empty map",
			pcs:      testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").WithStandaloneCliqueReplicas("clq-a", 3).Build(),
			expected: map[string]int32{},
		},
		{
			name: "one entry per scaling group",
			pcs: testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
				WithScalingGroupConfig("sg-a", []string{"c1"}, 4, 2).
				WithScalingGroupConfig("sg-b", []string{"c2"}, 3, 1).Build(),
			expected: map[string]int32{"sg-a": 4, "sg-b": 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := GetPCSGReplicasFromPCSTemplateSpec(tt.pcs)
			assert.Equal(t, tt.expected, actual)
		})
	}
}

// TestIsStandalonePCLQ verifies a PodClique is standalone unless it is a member of a
// PodCliqueScalingGroup.
func TestIsStandalonePCLQTemplate(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "uid").
		WithStandaloneClique("standalone-clq").
		WithScalingGroupConfig("sg", []string{"member-clq"}, 4, 2).
		Build()
	tests := []struct {
		name       string
		cliqueName string
		expected   bool
	}{
		{"clique not in any scaling group is standalone", "standalone-clq", true},
		{"clique that is a scaling group member is not standalone", "member-clq", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actual := IsStandalonePCLQTemplate(pcs, tc.cliqueName)
			assert.Equal(t, tc.expected, actual)
		})
	}
}

func TestGetPodCliqueSetReplicaIndexFromPodCliqueFQN(t *testing.T) {
	testCases := []struct {
		description   string
		pcsName       string
		pclqFQNName   string
		expectedIndex int
		expectedErr   bool
	}{
		{
			description:   "PodClique and PCS name without hyphen",
			pcsName:       "inference",
			pclqFQNName:   "inference-0-prefill",
			expectedIndex: 0,
			expectedErr:   false,
		},
		{
			description:   "PodClique name with hyphen and PCS name without hyphen",
			pcsName:       "inference",
			pclqFQNName:   "inference-1-prefill-leader",
			expectedIndex: 1,
			expectedErr:   false,
		},
		{
			description:   "PodClique name with hyphen and PCS name with hyphen",
			pcsName:       "pcs-inference",
			pclqFQNName:   "pcs-inference-2-prefill-worker",
			expectedIndex: 2,
			expectedErr:   false,
		},
		{
			description: "Malformed PodClique FQN name",
			pcsName:     "inference",
			pclqFQNName: "inference-prefill",
			expectedErr: true,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			index, err := GetPodCliqueSetReplicaIndexFromPodCliqueFQN(tc.pcsName, tc.pclqFQNName)
			if tc.expectedErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedIndex, index)
			}
		})
	}
}

// TestCollectPCSReplicaIndicesWithRemainingResourcesSkipsEmptyPCSReplicaIndices
// verifies that nil and empty PCS replica indices skip the resource callback.
func TestCollectPCSReplicaIndicesWithRemainingResourcesSkipsEmptyPCSReplicaIndices(t *testing.T) {
	t.Parallel()

	resources := []pcsReplicaIndexTestResource{
		{pcsReplicaIndex: 2, inScope: true},
	}
	callbackCalls := 0
	getPCSReplicaIndex := func(resource *pcsReplicaIndexTestResource) (int, bool, error) {
		callbackCalls++
		return getPCSReplicaIndexForTestResource(resource)
	}

	indices, err := CollectPCSReplicaIndicesWithRemainingResources(
		nil, resources, getPCSReplicaIndex,
	)
	require.NoError(t, err)
	assert.Nil(t, indices)

	indices, err = CollectPCSReplicaIndicesWithRemainingResources(
		[]int{}, resources, getPCSReplicaIndex,
	)
	require.NoError(t, err)
	assert.Nil(t, indices)
	assert.Zero(t, callbackCalls)
}

// TestCollectPCSReplicaIndicesWithRemainingResourcesWithoutResources verifies
// that nil and empty resource slices return no indices and invoke no callback.
func TestCollectPCSReplicaIndicesWithRemainingResourcesWithoutResources(t *testing.T) {
	t.Parallel()

	callbackCalls := 0
	getPCSReplicaIndex := func(resource *pcsReplicaIndexTestResource) (int, bool, error) {
		callbackCalls++
		return getPCSReplicaIndexForTestResource(resource)
	}
	var resources []pcsReplicaIndexTestResource

	indices, err := CollectPCSReplicaIndicesWithRemainingResources(
		[]int{0, 2}, resources, getPCSReplicaIndex,
	)
	require.NoError(t, err)
	assert.Equal(t, []int{}, indices)

	indices, err = CollectPCSReplicaIndicesWithRemainingResources(
		[]int{0, 2}, []pcsReplicaIndexTestResource{}, getPCSReplicaIndex,
	)
	require.NoError(t, err)
	assert.Equal(t, []int{}, indices)
	assert.Zero(t, callbackCalls)
}

// TestCollectPCSReplicaIndicesWithRemainingResourcesReturnsSortedRequestedIndices
// verifies sorting, deduplication, valid index zero, and independent filtering by
// observation scope and requested indices. Neither input slice may be modified.
func TestCollectPCSReplicaIndicesWithRemainingResourcesReturnsSortedRequestedIndices(t *testing.T) {
	t.Parallel()

	pcsReplicaIndices := []int{4, 2, 0, 6, 4}
	resources := []pcsReplicaIndexTestResource{
		{pcsReplicaIndex: 4, inScope: true},
		{pcsReplicaIndex: 2, inScope: true},
		{pcsReplicaIndex: 7, inScope: true},
		{pcsReplicaIndex: 0, inScope: true},
		{pcsReplicaIndex: 4, inScope: true},
		{pcsReplicaIndex: 6, inScope: false},
	}
	pcsReplicaIndicesBefore := slices.Clone(pcsReplicaIndices)
	resourcesBefore := slices.Clone(resources)

	indices, err := CollectPCSReplicaIndicesWithRemainingResources(
		pcsReplicaIndices, resources, getPCSReplicaIndexForTestResource,
	)

	require.NoError(t, err)
	assert.Equal(t, []int{0, 2, 4}, indices)
	assert.Equal(t, pcsReplicaIndicesBefore, pcsReplicaIndices)
	assert.Equal(t, resourcesBefore, resources)
}

// TestCollectPCSReplicaIndicesWithRemainingResourcesExcludesResourcesOutsideScope
// verifies that inScope=false excludes even requested indices, including zero.
func TestCollectPCSReplicaIndicesWithRemainingResourcesExcludesResourcesOutsideScope(t *testing.T) {
	t.Parallel()

	resources := []pcsReplicaIndexTestResource{
		{pcsReplicaIndex: 0, inScope: false},
		{pcsReplicaIndex: 2, inScope: false},
	}

	indices, err := CollectPCSReplicaIndicesWithRemainingResources(
		[]int{0, 2}, resources, getPCSReplicaIndexForTestResource,
	)

	require.NoError(t, err)
	assert.Equal(t, []int{}, indices)
}

// TestCollectPCSReplicaIndicesWithRemainingResourcesDiscardsIndicesOnError
// verifies that errors override either inScope value and discard all indices.
// Finding every requested index must not skip errors from later resources.
func TestCollectPCSReplicaIndicesWithRemainingResourcesDiscardsIndicesOnError(t *testing.T) {
	t.Parallel()

	callbackError := errors.New("PCS replica index resolution failed")
	for _, inScope := range []bool{false, true} {
		resources := []pcsReplicaIndexTestResource{
			{pcsReplicaIndex: 2, inScope: true},
			{pcsReplicaIndex: 4, inScope: true},
			{pcsReplicaIndex: 7, inScope: inScope, err: callbackError},
		}

		indices, err := CollectPCSReplicaIndicesWithRemainingResources(
			[]int{2, 4}, resources, getPCSReplicaIndexForTestResource,
		)

		assert.Same(t, callbackError, err, "inScope=%t", inScope)
		assert.Nil(t, indices, "inScope=%t", inScope)
	}
}

// pcsReplicaIndexTestResource supplies an index-resolution result for collector tests.
type pcsReplicaIndexTestResource struct {
	pcsReplicaIndex int
	inScope         bool
	err             error
}

// getPCSReplicaIndexForTestResource returns the fixture's index, scope flag, and error.
func getPCSReplicaIndexForTestResource(resource *pcsReplicaIndexTestResource) (int, bool, error) {
	return resource.pcsReplicaIndex, resource.inScope, resource.err
}
