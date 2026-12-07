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

package service

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// TestNew tests creating a new Service operator.
func TestNew(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = grovecorev1beta1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)

	cl := fake.NewClientBuilder().WithScheme(scheme).Build()

	operator := New(cl, scheme)

	assert.NotNil(t, operator)
	assert.Implements(t, (*component.PCSReplicaResourceObserver)(nil), operator)
}

// TestGetExistingResourceNames tests getting existing service names.
func TestGetExistingResourceNames(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = grovecorev1beta1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)

	// Test with no existing services
	t.Run("no existing services", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		operator := New(cl, scheme)

		pcsObjMeta := metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
			UID:       "pcs-uid-123",
		}

		names, err := operator.GetExistingResourceNames(context.Background(), logr.Discard(), pcsObjMeta)

		require.NoError(t, err)
		assert.Empty(t, names)
	})

	// Test with existing services owned by PCS
	t.Run("existing owned services", func(t *testing.T) {
		pcsUID := types.UID("pcs-uid-123")
		svc1 := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs-0",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelManagedByKey:             apicommon.LabelManagedByValue,
					apicommon.LabelPartOfKey:                "test-pcs",
					apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService,
					apicommon.LabelPodCliqueSetReplicaIndex: "0",
				},
				OwnerReferences: []metav1.OwnerReference{
					{
						APIVersion: "grove.ai-dynamo.io/v1alpha1",
						Kind:       "PodCliqueSet",
						Name:       "test-pcs",
						UID:        pcsUID,
						Controller: ptr.To(true),
					},
				},
			},
		}
		svc2 := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs-1",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelManagedByKey:             apicommon.LabelManagedByValue,
					apicommon.LabelPartOfKey:                "test-pcs",
					apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService,
					apicommon.LabelPodCliqueSetReplicaIndex: "1",
				},
				OwnerReferences: []metav1.OwnerReference{
					{
						APIVersion: "grove.ai-dynamo.io/v1alpha1",
						Kind:       "PodCliqueSet",
						Name:       "test-pcs",
						UID:        pcsUID,
						Controller: ptr.To(true),
					},
				},
			},
		}

		cl := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(svc1, svc2).
			Build()
		operator := New(cl, scheme)

		pcsObjMeta := metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
			UID:       pcsUID,
		}

		names, err := operator.GetExistingResourceNames(context.Background(), logr.Discard(), pcsObjMeta)

		require.NoError(t, err)
		assert.Len(t, names, 2)
		assert.Contains(t, names, "test-pcs-0")
		assert.Contains(t, names, "test-pcs-1")
	})

	// Test with existing service not owned by this PCS
	t.Run("existing not owned services", func(t *testing.T) {
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs-0",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelManagedByKey:             apicommon.LabelManagedByValue,
					apicommon.LabelPartOfKey:                "test-pcs",
					apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService,
					apicommon.LabelPodCliqueSetReplicaIndex: "0",
				},
				OwnerReferences: []metav1.OwnerReference{
					{
						APIVersion: "grove.ai-dynamo.io/v1alpha1",
						Kind:       "PodCliqueSet",
						Name:       "other-pcs",
						UID:        types.UID("other-uid"),
						Controller: ptr.To(true),
					},
				},
			},
		}

		cl := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(svc).
			Build()
		operator := New(cl, scheme)

		pcsObjMeta := metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
			UID:       "pcs-uid-123",
		}

		names, err := operator.GetExistingResourceNames(context.Background(), logr.Discard(), pcsObjMeta)

		require.NoError(t, err)
		// Should not include the service owned by another PCS
		assert.Empty(t, names)
	})
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
	ownerReference := *metav1.NewControllerRef(
		pcs, grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueSet"),
	)

	previousOwnerReference := ownerReference
	previousOwnerReference.UID = "previous-pcs-uid"

	nonControllerReference := ownerReference
	nonControllerReference.Controller = ptr.To(false)

	terminatingService := serviceForReplica(pcs.Name, pcs.Namespace, 1, ownerReference)
	terminatingService.Finalizers = []string{"test.grove.io/hold"}
	terminatingService.DeletionTimestamp = ptr.To(metav1.NewTime(time.Unix(1, 0)))

	unrelatedService := serviceForReplica(pcs.Name, pcs.Namespace, 0, ownerReference)
	unrelatedService.Labels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodGang

	malformedService := serviceForReplica(pcs.Name, pcs.Namespace, 0, ownerReference)
	malformedService.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"

	missingLabelService := serviceForReplica(pcs.Name, pcs.Namespace, 0, ownerReference)
	delete(missingLabelService.Labels, apicommon.LabelPodCliqueSetReplicaIndex)

	testCases := []struct {
		name                    string
		services                []*corev1.Service
		pcsReplicaIndices       []int
		wantRemainingPCSIndices []int
		wantError               bool
	}{
		{
			name:              "no Services remain",
			pcsReplicaIndices: []int{0, 1},
		},
		{
			name: "returns only requested indices without duplicates",
			services: []*corev1.Service{
				serviceForReplica(pcs.Name, pcs.Namespace, 0, ownerReference),
				serviceForReplica(pcs.Name, pcs.Namespace, 2, ownerReference),
				serviceForReplica(pcs.Name, pcs.Namespace, 4, ownerReference),
			},
			pcsReplicaIndices:       []int{4, 0, 1, 4},
			wantRemainingPCSIndices: []int{0, 4},
		},
		{
			name:                    "terminating Service still remains",
			services:                []*corev1.Service{terminatingService},
			pcsReplicaIndices:       []int{1},
			wantRemainingPCSIndices: []int{1},
		},
		{
			name: "excludes previous PCS owner UID",
			services: []*corev1.Service{
				serviceForReplica(pcs.Name, pcs.Namespace, 0, previousOwnerReference),
			},
			pcsReplicaIndices: []int{0},
		},
		{
			name: "excludes non-controller owner reference",
			services: []*corev1.Service{
				serviceForReplica(pcs.Name, pcs.Namespace, 0, nonControllerReference),
			},
			pcsReplicaIndices: []int{0},
		},
		{
			name: "excludes another namespace",
			services: []*corev1.Service{
				serviceForReplica(pcs.Name, "other-namespace", 0, ownerReference),
			},
			pcsReplicaIndices: []int{0},
		},
		{
			name:              "excludes another component",
			services:          []*corev1.Service{unrelatedService},
			pcsReplicaIndices: []int{0},
		},
		{
			name:              "rejects malformed replica index",
			services:          []*corev1.Service{malformedService},
			pcsReplicaIndices: []int{0},
			wantError:         true,
		},
		{
			name:              "rejects missing replica index",
			services:          []*corev1.Service{missingLabelService},
			pcsReplicaIndices: []int{0},
			wantError:         true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clientBuilder := testutils.NewTestClientBuilder()
			for _, svc := range tc.services {
				clientBuilder.WithObjects(svc.DeepCopy())
			}
			cl := clientBuilder.Build()
			observer := New(cl, cl.Scheme()).(component.PCSReplicaResourceObserver)

			pcsToObserve := pcs.DeepCopy()
			pcsReplicaIndices := slices.Clone(tc.pcsReplicaIndices)
			before := &corev1.ServiceList{}
			require.NoError(t, cl.List(t.Context(), before))

			remainingPCSReplicaIndices, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsToObserve, pcsReplicaIndices,
			)

			after := &corev1.ServiceList{}
			require.NoError(t, cl.List(t.Context(), after))
			assert.ElementsMatch(t, before.Items, after.Items)
			assert.Equal(t, pcs, pcsToObserve)
			assert.Equal(t, tc.pcsReplicaIndices, pcsReplicaIndices)

			if tc.wantError {
				var observationError *groveerr.GroveError
				require.ErrorAs(t, err, &observationError)
				assert.Equal(t, errObservePodCliqueSetService, observationError.Code)
				assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
				assert.NotNil(t, observationError.Cause)
				assert.Nil(t, remainingPCSReplicaIndices)
				return
			}

			require.NoError(t, err)
			assert.ElementsMatch(t, tc.wantRemainingPCSIndices, remainingPCSReplicaIndices)
			assert.True(t, slices.IsSorted(remainingPCSReplicaIndices))
		})
	}
}

func TestReplicaIndicesWithRemainingResourcesSkipsListingForEmptyRequests(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name              string
		pcsReplicaIndices []int
	}{
		{name: "nil request"},
		{name: "empty request", pcsReplicaIndices: []int{}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
			cl := testutils.NewTestClientBuilder().
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					corev1.SchemeGroupVersion.WithKind("ServiceList"),
					nil,
					apierrors.NewServiceUnavailable("Service list must not be called"),
				).
				Build()
			observer := New(cl, cl.Scheme()).(component.PCSReplicaResourceObserver)

			remainingPCSReplicaIndices, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, tc.pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Empty(t, remainingPCSReplicaIndices)
		})
	}
}

func TestReplicaIndicesWithRemainingResourcesPropagatesListError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
	listError := apierrors.NewServiceUnavailable("Service list failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			corev1.SchemeGroupVersion.WithKind("ServiceList"),
			nil,
			listError,
		).
		Build()
	observer := New(cl, cl.Scheme()).(component.PCSReplicaResourceObserver)

	remainingPCSReplicaIndices, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{0},
	)

	var observationError *groveerr.GroveError
	require.ErrorAs(t, err, &observationError)
	assert.Equal(t, errObservePodCliqueSetService, observationError.Code)
	assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
	assert.ErrorIs(t, observationError.Cause, listError)
	assert.Nil(t, remainingPCSReplicaIndices)
}

// TestSync tests synchronizing services.
func TestSync(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = grovecorev1beta1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)

	// Test creating new services
	t.Run("creates new services", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		operator := New(cl, scheme)

		pcs := &grovecorev1beta1.PodCliqueSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs",
				Namespace: "default",
				UID:       types.UID("pcs-uid-123"),
			},
			Spec: grovecorev1beta1.PodCliqueSetSpec{
				Replicas: 2,
			},
		}

		_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: []int{0, 1}})

		require.NoError(t, err)

		// Verify services were created
		for i := 0; i < 2; i++ {
			svc := &corev1.Service{}
			serviceName := fmt.Sprintf("test-pcs-%d", i)
			err = cl.Get(context.Background(), client.ObjectKey{Name: serviceName, Namespace: "default"}, svc)
			require.NoError(t, err)
			assert.Equal(t, serviceName, svc.Name)
			// Verify labels
			assert.Equal(t, apicommon.LabelManagedByValue, svc.Labels[apicommon.LabelManagedByKey])
			assert.Equal(t, "test-pcs", svc.Labels[apicommon.LabelPartOfKey])
			assert.Equal(t, fmt.Sprintf("%d", i), svc.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
			// Verify service spec
			assert.Equal(t, "None", svc.Spec.ClusterIP)
			assert.False(t, svc.Spec.PublishNotReadyAddresses)
			// Verify selector
			assert.Equal(t, "test-pcs", svc.Spec.Selector[apicommon.LabelPartOfKey])
			assert.Equal(t, fmt.Sprintf("%d", i), svc.Spec.Selector[apicommon.LabelPodCliqueSetReplicaIndex])
		}
	})

	// Test creating services with PublishNotReadyAddresses
	t.Run("creates services with PublishNotReadyAddresses", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		operator := New(cl, scheme)

		pcs := &grovecorev1beta1.PodCliqueSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs",
				Namespace: "default",
				UID:       types.UID("pcs-uid-123"),
			},
			Spec: grovecorev1beta1.PodCliqueSetSpec{
				Replicas: 1,
				Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
					HeadlessServiceConfig: &grovecorev1beta1.HeadlessServiceConfig{
						PublishNotReadyAddresses: true,
					},
				},
			},
		}

		_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: []int{0}})

		require.NoError(t, err)

		// Verify service was created with PublishNotReadyAddresses
		svc := &corev1.Service{}
		err = cl.Get(context.Background(), client.ObjectKey{Name: "test-pcs-0", Namespace: "default"}, svc)
		require.NoError(t, err)
		assert.True(t, svc.Spec.PublishNotReadyAddresses)
	})

	// Test updating existing service
	t.Run("updates existing service", func(t *testing.T) {
		pcsUID := types.UID("pcs-uid-123")
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs-0",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
					apicommon.LabelPartOfKey:    "test-pcs",
				},
			},
			Spec: corev1.ServiceSpec{
				ClusterIP:                "None",
				PublishNotReadyAddresses: false,
			},
		}

		cl := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(svc).
			Build()
		operator := New(cl, scheme)

		pcs := &grovecorev1beta1.PodCliqueSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs",
				Namespace: "default",
				UID:       pcsUID,
			},
			Spec: grovecorev1beta1.PodCliqueSetSpec{
				Replicas: 1,
				Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
					HeadlessServiceConfig: &grovecorev1beta1.HeadlessServiceConfig{
						PublishNotReadyAddresses: true,
					},
				},
			},
		}

		_, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: []int{0}})

		require.NoError(t, err)

		// Verify service was updated
		updatedSvc := &corev1.Service{}
		err = cl.Get(context.Background(), client.ObjectKey{Name: "test-pcs-0", Namespace: "default"}, updatedSvc)
		require.NoError(t, err)
		assert.True(t, updatedSvc.Spec.PublishNotReadyAddresses)
	})
}

func TestSyncUsesSparseReplicaIndices(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs", Namespace: "default", UID: "pcs-uid"},
		Spec:       grovecorev1beta1.PodCliqueSetSpec{Replicas: 3},
	}
	ownerReference := metav1.OwnerReference{
		APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
		Kind:       "PodCliqueSet",
		Name:       pcs.Name,
		UID:        pcs.UID,
		Controller: ptr.To(true),
	}
	existingServices := []client.Object{
		serviceForReplica("test-pcs", "default", 0, ownerReference),
		serviceForReplica("test-pcs", "default", 1, ownerReference),
		serviceForReplica("test-pcs", "default", 4, ownerReference),
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existingServices...).Build()
	operator := New(cl, scheme)
	state := &pcssync.State{ExpectedReplicaIndices: []int{0, 2, 4}, ScaleInReplicaIndices: []int{1}}

	result, err := operator.Sync(context.Background(), logr.Discard(), pcs, state)

	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)
	serviceList := &corev1.ServiceList{}
	require.NoError(t, cl.List(context.Background(), serviceList, client.InNamespace(pcs.Namespace)))
	serviceNames := make([]string, 0, len(serviceList.Items))
	for _, service := range serviceList.Items {
		serviceNames = append(serviceNames, service.Name)
	}
	assert.ElementsMatch(t, []string{"test-pcs-0", "test-pcs-2", "test-pcs-4"}, serviceNames)
	observer := operator.(component.PCSReplicaResourceObserver)
	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{0, 1, 2, 4},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0, 2, 4}, pcsReplicaIndicesWithRemainingResources)
	assert.Equal(t, []int{0, 2, 4}, state.ExpectedReplicaIndices)
	assert.Equal(t, []int{1}, state.ScaleInReplicaIndices)
}

// TestDelete tests deleting services.
func TestDelete(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = grovecorev1beta1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)

	// Test deleting existing services
	t.Run("deletes existing services", func(t *testing.T) {
		svc1 := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs-0",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
					apicommon.LabelPartOfKey:    "test-pcs",
					apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService,
				},
			},
		}
		svc2 := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pcs-1",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
					apicommon.LabelPartOfKey:    "test-pcs",
					apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService,
				},
			},
		}

		cl := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(svc1, svc2).
			Build()
		operator := New(cl, scheme)

		pcsObjMeta := metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
		}

		err := operator.Delete(context.Background(), logr.Discard(), pcsObjMeta)

		require.NoError(t, err)

		// Verify services were deleted
		svcList := &corev1.ServiceList{}
		err = cl.List(context.Background(), svcList, client.InNamespace("default"))
		require.NoError(t, err)
		assert.Empty(t, svcList.Items)
	})

	// Test deleting non-existent services
	t.Run("handles non-existent services", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		operator := New(cl, scheme)

		pcsObjMeta := metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
		}

		err := operator.Delete(context.Background(), logr.Discard(), pcsObjMeta)

		// Should not error when services don't exist
		require.NoError(t, err)
	})
}

func serviceForReplica(pcsName, namespace string, replicaIndex int, ownerReference metav1.OwnerReference) *corev1.Service {
	serviceName := fmt.Sprintf("%s-%d", pcsName, replicaIndex)
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      serviceName,
			Namespace: namespace,
			Labels: map[string]string{
				apicommon.LabelManagedByKey:             apicommon.LabelManagedByValue,
				apicommon.LabelPartOfKey:                pcsName,
				apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodCliqueSetReplicaHeadlessService,
				apicommon.LabelPodCliqueSetReplicaIndex: fmt.Sprintf("%d", replicaIndex),
			},
			OwnerReferences: []metav1.OwnerReference{ownerReference},
		},
	}
}

// TestSyncDoesNotPatchServerDefaultedService checks that an unchanged headless Service, as the API
// server stores it with its defaulted spec fields, is not patched again on every sync, and that a
// change to a field Grove owns is still applied.
func TestSyncDoesNotPatchServerDefaultedService(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs", Namespace: "default", UID: "pcs-uid"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Replicas: 1,
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				HeadlessServiceConfig: &grovecorev1beta1.HeadlessServiceConfig{PublishNotReadyAddresses: true},
			},
		},
	}
	svcKey := client.ObjectKey{Namespace: "default", Name: "test-pcs-0"}
	stored := emptyService(svcKey)
	require.NoError(t, (&_resource{scheme: scheme}).buildResource(stored, pcs, 0))
	// Fields the API server fills in when it creates a headless ClusterIP Service.
	stored.Spec.Type = corev1.ServiceTypeClusterIP
	stored.Spec.SessionAffinity = corev1.ServiceAffinityNone
	stored.Spec.ClusterIPs = []string{corev1.ClusterIPNone}
	stored.Spec.IPFamilies = []corev1.IPFamily{corev1.IPv4Protocol}
	stored.Spec.IPFamilyPolicy = ptr.To(corev1.IPFamilyPolicySingleStack)
	stored.Spec.InternalTrafficPolicy = ptr.To(corev1.ServiceInternalTrafficPolicyCluster)

	patches := 0
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(stored).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			patches++
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	operator := New(cl, scheme)
	state := &pcssync.State{ExpectedReplicaIndices: []int{0}}

	for range 2 {
		_, err := operator.Sync(context.Background(), logr.Discard(), pcs, state)
		require.NoError(t, err)
	}
	assert.Zero(t, patches, "an unchanged headless Service must not be patched")

	pcs.Spec.Template.HeadlessServiceConfig.PublishNotReadyAddresses = false
	_, err := operator.Sync(context.Background(), logr.Discard(), pcs, state)
	require.NoError(t, err)
	assert.Equal(t, 1, patches)
	svc := &corev1.Service{}
	require.NoError(t, cl.Get(context.Background(), svcKey, svc))
	assert.False(t, svc.Spec.PublishNotReadyAddresses)
	assert.Equal(t, corev1.ClusterIPNone, svc.Spec.ClusterIP)
	assert.Equal(t, corev1.ServiceTypeClusterIP, svc.Spec.Type)
}
