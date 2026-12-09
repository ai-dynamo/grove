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

package hpa

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

var (
	pcsUID = uuid.NewUUID()
)

func TestComputeExpectedHPAs(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		expected []hpaInfo
	}{
		{
			name: "PodClique HPA",
			pcs: testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).
				WithReplicas(1).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("test-clique").
						WithReplicas(3).
						WithMinAvailable(1).
						WithScaleConfig(ptr.To(int32(2)), 5).
						Build(),
				).
				Build(),
			expected: []hpaInfo{
				{
					objectKey:               client.ObjectKey{Namespace: "default", Name: "test-pcs-0-test-clique-c"},
					targetScaleResourceKind: constants.KindPodClique,
					targetScaleResourceName: "test-pcs-0-test-clique",
					scaleConfig: grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(2)),
						MaxReplicas: 5,
					},
				},
			},
		},
		{
			name: "PodCliqueScalingGroup HPA",
			pcs: testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).
				WithReplicas(1).
				WithPodCliqueScalingGroupConfig(grovecorev1beta1.PodCliqueScalingGroupConfig{
					Name:         "test-sg",
					Replicas:     ptr.To(int32(4)),
					MinAvailable: ptr.To(int32(3)),
					CliqueNames:  []string{"test-clique"},
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(2)),
						MaxReplicas: 6,
					},
				}).
				Build(),
			expected: []hpaInfo{
				{
					objectKey:               client.ObjectKey{Namespace: "default", Name: "test-pcs-0-test-sg-g"},
					targetScaleResourceKind: constants.KindPodCliqueScalingGroup,
					targetScaleResourceName: "test-pcs-0-test-sg",
					scaleConfig: grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(2)),
						MaxReplicas: 6,
					},
				},
			},
		},
		{
			name: "Both targets share a name",
			pcs: testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).
				WithReplicas(1).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("individual-clique").
						WithReplicas(2).
						WithMinAvailable(1).
						WithScaleConfig(ptr.To(int32(2)), 4).
						Build(),
				).
				WithPodCliqueScalingGroupConfig(grovecorev1beta1.PodCliqueScalingGroupConfig{
					Name:         "individual-clique",
					Replicas:     ptr.To(int32(3)),
					MinAvailable: ptr.To(int32(2)),
					CliqueNames:  []string{"sg-clique"},
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(1)),
						MaxReplicas: 5,
					},
				}).
				Build(),
			expected: []hpaInfo{
				{
					objectKey:               client.ObjectKey{Namespace: "default", Name: "test-pcs-0-individual-clique-c"},
					targetScaleResourceKind: constants.KindPodClique,
					targetScaleResourceName: "test-pcs-0-individual-clique",
					scaleConfig: grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(2)),
						MaxReplicas: 4,
					},
				},
				{
					objectKey:               client.ObjectKey{Namespace: "default", Name: "test-pcs-0-individual-clique-g"},
					targetScaleResourceKind: constants.KindPodCliqueScalingGroup,
					targetScaleResourceName: "test-pcs-0-individual-clique",
					scaleConfig: grovecorev1beta1.AutoScalingConfig{
						MinReplicas: ptr.To(int32(1)),
						MaxReplicas: 5,
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &_resource{}
			result := r.computeExpectedHPAs(tt.pcs, []int{0})

			require.Len(t, result, len(tt.expected), "Number of HPAs should match")

			for i, expected := range tt.expected {
				assert.Equal(t, expected.objectKey, result[i].objectKey)
				assert.Equal(t, expected.targetScaleResourceKind, result[i].targetScaleResourceKind)
				assert.Equal(t, expected.targetScaleResourceName, result[i].targetScaleResourceName)
				assert.Equal(t, expected.scaleConfig, result[i].scaleConfig,
					"scaleConfig should be correctly set for %s", expected.targetScaleResourceName)
			}
		})
	}
}

func TestComputeExpectedHPAsUsesSparseReplicaIndices(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).
		WithReplicas(3).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithScaleConfig(ptr.To(int32(1)), 3).
				Build(),
		).
		Build()
	replicaIndices := []int{0, 2, 4}

	got := (&_resource{}).computeExpectedHPAs(pcs, replicaIndices)

	assert.Equal(t, []hpaInfo{
		{replicaIndex: 0, objectKey: client.ObjectKey{Namespace: "default", Name: "test-pcs-0-worker-c"}, targetScaleResourceKind: constants.KindPodClique, targetScaleResourceName: "test-pcs-0-worker", scaleConfig: *pcs.Spec.Template.Cliques[0].Spec.ScaleConfig},
		{replicaIndex: 2, objectKey: client.ObjectKey{Namespace: "default", Name: "test-pcs-2-worker-c"}, targetScaleResourceKind: constants.KindPodClique, targetScaleResourceName: "test-pcs-2-worker", scaleConfig: *pcs.Spec.Template.Cliques[0].Spec.ScaleConfig},
		{replicaIndex: 4, objectKey: client.ObjectKey{Namespace: "default", Name: "test-pcs-4-worker-c"}, targetScaleResourceKind: constants.KindPodClique, targetScaleResourceName: "test-pcs-4-worker", scaleConfig: *pcs.Spec.Template.Cliques[0].Spec.ScaleConfig},
	}, got)
	assert.Equal(t, []int{0, 2, 4}, replicaIndices)
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).Build()
	terminatingHPA := hpaForPCSReplica(pcs, 1)
	terminatingHPA.Finalizers = []string{"test.grove.io/hold"}
	terminatingHPA.DeletionTimestamp = ptr.To(metav1.NewTime(time.Unix(1, 0)))

	unlabeledHPA := hpaForPCSReplica(pcs, 1)
	delete(unlabeledHPA.Labels, apicommon.LabelPodCliqueSetReplicaIndex)

	malformedHPA := hpaForPCSReplica(pcs, 1)
	malformedHPA.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"

	previousOwnerHPA := hpaForPCSReplica(pcs, 1)
	previousOwnerHPA.OwnerReferences[0].UID = "previous-pcs-uid"
	delete(previousOwnerHPA.Labels, apicommon.LabelPodCliqueSetReplicaIndex)

	nonControllerHPA := hpaForPCSReplica(pcs, 1)
	nonControllerHPA.OwnerReferences[0].Controller = ptr.To(false)

	otherNamespaceHPA := hpaForPCSReplica(pcs, 1)
	otherNamespaceHPA.Namespace = "other-namespace"

	otherComponentHPA := hpaForPCSReplica(pcs, 1)
	otherComponentHPA.Labels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodGang

	testCases := []struct {
		name                    string
		hpas                    []*autoscalingv2.HorizontalPodAutoscaler
		pcsReplicaIndices       []int
		wantRemainingPCSIndices []int
		wantErrorCode           grovecorev1beta1.ErrorCode
	}{
		{
			name:              "no HPAs remain",
			pcsReplicaIndices: []int{0, 1},
		},
		{
			name: "returns only requested indices without duplicates",
			hpas: []*autoscalingv2.HorizontalPodAutoscaler{
				hpaForPCSReplica(pcs, 1),
				hpaForPCSReplica(pcs, 3),
				hpaForPCSReplica(pcs, 4),
			},
			pcsReplicaIndices:       []int{4, 1, 4, 2},
			wantRemainingPCSIndices: []int{1, 4},
		},
		{
			name:                    "terminating HPA still remains",
			hpas:                    []*autoscalingv2.HorizontalPodAutoscaler{terminatingHPA},
			pcsReplicaIndices:       []int{1},
			wantRemainingPCSIndices: []int{1},
		},
		{
			name:              "missing label prevents confirmation",
			hpas:              []*autoscalingv2.HorizontalPodAutoscaler{unlabeledHPA},
			pcsReplicaIndices: []int{1},
			wantErrorCode:     errCodeGetPCSReplicaIndex,
		},
		{
			name:              "malformed label prevents confirmation",
			hpas:              []*autoscalingv2.HorizontalPodAutoscaler{malformedHPA},
			pcsReplicaIndices: []int{1},
			wantErrorCode:     errCodeGetPCSReplicaIndex,
		},
		{
			name:              "excludes previous owner before validating labels",
			hpas:              []*autoscalingv2.HorizontalPodAutoscaler{previousOwnerHPA},
			pcsReplicaIndices: []int{1},
		},
		{
			name:              "excludes non-controller owner reference",
			hpas:              []*autoscalingv2.HorizontalPodAutoscaler{nonControllerHPA},
			pcsReplicaIndices: []int{1},
		},
		{
			name:              "excludes another namespace",
			hpas:              []*autoscalingv2.HorizontalPodAutoscaler{otherNamespaceHPA},
			pcsReplicaIndices: []int{1},
		},
		{
			name:              "excludes another component",
			hpas:              []*autoscalingv2.HorizontalPodAutoscaler{otherComponentHPA},
			pcsReplicaIndices: []int{1},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clientBuilder := testutils.NewTestClientBuilder()
			for _, hpa := range tc.hpas {
				clientBuilder.WithObjects(hpa.DeepCopy())
			}
			cl := clientBuilder.Build()
			operator := New(cl, cl.Scheme())
			require.Implements(t, (*component.PCSReplicaResourceObserver)(nil), operator)
			observer := operator.(component.PCSReplicaResourceObserver)
			pcsReplicaIndices := slices.Clone(tc.pcsReplicaIndices)

			remainingPCSReplicaIndices, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, pcsReplicaIndices,
			)

			assert.Equal(t, tc.pcsReplicaIndices, pcsReplicaIndices)
			if tc.wantErrorCode != "" {
				var observationError *groveerr.GroveError
				require.ErrorAs(t, err, &observationError)
				assert.Equal(t, tc.wantErrorCode, observationError.Code)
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

			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).Build()
			cl := testutils.NewTestClientBuilder().
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					autoscalingv2.SchemeGroupVersion.WithKind("HorizontalPodAutoscalerList"),
					nil,
					apierrors.NewServiceUnavailable("HPA list must not be called"),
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

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).Build()
	listError := apierrors.NewServiceUnavailable("HPA list failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			autoscalingv2.SchemeGroupVersion.WithKind("HorizontalPodAutoscalerList"),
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
	assert.Equal(t, errCodeListHPAs, observationError.Code)
	assert.ErrorIs(t, observationError.Cause, listError)
	assert.Nil(t, remainingPCSReplicaIndices)
}

func TestSyncHandlesUnlabeledHPAs(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                      string
		expectedPCSReplicaIndices []int
		wantHPA                   bool
	}{
		{
			name:                      "labels retained HPA",
			expectedPCSReplicaIndices: []int{0},
			wantHPA:                   true,
		},
		{
			name: "deletes excess HPA",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("worker").
						WithScaleConfig(ptr.To(int32(1)), 3).
						Build(),
				).
				Build()
			hpa := hpaForPCSReplica(pcs, 0)
			delete(hpa.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
			cl := testutils.NewTestClientBuilder().WithObjects(hpa).Build()
			operator := New(cl, cl.Scheme())
			observer := operator.(component.PCSReplicaResourceObserver)

			remainingPCSReplicaIndices, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{0},
			)
			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeGetPCSReplicaIndex, observationError.Code)
			assert.Nil(t, remainingPCSReplicaIndices)

			result, err := operator.Sync(
				t.Context(), logr.Discard(), pcs,
				&pcssync.State{ExpectedReplicaIndices: tc.expectedPCSReplicaIndices},
			)
			require.NoError(t, err)
			assert.Equal(t, pcssync.Result{}, result)

			persistedHPA := &autoscalingv2.HorizontalPodAutoscaler{}
			err = cl.Get(t.Context(), client.ObjectKeyFromObject(hpa), persistedHPA)
			if tc.wantHPA {
				require.NoError(t, err)
				assert.Equal(t, "0", persistedHPA.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
			} else {
				require.True(t, apierrors.IsNotFound(err), "expected HPA to be absent, got %v", err)
			}

			remainingPCSReplicaIndices, err = observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{0},
			)
			require.NoError(t, err)
			if tc.wantHPA {
				assert.Equal(t, []int{0}, remainingPCSReplicaIndices)
			} else {
				assert.Empty(t, remainingPCSReplicaIndices)
			}
		})
	}
}

func TestSyncShortensLongHPANameWithoutBlockingOtherHPAs(t *testing.T) {
	t.Parallel()

	const (
		fittingIndex  = 99999
		overflowIndex = 100000
	)
	pcs := testutils.NewPodCliqueSetBuilder(strings.Repeat("a", 48), "default", pcsUID).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithScaleConfig(ptr.To(int32(1)), 3).
				Build(),
		).
		Build()

	fittingHPA := hpaForPCSReplica(pcs, fittingIndex)
	require.Len(t, fittingHPA.Name, 63)
	fittingHPA.Spec.MaxReplicas = 2

	overflowHPA := hpaForPCSReplica(pcs, overflowIndex)
	require.Len(t, overflowHPA.Name, 64)

	excessHPA := hpaForPCSReplica(pcs, 0)
	cl := testutils.NewTestClientBuilder().WithObjects(fittingHPA, excessHPA).Build()
	operator := New(cl, cl.Scheme())

	_, err := operator.Sync(t.Context(), logr.Discard(), pcs,
		&pcssync.State{ExpectedReplicaIndices: []int{fittingIndex, overflowIndex}})
	require.NoError(t, err)

	var persisted autoscalingv2.HorizontalPodAutoscaler
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(fittingHPA), &persisted))
	assert.EqualValues(t, 3, persisted.Spec.MaxReplicas)
	assert.True(t, apierrors.IsNotFound(cl.Get(t.Context(), client.ObjectKeyFromObject(excessHPA), &persisted)))

	shortenedKey := client.ObjectKey{Namespace: pcs.Namespace, Name: "hpa-h256dcdb0c7ee4b118177ccab1cee5e2a-c"}
	require.NoError(t, cl.Get(t.Context(), shortenedKey, &persisted))
	assert.Equal(t, overflowHPA.Spec.ScaleTargetRef.Name, persisted.Spec.ScaleTargetRef.Name)
	assert.Equal(t, shortenedKey.Name, persisted.Labels[apicommon.LabelAppNameKey])
}

func TestSyncKeepsLegacyHPAForItsCurrentTarget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		legacyKind string
		newKind    string
		newName    string
	}{
		{legacyKind: constants.KindPodClique, newKind: constants.KindPodCliqueScalingGroup, newName: "test-pcs-0-worker-g"},
		{legacyKind: constants.KindPodCliqueScalingGroup, newKind: constants.KindPodClique, newName: "test-pcs-0-worker-c"},
	} {
		t.Run(tc.legacyKind, func(t *testing.T) {
			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("worker").
						WithScaleConfig(ptr.To(int32(1)), 3).
						Build(),
				).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("member").Build()).
				WithPodCliqueScalingGroupConfig(grovecorev1beta1.PodCliqueScalingGroupConfig{
					Name:        "worker",
					CliqueNames: []string{"member"},
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{MinReplicas: ptr.To(int32(1)), MaxReplicas: 3},
				}).
				Build()
			legacyHPA := hpaForPCSReplica(pcs, 0)
			legacyHPA.Name = legacyHPA.Spec.ScaleTargetRef.Name
			legacyHPA.Labels[apicommon.LabelAppNameKey] = legacyHPA.Name
			legacyHPA.Spec.ScaleTargetRef.Kind = tc.legacyKind
			legacyHPA.Spec.MaxReplicas = 2
			cl := testutils.NewTestClientBuilder().WithObjects(legacyHPA).Build()
			operator := New(cl, cl.Scheme())

			_, err := operator.Sync(t.Context(), logr.Discard(), pcs,
				&pcssync.State{ExpectedReplicaIndices: []int{0}})
			require.NoError(t, err)

			var persisted autoscalingv2.HorizontalPodAutoscaler
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(legacyHPA), &persisted))
			assert.Equal(t, tc.legacyKind, persisted.Spec.ScaleTargetRef.Kind)
			assert.EqualValues(t, 3, persisted.Spec.MaxReplicas)
			require.NoError(t, cl.Get(t.Context(), client.ObjectKey{Namespace: pcs.Namespace, Name: tc.newName}, &persisted))
			assert.Equal(t, tc.newKind, persisted.Spec.ScaleTargetRef.Kind)
			assert.Equal(t, legacyHPA.Name, persisted.Spec.ScaleTargetRef.Name)
		})
	}
}

func TestReuseExistingHPANamesWithOccupiedPreferredName(t *testing.T) {
	t.Parallel()

	expected := hpaInfo{
		objectKey:               client.ObjectKey{Name: "test-pcs-0-worker-c"},
		targetScaleResourceKind: constants.KindPodClique,
		targetScaleResourceName: "test-pcs-0-worker",
	}
	legacyHPA := autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: expected.objectKey.Name},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				Kind: constants.KindPodClique,
				Name: "test-pcs-0-worker-c",
			},
		},
	}
	firstSync := []hpaInfo{expected}
	reuseExistingHPANames(firstSync, []autoscalingv2.HorizontalPodAutoscaler{legacyHPA})
	hashedName := hpaNameForTarget(expected.targetScaleResourceName, expected.targetScaleResourceKind, true)
	assert.Equal(t, hashedName, firstSync[0].objectKey.Name)

	hashedHPA := legacyHPA.DeepCopy()
	hashedHPA.Name = hashedName
	hashedHPA.Spec.ScaleTargetRef.Name = expected.targetScaleResourceName
	nextSync := []hpaInfo{expected}
	reuseExistingHPANames(nextSync, []autoscalingv2.HorizontalPodAutoscaler{*hashedHPA})
	assert.Equal(t, hashedName, nextSync[0].objectKey.Name)
}

func TestSyncPreservesHPATaskErrorCodes(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                      string
		failedMethod              testutils.ClientMethod
		hasExistingHPA            bool
		expectedPCSReplicaIndices []int
		wantErrorCode             grovecorev1beta1.ErrorCode
	}{
		{
			name:                      "create failure",
			failedMethod:              testutils.ClientMethodCreate,
			expectedPCSReplicaIndices: []int{0},
			wantErrorCode:             errCodeCreateOrPatchHPA,
		},
		{
			name:                      "patch failure",
			failedMethod:              testutils.ClientMethodPatch,
			hasExistingHPA:            true,
			expectedPCSReplicaIndices: []int{0},
			wantErrorCode:             errCodeCreateOrPatchHPA,
		},
		{
			name:           "delete failure",
			failedMethod:   testutils.ClientMethodDelete,
			hasExistingHPA: true,
			wantErrorCode:  errCodeDeleteHPAs,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("worker").
						WithScaleConfig(ptr.To(int32(1)), 3).
						Build(),
				).
				Build()
			hpa := hpaForPCSReplica(pcs, 0)
			hpa.Spec.MaxReplicas = 2 // Ensure the retained HPA requires a patch.

			taskError := apierrors.NewServiceUnavailable("HPA operation failed")
			clientBuilder := testutils.NewTestClientBuilder().
				RecordErrorForObjects(tc.failedMethod, taskError, client.ObjectKeyFromObject(hpa))
			if tc.hasExistingHPA {
				clientBuilder.WithObjects(hpa)
			}
			cl := clientBuilder.Build()
			operator := New(cl, cl.Scheme())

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

func TestDeletePropagatesHPADeletionError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).Build()
	deleteError := apierrors.NewServiceUnavailable("HPA deletion failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodDeleteAll,
			client.ObjectKey{Namespace: pcs.Namespace},
			autoscalingv2.SchemeGroupVersion.WithKind("HorizontalPodAutoscaler"),
			nil,
			deleteError,
		).
		Build()

	err := New(cl, cl.Scheme()).Delete(t.Context(), logr.Discard(), pcs.ObjectMeta)

	var deletionError *groveerr.GroveError
	require.ErrorAs(t, err, &deletionError)
	assert.Equal(t, errCodeDeleteHPAs, deletionError.Code)
	assert.Equal(t, component.OperationDelete, deletionError.Operation)
	assert.ErrorIs(t, deletionError.Cause, deleteError)
}

func TestBuildResource(t *testing.T) {
	tests := []struct {
		name                string
		hpaInfo             hpaInfo
		expectedMinReplicas int32
		expectedMaxReplicas int32
	}{
		{
			name: "Sets HPA spec from scaleConfig",
			hpaInfo: hpaInfo{
				targetScaleResourceKind: constants.KindPodClique,
				targetScaleResourceName: "test-resource",
				scaleConfig: grovecorev1beta1.AutoScalingConfig{
					MinReplicas: ptr.To(int32(2)),
					MaxReplicas: 5,
				},
			},
			expectedMinReplicas: 2,
			expectedMaxReplicas: 5,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &_resource{}
			pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).Build()
			hpa := &autoscalingv2.HorizontalPodAutoscaler{}

			// This would normally be set by the scheme, but for testing we can skip it
			err := r.buildResource(pcs, hpa, tt.hpaInfo)

			// We expect an error due to missing scheme, but we can still check the spec
			var referenceError *groveerr.GroveError
			require.ErrorAs(t, err, &referenceError)
			assert.Equal(t, errCodeSetControllerReference, referenceError.Code)
			assert.Equal(t, component.OperationSync, referenceError.Operation)
			assert.NotNil(t, referenceError.Cause)
			assert.Equal(t, tt.expectedMinReplicas, *hpa.Spec.MinReplicas,
				"MinReplicas should be correctly set")
			assert.Equal(t, tt.expectedMaxReplicas, hpa.Spec.MaxReplicas,
				"MaxReplicas should be correctly set")
			assert.Equal(t, tt.hpaInfo.targetScaleResourceKind, hpa.Spec.ScaleTargetRef.Kind,
				"ScaleTargetRef Kind should be correctly set")
			assert.Equal(t, tt.hpaInfo.targetScaleResourceName, hpa.Spec.ScaleTargetRef.Name,
				"ScaleTargetRef Name should be correctly set")
		})
	}
}

func hpaForPCSReplica(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) *autoscalingv2.HorizontalPodAutoscaler {
	targetName := apicommon.GeneratePodCliqueName(
		apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex},
		"worker",
	)
	hpaName := targetName + "-c"
	return &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      hpaName,
			Namespace: pcs.Namespace,
			Labels:    getLabels(pcs.Name, hpaName, pcsReplicaIndex),
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(
					pcs, grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueSet"),
				),
			},
		},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
				Kind:       constants.KindPodClique,
				Name:       targetName,
			},
			MinReplicas: new(int32(1)),
			MaxReplicas: 3,
		},
	}
}

// TestBuildResourceMetrics checks that an empty metrics list is set to the API server default and
// that explicit metrics are kept.
func TestBuildResourceMetrics(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	r := &_resource{scheme: scheme}
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).Build()
	memoryMetrics := []autoscalingv2.MetricSpec{{
		Type: autoscalingv2.ResourceMetricSourceType,
		Resource: &autoscalingv2.ResourceMetricSource{
			Name:   corev1.ResourceMemory,
			Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: ptr.To(int32(60))},
		},
	}}

	hpa := emptyHPA(client.ObjectKey{Namespace: "default", Name: "test-hpa"})
	require.NoError(t, r.buildResource(pcs, hpa, hpaInfo{scaleConfig: grovecorev1beta1.AutoScalingConfig{MinReplicas: ptr.To(int32(1)), MaxReplicas: 3}}))
	assert.Equal(t, defaultMetrics(), hpa.Spec.Metrics)

	hpa = emptyHPA(client.ObjectKey{Namespace: "default", Name: "test-hpa"})
	require.NoError(t, r.buildResource(pcs, hpa, hpaInfo{scaleConfig: grovecorev1beta1.AutoScalingConfig{MinReplicas: ptr.To(int32(1)), MaxReplicas: 3, Metrics: memoryMetrics}}))
	assert.Equal(t, memoryMetrics, hpa.Spec.Metrics)
}

// TestCreateOrUpdateHPADoesNotPatchServerDefaultedMetrics checks that an unchanged HPA whose
// metrics were filled in by the API server is not patched again on every sync.
func TestCreateOrUpdateHPADoesNotPatchServerDefaultedMetrics(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	require.NoError(t, autoscalingv2.AddToScheme(scheme))
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", pcsUID).Build()
	info := hpaInfo{
		replicaIndex:            0,
		objectKey:               client.ObjectKey{Namespace: "default", Name: "test-pcs-0-frontend"},
		targetScaleResourceKind: constants.KindPodClique,
		targetScaleResourceName: "test-pcs-0-frontend",
		scaleConfig:             grovecorev1beta1.AutoScalingConfig{MinReplicas: ptr.To(int32(1)), MaxReplicas: 3},
	}
	// The HPA as the API server stores it after creating it with no metrics.
	stored := emptyHPA(info.objectKey)
	require.NoError(t, (&_resource{scheme: scheme}).buildResource(pcs, stored, info))
	stored.Spec.Metrics = []autoscalingv2.MetricSpec{{
		Type: autoscalingv2.ResourceMetricSourceType,
		Resource: &autoscalingv2.ResourceMetricSource{
			Name:   corev1.ResourceCPU,
			Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: ptr.To(int32(80))},
		},
	}}
	patches := 0
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(stored).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			patches++
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	r := &_resource{client: cl, scheme: scheme}

	for range 2 {
		require.NoError(t, r.doCreateOrUpdateHPA(context.Background(), logr.Discard(), pcs, info))
	}
	assert.Zero(t, patches)
}
