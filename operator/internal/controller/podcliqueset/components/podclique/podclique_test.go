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

package podclique

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pgmcomponent "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podgangmap"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/mnnvl"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/tools/record"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testPCSName      = "coyote"
	testPCSNamespace = "cobalt-ns"
)

// TestBuildResourcePreservesUnreconciledPriorGeneration verifies that building a child retains its pending prior
// revision.
func TestBuildResourcePreservesUnreconciledPriorGeneration(t *testing.T) {
	t.Parallel()
	template := testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(4).WithMinAvailable(1).WithPodSpec(corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "old"}}}).Build()
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").WithReplicas(3).WithPodCliqueSetGenerationHash(new("S0")).WithPodCliqueTemplateSpec(template).Build()
	child := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: "pcs-1-worker", Namespace: "default"}}
	r := _resource{scheme: groveclientscheme.Scheme}
	build := func(c *grovecorev1beta1.PodClique, index int, exists bool) {
		require.NoError(t, r.buildResource(logr.Discard(), pcs, index, exists, nil, c))
	}

	build(child, 1, false)
	assert.Equal(t, "S0", child.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	require.Nil(t, child.Status.CurrentPodCliqueSetGenerationHash)
	sourceS0 := child.DeepCopy()
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(true), CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0, Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 0}}}}
	pcs.Status.CurrentGenerationHash = new("S1")
	pcs.Spec.Template.Cliques[0].Spec.MinAvailable = new(int32(2))
	pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "new"

	build(child, 1, true)
	assert.Equal(t, sourceS0.Spec, child.Spec, "S0 creation must not become S1 after its first status write failed")
	assert.Equal(t, "S0", child.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	require.Nil(t, child.Status.CurrentPodCliqueSetGenerationHash)
	fresh := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: "pcs-2-worker", Namespace: "default"}}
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
			child := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("pcs-%d-worker", tc.index), Namespace: "default", Labels: map[string]string{apicommon.LabelPodTemplateHash: "old-template", apicommon.LabelPodCliqueSetGenerationHash: tc.marker}},
				Spec:   grovecorev1beta1.PodCliqueSpec{Replicas: 7, MinAvailable: new(int32(1)), PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "old"}}}},
				Status: grovecorev1beta1.PodCliqueStatus{CurrentPodCliqueSetGenerationHash: tc.statusHash}}
			before := child.DeepCopy()
			r := _resource{scheme: groveclientscheme.Scheme}
			require.NoError(t, r.buildResource(logr.Discard(), pcs, tc.index, tc.exists, nil, child))
			assert.Equal(t, tc.wantMarker, child.Labels[apicommon.LabelPodCliqueSetGenerationHash])
			if tc.wantMarker == "" {
				assert.NotContains(t, child.Labels, apicommon.LabelPodCliqueSetGenerationHash)
			}
			assert.Equal(t, before.Status, child.Status, "spec writer must not change reconciled status")
			require.Len(t, child.OwnerReferences, 1)
			assert.NotEmpty(t, child.Finalizers)
			if tc.wantPreserved {
				assert.Equal(t, before.Spec, child.Spec)
				assert.Equal(t, "old-template", child.Labels[apicommon.LabelPodTemplateHash])
			} else {
				assert.Equal(t, int32(2), *child.Spec.MinAvailable)
				assert.Equal(t, "new", child.Spec.PodSpec.Containers[0].Image)
				assert.NotEqual(t, "old-template", child.Labels[apicommon.LabelPodTemplateHash])
				if tc.exists {
					assert.Equal(t, int32(7), child.Spec.Replicas, "retain autoscaled replicas")
				} else {
					assert.Equal(t, int32(4), child.Spec.Replicas)
				}
			}
		})
	}
}

func TestBuildResourceReportsMissingTemplate(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder(
		testPCSName, testPCSNamespace, uuid.NewUUID(),
	).WithStandaloneClique("howl").Build()
	pclq := testutils.NewPodCliqueBuilder(
		pcs.Name, pcs.UID, "missing", pcs.Namespace, 0,
	).Build()
	originalPCLQ := pclq.DeepCopy()
	r := _resource{scheme: groveclientscheme.Scheme}

	err := r.buildResource(logr.Discard(), pcs, 0, false, nil, pclq)

	var templateError *groveerr.GroveError
	require.ErrorAs(t, err, &templateError)
	assert.Equal(t, errCodePodCliqueTemplateNotFound, templateError.Code)
	assert.Equal(t, component.OperationSync, templateError.Operation)
	assert.Nil(t, templateError.Cause)
	assert.Equal(t, originalPCLQ, pclq)
}

func TestBuildResourceReportsControllerReferenceError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder(
		testPCSName, testPCSNamespace, uuid.NewUUID(),
	).
		WithPodCliqueSetGenerationHash(new("current-generation")).
		WithStandaloneClique("howl").
		Build()
	pclq := testutils.NewPodCliqueBuilder(
		pcs.Name, "other-pcs-uid", "howl", pcs.Namespace, 0,
	).WithOptions(func(pclq *grovecorev1beta1.PodClique) {
		pclq.OwnerReferences[0].Name = "other-pcs"
	}).Build()
	originalPCLQ := pclq.DeepCopy()
	r := _resource{scheme: groveclientscheme.Scheme}

	err := r.buildResource(logr.Discard(), pcs, 0, true, nil, pclq)

	var referenceError *groveerr.GroveError
	require.ErrorAs(t, err, &referenceError)
	assert.Equal(t, errCodeSetControllerReference, referenceError.Code)
	assert.Equal(t, component.OperationSync, referenceError.Operation)
	assert.NotNil(t, referenceError.Cause)
	assert.Equal(t, originalPCLQ, pclq)
}

func TestGetExistingResourceNames(t *testing.T) {
	testCases := []struct {
		description                 string
		pcsReplicas                 int32
		podCliqueTemplateNames      []string
		podCliqueNamesNotOwnedByPCS []string
		expectedPodCliqueNames      []string
		listErr                     *apierrors.StatusError
		expectedErr                 *groveerr.GroveError
	}{
		{
			description:            "PodCliqueSet has zero replicas and one PodClique",
			pcsReplicas:            0,
			podCliqueTemplateNames: []string{"howl"},
			expectedPodCliqueNames: []string{},
		},
		{
			description:            "PodCliqueSet has one replica and two PodCliques",
			pcsReplicas:            1,
			podCliqueTemplateNames: []string{"howl", "grin"},
			expectedPodCliqueNames: []string{"coyote-0-howl", "coyote-0-grin"},
		},
		{
			description:            "PodCliqueSet has two replicas and two PodCliques",
			pcsReplicas:            3,
			podCliqueTemplateNames: []string{"howl", "grin"},
			expectedPodCliqueNames: []string{"coyote-0-howl", "coyote-0-grin", "coyote-1-howl", "coyote-1-grin", "coyote-2-howl", "coyote-2-grin"},
		},
		{
			description:                 "PodCliqueSet has two replicas and two PodCliques with one not owned by the PodCliqueSet",
			pcsReplicas:                 2,
			podCliqueTemplateNames:      []string{"howl"},
			podCliqueNamesNotOwnedByPCS: []string{"bandit"},
			expectedPodCliqueNames:      []string{"coyote-0-howl", "coyote-1-howl"},
		},
		{
			description:            "should return error when list fails",
			pcsReplicas:            2,
			podCliqueTemplateNames: []string{"howl"},
			listErr:                testutils.TestAPIInternalErr,
			expectedErr: &groveerr.GroveError{
				Code:      errCodeListPodCliques,
				Cause:     testutils.TestAPIInternalErr,
				Operation: component.OperationGetExistingResourceNames,
			},
		},
	}

	t.Parallel()
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			t.Parallel()
			// Create a PodCliqueSet with the specified number of replicas and PodCliques
			pcsBuilder := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
				WithPodCliqueSetGenerationHash(new("current-generation")).
				WithReplicas(tc.pcsReplicas).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder))
			for _, pclqTemplateName := range tc.podCliqueTemplateNames {
				pcsBuilder.WithPodCliqueParameters(pclqTemplateName, 1, nil)
			}
			pcs := pcsBuilder.Build()
			// Create existing objects
			existingObjects := createExistingPodCliquesFromPCS(pcs, tc.podCliqueNamesNotOwnedByPCS)
			// Create a fake client with PodCliques. The list-error record is keyed by the list object's
			// GVK (PodCliqueList), which is what the typed PodCliqueList List call resolves to.
			cl := testutils.CreateFakeClientForObjectsMatchingLabels(nil, tc.listErr, pcs.Namespace, grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueList"), getPodCliqueSelectorLabels(pcs.ObjectMeta), existingObjects...)
			operator := New(cl, groveclientscheme.Scheme, record.NewFakeRecorder(10))
			actualPCLQNames, err := operator.GetExistingResourceNames(context.Background(), logr.Discard(), pcs.ObjectMeta)
			if tc.expectedErr == nil {
				assert.NoError(t, err)
				assert.ElementsMatch(t, tc.expectedPodCliqueNames, actualPCLQNames)
			} else {
				testutils.AssertGroveError(t, tc.expectedErr, err)
			}
		})
	}
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder(
		testPCSName, testPCSNamespace, uuid.NewUUID(),
	).Build()

	terminatingPCLQ := testutils.NewPodCliqueBuilder(
		pcs.Name, pcs.UID, "howl", pcs.Namespace, 1,
	).WithOptions(testutils.WithPCLQTerminating()).Build()

	missingIndexPCLQ := testutils.NewPodCliqueBuilder(
		pcs.Name, pcs.UID, "howl", pcs.Namespace, 1,
	).WithOptions(func(pclq *grovecorev1beta1.PodClique) {
		delete(pclq.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
	}).Build()

	malformedIndexPCLQ := testutils.NewPodCliqueBuilder(
		pcs.Name, pcs.UID, "howl", pcs.Namespace, 1,
	).WithLabels(map[string]string{
		apicommon.LabelPodCliqueSetReplicaIndex: "invalid",
	}).Build()

	previousOwnerPCLQ := testutils.NewPodCliqueBuilder(
		pcs.Name, "previous-pcs-uid", "howl", pcs.Namespace, 1,
	).WithOptions(func(pclq *grovecorev1beta1.PodClique) {
		delete(pclq.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
	}).Build()

	nonControllerPCLQ := testutils.NewPodCliqueBuilder(
		pcs.Name, pcs.UID, "howl", pcs.Namespace, 1,
	).WithOptions(func(pclq *grovecorev1beta1.PodClique) {
		pclq.OwnerReferences[0].Controller = ptr.To(false)
	}).Build()

	pcsgOwnedPCLQ := testutils.NewPCSGPodCliqueBuilder(
		"coyote-1-decode-0-worker", pcs.Namespace, pcs.Name,
		"coyote-1-decode", 1, 0,
	).WithOwnerReference(
		apiconstants.KindPodCliqueScalingGroup, "coyote-1-decode", "pcsg-uid",
	).WithOptions(func(pclq *grovecorev1beta1.PodClique) {
		pclq.OwnerReferences[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.String()
		delete(pclq.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
	}).Build()

	testCases := []struct {
		name                                        string
		pclqs                                       []client.Object
		wantPCSReplicaIndicesWithRemainingResources []int
		wantErrorCode                               grovecorev1beta1.ErrorCode
	}{
		{
			name: "no PodCliques",
		},
		{
			name: "returns sorted requested indices without duplicates",
			pclqs: []client.Object{
				testutils.NewPodCliqueBuilder(
					pcs.Name, pcs.UID, "howl", pcs.Namespace, 4,
				).Build(),
				testutils.NewPodCliqueBuilder(
					pcs.Name, pcs.UID, "howl", pcs.Namespace, 1,
				).Build(),
				testutils.NewPodCliqueBuilder(
					pcs.Name, pcs.UID, "grin", pcs.Namespace, 1,
				).Build(),
				testutils.NewPodCliqueBuilder(
					pcs.Name, pcs.UID, "howl", pcs.Namespace, 3,
				).Build(),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1, 4},
		},
		{
			name:  "terminating PodClique remains present",
			pclqs: []client.Object{terminatingPCLQ},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name:          "missing replica index prevents confirmation",
			pclqs:         []client.Object{missingIndexPCLQ},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name:          "malformed replica index prevents confirmation",
			pclqs:         []client.Object{malformedIndexPCLQ},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name:  "excludes previous PCS owner before validating labels",
			pclqs: []client.Object{previousOwnerPCLQ},
		},
		{
			name:  "excludes non-controller owner reference",
			pclqs: []client.Object{nonControllerPCLQ},
		},
		{
			name:  "excludes PCSG-owned PodClique before validating labels",
			pclqs: []client.Object{pcsgOwnedPCLQ},
		},
		{
			name: "excludes another namespace",
			pclqs: []client.Object{
				testutils.NewPodCliqueBuilder(
					pcs.Name, pcs.UID, "howl", "other-namespace", 1,
				).Build(),
			},
		},
		{
			name: "excludes another component",
			pclqs: []client.Object{
				testutils.NewPodCliqueBuilder(
					pcs.Name, pcs.UID, "howl", pcs.Namespace, 1,
				).WithLabels(map[string]string{
					apicommon.LabelComponentKey: apicommon.LabelComponentNamePodGang,
				}).Build(),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := testutils.NewTestClientBuilder().WithObjects(tc.pclqs...).Build()
			operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsToObserve := pcs.DeepCopy()
			originalPCS := pcsToObserve.DeepCopy()
			pcsReplicaIndices := []int{4, 0, 1, 4}
			originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

			pclqsBeforeObservation := &grovecorev1beta1.PodCliqueList{}
			require.NoError(t, cl.List(t.Context(), pclqsBeforeObservation))

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsToObserve, pcsReplicaIndices,
			)

			pclqsAfterObservation := &grovecorev1beta1.PodCliqueList{}
			require.NoError(t, cl.List(t.Context(), pclqsAfterObservation))
			assert.Equal(t, pclqsBeforeObservation, pclqsAfterObservation)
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

			pcs := testutils.NewPodCliqueSetBuilder(
				testPCSName, testPCSNamespace, uuid.NewUUID(),
			).Build()
			cl := testutils.NewTestClientBuilder().
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueList"),
					nil,
					apierrors.NewServiceUnavailable("PodClique list must not be called"),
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

	pcs := testutils.NewPodCliqueSetBuilder(
		testPCSName, testPCSNamespace, uuid.NewUUID(),
	).Build()
	listError := apierrors.NewServiceUnavailable("PodClique list failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueList"),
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
	assert.Equal(t, errCodeListPodCliques, observationError.Code)
	assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
	assert.ErrorIs(t, observationError.Cause, listError)
	assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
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
			listError:            apierrors.NewServiceUnavailable("PodClique list failed"),
			wantErrorCode:        errCodeListPodCliques,
		},
		{
			name:                 "grouping failure",
			pcsReplicaIndexLabel: "invalid",
			wantErrorCode:        errCodeGroupPodCliquesByPCSReplicaIndex,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder(
				testPCSName, testPCSNamespace, uuid.NewUUID(),
			).Build()
			pclq := testutils.NewPodCliqueBuilder(
				pcs.Name, pcs.UID, "howl", pcs.Namespace, 0,
			).WithLabels(map[string]string{
				apicommon.LabelPodCliqueSetReplicaIndex: tc.pcsReplicaIndexLabel,
			}).Build()
			cl := testutils.NewTestClientBuilder().
				WithObjects(pclq).
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueList"),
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

func TestSyncPreservesPodCliqueTaskErrorCodes(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                      string
		failedMethod              testutils.ClientMethod
		hasExistingPCLQ           bool
		expectedPCSReplicaIndices []int
		scaleInPCSReplicaIndices  []int
		wantErrorCode             grovecorev1beta1.ErrorCode
	}{
		{
			name:                      "create failure",
			failedMethod:              testutils.ClientMethodCreate,
			expectedPCSReplicaIndices: []int{0},
			wantErrorCode:             errCodeCreateOrPatchPodClique,
		},
		{
			name:                      "patch failure",
			failedMethod:              testutils.ClientMethodPatch,
			hasExistingPCLQ:           true,
			expectedPCSReplicaIndices: []int{0},
			wantErrorCode:             errCodeCreateOrPatchPodClique,
		},
		{
			name:                     "delete failure",
			failedMethod:             testutils.ClientMethodDelete,
			hasExistingPCLQ:          true,
			scaleInPCSReplicaIndices: []int{0},
			wantErrorCode:            errCodeDeletePodCliques,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder(
				testPCSName, testPCSNamespace, uuid.NewUUID(),
			).
				WithPodCliqueSetGenerationHash(new("current-generation")).
				WithPodCliqueTemplateSpec(
					testutils.NewPodCliqueTemplateSpecBuilder("howl").
						WithReplicas(3).
						WithMinAvailable(2).
						Build(),
				).
				Build()
			pclq := testutils.NewPodCliqueBuilder(
				pcs.Name, pcs.UID, "howl", pcs.Namespace, 0,
			).
				WithReplicas(3).
				WithMinAvailable(1).
				Build()

			taskError := apierrors.NewServiceUnavailable("PodClique operation failed")
			clientBuilder := testutils.NewTestClientBuilder().
				RecordErrorForObjects(
					tc.failedMethod, taskError, client.ObjectKeyFromObject(pclq),
				)
			if tc.hasExistingPCLQ {
				clientBuilder.WithObjects(pclq)
			}
			cl := clientBuilder.Build()
			operator := New(cl, cl.Scheme(), record.NewFakeRecorder(10))

			result, err := operator.Sync(
				t.Context(), logr.Discard(), pcs,
				&pcssync.State{
					ExpectedReplicaIndices: tc.expectedPCSReplicaIndices,
					ScaleInReplicaIndices:  tc.scaleInPCSReplicaIndices,
				},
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

func TestSyncUsesSparseReplicaIndices(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
		WithPodCliqueSetGenerationHash(new("current-generation")).
		WithReplicas(3).
		WithStandaloneClique("howl").
		Build()
	existingPCLQs := []client.Object{
		testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "howl", pcs.Namespace, 0).Build(),
		testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "howl", pcs.Namespace, 1).Build(),
		testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "howl", pcs.Namespace, 4).Build(),
	}
	cl := testutils.NewTestClientBuilder().WithObjects(existingPCLQs...).Build()
	operator := New(cl, groveclientscheme.Scheme, record.NewFakeRecorder(10))
	state := &pcssync.State{
		ExpectedReplicaIndices: []int{0, 2, 4},
		ScaleInReplicaIndices:  []int{1},
	}

	result, err := operator.Sync(context.Background(), logr.Discard(), pcs, state)

	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{}, result)
	pclqs := getExistingPodCliques(t, cl, pcs.ObjectMeta)
	pclqNames := make([]string, 0, len(pclqs))
	for _, pclq := range pclqs {
		pclqNames = append(pclqNames, pclq.Name)
	}
	assert.ElementsMatch(t, []string{"coyote-0-howl", "coyote-2-howl", "coyote-4-howl"}, pclqNames)

	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs, []int{0, 1, 2, 4},
	)
	require.NoError(t, err)
	assert.Equal(t, []int{0, 2, 4}, pcsReplicaIndicesWithRemainingResources)

	assert.Equal(t, []int{0, 2, 4}, state.ExpectedReplicaIndices)
	assert.Equal(t, []int{1}, state.ScaleInReplicaIndices)
}

// TestSyncUpdatesStandaloneTemplateAfterScaleToZero covers the component-level failure in #917:
// an empty PodGangMap must not prevent an idle standalone PodClique from adopting a new template.
func TestSyncUpdatesStandaloneTemplateAfterScaleToZero(t *testing.T) {
	ctx := context.Background()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
		WithStandaloneCliqueReplicas("frontend", 1).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}).
		WithScalingGroupConfig("decode", []string{"worker"}, 1, 1).
		WithPodCliqueSetGenerationHash(ptr.To("old-generation")).Build()
	frontendTemplate := pcs.Spec.Template.Cliques[0]
	frontendTemplate.Spec.PodSpec.Containers = []corev1.Container{{Name: "frontend", Image: "frontend:old"}}
	pclq := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "frontend", pcs.Namespace, 0).Build()
	pclq.UID = uuid.NewUUID()
	pclq.Spec.PodSpec = *frontendTemplate.Spec.PodSpec.DeepCopy()
	originalUID := pclq.UID
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(pcs.Name+"-0-decode", pcs.Namespace, pcs.Name, 0).
		WithReplicas(1).WithOwnerReference(apiconstants.KindPodCliqueSet, pcs.Name, pcs.UID).Build()
	cl := testutils.CreateDefaultFakeClient([]client.Object{pcs, pclq, pcsg})
	pgmOperator := pgmcomponent.New(cl, groveclientscheme.Scheme, clocktesting.NewFakeClock(time.Unix(0, 1000)))
	pclqOperator := New(cl, groveclientscheme.Scheme, record.NewFakeRecorder(20))
	state := &pcssync.State{ExpectedReplicaIndices: []int{0}}
	pgmKey := client.ObjectKey{Namespace: pcs.Namespace, Name: pcs.Name + "-0"}
	pgm := &grovecorev1beta1.PodGangMap{}
	syncMap := func() {
		t.Helper()
		_, err := pgmOperator.Sync(ctx, logr.Discard(), pcs, state)
		require.NoError(t, err)
		require.NoError(t, cl.Get(ctx, pgmKey, pgm))
	}
	syncClique := func() {
		t.Helper()
		_, err := pclqOperator.Sync(ctx, logr.Discard(), pcs, state)
		require.NoError(t, err)
		require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(pclq), pclq))
	}
	syncMap()
	require.NotEmpty(t, pgm.Spec.Entries)
	syncClique()

	// Scale the live components, as an autoscaler does, while retaining the standalone PodClique.
	pclq.Spec.Replicas = 0
	pcsg.Spec.Replicas = 0
	require.NoError(t, cl.Update(ctx, pclq))
	require.NoError(t, cl.Update(ctx, pcsg))
	syncMap()
	require.Empty(t, pgm.Spec.Entries)

	frontendTemplate.Spec.PodSpec.Containers[0].Image = "frontend:new"
	pcs.Status.CurrentGenerationHash = ptr.To("new-generation")
	syncMap()
	require.Empty(t, pgm.Spec.Entries)
	syncClique()
	assert.Equal(t, originalUID, pclq.UID)
	assert.Zero(t, pclq.Spec.Replicas, "a template update must not undo scale-to-zero")
	assert.Equal(t, "frontend:new", pclq.Spec.PodSpec.Containers[0].Image)

	// Waking the components rebuilds the anchor from the live counts and retains the new template.
	pclq.Spec.Replicas = 1
	pcsg.Spec.Replicas = 1
	require.NoError(t, cl.Update(ctx, pclq))
	require.NoError(t, cl.Update(ctx, pcsg))
	syncMap()
	anchor := testutils.EntryByRole(pgm.Spec.Entries, grovecorev1beta1.PodGangEntryRoleAnchor)
	require.Equal(t, grovecorev1beta1.PodGangEntryRoleAnchor, anchor.Role)
	assert.Equal(t, int32(1), anchor.PodCliques["frontend"])
	assert.Equal(t, []int32{0}, anchor.PCSGReplicaIndices["decode"])
	assert.Equal(t, "new-generation", anchor.PodCliqueSetGenerationHash)
	syncClique()
	assert.Equal(t, originalUID, pclq.UID)
	assert.Equal(t, int32(1), pclq.Spec.Replicas)
	assert.Equal(t, "frontend:new", pclq.Spec.PodSpec.Containers[0].Image)
}

func TestDeletePropagatesPodCliqueListError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder(
		testPCSName, testPCSNamespace, uuid.NewUUID(),
	).Build()
	listError := apierrors.NewServiceUnavailable("PodClique list failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueList"),
			nil,
			listError,
		).
		Build()

	err := New(cl, cl.Scheme(), record.NewFakeRecorder(10)).
		Delete(t.Context(), logr.Discard(), pcs.ObjectMeta)

	var deletionError *groveerr.GroveError
	require.ErrorAs(t, err, &deletionError)
	assert.Equal(t, errCodeListPodCliques, deletionError.Code)
	assert.Equal(t, component.OperationGetExistingResourceNames, deletionError.Operation)
	assert.ErrorIs(t, deletionError.Cause, listError)
}

func TestDelete(t *testing.T) {
	testCases := []struct {
		description           string
		numExistingPodCliques int
		deleteError           *apierrors.StatusError
		expectedError         *groveerr.GroveError
	}{
		{
			description:           "no-op when there are no existing PodCliques",
			numExistingPodCliques: 0,
			expectedError:         nil,
		},
		{
			description:           "successfully delete all existing PodCliques",
			numExistingPodCliques: 2,
			expectedError:         nil,
		},
		{
			description:           "error when deleting existing PodCliques",
			numExistingPodCliques: 2,
			deleteError:           testutils.TestAPIInternalErr,
			expectedError: &groveerr.GroveError{
				Code:      errCodeDeletePodCliques,
				Cause:     testutils.TestAPIInternalErr,
				Operation: component.OperationDelete,
			},
		},
	}

	t.Parallel()
	pcsObjMeta := metav1.ObjectMeta{
		Name:      testPCSName,
		Namespace: testPCSNamespace,
		UID:       uuid.NewUUID(),
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			t.Parallel()
			existingPodCliques := createDefaultPodCliques(pcsObjMeta, "howl", tc.numExistingPodCliques)
			// Create a fake client with PodCliques
			cl := testutils.CreateFakeClientForObjectsMatchingLabels(tc.deleteError, nil, testPCSNamespace, grovecorev1beta1.SchemeGroupVersion.WithKind("PodClique"), getPodCliqueSelectorLabels(pcsObjMeta), existingPodCliques...)
			operator := New(cl, groveclientscheme.Scheme, record.NewFakeRecorder(10))
			err := operator.Delete(context.Background(), logr.Discard(), pcsObjMeta)
			if tc.expectedError != nil {
				testutils.AssertGroveError(t, tc.expectedError, err)
			} else {
				assert.NoError(t, err)
				podCliquesPostDelete := getExistingPodCliques(t, cl, pcsObjMeta)
				assert.Empty(t, podCliquesPostDelete)
			}
		})
	}
}

func TestBuildResource_MNNVLInjection(t *testing.T) {
	tests := []struct {
		description                         string
		pcsAnnotations                      map[string]string
		cliqueAnnotations                   map[string]string
		containers                          []corev1.Container
		initContainers                      []corev1.Container
		expectedContainersWithClaims        []string
		expectedContainersWithoutClaims     []string
		expectedInitContainersWithClaims    []string
		expectedInitContainersWithoutClaims []string
		expectPodLevelClaim                 bool
		expectedRCTName                     string
	}{
		{
			description: "MNNVL enabled with GPU container injects claims",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			containers: []corev1.Container{
				{
					Name: "gpu-worker",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("8"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{"gpu-worker"},
			expectedContainersWithoutClaims: []string{},
			expectPodLevelClaim:             true,
			expectedRCTName:                 "coyote-0-default",
		},
		{
			description:    "MNNVL not enabled does not inject claims",
			pcsAnnotations: nil,
			containers: []corev1.Container{
				{
					Name: "gpu-worker",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("8"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{},
			expectedContainersWithoutClaims: []string{"gpu-worker"},
			expectPodLevelClaim:             false,
		},
		{
			description: "MNNVL enabled but no GPU containers does not inject claims",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			containers: []corev1.Container{
				{
					Name: "cpu-only",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU: resource.MustParse("1"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{},
			expectedContainersWithoutClaims: []string{"cpu-only"},
			expectPodLevelClaim:             false,
		},
		{
			description: "MNNVL enabled with mixed GPU and non-GPU containers",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			containers: []corev1.Container{
				{
					Name: "gpu-worker",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("8"),
						},
					},
				},
				{
					Name: "sidecar",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU: resource.MustParse("1"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{"gpu-worker"},
			expectedContainersWithoutClaims: []string{"sidecar"},
			expectPodLevelClaim:             true,
		},
		{
			description: "MNNVL enabled with GPU in init container",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			initContainers: []corev1.Container{
				{
					Name: "init-gpu",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("1"),
						},
					},
				},
			},
			containers: []corev1.Container{
				{Name: "main"},
			},
			expectedContainersWithClaims:        []string{},
			expectedContainersWithoutClaims:     []string{"main"},
			expectedInitContainersWithClaims:    []string{"init-gpu"},
			expectedInitContainersWithoutClaims: []string{},
			expectPodLevelClaim:                 true,
		},
		{
			description: "MNNVL disabled explicitly does not inject claims",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: mnnvl.AnnotationMNNVLGroupOptOut,
			},
			containers: []corev1.Container{
				{
					Name: "gpu-worker",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("8"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{},
			expectedContainersWithoutClaims: []string{"gpu-worker"},
			expectPodLevelClaim:             false,
		},
		{
			description: "mnnvl-group on PCS — RCT name includes group",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "workers",
			},
			containers: []corev1.Container{
				{
					Name: "gpu-worker",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("8"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{"gpu-worker"},
			expectedContainersWithoutClaims: []string{},
			expectPodLevelClaim:             true,
			expectedRCTName:                 "coyote-0-workers",
		},
		{
			description: "mnnvl-group on clique overrides PCS auto-mnnvl",
			pcsAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "default",
			},
			cliqueAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "encoders",
			},
			containers: []corev1.Container{
				{
					Name: "gpu-worker",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("8"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{"gpu-worker"},
			expectedContainersWithoutClaims: []string{},
			expectPodLevelClaim:             true,
			expectedRCTName:                 "coyote-0-encoders",
		},
		{
			description: "mnnvl-group on clique only — no PCS annotation",
			cliqueAnnotations: map[string]string{
				mnnvl.AnnotationMNNVLGroup: "training",
			},
			containers: []corev1.Container{
				{
					Name: "gpu-worker",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							constants.GPUResourceName: resource.MustParse("8"),
						},
					},
				},
			},
			expectedContainersWithClaims:    []string{"gpu-worker"},
			expectedContainersWithoutClaims: []string{},
			expectPodLevelClaim:             true,
			expectedRCTName:                 "coyote-0-training",
		},
	}

	for _, tc := range tests {
		t.Run(tc.description, func(t *testing.T) {
			pcsReplica := 0
			pclqTemplateName := "worker"

			// Build PCS with the test case's containers
			pcsBuilder := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
				WithPodCliqueSetGenerationHash(new("current-generation")).
				WithReplicas(1).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithAnnotations(tc.pcsAnnotations)

			// Create PodCliqueTemplateSpec with containers and optional annotations
			pclqTemplateSpec := testutils.NewPodCliqueTemplateSpecBuilder(pclqTemplateName).
				WithAnnotations(tc.cliqueAnnotations).
				Build()
			pclqTemplateSpec.Spec.PodSpec.Containers = tc.containers
			pclqTemplateSpec.Spec.PodSpec.InitContainers = tc.initContainers
			pcsBuilder.WithPodCliqueTemplateSpec(pclqTemplateSpec)

			pcs := pcsBuilder.Build()

			// Create empty PodClique with matching name suffix
			pclqName := fmt.Sprintf("%s-%d-%s", testPCSName, pcsReplica, pclqTemplateName)
			pclq := &grovecorev1beta1.PodClique{
				ObjectMeta: metav1.ObjectMeta{
					Name:      pclqName,
					Namespace: testPCSNamespace,
				},
			}

			// Create operator and call buildResource
			operator := &_resource{
				client:        nil, // not needed for buildResource
				scheme:        groveclientscheme.Scheme,
				eventRecorder: record.NewFakeRecorder(10),
			}

			err := operator.buildResource(logr.Discard(), pcs, pcsReplica, false, nil, pclq)
			require.NoError(t, err)

			// Verify pod-level claims
			if tc.expectPodLevelClaim {
				require.Len(t, pclq.Spec.PodSpec.ResourceClaims, 1, "expected pod-level MNNVL claim")
				assert.Equal(t, mnnvl.MNNVLClaimName, pclq.Spec.PodSpec.ResourceClaims[0].Name)
				if tc.expectedRCTName != "" {
					require.NotNil(t, pclq.Spec.PodSpec.ResourceClaims[0].ResourceClaimTemplateName)
					assert.Equal(t, tc.expectedRCTName, *pclq.Spec.PodSpec.ResourceClaims[0].ResourceClaimTemplateName)
				}
			} else {
				assert.Empty(t, pclq.Spec.PodSpec.ResourceClaims, "expected no pod-level claims")
			}

			// Verify container claims
			withClaims, withoutClaims := triageContainersByMNNVLClaim(pclq.Spec.PodSpec.Containers)
			assert.ElementsMatch(t, tc.expectedContainersWithClaims, withClaims,
				"containers with MNNVL claims should match expected")
			assert.ElementsMatch(t, tc.expectedContainersWithoutClaims, withoutClaims,
				"containers without MNNVL claims should match expected")

			// Verify init container claims
			initWithClaims, initWithoutClaims := triageContainersByMNNVLClaim(pclq.Spec.PodSpec.InitContainers)
			assert.ElementsMatch(t, tc.expectedInitContainersWithClaims, initWithClaims,
				"init containers with MNNVL claims should match expected")
			assert.ElementsMatch(t, tc.expectedInitContainersWithoutClaims, initWithoutClaims,
				"init containers without MNNVL claims should match expected")
		})
	}
}

func TestBuildResource_StripsTopologyAnnotation(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
		WithPodCliqueSetGenerationHash(new("current-generation")).
		WithReplicas(1).
		WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithAnnotations(map[string]string{
					apiconstants.AnnotationTopologyName: "my-topology",
					"example.com/keep":                  "yes",
				}).
				Build(),
		).
		Build()

	pclq := &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s-0-worker", testPCSName),
			Namespace: testPCSNamespace,
		},
	}

	operator := &_resource{scheme: groveclientscheme.Scheme}
	err := operator.buildResource(logr.Discard(), pcs, 0, false, nil, pclq)
	require.NoError(t, err)
	require.NotNil(t, pclq.Annotations)
	assert.Equal(t, "yes", pclq.Annotations["example.com/keep"])
	_, hasTopologyAnnotation := pclq.Annotations[apiconstants.AnnotationTopologyName]
	assert.False(t, hasTopologyAnnotation)
}

// TestBuildResource_PreservesRevisionForReplicaNotUnderCoherentUpdate verifies that during a coherent
// update the new pod template is applied only to the replica under update, while every other replica keeps
// its running PodSpec and hash label so a pod recreated on it does not adopt the new revision.
func TestBuildResource_PreservesRevisionForReplicaNotUnderCoherentUpdate(t *testing.T) {
	const cliqueName = "worker"
	testCases := []struct {
		description     string
		coherentUpdate  bool
		pcsReplica      int
		expectPreserved bool
	}{
		{"a coherent update leaves a replica that is not under update on its running revision", true, 1, true},
		{"a coherent update rolls the replica that is under update to the new revision", true, 0, false},
		{"no update in progress applies the template to every replica", false, 1, false},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcsBuilder := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
				WithPodCliqueSetGenerationHash(new("current-generation")).
				WithReplicas(2).
				WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
				WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy})
			template := testutils.NewPodCliqueTemplateSpecBuilder(cliqueName).Build()
			template.Spec.PodSpec.Containers = []corev1.Container{{Name: "c", Image: "new"}}
			pcsBuilder.WithPodCliqueTemplateSpec(template)
			if tc.coherentUpdate {
				pcsBuilder.WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
					UpdateStartedAt:   metav1.Now(),
					CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
				})
			}
			pcs := pcsBuilder.Build()

			// An existing PodClique on the running (old) revision.
			pclq := &grovecorev1beta1.PodClique{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("%s-%d-%s", testPCSName, tc.pcsReplica, cliqueName),
					Namespace: testPCSNamespace,
					Labels:    map[string]string{apicommon.LabelPodTemplateHash: "old-hash"},
				},
				Spec: grovecorev1beta1.PodCliqueSpec{
					PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "old"}}},
				},
			}

			operator := &_resource{scheme: groveclientscheme.Scheme}

			err := operator.buildResource(logr.Discard(), pcs, tc.pcsReplica, true, nil, pclq)
			require.NoError(t, err)

			if tc.expectPreserved {
				assert.Equal(t, "old", pclq.Spec.PodSpec.Containers[0].Image, "PodSpec must keep the running revision")
				assert.Equal(t, "old-hash", pclq.Labels[apicommon.LabelPodTemplateHash], "hash label must keep the running revision")
			} else {
				assert.Equal(t, "new", pclq.Spec.PodSpec.Containers[0].Image, "PodSpec must adopt the new revision")
				assert.NotEqual(t, "old-hash", pclq.Labels[apicommon.LabelPodTemplateHash], "hash label must adopt the new revision")
			}
		})
	}
}

// TestBuildResource_DoesNotWriteStartsAfter asserts the controller treats StartsAfter as user-declared
// desired state and never writes it. A preserved replica keeps whatever StartsAfter it already carries, even
// a stale fully qualified value left by an older operator, since the controller does not reconcile the field
// (the per-pod init container derives startup ordering from the PodCliqueSet template).
func TestBuildResource_DoesNotWriteStartsAfter(t *testing.T) {
	const (
		leaderClique = "leader"
		workerClique = "worker"
		pcsReplica   = 1
	)
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
		WithPodCliqueSetGenerationHash(new("current-generation")).
		WithReplicas(2).
		WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeExplicit)).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}).
		WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
			UpdateStartedAt:   metav1.Now(),
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
		}).
		WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder(leaderClique).Build()).
		WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder(workerClique).WithStartsAfter([]string{leaderClique}).Build()).
		Build()

	// A preserved worker replica from an older operator still carries the resolved parent FQN.
	staleStartsAfter := []string{fmt.Sprintf("%s-%d-%s", testPCSName, pcsReplica, leaderClique)}
	pclq := &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s-%d-%s", testPCSName, pcsReplica, workerClique),
			Namespace: testPCSNamespace,
			Labels:    map[string]string{apicommon.LabelPodTemplateHash: "old-hash"},
		},
		Spec: grovecorev1beta1.PodCliqueSpec{StartsAfter: staleStartsAfter},
	}

	operator := &_resource{scheme: groveclientscheme.Scheme}

	// pcsReplica 1 is not the replica under update, so it is preserved. Reconcile twice; the controller must
	// leave StartsAfter untouched both times.
	for i := range 2 {
		err := operator.buildResource(logr.Discard(), pcs, pcsReplica, true, nil, pclq)
		require.NoError(t, err, "reconcile %d", i)
		assert.Equal(t, staleStartsAfter, pclq.Spec.StartsAfter, "reconcile %d", i)
	}
}

// TestCreateOrUpdatePCLQsDuringCoherentUpdate verifies that an existing PodClique of a replica that keeps its running
// revision keeps its spec and revision, and that a replica under update is built from spec.template.
func TestCreateOrUpdatePCLQsDuringCoherentUpdate(t *testing.T) {
	f := newCoherentUpdateFixture(t)
	leader0 := f.runningPCLQ("leader")
	worker0 := f.runningPCLQ("worker")
	cl := testutils.SetupFakeClient(f.pcs, f.oldRevision, f.newRevision, leader0, worker0)
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: record.NewFakeRecorder(20)}

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name, worker0.Name}, []int{0, 1}, []appsv1.ControllerRevision{*f.oldRevision, *f.newRevision}))

	get := func(cliqueName string, replica int) *grovecorev1beta1.PodClique {
		pclq := &grovecorev1beta1.PodClique{}
		name := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: f.pcs.Name, Replica: replica}, cliqueName)
		require.NoError(t, cl.Get(t.Context(), client.ObjectKey{Namespace: f.pcs.Namespace, Name: name}, pclq))
		return pclq
	}

	preserved := get("leader", 0)
	assert.Equal(t, leader0.Spec.PodSpec, preserved.Spec.PodSpec, "an existing PodClique of replica 0 keeps its spec")
	assert.Equal(t, f.oldRevision.Name, preserved.Labels[apicommon.LabelPodCliqueSetRevision])
	assert.Equal(t, "old-hash", preserved.Labels[apicommon.LabelPodTemplateHash])

	for _, cliqueName := range []string{"leader", "worker"} {
		updated := get(cliqueName, 1)
		assert.Equal(t, "new-image", updated.Spec.PodSpec.Containers[0].Image, "replica 1 is under update")
		assert.Equal(t, f.newRevision.Name, updated.Labels[apicommon.LabelPodCliqueSetRevision])
		assert.Equal(t, "new-generation", updated.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	}
}

// Once the update ends, nothing is preserved and every PodClique moves to the update revision.
func TestCreateOrUpdatePCLQsMovesToUpdateRevisionAfterUpdate(t *testing.T) {
	f := newCoherentUpdateFixture(t)
	f.pcs.Status.UpdateProgress.UpdateEndedAt = new(metav1.Now())
	leader0 := f.runningPCLQ("leader")
	cl := testutils.SetupFakeClient(f.pcs, f.oldRevision, f.newRevision, leader0)
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: record.NewFakeRecorder(20)}

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name}, []int{0}, []appsv1.ControllerRevision{*f.oldRevision, *f.newRevision}))

	for _, cliqueName := range []string{"leader", "worker"} {
		pclq := &grovecorev1beta1.PodClique{}
		name := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: f.pcs.Name, Replica: 0}, cliqueName)
		require.NoError(t, cl.Get(t.Context(), client.ObjectKey{Namespace: f.pcs.Namespace, Name: name}, pclq))
		assert.Equal(t, "new-image", pclq.Spec.PodSpec.Containers[0].Image)
		assert.Equal(t, f.newRevision.Name, pclq.Labels[apicommon.LabelPodCliqueSetRevision])
	}
}

// An existing PodClique of a replica that keeps its running revision is left unchanged when that revision no longer
// exists, instead of taking its labels and annotations from spec.template. The other replicas are still synced.
func TestCreateOrUpdatePCLQsLeavesPreservedPCLQUnchangedWhenRevisionIsMissing(t *testing.T) {
	f := newCoherentUpdateFixture(t)
	for _, clique := range f.pcs.Spec.Template.Cliques {
		clique.Labels = map[string]string{"version": "new"}
		clique.Annotations = map[string]string{"version": "new"}
	}
	leader0 := f.runningPCLQ("leader")
	worker0 := f.runningPCLQ("worker")
	// The old revision that replica 0 runs is deleted.
	cl := testutils.SetupFakeClient(f.pcs, f.newRevision, leader0, worker0)
	recorder := record.NewFakeRecorder(20)
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: recorder}
	get := func(cliqueName string, replica int) *grovecorev1beta1.PodClique {
		pclq := &grovecorev1beta1.PodClique{}
		name := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: f.pcs.Name, Replica: replica}, cliqueName)
		require.NoError(t, cl.Get(t.Context(), client.ObjectKey{Namespace: f.pcs.Namespace, Name: name}, pclq))
		return pclq
	}
	before := map[string]*grovecorev1beta1.PodClique{"leader": get("leader", 0), "worker": get("worker", 0)}

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name, worker0.Name}, []int{0, 1}, []appsv1.ControllerRevision{*f.newRevision}))

	for cliqueName, pclq := range before {
		assert.Equal(t, pclq, get(cliqueName, 0), "PodClique %s of replica 0 is left unchanged", cliqueName)
		updated := get(cliqueName, 1)
		assert.Equal(t, f.newRevision.Name, updated.Labels[apicommon.LabelPodCliqueSetRevision], "replica 1 is still synced")
		assert.Equal(t, "new", updated.Labels["version"])
	}
	close(recorder.Events)
	var warnings int
	for event := range recorder.Events {
		if strings.HasPrefix(event, corev1.EventTypeWarning+" "+constants.ReasonPodCliqueRevisionNotFound) {
			assert.Contains(t, event, f.oldRevision.Name)
			warnings++
		}
	}
	assert.Equal(t, 2, warnings, "each PodClique left unchanged is reported")
}

// TestBuildResourcePreservedPCLQMissingTemplateHashKeepsOldRevision verifies that a preserved PodClique missing
// LabelPodTemplateHash computes a hash from its preserved revision without stamping UpdateRevision.
func TestBuildResourcePreservedPCLQMissingTemplateHashKeepsOldRevision(t *testing.T) {
	f := newCoherentUpdateFixture(t)
	pclq := f.runningPCLQ("leader")
	delete(pclq.Labels, apicommon.LabelPodTemplateHash)
	r := _resource{scheme: groveclientscheme.Scheme}

	require.NoError(t, r.buildResource(logr.Discard(), f.pcs, 0, true, []appsv1.ControllerRevision{*f.oldRevision, *f.newRevision}, pclq))
	assert.Equal(t, f.oldRevision.Name, pclq.Labels[apicommon.LabelPodCliqueSetRevision], "preserved PodClique must not be stamped with UpdateRevision")
	assert.NotEmpty(t, pclq.Labels[apicommon.LabelPodTemplateHash])
}

// TestCreateOrUpdatePCLQsMissingPreservedRevisionViaStatusCurrentRevision verifies that when a preserved PodClique
// has no revision label and falls back to Status.CurrentRevision, the warning event reports that revision name.
func TestCreateOrUpdatePCLQsMissingPreservedRevisionViaStatusCurrentRevision(t *testing.T) {
	f := newCoherentUpdateFixture(t)
	leader0 := f.runningPCLQ("leader")
	delete(leader0.Labels, apicommon.LabelPodCliqueSetRevision)
	leader0.Status.CurrentRevision = f.oldRevision.Name
	cl := testutils.SetupFakeClient(f.pcs, f.newRevision, leader0)
	recorder := record.NewFakeRecorder(10)
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: recorder}

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name}, []int{0}, []appsv1.ControllerRevision{*f.newRevision}))

	close(recorder.Events)
	var foundWarning bool
	for event := range recorder.Events {
		if strings.HasPrefix(event, corev1.EventTypeWarning+" "+constants.ReasonPodCliqueRevisionNotFound) {
			assert.Contains(t, event, f.oldRevision.Name)
			foundWarning = true
		}
	}
	assert.True(t, foundWarning, "expected warning event naming the missing Status.CurrentRevision")
}

func getExistingPodCliques(t *testing.T, cl client.Client, pcsObjMeta metav1.ObjectMeta) []grovecorev1beta1.PodClique {
	podCliqueList := &grovecorev1beta1.PodCliqueList{}
	assert.NoError(t, cl.List(context.Background(), podCliqueList, client.InNamespace(pcsObjMeta.Namespace), client.MatchingLabels(getPodCliqueSelectorLabels(pcsObjMeta))))
	return podCliqueList.Items
}

func createDefaultPodCliques(pcsObjMeta metav1.ObjectMeta, pclqNamePrefix string, numPodCliques int) []client.Object {
	podCliqueNames := make([]client.Object, 0, numPodCliques)
	for i := range numPodCliques {
		pclq := testutils.NewPodCliqueBuilder(pcsObjMeta.Name, pcsObjMeta.GetUID(), fmt.Sprintf("%s-%d", pclqNamePrefix, i), pcsObjMeta.Namespace, 0).
			WithLabels(getPodCliqueSelectorLabels(pcsObjMeta)).
			Build()
		podCliqueNames = append(podCliqueNames, pclq)
	}
	return podCliqueNames
}

func createExistingPodCliquesFromPCS(pcs *grovecorev1beta1.PodCliqueSet, podCliqueNamesNotOwnedByPCS []string) []client.Object {
	existingPodCliques := make([]client.Object, 0, len(pcs.Spec.Template.Cliques)*int(pcs.Spec.Replicas)+len(podCliqueNamesNotOwnedByPCS))
	for replicaIndex := range pcs.Spec.Replicas {
		for _, pclqTemplate := range pcs.Spec.Template.Cliques {
			pclq := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, pclqTemplate.Name, pcs.Namespace, replicaIndex).
				WithLabels(getPodCliqueSelectorLabels(pcs.ObjectMeta)).
				WithStartsAfter(pclqTemplate.Spec.StartsAfter).
				Build()
			existingPodCliques = append(existingPodCliques, pclq)
		}
	}
	// Add additional PodCliques not owned by the PodCliqueSet
	nonExistingPCSName := "ebony"
	for _, podCliqueName := range podCliqueNamesNotOwnedByPCS {
		pclq := testutils.NewPodCliqueBuilder(nonExistingPCSName, uuid.NewUUID(), podCliqueName, pcs.Namespace, 0).
			WithOwnerReference("PodCliqueSet", nonExistingPCSName, uuid.NewUUID()).Build()
		existingPodCliques = append(existingPodCliques, pclq)
	}
	return existingPodCliques
}

// triageContainersByMNNVLClaim separates containers into those with MNNVL claim and those without.
func triageContainersByMNNVLClaim(containers []corev1.Container) (withClaim, withoutClaim []string) {
	for _, c := range containers {
		hasClaim := false
		for _, claim := range c.Resources.Claims {
			if claim.Name == mnnvl.MNNVLClaimName {
				hasClaim = true
				break
			}
		}
		if hasClaim {
			withClaim = append(withClaim, c.Name)
		} else {
			withoutClaim = append(withoutClaim, c.Name)
		}
	}
	return withClaim, withoutClaim
}

// coherentUpdateFixture is a PodCliqueSet with two replicas during a coherent update from oldRevision to
// newRevision. Replica 1 is under update. Replica 0 still runs oldRevision.
type coherentUpdateFixture struct {
	pcs         *grovecorev1beta1.PodCliqueSet
	oldRevision *appsv1.ControllerRevision
	newRevision *appsv1.ControllerRevision
}

func newCoherentUpdateFixture(t *testing.T) coherentUpdateFixture {
	t.Helper()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testPCSNamespace, uuid.NewUUID()).
		WithReplicas(2).
		WithStandaloneClique("leader").
		WithStandaloneClique("worker").
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}).
		Build()
	for _, clique := range pcs.Spec.Template.Cliques {
		clique.Spec.PodSpec.Containers = []corev1.Container{{Name: "test-container", Image: "old-image"}}
	}
	storeRevision := func(number int64) *appsv1.ControllerRevision {
		data, err := controllerrevision.EncodeTemplate(&pcs.Spec.Template)
		require.NoError(t, err)
		revision := controllerrevision.Build(pcs, data, number, 0)
		revision.UID = uuid.NewUUID()
		return revision
	}
	oldRevision := storeRevision(1)
	for _, clique := range pcs.Spec.Template.Cliques {
		clique.Spec.PodSpec.Containers[0].Image = "new-image"
	}
	newRevision := storeRevision(2)
	pcs.Status.CurrentGenerationHash = new("new-generation")
	pcs.Status.UpdateRevision = newRevision.Name
	pcs.Status.CurrentRevision = oldRevision.Name
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
		UpdateStartedAt:   metav1.Now(),
		CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 1}},
	}
	return coherentUpdateFixture{pcs: pcs, oldRevision: oldRevision, newRevision: newRevision}
}

// runningPCLQ returns a PodClique of replica 0 built from the old revision.
func (f coherentUpdateFixture) runningPCLQ(cliqueName string) *grovecorev1beta1.PodClique {
	return testutils.NewPodCliqueBuilder(f.pcs.Name, f.pcs.UID, cliqueName, f.pcs.Namespace, 0).
		WithLabels(map[string]string{
			apicommon.LabelPodCliqueSetRevision:       f.oldRevision.Name,
			apicommon.LabelPodCliqueSetGenerationHash: "old-generation",
			apicommon.LabelPodTemplateHash:            "old-hash",
		}).
		WithOptions(func(pclq *grovecorev1beta1.PodClique) {
			pclq.Spec.PodSpec.Containers = []corev1.Container{{Name: "test-container", Image: "old-image"}}
		}).
		Build()
}
