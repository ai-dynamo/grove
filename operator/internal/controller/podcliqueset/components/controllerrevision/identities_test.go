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

package controllerrevision

import (
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestCarryForwardUneditedPCSAfterSimulatedK8sUpgrade(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	storedIDs := &revisionutils.RevisionIdentities{
		PCSGenerationHash: "old-k8s-gen",
		PodTemplateHashes: map[string]string{"worker": "old-k8s-worker"},
	}
	rev1 := mustBuildRevision(t, pcs, revisionutils.BuildRevisionConfig(&pcs.Spec.Template), storedIDs, 1)
	cl := testutils.SetupFakeClient(pcs, rev1)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})

	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	assert.False(t, res.StopAndRequeue)
	assert.Equal(t, []int64{1}, ownedRevisionNumbers(t, cl, pcs))

	stored := &appsv1.ControllerRevision{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(rev1), stored))
	decoded, err := revisionutils.DecodeRevisionData(stored.Data.Raw)
	require.NoError(t, err)
	assert.Equal(t, *storedIDs, decoded.Identities)
}

func TestCarryForwardPartialEditPreservesUntouchedCliqueHash(t *testing.T) {
	t.Parallel()
	pcs := newMultiCliquePCS()
	rev1IDs := &revisionutils.RevisionIdentities{
		PCSGenerationHash: "legacy-gen-1",
		PodTemplateHashes: map[string]string{
			"frontend": "legacy-frontend",
			"decode":   "legacy-decode",
		},
	}
	rev1 := mustBuildRevision(t, pcs, revisionutils.BuildRevisionConfig(&pcs.Spec.Template), rev1IDs, 1)
	cl := testutils.SetupFakeClient(pcs, rev1)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})

	// Edit decode only; frontend must carry forward "legacy-frontend" verbatim.
	findCliqueTemplate(t, pcs, "decode").Annotations = map[string]string{"rev": "2"}
	syncUntilSettled(t, op, pcs)

	newest := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, int64(2), newest.revision.Revision)
	assert.NotEqual(t, "legacy-gen-1", newest.data.Identities.PCSGenerationHash)
	assert.Equal(t, "legacy-frontend", newest.data.Identities.PodTemplateHashes["frontend"])
	assert.NotEqual(t, "legacy-decode", newest.data.Identities.PodTemplateHashes["decode"])
}

func TestCarryForwardPartialRevertReusesHistoricalCliqueHash(t *testing.T) {
	t.Parallel()
	pcs := newMultiCliquePCS()
	rev1IDs := &revisionutils.RevisionIdentities{
		PCSGenerationHash: "gen-1",
		PodTemplateHashes: map[string]string{
			"frontend": "hash-frontend-1",
			"decode":   "hash-decode-1",
		},
	}
	rev1 := mustBuildRevision(t, pcs, revisionutils.BuildRevisionConfig(&pcs.Spec.Template), rev1IDs, 1)

	// rev2: edit frontend (frontend=v2, decode=v1)
	findCliqueTemplate(t, pcs, "frontend").Annotations = map[string]string{"rev": "2"}
	rev2IDs := &revisionutils.RevisionIdentities{
		PCSGenerationHash: "gen-2",
		PodTemplateHashes: map[string]string{
			"frontend": "hash-frontend-2",
			"decode":   "hash-decode-1",
		},
	}
	rev2 := mustBuildRevision(t, pcs, revisionutils.BuildRevisionConfig(&pcs.Spec.Template), rev2IDs, 2)

	// rev3: revert frontend to v1 and edit decode to v2
	findCliqueTemplate(t, pcs, "frontend").Annotations = nil
	findCliqueTemplate(t, pcs, "decode").Annotations = map[string]string{"rev": "2"}

	cl := testutils.SetupFakeClient(pcs, rev1, rev2)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})
	syncUntilSettled(t, op, pcs)

	newest := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, int64(3), newest.revision.Revision)
	assert.Equal(t, "hash-frontend-1", newest.data.Identities.PodTemplateHashes["frontend"])
	assert.NotEqual(t, "hash-decode-1", newest.data.Identities.PodTemplateHashes["decode"])
	assert.NotContains(t, []string{"gen-1", "gen-2"}, newest.data.Identities.PCSGenerationHash)
}

func TestCarryForwardSchedulingOnlyEditPreservesAllPodTemplateHashes(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("frontend").WithReplicas(2).WithMinAvailable(1).Build()).
		WithScalingGroupConfig("sg-decode", []string{"decode"}, 2, 1).
		Build()
	findCliqueTemplate(t, pcs, "decode").Spec.MinAvailable = new(int32(1))

	rev1IDs := &revisionutils.RevisionIdentities{
		PCSGenerationHash: "gen-1",
		PodTemplateHashes: map[string]string{
			"frontend": "stable-frontend",
			"decode":   "stable-decode",
		},
	}
	rev1 := mustBuildRevision(t, pcs, revisionutils.BuildRevisionConfig(&pcs.Spec.Template), rev1IDs, 1)
	cl := testutils.SetupFakeClient(pcs, rev1)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})

	// Change clique minAvailable -> rev2 keeps all pod template hashes.
	findCliqueTemplate(t, pcs, "frontend").Spec.MinAvailable = new(int32(2))
	syncUntilSettled(t, op, pcs)

	rev2 := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, int64(2), rev2.revision.Revision)
	assert.NotEqual(t, "gen-1", rev2.data.Identities.PCSGenerationHash)
	assert.Equal(t, rev1IDs.PodTemplateHashes, rev2.data.Identities.PodTemplateHashes)

	// Change PCSG minAvailable -> rev3 keeps all pod template hashes.
	pcs.Spec.Template.PodCliqueScalingGroupConfigs[0].MinAvailable = new(int32(2))
	syncUntilSettled(t, op, pcs)

	rev3 := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, int64(3), rev3.revision.Revision)
	assert.NotEqual(t, rev2.data.Identities.PCSGenerationHash, rev3.data.Identities.PCSGenerationHash)
	assert.Equal(t, rev1IDs.PodTemplateHashes, rev3.data.Identities.PodTemplateHashes)
}

func TestPriorityClassChangeMintsFreshPodTemplateHashesForAllCliques(t *testing.T) {
	t.Parallel()
	pcs := newMultiCliquePCS()
	rev1IDs := &revisionutils.RevisionIdentities{
		PCSGenerationHash: "gen-1",
		PodTemplateHashes: map[string]string{
			"frontend": "hash-frontend-1",
			"decode":   "hash-decode-1",
		},
	}
	rev1 := mustBuildRevision(t, pcs, revisionutils.BuildRevisionConfig(&pcs.Spec.Template), rev1IDs, 1)
	cl := testutils.SetupFakeClient(pcs, rev1)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})

	pcs.Spec.Template.PriorityClassName = "high-priority"
	syncUntilSettled(t, op, pcs)

	newest := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, int64(2), newest.revision.Revision)
	assert.NotEqual(t, "gen-1", newest.data.Identities.PCSGenerationHash)
	assert.NotEqual(t, "hash-frontend-1", newest.data.Identities.PodTemplateHashes["frontend"])
	assert.NotEqual(t, "hash-decode-1", newest.data.Identities.PodTemplateHashes["decode"])
}

func TestLegacyAdoptionStandaloneAndPCSG(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithReplicas(1).
		WithPodCliqueParameters("frontend", 1, nil).
		WithScalingGroupConfig("sg-decode", []string{"decode"}, 1, 1).
		Build()
	pcs.Status.CurrentGenerationHash = new("G_IDLE")

	// Standalone PodClique without pod-template-hash label falls back to status.currentPodTemplateHash.
	frontend := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "frontend", pcs.Namespace, 0).Build()
	frontend.Status.CurrentPodTemplateHash = new("H_FRONTEND_IDLE")

	pcsgName := apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: 0}, "sg-decode")
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(pcsgName, pcs.Namespace, pcs.Name, 0).
		WithCliqueNames([]string{"decode"}).
		WithOwnerReference(apiconstants.KindPodCliqueSet, pcs.Name, pcs.UID).
		Build()
	pcsg.UID = uuid.NewUUID()

	decodeFQN := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcsgName, Replica: 0}, "decode")
	decode := testutils.NewPCSGPodCliqueBuilder(decodeFQN, pcs.Namespace, pcs.Name, pcsgName, 0, 0).
		WithOwnerReference(apiconstants.KindPodCliqueScalingGroup, pcsg.Name, pcsg.UID).
		WithLabels(map[string]string{
			apicommon.LabelPodTemplateHash: "H_DECODE_IDLE",
		}).Build()

	cl := testutils.SetupFakeClient(pcs, frontend, pcsg, decode)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})
	syncUntilSettled(t, op, pcs)

	newest := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, "G_IDLE", newest.data.Identities.PCSGenerationHash)
	assert.Equal(t, map[string]string{
		"frontend": "H_FRONTEND_IDLE",
		"decode":   "H_DECODE_IDLE",
	}, newest.data.Identities.PodTemplateHashes)
}

func TestLegacyAdoptionPrefersNonTerminatingPodClique(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	pcs.Spec.Replicas = 2
	pcs.Status.CurrentGenerationHash = new("G_IDLE")

	now := metav1.Now()
	terminating := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "worker", pcs.Namespace, 0).
		WithLabels(map[string]string{apicommon.LabelPodTemplateHash: "H_TERMINATING"}).Build()
	terminating.DeletionTimestamp = &now
	terminating.Finalizers = []string{"grove.io/test"}

	active := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "worker", pcs.Namespace, 1).
		WithLabels(map[string]string{apicommon.LabelPodTemplateHash: "H_ACTIVE"}).Build()

	cl := testutils.SetupFakeClient(pcs, terminating, active)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})
	syncUntilSettled(t, op, pcs)

	newest := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, "G_IDLE", newest.data.Identities.PCSGenerationHash)
	assert.Equal(t, map[string]string{"worker": "H_ACTIVE"}, newest.data.Identities.PodTemplateHashes)
}

func TestLegacyAdoptionZeroReplicas(t *testing.T) {
	t.Parallel()
	pcs := newTestPCS()
	pcs.Spec.Replicas = 0
	pcs.Status.CurrentGenerationHash = new("G_ZERO")

	cl := testutils.SetupFakeClient(pcs)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})
	syncUntilSettled(t, op, pcs)

	newest := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, "G_ZERO", newest.data.Identities.PCSGenerationHash)
	assert.Equal(t, map[string]string{
		"worker": componentutils.ComputePCLQPodTemplateHash(pcs.Spec.Template.Cliques[0], pcs.Spec.Template.PriorityClassName),
	}, newest.data.Identities.PodTemplateHashes)
}

func TestLegacyAdoptionIgnoresForeignOwnedPodCliquesAndPCSGs(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithReplicas(1).
		WithPodCliqueParameters("frontend", 1, nil).
		WithScalingGroupConfig("sg-decode", []string{"decode"}, 1, 1).
		Build()
	pcs.Status.CurrentGenerationHash = new("G_IDLE")

	// Foreign standalone PodClique with matching labels but different owner UID.
	foreignStandalone := testutils.NewPodCliqueBuilder(pcs.Name, uuid.NewUUID(), "frontend", pcs.Namespace, 0).
		WithLabels(map[string]string{
			apicommon.LabelPodTemplateHash: "H_FOREIGN_STANDALONE",
		}).Build()

	// Foreign PCSG and its member PodClique with matching labels.
	pcsgName := apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: 0}, "sg-decode")
	foreignPCSG := testutils.NewPodCliqueScalingGroupBuilder(pcsgName, pcs.Namespace, pcs.Name, 0).
		WithCliqueNames([]string{"decode"}).
		WithOwnerReference(apiconstants.KindPodCliqueSet, pcs.Name, uuid.NewUUID()).
		Build()
	foreignPCSG.UID = uuid.NewUUID()

	decodeFQN := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcsgName, Replica: 0}, "decode")
	foreignMember := testutils.NewPCSGPodCliqueBuilder(decodeFQN, pcs.Namespace, pcs.Name, pcsgName, 0, 0).
		WithOwnerReference(apiconstants.KindPodCliqueScalingGroup, foreignPCSG.Name, foreignPCSG.UID).
		WithLabels(map[string]string{
			apicommon.LabelPodTemplateHash: "H_FOREIGN_MEMBER",
		}).Build()

	cl := testutils.SetupFakeClient(pcs, foreignStandalone, foreignPCSG, foreignMember)
	op := New(cl, cl, &pcsexpectations.ControllerRevisions{})
	syncUntilSettled(t, op, pcs)

	newest := newestDecodedRevision(t, cl, pcs)
	assert.Equal(t, "G_IDLE", newest.data.Identities.PCSGenerationHash)
	assert.Equal(t,
		componentutils.ComputePCLQPodTemplateHash(findCliqueTemplate(t, pcs, "frontend"), pcs.Spec.Template.PriorityClassName),
		newest.data.Identities.PodTemplateHashes["frontend"],
	)
	assert.Equal(t,
		componentutils.ComputePCLQPodTemplateHash(findCliqueTemplate(t, pcs, "decode"), pcs.Spec.Template.PriorityClassName),
		newest.data.Identities.PodTemplateHashes["decode"],
	)
}

func newMultiCliquePCS() *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, uuid.NewUUID()).
		WithPodCliqueParameters("frontend", 1, nil).
		WithPodCliqueParameters("decode", 1, nil).
		Build()
}

func findCliqueTemplate(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet, name string) *grovecorev1beta1.PodCliqueTemplateSpec {
	t.Helper()
	clique := componentutils.FindPodCliqueTemplateSpecByName(pcs, name)
	require.NotNil(t, clique, "clique %q not found", name)
	return clique
}

func syncUntilSettled(
	t *testing.T,
	op component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result],
	pcs *grovecorev1beta1.PodCliqueSet,
) {
	t.Helper()
	res, err := op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.True(t, res.StopAndRequeue)
	res, err = op.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
	require.NoError(t, err)
	require.False(t, res.StopAndRequeue)
}

func newestDecodedRevision(t *testing.T, cl client.Client, pcs *grovecorev1beta1.PodCliqueSet) decodedRevision {
	t.Helper()
	owned, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	history := decodeRevisionHistory(logr.Discard(), owned)
	require.NotEmpty(t, history)
	return history[0]
}
