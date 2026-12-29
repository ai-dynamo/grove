//go:build e2e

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

package update

import (
	"sort"
	"testing"

	grovev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/e2e/tests"
	updateutils "github.com/ai-dynamo/grove/operator/e2e/tests/update/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

// Test_PCUS1_ScaleInAfterCoherentUpdateKeepsPodGangMapConsistent verifies steady-state PodGangMap scale
// reconciliation after a coherent update spreads inference replicas across anchors and tails.
// With 2 frontend replicas and 4 inference replicas, each of the two steps rolls one inference
// replica into an anchor and one into a tail. Replica health determines which indices roll first.
//
// Scaling out adds index 4 to a ScaleOut entry. Scaling back to 2 must remove indices 2, 3 and 4
// wherever they sit. With a high index in an anchor and a low index in a tail, draining by role
// would discard a surviving replica and leave a deleted replica in the map.
func Test_PCUS1_ScaleInAfterCoherentUpdateKeepsPodGangMapConsistent(t *testing.T) {
	tests.Logger.Info("1. Deploy workload-coherent and verify 6 pods")
	tc, cleanup, _ := setupTest(t, testConfig{
		workloadName: coherentWorkloadName,
		workloadYAML: coherentWorkloadYAML,
		// Peak is 12 pods at inference 5 (frontend 2 + inference 5 x 2). Each 80Mi pod takes a whole KWOK
		// node, so the test needs at least 12 schedulable nodes.
		workerNodes:  14,
		expectedPods: coherentExpectedPods,
	})
	defer cleanup()

	tests.Logger.Info("2. Scale the inference PCSG from 2 to 4 so a coherent update rolls 2 indices per step (10 pods)")
	tc.ScalePCSGAcrossAllReplicasAndWait(coherentWorkloadName, "inference", 1, 4, 10, 0)

	// The scale helper checks pod phases. Wait for the PCSG to observe all members as ready
	// so newly created replicas do not get disruption priority during the update.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var pcsg grovev1beta1.PodCliqueScalingGroup
		require.NoError(c, tc.Client.Get(tc.Ctx, types.NamespacedName{
			Namespace: tc.Namespace, Name: updateutils.PCSGFQN(tc, "inference"),
		}, &pcsg))
		assert.Equal(c, int32(4), pcsg.Status.AvailableReplicas)
	}, tc.Timeout, tc.Interval, "all four inference replicas must be available before the update")

	tests.Logger.Info("3. Trigger a coherent update of both frontend and the inference PCSG")
	require.NoError(t, updateutils.TriggerPodCliqueUpdate(tc, "frontend", "prefill"))

	tests.Logger.Info("4. Wait for the coherent update to complete")
	if err := updateutils.WaitForRollingUpdateComplete(tc, 1); err != nil {
		t.Fatalf("coherent update did not complete: %v", err)
	}
	updateutils.AssertUpdateInProgressCleared(tc)
	updateutils.AssertGenerationHashConverged(tc)

	tests.Logger.Info("5. Verify that scale-in must remove an anchor index and preserve a tail index")
	newHash := updateutils.PCSGenerationHash(t, tc)
	entries := updateutils.PodGangMapEntries(t, tc, 0)
	anchors := pcsgIndicesForRole(entries, grovev1beta1.PodGangEntryRoleAnchor, "inference")
	tails := pcsgIndicesForRole(entries, grovev1beta1.PodGangEntryRoleTail, "inference")
	require.Equal(t, []int32{0, 1, 2, 3}, allPCSGIndices(entries, "inference"))
	require.Len(t, anchors, 2)
	require.Len(t, tails, 2)
	// Both slices are sorted. Each role must have one survivor and one index to remove.
	require.ElementsMatch(t, []int32{0, 1}, []int32{anchors[0], tails[0]}, "one anchor and one tail must survive scale-in")
	require.ElementsMatch(t, []int32{2, 3}, []int32{anchors[1], tails[1]}, "scale-in must remove an index from each role")
	assertCoherentAnchorCompositions(t, entries, newHash, "inference", []coherentAnchor{
		{standalone: map[string]int32{"frontend": 1}, pcsgIndices: anchors[:1]},
		{standalone: map[string]int32{"frontend": 1}, pcsgIndices: anchors[1:]},
	})

	tests.Logger.Info("6. Scale the inference PCSG out from 4 to 5 so a ScaleOut entry carries index 4 (12 pods)")
	tc.ScalePCSGAcrossAllReplicasAndWait(coherentWorkloadName, "inference", 1, 5, 12, 0)
	entries = updateutils.PodGangMapEntries(t, tc, 0)
	assert.Equal(t, []int32{4}, pcsgIndicesForRole(entries, grovev1beta1.PodGangEntryRoleScaleOut, "inference"), "the ScaleOut entry must carry inference index 4")
	require.Equal(t, anchors, pcsgIndicesForRole(entries, grovev1beta1.PodGangEntryRoleAnchor, "inference"))
	require.Equal(t, tails, pcsgIndicesForRole(entries, grovev1beta1.PodGangEntryRoleTail, "inference"))

	tests.Logger.Info("7. Scale the inference PCSG in from 5 to 2, deleting replicas 2, 3 and 4 (6 pods)")
	tc.ScalePCSGAcrossAllReplicasAndWait(coherentWorkloadName, "inference", 1, 2, 6, 0)

	tests.Logger.Info("8. The PodGangMap must record exactly the surviving inference replicas {0,1}")
	entries = updateutils.PodGangMapEntries(t, tc, 0)
	assert.Equal(t, []int32{0, 1}, allPCSGIndices(entries, "inference"), "the PodGangMap must record the same replicas the PCSG reconciler kept")
	assert.Equal(t, anchors[:1], pcsgIndicesForRole(entries, grovev1beta1.PodGangEntryRoleAnchor, "inference"))
	assert.Equal(t, tails[:1], pcsgIndicesForRole(entries, grovev1beta1.PodGangEntryRoleTail, "inference"))

	tests.Logger.Info("9. A further coherent update still converges over the reconciled layout")
	prevHash := updateutils.PCSGenerationHash(t, tc)
	if err := updateutils.TriggerPodCliqueUpdate(tc, "frontend"); err != nil {
		t.Fatalf("failed to trigger the second update of frontend: %v", err)
	}
	// Wait until the second update is observed before waiting for completion, otherwise the first
	// update's UpdateEndedAt is still set and the completion wait returns on the stale state (issue #863).
	if err := updateutils.WaitForGenerationHashChange(tc, prevHash); err != nil {
		t.Fatalf("the second coherent update did not start: %v", err)
	}
	if err := updateutils.WaitForRollingUpdateComplete(tc, 1); err != nil {
		t.Fatalf("the second coherent update did not complete: %v", err)
	}
	updateutils.AssertUpdateInProgressCleared(tc)
	updateutils.AssertGenerationHashConverged(tc)
	// Only frontend moves to the new anchor. The surviving inference replicas keep their roles.
	newHash = updateutils.PCSGenerationHash(t, tc)
	updateutils.AssertPodGangMapSingleGeneration(t, tc)
	entries = updateutils.PodGangMapEntries(t, tc, 0)
	assertCoherentAnchorCompositions(t, entries, newHash, "inference", []coherentAnchor{
		{standalone: map[string]int32{"frontend": 0}, pcsgIndices: anchors[:1]},
		{standalone: map[string]int32{"frontend": 2}, pcsgIndices: nil},
	})
	assert.Equal(t, tails[:1], newHashTailPCSGIndices(entries, newHash, "inference"), "the surviving tail must keep its index")
	scaleOutEntry := updateutils.RequireSingleEntryByRole(t, entries, grovev1beta1.PodGangEntryRoleScaleOut)
	assert.Empty(t, scaleOutEntry.PCSGReplicaIndices, "the scale-out entry must carry no inference indices after scaling back in")
	assert.Equal(t, []int32{0, 1}, allPCSGIndices(entries, "inference"), "the second update must preserve the reconciled inference replicas")
}

// pcsgIndicesForRole returns the sorted union of pcsgName replica indices carried by every entry of the
// given role.
func pcsgIndicesForRole(entries []grovev1beta1.PodGangEntry, role grovev1beta1.PodGangEntryRole, pcsgName string) []int32 {
	var indices []int32
	for _, entry := range entries {
		if entry.Role == role {
			indices = append(indices, entry.PCSGReplicaIndices[pcsgName]...)
		}
	}
	sort.Slice(indices, func(i, j int) bool { return indices[i] < indices[j] })
	return indices
}

// allPCSGIndices returns the sorted union of pcsgName replica indices carried by every entry, regardless
// of role.
func allPCSGIndices(entries []grovev1beta1.PodGangEntry, pcsgName string) []int32 {
	var indices []int32
	for _, entry := range entries {
		indices = append(indices, entry.PCSGReplicaIndices[pcsgName]...)
	}
	sort.Slice(indices, func(i, j int) bool { return indices[i] < indices[j] })
	return indices
}
