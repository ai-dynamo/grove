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

package resourceclaim

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	pcsName   = "my-pcs"
	pclqName  = "my-pcs-0-worker"
	namespace = "default"
)

var (
	// noResourceClaimAPIInterceptor simulates a cluster whose apiserver does not
	// serve resource.k8s.io ResourceClaim by returning a NoKindMatchError.
	noResourceClaimAPIInterceptor = interceptor.Funcs{
		List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: resourcev1.GroupName, Kind: "ResourceClaim"}}
		},
		DeleteAllOf: func(_ context.Context, _ client.WithWatch, _ client.Object, _ ...client.DeleteAllOfOption) error {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: resourcev1.GroupName, Kind: "ResourceClaim"}}
		},
	}

	gpuTemplate = grovecorev1beta1.ResourceClaimTemplateConfig{
		Name: "gpu-mps",
		TemplateSpec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{
				Devices: resourcev1.DeviceClaim{
					Requests: []resourcev1.DeviceRequest{{Name: "gpu"}},
				},
			},
		},
	}

	gpuSharedTemplate = grovecorev1beta1.ResourceClaimTemplateConfig{
		Name: "gpu-shared",
		TemplateSpec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{
				Devices: resourcev1.DeviceClaim{
					Requests: []resourcev1.DeviceRequest{{Name: "gpu-shared"}},
				},
			},
		},
	}
)

// --- pclqResourceClaimLabels ---

func TestPclqResourceClaimLabels(t *testing.T) {
	pclqMeta := metav1.ObjectMeta{
		Name:      pclqName,
		Namespace: namespace,
		Labels: map[string]string{
			apicommon.LabelPartOfKey: pcsName,
		},
	}
	labels := pclqResourceClaimLabels(pclqMeta)

	assert.Equal(t, apicommon.LabelManagedByValue, labels[apicommon.LabelManagedByKey])
	assert.Equal(t, pcsName, labels[apicommon.LabelPartOfKey])
	assert.Equal(t, apicommon.LabelComponentNameResourceClaim, labels[apicommon.LabelComponentKey])
	assert.Equal(t, pclqName, labels[apicommon.LabelPodClique])
}

// --- GetExistingResourceNames ---

func TestGetExistingResourceNames(t *testing.T) {
	scheme := newTestScheme()
	pclqMeta := metav1.ObjectMeta{
		Name:      pclqName,
		Namespace: namespace,
		UID:       "pclq-uid",
		Labels:    map[string]string{apicommon.LabelPartOfKey: pcsName},
	}
	pclqLabels := pclqResourceClaimLabels(pclqMeta)

	t.Run("returns matching RCs", func(t *testing.T) {
		rc1 := newRC(pclqName+"-all-gpu-mps", pclqLabels, pclqName, "pclq-uid")
		rc2 := newRC(pclqName+"-0-gpu-mps", pclqLabels, pclqName, "pclq-uid")
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rc1, rc2).Build()
		r := _resource{client: cl, scheme: scheme}

		names, err := r.GetExistingResourceNames(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)
		assert.Len(t, names, 2)
		assert.ElementsMatch(t, []string{pclqName + "-all-gpu-mps", pclqName + "-0-gpu-mps"}, names)
	})

	t.Run("returns empty when no RCs exist", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		r := _resource{client: cl, scheme: scheme}

		names, err := r.GetExistingResourceNames(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)
		assert.Empty(t, names)
	})

	t.Run("does not return RCs from another PCLQ", func(t *testing.T) {
		otherLabels := resourceclaim.ResourceClaimLabels(pcsName)
		otherLabels[apicommon.LabelPodClique] = "my-pcs-0-router"

		ownRC := newRC(pclqName+"-all-gpu-mps", pclqLabels, pclqName, "pclq-uid")
		otherRC := newRC("my-pcs-0-router-all-gpu-mps", otherLabels, "my-pcs-0-router", "other-uid")
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ownRC, otherRC).Build()
		r := _resource{client: cl, scheme: scheme}

		names, err := r.GetExistingResourceNames(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)
		assert.Equal(t, []string{pclqName + "-all-gpu-mps"}, names)
	})

	t.Run("returns empty when ResourceClaim API is not served", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(noResourceClaimAPIInterceptor).Build()
		r := _resource{client: cl, scheme: scheme}

		names, err := r.GetExistingResourceNames(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)
		assert.Empty(t, names)
	})
}

// TestReplicaIndicesWithRemainingResourcesWithoutPodCliqueParents verifies that
// ResourceClaims in both sharing scopes remain observable without their parents.
// Observation includes terminating legacy ResourceClaims and does not mutate
// resources or inputs or perform parent lookups.
func TestReplicaIndicesWithRemainingResourcesWithoutPodCliqueParents(t *testing.T) {
	t.Parallel()

	memberPodClique := newPCLQ(2)
	memberPodClique.Name = pcsName + "-2-batch-workers-1-worker"
	memberPodClique.UID = "member-pclq-uid"
	memberPodClique.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "2"
	legacyMemberClaim := newLegacyPCLQResourceClaim(memberPodClique, new(3))
	legacyMemberClaim.DeletionTimestamp = new(metav1.NewTime(time.Unix(1, 0)))
	legacyMemberClaim.Finalizers = []string{"test.grove.io/hold"}
	legacyMemberClaim.OwnerReferences[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.Group + "/v1alpha1"

	testCases := []struct {
		name  string
		claim *resourcev1.ResourceClaim
	}{
		{
			name:  "includes PCS replica index 2 for an AllReplicas ResourceClaim",
			claim: newPCLQResourceClaimForPCSReplica(2, nil),
		},
		{
			name:  "includes PCS replica index 2 rather than Pod index 3 for a PerReplica ResourceClaim",
			claim: newPCLQResourceClaimForPCSReplica(2, new(3)),
		},
		{
			name:  "includes PCS replica index 2 for a terminating legacy PCSG member ResourceClaim with a v1alpha1 controller reference",
			claim: legacyMemberClaim,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := newPCS(nil, nil)
			getCalls := 0
			cl := fake.NewClientBuilder().WithScheme(newTestScheme()).
				WithObjects(tc.claim).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
						getCalls++
						return apierrors.NewServiceUnavailable("unexpected GET during ResourceClaim observation")
					},
				}).Build()
			r := _resource{client: cl}

			before := &resourcev1.ResourceClaimList{}
			require.NoError(t, cl.List(t.Context(), before))
			originalPCSObjectMeta := pcs.ObjectMeta.DeepCopy()
			pcsReplicaIndices := []int{0, 1, 2, 3}
			originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

			pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs.ObjectMeta, pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Equal(t, []int{2}, pcsReplicaIndicesWithRemainingResources)
			assert.Zero(t, getCalls)
			assert.Equal(t, *originalPCSObjectMeta, pcs.ObjectMeta)
			assert.Equal(t, originalPCSReplicaIndices, pcsReplicaIndices)

			after := &resourcev1.ResourceClaimList{}
			require.NoError(t, cl.List(t.Context(), after))
			assert.Equal(t, before, after)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesSkipsListingForEmptyPCSReplicaIndices
// verifies that nil and empty PCS replica indices do not trigger resource listing.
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

			listCalls := 0
			cl := fake.NewClientBuilder().WithScheme(newTestScheme()).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
						listCalls++
						return apierrors.NewServiceUnavailable("unexpected ResourceClaim listing")
					},
				}).Build()
			r := _resource{client: cl}
			pcs := newPCS(nil, nil)

			pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs.ObjectMeta, tc.pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
			assert.Zero(t, listCalls)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesPropagatesListErrors verifies that
// listing failures retain their cause and never establish ResourceClaim absence.
func TestReplicaIndicesWithRemainingResourcesPropagatesListErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		listError error
	}{
		{
			name:      "fails closed when ResourceClaim listing is unavailable",
			listError: apierrors.NewServiceUnavailable("ResourceClaim listing failed"),
		},
		{
			name: "fails closed when the ResourceClaim API is not served",
			listError: &meta.NoKindMatchError{
				GroupKind: schema.GroupKind{Group: resourcev1.GroupName, Kind: "ResourceClaim"},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := fake.NewClientBuilder().WithScheme(newTestScheme()).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
						return tc.listError
					},
				}).Build()
			r := _resource{client: cl}
			pcs := newPCS(nil, nil)

			pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs.ObjectMeta, []int{2},
			)

			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeListResourceClaims, observationError.Code)
			assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
			assert.Same(t, tc.listError, observationError.Cause)
			assert.ErrorIs(t, err, tc.listError)
			assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesExcludesUnrelatedResourceClaims verifies
// that namespace, PCS association, and controller scope are checked before index
// parsing, including ResourceClaims owned by the PCS and PCSG components.
func TestReplicaIndicesWithRemainingResourcesExcludesUnrelatedResourceClaims(t *testing.T) {
	t.Parallel()

	otherNamespaceClaim := newPCLQResourceClaimForPCSReplica(2, nil)
	otherNamespaceClaim.Namespace = "other"
	otherPCSClaim := newPCLQResourceClaimForPCSReplica(2, nil)
	otherPCSClaim.Labels[apicommon.LabelPartOfKey] = "other-pcs"
	otherGroupClaim := newPCLQResourceClaimForPCSReplica(2, nil)
	otherGroupClaim.OwnerReferences[0].APIVersion = "other.example.io/v1"

	pcsClaim := newRC(pcsName+"-2-gpu-mps", resourceclaim.ResourceClaimLabels(pcsName), pcsName, "pcs-uid")
	pcsClaim.OwnerReferences[0].Kind = apiconstants.KindPodCliqueSet
	pcsgName := pcsName + "-2-workers"
	pcsgClaim := newRC(pcsgName+"-1-gpu-mps", resourceclaim.ResourceClaimLabels(pcsName), pcsgName, "pcsg-uid")
	pcsgClaim.OwnerReferences[0].Kind = apiconstants.KindPodCliqueScalingGroup
	pcsgClaim.Labels[apicommon.LabelPodCliqueScalingGroup] = pcsgName
	pcsgClaim.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex] = "1"

	testCases := []struct {
		name   string
		claims []*resourcev1.ResourceClaim
	}{
		{
			name:   "excludes a ResourceClaim in another namespace",
			claims: []*resourcev1.ResourceClaim{otherNamespaceClaim},
		},
		{
			name:   "excludes a ResourceClaim associated with another PCS",
			claims: []*resourcev1.ResourceClaim{otherPCSClaim},
		},
		{
			name:   "excludes ResourceClaims controlled by the PCS and PCSG",
			claims: []*resourcev1.ResourceClaim{pcsClaim, pcsgClaim},
		},
		{
			name:   "excludes a ResourceClaim whose PodClique controller belongs to another API group",
			claims: []*resourcev1.ResourceClaim{otherGroupClaim},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := newPCS(nil, nil)
			clientBuilder := fake.NewClientBuilder().WithScheme(newTestScheme()).
				WithObjects(newPCLQResourceClaimForPCSReplica(0, nil))
			for _, claim := range tc.claims {
				claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
				clientBuilder.WithObjects(claim)
			}
			cl := clientBuilder.Build()
			r := _resource{client: cl}

			pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs.ObjectMeta, []int{0, 2},
			)

			require.NoError(t, err)
			assert.Equal(t, []int{0}, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesFindsClaimsOfReplacedPodClique verifies
// that a non-first controller reference to an old PCLQ UID still contributes its
// PCS replica index when a same-name replacement PCLQ exists. The surviving
// ResourceClaim must not be adopted or otherwise mutated.
func TestReplicaIndicesWithRemainingResourcesFindsClaimsOfReplacedPodClique(t *testing.T) {
	t.Parallel()

	pcs, oldPodClique := newPCLQResourceClaimOwners()
	oldClaim := newLegacyPCLQResourceClaim(oldPodClique, nil)
	oldClaim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "2"
	nonControllerReference := metav1.OwnerReference{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Name:       "unrelated",
		UID:        "unrelated-uid",
		Controller: new(false),
	}
	oldClaim.OwnerReferences = append([]metav1.OwnerReference{nonControllerReference}, oldClaim.OwnerReferences...)
	replacementPodClique := oldPodClique.DeepCopy()
	replacementPodClique.UID = "replacement-pclq-uid"

	controller := metav1.GetControllerOf(oldClaim)
	require.NotNil(t, controller)
	require.Equal(t, replacementPodClique.Name, controller.Name)
	require.NotEqual(t, replacementPodClique.UID, controller.UID)
	require.False(t, metav1.IsControlledBy(oldClaim, replacementPodClique))

	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(replacementPodClique, oldClaim).Build()
	r := _resource{client: cl}

	before := &resourcev1.ResourceClaim{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(oldClaim), before))

	pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{2},
	)

	require.NoError(t, err)
	assert.Equal(t, []int{2}, pcsReplicaIndicesWithRemainingResources)

	after := &resourcev1.ResourceClaim{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(oldClaim), after))
	assert.Equal(t, before, after)
}

// TestReplicaIndicesWithRemainingResourcesRejectsEmptyPCSReplicaIndexLabel verifies
// that a present empty label does not trigger legacy name fallback and that an
// index-resolution error discards indices from other ResourceClaims.
func TestReplicaIndicesWithRemainingResourcesRejectsEmptyPCSReplicaIndexLabel(t *testing.T) {
	t.Parallel()

	pcs := newPCS(nil, nil)
	claim := newPCLQResourceClaimForPCSReplica(2, nil)
	claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = ""
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(newPCLQResourceClaimForPCSReplica(0, nil), claim).Build()
	r := _resource{client: cl}

	pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{0, 2},
	)

	var observationError *groveerr.GroveError
	require.ErrorAs(t, err, &observationError)
	assert.Equal(t, errCodeGetPCSReplicaIndex, observationError.Code)
	assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
	assert.ErrorIs(t, err, strconv.ErrSyntax)
	assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
}

// TestReplicaIndicesWithRemainingResourcesRejectsInvalidLegacyMetadata verifies
// that ambiguous or unparseable legacy PCLQ metadata causes observation to fail
// without partial results or ResourceClaim mutation.
func TestReplicaIndicesWithRemainingResourcesRejectsInvalidLegacyMetadata(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name           string
		pclqLabel      string
		controllerName string
		wantCause      error
	}{
		{
			name:           "rejects a PCLQ label that differs from the controller name",
			pclqLabel:      pcsName + "-4-worker",
			controllerName: pcsName + "-2-worker",
		},
		{
			name:           "rejects a PCLQ name with another PCS prefix",
			pclqLabel:      "other-pcs-2-worker",
			controllerName: "other-pcs-2-worker",
		},
		{
			name:           "rejects a PCLQ name with an unparseable PCS replica index",
			pclqLabel:      pcsName + "-invalid-worker",
			controllerName: pcsName + "-invalid-worker",
			wantCause:      strconv.ErrSyntax,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := newPCS(nil, nil)
			claim := newPCLQResourceClaimForPCSReplica(2, nil)
			delete(claim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
			claim.Labels[apicommon.LabelPodClique] = tc.pclqLabel
			claim.OwnerReferences[0].Name = tc.controllerName
			claim.OwnerReferences[0].UID = types.UID(tc.controllerName + "-uid")
			cl := fake.NewClientBuilder().WithScheme(newTestScheme()).
				WithObjects(newPCLQResourceClaimForPCSReplica(0, nil), claim).Build()
			r := _resource{client: cl}

			before := &resourcev1.ResourceClaim{}
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(claim), before))

			pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs.ObjectMeta, []int{0, 2},
			)

			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeGetPCSReplicaIndex, observationError.Code)
			assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
			assert.NotNil(t, observationError.Cause)
			if tc.wantCause != nil {
				assert.ErrorIs(t, err, tc.wantCause)
			}
			assert.Nil(t, pcsReplicaIndicesWithRemainingResources)

			after := &resourcev1.ResourceClaim{}
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(claim), after))
			assert.Equal(t, before, after)
		})
	}
}

// --- Sync ---

func TestSync(t *testing.T) {
	scheme := newTestScheme()

	refs := []grovecorev1beta1.ResourceSharingSpec{
		{Name: "gpu-shared", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
		{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica},
	}
	templates := []grovecorev1beta1.ResourceClaimTemplateConfig{gpuTemplate, gpuSharedTemplate}

	t.Run("creates AllReplicas and PerReplica RCs", func(t *testing.T) {
		pcs := newPCS(refs, templates)
		pclq := newPCLQ(2)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pclq, &component.EmptyState{})
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}

		// AllReplicas RC
		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pclqName + "-all-gpu-shared", Namespace: namespace,
		}, rc))
		assert.Equal(t, pclqName, rc.Labels[apicommon.LabelPodClique])

		// PerReplica RC for index 0
		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pclqName + "-0-gpu-mps", Namespace: namespace,
		}, rc))
		assert.Equal(t, "0", rc.Labels[apicommon.LabelPodCliquePodIndex])
		assert.Equal(t, pclqName, rc.Labels[apicommon.LabelPodClique])

		// PerReplica RC for index 1
		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pclqName + "-1-gpu-mps", Namespace: namespace,
		}, rc))
		assert.Equal(t, "1", rc.Labels[apicommon.LabelPodCliquePodIndex])
	})

	t.Run("PerReplica RCs have ownerRef pointing to PCLQ", func(t *testing.T) {
		pcs := newPCS(refs, templates)
		pclq := newPCLQ(1)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pclq, &component.EmptyState{})
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pclqName + "-0-gpu-mps", Namespace: namespace,
		}, rc))
		require.Len(t, rc.OwnerReferences, 1)
		assert.Equal(t, pclqName, rc.OwnerReferences[0].Name)
		assert.Equal(t, types.UID("pclq-uid"), rc.OwnerReferences[0].UID)
	})

	t.Run("cleans up stale PerReplica RCs after scale-in", func(t *testing.T) {
		pcs := newPCS(refs, templates)
		pclq := newPCLQ(1)

		pclqLabels := pclqResourceClaimLabels(pclq.ObjectMeta)

		staleLabels := make(map[string]string, len(pclqLabels)+1)
		for k, v := range pclqLabels {
			staleLabels[k] = v
		}
		staleLabels[apicommon.LabelPodCliquePodIndex] = "2"
		staleRC := newRC(pclqName+"-2-gpu-mps", staleLabels, pclqName, "pclq-uid")

		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs, staleRC).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pclq, &component.EmptyState{})
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		assert.Error(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pclqName + "-2-gpu-mps", Namespace: namespace,
		}, rc), "stale PerReplica RC should be deleted")
	})

	t.Run("no-op when no ResourceSharing specs", func(t *testing.T) {
		pcs := newPCS(nil, nil)
		pclq := newPCLQ(2)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pclq, &component.EmptyState{})
		require.NoError(t, err)

		rcList := &resourcev1.ResourceClaimList{}
		require.NoError(t, cl.List(context.Background(), rcList))
		assert.Empty(t, rcList.Items)
	})

	t.Run("no-op when clique template not found", func(t *testing.T) {
		pcs := &grovecorev1beta1.PodCliqueSet{
			ObjectMeta: metav1.ObjectMeta{Name: pcsName, Namespace: namespace, UID: "pcs-uid"},
			Spec: grovecorev1beta1.PodCliqueSetSpec{
				Replicas: 1,
				Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
					Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
						{Name: "router"},
					},
					ResourceClaimTemplates: templates,
				},
			},
		}
		pclq := newPCLQ(2)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pclq, &component.EmptyState{})
		require.NoError(t, err)

		rcList := &resourcev1.ResourceClaimList{}
		require.NoError(t, cl.List(context.Background(), rcList))
		assert.Empty(t, rcList.Items)
	})

	t.Run("errors when PCS not found", func(t *testing.T) {
		pclq := newPCLQ(1)
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pclq, &component.EmptyState{})
		assert.Error(t, err)
	})
}

// TestSyncLabelsNewResourceClaimsWithPCSReplicaIndex verifies that ResourceClaims
// in both sharing scopes receive the PCS replica index rather than the Pod index.
func TestSyncLabelsNewResourceClaimsWithPCSReplicaIndex(t *testing.T) {
	t.Parallel()

	pcs, pclq := newPCLQResourceClaimOwners()
	scheme := newTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
	resourceOperator := New(cl, scheme)

	observer, ok := resourceOperator.(component.PCSReplicaResourceObserver)
	require.True(t, ok, "ResourceClaim operator must implement PCSReplicaResourceObserver")

	_, err := resourceOperator.Sync(t.Context(), logr.Discard(), pclq, &component.EmptyState{})
	require.NoError(t, err)

	claimList := &resourcev1.ResourceClaimList{}
	require.NoError(t, cl.List(t.Context(), claimList, client.InNamespace(pclq.Namespace)))
	require.Len(t, claimList.Items, 3)

	expectedClaims := []struct {
		name          string
		podIndexLabel string
	}{
		{name: pclq.Name + "-all-gpu-shared"},
		{name: pclq.Name + "-0-gpu-mps", podIndexLabel: "0"},
		{name: pclq.Name + "-1-gpu-mps", podIndexLabel: "1"},
	}
	for _, expected := range expectedClaims {
		claim := &resourcev1.ResourceClaim{}
		key := client.ObjectKey{Namespace: pclq.Namespace, Name: expected.name}
		require.NoError(t, cl.Get(t.Context(), key, claim))

		assert.Equal(t, "2", claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex], expected.name)
		assert.Equal(t, pclq.Name, claim.Labels[apicommon.LabelPodClique], expected.name)
		assert.True(t, metav1.IsControlledBy(claim, pclq), expected.name)

		if expected.podIndexLabel == "" {
			assert.NotContains(t, claim.Labels, apicommon.LabelPodCliquePodIndex, expected.name)
			continue
		}
		assert.Equal(t, expected.podIndexLabel, claim.Labels[apicommon.LabelPodCliquePodIndex], expected.name)
	}

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{0, 1, 2},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{2}, pcsReplicaIndicesWithRemainingResources)
}

// TestSyncBackfillsPCSReplicaIndexOnDesiredResourceClaims verifies that legacy
// ResourceClaims gain the PCS replica-index label without other changes beyond
// the ResourceVersion, and remain observable before and after backfill.
func TestSyncBackfillsPCSReplicaIndexOnDesiredResourceClaims(t *testing.T) {
	t.Parallel()

	pcs, pclq := newPCLQResourceClaimOwners()
	existingClaims := []*resourcev1.ResourceClaim{
		newLegacyPCLQResourceClaim(pclq, nil),
		newLegacyPCLQResourceClaim(pclq, new(0)),
		newLegacyPCLQResourceClaim(pclq, new(1)),
	}
	scheme := newTestScheme()
	clientBuilder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs)
	for _, claim := range existingClaims {
		require.NotContains(t, claim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
		clientBuilder.WithObjects(claim)
	}
	cl := clientBuilder.Build()
	r := _resource{client: cl, scheme: scheme}

	for _, claim := range existingClaims {
		require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(claim), claim))
	}

	pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{0, 1, 2},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{2}, pcsReplicaIndicesWithRemainingResources)

	_, err = r.Sync(t.Context(), logr.Discard(), pclq, &component.EmptyState{})
	require.NoError(t, err)

	for _, originalClaim := range existingClaims {
		updatedClaim := &resourcev1.ResourceClaim{}
		require.NoError(t, cl.Get(
			t.Context(), client.ObjectKeyFromObject(originalClaim), updatedClaim,
		))

		expectedClaim := originalClaim.DeepCopy()
		expectedClaim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "2"
		expectedClaim.ResourceVersion = updatedClaim.ResourceVersion
		assert.Equal(t, expectedClaim, updatedClaim, originalClaim.Name)
	}

	pcsReplicaIndicesWithRemainingResources, err = r.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{0, 1, 2},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{2}, pcsReplicaIndicesWithRemainingResources)
}

// TestSyncDeletesStaleResourceClaimsWithoutPCSReplicaIndex verifies that stale
// legacy ResourceClaims are deleted while desired ResourceClaims are retained
// and receive the PCS replica-index label.
func TestSyncDeletesStaleResourceClaimsWithoutPCSReplicaIndex(t *testing.T) {
	t.Parallel()

	pcs, pclq := newPCLQResourceClaimOwners()
	retainedClaim := newLegacyPCLQResourceClaim(pclq, new(1))
	staleClaim := newLegacyPCLQResourceClaim(pclq, new(3))
	require.NotContains(t, retainedClaim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
	require.NotContains(t, staleClaim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)

	scheme := newTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(pcs, retainedClaim, staleClaim).Build()
	r := _resource{client: cl, scheme: scheme}

	_, err := r.Sync(t.Context(), logr.Discard(), pclq, &component.EmptyState{})
	require.NoError(t, err)

	err = cl.Get(t.Context(), client.ObjectKeyFromObject(staleClaim), &resourcev1.ResourceClaim{})
	assert.True(t, apierrors.IsNotFound(err), "expected stale ResourceClaim to be absent, got %v", err)

	updatedClaim := &resourcev1.ResourceClaim{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(retainedClaim), updatedClaim))
	assert.Equal(t, retainedClaim.UID, updatedClaim.UID)
	assert.Equal(t, "2", updatedClaim.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
	assert.Equal(t, "1", updatedClaim.Labels[apicommon.LabelPodCliquePodIndex])
}

// TestSyncRejectsMissingPCSReplicaIndexOnMemberPodClique verifies that a missing
// PCS replica index prevents ResourceClaim creation and retains Sync error
// classification after the member clique name has been resolved.
func TestSyncRejectsMissingPCSReplicaIndexOnMemberPodClique(t *testing.T) {
	t.Parallel()

	pcs, pclq := newPCLQResourceClaimOwners()
	pcsgName := pcs.Name + "-2-workers"
	pclq.Name = pcsgName + "-1-worker"
	pclq.Labels[apicommon.LabelPodCliqueScalingGroup] = pcsgName
	pclq.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex] = "1"
	delete(pclq.Labels, apicommon.LabelPodCliqueSetReplicaIndex)

	scheme := newTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
	r := _resource{client: cl, scheme: scheme}

	_, err := r.Sync(t.Context(), logr.Discard(), pclq, &component.EmptyState{})

	var syncError *groveerr.GroveError
	require.ErrorAs(t, err, &syncError)
	assert.Equal(t, errCodeGetPCSReplicaIndex, syncError.Code)
	assert.Equal(t, component.OperationSync, syncError.Operation)
	assert.NotNil(t, syncError.Cause)

	claimList := &resourcev1.ResourceClaimList{}
	require.NoError(t, cl.List(t.Context(), claimList))
	assert.Empty(t, claimList.Items)
}

// --- Delete ---

func TestDelete(t *testing.T) {
	scheme := newTestScheme()

	t.Run("deletes all PCLQ-level RCs", func(t *testing.T) {
		pclqMeta := metav1.ObjectMeta{
			Name:      pclqName,
			Namespace: namespace,
			Labels:    map[string]string{apicommon.LabelPartOfKey: pcsName},
		}
		pclqLabels := pclqResourceClaimLabels(pclqMeta)

		rc1 := newRC(pclqName+"-all-gpu-mps", pclqLabels, pclqName, "pclq-uid")
		rc2 := newRC(pclqName+"-0-gpu-mps", pclqLabels, pclqName, "pclq-uid")
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rc1, rc2).Build()
		r := _resource{client: cl, scheme: scheme}

		err := r.Delete(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		assert.Error(t, cl.Get(context.Background(), types.NamespacedName{Name: pclqName + "-all-gpu-mps", Namespace: namespace}, rc))
		assert.Error(t, cl.Get(context.Background(), types.NamespacedName{Name: pclqName + "-0-gpu-mps", Namespace: namespace}, rc))
	})

	t.Run("does not delete RCs from another PCLQ", func(t *testing.T) {
		pclqMeta := metav1.ObjectMeta{
			Name:      pclqName,
			Namespace: namespace,
			Labels:    map[string]string{apicommon.LabelPartOfKey: pcsName},
		}
		pclqLabels := pclqResourceClaimLabels(pclqMeta)

		otherLabels := resourceclaim.ResourceClaimLabels(pcsName)
		otherLabels[apicommon.LabelPodClique] = "my-pcs-0-router"

		ownRC := newRC(pclqName+"-all-gpu-mps", pclqLabels, pclqName, "pclq-uid")
		otherRC := newRC("my-pcs-0-router-all-gpu-mps", otherLabels, "my-pcs-0-router", "other-uid")
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ownRC, otherRC).Build()
		r := _resource{client: cl, scheme: scheme}

		err := r.Delete(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		assert.Error(t, cl.Get(context.Background(), types.NamespacedName{Name: pclqName + "-all-gpu-mps", Namespace: namespace}, rc))
		assert.NoError(t, cl.Get(context.Background(), types.NamespacedName{Name: "my-pcs-0-router-all-gpu-mps", Namespace: namespace}, rc))
	})

	t.Run("no-op when no RCs exist", func(t *testing.T) {
		pclqMeta := metav1.ObjectMeta{
			Name:      pclqName,
			Namespace: namespace,
			Labels:    map[string]string{apicommon.LabelPartOfKey: pcsName},
		}
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		r := _resource{client: cl, scheme: scheme}

		err := r.Delete(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)
	})

	t.Run("no-op when ResourceClaim API is not served", func(t *testing.T) {
		pclqMeta := metav1.ObjectMeta{
			Name:      pclqName,
			Namespace: namespace,
			Labels:    map[string]string{apicommon.LabelPartOfKey: pcsName},
		}
		cl := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(noResourceClaimAPIInterceptor).Build()
		r := _resource{client: cl, scheme: scheme}

		err := r.Delete(context.Background(), logr.Discard(), pclqMeta)
		require.NoError(t, err)
	})
}

func newTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = grovecorev1beta1.AddToScheme(scheme)
	_ = resourcev1.AddToScheme(scheme)
	return scheme
}

// newPCS returns a minimal PCS with one clique template ("worker") that has
// the given ResourceSharing specs and ResourceClaimTemplates.
func newPCS(refs []grovecorev1beta1.ResourceSharingSpec, templates []grovecorev1beta1.ResourceClaimTemplateConfig) *grovecorev1beta1.PodCliqueSet {
	return &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: pcsName, Namespace: namespace, UID: "pcs-uid"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Replicas: 1,
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{
						Name:            "worker",
						ResourceSharing: refs,
					},
				},
				ResourceClaimTemplates: templates,
			},
		},
	}
}

// newPCLQ returns a PCLQ object with the standard labels expected by the component.
func newPCLQ(replicas int32) *grovecorev1beta1.PodClique {
	return &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pclqName,
			Namespace: namespace,
			UID:       "pclq-uid",
			Labels: map[string]string{
				apicommon.LabelPartOfKey:                pcsName,
				apicommon.LabelManagedByKey:             apicommon.LabelManagedByValue,
				apicommon.LabelPodCliqueSetReplicaIndex: "0",
			},
		},
		Spec: grovecorev1beta1.PodCliqueSpec{
			Replicas: replicas,
			RoleName: "worker",
		},
	}
}

// newPCLQResourceClaimOwners creates a PCS and a PCLQ for PCS replica index 2.
// The PCLQ has two Pod replicas and uses both ResourceClaim sharing scopes.
func newPCLQResourceClaimOwners() (*grovecorev1beta1.PodCliqueSet, *grovecorev1beta1.PodClique) {
	pcs := newPCS(
		[]grovecorev1beta1.ResourceSharingSpec{
			{Name: "gpu-shared", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
			{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica},
		},
		[]grovecorev1beta1.ResourceClaimTemplateConfig{gpuTemplate, gpuSharedTemplate},
	)
	pcs.Spec.Replicas = 3

	pclq := newPCLQ(2)
	pclq.Name = pcs.Name + "-2-worker"
	pclq.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "2"
	return pcs, pclq
}

func newRC(name string, labels map[string]string, ownerName string, ownerUID types.UID) *resourcev1.ResourceClaim {
	controller := true
	return &resourcev1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
					Kind:       "PodClique",
					Name:       ownerName,
					UID:        ownerUID,
					Controller: &controller,
				},
			},
		},
	}
}

// newLegacyPCLQResourceClaim creates a PCLQ-controlled ResourceClaim without a
// PCS replica-index label. A nil Pod index selects AllReplicas sharing.
// Its UID, extra label, and distinct spec make unintended replacement or
// mutation detectable.
func newLegacyPCLQResourceClaim(pclq *grovecorev1beta1.PodClique, podIndex *int) *resourcev1.ResourceClaim {
	claimLabels := resourceclaim.ResourceClaimLabels(pclq.Labels[apicommon.LabelPartOfKey])
	claimLabels[apicommon.LabelPodClique] = pclq.Name
	claimLabels["test.grove.io/preserve"] = "true"

	claimName := resourceclaim.AllReplicasRCName(pclq.Name, "gpu-shared")
	if podIndex != nil {
		claimName = resourceclaim.PerReplicaRCName(pclq.Name, *podIndex, "gpu-mps")
		claimLabels[apicommon.LabelPodCliquePodIndex] = strconv.Itoa(*podIndex)
	}

	claim := newRC(claimName, claimLabels, pclq.Name, pclq.UID)
	claim.Namespace = pclq.Namespace
	claim.UID = types.UID(claimName + "-uid")
	claim.OwnerReferences[0].BlockOwnerDeletion = new(true)
	claim.Spec = *gpuTemplate.TemplateSpec.Spec.DeepCopy()
	claim.Spec.Devices.Requests[0].Name = "legacy-gpu"
	return claim
}

// newPCLQResourceClaimForPCSReplica creates a PCLQ-owned ResourceClaim with a PCS
// replica-index label. A nil Pod index selects AllReplicas sharing.
func newPCLQResourceClaimForPCSReplica(pcsReplicaIndex int, podIndex *int) *resourcev1.ResourceClaim {
	owner := newPCLQ(2)
	owner.Name = apicommon.GeneratePodCliqueName(
		apicommon.ResourceNameReplica{Name: pcsName, Replica: pcsReplicaIndex},
		"worker",
	)
	owner.UID = types.UID(owner.Name + "-uid")
	owner.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(pcsReplicaIndex)

	claim := newLegacyPCLQResourceClaim(owner, podIndex)
	claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(pcsReplicaIndex)
	return claim
}
