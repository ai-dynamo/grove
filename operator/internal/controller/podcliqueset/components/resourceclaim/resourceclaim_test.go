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
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	pcsName   = "my-pcs"
	namespace = "default"
)

var gpuTemplate = grovecorev1beta1.ResourceClaimTemplateConfig{
	Name: "gpu-mps",
	TemplateSpec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{
			Devices: resourcev1.DeviceClaim{
				Requests: []resourcev1.DeviceRequest{{Name: "gpu"}},
			},
		},
	},
}

var gpuSharedTemplate = grovecorev1beta1.ResourceClaimTemplateConfig{
	Name: "gpu-shared",
	TemplateSpec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{
			Devices: resourcev1.DeviceClaim{
				Requests: []resourcev1.DeviceRequest{{Name: "gpu-shared"}},
			},
		},
	},
}

// --- GetExistingResourceNames ---

func TestGetExistingResourceNames(t *testing.T) {
	scheme := newTestScheme()
	pcsMeta := metav1.ObjectMeta{Name: pcsName, Namespace: namespace, UID: "pcs-uid"}
	labels := pcsRCLabels()

	t.Run("returns matching RCs", func(t *testing.T) {
		rc1 := newRC(pcsName+"-all-gpu-mps", labels)
		rc2 := newRC(pcsName+"-0-gpu-mps", labels)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rc1, rc2).Build()
		r := _resource{client: cl, scheme: scheme}

		names, err := r.GetExistingResourceNames(context.Background(), logr.Discard(), pcsMeta)
		require.NoError(t, err)
		assert.Len(t, names, 2)
		assert.ElementsMatch(t, []string{pcsName + "-all-gpu-mps", pcsName + "-0-gpu-mps"}, names)
	})

	t.Run("returns empty when no RCs exist", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		r := _resource{client: cl, scheme: scheme}

		names, err := r.GetExistingResourceNames(context.Background(), logr.Discard(), pcsMeta)
		require.NoError(t, err)
		assert.Empty(t, names)
	})
}

func TestGetExistingResourceNamesPropagatesListError(t *testing.T) {
	t.Parallel()

	pcs := newPCS(1, nil, nil)
	listError := apierrors.NewServiceUnavailable("ResourceClaim listing failed")
	cl := testutils.NewTestClientBuilder().
		WithScheme(newTestScheme()).
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			resourcev1.SchemeGroupVersion.WithKind("ResourceClaimList"),
			nil,
			listError,
		).
		Build()

	names, err := New(cl, cl.Scheme()).GetExistingResourceNames(
		t.Context(), logr.Discard(), pcs.ObjectMeta,
	)

	var listingError *groveerr.GroveError
	require.ErrorAs(t, err, &listingError)
	assert.Equal(t, errCodeListResourceClaims, listingError.Code)
	assert.Equal(t, component.OperationGetExistingResourceNames, listingError.Operation)
	assert.Same(t, listError, listingError.Cause)
	assert.Nil(t, names)
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := newPCS(3, nil, nil)

	testCases := []struct {
		name                                        string
		resourceClaims                              []client.Object
		wantPCSReplicaIndicesWithRemainingResources []int
		wantErrorCode                               grovecorev1beta1.ErrorCode
	}{
		{
			name: "no ResourceClaims",
		},
		{
			name: "returns sorted requested indices without duplicates",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(4, "gpu-mps"),
				resourceClaimForPCSReplica(1, "gpu-mps"),
				resourceClaimForPCSReplica(1, "gpu-shared"),
				resourceClaimForPCSReplica(3, "gpu-mps"),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1, 4},
		},
		{
			name: "excludes PCS-wide AllReplicas claim",
			resourceClaims: []client.Object{
				newRC(resourceclaim.AllReplicasRCName(pcsName, "gpu-shared"), pcsRCLabels()),
			},
		},
		{
			name: "terminating per-replica claim remains present",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.DeletionTimestamp = new(metav1.NewTime(time.Unix(1, 0)))
						claim.Finalizers = []string{"test.grove.io/hold"}
					}),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name: "malformed replica label discards partial observation",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(0, "gpu-mps"),
				resourceClaimForPCSReplica(3, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "present but empty replica label prevents confirmation",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = ""
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "excludes previous PCS owner before validating labels",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.OwnerReferences[0].UID = "previous-pcs-uid"
						claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
					}),
			},
		},
		{
			name: "excludes non-controller owner reference",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.OwnerReferences[0].Controller = new(false)
					}),
			},
		},
		{
			name: "excludes missing owner reference",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.OwnerReferences = nil
					}),
			},
		},
		{
			name: "excludes PCSG-owned claim",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.OwnerReferences[0].Kind = "PodCliqueScalingGroup"
						claim.OwnerReferences[0].Name = pcsName + "-1-workers"
						claim.OwnerReferences[0].UID = "pcsg-uid"
					}),
			},
		},
		{
			name: "excludes PCLQ-owned claim",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.OwnerReferences[0].Kind = "PodClique"
						claim.OwnerReferences[0].Name = pcsName + "-1-worker"
						claim.OwnerReferences[0].UID = "pclq-uid"
					}),
			},
		},
		{
			name: "excludes another namespace",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.Namespace = "other-namespace"
					}),
			},
		},
		{
			name: "excludes another component",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(1, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.Labels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodGang
					}),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := fake.NewClientBuilder().
				WithScheme(newTestScheme()).
				WithObjects(tc.resourceClaims...).
				Build()
			operator := New(cl, cl.Scheme())
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsObjectMeta := *pcs.ObjectMeta.DeepCopy()
			originalPCSObjectMeta := pcsObjectMeta.DeepCopy()
			pcsReplicaIndices := []int{4, 0, 1, 4}
			originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

			claimsBeforeObservation := &resourcev1.ResourceClaimList{}
			require.NoError(t, cl.List(t.Context(), claimsBeforeObservation))

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsObjectMeta, pcsReplicaIndices,
			)

			claimsAfterObservation := &resourcev1.ResourceClaimList{}
			require.NoError(t, cl.List(t.Context(), claimsAfterObservation))
			assert.Equal(t, claimsBeforeObservation, claimsAfterObservation)
			assert.Equal(t, *originalPCSObjectMeta, pcsObjectMeta)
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

			pcs := newPCS(1, nil, nil)
			listError := apierrors.NewServiceUnavailable("ResourceClaim listing failed")
			cl := testutils.NewTestClientBuilder().
				WithScheme(newTestScheme()).
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					resourcev1.SchemeGroupVersion.WithKind("ResourceClaimList"),
					nil,
					listError,
				).
				Build()
			r := _resource{client: cl, scheme: cl.Scheme()}

			pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs.ObjectMeta, tc.pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

func TestReplicaIndicesWithRemainingResourcesPropagatesListError(t *testing.T) {
	t.Parallel()

	pcs := newPCS(1, nil, nil)
	listError := apierrors.NewServiceUnavailable("ResourceClaim listing failed")
	cl := testutils.NewTestClientBuilder().
		WithScheme(newTestScheme()).
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			resourcev1.SchemeGroupVersion.WithKind("ResourceClaimList"),
			nil,
			listError,
		).
		Build()
	r := _resource{client: cl, scheme: cl.Scheme()}

	pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{0},
	)

	var observationError *groveerr.GroveError
	require.ErrorAs(t, err, &observationError)
	assert.Equal(t, errCodeListResourceClaims, observationError.Code)
	assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
	assert.Same(t, listError, observationError.Cause)
	assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
}

// --- Sync ---

func TestSync(t *testing.T) {
	scheme := newTestScheme()

	refs := []grovecorev1beta1.PCSResourceSharingSpec{
		{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-shared", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas}},
		{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica}},
	}
	templates := []grovecorev1beta1.ResourceClaimTemplateConfig{gpuTemplate, gpuSharedTemplate}

	t.Run("creates AllReplicas and PerReplica RCs", func(t *testing.T) {
		pcs := newPCS(2, refs, templates)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}

		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pcsName + "-all-gpu-shared", Namespace: namespace,
		}, rc))
		assert.NotContains(t, rc.Labels, apicommon.LabelPodCliqueSetReplicaIndex)

		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pcsName + "-0-gpu-mps", Namespace: namespace,
		}, rc))
		assert.Equal(t, "0", rc.Labels[apicommon.LabelPodCliqueSetReplicaIndex])

		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pcsName + "-1-gpu-mps", Namespace: namespace,
		}, rc))
		assert.Equal(t, "1", rc.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
	})

	t.Run("RCs have ownerRef pointing to PCS", func(t *testing.T) {
		pcs := newPCS(1, refs, templates)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pcsName + "-all-gpu-shared", Namespace: namespace,
		}, rc))
		require.Len(t, rc.OwnerReferences, 1)
		assert.Equal(t, pcsName, rc.OwnerReferences[0].Name)
		assert.Equal(t, types.UID("pcs-uid"), rc.OwnerReferences[0].UID)
	})

	t.Run("cleans up stale PerReplica RCs after scale-in", func(t *testing.T) {
		pcs := newPCS(1, refs, templates)

		staleLabels := pcsRCLabels()
		staleLabels[apicommon.LabelPodCliqueSetReplicaIndex] = "2"
		staleRC := newRC(pcsName+"-2-gpu-mps", staleLabels)

		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs, staleRC).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		assert.Error(t, cl.Get(context.Background(), types.NamespacedName{
			Name: pcsName + "-2-gpu-mps", Namespace: namespace,
		}, rc), "stale PerReplica RC should be deleted")
	})

	t.Run("no-op when no ResourceSharing specs", func(t *testing.T) {
		pcs := newPCS(2, nil, nil)
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		r := _resource{client: cl, scheme: scheme}

		result, err := r.Sync(
			t.Context(), logr.Discard(), pcs,
			&pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))},
		)
		require.NoError(t, err)
		assert.Equal(t, pcssync.Result{}, result)

		rcList := &resourcev1.ResourceClaimList{}
		require.NoError(t, cl.List(t.Context(), rcList))
		assert.Empty(t, rcList.Items)
	})

	t.Run("AllReplicas creates one PCS-wide claim", func(t *testing.T) {
		allReplicasOnly := []grovecorev1beta1.PCSResourceSharingSpec{
			{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
				Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas,
			}},
		}
		pcs := newPCS(3, allReplicasOnly, templates)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		result, err := r.Sync(
			t.Context(), logr.Discard(), pcs,
			&pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))},
		)
		require.NoError(t, err)
		assert.Equal(t, pcssync.Result{}, result)

		rcList := &resourcev1.ResourceClaimList{}
		require.NoError(t, cl.List(t.Context(), rcList))
		require.Len(t, rcList.Items, 1)
		assert.Equal(t, resourceclaim.AllReplicasRCName(pcsName, "gpu-mps"), rcList.Items[0].Name)
		assert.NotContains(t, rcList.Items[0].Labels, apicommon.LabelPodCliqueSetReplicaIndex)

		pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
			t.Context(), pcs.ObjectMeta, []int{0, 1, 2},
		)
		require.NoError(t, err)
		assert.Empty(t, pcsReplicaIndicesWithRemainingResources)
	})

	t.Run("PerReplica creates one RC per replica", func(t *testing.T) {
		perReplicaOnly := []grovecorev1beta1.PCSResourceSharingSpec{
			{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica}},
		}
		pcs := newPCS(3, perReplicaOnly, templates)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pcs).Build()
		r := _resource{client: cl, scheme: scheme}

		_, err := r.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: lo.Range(int(pcs.Spec.Replicas))})
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		for i := range 3 {
			require.NoError(t, cl.Get(context.Background(), types.NamespacedName{
				Name: pcsName + "-" + strconv.Itoa(i) + "-gpu-mps", Namespace: namespace,
			}, rc))
		}
	})
}

func TestSyncUsesSparseReplicaIndices(t *testing.T) {
	t.Parallel()

	scheme := newTestScheme()
	refs := []grovecorev1beta1.PCSResourceSharingSpec{
		{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
			Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica,
		}},
	}
	pcs := newPCS(3, refs, []grovecorev1beta1.ResourceClaimTemplateConfig{gpuTemplate})
	staleClaim := resourceClaimForPCSReplica(1, "gpu-mps")
	highIndexClaim := resourceClaimForPCSReplica(4, "gpu-mps")
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(pcs, staleClaim, highIndexClaim).
		Build()
	r := _resource{client: cl, scheme: scheme}
	state := &pcssync.State{
		ExpectedReplicaIndices: []int{0, 2, 4},
		ScaleInReplicaIndices:  []int{1},
	}

	result, err := r.Sync(t.Context(), logr.Discard(), pcs, state)

	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)
	for _, pcsReplicaIndex := range []int{0, 2, 4} {
		claimKey := client.ObjectKey{
			Name:      resourceclaim.PerReplicaRCName(pcsName, pcsReplicaIndex, "gpu-mps"),
			Namespace: namespace,
		}
		require.NoError(t, cl.Get(t.Context(), claimKey, &resourcev1.ResourceClaim{}))
	}
	err = cl.Get(t.Context(), client.ObjectKeyFromObject(staleClaim), &resourcev1.ResourceClaim{})
	assert.True(t, apierrors.IsNotFound(err), "expected stale claim to be absent, got %v", err)

	pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{4, 1, 0, 2},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0, 2, 4}, pcsReplicaIndicesWithRemainingResources)
	assert.Equal(t, []int{0, 2, 4}, state.ExpectedReplicaIndices)
	assert.Equal(t, []int{1}, state.ScaleInReplicaIndices)
}

func TestSyncReportsResourceClaimDiscoveryErrors(t *testing.T) {
	t.Parallel()

	listError := apierrors.NewServiceUnavailable("ResourceClaim listing failed")
	testCases := []struct {
		name           string
		resourceClaims []client.Object
		listError      *apierrors.StatusError
		wantErrorCode  grovecorev1beta1.ErrorCode
		wantCause      error
	}{
		{
			name:          "listing failure",
			listError:     listError,
			wantErrorCode: errCodeListResourceClaims,
			wantCause:     listError,
		},
		{
			name: "malformed PCS replica index",
			resourceClaims: []client.Object{
				resourceClaimForPCSReplica(0, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
			wantCause:     strconv.ErrSyntax,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			refs := []grovecorev1beta1.PCSResourceSharingSpec{
				{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
					Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica,
				}},
			}
			pcs := newPCS(1, refs, []grovecorev1beta1.ResourceClaimTemplateConfig{gpuTemplate})
			cl := testutils.NewTestClientBuilder().
				WithScheme(newTestScheme()).
				WithObjects(tc.resourceClaims...).
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					resourcev1.SchemeGroupVersion.WithKind("ResourceClaimList"),
					nil,
					tc.listError,
				).
				Build()

			result, err := New(cl, cl.Scheme()).Sync(
				t.Context(), logr.Discard(), pcs,
				&pcssync.State{ExpectedReplicaIndices: []int{0}},
			)

			var syncError *groveerr.GroveError
			require.ErrorAs(t, err, &syncError)
			assert.Equal(t, tc.wantErrorCode, syncError.Code)
			assert.Equal(t, component.OperationSync, syncError.Operation)
			assert.ErrorIs(t, syncError.Cause, tc.wantCause)
			assert.Equal(t, pcssync.Result{}, result)
		})
	}
}

func TestSyncWrapsResourceClaimEnsureErrorsOnce(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name           string
		failedMethod   testutils.ClientMethod
		resourceClaims []client.Object
	}{
		{
			name:         "get failures",
			failedMethod: testutils.ClientMethodGet,
		},
		{
			name:         "create failures",
			failedMethod: testutils.ClientMethodCreate,
		},
		{
			name:         "update failures",
			failedMethod: testutils.ClientMethodUpdate,
			resourceClaims: []client.Object{
				newRC(
					resourceclaim.AllReplicasRCName(pcsName, "gpu-shared"),
					apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsName),
				),
				resourceClaimForPCSReplica(0, "gpu-mps",
					func(claim *resourcev1.ResourceClaim) {
						delete(claim.Labels, apicommon.LabelComponentKey)
					}),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			refs := []grovecorev1beta1.PCSResourceSharingSpec{
				{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
					Name: "gpu-shared", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas,
				}},
				{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
					Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica,
				}},
			}
			pcs := newPCS(1, refs, []grovecorev1beta1.ResourceClaimTemplateConfig{
				gpuSharedTemplate, gpuTemplate,
			})
			allReplicasError := apierrors.NewServiceUnavailable("AllReplicas claim operation failed")
			perReplicaError := apierrors.NewServiceUnavailable("PerReplica claim operation failed")
			cl := testutils.NewTestClientBuilder().
				WithScheme(newTestScheme()).
				WithObjects(tc.resourceClaims...).
				RecordErrorForObjects(
					tc.failedMethod, allReplicasError,
					client.ObjectKey{
						Name:      resourceclaim.AllReplicasRCName(pcsName, "gpu-shared"),
						Namespace: namespace,
					},
				).
				RecordErrorForObjects(
					tc.failedMethod, perReplicaError,
					client.ObjectKey{
						Name:      resourceclaim.PerReplicaRCName(pcsName, 0, "gpu-mps"),
						Namespace: namespace,
					},
				).
				Build()

			result, err := New(cl, cl.Scheme()).Sync(
				t.Context(), logr.Discard(), pcs,
				&pcssync.State{ExpectedReplicaIndices: []int{0}},
			)

			var syncError *groveerr.GroveError
			require.ErrorAs(t, err, &syncError)
			assert.Equal(t, errCodeEnsureResourceClaims, syncError.Code)
			assert.Equal(t, component.OperationSync, syncError.Operation)
			assert.ErrorIs(t, syncError.Cause, allReplicasError)
			assert.ErrorIs(t, syncError.Cause, perReplicaError)
			assert.Equal(t, pcssync.Result{}, result)

			var nestedGroveError *groveerr.GroveError
			assert.False(t, errors.As(syncError.Cause, &nestedGroveError),
				"task errors must not contain nested GroveErrors")
		})
	}
}

func TestSyncWrapsResourceClaimDeletionErrorsOnce(t *testing.T) {
	t.Parallel()

	refs := []grovecorev1beta1.PCSResourceSharingSpec{
		{ResourceSharingSpec: grovecorev1beta1.ResourceSharingSpec{
			Name: "gpu-mps", Scope: grovecorev1beta1.ResourceSharingScopePerReplica,
		}},
	}
	pcs := newPCS(1, refs, []grovecorev1beta1.ResourceClaimTemplateConfig{gpuTemplate})
	firstClaim := resourceClaimForPCSReplica(1, "gpu-mps")
	secondClaim := resourceClaimForPCSReplica(2, "gpu-mps")
	firstDeletionError := apierrors.NewServiceUnavailable("first claim deletion failed")
	secondDeletionError := apierrors.NewServiceUnavailable("second claim deletion failed")
	cl := testutils.NewTestClientBuilder().
		WithScheme(newTestScheme()).
		WithObjects(firstClaim, secondClaim).
		RecordErrorForObjects(
			testutils.ClientMethodDelete, firstDeletionError,
			client.ObjectKeyFromObject(firstClaim),
		).
		RecordErrorForObjects(
			testutils.ClientMethodDelete, secondDeletionError,
			client.ObjectKeyFromObject(secondClaim),
		).
		Build()

	result, err := New(cl, cl.Scheme()).Sync(
		t.Context(), logr.Discard(), pcs,
		&pcssync.State{ExpectedReplicaIndices: []int{0}},
	)

	var syncError *groveerr.GroveError
	require.ErrorAs(t, err, &syncError)
	assert.Equal(t, errCodeDeleteResourceClaims, syncError.Code)
	assert.Equal(t, component.OperationSync, syncError.Operation)
	assert.ErrorIs(t, syncError.Cause, firstDeletionError)
	assert.ErrorIs(t, syncError.Cause, secondDeletionError)
	assert.Equal(t, pcssync.Result{}, result)

	var nestedGroveError *groveerr.GroveError
	assert.False(t, errors.As(syncError.Cause, &nestedGroveError),
		"task errors must not contain nested GroveErrors")
}

// --- Delete ---

func TestDelete(t *testing.T) {
	scheme := newTestScheme()
	labels := pcsRCLabels()

	t.Run("deletes all PCS-level RCs", func(t *testing.T) {
		pcsMeta := metav1.ObjectMeta{Name: pcsName, Namespace: namespace}

		rc1 := newRC(pcsName+"-all-gpu-shared", labels)
		rc2 := newRC(pcsName+"-0-gpu-mps", labels)
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(rc1, rc2).Build()
		r := _resource{client: cl, scheme: scheme}

		err := r.Delete(context.Background(), logr.Discard(), pcsMeta)
		require.NoError(t, err)

		rc := &resourcev1.ResourceClaim{}
		assert.Error(t, cl.Get(context.Background(), types.NamespacedName{Name: pcsName + "-all-gpu-shared", Namespace: namespace}, rc))
		assert.Error(t, cl.Get(context.Background(), types.NamespacedName{Name: pcsName + "-0-gpu-mps", Namespace: namespace}, rc))
	})

	t.Run("no-op when no RCs exist", func(t *testing.T) {
		pcsMeta := metav1.ObjectMeta{Name: pcsName, Namespace: namespace}
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		r := _resource{client: cl, scheme: scheme}

		err := r.Delete(context.Background(), logr.Discard(), pcsMeta)
		require.NoError(t, err)
	})
}

func TestDeletePropagatesResourceClaimDeletionError(t *testing.T) {
	t.Parallel()

	pcs := newPCS(1, nil, nil)
	deleteError := apierrors.NewServiceUnavailable("ResourceClaim deletion failed")
	cl := testutils.NewTestClientBuilder().
		WithScheme(newTestScheme()).
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodDeleteAll,
			client.ObjectKey{Namespace: pcs.Namespace},
			resourcev1.SchemeGroupVersion.WithKind("ResourceClaim"),
			nil,
			deleteError,
		).
		Build()

	err := New(cl, cl.Scheme()).Delete(t.Context(), logr.Discard(), pcs.ObjectMeta)

	var deletionError *groveerr.GroveError
	require.ErrorAs(t, err, &deletionError)
	assert.Equal(t, errCodeDeleteResourceClaims, deletionError.Code)
	assert.Equal(t, component.OperationDelete, deletionError.Operation)
	assert.Same(t, deleteError, deletionError.Cause)
}

func newTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = grovecorev1beta1.AddToScheme(scheme)
	_ = resourcev1.AddToScheme(scheme)
	return scheme
}

func newPCS(replicas int32, refs []grovecorev1beta1.PCSResourceSharingSpec, templates []grovecorev1beta1.ResourceClaimTemplateConfig) *grovecorev1beta1.PodCliqueSet {
	return &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: pcsName, Namespace: namespace, UID: "pcs-uid"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Replicas: replicas,
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker"},
				},
				ResourceClaimTemplates: templates,
				ResourceSharing:        refs,
			},
		},
	}
}

func newRC(name string, labels map[string]string) *resourcev1.ResourceClaim {
	return &resourcev1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace, Labels: labels,
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
					Kind:       "PodCliqueSet",
					Name:       pcsName,
					UID:        "pcs-uid",
					Controller: func() *bool { b := true; return &b }(),
				},
			},
		},
	}
}

func pcsRCLabels() map[string]string {
	return resourceclaim.ResourceClaimLabels(pcsName)
}

func resourceClaimForPCSReplica(
	pcsReplicaIndex int,
	templateName string,
	options ...func(*resourcev1.ResourceClaim),
) *resourcev1.ResourceClaim {
	claimLabels := pcsRCLabels()
	claimLabels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(pcsReplicaIndex)
	claim := newRC(resourceclaim.PerReplicaRCName(pcsName, pcsReplicaIndex, templateName), claimLabels)
	for _, option := range options {
		option(claim)
	}
	return claim
}
