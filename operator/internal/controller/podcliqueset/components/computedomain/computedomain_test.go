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

package computedomain

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/mnnvl"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testPCSName      = "test-pcs"
	testPCSNamespace = "test-ns"
)

// testScheme is a scheme that includes fakeComputeDomain types for testing.
// This is needed because the fake client requires the GVK to be registered.
var testScheme = func() *runtime.Scheme {
	s := runtime.NewScheme()
	// Add Grove scheme
	_ = grovecorev1beta1.AddToScheme(s)
	// Add core scheme
	_ = corev1.AddToScheme(s)
	// Register ComputeDomain types for unstructured List to work with fake client
	s.AddKnownTypeWithName(mnnvl.ComputeDomainGVK, &unstructured.Unstructured{})
	s.AddKnownTypeWithName(
		schema.GroupVersionKind{Group: mnnvl.ComputeDomainGVK.Group, Version: mnnvl.ComputeDomainGVK.Version, Kind: mnnvl.ComputeDomainGVK.Kind + "List"},
		&unstructured.UnstructuredList{},
	)
	return s
}()

// ================================
// Constructor Test
// ================================

func TestShouldRegister(t *testing.T) {
	testCases := []struct {
		name               string
		autoMNNVLEnabled   bool
		restMapper         meta.RESTMapper
		expectedRegistered bool
	}{
		{
			name:               "enabled without API discovery",
			autoMNNVLEnabled:   true,
			restMapper:         nil,
			expectedRegistered: true,
		},
		{
			name:               "disabled with API available",
			restMapper:         computeDomainRESTMapper(),
			expectedRegistered: true,
		},
		{
			name:               "disabled with API unavailable",
			restMapper:         meta.NewDefaultRESTMapper(nil),
			expectedRegistered: false,
		},
		{
			name:               "disabled with discovery error",
			restMapper:         meta.NewLazyRESTMapperLoader(func() (meta.RESTMapper, error) { return nil, errors.New("discovery failed") }),
			expectedRegistered: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			registered := ShouldRegister(tc.restMapper, tc.autoMNNVLEnabled, logr.Discard())

			assert.Equal(t, tc.expectedRegistered, registered)
		})
	}
}

func TestNew(t *testing.T) {
	cl := createTestClient()
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)
	assert.NotNil(t, operator)
	_, ok := operator.(component.PCSReplicaResourceObserver)
	assert.True(t, ok)
}

// ================================
// Helper Function Tests
// ================================

func Test_generateComputeDomainName(t *testing.T) {
	testCases := []struct {
		description  string
		pcsName      string
		replicaIndex int
		groupName    string
		expected     string
	}{
		{
			description:  "default group",
			pcsName:      "mypcs",
			replicaIndex: 0,
			groupName:    "default",
			expected:     "mypcs-0-default",
		},
		{
			description:  "named group with higher replica index",
			pcsName:      "training",
			replicaIndex: 5,
			groupName:    "encoders",
			expected:     "training-5-encoders",
		},
	}

	t.Parallel()
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			t.Parallel()
			result := generateComputeDomainName(tc.pcsName, tc.replicaIndex, tc.groupName)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestGetRequiredCDNames(t *testing.T) {
	testCases := []struct {
		description    string
		pcs            *grovecorev1beta1.PodCliqueSet
		expectedGroups map[string]struct{}
	}{
		{
			description: "mnnvl-group default, 2 replicas — default group",
			pcs:         createPCSWithMNNVLEnabled(2),
			expectedGroups: map[string]struct{}{
				"default": {},
			},
		},
		{
			description: "mnnvl-group on PCS, 2 replicas — named group",
			pcs: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createPCSWithGPU(2)
				pcs.Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "workers"}
				return pcs
			}(),
			expectedGroups: map[string]struct{}{
				"workers": {},
			},
		},
		{
			description: "clique-level groups — two distinct GPU groups",
			pcs: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createPCSWithGPU(1)
				pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, &grovecorev1beta1.PodCliqueTemplateSpec{
					Name:        "clique2",
					Annotations: map[string]string{mnnvl.AnnotationMNNVLGroup: "encoders"},
					Spec: grovecorev1beta1.PodCliqueSpec{
						PodSpec: corev1.PodSpec{
							Containers: []corev1.Container{{
								Name:  "encoder",
								Image: "alpine",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{constants.GPUResourceName: resource.MustParse("1")},
								},
							}},
						},
					},
				})
				pcs.Spec.Template.Cliques[0].Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "workers"}
				return pcs
			}(),
			expectedGroups: map[string]struct{}{
				"workers":  {},
				"encoders": {},
			},
		},
		{
			description: "PCSG config group propagates to clique",
			pcs: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createPCSWithGPU(1)
				pcs.Spec.Template.PodCliqueScalingGroupConfigs = []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{
						Name:        "sg1",
						CliqueNames: []string{"clique1"},
						Annotations: map[string]string{mnnvl.AnnotationMNNVLGroup: "training"},
					},
				}
				return pcs
			}(),
			expectedGroups: map[string]struct{}{
				"training": {},
			},
		},
		{
			description: "PCS default group + clique named group — both collected",
			pcs: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createPCSWithMNNVLEnabled(2)
				pcs.Spec.Template.Cliques[0].Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "workers"}
				pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, &grovecorev1beta1.PodCliqueTemplateSpec{
					Name: "clique2",
					Spec: grovecorev1beta1.PodCliqueSpec{
						PodSpec: corev1.PodSpec{
							Containers: []corev1.Container{{
								Name:  "gpu2",
								Image: "alpine",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{constants.GPUResourceName: resource.MustParse("1")},
								},
							}},
						},
					},
				})
				return pcs
			}(),
			expectedGroups: map[string]struct{}{
				"default": {},
				"workers": {},
			},
		},
		{
			description:    "no MNNVL annotations — empty list",
			pcs:            createPCSWithGPU(2),
			expectedGroups: nil,
		},
		{
			description:    "mnnvl-group none — empty list",
			pcs:            createPCSWithMNNVLDisabled(),
			expectedGroups: nil,
		},
		{
			description: "PCS mnnvl-group set but only CPU cliques — no orphaned CD",
			pcs: func() *grovecorev1beta1.PodCliqueSet {
				pcs := createPCSWithoutGPU()
				pcs.Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "default"}
				return pcs
			}(),
			expectedGroups: nil,
		},
	}

	t.Parallel()
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			t.Parallel()
			result := computeExpectedComputeDomains(tc.pcs, []int{1, 3})
			if tc.expectedGroups == nil {
				assert.Nil(t, result)
				return
			}
			actualGroups := make(map[string]struct{})
			for _, cd := range result {
				actualGroups[cd.groupName] = struct{}{}
			}
			assert.Equal(t, tc.expectedGroups, actualGroups)

			expectedCount := len(tc.expectedGroups) * 2
			assert.Len(t, result, expectedCount, "should have one CD per group per expected replica index")
			for _, cd := range result {
				assert.Contains(t, []int{1, 3}, cd.replicaIndex)
			}
		})
	}
}

func TestComputeComputeDomainChanges(t *testing.T) {
	testCases := []struct {
		description      string
		requiredCDs      []cdNameInfo
		existingCDFQNs   []string
		expectedToCreate []cdNameInfo
		expectedToDelete []string
	}{
		{
			description: "exact match — nothing to create or delete",
			requiredCDs: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 0, groupName: "default"},
				{pcsName: "pcs", replicaIndex: 1, groupName: "default"},
			},
			existingCDFQNs:   []string{"pcs-0-default", "pcs-1-default"},
			expectedToCreate: nil,
			expectedToDelete: nil,
		},
		{
			description: "scale out — create missing",
			requiredCDs: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 0, groupName: "default"},
				{pcsName: "pcs", replicaIndex: 1, groupName: "default"},
				{pcsName: "pcs", replicaIndex: 2, groupName: "default"},
			},
			existingCDFQNs: []string{"pcs-0-default"},
			expectedToCreate: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 1, groupName: "default"},
				{pcsName: "pcs", replicaIndex: 2, groupName: "default"},
			},
			expectedToDelete: nil,
		},
		{
			description: "scale in — delete excess",
			requiredCDs: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 0, groupName: "default"},
			},
			existingCDFQNs:   []string{"pcs-0-default", "pcs-1-default", "pcs-2-default"},
			expectedToCreate: nil,
			expectedToDelete: []string{"pcs-1-default", "pcs-2-default"},
		},
		{
			description: "group rename — delete old, create new",
			requiredCDs: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 0, groupName: "encoders"},
				{pcsName: "pcs", replicaIndex: 1, groupName: "encoders"},
			},
			existingCDFQNs: []string{"pcs-0-workers", "pcs-1-workers"},
			expectedToCreate: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 0, groupName: "encoders"},
				{pcsName: "pcs", replicaIndex: 1, groupName: "encoders"},
			},
			expectedToDelete: []string{"pcs-0-workers", "pcs-1-workers"},
		},
		{
			description: "all new — nothing existing",
			requiredCDs: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 0, groupName: "default"},
			},
			existingCDFQNs: nil,
			expectedToCreate: []cdNameInfo{
				{pcsName: "pcs", replicaIndex: 0, groupName: "default"},
			},
			expectedToDelete: nil,
		},
		{
			description:      "all excess — nothing required",
			requiredCDs:      nil,
			existingCDFQNs:   []string{"pcs-0-default", "pcs-1-default"},
			expectedToCreate: nil,
			expectedToDelete: []string{"pcs-0-default", "pcs-1-default"},
		},
	}

	t.Parallel()
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			t.Parallel()
			toCreate, toDelete := computeComputeDomainChanges(tc.requiredCDs, tc.existingCDFQNs)
			if tc.expectedToCreate == nil {
				assert.Empty(t, toCreate)
			} else {
				assert.Equal(t, tc.expectedToCreate, toCreate)
			}
			assert.ElementsMatch(t, tc.expectedToDelete, toDelete)
		})
	}
}

func TestGetSelectorLabels(t *testing.T) {
	pcsName := "test-pcs"
	labels := getSelectorLabels(pcsName)

	assert.Equal(t, apicommon.LabelManagedByValue, labels[apicommon.LabelManagedByKey])
	assert.Equal(t, pcsName, labels[apicommon.LabelPartOfKey])
	assert.Equal(t, labelComponentNameComputeDomain, labels[apicommon.LabelComponentKey])
}

func TestEmptyComputeDomain(t *testing.T) {
	objKey := client.ObjectKey{Name: "test-cd", Namespace: "test-ns"}
	cd := emptyComputeDomain(objKey)

	assert.NotNil(t, cd)
	assert.Equal(t, "test-cd", cd.GetName())
	assert.Equal(t, "test-ns", cd.GetNamespace())
	assert.Equal(t, mnnvl.ComputeDomainGVK, cd.GroupVersionKind())
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := createPCSWithMNNVLEnabled(5)
	testCases := []struct {
		name                                        string
		computeDomains                              []client.Object
		wantPCSReplicaIndicesWithRemainingResources []int
		wantErrorCode                               grovecorev1beta1.ErrorCode
	}{
		{
			name: "no ComputeDomains",
		},
		{
			name: "returns sorted requested indices without duplicates",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 4, "default"),
				computeDomainForPCSReplica(pcs, 1, "default"),
				computeDomainForPCSReplica(pcs, 1, "workers"),
				computeDomainForPCSReplica(pcs, 3, "default"),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1, 4},
		},
		{
			name: "terminating ComputeDomain remains present",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 1, "default",
					func(cd *unstructured.Unstructured) {
						cd.SetDeletionTimestamp(new(metav1.NewTime(time.Unix(1, 0))))
					}),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name: "missing replica label prevents confirmation",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 1, "default",
					func(cd *unstructured.Unstructured) {
						cdLabels := cd.GetLabels()
						delete(cdLabels, apicommon.LabelPodCliqueSetReplicaIndex)
						cd.SetLabels(cdLabels)
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "malformed replica label discards partial observation",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 0, "default"),
				computeDomainForPCSReplica(pcs, 3, "default",
					func(cd *unstructured.Unstructured) {
						cdLabels := cd.GetLabels()
						cdLabels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
						cd.SetLabels(cdLabels)
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "excludes previous PCS owner before validating labels",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 1, "default",
					func(cd *unstructured.Unstructured) {
						ownerReferences := cd.GetOwnerReferences()
						ownerReferences[0].UID = "previous-pcs-uid"
						cd.SetOwnerReferences(ownerReferences)

						cdLabels := cd.GetLabels()
						delete(cdLabels, apicommon.LabelPodCliqueSetReplicaIndex)
						cd.SetLabels(cdLabels)
					}),
			},
		},
		{
			name: "excludes non-controller owner reference",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 1, "default",
					func(cd *unstructured.Unstructured) {
						ownerReferences := cd.GetOwnerReferences()
						ownerReferences[0].Controller = new(false)
						cd.SetOwnerReferences(ownerReferences)
					}),
			},
		},
		{
			name: "excludes missing owner reference",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 1, "default",
					func(cd *unstructured.Unstructured) {
						cd.SetOwnerReferences(nil)
					}),
			},
		},
		{
			name: "excludes another namespace",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 1, "default",
					func(cd *unstructured.Unstructured) {
						cd.SetNamespace("other-namespace")
					}),
			},
		},
		{
			name: "excludes another component",
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 1, "default",
					func(cd *unstructured.Unstructured) {
						cdLabels := cd.GetLabels()
						cdLabels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodGang
						cd.SetLabels(cdLabels)
					}),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := fake.NewClientBuilder().
				WithScheme(testScheme).
				WithObjects(tc.computeDomains...).
				Build()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), false)
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsToObserve := pcs.DeepCopy()
			originalPCS := pcsToObserve.DeepCopy()
			pcsReplicaIndices := []int{4, 0, 1, 4}
			originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

			computeDomainListGVK := mnnvl.ComputeDomainGVK.GroupVersion().WithKind("ComputeDomainList")
			computeDomainsBeforeObservation := &unstructured.UnstructuredList{}
			computeDomainsBeforeObservation.SetGroupVersionKind(computeDomainListGVK)
			require.NoError(t, cl.List(t.Context(), computeDomainsBeforeObservation))

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsToObserve, pcsReplicaIndices,
			)

			computeDomainsAfterObservation := &unstructured.UnstructuredList{}
			computeDomainsAfterObservation.SetGroupVersionKind(computeDomainListGVK)
			require.NoError(t, cl.List(t.Context(), computeDomainsAfterObservation))
			assert.Equal(t, computeDomainsBeforeObservation, computeDomainsAfterObservation)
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

func TestReplicaIndicesWithRemainingResourcesWhenSyncSkips(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name        string
		pcs         *grovecorev1beta1.PodCliqueSet
		disableSync bool
	}{
		{
			name:        "automatic MNNVL sync is disabled",
			pcs:         createPCSWithMNNVLEnabled(1),
			disableSync: true,
		},
		{
			name: "PCS has no active MNNVL groups",
			pcs:  createPCSWithMNNVLDisabled(),
		},
		{
			name: "GPU requirements removed while MNNVL annotation remains",
			pcs: testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, "pcs-uid-123").
				WithAnnotations(map[string]string{mnnvl.AnnotationMNNVLGroup: "default"}).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("clique1").
					WithContainer(testutils.NewContainer("container1", "alpine")).Build()).Build(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cd := computeDomainForPCSReplica(tc.pcs, 0, "default")
			cdKey := client.ObjectKeyFromObject(cd)
			cl := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(cd).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
						return apierrors.NewServiceUnavailable("ComputeDomain list must not be called")
					},
				}).Build()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), tc.disableSync)
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			beforeSync := emptyComputeDomain(cdKey)
			require.NoError(t, cl.Get(t.Context(), cdKey, beforeSync))

			result, err := operator.Sync(
				t.Context(), logr.Discard(), tc.pcs,
				&pcssync.State{ScaleInReplicaIndices: []int{0}},
			)
			require.NoError(t, err)
			assert.Equal(t, pcssync.Result{}, result)

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), tc.pcs, []int{0},
			)
			require.NoError(t, err)
			assert.Empty(t, pcsReplicaIndicesWithRemainingResources)

			afterObservation := emptyComputeDomain(cdKey)
			require.NoError(t, cl.Get(t.Context(), cdKey, afterObservation))
			assert.Equal(t, beforeSync, afterObservation)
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

			pcs := createPCSWithMNNVLEnabled(1)
			operator := New(createClientThatFailsOnList(), testScheme, record.NewFakeRecorder(10), false)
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

func TestReplicaIndicesWithRemainingResourcesPropagatesListErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		listError error
	}{
		{
			name:      "API request failure",
			listError: apierrors.NewServiceUnavailable("ComputeDomain listing failed"),
		},
		{
			name: "missing ComputeDomain API",
			listError: &meta.NoKindMatchError{
				GroupKind: mnnvl.ComputeDomainGVK.GroupKind(),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := createPCSWithMNNVLEnabled(1)
			cl := fake.NewClientBuilder().
				WithScheme(testScheme).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
						return tc.listError
					},
				}).
				Build()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), false)
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{0},
			)

			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeListComputeDomains, observationError.Code)
			assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
			assert.Same(t, tc.listError, observationError.Cause)
			assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

// ================================
// Sync Tests
// ================================

func TestSyncSkipsWhenDisabled(t *testing.T) {
	operator := New(createClientThatFailsOnList(), testScheme, record.NewFakeRecorder(10), true)

	err := syncComputeDomains(t, operator, createPCSWithGPU(1))

	assert.NoError(t, err)
}

// TestSyncSkipsWhenMNNVLNotEnabled tests that Sync returns early when PCS doesn't have MNNVL enabled.
// We use a client that would fail on List - if Sync skips properly, it won't call List and won't error.
func TestSyncSkipsWhenMNNVLNotEnabled(t *testing.T) {
	testCases := []struct {
		description string
		pcs         *grovecorev1beta1.PodCliqueSet
	}{
		{
			description: "no annotation",
			pcs:         createPCSWithGPU(1),
		},
		{
			description: "mnnvl-group set to none",
			pcs:         createPCSWithMNNVLDisabled(),
		},
		{
			description: "no GPU and no annotation",
			pcs:         createPCSWithoutGPU(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			// Create a client that fails on List - proves we skipped before listing
			cl := createClientThatFailsOnList()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

			err := syncComputeDomains(t, operator, tc.pcs)

			// If Sync skipped properly, it didn't call List, so no error
			assert.NoError(t, err)
		})
	}
}

// TestSyncCreatesComputeDomains tests that Sync creates ComputeDomains for each replica.
func TestSyncCreatesComputeDomains(t *testing.T) {
	testCases := []struct {
		description     string
		replicas        int32
		expectedCDNames []string
	}{
		{
			description:     "single replica",
			replicas:        1,
			expectedCDNames: []string{"test-pcs-0-default"},
		},
		{
			description:     "multiple replicas",
			replicas:        3,
			expectedCDNames: []string{"test-pcs-0-default", "test-pcs-1-default", "test-pcs-2-default"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := createPCSWithMNNVLEnabled(tc.replicas)
			cl := createTestClient()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

			err := syncComputeDomains(t, operator, pcs)

			require.NoError(t, err)

			// Verify CDs were created
			for _, cdName := range tc.expectedCDNames {
				cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
				err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
				assert.NoError(t, err, "CD %s should exist", cdName)

				// Verify CD has correct labels
				assert.Equal(t, apicommon.LabelManagedByValue, cd.GetLabels()[apicommon.LabelManagedByKey])
				assert.Equal(t, testPCSName, cd.GetLabels()[apicommon.LabelPartOfKey])
				assert.Equal(t, labelComponentNameComputeDomain, cd.GetLabels()[apicommon.LabelComponentKey])
				assert.Equal(t, "default", cd.GetLabels()[mnnvl.LabelMNNVLGroup], "default group CD should have mnnvl-group label")

				// Verify CD has finalizer
				assert.Contains(t, cd.GetFinalizers(), mnnvl.FinalizerComputeDomain)

				// Verify CD has RCT reference in spec
				rctName, found, err := unstructured.NestedString(cd.Object, "spec", "channel", "resourceClaimTemplate", "name")
				assert.NoError(t, err)
				assert.True(t, found, "RCT reference should be set")
				assert.Equal(t, cdName, rctName, "RCT name should match CD name")

				// Verify numNodes is set to 0 (elastic mode)
				numNodes, found, err := unstructured.NestedInt64(cd.Object, "spec", "numNodes")
				assert.NoError(t, err)
				assert.True(t, found, "numNodes should be set")
				assert.Equal(t, int64(0), numNodes, "numNodes should be 0 for elastic mode")
			}
		})
	}
}

func TestSyncWrapsComputeDomainCreationErrorsOnce(t *testing.T) {
	t.Parallel()

	pcs := createPCSWithMNNVLEnabled(2)
	withoutComponentLabel := func(cd *unstructured.Unstructured) {
		cdLabels := cd.GetLabels()
		delete(cdLabels, apicommon.LabelComponentKey)
		cd.SetLabels(cdLabels)
	}
	testCases := []struct {
		name           string
		failedMethod   testutils.ClientMethod
		computeDomains []client.Object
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
			name:         "patch failures",
			failedMethod: testutils.ClientMethodPatch,
			computeDomains: []client.Object{
				computeDomainForPCSReplica(pcs, 0, "default", withoutComponentLabel),
				computeDomainForPCSReplica(pcs, 1, "default", withoutComponentLabel),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			firstTaskError := apierrors.NewServiceUnavailable("first ComputeDomain operation failed")
			secondTaskError := apierrors.NewServiceUnavailable("second ComputeDomain operation failed")
			cl := testutils.NewTestClientBuilder().
				WithScheme(testScheme).
				WithObjects(tc.computeDomains...).
				RecordErrorForObjects(
					tc.failedMethod, firstTaskError,
					client.ObjectKey{
						Name:      generateComputeDomainName(pcs.Name, 0, "default"),
						Namespace: pcs.Namespace,
					},
				).
				RecordErrorForObjects(
					tc.failedMethod, secondTaskError,
					client.ObjectKey{
						Name:      generateComputeDomainName(pcs.Name, 1, "default"),
						Namespace: pcs.Namespace,
					},
				).
				Build()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

			result, err := operator.Sync(
				t.Context(), logr.Discard(), pcs,
				&pcssync.State{ExpectedReplicaIndices: []int{0, 1}},
			)

			var syncError *groveerr.GroveError
			require.ErrorAs(t, err, &syncError)
			assert.Equal(t, errCodeCreateOrPatchComputeDomain, syncError.Code)
			assert.Equal(t, component.OperationSync, syncError.Operation)
			assert.ErrorIs(t, syncError.Cause, firstTaskError)
			assert.ErrorIs(t, syncError.Cause, secondTaskError)
			assert.Equal(t, pcssync.Result{}, result)

			var nestedGroveError *groveerr.GroveError
			assert.False(t, errors.As(syncError.Cause, &nestedGroveError),
				"task errors must not contain nested GroveErrors")
		})
	}
}

func TestSyncUsesSparseExpectedReplicaIndices(t *testing.T) {
	pcs := createPCSWithMNNVLEnabled(2)
	existingCDs := []*unstructured.Unstructured{
		createTestCD("test-pcs-0-default", testPCSNamespace, testPCSName, 0),
		createTestCD("test-pcs-2-default", testPCSNamespace, testPCSName, 2),
	}
	cl := createTestClientWithCDs(existingCDs)
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)
	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	result, err := operator.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
		ExpectedReplicaIndices: []int{0, 3},
	})
	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)

	for _, cdName := range []string{"test-pcs-0-default", "test-pcs-3-default"} {
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(cd), cd))
	}
	deletedCD := emptyComputeDomain(client.ObjectKey{Name: "test-pcs-2-default", Namespace: testPCSNamespace})
	err = cl.Get(t.Context(), client.ObjectKeyFromObject(deletedCD), deletedCD)
	assert.True(t, apierrors.IsNotFound(err), "expected excess ComputeDomain to be absent, got %v", err)

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{3, 2, 0},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0, 3}, pcsReplicaIndicesWithRemainingResources)
}

// TestSyncScaleIn tests that Sync deletes excess ComputeDomains when scaling down.
func TestSyncScaleIn(t *testing.T) {
	// Setup: 4 existing CDs, scale down to 2 replicas
	pcs := createPCSWithMNNVLEnabled(2)
	existingCDs := createTestCDs("default", 4)
	cl := createTestClientWithCDs(existingCDs)
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

	result, err := operator.Sync(context.Background(), logr.Discard(), pcs, &pcssync.State{
		ExpectedReplicaIndices: []int{0, 1},
		ScaleInReplicaIndices:  []int{2, 3},
	})

	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)

	// Verify CDs 0 and 1 still exist
	for i := 0; i < 2; i++ {
		cdName := testPCSName + "-" + strconv.Itoa(i) + "-default"
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
		assert.NoError(t, err, "CD %s should still exist", cdName)
	}

	// Verify CDs 2 and 3 were deleted.
	for i := 2; i < 4; i++ {
		cdName := testPCSName + "-" + strconv.Itoa(i) + "-default"
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
		assert.True(t, apierrors.IsNotFound(err), "CD %s should be deleted", cdName)
	}

	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{3, 1, 2, 0},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0, 1}, pcsReplicaIndicesWithRemainingResources)
}

func TestSyncKeepsTerminatingComputeDomainsPendingUntilAbsent(t *testing.T) {
	t.Parallel()

	const holdFinalizer = "test.grove.io/hold"

	pcs := createPCSWithMNNVLEnabled(2)
	retainedCD := computeDomainForPCSReplica(pcs, 0, "default")
	sourceCD := computeDomainForPCSReplica(pcs, 1, "default",
		func(cd *unstructured.Unstructured) {
			cd.SetFinalizers(append(cd.GetFinalizers(), holdFinalizer))
		})
	retainedCDKey := client.ObjectKeyFromObject(retainedCD)
	sourceCDKey := client.ObjectKeyFromObject(sourceCD)
	cl := fake.NewClientBuilder().
		WithScheme(testScheme).
		WithObjects(retainedCD, sourceCD).
		Build()
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)
	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	retainedCDBeforeSync := emptyComputeDomain(retainedCDKey)
	require.NoError(t, cl.Get(t.Context(), retainedCDKey, retainedCDBeforeSync))
	state := &pcssync.State{
		ExpectedReplicaIndices: []int{0},
		ScaleInReplicaIndices:  []int{1},
	}

	result, err := operator.Sync(t.Context(), logr.Discard(), pcs, state)
	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)

	terminatingCD := emptyComputeDomain(sourceCDKey)
	require.NoError(t, cl.Get(t.Context(), sourceCDKey, terminatingCD))
	require.NotNil(t, terminatingCD.GetDeletionTimestamp())
	assert.Equal(t, []string{holdFinalizer}, terminatingCD.GetFinalizers())

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{1, 0},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0, 1}, pcsReplicaIndicesWithRemainingResources)

	result, err = operator.Sync(t.Context(), logr.Discard(), pcs, state)
	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)

	terminatingCD = emptyComputeDomain(sourceCDKey)
	require.NoError(t, cl.Get(t.Context(), sourceCDKey, terminatingCD))
	assert.Equal(t, []string{holdFinalizer}, terminatingCD.GetFinalizers())
	terminatingCD.SetFinalizers(nil)
	require.NoError(t, cl.Update(t.Context(), terminatingCD))

	err = cl.Get(t.Context(), sourceCDKey, emptyComputeDomain(sourceCDKey))
	require.True(t, apierrors.IsNotFound(err), "expected source ComputeDomain to be absent, got %v", err)

	pcsReplicaIndicesWithRemainingResources, err = observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{1, 0},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0}, pcsReplicaIndicesWithRemainingResources)

	retainedCDAfterCleanup := emptyComputeDomain(retainedCDKey)
	require.NoError(t, cl.Get(t.Context(), retainedCDKey, retainedCDAfterCleanup))
	assert.Equal(t, retainedCDBeforeSync, retainedCDAfterCleanup)
	assert.Equal(t, []int{0}, state.ExpectedReplicaIndices)
	assert.Equal(t, []int{1}, state.ScaleInReplicaIndices)
}

// TestSyncScaleOut tests that Sync creates new ComputeDomains when scaling up.
func TestSyncScaleOut(t *testing.T) {
	// Setup: 2 existing CDs, scale up to 4 replicas
	pcs := createPCSWithMNNVLEnabled(4)
	existingCDs := createTestCDs("default", 2)
	cl := createTestClientWithCDs(existingCDs)
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

	err := syncComputeDomains(t, operator, pcs)

	require.NoError(t, err)

	// Verify all 4 CDs exist
	for i := 0; i < 4; i++ {
		cdName := testPCSName + "-" + strconv.Itoa(i) + "-default"
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
		assert.NoError(t, err, "CD %s should exist", cdName)
	}
}

// TestSyncIdempotent tests that Sync is idempotent - running twice with same state doesn't change anything.
func TestSyncIdempotent(t *testing.T) {
	pcs := createPCSWithMNNVLEnabled(3)
	cl := createTestClient()
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

	// First sync
	err := syncComputeDomains(t, operator, pcs)
	require.NoError(t, err)

	// Second sync - should be idempotent
	err = syncComputeDomains(t, operator, pcs)
	require.NoError(t, err)

	// Verify exactly 3 CDs exist
	for i := 0; i < 3; i++ {
		cdName := testPCSName + "-" + strconv.Itoa(i) + "-default"
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
		assert.NoError(t, err, "CD %s should exist", cdName)
	}
}

// TestSyncWithGroupAnnotation tests that Sync creates group-named CDs.
func TestSyncWithGroupAnnotation(t *testing.T) {
	pcs := createPCSWithGPU(2)
	pcs.Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "workers"}

	cl := createTestClient()
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

	err := syncComputeDomains(t, operator, pcs)
	require.NoError(t, err)

	expectedNames := []string{"test-pcs-0-workers", "test-pcs-1-workers"}
	for _, cdName := range expectedNames {
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
		assert.NoError(t, err, "CD %s should exist", cdName)

		assert.Equal(t, "workers", cd.GetLabels()[mnnvl.LabelMNNVLGroup], "CD should have mnnvl-group label")

		rctName, found, err := unstructured.NestedString(cd.Object, "spec", "channel", "resourceClaimTemplate", "name")
		assert.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, cdName, rctName, "RCT name should match CD name")
	}
}

// TestSyncMultipleGroups tests that Sync creates CDs for multiple distinct MNNVL groups.
func TestSyncMultipleGroups(t *testing.T) {
	pcs := createPCSWithGPU(2)
	pcs.Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "default"}
	pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, &grovecorev1beta1.PodCliqueTemplateSpec{
		Name:        "clique2",
		Annotations: map[string]string{mnnvl.AnnotationMNNVLGroup: "workers"},
		Spec: grovecorev1beta1.PodCliqueSpec{
			PodSpec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:  "gpu2",
					Image: "alpine",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{constants.GPUResourceName: resource.MustParse("1")},
					},
				}},
			},
		},
	})

	cl := createTestClient()
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

	err := syncComputeDomains(t, operator, pcs)
	require.NoError(t, err)

	for _, group := range []string{"default", "workers"} {
		for i := 0; i < 2; i++ {
			cdName := testPCSName + "-" + strconv.Itoa(i) + "-" + group
			cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
			err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
			assert.NoError(t, err, "CD %s should exist", cdName)
			assert.Equal(t, group, cd.GetLabels()[mnnvl.LabelMNNVLGroup], "CD should have correct mnnvl-group label")
		}
	}
}

// TestSyncMultipleGroupsScaleDown tests that Sync removes excess CDs for multiple groups.
func TestSyncMultipleGroupsScaleDown(t *testing.T) {
	pcs := createPCSWithGPU(1)
	pcs.Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "default"}
	pcs.Spec.Template.Cliques = append(pcs.Spec.Template.Cliques, &grovecorev1beta1.PodCliqueTemplateSpec{
		Name:        "clique2",
		Annotations: map[string]string{mnnvl.AnnotationMNNVLGroup: "workers"},
		Spec: grovecorev1beta1.PodCliqueSpec{
			PodSpec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:  "gpu2",
					Image: "alpine",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{constants.GPUResourceName: resource.MustParse("1")},
					},
				}},
			},
		},
	})

	defaultCDs := createTestCDs("default", 3)
	workerCDs := createTestCDs("workers", 3)
	allCDs := append(defaultCDs, workerCDs...)
	cl := createTestClientWithCDs(allCDs)
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

	err := syncComputeDomains(t, operator, pcs)
	require.NoError(t, err)

	for _, group := range []string{"default", "workers"} {
		// Replica 0 should still exist
		cdName := testPCSName + "-0-" + group
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
		assert.NoError(t, err, "CD %s should still exist", cdName)

		// Replicas 1 and 2 should be deleted
		for i := 1; i < 3; i++ {
			cdName := testPCSName + "-" + strconv.Itoa(i) + "-" + group
			cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
			err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
			assert.True(t, apierrors.IsNotFound(err), "CD %s should be deleted", cdName)
		}
	}
}

// ================================
// Delete Tests
// ================================

func TestComputeDomainOperationsReportListErrors(t *testing.T) {
	t.Parallel()

	listError := apierrors.NewServiceUnavailable("ComputeDomain listing failed")
	testCases := []struct {
		name               string
		operation          string
		listError          error
		wantErrorOperation string
	}{
		{
			name:               "resource-name discovery failure",
			operation:          component.OperationGetExistingResourceNames,
			listError:          listError,
			wantErrorOperation: component.OperationGetExistingResourceNames,
		},
		{
			name:               "Sync listing failure",
			operation:          component.OperationSync,
			listError:          listError,
			wantErrorOperation: component.OperationSync,
		},
		{
			name:      "Sync does not treat missing API as empty inventory",
			operation: component.OperationSync,
			listError: &meta.NoKindMatchError{
				GroupKind: mnnvl.ComputeDomainGVK.GroupKind(),
			},
			wantErrorOperation: component.OperationSync,
		},
		{
			name:               "Delete propagates discovery failure",
			operation:          component.OperationDelete,
			listError:          listError,
			wantErrorOperation: component.OperationGetExistingResourceNames,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := createPCSWithMNNVLEnabled(1)
			cl := fake.NewClientBuilder().
				WithScheme(testScheme).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
						return tc.listError
					},
				}).
				Build()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

			var err error
			switch tc.operation {
			case component.OperationGetExistingResourceNames:
				var names []string
				names, err = operator.GetExistingResourceNames(t.Context(), logr.Discard(), pcs.ObjectMeta)
				assert.Nil(t, names)
			case component.OperationSync:
				var result pcssync.Result
				result, err = operator.Sync(
					t.Context(), logr.Discard(), pcs,
					&pcssync.State{ExpectedReplicaIndices: []int{0}},
				)
				assert.Equal(t, pcssync.Result{}, result)
			case component.OperationDelete:
				err = operator.Delete(t.Context(), logr.Discard(), pcs.ObjectMeta)
			}

			var operationError *groveerr.GroveError
			require.ErrorAs(t, err, &operationError)
			assert.Equal(t, errCodeListComputeDomains, operationError.Code)
			assert.Equal(t, tc.wantErrorOperation, operationError.Operation)
			assert.Same(t, tc.listError, operationError.Cause)
		})
	}
}

func TestGetExistingResourceNamesTreatsMissingComputeDomainAPIAsEmpty(t *testing.T) {
	cl := fake.NewClientBuilder().
		WithScheme(testScheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
				return &meta.NoKindMatchError{GroupKind: mnnvl.ComputeDomainGVK.GroupKind()}
			},
		}).
		Build()
	operator := New(cl, testScheme, record.NewFakeRecorder(10), true)

	names, err := operator.GetExistingResourceNames(context.Background(), logr.Discard(), metav1.ObjectMeta{
		Name:      testPCSName,
		Namespace: testPCSNamespace,
		UID:       "pcs-uid",
	})

	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestComputeDomainDeletionWrapsTaskErrorsOnce(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		operation    string
		failedMethod testutils.ClientMethod
	}{
		{
			name:         "Sync get failures",
			operation:    component.OperationSync,
			failedMethod: testutils.ClientMethodGet,
		},
		{
			name:         "Sync finalizer update failures",
			operation:    component.OperationSync,
			failedMethod: testutils.ClientMethodUpdate,
		},
		{
			name:         "Sync delete failures",
			operation:    component.OperationSync,
			failedMethod: testutils.ClientMethodDelete,
		},
		{
			name:         "Delete get failures",
			operation:    component.OperationDelete,
			failedMethod: testutils.ClientMethodGet,
		},
		{
			name:         "Delete finalizer update failures",
			operation:    component.OperationDelete,
			failedMethod: testutils.ClientMethodUpdate,
		},
		{
			name:         "Delete delete failures",
			operation:    component.OperationDelete,
			failedMethod: testutils.ClientMethodDelete,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := createPCSWithMNNVLEnabled(0)
			firstCD := computeDomainForPCSReplica(pcs, 0, "default")
			secondCD := computeDomainForPCSReplica(pcs, 1, "default")
			firstTaskError := apierrors.NewServiceUnavailable("first ComputeDomain deletion failed")
			secondTaskError := apierrors.NewServiceUnavailable("second ComputeDomain deletion failed")
			cl := testutils.NewTestClientBuilder().
				WithScheme(testScheme).
				WithObjects(firstCD, secondCD).
				RecordErrorForObjects(
					tc.failedMethod, firstTaskError,
					client.ObjectKeyFromObject(firstCD),
				).
				RecordErrorForObjects(
					tc.failedMethod, secondTaskError,
					client.ObjectKeyFromObject(secondCD),
				).
				Build()
			operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

			var err error
			switch tc.operation {
			case component.OperationSync:
				var result pcssync.Result
				result, err = operator.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{})
				assert.Equal(t, pcssync.Result{}, result)
			case component.OperationDelete:
				err = operator.Delete(t.Context(), logr.Discard(), pcs.ObjectMeta)
			}

			var deletionError *groveerr.GroveError
			require.ErrorAs(t, err, &deletionError)
			assert.Equal(t, errCodeDeleteComputeDomains, deletionError.Code)
			assert.Equal(t, tc.operation, deletionError.Operation)
			assert.ErrorIs(t, deletionError.Cause, firstTaskError)
			assert.ErrorIs(t, deletionError.Cause, secondTaskError)

			var nestedGroveError *groveerr.GroveError
			assert.False(t, errors.As(deletionError.Cause, &nestedGroveError),
				"task errors must not contain nested GroveErrors")
		})
	}
}

// TestDeleteRemovesAllComputeDomains tests that Delete removes all ComputeDomains when MNNVL is enabled.
func TestDeleteRemovesAllComputeDomains(t *testing.T) {
	// Create PCS with MNNVL enabled
	pcs := createPCSWithMNNVLEnabled(3)
	existingCDs := createTestCDs("default", 3)

	// Create client with both PCS and CDs
	builder := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(pcs)
	for _, cd := range existingCDs {
		builder.WithObjects(cd)
	}
	cl := builder.Build()
	operator := New(cl, testScheme, record.NewFakeRecorder(10), false)

	pcsObjMeta := metav1.ObjectMeta{
		Name:      testPCSName,
		Namespace: testPCSNamespace,
		UID:       pcs.UID,
	}

	err := operator.Delete(context.Background(), logr.Discard(), pcsObjMeta)

	require.NoError(t, err)

	// Verify all CDs were deleted
	for i := 0; i < 3; i++ {
		cdName := testPCSName + "-" + strconv.Itoa(i) + "-default"
		cd := emptyComputeDomain(client.ObjectKey{Name: cdName, Namespace: testPCSNamespace})
		err := cl.Get(context.Background(), client.ObjectKeyFromObject(cd), cd)
		assert.True(t, apierrors.IsNotFound(err), "CD %s should be deleted", cdName)
	}
}

// ================================
// Test Helpers
// ================================

func syncComputeDomains(
	t *testing.T,
	operator component.Operator[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result],
	pcs *grovecorev1beta1.PodCliqueSet,
) error {
	t.Helper()
	expectedPCSReplicaIndices := make([]int, pcs.Spec.Replicas)
	for pcsReplicaIndex := range int(pcs.Spec.Replicas) {
		expectedPCSReplicaIndices[pcsReplicaIndex] = pcsReplicaIndex
	}
	result, err := operator.Sync(t.Context(), logr.Discard(), pcs, &pcssync.State{
		ExpectedReplicaIndices: expectedPCSReplicaIndices,
	})
	assert.Equal(t, pcssync.Result{}, result)
	return err
}

func computeDomainForPCSReplica(
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndex int,
	groupName string,
	options ...func(*unstructured.Unstructured),
) *unstructured.Unstructured {
	cd := createTestCD(
		generateComputeDomainName(pcs.Name, pcsReplicaIndex, groupName),
		pcs.Namespace, pcs.Name, pcsReplicaIndex,
	)
	cd.SetOwnerReferences([]metav1.OwnerReference{
		*metav1.NewControllerRef(pcs, grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueSet")),
	})
	for _, option := range options {
		option(cd)
	}
	return cd
}

// createPCSWithResources creates a PCS with specified container resources
func createPCSWithResources(requests, limits corev1.ResourceList) *grovecorev1beta1.PodCliqueSet {
	return &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      testPCSName,
			Namespace: testPCSNamespace,
			UID:       "pcs-uid-123",
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Replicas: 1,
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{
						Name: "clique1",
						Spec: grovecorev1beta1.PodCliqueSpec{
							PodSpec: corev1.PodSpec{
								Containers: []corev1.Container{
									{
										Name:  "container1",
										Image: "alpine",
										Resources: corev1.ResourceRequirements{
											Requests: requests,
											Limits:   limits,
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

// createPCSWithMNNVLEnabled creates a PCS with MNNVL enabled via mnnvl-group annotation
func createPCSWithMNNVLEnabled(replicas int32) *grovecorev1beta1.PodCliqueSet {
	pcs := createPCSWithGPU(replicas)
	pcs.Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: "default"}
	return pcs
}

// createPCSWithMNNVLDisabled creates a PCS with MNNVL explicitly opted out via mnnvl-group=none
func createPCSWithMNNVLDisabled() *grovecorev1beta1.PodCliqueSet {
	pcs := createPCSWithGPU(1)
	pcs.Annotations = map[string]string{mnnvl.AnnotationMNNVLGroup: mnnvl.AnnotationMNNVLGroupOptOut}
	return pcs
}

// createPCSWithoutGPU creates a PCS without GPU requirements
func createPCSWithoutGPU() *grovecorev1beta1.PodCliqueSet {
	return createPCSWithResources(nil, nil)
}

// createPCSWithGPU creates a PCS with GPU requirements and specified replicas
func createPCSWithGPU(replicas int32) *grovecorev1beta1.PodCliqueSet {
	pcs := createPCSWithResources(
		corev1.ResourceList{constants.GPUResourceName: resource.MustParse("1")},
		nil,
	)
	pcs.Spec.Replicas = replicas
	return pcs
}

// createTestClient creates a test client with testScheme that supports ComputeDomain operations.
func createTestClient() client.Client {
	return fake.NewClientBuilder().WithScheme(testScheme).Build()
}

func computeDomainRESTMapper() meta.RESTMapper {
	restMapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{mnnvl.ComputeDomainGVK.GroupVersion()})
	restMapper.Add(mnnvl.ComputeDomainGVK, meta.RESTScopeNamespace)
	return restMapper
}

// createTestClientWithCDs creates a test client pre-populated with ComputeDomains.
func createTestClientWithCDs(cds []*unstructured.Unstructured) client.Client {
	builder := fake.NewClientBuilder().WithScheme(testScheme)
	for _, cd := range cds {
		builder.WithObjects(cd)
	}
	return builder.Build()
}

// createClientThatFailsOnList creates a client that returns an error on List operations.
// This is used to verify that Sync skips before calling List.
func createClientThatFailsOnList() client.Client {
	return testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: testPCSNamespace},
			mnnvl.ComputeDomainGVK,
			getSelectorLabels(testPCSName),
			apierrors.NewInternalError(errors.New("list should not be called")),
		).
		Build()
}

// createTestCDs creates a slice of test ComputeDomains with proper labels and finalizers.
func createTestCDs(groupName string, count int) []*unstructured.Unstructured {
	cds := make([]*unstructured.Unstructured, count)
	for i := 0; i < count; i++ {
		cdName := testPCSName + "-" + strconv.Itoa(i) + "-" + groupName
		cd := createTestCD(cdName, testPCSNamespace, testPCSName, i)
		cds[i] = cd
	}
	return cds
}

// createTestCD creates a single test ComputeDomain with proper labels, finalizer, and owner reference.
func createTestCD(name, namespace, pcsName string, replicaIndex int) *unstructured.Unstructured {
	cd := &unstructured.Unstructured{}
	cd.SetGroupVersionKind(mnnvl.ComputeDomainGVK)
	cd.SetName(name)
	cd.SetNamespace(namespace)

	// Set labels matching what the operator creates
	cd.SetLabels(map[string]string{
		apicommon.LabelManagedByKey:             apicommon.LabelManagedByValue,
		apicommon.LabelPartOfKey:                pcsName,
		apicommon.LabelAppNameKey:               name,
		apicommon.LabelComponentKey:             labelComponentNameComputeDomain,
		apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(replicaIndex),
	})

	// Set finalizer
	cd.SetFinalizers([]string{mnnvl.FinalizerComputeDomain})

	// Set owner reference - required for FilterMapOwnedResourceNames to find the CD
	cd.SetOwnerReferences([]metav1.OwnerReference{
		{
			APIVersion: "grove.io/v1alpha1",
			Kind:       "PodCliqueSet",
			Name:       pcsName,
			UID:        "pcs-uid-123",
			Controller: boolPtr(true),
		},
	})

	// Set spec with RCT reference (using correct nested structure)
	_ = unstructured.SetNestedField(cd.Object, name, "spec", "channel", "resourceClaimTemplate", "name")
	_ = unstructured.SetNestedField(cd.Object, int64(0), "spec", "numNodes")

	return cd
}

// boolPtr returns a pointer to a bool value.
func boolPtr(b bool) *bool {
	return &b
}
