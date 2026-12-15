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

package podcliquescalinggroup

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apicommonconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/mnnvl"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testPCSGenerationHash = "generation-hash"

// TestNew tests creating a new PodCliqueScalingGroup operator
func TestBuildResourcePreservesUnreconciledPriorGeneration(t *testing.T) {
	t.Parallel()
	template := testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(4).WithMinAvailable(1).WithPodSpec(corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "old"}}}).Build()
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").WithReplicas(3).WithPodCliqueSetGenerationHash(new("S0")).WithPodCliqueTemplateSpec(template).Build()
	cfg := grovecorev1beta1.PodCliqueScalingGroupConfig{Name: "sg", Replicas: new(int32(4)), MinAvailable: new(int32(1)), CliqueNames: []string{"worker"}}
	child := &grovecorev1beta1.PodCliqueScalingGroup{ObjectMeta: metav1.ObjectMeta{Name: "pcs-1-sg", Namespace: "default"}}
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	r := _resource{scheme: scheme}
	build := func(c *grovecorev1beta1.PodCliqueScalingGroup, index int, exists bool) {
		require.NoError(t, r.buildResource(c, pcs, index, cfg, exists))
	}

	build(child, 1, false)
	assert.Equal(t, "S0", child.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	require.Nil(t, child.Status.CurrentPodCliqueSetGenerationHash)
	sourceS0 := child.DeepCopy()
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true), CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 0}}}}
	pcs.Status.CurrentGenerationHash = new("S1")
	pcs.Spec.Template.Cliques[0].Spec.MinAvailable = new(int32(2))
	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "new"
	cfg.MinAvailable = new(int32(2))
	cfg.CliqueNames = []string{"new-worker"}
	build(child, 1, true)
	assert.Equal(t, sourceS0.Spec, child.Spec, "S0 creation must not become S1 after its first status write failed")
	assert.Equal(t, "S0", child.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	require.Nil(t, child.Status.CurrentPodCliqueSetGenerationHash)
	fresh := &grovecorev1beta1.PodCliqueScalingGroup{ObjectMeta: metav1.ObjectMeta{Name: "pcs-2-sg", Namespace: "default"}}
	build(fresh, 2, false)
	assert.Equal(t, "S1", fresh.Labels[apicommon.LabelPodCliqueSetGenerationHash], "same scheduling update and scale-out applies S1 on creation")
	assert.Equal(t, int32(2), *fresh.Spec.MinAvailable)
	require.Nil(t, fresh.Status.CurrentPodCliqueSetGenerationHash)
	sourceS1 := fresh.DeepCopy()
	pcs.Status.CurrentGenerationHash = new("S2")
	build(fresh, 2, true)
	assert.Equal(t, sourceS1.Spec, fresh.Spec, "supersession must preserve an unselected S1-born child")
	assert.Equal(t, "S1", fresh.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	build(child, 1, true)
	assert.Equal(t, sourceS0.Spec, child.Spec)
	assert.Equal(t, "S0", child.Labels[apicommon.LabelPodCliqueSetGenerationHash])
}

// TestBuildResourceGenerationAndRevision verifies child revision selection follows the PCS update mode.
func TestBuildResourceGenerationAndRevision(t *testing.T) {
	cases := []struct {
		name          string
		exists        bool
		index         int
		marker        string
		statusHash    *string
		coherent      bool
		noUpdate      bool
		ended         bool
		canceled      bool
		wantPreserved bool
		wantMarker    string
	}{
		{name: "fresh scale-out during scheduling update", index: 1, wantMarker: "S1"},
		{name: "active replacement applies S1", exists: true, marker: "S0", statusHash: new("S0"), wantMarker: "S1"},
		{name: "pending replica retains S0", exists: true, index: 1, marker: "S0", statusHash: new("S0"), wantPreserved: true, wantMarker: "S0"},
		{name: "S0 status write never succeeded", exists: true, index: 1, marker: "S0", wantPreserved: true, wantMarker: "S0"},
		{name: "legacy marker migrates from recorded S0", exists: true, index: 1, statusHash: new("S0"), wantPreserved: true, wantMarker: "S0"},
		{name: "legacy resource with unknown generation remains unknown", exists: true, index: 1, wantPreserved: true},
		{name: "marker wins over stale reconciled status", exists: true, index: 1, marker: "S0", statusHash: new("older"), wantPreserved: true, wantMarker: "S0"},
		{name: "existing S1 scale-out remains S1 before status", exists: true, index: 1, marker: "S1", wantPreserved: true, wantMarker: "S1"},
		{name: "selected resource supersedes old marker", exists: true, marker: "older", wantMarker: "S1"},
		{name: "coherent pending replica stays on S0", exists: true, index: 1, marker: "S0", coherent: true, wantPreserved: true, wantMarker: "S0"},
		{name: "coherent selected replica applies S1", exists: true, marker: "S0", coherent: true, wantMarker: "S1"},
		{name: "coherent fresh scale-out applies S1", index: 1, coherent: true, wantMarker: "S1"},
		{name: "steady state applies current template", exists: true, index: 1, marker: "S0", noUpdate: true, wantMarker: "S1"},
		{name: "completed replacement is no longer active", exists: true, marker: "S0", ended: true, wantPreserved: true, wantMarker: "S0"},
		{name: "canceled replacement does not apply S1", exists: true, marker: "S0", canceled: true, wantPreserved: true, wantMarker: "S0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			strategy := grovecorev1beta1.RollingRecreateStrategy
			if tc.coherent {
				strategy = grovecorev1beta1.CoherentStrategy
			}
			selection := grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{ReplicaIndex: 0}
			if !tc.coherent {
				selection.Replacement = &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 0}
			}
			if tc.ended {
				selection.UpdateEndedAt = new(metav1.Now())
			}
			if tc.canceled {
				selection.Replacement.CanceledAt = new(metav1.Now())
			}
			progress := &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(!tc.coherent), CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{selection}}
			if tc.noUpdate {
				progress = nil
			}
			template := testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(4).WithMinAvailable(2).
				WithPodSpec(corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "new"}}}).Build()
			pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").WithReplicas(3).
				WithPodCliqueSetGenerationHash(new("S1")).WithUpdateProgress(progress).
				WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: strategy}).
				WithPodCliqueTemplateSpec(template).Build()

			cfg := grovecorev1beta1.PodCliqueScalingGroupConfig{Name: "sg", Replicas: new(int32(4)), MinAvailable: new(int32(2)), CliqueNames: []string{"worker"},
				Annotations: map[string]string{"version": "new"}}
			child := &grovecorev1beta1.PodCliqueScalingGroup{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("pcs-%d-sg", tc.index), Namespace: "default", Labels: map[string]string{apicommon.LabelPodCliqueSetGenerationHash: tc.marker},
				Annotations: map[string]string{"version": "old"}},
				Spec:   grovecorev1beta1.PodCliqueScalingGroupSpec{Replicas: 7, MinAvailable: new(int32(1)), CliqueNames: []string{"old-worker"}},
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{CurrentPodCliqueSetGenerationHash: tc.statusHash}}
			before := child.DeepCopy()
			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
			r := _resource{scheme: scheme}
			require.NoError(t, r.buildResource(child, pcs, tc.index, cfg, tc.exists))
			assert.Equal(t, tc.wantMarker, child.Labels[apicommon.LabelPodCliqueSetGenerationHash])
			if tc.wantMarker == "" {
				assert.NotContains(t, child.Labels, apicommon.LabelPodCliqueSetGenerationHash)
			}
			assert.Equal(t, before.Status, child.Status, "spec writer must not change reconciled status")
			require.Len(t, child.OwnerReferences, 1)
			assert.NotEmpty(t, child.Finalizers)
			if tc.wantPreserved {
				assert.Equal(t, before.Spec, child.Spec)
				assert.Equal(t, "old", child.Annotations["version"], "a preserved PCSG keeps its annotations")
			} else {
				assert.Equal(t, int32(2), *child.Spec.MinAvailable)
				assert.Equal(t, []string{"worker"}, child.Spec.CliqueNames)
				assert.Equal(t, "new", child.Annotations["version"])
				if tc.exists {
					assert.Equal(t, int32(7), child.Spec.Replicas)
				} else {
					assert.Equal(t, int32(4), child.Spec.Replicas)
				}
			}
		})
	}
}

func TestNew(t *testing.T) {
	// Tests creating a new operator instance
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))

	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	eventRecorder := &record.FakeRecorder{}

	operator := New(client, scheme, eventRecorder)

	assert.NotNil(t, operator)
	assert.Implements(t, (*component.PCSReplicaResourceObserver)(nil), operator)
	resource := operator.(*_resource)
	assert.Equal(t, client, resource.client)
	assert.Equal(t, scheme, resource.scheme)
	assert.Equal(t, eventRecorder, resource.eventRecorder)
}

// TestGetExistingResourceNames tests getting existing PodCliqueScalingGroup names
func TestGetExistingResourceNames(t *testing.T) {
	tests := []struct {
		name string
		// pcsObjMeta is the PodCliqueSet object metadata
		pcsObjMeta metav1.ObjectMeta
		// existingObjs are the existing objects in the cluster
		existingObjs []runtime.Object
		// expectedNames are the expected resource names
		expectedNames []string
		// expectError indicates if an error is expected
		expectError bool
	}{
		{
			// Tests finding owned PodCliqueScalingGroups
			name: "find_owned_pcsgs",
			pcsObjMeta: metav1.ObjectMeta{
				Name:      "test-pcs",
				Namespace: "default",
				UID:       "pcs-uid",
			},
			existingObjs: []runtime.Object{
				&grovecorev1beta1.PodCliqueScalingGroup{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pcs-0-pcsg1",
						Namespace: "default",
						Labels: map[string]string{
							apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
							apicommon.LabelPartOfKey:    "test-pcs",
							apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueScalingGroup,
						},
						OwnerReferences: []metav1.OwnerReference{
							{
								Kind:       "PodCliqueSet",
								Name:       "test-pcs",
								UID:        "pcs-uid",
								Controller: new(true),
							},
						},
					},
				},
				&grovecorev1beta1.PodCliqueScalingGroup{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pcs-0-pcsg2",
						Namespace: "default",
						Labels: map[string]string{
							apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
							apicommon.LabelPartOfKey:    "test-pcs",
							apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueScalingGroup,
						},
						OwnerReferences: []metav1.OwnerReference{
							{
								Kind:       "PodCliqueSet",
								Name:       "test-pcs",
								UID:        "pcs-uid",
								Controller: new(true),
							},
						},
					},
				},
			},
			expectedNames: []string{"test-pcs-0-pcsg1", "test-pcs-0-pcsg2"},
			expectError:   false,
		},
		{
			// Tests no existing PodCliqueScalingGroups
			name: "no_existing_pcsgs",
			pcsObjMeta: metav1.ObjectMeta{
				Name:      "test-pcs",
				Namespace: "default",
				UID:       "pcs-uid",
			},
			existingObjs:  []runtime.Object{},
			expectedNames: []string{},
			expectError:   false,
		},
	}

	ctx := context.Background()
	logger := logr.Discard()

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))

			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithRuntimeObjects(tc.existingObjs...).
				Build()

			r := &_resource{
				client: fakeClient,
			}

			names, err := r.GetExistingResourceNames(ctx, logger, tc.pcsObjMeta)

			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.ElementsMatch(t, tc.expectedNames, names)
			}
		})
	}
}

func TestGetExistingResourceNamesPropagatesListError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
	listError := apierrors.NewServiceUnavailable("PCSG list failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueScalingGroupList"),
			nil,
			listError,
		).
		Build()
	operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))

	names, err := operator.GetExistingResourceNames(
		t.Context(), logr.Discard(), pcs.ObjectMeta,
	)

	var listingError *groveerr.GroveError
	require.ErrorAs(t, err, &listingError)
	assert.Equal(t, errCodeListPodCliqueScalingGroups, listingError.Code)
	assert.Equal(t, component.OperationGetExistingResourceNames, listingError.Operation)
	assert.ErrorIs(t, listingError.Cause, listError)
	assert.Nil(t, names)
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

			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
			cl := testutils.NewTestClientBuilder().
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueScalingGroupList"),
					nil,
					apierrors.NewServiceUnavailable("PCSG list must not be called"),
				).
				Build()
			operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, tc.pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Empty(t, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

func TestReplicaIndicesWithRemainingResourcesPropagatesListError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
	listError := apierrors.NewServiceUnavailable("PCSG list failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueScalingGroupList"),
			nil,
			listError,
		).
		Build()
	operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))
	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{0},
	)

	var observationError *groveerr.GroveError
	require.ErrorAs(t, err, &observationError)
	assert.Equal(t, errCodeListPodCliqueScalingGroups, observationError.Code)
	assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
	assert.ErrorIs(t, observationError.Cause, listError)
	assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()

	testCases := []struct {
		name                                        string
		pcsgs                                       []client.Object
		wantPCSReplicaIndicesWithRemainingResources []int
		wantErrorCode                               grovecorev1beta1.ErrorCode
	}{
		{
			name: "no PCSGs",
		},
		{
			name: "returns sorted requested indices without duplicates",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 4, "workers"),
				pcsgForPCSReplica(pcs, 1, "workers"),
				pcsgForPCSReplica(pcs, 1, "decoders"),
				pcsgForPCSReplica(pcs, 3, "workers"),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1, 4},
		},
		{
			name: "terminating PCSG remains present",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.DeletionTimestamp = new(metav1.NewTime(time.Unix(1, 0)))
						pcsg.Finalizers = []string{apicommonconstants.FinalizerPodCliqueScalingGroup}
					}),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name: "missing replica index prevents confirmation",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						delete(pcsg.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "malformed replica index prevents confirmation",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "excludes previous PCS owner before validating labels",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.OwnerReferences[0].UID = "previous-pcs-uid"
						delete(pcsg.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}),
			},
		},
		{
			name: "excludes non-controller owner reference",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.OwnerReferences[0].Controller = new(false)
					}),
			},
		},
		{
			name: "excludes missing owner reference",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.OwnerReferences = nil
					}),
			},
		},
		{
			name: "excludes another namespace",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.Namespace = "other-namespace"
					}),
			},
		},
		{
			name: "excludes another PCS label",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.Labels[apicommon.LabelPartOfKey] = "other-pcs"
					}),
			},
		},
		{
			name: "excludes resources not labeled as Grove-managed",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						delete(pcsg.Labels, apicommon.LabelManagedByKey)
					}),
			},
		},
		{
			name: "counts PCS-owned PCSG without a component label",
			pcsgs: []client.Object{
				pcsgForPCSReplica(pcs, 1, "workers",
					func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						delete(pcsg.Labels, apicommon.LabelComponentKey)
					}),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := testutils.NewTestClientBuilder().WithObjects(tc.pcsgs...).Build()
			operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsToObserve := pcs.DeepCopy()
			originalPCS := pcsToObserve.DeepCopy()
			pcsReplicaIndices := []int{4, 0, 1, 4}
			originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

			pcsgsBeforeObservation := &grovecorev1beta1.PodCliqueScalingGroupList{}
			require.NoError(t, cl.List(t.Context(), pcsgsBeforeObservation))

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsToObserve, pcsReplicaIndices,
			)

			pcsgsAfterObservation := &grovecorev1beta1.PodCliqueScalingGroupList{}
			require.NoError(t, cl.List(t.Context(), pcsgsAfterObservation))
			assert.Equal(t, pcsgsBeforeObservation, pcsgsAfterObservation)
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

func TestSyncReportsListAndGroupingErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                 string
		pcsReplicaIndexLabel string
		listError            *apierrors.StatusError
		wantErrorCode        grovecorev1beta1.ErrorCode
	}{
		{
			name:                 "listing failure",
			pcsReplicaIndexLabel: "0",
			listError:            apierrors.NewServiceUnavailable("PCSG list failed"),
			wantErrorCode:        errCodeListPodCliqueScalingGroups,
		},
		{
			name:                 "grouping failure",
			pcsReplicaIndexLabel: "invalid",
			wantErrorCode:        errCodeGroupPCSGsByPCSReplicaIndex,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
			pcsg := pcsgForPCSReplica(pcs, 0, "workers",
				func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
					pcsg.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = tc.pcsReplicaIndexLabel
				})
			cl := testutils.NewTestClientBuilder().
				WithObjects(pcsg).
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueScalingGroupList"),
					nil,
					tc.listError,
				).
				Build()
			operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))

			result, err := operator.Sync(
				t.Context(), logr.Discard(), pcs, &pcssync.State{},
			)

			var syncError *groveerr.GroveError
			require.ErrorAs(t, err, &syncError)
			assert.Equal(t, tc.wantErrorCode, syncError.Code)
			assert.Equal(t, component.OperationSync, syncError.Operation)
			assert.NotNil(t, syncError.Cause)
			if tc.listError != nil {
				assert.ErrorIs(t, syncError.Cause, tc.listError)
			}
			assert.Equal(t, pcssync.Result{}, result)
		})
	}
}

func TestSyncPreservesPCSGTaskErrorCodes(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                      string
		failedMethod              testutils.ClientMethod
		hasExistingPCSG           bool
		expectedPCSReplicaIndices []int
		wantErrorCode             grovecorev1beta1.ErrorCode
	}{
		{
			name:                      "create failure",
			failedMethod:              testutils.ClientMethodCreate,
			expectedPCSReplicaIndices: []int{0},
			wantErrorCode:             errCodeCreateOrPatchPodCliqueScalingGroup,
		},
		{
			name:                      "patch failure",
			failedMethod:              testutils.ClientMethodPatch,
			hasExistingPCSG:           true,
			expectedPCSReplicaIndices: []int{0},
			wantErrorCode:             errCodeCreateOrPatchPodCliqueScalingGroup,
		},
		{
			name:            "delete failure",
			failedMethod:    testutils.ClientMethodDelete,
			hasExistingPCSG: true,
			wantErrorCode:   errCodeDeletePodCliqueScalingGroups,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").
				WithPodCliqueSetGenerationHash(new(testPCSGenerationHash)).
				WithScalingGroupConfig("workers", []string{"worker"}, 3, 2).
				Build()
			pcsg := pcsgForPCSReplica(pcs, 0, "workers",
				func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
					pcsg.Spec.Replicas = 3
					pcsg.Spec.MinAvailable = new(int32(1))
				})

			taskError := apierrors.NewServiceUnavailable("PCSG operation failed")
			clientBuilder := testutils.NewTestClientBuilder().
				RecordErrorForObjects(
					tc.failedMethod, taskError, client.ObjectKeyFromObject(pcsg),
				)
			if tc.hasExistingPCSG {
				clientBuilder.WithObjects(pcsg)
			}
			cl := clientBuilder.Build()
			operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))

			result, err := operator.Sync(
				t.Context(), logr.Discard(), pcs,
				&pcssync.State{ExpectedReplicaIndices: tc.expectedPCSReplicaIndices},
			)

			var syncError *groveerr.GroveError
			require.ErrorAs(t, err, &syncError)
			assert.Equal(t, tc.wantErrorCode, syncError.Code)
			assert.Equal(t, component.OperationSync, syncError.Operation)
			assert.ErrorIs(t, syncError.Cause, taskError)
			assert.Equal(t, pcssync.Result{}, result)
		})
	}
}

// TestSync tests the Sync function
func TestSync(t *testing.T) {
	tests := []struct {
		name string
		// pcs is the PodCliqueSet to sync
		pcs *grovecorev1beta1.PodCliqueSet
		// existingObjs are the existing objects in the cluster
		existingObjs []runtime.Object
		// expectError indicates if an error is expected
		expectError bool
		// validate performs validation after sync
		validate func(*testing.T, client.Client)
	}{
		{
			// Tests creating new PodCliqueScalingGroups
			name: "create_new_pcsgs",
			pcs: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
					UID:       "pcs-uid",
				},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Replicas: 2,
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
							{
								Name:         "pcsg1",
								MinAvailable: new(int32(1)),
								Replicas:     new(int32(2)),
								CliqueNames:  []string{"clique1"},
							},
						},
					},
				},
			},
			existingObjs: []runtime.Object{},
			expectError:  false,
			validate: func(t *testing.T, c client.Client) {
				// Verify PodCliqueScalingGroups were created
				pcsgList := &grovecorev1beta1.PodCliqueScalingGroupList{}
				err := c.List(context.Background(), pcsgList, client.InNamespace("default"))
				assert.NoError(t, err)
				assert.Equal(t, 2, len(pcsgList.Items))
			},
		},
		{
			// Tests deleting a PCSG whose scaling group configuration was removed.
			name: "delete_removed_scaling_group",
			pcs: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
					UID:       "pcs-uid",
				},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Replicas: 1,
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
							{
								Name:         "pcsg1",
								MinAvailable: new(int32(1)),
								Replicas:     new(int32(1)),
								CliqueNames:  []string{"clique1"},
							},
						},
					},
				},
			},
			existingObjs: []runtime.Object{
				testutils.NewPodCliqueScalingGroupBuilder(
					"test-pcs-0-pcsg2", "default", "test-pcs", 0,
				).
					WithOwnerReference(apicommonconstants.KindPodCliqueSet, "test-pcs", "pcs-uid").
					WithOptions(func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
						pcsg.OwnerReferences[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.String()
					}).
					Build(),
			},
			expectError: false,
			validate: func(t *testing.T, c client.Client) {
				pcsg := &grovecorev1beta1.PodCliqueScalingGroup{}
				err := c.Get(t.Context(), client.ObjectKey{
					Name:      "test-pcs-0-pcsg2",
					Namespace: "default",
				}, pcsg)
				assert.True(t, apierrors.IsNotFound(err),
					"expected PCSG for removed scaling group to be absent, got %v", err)
			},
		},
	}

	ctx := context.Background()
	logger := logr.Discard()

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
			require.NoError(t, corev1.AddToScheme(scheme))

			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithRuntimeObjects(tc.existingObjs...).
				Build()

			r := &_resource{
				client:        fakeClient,
				scheme:        scheme,
				eventRecorder: &record.FakeRecorder{},
			}

			tc.pcs.Status.CurrentGenerationHash = new(testPCSGenerationHash)
			state := &pcssync.State{ExpectedReplicaIndices: lo.Range(int(tc.pcs.Spec.Replicas))}
			_, err := r.Sync(ctx, logger, tc.pcs, state)

			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}

			if tc.validate != nil {
				tc.validate(t, fakeClient)
			}
		})
	}
}

func TestBuildResourceSetsGenerationHashAnnotationForOnDelete(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
			Type: grovecorev1beta1.OnDeleteStrategy,
		}).
		WithPodCliqueSetGenerationHash(new(testPCSGenerationHash)).
		Build()
	pcsg := &grovecorev1beta1.PodCliqueScalingGroup{ObjectMeta: metav1.ObjectMeta{Name: "test-pcs-3-workers", Namespace: pcs.Namespace}}
	pcsgConfig := grovecorev1beta1.PodCliqueScalingGroupConfig{
		Name: "workers", Replicas: new(int32(1)), MinAvailable: new(int32(1)), CliqueNames: []string{"worker"},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	r := &_resource{scheme: scheme}

	err := r.buildResource(pcsg, pcs, 3, pcsgConfig, false)

	require.NoError(t, err)
	assert.Equal(t, testPCSGenerationHash,
		pcsg.Annotations[apicommonconstants.AnnotationOnDeletePodCliqueSetGenerationHash])
}

func TestBuildResourceOmitsGenerationHashAnnotationForAutomaticUpdate(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{
			Type: grovecorev1beta1.RollingRecreateStrategy,
		}).
		WithPodCliqueSetGenerationHash(new(testPCSGenerationHash)).
		Build()
	pcsg := &grovecorev1beta1.PodCliqueScalingGroup{ObjectMeta: metav1.ObjectMeta{Name: "test-pcs-3-workers", Namespace: pcs.Namespace}}
	pcsgConfig := grovecorev1beta1.PodCliqueScalingGroupConfig{
		Name: "workers", Replicas: new(int32(1)), MinAvailable: new(int32(1)), CliqueNames: []string{"worker"},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	r := &_resource{scheme: scheme}

	err := r.buildResource(pcsg, pcs, 3, pcsgConfig, false)

	require.NoError(t, err)
	assert.NotContains(t, pcsg.Annotations, apicommonconstants.AnnotationOnDeletePodCliqueSetGenerationHash)
}

func TestSyncUsesSparseReplicaIndices(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs", Namespace: "default", UID: "pcs-uid"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Replicas: 3,
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "workers", Replicas: new(int32(1)), MinAvailable: new(int32(1)), CliqueNames: []string{"worker"}},
				},
			},
		},
	}
	pcs.Status.CurrentGenerationHash = new(testPCSGenerationHash)
	existingPCSGs := []client.Object{
		testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-workers", "default", pcs.Name, 0).WithOwnerReference("PodCliqueSet", pcs.Name, pcs.UID).WithOptions(func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
			pcsg.OwnerReferences[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.String()
		}).Build(),
		testutils.NewPodCliqueScalingGroupBuilder("test-pcs-1-workers", "default", pcs.Name, 1).WithOwnerReference("PodCliqueSet", pcs.Name, pcs.UID).WithOptions(func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
			pcsg.OwnerReferences[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.String()
		}).Build(),
		testutils.NewPodCliqueScalingGroupBuilder("test-pcs-4-workers", "default", pcs.Name, 4).WithOwnerReference("PodCliqueSet", pcs.Name, pcs.UID).WithOptions(func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
			pcsg.OwnerReferences[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.String()
		}).Build(),
		testutils.NewPodCliqueScalingGroupBuilder("test-pcs-2-obsolete", "default", pcs.Name, 2).WithOwnerReference("PodCliqueSet", pcs.Name, pcs.UID).WithOptions(func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
			pcsg.OwnerReferences[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.String()
		}).Build(),
	}
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existingPCSGs...).Build()
	r := &_resource{client: fakeClient, scheme: scheme, eventRecorder: &record.FakeRecorder{}}
	state := &pcssync.State{ExpectedReplicaIndices: []int{0, 2, 4}, ScaleInReplicaIndices: []int{1}}

	result, err := r.Sync(context.Background(), logr.Discard(), pcs, state)

	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)
	pcsgList := &grovecorev1beta1.PodCliqueScalingGroupList{}
	require.NoError(t, fakeClient.List(context.Background(), pcsgList, client.InNamespace(pcs.Namespace)))
	pcsgNames := make([]string, 0, len(pcsgList.Items))
	for _, pcsg := range pcsgList.Items {
		pcsgNames = append(pcsgNames, pcsg.Name)
	}
	assert.ElementsMatch(t, []string{"test-pcs-0-workers", "test-pcs-2-workers", "test-pcs-4-workers"}, pcsgNames)

	pcsReplicaIndicesWithRemainingResources, err := r.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{0, 1, 2, 4})
	require.NoError(t, err)
	assert.Equal(t, []int{0, 2, 4}, pcsReplicaIndicesWithRemainingResources)

	assert.Equal(t, []int{0, 2, 4}, state.ExpectedReplicaIndices)
	assert.Equal(t, []int{1}, state.ScaleInReplicaIndices)
}

func TestDeletePropagatesPCSGDeletionError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").Build()
	deleteError := apierrors.NewServiceUnavailable("PCSG deletion failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodDeleteAll,
			client.ObjectKey{Namespace: pcs.Namespace},
			grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueScalingGroup"),
			nil,
			deleteError,
		).
		Build()

	err := New(cl, cl.Scheme(), record.NewFakeRecorder(10)).
		Delete(t.Context(), logr.Discard(), pcs.ObjectMeta)

	var deletionError *groveerr.GroveError
	require.ErrorAs(t, err, &deletionError)
	assert.Equal(t, errCodeDeletePodCliqueScalingGroups, deletionError.Code)
	assert.Equal(t, component.OperationDelete, deletionError.Operation)
	assert.ErrorIs(t, deletionError.Cause, deleteError)
}

// TestDelete tests the Delete function
func TestDelete(t *testing.T) {
	tests := []struct {
		name string
		// pcsObjMeta is the PodCliqueSet object metadata
		pcsObjMeta metav1.ObjectMeta
		// existingObjs are the existing objects in the cluster
		existingObjs []runtime.Object
		// expectError indicates if an error is expected
		expectError bool
		// validate performs validation after deletion
		validate func(*testing.T, client.Client)
	}{
		{
			// Tests successful deletion of PodCliqueScalingGroups
			name: "delete_existing_pcsgs",
			pcsObjMeta: metav1.ObjectMeta{
				Name:      "test-pcs",
				Namespace: "default",
				UID:       "pcs-uid",
			},
			existingObjs: []runtime.Object{
				&grovecorev1beta1.PodCliqueScalingGroup{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pcs-0-pcsg1",
						Namespace: "default",
						Labels: map[string]string{
							apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
							apicommon.LabelPartOfKey:    "test-pcs",
							apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueScalingGroup,
						},
						OwnerReferences: []metav1.OwnerReference{
							{
								Kind: "PodCliqueSet",
								Name: "test-pcs",
								UID:  "pcs-uid",
							},
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, c client.Client) {
				// Verify PCSG was deleted
				pcsg := &grovecorev1beta1.PodCliqueScalingGroup{}
				err := c.Get(context.Background(), client.ObjectKey{
					Name:      "test-pcs-0-pcsg1",
					Namespace: "default",
				}, pcsg)
				assert.Error(t, err)
			},
		},
	}

	ctx := context.Background()
	logger := logr.Discard()

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))

			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithRuntimeObjects(tc.existingObjs...).
				Build()

			r := &_resource{
				client:        fakeClient,
				eventRecorder: &record.FakeRecorder{},
			}

			err := r.Delete(ctx, logger, tc.pcsObjMeta)

			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}

			if tc.validate != nil {
				tc.validate(t, fakeClient)
			}
		})
	}
}

// TestGetPodCliqueScalingGroupSelectorLabels tests generating selector labels
func TestGetPodCliqueScalingGroupSelectorLabels(t *testing.T) {
	tests := []struct {
		name string
		// pcsObjMeta is the PodCliqueSet object metadata
		pcsObjMeta metav1.ObjectMeta
		// expectedLabels are the expected selector labels
		expectedLabels map[string]string
	}{
		{
			// Tests generating labels for PodCliqueSet
			name: "pcs_selector_labels",
			pcsObjMeta: metav1.ObjectMeta{
				Name:      "test-pcs",
				Namespace: "default",
			},
			expectedLabels: map[string]string{
				apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
				apicommon.LabelPartOfKey:    "test-pcs",
				apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueScalingGroup,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := getPodCliqueScalingGroupSelectorLabels(tc.pcsObjMeta)

			for key, expectedValue := range tc.expectedLabels {
				assert.Equal(t, expectedValue, result[key])
			}
		})
	}
}

func TestBuildResourceReportsControllerReferenceError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").
		WithPodCliqueSetGenerationHash(new(testPCSGenerationHash)).
		WithScalingGroupConfig("workers", []string{"worker"}, 3, 1).
		Build()
	pcsg := pcsgForPCSReplica(pcs, 0, "workers",
		func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
			pcsg.OwnerReferences[0].Name = "other-pcs"
			pcsg.OwnerReferences[0].UID = "other-pcs-uid"
		})
	originalPCSG := pcsg.DeepCopy()
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	r := _resource{scheme: scheme}

	err := r.buildResource(
		pcsg, pcs, 0, pcs.Spec.Template.PodCliqueScalingGroupConfigs[0], true,
	)

	var referenceError *groveerr.GroveError
	require.ErrorAs(t, err, &referenceError)
	assert.Equal(t, errCodeSetControllerReference, referenceError.Code)
	assert.Equal(t, component.OperationSync, referenceError.Operation)
	assert.NotNil(t, referenceError.Cause)
	assert.Equal(t, originalPCSG, pcsg)
}

// TestBuildResource tests building a PodCliqueScalingGroup resource
func TestBuildResource(t *testing.T) {
	tests := []struct {
		name string
		// pcs is the PodCliqueSet
		pcs *grovecorev1beta1.PodCliqueSet
		// pcsgCfg is the PCSG configuration
		pcsgCfg *grovecorev1beta1.PodCliqueScalingGroupConfig
		// pcsReplica is the PCS replica index
		pcsReplica int
		// validate performs validation on the built resource
		validate func(*testing.T, *grovecorev1beta1.PodCliqueScalingGroup)
	}{
		{
			name: "basic_pcsg",
			pcs: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
					UID:       "pcs-uid",
				},
			},
			pcsgCfg: &grovecorev1beta1.PodCliqueScalingGroupConfig{
				Name:         "pcsg1",
				MinAvailable: new(int32(2)),
				Replicas:     new(int32(3)),
				CliqueNames:  []string{"clique1", "clique2"},
			},
			pcsReplica: 0,
			validate: func(t *testing.T, pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
				assert.Equal(t, "test-pcs-0-pcsg1", pcsg.Name)
				assert.Equal(t, "default", pcsg.Namespace)
				assert.Equal(t, int32(2), *pcsg.Spec.MinAvailable)
				assert.Equal(t, int32(3), pcsg.Spec.Replicas)
				assert.Equal(t, []string{"clique1", "clique2"}, pcsg.Spec.CliqueNames)
				assert.Contains(t, pcsg.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
				assert.Equal(t, "0", pcsg.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
			},
		},
		{
			name: "config annotations are copied to PCSG",
			pcs: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
					UID:       "pcs-uid",
				},
			},
			pcsgCfg: &grovecorev1beta1.PodCliqueScalingGroupConfig{
				Name:         "pcsg1",
				MinAvailable: new(int32(1)),
				Replicas:     new(int32(1)),
				CliqueNames:  []string{"clique1"},
				Annotations: map[string]string{
					"example.com/team":    "platform",
					"example.com/version": "v2",
				},
			},
			pcsReplica: 0,
			validate: func(t *testing.T, pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
				require.NotNil(t, pcsg.Annotations)
				assert.Equal(t, "platform", pcsg.Annotations["example.com/team"])
				assert.Equal(t, "v2", pcsg.Annotations["example.com/version"])
				assert.Len(t, pcsg.Annotations, 2)
			},
		},
		{
			name: "no config annotations results in nil PCSG annotations",
			pcs: &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-pcs",
					Namespace: "default",
					UID:       "pcs-uid",
				},
			},
			pcsgCfg: &grovecorev1beta1.PodCliqueScalingGroupConfig{
				Name:         "pcsg1",
				MinAvailable: new(int32(1)),
				Replicas:     new(int32(1)),
				CliqueNames:  []string{"clique1"},
			},
			pcsReplica: 0,
			validate: func(t *testing.T, pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
				assert.Nil(t, pcsg.Annotations)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))

			r := &_resource{
				scheme: scheme,
			}

			pcsg := &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{
					Name: apicommon.GeneratePodCliqueScalingGroupName(
						apicommon.ResourceNameReplica{Name: tc.pcs.Name, Replica: tc.pcsReplica},
						tc.pcsgCfg.Name,
					),
					Namespace: tc.pcs.Namespace,
				},
			}

			tc.pcs.Status.CurrentGenerationHash = new(testPCSGenerationHash)
			err := r.buildResource(pcsg, tc.pcs, tc.pcsReplica, *tc.pcsgCfg, false)
			assert.NoError(t, err)

			if tc.validate != nil {
				tc.validate(t, pcsg)
			}
		})
	}
}

// TestBuildResource_MNNVLAnnotationPropagation tests that the MNNVL annotation is properly propagated from PCS to PCSG.
func TestBuildResource_MNNVLAnnotationPropagation(t *testing.T) {
	tests := []struct {
		description           string
		pcsAnnotations        map[string]string
		pcsgConfigAnnotations map[string]string
		expectedAnnotations   map[string]string // nil means no MNNVL annotations expected
	}{
		{
			description: "PCS mnnvl-group set, no config annotations — PCS propagates",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			expectedAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
		},
		{
			description: "PCS mnnvl-group=none — propagates none",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: mnnvl.AnnotationMNNVLGroupOptOut,
			},
			expectedAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: mnnvl.AnnotationMNNVLGroupOptOut,
			},
		},
		{
			description:         "No MNNVL anywhere — nothing propagates",
			pcsAnnotations:      nil,
			expectedAnnotations: nil,
		},
		{
			description:         "Non-MNNVL PCS annotations — nothing propagates",
			pcsAnnotations:      map[string]string{"some-other-annotation": "value"},
			expectedAnnotations: nil,
		},
		{
			description: "PCSG config has mnnvl-group + PCS has mnnvl-group — config takes priority",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			pcsgConfigAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "training",
			},
			expectedAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "training",
			},
		},
		{
			description:    "PCSG config has mnnvl-group, PCS has none — config value used",
			pcsAnnotations: nil,
			pcsgConfigAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "workers",
			},
			expectedAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "workers",
			},
		},
		{
			description: "PCSG config has mnnvl-group=none — overrides PCS group",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			pcsgConfigAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: mnnvl.AnnotationMNNVLGroupOptOut,
			},
			expectedAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: mnnvl.AnnotationMNNVLGroupOptOut,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.description, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))

			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-pcs",
					Namespace:   "default",
					UID:         "pcs-uid",
					Annotations: tc.pcsAnnotations,
				},
			}

			pcsgCfg := grovecorev1beta1.PodCliqueScalingGroupConfig{
				Name:         "pcsg1",
				MinAvailable: new(int32(1)),
				Replicas:     new(int32(2)),
				CliqueNames:  []string{"clique1"},
				Annotations:  tc.pcsgConfigAnnotations,
			}

			r := &_resource{
				scheme: scheme,
			}

			pcsg := &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{
					Name:      apicommon.GeneratePodCliqueScalingGroupName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: 0}, pcsgCfg.Name),
					Namespace: pcs.Namespace,
				},
			}

			pcs.Status.CurrentGenerationHash = new(testPCSGenerationHash)
			err := r.buildResource(pcsg, pcs, 0, pcsgCfg, false)
			require.NoError(t, err)

			if tc.expectedAnnotations != nil {
				require.NotNil(t, pcsg.Annotations, "PCSG should have annotations")
				for key, expectedVal := range tc.expectedAnnotations {
					assert.Equal(t, expectedVal, pcsg.Annotations[key],
						"annotation %s should have expected value", key)
				}
				if _, expected := tc.expectedAnnotations[mnnvl.AnnotationMNNVLGroup]; !expected {
					_, exists := pcsg.Annotations[mnnvl.AnnotationMNNVLGroup]
					assert.False(t, exists, "annotation %s should not be present", mnnvl.AnnotationMNNVLGroup)
				}
			} else {
				if pcsg.Annotations != nil {
					_, hasGroup := pcsg.Annotations[mnnvl.AnnotationMNNVLGroup]
					assert.False(t, hasGroup, "mnnvl-group annotation should not be present on PCSG")
				}
			}
		})
	}
}

func TestGetAnnotations(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name        string
		annotations map[string]string
	}{
		{
			name: "nil annotations return nil",
		},
		{
			name:        "empty annotations return nil",
			annotations: map[string]string{},
		},
		{
			name: "populated annotations are copied independently",
			annotations: map[string]string{
				"example.com/team":    "platform",
				"example.com/version": "v1",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			originalAnnotations := maps.Clone(tc.annotations)
			annotations := getAnnotations(grovecorev1beta1.PodCliqueScalingGroupConfig{
				Annotations: tc.annotations,
			})

			assert.Equal(t, originalAnnotations, tc.annotations)
			if len(tc.annotations) == 0 {
				assert.Nil(t, annotations)
				return
			}

			require.Equal(t, originalAnnotations, annotations)
			annotations["example.com/returned-only"] = "changed"
			assert.Equal(t, originalAnnotations, tc.annotations)

			tc.annotations["example.com/source-only"] = "changed"
			assert.NotContains(t, annotations, "example.com/source-only")
		})
	}
}

// TestBuildResourcePreservedPCSGMissingRevisionLabel verifies how a preserved PCSG handles a missing revision label:
// it falls back to Status.CurrentRevision when present, and remains unlabeled for a legacy PCSG without claiming UpdateRevision.
func TestBuildResourcePreservedPCSGMissingRevisionLabel(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").
		WithReplicas(2).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}).
		WithPodCliqueSetGenerationHash(new("gen-new")).
		WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
			UpdateStartedAt:   metav1.Now(),
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 1}},
		}).
		Build()
	pcs.Status.UpdateRevision = "pcs-rev-new"
	pcsgConfig := grovecorev1beta1.PodCliqueScalingGroupConfig{
		Name:         "sga",
		Replicas:     new(int32(1)),
		MinAvailable: new(int32(1)),
		CliqueNames:  []string{"worker"},
	}
	r := &_resource{scheme: scheme}

	t.Run("falls back to Status.CurrentRevision when label is missing", func(t *testing.T) {
		pcsg := pcsgForPCSReplica(pcs, 0, "sga")
		pcsg.Status.CurrentRevision = "pcs-rev-old"
		require.NoError(t, r.buildResource(pcsg, pcs, 0, pcsgConfig, true))
		assert.Equal(t, "pcs-rev-old", pcsg.Labels[apicommon.LabelPodCliqueSetRevision])
	})

	t.Run("legacy PCSG without label or status revision stays unlabeled", func(t *testing.T) {
		pcsg := pcsgForPCSReplica(pcs, 0, "sga")
		require.NoError(t, r.buildResource(pcsg, pcs, 0, pcsgConfig, true))
		_, hasRevisionLabel := pcsg.Labels[apicommon.LabelPodCliqueSetRevision]
		assert.False(t, hasRevisionLabel, "preserved legacy PCSG must not claim UpdateRevision")
	})
}

func pcsgForPCSReplica(
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndex int,
	scalingGroupName string,
	options ...testutils.PCSGOption,
) *grovecorev1beta1.PodCliqueScalingGroup {
	pcsgName := apicommon.GeneratePodCliqueScalingGroupName(
		apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex},
		scalingGroupName,
	)
	return testutils.NewPodCliqueScalingGroupBuilder(
		pcsgName, pcs.Namespace, pcs.Name, pcsReplicaIndex,
	).
		WithLabels(map[string]string{
			apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueScalingGroup,
		}).
		WithOptions(func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
			pcsg.OwnerReferences = []metav1.OwnerReference{
				*metav1.NewControllerRef(
					pcs, grovecorev1beta1.SchemeGroupVersion.WithKind(apicommonconstants.KindPodCliqueSet),
				),
			}
		}).
		WithOptions(options...).
		Build()
}
