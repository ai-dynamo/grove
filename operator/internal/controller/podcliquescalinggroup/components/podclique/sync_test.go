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

package podclique

import (
	"strconv"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestPrepareSyncContextWaitsForPCSGenerationInitialization(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").WithPodCliqueSetGenerationHash(nil).Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", pcs.Name, 0).WithOwnerReference("PodCliqueSet", pcs.Name, pcs.UID).WithOptions(func(group *grovecorev1beta1.PodCliqueScalingGroup) { group.UID = "group-uid" }).Build()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pcsg).Build()
	r := _resource{client: cl, scheme: groveclientscheme.Scheme}
	snapshot, err := r.prepareSyncContext(t.Context(), logr.Discard(), pcsg)
	require.Error(t, err)
	assert.True(t, groveerr.IsRequeueAfter(err), "initialization must request a control-flow requeue, not a failure")
	assert.Nil(t, snapshot)
}

func TestGetExistingPCLQsExcludesPreviousOwnerUID(t *testing.T) {
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", "pcs", 0).
		WithOptions(func(group *grovecorev1beta1.PodCliqueScalingGroup) { group.UID = "current-pcsg-uid" }).Build()
	oldMember := testutils.NewPCSGPodCliqueBuilder("pcs-0-sg-0-worker", "default", "pcs", pcsg.Name, 0, 0).
		WithOwnerReference(constants.KindPodCliqueScalingGroup, pcsg.Name, "previous-pcsg-uid").Build()
	currentMember := testutils.NewPCSGPodCliqueBuilder("pcs-0-sg-1-worker", "default", "pcs", pcsg.Name, 0, 1).
		WithOwnerReference(constants.KindPodCliqueScalingGroup, pcsg.Name, pcsg.UID).Build()
	r := _resource{client: testutils.SetupFakeClient(pcsg, oldMember, currentMember)}

	pclqs, err := r.getExistingPCLQs(t.Context(), pcsg)

	require.NoError(t, err)
	require.Len(t, pclqs, 1)
	assert.Equal(t, currentMember.Name, pclqs[0].Name)
}

func TestEnsurePCSGResourceClaimsLabelsNewClaimsWithPCSReplicaIndex(t *testing.T) {
	t.Parallel()

	ss := pcsgResourceClaimSyncSnapshot()
	cl := testutils.NewTestClientBuilder().Build()
	r := _resource{client: cl, scheme: cl.Scheme()}

	require.NoError(t, r.ensurePCSGResourceClaims(t.Context(), ss))

	expectedClaims := map[string]string{
		resourceclaim.AllReplicasRCName(ss.pcsg.Name, "shared-gpu"):    "",
		resourceclaim.PerReplicaRCName(ss.pcsg.Name, 0, "replica-gpu"): "0",
		resourceclaim.PerReplicaRCName(ss.pcsg.Name, 1, "replica-gpu"): "1",
	}
	claims := &resourcev1.ResourceClaimList{}
	require.NoError(t, cl.List(t.Context(), claims, client.InNamespace(ss.pcsg.Namespace)))
	require.Len(t, claims.Items, len(expectedClaims))

	for _, claim := range claims.Items {
		expectedPCSGReplicaIndex, exists := expectedClaims[claim.Name]
		require.True(t, exists, "unexpected ResourceClaim %q", claim.Name)
		assert.Equal(t, "2", claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
		assert.Equal(t, ss.pcsg.Name, claim.Labels[apicommon.LabelPodCliqueScalingGroup])
		assert.True(t, metav1.IsControlledBy(&claim, ss.pcsg))

		if expectedPCSGReplicaIndex == "" {
			assert.NotContains(t, claim.Labels, apicommon.LabelPodCliqueScalingGroupReplicaIndex)
			continue
		}
		assert.Equal(t, expectedPCSGReplicaIndex, claim.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex])
	}
}

func TestEnsurePCSGResourceClaimsBackfillsPCSReplicaIndex(t *testing.T) {
	t.Parallel()

	ss := pcsgResourceClaimSyncSnapshot()
	existingClaims := []*resourcev1.ResourceClaim{
		legacyPCSGResourceClaim(ss, resourceclaim.AllReplicasRCName(ss.pcsg.Name, "shared-gpu"), nil),
		legacyPCSGResourceClaim(ss, resourceclaim.PerReplicaRCName(ss.pcsg.Name, 0, "replica-gpu"), new(0)),
		legacyPCSGResourceClaim(ss, resourceclaim.PerReplicaRCName(ss.pcsg.Name, 1, "replica-gpu"), new(1)),
	}
	clientBuilder := testutils.NewTestClientBuilder()
	for _, claim := range existingClaims {
		require.NotContains(t, claim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
		clientBuilder.WithObjects(claim)
	}
	cl := clientBuilder.Build()
	r := _resource{client: cl, scheme: cl.Scheme()}

	require.NoError(t, r.ensurePCSGResourceClaims(t.Context(), ss))

	for _, originalClaim := range existingClaims {
		updatedClaim := &resourcev1.ResourceClaim{}
		require.NoError(t, cl.Get(
			t.Context(), client.ObjectKeyFromObject(originalClaim), updatedClaim,
		))

		assert.Equal(t, "2", updatedClaim.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
		for label, value := range originalClaim.Labels {
			assert.Equal(t, value, updatedClaim.Labels[label], "label %q must be preserved", label)
		}
		assert.Equal(t, originalClaim.UID, updatedClaim.UID)
		assert.Equal(t, originalClaim.Spec, updatedClaim.Spec)
		assert.Equal(t, originalClaim.OwnerReferences, updatedClaim.OwnerReferences)
		assert.Nil(t, updatedClaim.DeletionTimestamp)
	}
}

func TestEnsurePCSGResourceClaimsDeletesUnlabeledStaleClaims(t *testing.T) {
	t.Parallel()

	ss := pcsgResourceClaimSyncSnapshot()
	staleClaim := legacyPCSGResourceClaim(
		ss,
		resourceclaim.PerReplicaRCName(ss.pcsg.Name, 3, "replica-gpu"),
		new(3),
	)
	require.NotContains(t, staleClaim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)

	cl := testutils.NewTestClientBuilder().WithObjects(staleClaim).Build()
	r := _resource{client: cl, scheme: cl.Scheme()}

	require.NoError(t, r.ensurePCSGResourceClaims(t.Context(), ss))

	err := cl.Get(t.Context(), client.ObjectKeyFromObject(staleClaim), &resourcev1.ResourceClaim{})
	require.True(t, apierrors.IsNotFound(err), "expected stale ResourceClaim to be absent, got %v", err)

	for _, name := range []string{
		resourceclaim.AllReplicasRCName(ss.pcsg.Name, "shared-gpu"),
		resourceclaim.PerReplicaRCName(ss.pcsg.Name, 0, "replica-gpu"),
		resourceclaim.PerReplicaRCName(ss.pcsg.Name, 1, "replica-gpu"),
	} {
		claim := &resourcev1.ResourceClaim{}
		require.NoError(t, cl.Get(
			t.Context(), client.ObjectKey{Name: name, Namespace: ss.pcsg.Namespace}, claim,
		))
		assert.Equal(t, "2", claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
		assert.Nil(t, claim.DeletionTimestamp)
	}
}

func pcsgResourceClaimSyncSnapshot() *syncSnapshot {
	const pcsReplicaIndex = 2

	templateSpec := resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{
			Devices: resourcev1.DeviceClaim{
				Requests: []resourcev1.DeviceRequest{
					{
						Name: "gpu",
						Exactly: &resourcev1.ExactDeviceRequest{
							DeviceClassName: "test-gpu",
							AllocationMode:  resourcev1.DeviceAllocationModeExactCount,
							Count:           1,
						},
					},
				},
			},
		},
	}
	pcsgConfig := grovecorev1beta1.PodCliqueScalingGroupConfig{
		Name:         "workers",
		CliqueNames:  []string{"worker"},
		Replicas:     new(int32(2)),
		MinAvailable: new(int32(1)),
		ResourceSharing: []grovecorev1beta1.PCSGResourceSharingSpec{
			{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
				Name: "shared-gpu", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas,
			}},
			{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
				Name: "replica-gpu", Scope: grovecorev1beta1.ResourceSharingScopePerReplica,
			}},
		},
	}
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").
		WithReplicas(3).
		WithPodCliqueParameters("worker", 1, nil).
		WithPodCliqueScalingGroupConfig(pcsgConfig).
		WithResourceClaimTemplates(
			grovecorev1beta1.ResourceClaimTemplateConfig{Name: "shared-gpu", TemplateSpec: templateSpec},
			grovecorev1beta1.ResourceClaimTemplateConfig{Name: "replica-gpu", TemplateSpec: templateSpec},
		).
		Build()
	pcsgName := apicommon.GeneratePodCliqueScalingGroupName(
		apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex},
		pcsgConfig.Name,
	)
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(pcsgName, pcs.Namespace, pcs.Name, pcsReplicaIndex).
		WithReplicas(2).
		WithCliqueNames(pcsgConfig.CliqueNames).
		WithOptions(func(group *grovecorev1beta1.PodCliqueScalingGroup) {
			group.UID = "pcsg-uid"
			group.OwnerReferences = []metav1.OwnerReference{
				*metav1.NewControllerRef(pcs, grovecorev1beta1.SchemeGroupVersion.WithKind(constants.KindPodCliqueSet)),
			}
		}).
		Build()

	return &syncSnapshot{
		pcs:             pcs,
		pcsg:            pcsg,
		pcsgConfig:      &pcs.Spec.Template.PodCliqueScalingGroupConfigs[0],
		pcsReplicaIndex: pcsReplicaIndex,
	}
}

func legacyPCSGResourceClaim(
	ss *syncSnapshot,
	name string,
	pcsgReplicaIndex *int,
) *resourcev1.ResourceClaim {
	claimLabels := resourceclaim.ResourceClaimLabels(ss.pcs.Name)
	claimLabels[apicommon.LabelPodCliqueScalingGroup] = ss.pcsg.Name
	claimLabels["test.grove.io/preserve"] = "true"
	if pcsgReplicaIndex != nil {
		claimLabels[apicommon.LabelPodCliqueScalingGroupReplicaIndex] = strconv.Itoa(*pcsgReplicaIndex)
	}

	claimSpec := ss.pcs.Spec.Template.ResourceClaimTemplates[0].TemplateSpec.Spec.DeepCopy()
	claimSpec.Devices.Requests[0].Name = "legacy-gpu"

	return &resourcev1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ss.pcsg.Namespace,
			UID:       types.UID(name + "-uid"),
			Labels:    claimLabels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(ss.pcsg, grovecorev1beta1.SchemeGroupVersion.WithKind(constants.KindPodCliqueScalingGroup)),
			},
		},
		Spec: *claimSpec,
	}
}

// TestRelabelUnchangedPCLQsMovesRevisionAndGeneration verifies that a member whose pod template is unchanged gets both
// the update revision and the current generation label. The PodClique controller waits for the generation label, so a
// member that only moves its revision label never converges and blocks the update.
func TestRelabelUnchangedPCLQsMovesRevisionAndGeneration(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").
		WithPodCliqueSetGenerationHash(new("new-generation")).
		WithUpdateRevision("new-revision").
		Build()
	member := func(name, podTemplateHash, revision, generation string) *grovecorev1beta1.PodClique {
		return testutils.NewPCSGPodCliqueBuilder(name, "default", pcs.Name, "pcs-0-sg", 0, 0).
			WithLabels(map[string]string{
				apicommon.LabelPodTemplateHash:            podTemplateHash,
				apicommon.LabelPodCliqueSetRevision:       revision,
				apicommon.LabelPodCliqueSetGenerationHash: generation,
			}).Build()
	}
	unchanged := member("pcs-0-sg-0-a", "hash-a", "old-revision", "old-generation")
	revisionOnly := member("pcs-0-sg-0-b", "hash-b", "new-revision", "old-generation")
	changed := member("pcs-0-sg-0-c", "old-hash-c", "old-revision", "old-generation")
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, unchanged, revisionOnly, changed).Build()
	r := _resource{client: cl, scheme: cl.Scheme()}
	ss := &syncSnapshot{
		pcs:            pcs,
		existingPCLQs:  []grovecorev1beta1.PodClique{*unchanged, *revisionOnly, *changed},
		latestRevision: memberRevision{name: "new-revision", generationHash: "new-generation"},
		expectedPCLQPodTemplateHashMap: map[string]string{
			unchanged.Name:    "hash-a",
			revisionOnly.Name: "hash-b",
			changed.Name:      "new-hash-c",
		},
	}

	require.NoError(t, r.relabelUnchangedPCLQs(t.Context(), logr.Discard(), ss))

	get := func(name string) *grovecorev1beta1.PodClique {
		pclq := &grovecorev1beta1.PodClique{}
		require.NoError(t, cl.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: name}, pclq))
		return pclq
	}
	for _, name := range []string{unchanged.Name, revisionOnly.Name} {
		pclq := get(name)
		assert.Equal(t, "new-revision", pclq.Labels[apicommon.LabelPodCliqueSetRevision], name)
		assert.Equal(t, "new-generation", pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash], name)
	}
	untouched := get(changed.Name)
	assert.Equal(t, "old-revision", untouched.Labels[apicommon.LabelPodCliqueSetRevision], "a changed member waits for the update")
	assert.Equal(t, "old-generation", untouched.Labels[apicommon.LabelPodCliqueSetGenerationHash])
}
