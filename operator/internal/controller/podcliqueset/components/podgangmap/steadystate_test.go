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
	"strconv"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
)

const (
	testNamespace = "default"
	testPCSName   = "pcs"
	testPCSUID    = "uid"
	testGenHash   = "hash1"
	testPCSGName  = "sg"
)

func TestBuildBootstrapEntries(t *testing.T) {
	tests := []struct {
		name             string
		pcs              *grovecorev1beta1.PodCliqueSet
		existingPodGangs []groveschedulerv1alpha1.PodGang
		expectedRoles    []grovecorev1beta1.PodGangEntryRole
		assertEntries    func(t *testing.T, entries []grovecorev1beta1.PodGangEntry)
	}{
		{
			name: "standalone clique only, no scaling group",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{grovecorev1beta1.PodGangEntryRoleAnchor},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Equal(t, int32(3), anchor.PodCliques["clq-a"])
				assert.Empty(t, anchor.PCSGReplicaIndices)
				assert.Nil(t, anchor.DependsOn)
			},
		},
		{
			name: "scaling group only, no standalone clique, replicas equal minAvailable",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 2, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{grovecorev1beta1.PodGangEntryRoleAnchor},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Empty(t, anchor.PodCliques)
				assert.Equal(t, []int32{0, 1}, anchor.PCSGReplicaIndices[testPCSGName])
			},
		},
		{
			name: "scaling group only, replicas above minAvailable yields tail",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 4, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
				grovecorev1beta1.PodGangEntryRoleTail,
			},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Empty(t, anchor.PodCliques)
				assert.Equal(t, []int32{0, 1}, anchor.PCSGReplicaIndices[testPCSGName])
				tail := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleTail)
				assert.Equal(t, []int32{2, 3}, tail.PCSGReplicaIndices[testPCSGName])
				assert.Equal(t, []string{anchor.Epoch}, tail.DependsOn)
			},
		},
		{
			name: "standalone clique and scaling group together",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 4, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
				grovecorev1beta1.PodGangEntryRoleTail,
			},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Equal(t, int32(3), anchor.PodCliques["clq-a"])
				assert.Equal(t, []int32{0, 1}, anchor.PCSGReplicaIndices[testPCSGName])
				tail := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleTail)
				assert.Equal(t, []int32{2, 3}, tail.PCSGReplicaIndices[testPCSGName])
			},
		},
		{
			name: "reuses anchor epoch from an existing anchor PodGang",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			existingPodGangs: []groveschedulerv1alpha1.PodGang{
				*podGangWithEpochRole("pg-anchor", "500", grovecorev1beta1.PodGangEntryRoleAnchor),
			},
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{grovecorev1beta1.PodGangEntryRoleAnchor},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Equal(t, "500", anchor.Epoch)
			},
		},
		{
			name: "reuses anchor and tail epochs from existing PodGangs",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 4, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			existingPodGangs: []groveschedulerv1alpha1.PodGang{
				*podGangWithEpochRole("pg-anchor", "500", grovecorev1beta1.PodGangEntryRoleAnchor),
				*podGangWithEpochRole("pg-tail", "600", grovecorev1beta1.PodGangEntryRoleTail),
			},
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
				grovecorev1beta1.PodGangEntryRoleTail,
			},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Equal(t, "500", anchor.Epoch)
				tail := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleTail)
				assert.Equal(t, "600", tail.Epoch)
			},
		},
		{
			name: "reuses anchor epoch and assigns tail epoch when no tail PodGang exists",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 4, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			existingPodGangs: []groveschedulerv1alpha1.PodGang{
				*podGangWithEpochRole("pg-anchor", "500", grovecorev1beta1.PodGangEntryRoleAnchor),
			},
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
				grovecorev1beta1.PodGangEntryRoleTail,
			},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Equal(t, "500", anchor.Epoch)
				// The tail epoch is assigned after the anchor epoch so anchor < tail holds.
				tail := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleTail)
				assert.Equal(t, "501", tail.Epoch)
				assert.Equal(t, []string{"500"}, tail.DependsOn)
			},
		},
		{
			name: "assigns all epochs when no anchor PodGang exists even if a tail PodGang carries one",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 4, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			existingPodGangs: []groveschedulerv1alpha1.PodGang{
				*podGangWithEpochRole("pg-tail", "600", grovecorev1beta1.PodGangEntryRoleTail),
			},
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
				grovecorev1beta1.PodGangEntryRoleTail,
			},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				// No anchor PodGang to reuse, so all epochs are assigned from the clock and the orphan
				// tail epoch is ignored. anchor < tail holds.
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				tail := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleTail)
				assert.NotEqual(t, "600", tail.Epoch)
				assert.Less(t, anchor.Epoch, tail.Epoch)
			},
		},
		{
			name: "assigns epochs when existing PodGangs carry no epoch label (legacy)",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
				Build(),
			existingPodGangs: []groveschedulerv1alpha1.PodGang{
				*testutils.NewPodGangBuilder("pg-legacy", testNamespace).Build(),
			},
			expectedRoles: []grovecorev1beta1.PodGangEntryRole{grovecorev1beta1.PodGangEntryRoleAnchor},
			assertEntries: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				// A clock at 1000ns produces epoch "1000". A legacy PodGang carries no epoch to reuse.
				assert.Equal(t, "1000", anchor.Epoch)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clk := clocktesting.NewFakeClock(time.Unix(0, 1000))
			actual, _ := buildBootstrapEntries(clk, tt.pcs, tt.existingPodGangs)
			assert.Equal(t, tt.expectedRoles, testutils.RolesOf(actual))
			tt.assertEntries(t, actual)
		})
	}
}

func TestEpochByRoleFromPodGangs(t *testing.T) {
	tests := []struct {
		name     string
		podGangs []groveschedulerv1alpha1.PodGang
		expected map[grovecorev1beta1.PodGangEntryRole]int64
	}{
		{
			name:     "no PodGangs yields an empty map",
			podGangs: nil,
			expected: map[grovecorev1beta1.PodGangEntryRole]int64{},
		},
		{
			name: "reads epoch per role",
			podGangs: []groveschedulerv1alpha1.PodGang{
				*podGangWithEpochRole("a", "500", grovecorev1beta1.PodGangEntryRoleAnchor),
				*podGangWithEpochRole("t", "600", grovecorev1beta1.PodGangEntryRoleTail),
			},
			expected: map[grovecorev1beta1.PodGangEntryRole]int64{
				grovecorev1beta1.PodGangEntryRoleAnchor: 500,
				grovecorev1beta1.PodGangEntryRoleTail:   600,
			},
		},
		{
			name: "first PodGang of a role wins",
			podGangs: []groveschedulerv1alpha1.PodGang{
				*podGangWithEpochRole("t1", "600", grovecorev1beta1.PodGangEntryRoleTail),
				*podGangWithEpochRole("t2", "700", grovecorev1beta1.PodGangEntryRoleTail),
			},
			expected: map[grovecorev1beta1.PodGangEntryRole]int64{
				grovecorev1beta1.PodGangEntryRoleTail: 600,
			},
		},
		{
			name: "skips PodGangs missing the epoch or role label",
			podGangs: []groveschedulerv1alpha1.PodGang{
				*testutils.NewPodGangBuilder("no-labels", testNamespace).Build(),
				*testutils.NewPodGangBuilder("epoch-only", testNamespace).
					WithLabels(map[string]string{apicommon.LabelEpoch: "500"}).Build(),
			},
			expected: map[grovecorev1beta1.PodGangEntryRole]int64{},
		},
		{
			name: "skips a PodGang whose epoch label is not an integer",
			podGangs: []groveschedulerv1alpha1.PodGang{
				*podGangWithEpochRole("bad", "not-a-number", grovecorev1beta1.PodGangEntryRoleAnchor),
			},
			expected: map[grovecorev1beta1.PodGangEntryRole]int64{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := epochByRoleFromPodGangs(tt.podGangs)
			assert.Equal(t, tt.expected, actual)
		})
	}
}

func TestSyncEntries(t *testing.T) {
	tests := []struct {
		name            string
		pcs             *grovecorev1beta1.PodCliqueSet
		existingEntries []grovecorev1beta1.PodGangEntry
		standalonePCLQs []grovecorev1beta1.PodClique
		pcsgs           []grovecorev1beta1.PodCliqueScalingGroup
		assertResult    func(t *testing.T, entries []grovecorev1beta1.PodGangEntry)
	}{
		{
			name: "no change keeps entries as is",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 2, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).Build(),
			existingEntries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(map[string]int32{"clq-a": 3}, map[string][]int32{testPCSGName: {0, 1}}),
				scaleOutEntry(nil),
			},
			standalonePCLQs: []grovecorev1beta1.PodClique{standalonePCLQ("clq-a", 3)},
			pcsgs:           []grovecorev1beta1.PodCliqueScalingGroup{pcsg(2)},
			assertResult: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Equal(t, []int32{0, 1}, anchor.PCSGReplicaIndices[testPCSGName])
				assert.Equal(t, int32(3), anchor.PodCliques["clq-a"])
			},
		},
		{
			name: "scale out appends new index to scaleout entry",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 2, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).Build(),
			existingEntries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{testPCSGName: {0, 1}}),
				scaleOutEntry(nil),
			},
			pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{pcsg(3)},
			assertResult: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				scaleOut := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleScaleOut)
				assert.Equal(t, []int32{2}, scaleOut.PCSGReplicaIndices[testPCSGName])
			},
		},
		{
			name: "scale in drains only the scaleout entry",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 4, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).Build(),
			existingEntries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{testPCSGName: {0, 1}}),
				tailEntry(map[string][]int32{testPCSGName: {2, 3}}),
				scaleOutEntry(map[string][]int32{testPCSGName: {4, 5}}),
			},
			pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{pcsg(4)},
			assertResult: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				// live=4, current=6, drain 2: both come from the scaleout entry (highest indices first).
				assert.Empty(t, testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleScaleOut).PCSGReplicaIndices[testPCSGName])
				assert.Equal(t, []int32{2, 3}, testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleTail).PCSGReplicaIndices[testPCSGName])
				// The anchor is never drained; its MinAvailable indices are preserved.
				assert.Equal(t, []int32{0, 1}, testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor).PCSGReplicaIndices[testPCSGName])
			},
		},
		{
			name: "scale in drains tail when scaleout has no indices",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 4, 2).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).Build(),
			existingEntries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{testPCSGName: {0, 1}}),
				tailEntry(map[string][]int32{testPCSGName: {2, 3}}),
				scaleOutEntry(nil),
			},
			pcsgs: []grovecorev1beta1.PodCliqueScalingGroup{pcsg(3)},
			assertResult: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				// live=3, current=4, drain 1: the scaleout entry has nothing, so the tail is drained.
				assert.Empty(t, testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleScaleOut).PCSGReplicaIndices[testPCSGName])
				assert.Equal(t, []int32{2}, testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleTail).PCSGReplicaIndices[testPCSGName])
				// The anchor is never drained; its MinAvailable indices are preserved.
				assert.Equal(t, []int32{0, 1}, testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor).PCSGReplicaIndices[testPCSGName])
			},
		},
		{
			name: "standalone pod count refreshed from live replicas",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithStandaloneCliqueReplicas("clq-a", 3).
				WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).Build(),
			existingEntries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(map[string]int32{"clq-a": 3}, nil),
			},
			standalonePCLQs: []grovecorev1beta1.PodClique{standalonePCLQ("clq-a", 5)},
			assertResult: func(t *testing.T, entries []grovecorev1beta1.PodGangEntry) {
				anchor := testutils.EntryByRole(entries, grovecorev1beta1.PodGangEntryRoleAnchor)
				assert.Equal(t, int32(5), anchor.PodCliques["clq-a"])
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clk := clocktesting.NewFakeClock(time.Unix(0, 5000))
			pgm := &grovecorev1beta1.PodGangMap{Spec: grovecorev1beta1.PodGangMapSpec{Entries: tt.existingEntries}}
			actual, err := reconcileEntries(clk, tt.pcs, 0, pgm, nil, tt.standalonePCLQs, tt.pcsgs)
			require.NoError(t, err)
			tt.assertResult(t, actual)
		})
	}
}

// TestReconcileEntriesScalesStandalonePodCliqueDuringReplicaRecreation verifies that a
// waiting replica follows its live PodClique count without changing its entry's generation or identity.
func TestReconcileEntriesScalesStandalonePodCliqueDuringReplicaRecreation(t *testing.T) {
	t.Parallel()

	const (
		cliqueName             = "clq-a"
		waitingPCSReplicaIndex = 1
	)

	tests := []struct {
		name     string
		replicas int32
	}{
		{name: "scale out a waiting replica", replicas: 5},
		{name: "scale in a waiting replica", replicas: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			startedAt := metav1.NewTime(time.Unix(100, 0))
			pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, testPCSUID).
				WithReplicas(2).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder(cliqueName).
						WithReplicas(3).
						WithMinAvailable(2).
						Build(),
				).
				WithPodCliqueSetGenerationHash(new("S1")).
				WithAppliedSchedulingConfigurationHash(new("scheduling-S0")).
				WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
					RequiresReplicaRecreation:         new(true),
					TargetSchedulingConfigurationHash: new("scheduling-S1"),
					PreviousGenerationHash:            new("S0"),
					UpdateStartedAt:                   startedAt,
					CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{
						{
							ReplicaIndex:    0,
							UpdateStartedAt: startedAt,
							Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
								TargetReplicaIndex: 0,
							},
						},
					},
				}).
				Build()

			pclq := testutils.NewPodCliqueBuilder(
				pcs.Name, pcs.UID, cliqueName, pcs.Namespace, waitingPCSReplicaIndex,
			).
				WithReplicas(tc.replicas).
				WithMinAvailable(1).
				WithLabels(map[string]string{
					apicommon.LabelPodCliqueSetGenerationHash: "S0",
				}).
				Build()

			anchor := testutils.NewPodGangEntryBuilder("S0", "100").
				WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
				WithPodCliques(map[string]int32{cliqueName: 3}).
				Build()
			pgm := testutils.NewPodGangMapBuilder(
				pcs.Name, pcs.Namespace, pcs.UID, waitingPCSReplicaIndex,
			).
				WithEntries(anchor).
				Build()

			before := pgm.DeepCopy()
			want := pgm.DeepCopy()
			want.Spec.Entries[0].PodCliques[cliqueName] = tc.replicas

			got, err := reconcileEntries(
				clocktesting.NewFakeClock(startedAt.Time),
				pcs,
				waitingPCSReplicaIndex,
				pgm,
				nil,
				[]grovecorev1beta1.PodClique{*pclq},
				nil,
			)

			require.NoError(t, err)
			assert.Equal(t, want.Spec.Entries, got,
				"only the standalone PodClique count should change")
			assert.Equal(t, before, pgm,
				"reconciliation must not mutate the snapshot")
		})
	}
}

// TestReconcileStandaloneCliqueCountAcrossAnchors verifies a standalone clique's counts are driven
// toward the desired total by adding to the highest-epoch anchor on scale-out and draining the
// highest-epoch anchor first on scale-in, spilling to the next-highest as each empties. It does
// not clamped to MinAvailable, so a scale-in can drain every anchor to zero.
func TestReconcileStandaloneCliqueCountAcrossAnchors(t *testing.T) {
	const clique = "clq-a"
	// anchorsHighestFirst builds anchor entries ordered by descending epoch, as
	// getAnchorEntriesByEpochDesc returns them. Anchor index i is stamped with epoch 100+i, so
	// the i-th count is anchor index len-1-i.
	anchorsHighestFirst := func(countsByIndex ...int32) []*grovecorev1beta1.PodGangEntry {
		anchors := make([]*grovecorev1beta1.PodGangEntry, 0, len(countsByIndex))
		for i := len(countsByIndex) - 1; i >= 0; i-- {
			entry := testutils.NewPodGangEntryBuilder(testGenHash, strconv.Itoa(100+i)).
				WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
				WithPodCliques(map[string]int32{clique: countsByIndex[i]}).
				Build()
			anchors = append(anchors, &entry)
		}
		return anchors
	}

	tests := []struct {
		name         string
		counts       []int32 // per anchor index (0..n)
		desiredTotal int32
		expected     []int32 // per anchor index (0..n)
	}{
		{"single anchor is set to the desired total", []int32{3}, 5, []int32{5}},
		{"no change when the desired total already matches", []int32{3, 3, 3}, 9, []int32{3, 3, 3}},
		{"scale-out adds to the highest anchor", []int32{3, 3, 3}, 11, []int32{3, 3, 5}},
		{"scale-in drains the highest anchor first", []int32{3, 3, 3}, 7, []int32{3, 3, 1}},
		{"scale-in spills from the highest anchor to the next-highest", []int32{3, 3, 3}, 4, []int32{3, 1, 0}},
		{"scale-in to zero drains every anchor", []int32{3, 3, 3}, 0, []int32{0, 0, 0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			anchors := anchorsHighestFirst(tc.counts...)

			reconcileStandaloneCliqueCountAcrossAnchors(anchors, clique, tc.desiredTotal)

			actual := make([]int32, len(tc.expected))
			for pos, anchor := range anchors {
				actual[len(anchors)-1-pos] = anchor.PodCliques[clique]
			}
			assert.Equal(t, tc.expected, actual)
		})
	}
}

// TestEnsureScaleOutEntry verifies a ScaleOut entry is added only when a current-generation anchor exists
// to depend it on, and that entries are left unchanged for a replica still frozen at the old generation
// during a coherent update, where no current-generation anchor is present yet.
func TestEnsureScaleOutEntry(t *testing.T) {
	clk := clocktesting.NewFakeClock(time.Now())
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
		WithScalingGroupConfig(testPCSGName, []string{"c"}, 2, 2).
		WithPodCliqueSetGenerationHash(ptr.To(testGenHash)).
		Build()

	t.Run("adds a ScaleOut depending on the current-generation anchor", func(t *testing.T) {
		entries := []grovecorev1beta1.PodGangEntry{
			{Role: grovecorev1beta1.PodGangEntryRoleAnchor, Epoch: "100", PodCliqueSetGenerationHash: testGenHash, PCSGReplicaIndices: map[string][]int32{testPCSGName: {0, 1}}},
		}

		got, err := ensureScaleOutEntry(clk, entries, pcs, "")

		require.NoError(t, err)
		require.Len(t, got, 2)
		scaleOut := testutils.EntryByRole(got, grovecorev1beta1.PodGangEntryRoleScaleOut)
		assert.Equal(t, testGenHash, scaleOut.PodCliqueSetGenerationHash)
		assert.Equal(t, []string{"100"}, scaleOut.DependsOn)
	})

	t.Run("leaves entries unchanged when no current-generation anchor exists yet", func(t *testing.T) {
		entries := []grovecorev1beta1.PodGangEntry{
			{Role: grovecorev1beta1.PodGangEntryRoleAnchor, Epoch: "100", PodCliqueSetGenerationHash: "old-gen", PCSGReplicaIndices: map[string][]int32{testPCSGName: {0, 1}}},
		}

		got, err := ensureScaleOutEntry(clk, entries, pcs, "")

		require.NoError(t, err)
		assert.Equal(t, entries, got)
	})
}

// TestReconcileStandaloneCliqueCountWithNilAnchorMap verifies the count reconcile stays nil-map safe when
// the highest-epoch anchor carries no standalone PodCliques. That happens after a subset coherent update
// where a PodCliqueScalingGroup anchor sits at the highest epoch and its empty PodCliques map round-trips
// to nil through the API server.
func TestReconcileStandaloneCliqueCountWithNilAnchorMap(t *testing.T) {
	const clique = "frontend"
	anchorsHighestFirst := func() []*grovecorev1beta1.PodGangEntry {
		highest := &grovecorev1beta1.PodGangEntry{Role: grovecorev1beta1.PodGangEntryRoleAnchor, Epoch: "200", PCSGReplicaIndices: map[string][]int32{"inference": {1}}}
		base := &grovecorev1beta1.PodGangEntry{Role: grovecorev1beta1.PodGangEntryRoleAnchor, Epoch: "100", PodCliques: map[string]int32{clique: 2}}
		return []*grovecorev1beta1.PodGangEntry{highest, base}
	}

	t.Run("scale-out initializes the nil map on the highest anchor", func(t *testing.T) {
		anchors := anchorsHighestFirst()

		reconcileStandaloneCliqueCountAcrossAnchors(anchors, clique, 3)

		assert.Equal(t, int32(1), anchors[0].PodCliques[clique])
		assert.Equal(t, int32(2), anchors[1].PodCliques[clique])
	})

	t.Run("scale-in skips anchors that do not carry the clique", func(t *testing.T) {
		anchors := anchorsHighestFirst()

		reconcileStandaloneCliqueCountAcrossAnchors(anchors, clique, 1)

		assert.Nil(t, anchors[0].PodCliques)
		assert.Equal(t, int32(1), anchors[1].PodCliques[clique])
	})
}

// TestRemoveEmptyEntries verifies an empty ScaleOut survives only while its referenced anchor is
// non-empty and carries the same PCS generation hash.
func TestRemoveEmptyEntries(t *testing.T) {
	olderGenerationScaleOut := testutils.NewPodGangEntryBuilder("hash0", "099").
		WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).
		WithDependsOn("098").
		Build()
	tests := []struct {
		name      string
		entries   []grovecorev1beta1.PodGangEntry
		wantRoles []grovecorev1beta1.PodGangEntryRole
	}{
		{
			name: "non-empty anchor keeps the empty current-generation ScaleOut",
			entries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{testPCSGName: {0, 1}}),
				scaleOutEntry(nil),
			},
			wantRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
				grovecorev1beta1.PodGangEntryRoleScaleOut,
			},
		},
		{
			name: "empty anchor is removed and its empty ScaleOut is removed with it",
			entries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{testPCSGName: {}}),
				scaleOutEntry(nil),
			},
			wantRoles: []grovecorev1beta1.PodGangEntryRole{},
		},
		{
			name: "empty tail is removed while a non-empty anchor and its ScaleOut remain",
			entries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{testPCSGName: {0, 1}}),
				tailEntry(map[string][]int32{testPCSGName: {}}),
				scaleOutEntry(nil),
			},
			wantRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
				grovecorev1beta1.PodGangEntryRoleScaleOut,
			},
		},
		{
			name: "an unrelated surviving anchor does not retain an empty ScaleOut whose dependency is missing",
			entries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{testPCSGName: {0, 1}}),
				olderGenerationScaleOut,
			},
			wantRoles: []grovecorev1beta1.PodGangEntryRole{
				grovecorev1beta1.PodGangEntryRoleAnchor,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			retained := removeEmptyEntries(tc.entries)
			actualRoles := make([]grovecorev1beta1.PodGangEntryRole, 0, len(retained))
			for _, entry := range retained {
				actualRoles = append(actualRoles, entry.Role)
			}
			assert.Equal(t, tc.wantRoles, actualRoles)
		})
	}
}

// TestRemovePCSGReplicaIndicesAtOrAbove verifies a scale-in removes exactly the PodCliqueScalingGroup
// replica indices at or above the new replica count across the interleaved scale-out, tail and anchor
// entries a coherent update and a later scale-out leave, including an index that sits in an anchor, keeps
// the base anchor's MinAvailable indices, and clears a PodCliqueScalingGroup key that is fully drained.
func TestRemovePCSGReplicaIndicesAtOrAbove(t *testing.T) {
	const pcsgName = "inference"
	tests := []struct {
		name            string
		entries         []grovecorev1beta1.PodGangEntry
		newReplicaCount int32
		wantIndices     [][]int32
	}{
		{
			name: "removes indices at or above the new count across scale-out, tail and anchor entries",
			entries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{pcsgName: {0}}),
				tailEntry(map[string][]int32{pcsgName: {1, 2}}),
				anchorEntry(nil, map[string][]int32{pcsgName: {3}}),
				tailEntry(map[string][]int32{pcsgName: {4, 5}}),
				scaleOutEntry(map[string][]int32{pcsgName: {6, 7}}),
				anchorEntry(nil, map[string][]int32{"other": {0}}),
			},
			newReplicaCount: 3, // scale 8 -> 3, delete indices {3,4,5,6,7}
			wantIndices:     [][]int32{{0}, {1, 2}, nil, nil, nil, nil},
		},
		{
			name: "keeps the base anchor MinAvailable indices when scaling to MinAvailable",
			entries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{pcsgName: {0, 1}}),
				tailEntry(map[string][]int32{pcsgName: {2, 3}}),
			},
			newReplicaCount: 2,
			wantIndices:     [][]int32{{0, 1}, nil},
		},
		{
			name: "scale to zero removes every index",
			entries: []grovecorev1beta1.PodGangEntry{
				anchorEntry(nil, map[string][]int32{pcsgName: {0}}),
				tailEntry(map[string][]int32{pcsgName: {1, 2}}),
			},
			newReplicaCount: 0,
			wantIndices:     [][]int32{nil, nil},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			removePCSGReplicaIndicesAtOrAbove(tc.entries, pcsgName, tc.newReplicaCount)
			for i, want := range tc.wantIndices {
				got, ok := tc.entries[i].PCSGReplicaIndices[pcsgName]
				if want == nil {
					assert.False(t, ok, "entry %d: expected the pcsg key to be removed", i)
					continue
				}
				assert.Equal(t, want, got, "entry %d", i)
			}
		})
	}
}

// TestRemoveEmptyScaleOutEntries checks dependency-relative retention, including older generations,
// missing and drained anchors, and deletion that compacts the slice before visiting the ScaleOut.
func TestRemoveEmptyScaleOutEntries(t *testing.T) {
	tests := []struct {
		name            string
		anchorHash      string
		anchorPods      int32
		dependsOn       []string
		scaleOutIndices map[string][]int32
		wantScaleOut    bool
	}{
		{name: "matching old-generation anchor", anchorHash: "old", anchorPods: 1, dependsOn: []string{"100"}, wantScaleOut: true},
		{name: "mismatched anchor generation", anchorHash: "new", anchorPods: 1, dependsOn: []string{"100"}},
		{name: "missing dependency despite surviving anchor", anchorHash: "old", anchorPods: 1, dependsOn: []string{"99"}},
		{name: "drained anchor", anchorHash: "old", dependsOn: []string{"100"}},
		{name: "no anchor dependency", anchorHash: "old", anchorPods: 1},
		{name: "multiple dependencies", anchorHash: "old", anchorPods: 1, dependsOn: []string{"100", "99"}},
		{name: "non-empty ScaleOut survives missing dependency", anchorHash: "old", anchorPods: 1, dependsOn: []string{"99"}, scaleOutIndices: map[string][]int32{"inference": {2}}, wantScaleOut: true},
		{name: "non-empty ScaleOut survives drained anchor", anchorHash: "old", dependsOn: []string{"100"}, scaleOutIndices: map[string][]int32{"inference": {2}}, wantScaleOut: true},
		{name: "non-empty ScaleOut survives mismatched hash", anchorHash: "new", anchorPods: 1, dependsOn: []string{"100"}, scaleOutIndices: map[string][]int32{"inference": {2}}, wantScaleOut: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			anchor := testutils.NewPodGangEntryBuilder(tc.anchorHash, "100").
				WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
				WithPodCliques(map[string]int32{"router": tc.anchorPods}).Build()
			scaleOut := testutils.NewPodGangEntryBuilder("old", "102").
				WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).
				WithDependsOn(tc.dependsOn...).WithPCSGReplicaIndices(tc.scaleOutIndices).Build()
			emptyTail := testutils.NewPodGangEntryBuilder("old", "101").WithRole(grovecorev1beta1.PodGangEntryRoleTail).Build()
			got := removeEmptyEntries([]grovecorev1beta1.PodGangEntry{emptyTail, anchor, scaleOut})
			want := make([]grovecorev1beta1.PodGangEntry, 0, 2)
			if tc.anchorPods > 0 {
				want = append(want, anchor)
			}
			if tc.wantScaleOut {
				want = append(want, scaleOut)
			}
			assert.Equal(t, want, got)
		})
	}
}

// TestAdvanceEmptyScaleOutWithAnchor checks lockstep advancement in either entry order and verifies
// that only a matching ScaleOut follows an anchor that actually advances in this pass.
func TestAdvanceEmptyScaleOutWithAnchor(t *testing.T) {
	tests := []struct {
		name          string
		anchorHash    string
		anchorPods    map[string]int32
		scaleOutHash  string
		dependsOn     []string
		scaleOutFirst bool
		wantAnchor    string
		wantScaleOut  string
	}{
		{name: "advancing anchor", anchorHash: "old", anchorPods: map[string]int32{"router": 1}, scaleOutHash: "old", dependsOn: []string{"100"}, wantAnchor: "new", wantScaleOut: "new"},
		{name: "ScaleOut precedes advancing anchor", anchorHash: "old", anchorPods: map[string]int32{"router": 1}, scaleOutHash: "old", dependsOn: []string{"100"}, scaleOutFirst: true, wantAnchor: "new", wantScaleOut: "new"},
		{name: "anchor still holds in-scope content", anchorHash: "old", anchorPods: map[string]int32{"frontend": 1, "router": 1}, scaleOutHash: "old", dependsOn: []string{"100"}, wantAnchor: "old", wantScaleOut: "old"},
		{name: "anchor was already current", anchorHash: "new", anchorPods: map[string]int32{"router": 1}, scaleOutHash: "old", dependsOn: []string{"100"}, wantAnchor: "new", wantScaleOut: "old"},
		{name: "pre-existing mismatch is not repaired", anchorHash: "old", anchorPods: map[string]int32{"router": 1}, scaleOutHash: "older", dependsOn: []string{"100"}, wantAnchor: "new", wantScaleOut: "older"},
		{name: "missing dependency", anchorHash: "old", anchorPods: map[string]int32{"router": 1}, scaleOutHash: "old", dependsOn: []string{"99"}, wantAnchor: "new", wantScaleOut: "old"},
		{name: "drained anchor does not advance", anchorHash: "old", scaleOutHash: "old", dependsOn: []string{"100"}, wantAnchor: "old", wantScaleOut: "old"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entries := []grovecorev1beta1.PodGangEntry{
				testutils.NewPodGangEntryBuilder(tc.anchorHash, "100").WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).WithPodCliques(tc.anchorPods).Build(),
				testutils.NewPodGangEntryBuilder(tc.scaleOutHash, "102").WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).WithDependsOn(tc.dependsOn...).Build(),
			}
			want := clonePodGangEntries(entries)
			want[0].PodCliqueSetGenerationHash = tc.wantAnchor
			want[1].PodCliqueSetGenerationHash = tc.wantScaleOut
			if tc.scaleOutFirst {
				entries[0], entries[1] = entries[1], entries[0]
				want[0], want[1] = want[1], want[0]
			}
			mvu := &mvuTemplate{standalonePCLQs: map[string]int32{"frontend": 1}}
			got := advanceFullyDrainedEntries(entries, "new", mvu)
			assert.Equal(t, want, got, "only the generation hashes may change")
		})
	}
}

// TestHeldEntriesReconvergesEmptyScaleOut covers the held and no-more-substeps return path. It must
// advance a matching ScaleOut, remove stale empty entries, and leave the planner snapshot untouched.
func TestHeldEntriesReconvergesEmptyScaleOut(t *testing.T) {
	tests := []struct {
		name         string
		anchorPods   int32
		scaleOutHash string
		wantScaleOut bool
	}{
		{name: "matching ScaleOut advances", anchorPods: 1, scaleOutHash: "old", wantScaleOut: true},
		{name: "mismatched ScaleOut is removed", anchorPods: 1, scaleOutHash: "older"},
		{name: "drained anchor and ScaleOut are removed", scaleOutHash: "old"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			anchor := testutils.NewPodGangEntryBuilder("old", "100").WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
				WithPodCliques(map[string]int32{"router": tc.anchorPods}).Build()
			scaleOut := testutils.NewPodGangEntryBuilder(tc.scaleOutHash, "102").WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).WithDependsOn("100").Build()
			planner := &subStepPlanner{
				pcs: pcsWithCurrentHash("new"), mvu: &mvuTemplate{standalonePCLQs: map[string]int32{"frontend": 1}},
				entries: []grovecorev1beta1.PodGangEntry{anchor, scaleOut},
			}
			before := clonePodGangEntries(planner.entries)
			want := make([]grovecorev1beta1.PodGangEntry, 0, 2)
			if tc.anchorPods > 0 {
				anchor.PodCliqueSetGenerationHash = "new"
				want = append(want, anchor)
			}
			if tc.wantScaleOut {
				scaleOut.PodCliqueSetGenerationHash = "new"
				want = append(want, scaleOut)
			}
			got := planner.heldEntries()
			assert.Equal(t, want, got)
			assert.Equal(t, before, planner.entries, "held reconvergence must not mutate the snapshot")
			planner.entries = got
			assert.Equal(t, got, planner.heldEntries(), "repeated held reconvergence must be idempotent")
		})
	}
}

// TestApplySubStepAdvancesEmptyScaleOut verifies that the final frontend drain advances an old anchor
// still holding out-of-scope inference, along with its empty ScaleOut, before cleanup runs.
func TestApplySubStepAdvancesEmptyScaleOut(t *testing.T) {
	entries := []grovecorev1beta1.PodGangEntry{
		testutils.NewPodGangEntryBuilder("old", "100").WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
			WithPodCliques(map[string]int32{"frontend": 1}).WithPCSGReplicaIndices(map[string][]int32{"inference": {0}}).Build(),
		testutils.NewPodGangEntryBuilder("old", "102").WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).WithDependsOn("100").Build(),
	}
	planner := &subStepPlanner{
		pcs: pcsWithCurrentHash("new"), mvu: &mvuTemplate{standalonePCLQs: map[string]int32{"frontend": 1}}, entries: entries,
	}
	before := clonePodGangEntries(entries)
	got, err := planner.applySubStep(subStep{
		epoch: "200", opensAnchor: true, standalonePCLQCountsToRoll: map[string]int32{"frontend": 1},
	})
	require.NoError(t, err)
	require.Len(t, got, 3)
	wantAnchor := *before[0].DeepCopy()
	wantAnchor.PodCliques["frontend"] = 0
	wantAnchor.PodCliqueSetGenerationHash = "new"
	wantScaleOut := before[1]
	wantScaleOut.PodCliqueSetGenerationHash = "new"
	assert.Equal(t, wantAnchor, got[0])
	assert.Equal(t, wantScaleOut, got[1])
	assert.True(t, componentutils.IsPodGangMapAtSingleGeneration(got, "new"))
	assert.Equal(t, before, planner.entries, "applying a sub-step must not mutate the snapshot")
}

// TestReconcileEntriesPreservesScaleOutIdentity exercises frozen coherent and recreation replicas,
// idle Coherent and ordinary RollingRecreate advancement, and same-pass replacement of a missing current ScaleOut.
func TestReconcileEntriesPreservesScaleOutIdentity(t *testing.T) {
	tests := []struct {
		name             string
		strategy         grovecorev1beta1.UpdateStrategyType
		coherentUpdating bool
		recreation       bool
		anchorHash       string
		scaleOutEpoch    string
		wantHash         string
		wantEpoch        string
	}{
		{name: "frozen coherent replica", strategy: grovecorev1beta1.CoherentStrategy, coherentUpdating: true, anchorHash: "old", scaleOutEpoch: "102", wantHash: "old", wantEpoch: "102"},
		{name: "frozen recreation replica", strategy: grovecorev1beta1.RollingRecreateStrategy, recreation: true, anchorHash: "old", scaleOutEpoch: "102", wantHash: "old", wantEpoch: "102"},
		{name: "idle coherent preserves scale-out epoch during normalization", strategy: grovecorev1beta1.CoherentStrategy, anchorHash: "old", scaleOutEpoch: "102", wantHash: "new", wantEpoch: "102"},
		{name: "ordinary rolling recreate", strategy: grovecorev1beta1.RollingRecreateStrategy, anchorHash: "old", scaleOutEpoch: "102", wantHash: "new", wantEpoch: "102"},
		{name: "same-pass creation and mismatch removal", strategy: grovecorev1beta1.CoherentStrategy, coherentUpdating: true, anchorHash: "new", scaleOutEpoch: "102", wantHash: "new", wantEpoch: "5000"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithScalingGroupConfig(testPCSGName, []string{"c"}, 2, 2).
				WithPodCliqueSetGenerationHash(ptr.To("new")).
				WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: tc.strategy}).Build()
			if tc.coherentUpdating || tc.recreation {
				pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(tc.recreation)}
			}
			entries := []grovecorev1beta1.PodGangEntry{
				testutils.NewPodGangEntryBuilder(tc.anchorHash, "100").WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
					WithPCSGReplicaIndices(map[string][]int32{testPCSGName: {0, 1}}).Build(),
				testutils.NewPodGangEntryBuilder("old", tc.scaleOutEpoch).WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).WithDependsOn("100").Build(),
			}
			pgm := &grovecorev1beta1.PodGangMap{Spec: grovecorev1beta1.PodGangMapSpec{Entries: entries}}
			before := pgm.DeepCopy()
			got, err := reconcileEntries(clocktesting.NewFakeClock(time.Unix(0, 5000)), pcs, 0, pgm, nil, nil, []grovecorev1beta1.PodCliqueScalingGroup{pcsg(2)})
			require.NoError(t, err)
			require.Len(t, got, 2)
			scaleOut := testutils.EntryByRole(got, grovecorev1beta1.PodGangEntryRoleScaleOut)
			assert.Equal(t, tc.wantHash, scaleOut.PodCliqueSetGenerationHash)
			assert.Equal(t, tc.wantEpoch, scaleOut.Epoch)
			assert.Equal(t, []string{"100"}, scaleOut.DependsOn)
			assert.True(t, isPodGangEntryEmpty(scaleOut))
			assert.Equal(t, before, pgm, "steady-state reconciliation must not mutate the snapshot")
		})
	}
}

// podGangWithEpochRole builds a PodGang carrying the grove.io/epoch and grove.io/podgang-role labels.
func podGangWithEpochRole(name, epoch string, role grovecorev1beta1.PodGangEntryRole) *groveschedulerv1alpha1.PodGang {
	return testutils.NewPodGangBuilder(name, testNamespace).
		WithLabels(map[string]string{
			apicommon.LabelEpoch:       epoch,
			apicommon.LabelPodGangRole: string(role),
		}).Build()
}

func anchorEntry(podCliques map[string]int32, pcsgIndices map[string][]int32) grovecorev1beta1.PodGangEntry {
	return testutils.NewPodGangEntryBuilder(testGenHash, "100").
		WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
		WithPodCliques(podCliques).
		WithPCSGReplicaIndices(pcsgIndices).
		Build()
}

func tailEntry(pcsgIndices map[string][]int32) grovecorev1beta1.PodGangEntry {
	return testutils.NewPodGangEntryBuilder(testGenHash, "101").
		WithRole(grovecorev1beta1.PodGangEntryRoleTail).
		WithPCSGReplicaIndices(pcsgIndices).
		WithDependsOn("100").
		Build()
}

func scaleOutEntry(pcsgIndices map[string][]int32) grovecorev1beta1.PodGangEntry {
	return testutils.NewPodGangEntryBuilder(testGenHash, "102").
		WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).
		WithPCSGReplicaIndices(pcsgIndices).
		WithDependsOn("100").
		Build()
}

func standalonePCLQ(cliqueName string, replicas int32) grovecorev1beta1.PodClique {
	return grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{
			Name: apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: testPCSName, Replica: 0}, cliqueName),
		},
		Spec: grovecorev1beta1.PodCliqueSpec{Replicas: replicas},
	}
}

func pcsg(replicas int32) grovecorev1beta1.PodCliqueScalingGroup {
	return grovecorev1beta1.PodCliqueScalingGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name: apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: testPCSName, Replica: 0}, testPCSGName),
		},
		Spec: grovecorev1beta1.PodCliqueScalingGroupSpec{Replicas: replicas, MinAvailable: ptr.To(int32(2))},
	}
}
