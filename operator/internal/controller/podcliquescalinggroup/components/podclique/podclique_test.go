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
	"strconv"
	"strings"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/expect"
	"github.com/ai-dynamo/grove/operator/internal/mnnvl"
	"github.com/ai-dynamo/grove/operator/internal/resourceclaim"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// TestNew tests creating a new PodClique operator
func TestBuildResourcePreservesUnreconciledPriorGeneration(t *testing.T) {
	t.Parallel()
	template := testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(4).WithMinAvailable(1).WithPodSpec(corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "old"}}}).Build()
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").WithReplicas(3).WithPodCliqueSetGenerationHash(new("S0")).WithPodCliqueTemplateSpec(template).Build()
	child := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: "pcs-1-sg-0-worker", Namespace: "default"}}
	r := _resource{scheme: groveclientscheme.Scheme}
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-1-sg", "default", pcs.Name, 1).WithCliqueNames([]string{"worker"}).Build()
	ss := &syncSnapshot{pcs: pcs, pcsg: pcsg, pcsReplicaIndex: 1, pgm: newAnchorPodGangMap()}
	build := func(c *grovecorev1beta1.PodClique, index int, exists bool) {
		ss.pcsg.Name = fmt.Sprintf("pcs-%d-sg", index)
		ss.pcsReplicaIndex = index
		// Every sync resolves the latest revision from the current PodCliqueSet status.
		ss.latestRevision = latestMemberRevision(pcs)
		require.NoError(t, r.buildResource(logr.Discard(), ss, 0, c, exists))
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
	fresh := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: "pcs-2-sg-0-worker", Namespace: "default"}}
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

// TestBuildResourceMatchesCliqueByFullName verifies that a member PodClique is built from its own clique when another
// clique name is a suffix of it. A revision sorts cliques by name, so "a" comes before "za" there.
func TestBuildResourceMatchesCliqueByFullName(t *testing.T) {
	t.Parallel()
	za := testutils.NewPodCliqueTemplateSpecBuilder("za").WithReplicas(2).WithMinAvailable(1).
		WithLabels(map[string]string{"clique": "za"}).WithAnnotations(map[string]string{"clique": "za"}).Build()
	a := testutils.NewPodCliqueTemplateSpecBuilder("a").WithReplicas(3).WithMinAvailable(1).
		WithLabels(map[string]string{"clique": "a"}).WithAnnotations(map[string]string{"clique": "a"}).Build()
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").WithReplicas(1).WithPodCliqueSetGenerationHash(new("S0")).
		WithPodCliqueTemplateSpec(a).WithPodCliqueTemplateSpec(za).Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-0-sg", "default", pcs.Name, 0).WithCliqueNames([]string{"za", "a"}).Build()
	ss := &syncSnapshot{pcs: pcs, pcsg: pcsg, pcsReplicaIndex: 0, pgm: newAnchorPodGangMap(), latestRevision: latestMemberRevision(pcs)}
	r := _resource{scheme: groveclientscheme.Scheme}

	for _, tc := range []struct {
		clique     string
		wantOffset string
	}{
		{clique: "za", wantOffset: "0"},
		{clique: "a", wantOffset: "2"},
	} {
		pclq := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: "pcs-0-sg-0-" + tc.clique, Namespace: "default"}}
		require.NoError(t, r.buildResource(logr.Discard(), ss, 0, pclq, false))
		assert.Equal(t, tc.clique, pclq.Labels["clique"], tc.clique)
		assert.Equal(t, tc.clique, pclq.Annotations["clique"], tc.clique)
		assert.Equal(t, tc.wantOffset, pclq.Annotations[apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset], tc.clique)
	}
}

// TestDoCreateOrUpdateLeavesPreservedMemberUnchangedWhenRevisionIsMissing verifies that a member of a PodCliqueSet
// replica that keeps its running revision is left unchanged when that revision no longer exists, instead of taking
// its labels and annotations from spec.template.
func TestDoCreateOrUpdateLeavesPreservedMemberUnchangedWhenRevisionIsMissing(t *testing.T) {
	t.Parallel()
	template := testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(2).WithMinAvailable(1).
		WithLabels(map[string]string{"version": "new"}).WithAnnotations(map[string]string{"version": "new"}).Build()
	// Replica 0 is under a coherent update, so replica 1 keeps its running revision.
	progress := &grovecorev1beta1.PodCliqueSetUpdateProgress{RequiresReplicaRecreation: new(false),
		CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}}}
	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").WithReplicas(2).
		WithPodCliqueSetGenerationHash(new("S1")).WithUpdateProgress(progress).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}).
		WithPodCliqueTemplateSpec(template).Build()
	pcs.Status.UpdateRevision = "pcs-new"
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("pcs-1-sg", "default", pcs.Name, 1).WithCliqueNames([]string{"worker"}).Build()
	member := &grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{Name: "pcs-1-sg-0-worker", Namespace: "default", Labels: map[string]string{
			apicommon.LabelPodCliqueSetRevision:       "pcs-deleted",
			apicommon.LabelPodCliqueSetGenerationHash: "S0",
			apicommon.LabelPodTemplateHash:            "old-template",
		}},
		Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2, MinAvailable: new(int32(1)), PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "old"}}}},
	}
	cl := testutils.SetupFakeClient(member)
	recorder := record.NewFakeRecorder(2)
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: recorder}
	ss := &syncSnapshot{pcs: pcs, pcsg: pcsg, pcsReplicaIndex: 1, pgm: newAnchorPodGangMap(), latestRevision: latestMemberRevision(pcs)}
	key := client.ObjectKeyFromObject(member)
	before := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(t.Context(), key, before))

	require.NoError(t, r.doCreateOrUpdate(t.Context(), logr.Discard(), ss, 0, key, true))

	after := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(t.Context(), key, after))
	assert.Equal(t, before, after)
	require.Len(t, recorder.Events, 1)
	event := <-recorder.Events
	assert.True(t, strings.HasPrefix(event, corev1.EventTypeWarning+" "+constants.ReasonPodCliqueRevisionNotFound), event)
	assert.Contains(t, event, "pcs-deleted")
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
			child := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("pcs-%d-sg-0-worker", tc.index), Namespace: "default", Labels: map[string]string{apicommon.LabelPodTemplateHash: "old-template", apicommon.LabelPodCliqueSetGenerationHash: tc.marker}},
				Spec:   grovecorev1beta1.PodCliqueSpec{Replicas: 7, MinAvailable: new(int32(1)), PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "old"}}}},
				Status: grovecorev1beta1.PodCliqueStatus{CurrentPodCliqueSetGenerationHash: tc.statusHash}}
			before := child.DeepCopy()
			r := _resource{scheme: groveclientscheme.Scheme}
			pcsg := testutils.NewPodCliqueScalingGroupBuilder(fmt.Sprintf("pcs-%d-sg", tc.index), "default", pcs.Name, tc.index).WithCliqueNames([]string{"worker"}).Build()
			ss := &syncSnapshot{pcs: pcs, pcsg: pcsg, pcsReplicaIndex: tc.index, pgm: newAnchorPodGangMap(), latestRevision: latestMemberRevision(pcs)}
			require.NoError(t, r.buildResource(logr.Discard(), ss, 0, child, tc.exists))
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

func TestBuildResourceChecksControllerOwnershipBeforeMutation(t *testing.T) {
	t.Parallel()
	ss := newPodCliqueMutationSnapshot()
	for _, tc := range podCliqueMutationOwnershipCases(ss.pcsg.ObjectMeta) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pclq := newPodCliqueMutationCandidate(ss, tc)
			before := pclq.DeepCopy()
			r := _resource{scheme: groveclientscheme.Scheme}

			err := r.buildResource(logr.Discard(), ss, 0, pclq, tc.pclqExists)

			if tc.wantRejected {
				assert.Equal(t, before, pclq, "ownership rejection must precede every mutation")
				var ownershipErr *groveerr.GroveError
				require.ErrorAs(t, err, &ownershipErr)
				assert.Equal(t, errCodePodCliqueOwnerMismatch, ownershipErr.Code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, before.UID, pclq.UID)
			assert.Equal(t, before.OwnerReferences, pclq.OwnerReferences)
			assert.Equal(t, int32(7), pclq.Spec.Replicas, "retain HPA-managed replicas")
			assert.Equal(t, int32(2), *pclq.Spec.MinAvailable)
			assert.Equal(t, "new-image", pclq.Spec.PodSpec.Containers[0].Image)
			assert.Equal(t, *ss.pcs.Status.CurrentGenerationHash, pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash])
		})
	}
}

func TestDoCreateOrUpdateChecksFetchedControllerOwnership(t *testing.T) {
	t.Parallel()
	ss := newPodCliqueMutationSnapshot()
	for _, tc := range podCliqueMutationOwnershipCases(ss.pcsg.ObjectMeta) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pclq := newPodCliqueMutationCandidate(ss, tc)
			var createCalls, patchCalls int
			cl := interceptor.NewClient(testutils.SetupFakeClient(pclq), interceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					createCalls++
					return cl.Create(ctx, obj, opts...)
				},
				Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					patchCalls++
					return cl.Patch(ctx, obj, patch, opts...)
				},
			})
			pclqObjectKey := client.ObjectKeyFromObject(pclq)
			before := &grovecorev1beta1.PodClique{}
			require.NoError(t, cl.Get(t.Context(), pclqObjectKey, before))
			r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: record.NewFakeRecorder(2)}

			err := r.doCreateOrUpdate(t.Context(), logr.Discard(), ss, 0, pclqObjectKey, tc.pclqExists)

			after := &grovecorev1beta1.PodClique{}
			require.NoError(t, cl.Get(t.Context(), pclqObjectKey, after))
			assert.Zero(t, createCalls)
			if tc.wantRejected {
				assert.Zero(t, patchCalls, "a foreign or uncontrolled PCLQ must never be patched")
				assert.Equal(t, before, after, "the stored PCLQ must remain unchanged")
				var syncErr *groveerr.GroveError
				require.ErrorAs(t, err, &syncErr)
				assert.Equal(t, errCodeCreateOrUpdatePodCliques, syncErr.Code)
				var ownershipErr *groveerr.GroveError
				require.ErrorAs(t, syncErr.Cause, &ownershipErr)
				assert.Equal(t, errCodePodCliqueOwnerMismatch, ownershipErr.Code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 1, patchCalls)
			assert.Equal(t, before.UID, after.UID)
			assert.Equal(t, before.OwnerReferences, after.OwnerReferences)
			assert.Equal(t, int32(7), after.Spec.Replicas, "retain HPA-managed replicas")
			assert.Equal(t, int32(2), *after.Spec.MinAvailable)
			assert.Equal(t, "new-image", after.Spec.PodSpec.Containers[0].Image)
			assert.Equal(t, *ss.pcs.Status.CurrentGenerationHash, after.Labels[apicommon.LabelPodCliqueSetGenerationHash])
		})
	}
}

func TestDoCreateOrUpdateCreatesMissingPodCliqueWithCurrentOwner(t *testing.T) {
	t.Parallel()
	ss := newPodCliqueMutationSnapshot()
	cl := testutils.SetupFakeClient()
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: record.NewFakeRecorder(2)}
	pclqObjectKey := client.ObjectKey{Namespace: ss.pcsg.Namespace, Name: ss.pcsg.Name + "-0-worker"}

	err := r.doCreateOrUpdate(t.Context(), logr.Discard(), ss, 0, pclqObjectKey, false)

	require.NoError(t, err)
	created := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(t.Context(), pclqObjectKey, created))
	require.True(t, metav1.IsControlledBy(created, ss.pcsg))
	require.Len(t, created.OwnerReferences, 1)
	assert.Equal(t, ss.pcsg.Name, created.OwnerReferences[0].Name)
	assert.Equal(t, apiconstants.KindPodCliqueScalingGroup, created.OwnerReferences[0].Kind)
	assert.Equal(t, int32(4), created.Spec.Replicas)
	assert.Equal(t, int32(2), *created.Spec.MinAvailable)
	assert.Equal(t, "new-image", created.Spec.PodSpec.Containers[0].Image)
	assert.Equal(t, *ss.pcs.Status.CurrentGenerationHash, created.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	assert.Contains(t, created.Finalizers, apiconstants.FinalizerPodClique)
}

// TestNew verifies the operator's dependencies and resource-observation interface.
func TestNew(t *testing.T) {
	scheme := groveclientscheme.Scheme
	cl := testutils.NewTestClientBuilder().Build()
	eventRecorder := &record.FakeRecorder{}

	operator := New(cl, scheme, eventRecorder, expect.NewExpectationsStore())

	assert.NotNil(t, operator)
	assert.Implements(t, (*component.PCSReplicaResourceObserver)(nil), operator)
	r, ok := operator.(*_resource)
	require.True(t, ok)
	assert.Equal(t, cl, r.client)
	assert.Equal(t, scheme, r.scheme)
	assert.Equal(t, eventRecorder, r.eventRecorder)
}

// TestGetPCSGTemplateNumPods tests calculating the number of pods in a PCSG template
func TestGetPCSGTemplateNumPods(t *testing.T) {
	tests := []struct {
		name     string
		pcs      *grovecorev1beta1.PodCliqueSet
		pcsg     *grovecorev1beta1.PodCliqueScalingGroup
		expected int
	}{
		{
			name: "all_cliques_match",
			pcs: testutils.NewPodCliqueSetBuilder("test-pcs", "default", "uid").
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("clique1").WithReplicas(2).Build()).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("clique2").WithReplicas(3).Build()).
				Build(),
			pcsg:     testutils.NewPodCliqueScalingGroupBuilder("test-pcsg", "default", "test-pcs", 0).WithCliqueNames([]string{"clique1", "clique2"}).Build(),
			expected: 5,
		},
		{
			name: "partial_cliques_match",
			pcs: testutils.NewPodCliqueSetBuilder("test-pcs", "default", "uid").
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("clique1").WithReplicas(2).Build()).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("clique2").WithReplicas(3).Build()).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("clique3").WithReplicas(4).Build()).
				Build(),
			pcsg:     testutils.NewPodCliqueScalingGroupBuilder("test-pcsg", "default", "test-pcs", 0).WithCliqueNames([]string{"clique1", "clique3"}).Build(),
			expected: 6,
		},
		{
			name: "no_matching_cliques",
			pcs: testutils.NewPodCliqueSetBuilder("test-pcs", "default", "uid").
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("clique1").WithReplicas(2).Build()).
				Build(),
			pcsg:     testutils.NewPodCliqueScalingGroupBuilder("test-pcsg", "default", "test-pcs", 0).WithCliqueNames([]string{"clique2", "clique3"}).Build(),
			expected: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &_resource{}
			result := r.getPCSGTemplateNumPods(&tc.pcs.Spec.Template, tc.pcsg)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestGetPCSReplicaFromPCSG tests extracting PCS replica index from PCSG labels
func TestGetPCSReplicaFromPCSG(t *testing.T) {
	tests := []struct {
		name string
		// pcsg is the PodCliqueScalingGroup with labels
		pcsg *grovecorev1beta1.PodCliqueScalingGroup
		// expected is the expected replica index
		expected int
		// expectError indicates if an error is expected
		expectError bool
	}{
		{
			// Tests successful extraction of replica index
			name: "valid_replica_index",
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						apicommon.LabelPodCliqueSetReplicaIndex: "2",
					},
				},
			},
			expected:    2,
			expectError: false,
		},
		{
			// Tests missing replica index label
			name: "missing_replica_index",
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{},
				},
			},
			expected:    0,
			expectError: true,
		},
		{
			// Tests invalid replica index format
			name: "invalid_replica_index",
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						apicommon.LabelPodCliqueSetReplicaIndex: "invalid",
					},
				},
			},
			expected:    0,
			expectError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := getPCSReplicaFromPCSG(tc.pcsg)

			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expected, result)
			}
		})
	}
}

// TestGetPodCliqueSelectorLabels tests generating selector labels for PodCliques
func TestGetPodCliqueSelectorLabels(t *testing.T) {
	tests := []struct {
		name string
		// pcsgMeta is the PCSG object metadata
		pcsgMeta metav1.ObjectMeta
		// expectedLabels are the expected selector labels
		expectedLabels map[string]string
	}{
		{
			// Tests generating labels for PCSG with PCS owner
			name: "pcsg_with_pcs_owner",
			pcsgMeta: metav1.ObjectMeta{
				Name:      "test-pcsg",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelPartOfKey: "test-pcs",
				},
				OwnerReferences: []metav1.OwnerReference{
					{
						Kind: "PodCliqueSet",
						Name: "test-pcs",
					},
				},
			},
			expectedLabels: map[string]string{
				apicommon.LabelManagedByKey:          apicommon.LabelManagedByValue,
				apicommon.LabelPartOfKey:             "test-pcs",
				apicommon.LabelComponentKey:          apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
				apicommon.LabelPodCliqueScalingGroup: "test-pcsg",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := getPodCliqueSelectorLabels(tc.pcsgMeta)

			for key, expectedValue := range tc.expectedLabels {
				assert.Equal(t, expectedValue, result[key])
			}
		})
	}
}

// TestEmptyPodClique tests creating an empty PodClique
func TestEmptyPodClique(t *testing.T) {
	objKey := client.ObjectKey{
		Name:      "test-pclq",
		Namespace: "test-ns",
	}

	pclq := emptyPodClique(objKey)

	assert.Equal(t, objKey.Name, pclq.Name)
	assert.Equal(t, objKey.Namespace, pclq.Namespace)
}

// TestAddEnvironmentVariablesToPodContainerSpecs tests adding PCSG env vars to containers
func TestAddEnvironmentVariablesToPodContainerSpecs(t *testing.T) {
	tests := []struct {
		name string
		// pclq is the PodClique to modify
		pclq *grovecorev1beta1.PodClique
		// numPods is the number of pods in the PCSG template
		numPods int
		// validate performs custom validation on the result
		validate func(*testing.T, *grovecorev1beta1.PodClique)
	}{
		{
			// Tests adding env vars to containers and init containers
			name: "add_env_vars_to_all_containers",
			pclq: &grovecorev1beta1.PodClique{
				Spec: grovecorev1beta1.PodCliqueSpec{
					PodSpec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "container1"},
							{Name: "container2"},
						},
						InitContainers: []corev1.Container{
							{Name: "init-container"},
						},
					},
				},
			},
			numPods: 5,
			validate: func(t *testing.T, pclq *grovecorev1beta1.PodClique) {
				// Check containers
				for _, container := range pclq.Spec.PodSpec.Containers {
					assert.True(t, hasEnvVar(container.Env, "GROVE_PCSG_NAME"))
					assert.True(t, hasEnvVar(container.Env, "GROVE_PCSG_TEMPLATE_NUM_PODS"))
					assert.True(t, hasEnvVar(container.Env, "GROVE_PCSG_INDEX"))
				}
				// Check init containers
				for _, container := range pclq.Spec.PodSpec.InitContainers {
					assert.True(t, hasEnvVar(container.Env, "GROVE_PCSG_NAME"))
					assert.True(t, hasEnvVar(container.Env, "GROVE_PCSG_TEMPLATE_NUM_PODS"))
					assert.True(t, hasEnvVar(container.Env, "GROVE_PCSG_INDEX"))
				}
			},
		},
		{
			name: "replace_colliding_pcsg_env_var",
			pclq: &grovecorev1beta1.PodClique{
				Spec: grovecorev1beta1.PodCliqueSpec{
					PodSpec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "container",
								Env: []corev1.EnvVar{
									{Name: apiconstants.EnvVarPodCliqueScalingGroupName, Value: "stale"},
									{Name: "USER_VAR", Value: "user-value"},
								},
							},
						},
					},
				},
			},
			numPods: 5,
			validate: func(t *testing.T, pclq *grovecorev1beta1.PodClique) {
				assert.Equal(t, []corev1.EnvVar{
					{
						Name: apiconstants.EnvVarPodCliqueScalingGroupName,
						ValueFrom: &corev1.EnvVarSource{
							FieldRef: &corev1.ObjectFieldSelector{
								FieldPath: fmt.Sprintf("metadata.labels['%s']", apicommon.LabelPodCliqueScalingGroup),
							},
						},
					},
					{Name: apiconstants.EnvVarPodCliqueScalingGroupTemplateNumPods, Value: "5"},
					{
						Name: apiconstants.EnvVarPodCliqueScalingGroupIndex,
						ValueFrom: &corev1.EnvVarSource{
							FieldRef: &corev1.ObjectFieldSelector{
								FieldPath: fmt.Sprintf("metadata.labels['%s']", apicommon.LabelPodCliqueScalingGroupReplicaIndex),
							},
						},
					},
					{Name: "USER_VAR", Value: "user-value"},
				}, pclq.Spec.PodSpec.Containers[0].Env)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &_resource{}
			r.addEnvironmentVariablesToPodContainerSpecs(tc.pclq, tc.numPods)
			tc.validate(t, tc.pclq)
		})
	}
}

// TestGetExistingResourceNames tests getting existing PodClique names
func TestGetExistingResourceNames(t *testing.T) {
	tests := []struct {
		name string
		// pcsgObjMeta is the PCSG object metadata
		pcsgObjMeta metav1.ObjectMeta
		// existingObjs are the existing objects in the cluster
		existingObjs []runtime.Object
		// expectedNames are the expected resource names
		expectedNames []string
		// expectError indicates if an error is expected
		expectError bool
	}{
		{
			// Tests finding owned PodCliques
			name: "find_owned_podcliques",
			pcsgObjMeta: metav1.ObjectMeta{
				Name:      "test-pcsg",
				Namespace: "default",
				UID:       "pcsg-uid",
				Labels: map[string]string{
					apicommon.LabelPartOfKey: "test-pcs",
				},
				OwnerReferences: []metav1.OwnerReference{
					{
						Kind: "PodCliqueSet",
						Name: "test-pcs",
					},
				},
			},
			existingObjs: []runtime.Object{
				&grovecorev1beta1.PodClique{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pclq-1",
						Namespace: "default",
						Labels: map[string]string{
							apicommon.LabelManagedByKey:          apicommon.LabelManagedByValue,
							apicommon.LabelPartOfKey:             "test-pcs",
							apicommon.LabelComponentKey:          apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
							apicommon.LabelPodCliqueScalingGroup: "test-pcsg",
						},
						OwnerReferences: []metav1.OwnerReference{
							{
								Kind:       "PodCliqueScalingGroup",
								Name:       "test-pcsg",
								UID:        "pcsg-uid",
								Controller: new(true),
							},
						},
					},
				},
				&grovecorev1beta1.PodClique{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pclq-2",
						Namespace: "default",
						Labels: map[string]string{
							apicommon.LabelManagedByKey:          apicommon.LabelManagedByValue,
							apicommon.LabelPartOfKey:             "test-pcs",
							apicommon.LabelComponentKey:          apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
							apicommon.LabelPodCliqueScalingGroup: "test-pcsg",
						},
						OwnerReferences: []metav1.OwnerReference{
							{
								Kind:       "PodCliqueScalingGroup",
								Name:       "test-pcsg",
								UID:        "pcsg-uid",
								Controller: new(true),
							},
						},
					},
				},
			},
			expectedNames: []string{"test-pclq-1", "test-pclq-2"},
			expectError:   false,
		},
		{
			// Tests no existing PodCliques
			name: "no_existing_podcliques",
			pcsgObjMeta: metav1.ObjectMeta{
				Name:      "test-pcsg",
				Namespace: "default",
				UID:       "pcsg-uid",
				Labels: map[string]string{
					apicommon.LabelPartOfKey: "test-pcs",
				},
				OwnerReferences: []metav1.OwnerReference{
					{
						Kind: "PodCliqueSet",
						Name: "test-pcs",
					},
				},
			},
			existingObjs:  []runtime.Object{},
			expectedNames: []string{},
			expectError:   false,
		},
	}

	ctx := t.Context()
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
				client: fakeClient,
			}

			names, err := r.GetExistingResourceNames(ctx, logger, tc.pcsgObjMeta)

			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.ElementsMatch(t, tc.expectedNames, names)
			}
		})
	}
}

// TestDelete tests deleting PodCliques
func TestDelete(t *testing.T) {
	tests := []struct {
		name string
		// pcsgObjMeta is the PCSG object metadata
		pcsgObjMeta metav1.ObjectMeta
		// existingObjs are the existing objects in the cluster
		existingObjs []runtime.Object
		// expectError indicates if an error is expected
		expectError bool
		// validate performs validation after deletion
		validate func(*testing.T, client.Client)
	}{
		{
			// Tests successful deletion of PodCliques
			name: "delete_existing_podcliques",
			pcsgObjMeta: metav1.ObjectMeta{
				Name:      "test-pcsg",
				Namespace: "default",
				UID:       "pcsg-uid",
				Labels: map[string]string{
					apicommon.LabelPartOfKey: "test-pcs",
				},
				OwnerReferences: []metav1.OwnerReference{
					{
						Kind: "PodCliqueSet",
						Name: "test-pcs",
					},
				},
			},
			existingObjs: []runtime.Object{
				&grovecorev1beta1.PodClique{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pclq-1",
						Namespace: "default",
						Labels: map[string]string{
							apicommon.LabelManagedByKey:          apicommon.LabelManagedByValue,
							apicommon.LabelPartOfKey:             "test-pcs",
							apicommon.LabelComponentKey:          apicommon.LabelComponentNamePodCliqueScalingGroupPodClique,
							apicommon.LabelPodCliqueScalingGroup: "test-pcsg",
						},
						OwnerReferences: []metav1.OwnerReference{
							{
								Kind: "PodCliqueScalingGroup",
								Name: "test-pcsg",
								UID:  "pcsg-uid",
							},
						},
					},
				},
			},
			expectError: false,
			validate: func(_ *testing.T, _ client.Client) {
				// In the fake client, the PodClique might still exist since
				// the Delete method uses DeleteAllOf which may not work as expected
				// with the fake client
			},
		},
	}

	ctx := t.Context()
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

			err := r.Delete(ctx, logger, tc.pcsgObjMeta)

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

// TestIdentifyFullyQualifiedStartupDependencyNames tests identifying startup dependencies
func TestBuildResource_MNNVLInjection(t *testing.T) {
	tests := []struct {
		description                         string
		pcsgAnnotations                     map[string]string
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
			description:                  "MNNVL enabled on PCSG with GPU container injects claims",
			pcsgAnnotations:              map[string]string{mnnvl.AnnotationMNNVLGroup: "default"},
			containers:                   []corev1.Container{gpuContainer("gpu-worker", 8)},
			expectedContainersWithClaims: []string{"gpu-worker"},
			expectPodLevelClaim:          true,
			expectedRCTName:              "test-pcs-0-default",
		},
		{
			description:                     "MNNVL not enabled on PCSG does not inject claims",
			containers:                      []corev1.Container{gpuContainer("gpu-worker", 8)},
			expectedContainersWithoutClaims: []string{"gpu-worker"},
		},
		{
			description:                     "MNNVL enabled on PCSG but no GPU containers does not inject claims",
			pcsgAnnotations:                 map[string]string{mnnvl.AnnotationMNNVLGroup: "default"},
			containers:                      []corev1.Container{cpuContainer("cpu-only", 1)},
			expectedContainersWithoutClaims: []string{"cpu-only"},
		},
		{
			description:                     "MNNVL enabled on PCSG with mixed GPU and non-GPU containers",
			pcsgAnnotations:                 map[string]string{mnnvl.AnnotationMNNVLGroup: "default"},
			containers:                      []corev1.Container{gpuContainer("gpu-worker", 8), cpuContainer("sidecar", 1)},
			expectedContainersWithClaims:    []string{"gpu-worker"},
			expectedContainersWithoutClaims: []string{"sidecar"},
			expectPodLevelClaim:             true,
		},
		{
			description:                      "MNNVL enabled on PCSG with GPU in init container",
			pcsgAnnotations:                  map[string]string{mnnvl.AnnotationMNNVLGroup: "default"},
			initContainers:                   []corev1.Container{gpuContainer("init-gpu", 1)},
			containers:                       []corev1.Container{{Name: "main"}},
			expectedContainersWithoutClaims:  []string{"main"},
			expectedInitContainersWithClaims: []string{"init-gpu"},
			expectPodLevelClaim:              true,
		},
		{
			description:                     "MNNVL disabled explicitly on PCSG does not inject claims",
			pcsgAnnotations:                 map[string]string{mnnvl.AnnotationMNNVLGroup: mnnvl.AnnotationMNNVLGroupOptOut},
			containers:                      []corev1.Container{gpuContainer("gpu-worker", 8)},
			expectedContainersWithoutClaims: []string{"gpu-worker"},
		},
		{
			description:                  "mnnvl-group on PCSG sets the resource claim template name to include the group",
			pcsgAnnotations:              map[string]string{mnnvl.AnnotationMNNVLGroup: "workers"},
			containers:                   []corev1.Container{gpuContainer("gpu-worker", 8)},
			expectedContainersWithClaims: []string{"gpu-worker"},
			expectPodLevelClaim:          true,
			expectedRCTName:              "test-pcs-0-workers",
		},
		{
			description:                  "mnnvl-group on clique overrides the PCSG auto-mnnvl group",
			pcsgAnnotations:              map[string]string{mnnvl.AnnotationMNNVLGroup: "default"},
			cliqueAnnotations:            map[string]string{mnnvl.AnnotationMNNVLGroup: "encoders"},
			containers:                   []corev1.Container{gpuContainer("gpu-worker", 8)},
			expectedContainersWithClaims: []string{"gpu-worker"},
			expectPodLevelClaim:          true,
			expectedRCTName:              "test-pcs-0-encoders",
		},
		{
			description:                  "mnnvl-group on clique only with no PCSG annotation",
			cliqueAnnotations:            map[string]string{mnnvl.AnnotationMNNVLGroup: "training"},
			containers:                   []corev1.Container{gpuContainer("gpu-worker", 8)},
			expectedContainersWithClaims: []string{"gpu-worker"},
			expectPodLevelClaim:          true,
			expectedRCTName:              "test-pcs-0-training",
		},
	}

	operator := &_resource{scheme: groveclientscheme.Scheme, eventRecorder: &record.FakeRecorder{}}
	for _, tc := range tests {
		t.Run(tc.description, func(t *testing.T) {
			pcs := newBuildResourcePCS("worker", tc.cliqueAnnotations, tc.containers, tc.initContainers)
			pcsg := newBuildResourcePCSG(tc.pcsgAnnotations)
			pclq := emptyMemberPodClique("test-pcs-0-sg-0-worker")
			ss := &syncSnapshot{pcs: pcs, pcsg: pcsg, pcsReplicaIndex: 0, pgm: newAnchorPodGangMap(), latestRevision: latestMemberRevision(pcs)}

			require.NoError(t, operator.buildResource(logr.Discard(), ss, 0, pclq, false))

			assertPodLevelMNNVLClaim(t, pclq, tc.expectPodLevelClaim, tc.expectedRCTName)
			assertContainerMNNVLClaims(t, pclq.Spec.PodSpec.Containers, tc.expectedContainersWithClaims, tc.expectedContainersWithoutClaims)
			assertContainerMNNVLClaims(t, pclq.Spec.PodSpec.InitContainers, tc.expectedInitContainersWithClaims, tc.expectedInitContainersWithoutClaims)
		})
	}
}

func TestBuildResource_StripsTopologyAnnotation(t *testing.T) {
	pcs := newBuildResourcePCS("worker", map[string]string{
		apiconstants.AnnotationTopologyName: "my-topology",
		"example.com/keep":                  "yes",
	}, nil, nil)
	pcsg := newBuildResourcePCSG(nil)
	pclq := emptyMemberPodClique("test-pcs-0-sg-0-worker")
	ss := &syncSnapshot{pcs: pcs, pcsg: pcsg, pcsReplicaIndex: 0, pgm: newAnchorPodGangMap(), latestRevision: latestMemberRevision(pcs)}

	operator := &_resource{scheme: groveclientscheme.Scheme}
	require.NoError(t, operator.buildResource(logr.Discard(), ss, 0, pclq, false))
	require.NotNil(t, pclq.Annotations)
	assert.Equal(t, "yes", pclq.Annotations["example.com/keep"])
	_, hasTopologyAnnotation := pclq.Annotations[apiconstants.AnnotationTopologyName]
	assert.False(t, hasTopologyAnnotation)
}

func TestSyncPCSGPodIndexOffsetsUsesCurrentReplicaCounts(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs", Namespace: "default"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
			Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}},
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}},
			},
		}},
	}
	pcsg := &grovecorev1beta1.PodCliqueScalingGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs-0-engine", Namespace: "default"},
		Spec: grovecorev1beta1.PodCliqueScalingGroupSpec{
			Replicas:    1,
			CliqueNames: []string{"leader", "worker"},
		},
	}
	leader := grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{
		Name:      "test-pcs-0-engine-0-leader",
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPodCliqueScalingGroup:             "test-pcs-0-engine",
			apicommon.LabelPodCliqueScalingGroupReplicaIndex: "0",
		},
	}, Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}}
	worker := grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{
		Name:      "test-pcs-0-engine-0-worker",
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPodCliqueScalingGroup:             "test-pcs-0-engine",
			apicommon.LabelPodCliqueScalingGroupReplicaIndex: "0",
		},
		Annotations: map[string]string{
			apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset: "1",
		},
	}, Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}}

	scheme := runtime.NewScheme()
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&leader, &worker).Build()
	r := _resource{client: cl}
	ss := &syncSnapshot{pcs: pcs, pcsg: pcsg, existingPCLQs: []grovecorev1beta1.PodClique{leader, worker}}

	require.NoError(t, r.syncPCSGPodIndexOffsets(t.Context(), ss))

	updatedWorker := &grovecorev1beta1.PodClique{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(&worker), updatedWorker))
	assert.Equal(t, "2", updatedWorker.Annotations[apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset])
}

func TestResolvePodGangName(t *testing.T) {
	const (
		pcsName       = "test-pcs"
		namespace     = "default"
		pcsgConfig    = "sg"
		anchorEpoch   = "1000"
		tailEpoch     = "1001"
		scaleOutEpoch = "1002"
	)
	rnr := apicommon.ResourceNameReplica{Name: pcsName, Replica: 0}
	pcsgFQN := apicommon.GeneratePodCliqueScalingGroupName(rnr, pcsgConfig)
	// MinAvailable 2: anchor owns indices [0,2), tail owns [2,4), ScaleOut is pre-created and empty.
	pcsg := testutils.NewPodCliqueScalingGroupBuilder(pcsgFQN, namespace, pcsName, 0).
		WithMinAvailable(2).
		WithCliqueNames([]string{"worker"}).
		Build()
	pgm := testutils.NewPodGangMapBuilder(pcsName, namespace, "uid", 0).WithEntries(
		testutils.NewPodGangEntryBuilder("hash", anchorEpoch).
			WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
			WithPCSGReplicaIndices(map[string][]int32{pcsgConfig: {0, 1}}).Build(),
		testutils.NewPodGangEntryBuilder("hash", tailEpoch).
			WithRole(grovecorev1beta1.PodGangEntryRoleTail).
			WithPCSGReplicaIndices(map[string][]int32{pcsgConfig: {2, 3}}).
			WithDependsOn(anchorEpoch).Build(),
		testutils.NewPodGangEntryBuilder("hash", scaleOutEpoch).
			WithRole(grovecorev1beta1.PodGangEntryRoleScaleOut).
			WithDependsOn(anchorEpoch).Build(),
	).Build()

	tests := []struct {
		name             string
		pcsgReplicaIndex int32
		expectedName     string
	}{
		{"anchor index resolves to the anchor PodGang name", 0, apicommon.GenerateAnchorPodGangName(rnr, anchorEpoch)},
		{"tail index resolves to a non-anchor PodGang name at the tail epoch", 2, apicommon.GenerateNonAnchorPodGangName(rnr, tailEpoch, pcsgConfig, 2)},
		{"not-yet-placed scale-out index resolves at the ScaleOut epoch", 5, apicommon.GenerateNonAnchorPodGangName(rnr, scaleOutEpoch, pcsgConfig, 5)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			actual, err := resolvePodGangName(pgm, rnr, pcsg, test.pcsgReplicaIndex)
			require.NoError(t, err)
			assert.Equal(t, test.expectedName, actual)
		})
	}

	t.Run("errors when the index is unresolvable and no ScaleOut entry exists", func(t *testing.T) {
		anchorOnly := testutils.NewPodGangMapBuilder(pcsName, namespace, "uid", 0).WithEntries(
			testutils.NewPodGangEntryBuilder("hash", anchorEpoch).
				WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
				WithPCSGReplicaIndices(map[string][]int32{pcsgConfig: {0, 1}}).Build(),
		).Build()
		_, err := resolvePodGangName(anchorOnly, rnr, pcsg, 5)
		require.Error(t, err)
	})
}

// TestReplicaIndicesWithRemainingResourcesWithoutPCSGParents verifies descendant
// observation without parent lookups or mutation of resources and inputs.
func TestReplicaIndicesWithRemainingResourcesWithoutPCSGParents(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("demo-with-dashes", "default", "pcs-uid").
		WithReplicas(8).
		WithLabels(map[string]string{"test.grove.io/preserve": "true"}).
		Build()
	deletionTimestamp := metav1.NewTime(time.Unix(1, 0))

	testCases := []struct {
		name                  string
		objects               []client.Object
		wantPCSReplicaIndices []int
	}{
		{
			name:                  "reports no remaining resources for an empty inventory",
			wantPCSReplicaIndices: []int{},
		},
		{
			name: "observes member PodCliques without their PCSG",
			objects: []client.Object{
				memberPodCliqueForPCSReplica(pcs, 2),
			},
			wantPCSReplicaIndices: []int{2},
		},
		{
			name: "observes PCSG AllReplicas claims without their PCSG",
			objects: []client.Object{
				pcsgResourceClaimForPCSReplica(pcs, 2, nil),
			},
			wantPCSReplicaIndices: []int{2},
		},
		{
			name: "uses the PCS index rather than the PCSG index of PerReplica claims",
			objects: []client.Object{
				pcsgResourceClaimForPCSReplica(pcs, 2, new(1)),
			},
			wantPCSReplicaIndices: []int{2},
		},
		{
			name: "observes legacy AllReplicas claims without the PCS index label",
			objects: []client.Object{
				pcsgResourceClaimForPCSReplica(pcs, 2, nil, func(claim *resourcev1.ResourceClaim) {
					delete(claim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
				}),
			},
			wantPCSReplicaIndices: []int{2},
		},
		{
			name: "observes legacy PerReplica claims without the PCS index label",
			objects: []client.Object{
				pcsgResourceClaimForPCSReplica(pcs, 2, new(1), func(claim *resourcev1.ResourceClaim) {
					delete(claim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
				}),
			},
			wantPCSReplicaIndices: []int{2},
		},
		{
			name: "returns the sorted requested union across resource kinds",
			objects: []client.Object{
				memberPodCliqueForPCSReplica(pcs, 4),
				memberPodCliqueForPCSReplica(pcs, 7),
				pcsgResourceClaimForPCSReplica(pcs, 0, new(1)),
				pcsgResourceClaimForPCSReplica(pcs, 2, nil),
				pcsgResourceClaimForPCSReplica(pcs, 4, new(1)),
				pcsgResourceClaimForPCSReplica(pcs, 7, nil),
			},
			wantPCSReplicaIndices: []int{0, 2, 4},
		},
		{
			name: "counts terminating PodCliques and ResourceClaims as remaining",
			objects: []client.Object{
				memberPodCliqueForPCSReplica(pcs, 2, func(pclq *grovecorev1beta1.PodClique) {
					pclq.DeletionTimestamp = &deletionTimestamp
					pclq.Finalizers = []string{"test.grove.io/hold"}
				}),
				pcsgResourceClaimForPCSReplica(pcs, 4, nil, func(claim *resourcev1.ResourceClaim) {
					claim.DeletionTimestamp = &deletionTimestamp
					claim.Finalizers = []string{"test.grove.io/hold"}
				}),
			},
			wantPCSReplicaIndices: []int{2, 4},
		},
		{
			name: "counts descendants carrying older PCSG controller UIDs",
			objects: []client.Object{
				memberPodCliqueForPCSReplica(pcs, 2, func(pclq *grovecorev1beta1.PodClique) {
					pclq.OwnerReferences[0].UID = "previous-pcsg-uid"
				}),
				pcsgResourceClaimForPCSReplica(pcs, 4, nil, func(claim *resourcev1.ResourceClaim) {
					claim.OwnerReferences[0].UID = "previous-pcsg-uid"
				}),
			},
			wantPCSReplicaIndices: []int{2, 4},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			getCalls := 0
			cl := fake.NewClientBuilder().
				WithScheme(groveclientscheme.Scheme).
				WithObjects(tc.objects...).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, delegate client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						getCalls++
						return delegate.Get(ctx, key, obj, opts...)
					},
				}).
				Build()
			r := _resource{client: cl}

			pcsToObserve := pcs.DeepCopy()
			pcsBefore := pcsToObserve.DeepCopy()
			pcsReplicaIndices := []int{4, 2, 0, 4}
			pcsReplicaIndicesBefore := slices.Clone(pcsReplicaIndices)

			pclqsBefore := &grovecorev1beta1.PodCliqueList{}
			claimsBefore := &resourcev1.ResourceClaimList{}
			require.NoError(t, cl.List(t.Context(), pclqsBefore))
			require.NoError(t, cl.List(t.Context(), claimsBefore))

			indices, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsToObserve, pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Equal(t, tc.wantPCSReplicaIndices, indices)
			assert.Zero(t, getCalls, "observation must not fetch parents")
			assert.Equal(t, pcsBefore, pcsToObserve)
			assert.Equal(t, pcsReplicaIndicesBefore, pcsReplicaIndices)

			pclqsAfter := &grovecorev1beta1.PodCliqueList{}
			claimsAfter := &resourcev1.ResourceClaimList{}
			require.NoError(t, cl.List(t.Context(), pclqsAfter))
			require.NoError(t, cl.List(t.Context(), claimsAfter))
			assert.Equal(t, pclqsBefore, pclqsAfter)
			assert.Equal(t, claimsBefore, claimsAfter)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesSkipsListingForEmptyPCSReplicaIndices
// verifies that nil and empty PCS replica indices require no resource listing.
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

			pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").Build()
			listCalls := 0
			cl := fake.NewClientBuilder().
				WithScheme(groveclientscheme.Scheme).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
						listCalls++
						return apierrors.NewServiceUnavailable("unexpected resource listing")
					},
				}).
				Build()
			r := _resource{client: cl}

			indices, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, tc.pcsReplicaIndices,
			)

			require.NoError(t, err)
			assert.Nil(t, indices)
			assert.Zero(t, listCalls)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesPropagatesListErrors verifies error
// classification and ensures listing failures discard partial observations.
func TestReplicaIndicesWithRemainingResourcesPropagatesListErrors(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name          string
		listGVK       schema.GroupVersionKind
		wantErrorCode grovecorev1beta1.ErrorCode
	}{
		{
			name:          "reports a member PodClique listing failure",
			listGVK:       grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueList"),
			wantErrorCode: errCodeListPodClique,
		},
		{
			name:          "discards observed PCLQs when ResourceClaim listing fails",
			listGVK:       resourcev1.SchemeGroupVersion.WithKind("ResourceClaimList"),
			wantErrorCode: errCodeListResourceClaims,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").Build()
			listError := apierrors.NewServiceUnavailable("resource listing failed")
			cl := testutils.NewTestClientBuilder().
				WithObjects(memberPodCliqueForPCSReplica(pcs, 2)).
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					tc.listGVK,
					nil,
					listError,
				).
				Build()
			r := _resource{client: cl}

			indices, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{2},
			)

			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, tc.wantErrorCode, observationError.Code)
			assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
			assert.Same(t, listError, observationError.Cause)
			assert.ErrorIs(t, err, listError)
			assert.Nil(t, indices)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesRejectsInvalidPCSReplicaIndexLabels
// verifies that invalid assignment labels cause errors and discard partial results.
func TestReplicaIndicesWithRemainingResourcesRejectsInvalidPCSReplicaIndexLabels(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("demo-with-dashes", "default", "pcs-uid").Build()
	testCases := []struct {
		name      string
		object    client.Object
		wantCause error
	}{
		{
			name: "rejects a member PodClique without a PCS replica-index label",
			object: memberPodCliqueForPCSReplica(pcs, 2, func(pclq *grovecorev1beta1.PodClique) {
				delete(pclq.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
			}),
		},
		{
			name: "rejects an empty member PodClique PCS replica-index label",
			object: memberPodCliqueForPCSReplica(pcs, 2, func(pclq *grovecorev1beta1.PodClique) {
				pclq.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = ""
			}),
			wantCause: strconv.ErrSyntax,
		},
		{
			name: "rejects a malformed member PodClique PCS replica-index label",
			object: memberPodCliqueForPCSReplica(pcs, 2, func(pclq *grovecorev1beta1.PodClique) {
				pclq.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
			}),
			wantCause: strconv.ErrSyntax,
		},
		{
			name: "does not fall back when a claim PCS replica-index label is empty",
			object: pcsgResourceClaimForPCSReplica(pcs, 2, nil, func(claim *resourcev1.ResourceClaim) {
				claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = ""
			}),
			wantCause: strconv.ErrSyntax,
		},
		{
			name: "does not fall back when a claim PCS replica-index label is malformed",
			object: pcsgResourceClaimForPCSReplica(pcs, 2, nil, func(claim *resourcev1.ResourceClaim) {
				claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
			}),
			wantCause: strconv.ErrSyntax,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := testutils.NewTestClientBuilder().
				WithObjects(memberPodCliqueForPCSReplica(pcs, 0), tc.object).
				Build()
			r := _resource{client: cl}

			indices, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{0, 2},
			)

			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeGetPCSReplicaIndex, observationError.Code)
			assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
			assert.NotNil(t, observationError.Cause)
			if tc.wantCause != nil {
				assert.ErrorIs(t, err, tc.wantCause)
			}
			assert.Nil(t, indices)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesExcludesUnrelatedResources verifies
// namespace, label, and controller filtering before PCS replica-index parsing.
func TestReplicaIndicesWithRemainingResourcesExcludesUnrelatedResources(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").
		WithReplicas(5).
		Build()
	testCases := []struct {
		name           string
		changeMetadata func(metav1.Object)
	}{
		{
			name: "excludes resources in another namespace",
			changeMetadata: func(obj metav1.Object) {
				obj.SetNamespace("other")
			},
		},
		{
			name: "excludes resources associated with another PCS",
			changeMetadata: func(obj metav1.Object) {
				obj.GetLabels()[apicommon.LabelPartOfKey] = "other-pcs"
			},
		},
		{
			name: "excludes resources managed by another component",
			changeMetadata: func(obj metav1.Object) {
				obj.GetLabels()[apicommon.LabelComponentKey] = "other-component"
			},
		},
		{
			name: "excludes resources not labeled as Grove-managed",
			changeMetadata: func(obj metav1.Object) {
				obj.GetLabels()[apicommon.LabelManagedByKey] = "other-manager"
			},
		},
		{
			name: "excludes resources without an owner reference",
			changeMetadata: func(obj metav1.Object) {
				obj.SetOwnerReferences(nil)
			},
		},
		{
			name: "excludes non-controller PCSG references",
			changeMetadata: func(obj metav1.Object) {
				references := obj.GetOwnerReferences()
				references[0].Controller = new(false)
				references[0].BlockOwnerDeletion = new(false)
				obj.SetOwnerReferences(references)
			},
		},
		{
			name: "excludes resources controlled directly by the PCS",
			changeMetadata: func(obj metav1.Object) {
				obj.SetOwnerReferences([]metav1.OwnerReference{
					*metav1.NewControllerRef(
						pcs,
						grovecorev1beta1.SchemeGroupVersion.WithKind(apiconstants.KindPodCliqueSet),
					),
				})
			},
		},
		{
			name: "excludes resources controlled by a PodClique",
			changeMetadata: func(obj metav1.Object) {
				references := obj.GetOwnerReferences()
				references[0].Kind = apiconstants.KindPodClique
				references[0].Name = "pcs-2-worker"
				references[0].UID = "pclq-uid"
				obj.SetOwnerReferences(references)
			},
		},
		{
			name: "excludes same-kind controllers from another API group",
			changeMetadata: func(obj metav1.Object) {
				references := obj.GetOwnerReferences()
				references[0].APIVersion = "other.example.io/v1"
				obj.SetOwnerReferences(references)
			},
		},
		{
			name: "excludes malformed controller API versions",
			changeMetadata: func(obj metav1.Object) {
				references := obj.GetOwnerReferences()
				references[0].APIVersion = "grove.io/v1/invalid"
				obj.SetOwnerReferences(references)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pclq := memberPodCliqueForPCSReplica(pcs, 2, func(pclq *grovecorev1beta1.PodClique) {
				pclq.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
				tc.changeMetadata(pclq)
			})
			claim := pcsgResourceClaimForPCSReplica(pcs, 2, nil, func(claim *resourcev1.ResourceClaim) {
				claim.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
				tc.changeMetadata(claim)
			})
			cl := testutils.NewTestClientBuilder().
				WithObjects(
					memberPodCliqueForPCSReplica(pcs, 0),
					pcsgResourceClaimForPCSReplica(pcs, 4, nil),
					pclq,
					claim,
				).
				Build()
			r := _resource{client: cl}

			indices, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{0, 2, 4},
			)

			require.NoError(t, err)
			assert.Equal(t, []int{0, 4}, indices)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesFindsPCSGOwnedPodCliquesAndResourceClaims
// verifies that member PodCliques and PCSG-owned ResourceClaims contribute their
// PCS replica indices to the returned slice even when:
//
//   - Their PCSG controller references use the v1alpha1 API version.
//   - Their PCSG controller references follow other, non-controller owner references.
func TestReplicaIndicesWithRemainingResourcesFindsPCSGOwnedPodCliquesAndResourceClaims(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").
		WithReplicas(5).
		Build()
	testCases := []struct {
		name           string
		changeMetadata func(metav1.Object)
	}{
		{
			name: "includes PCS replica indices for PodCliques and ResourceClaims whose PCSG controller references use v1alpha1",
			changeMetadata: func(obj metav1.Object) {
				references := obj.GetOwnerReferences()
				references[0].APIVersion = grovecorev1beta1.SchemeGroupVersion.Group + "/v1alpha1"
				obj.SetOwnerReferences(references)
			},
		},
		{
			name: "includes PCS replica indices for PodCliques and ResourceClaims whose PCSG controller references are not first",
			changeMetadata: func(obj metav1.Object) {
				references := []metav1.OwnerReference{
					{
						APIVersion: "v1",
						Kind:       "ConfigMap",
						Name:       "unrelated",
						UID:        "unrelated-uid",
						Controller: new(false),
					},
				}
				obj.SetOwnerReferences(append(references, obj.GetOwnerReferences()...))
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pclq := memberPodCliqueForPCSReplica(pcs, 2, func(pclq *grovecorev1beta1.PodClique) {
				tc.changeMetadata(pclq)
			})
			claim := pcsgResourceClaimForPCSReplica(pcs, 4, nil, func(claim *resourcev1.ResourceClaim) {
				delete(claim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
				tc.changeMetadata(claim)
			})
			cl := testutils.NewTestClientBuilder().WithObjects(pclq, claim).Build()
			r := _resource{client: cl}

			indices, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{2, 4},
			)

			require.NoError(t, err)
			assert.Equal(t, []int{2, 4}, indices)
		})
	}
}

// TestReplicaIndicesWithRemainingResourcesUsesPCSGNameWhenResourceClaimPCSIndexIsMissing
// verifies how PCSG-owned ResourceClaims without a PCS replica-index label are observed.
//
//   - The ResourceClaim's PCSG name label must match its controller-reference name.
//   - That name must follow <PCS-name>-<PCS-replica-index>-<scaling-group-name>.
//   - Valid metadata supplies the PCS replica index to include in the returned slice.
//   - Invalid metadata returns an error and discards any previously observed indices.
func TestReplicaIndicesWithRemainingResourcesUsesPCSGNameWhenResourceClaimPCSIndexIsMissing(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("demo-with-dashes", "default", "pcs-uid").
		WithReplicas(13).
		Build()
	testCases := []struct {
		name                  string
		pcsgLabel             *string
		controllerName        string
		wantPCSReplicaIndices []int
		wantError             bool
		wantCause             error
	}{
		{
			name:                  "includes PCS replica index 2 in the result when the scaling-group suffix contains dots and hyphens",
			pcsgLabel:             new("demo-with-dashes-2-batch.workers-east"),
			controllerName:        "demo-with-dashes-2-batch.workers-east",
			wantPCSReplicaIndices: []int{0, 2},
		},
		{
			name:                  "includes PCS replica index 12 from the PCSG name, not index 2 from the ResourceClaim name",
			pcsgLabel:             new("demo-with-dashes-12-workers"),
			controllerName:        "demo-with-dashes-12-workers",
			wantPCSReplicaIndices: []int{0, 12},
		},
		{
			name:                  "includes PCS replica index 0 in the result when the PCSG name contains index 0",
			pcsgLabel:             new("demo-with-dashes-0-workers"),
			controllerName:        "demo-with-dashes-0-workers",
			wantPCSReplicaIndices: []int{0},
		},
		{
			name:           "returns an error when the ResourceClaim has no PCSG name label",
			controllerName: "demo-with-dashes-2-workers",
			wantError:      true,
		},
		{
			name:           "returns an error when the ResourceClaim's PCSG name label is empty",
			pcsgLabel:      new(""),
			controllerName: "demo-with-dashes-2-workers",
			wantError:      true,
		},
		{
			name:           "returns an error when the ResourceClaim's PCSG name label differs from its controller-reference name",
			pcsgLabel:      new("demo-with-dashes-2-workers"),
			controllerName: "demo-with-dashes-4-workers",
			wantError:      true,
		},
		{
			name:           "returns an error when the PCSG name starts with a different PCS name",
			pcsgLabel:      new("other-2-workers"),
			controllerName: "other-2-workers",
			wantError:      true,
		},
		{
			name:           "returns an error when the PCSG name has no separator after the PCS replica index",
			pcsgLabel:      new("demo-with-dashes-2"),
			controllerName: "demo-with-dashes-2",
			wantError:      true,
		},
		{
			name:           "returns an error when the PCSG name has an empty scaling-group suffix",
			pcsgLabel:      new("demo-with-dashes-2-"),
			controllerName: "demo-with-dashes-2-",
			wantError:      true,
		},
		{
			name:           "returns an error when the PCSG name omits the PCS replica index",
			pcsgLabel:      new("demo-with-dashes--workers"),
			controllerName: "demo-with-dashes--workers",
			wantError:      true,
			wantCause:      strconv.ErrSyntax,
		},
		{
			name:           "returns an error when the PCSG name contains a nonnumeric PCS replica index",
			pcsgLabel:      new("demo-with-dashes-invalid-workers"),
			controllerName: "demo-with-dashes-invalid-workers",
			wantError:      true,
			wantCause:      strconv.ErrSyntax,
		},
		{
			name:           "returns an error when the PCSG name contains a negative PCS replica index",
			pcsgLabel:      new("demo-with-dashes--2-workers"),
			controllerName: "demo-with-dashes--2-workers",
			wantError:      true,
			wantCause:      strconv.ErrSyntax,
		},
		{
			name:           "returns an error when the PCS replica index in the PCSG name overflows int",
			pcsgLabel:      new("demo-with-dashes-999999999999999999999999-workers"),
			controllerName: "demo-with-dashes-999999999999999999999999-workers",
			wantError:      true,
			wantCause:      strconv.ErrRange,
		},
		{
			name:           "returns an error when the PCS replica index in the PCSG name has a leading zero",
			pcsgLabel:      new("demo-with-dashes-02-workers"),
			controllerName: "demo-with-dashes-02-workers",
			wantError:      true,
		},
		{
			name:           "returns an error when the scaling-group suffix of the PCSG name is not a valid DNS subdomain",
			pcsgLabel:      new("demo-with-dashes-2--workers"),
			controllerName: "demo-with-dashes-2--workers",
			wantError:      true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			claim := pcsgResourceClaimForPCSReplica(pcs, 2, nil, func(claim *resourcev1.ResourceClaim) {
				delete(claim.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
				delete(claim.Labels, apicommon.LabelPodCliqueScalingGroup)
				if tc.pcsgLabel != nil {
					claim.Labels[apicommon.LabelPodCliqueScalingGroup] = *tc.pcsgLabel
				}
				claim.OwnerReferences[0].Name = tc.controllerName
				claim.OwnerReferences[0].UID = types.UID(tc.controllerName + "-uid")
			})
			cl := testutils.NewTestClientBuilder().
				WithObjects(memberPodCliqueForPCSReplica(pcs, 0), claim).
				Build()
			r := _resource{client: cl}

			before := &resourcev1.ResourceClaim{}
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(claim), before))

			indices, err := r.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs, []int{0, 2, 12},
			)

			after := &resourcev1.ResourceClaim{}
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(claim), after))
			assert.Equal(t, before, after)

			if tc.wantError {
				var observationError *groveerr.GroveError
				require.ErrorAs(t, err, &observationError)
				assert.Equal(t, errCodeGetPCSReplicaIndex, observationError.Code)
				assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
				assert.NotNil(t, observationError.Cause)
				if tc.wantCause != nil {
					assert.ErrorIs(t, err, tc.wantCause)
				}
				assert.Nil(t, indices)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.wantPCSReplicaIndices, indices)
		})
	}
}

// pcsgOwnerForPCSReplica builds a PCSG identity for descendant fixtures.
func pcsgOwnerForPCSReplica(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) *grovecorev1beta1.PodCliqueScalingGroup {
	pcsgName := apicommon.GeneratePodCliqueScalingGroupName(
		apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex},
		"workers",
	)
	return testutils.NewPodCliqueScalingGroupBuilder(
		pcsgName, pcs.Namespace, pcs.Name, pcsReplicaIndex,
	).WithReplicas(2).WithOptions(func(pcsg *grovecorev1beta1.PodCliqueScalingGroup) {
		pcsg.UID = types.UID(pcsgName + "-uid")
		pcsg.OwnerReferences = []metav1.OwnerReference{
			*metav1.NewControllerRef(pcs, grovecorev1beta1.SchemeGroupVersion.WithKind(apiconstants.KindPodCliqueSet)),
		}
	}).Build()
}

// memberPodCliqueForPCSReplica builds a PCSG member in the specified PCS replica.
// Options are applied after the default labels and controller reference.
func memberPodCliqueForPCSReplica(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int, options ...testutils.PCLQOption) *grovecorev1beta1.PodClique {
	const pcsgReplicaIndex = 1

	pcsg := pcsgOwnerForPCSReplica(pcs, pcsReplicaIndex)
	pclqName := apicommon.GeneratePodCliqueName(
		apicommon.ResourceNameReplica{Name: pcsg.Name, Replica: pcsgReplicaIndex},
		"worker",
	)
	return testutils.NewPCSGPodCliqueBuilder(
		pclqName, pcs.Namespace, pcs.Name, pcsg.Name, pcsReplicaIndex, pcsgReplicaIndex,
	).WithOptions(func(pclq *grovecorev1beta1.PodClique) {
		pclq.UID = types.UID(pclqName + "-uid")
		pclq.OwnerReferences = []metav1.OwnerReference{
			*metav1.NewControllerRef(pcsg, grovecorev1beta1.SchemeGroupVersion.WithKind(apiconstants.KindPodCliqueScalingGroup)),
		}
	}).WithOptions(options...).Build()
}

// pcsgResourceClaimForPCSReplica builds a PCSG-owned claim in the specified PCS replica.
// A nil pcsgReplicaIndex selects AllReplicas; a non-nil index selects PerReplica.
// Options are applied after the default labels and controller reference.
func pcsgResourceClaimForPCSReplica(
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndex int,
	pcsgReplicaIndex *int,
	options ...func(*resourcev1.ResourceClaim),
) *resourcev1.ResourceClaim {
	pcsg := pcsgOwnerForPCSReplica(pcs, pcsReplicaIndex)
	claimName := resourceclaim.AllReplicasRCName(pcsg.Name, "gpu")
	claimLabels := resourceclaim.ResourceClaimLabels(pcs.Name)
	claimLabels[apicommon.LabelPodCliqueScalingGroup] = pcsg.Name
	claimLabels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(pcsReplicaIndex)
	if pcsgReplicaIndex != nil {
		claimName = resourceclaim.PerReplicaRCName(pcsg.Name, *pcsgReplicaIndex, "gpu")
		claimLabels[apicommon.LabelPodCliqueScalingGroupReplicaIndex] = strconv.Itoa(*pcsgReplicaIndex)
	}

	claim := &resourcev1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      claimName,
			Namespace: pcs.Namespace,
			UID:       types.UID(claimName + "-uid"),
			Labels:    claimLabels,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(pcsg, grovecorev1beta1.SchemeGroupVersion.WithKind(apiconstants.KindPodCliqueScalingGroup)),
			},
		},
	}
	for _, option := range options {
		option(claim)
	}
	return claim
}

type podCliqueMutationOwnershipCase struct {
	name            string
	ownerReferences []metav1.OwnerReference
	pclqExists      bool
	terminating     bool
	wantRejected    bool
}

func podCliqueMutationOwnershipCases(pcsgObjectMeta metav1.ObjectMeta) []podCliqueMutationOwnershipCase {
	currentController := metav1.OwnerReference{
		APIVersion:         grovecorev1beta1.SchemeGroupVersion.String(),
		Kind:               apiconstants.KindPodCliqueScalingGroup,
		Name:               pcsgObjectMeta.Name,
		UID:                pcsgObjectMeta.UID,
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}
	previousController := currentController
	previousController.UID = "previous-pcsg-uid"
	nonController := currentController
	nonController.Controller = ptr.To(false)
	unspecifiedController := currentController
	unspecifiedController.Controller = nil
	controllerWithoutUID := currentController
	controllerWithoutUID.UID = ""
	otherController := currentController
	otherController.Name += "-other"
	otherController.UID = "other-pcsg-uid"
	otherOwner := otherController
	otherOwner.Controller = ptr.To(false)

	return []podCliqueMutationOwnershipCase{
		{name: "rejects previous owner even when inventory says missing", ownerReferences: []metav1.OwnerReference{previousController}, wantRejected: true},
		{name: "rejects previous owner when inventory says existing", ownerReferences: []metav1.OwnerReference{previousController}, pclqExists: true, wantRejected: true},
		{name: "rejects terminating previous-owner child", ownerReferences: []metav1.OwnerReference{previousController}, terminating: true, wantRejected: true},
		{name: "rejects terminating previous-owner child listed in inventory", ownerReferences: []metav1.OwnerReference{previousController}, pclqExists: true, terminating: true, wantRejected: true},
		{name: "rejects previous controller after a non-controller reference", ownerReferences: []metav1.OwnerReference{otherOwner, previousController}, wantRejected: true},
		{name: "rejects existing child without owner references", wantRejected: true},
		{name: "matching non-controller UID does not permit adoption", ownerReferences: []metav1.OwnerReference{nonController}, wantRejected: true},
		{name: "unspecified controller flag does not permit adoption", ownerReferences: []metav1.OwnerReference{unspecifiedController}, wantRejected: true},
		{name: "controller without UID does not permit adoption", ownerReferences: []metav1.OwnerReference{controllerWithoutUID}, wantRejected: true},
		{name: "rejects a different named controller", ownerReferences: []metav1.OwnerReference{otherController}, pclqExists: true, wantRejected: true},
		{name: "matching non-controller cannot override previous controller", ownerReferences: []metav1.OwnerReference{nonController, previousController}, wantRejected: true},
		{name: "allows current controller", ownerReferences: []metav1.OwnerReference{currentController}, pclqExists: true},
		{name: "allows current controller after a non-controller reference", ownerReferences: []metav1.OwnerReference{otherOwner, currentController}, pclqExists: true},
	}
}

func newPodCliqueMutationSnapshot() *syncSnapshot {
	template := testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(4).WithMinAvailable(2).
		WithPodSpec(corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Image: "new-image"}}}).Build()
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "pcs-uid").
		WithPodCliqueSetGenerationHash(ptr.To("current-generation")).
		WithUpdateStrategy(&grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.OnDeleteStrategy}).
		WithPodCliqueTemplateSpec(template).Build()
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-sg", "default", pcs.Name, 0).
		WithCliqueNames([]string{"worker"}).
		WithOptions(func(group *grovecorev1beta1.PodCliqueScalingGroup) { group.UID = "current-pcsg-uid" }).Build()
	return &syncSnapshot{pcs: pcs, pcsg: pcsg, pgm: newAnchorPodGangMap(), latestRevision: latestMemberRevision(pcs)}
}

// latestMemberRevision returns the revision that resolveMemberRevisions records for spec.template when no member
// carries a pod template hash forward.
func latestMemberRevision(pcs *grovecorev1beta1.PodCliqueSet) memberRevision {
	return memberRevision{
		name:           pcs.Status.UpdateRevision,
		pcsTemplate:    &pcs.Spec.Template,
		generationHash: ptr.Deref(pcs.Status.CurrentGenerationHash, ""),
	}
}

func newPodCliqueMutationCandidate(ss *syncSnapshot, tc podCliqueMutationOwnershipCase) *grovecorev1beta1.PodClique {
	return testutils.NewPCSGPodCliqueBuilder(ss.pcsg.Name+"-0-worker", ss.pcsg.Namespace, ss.pcs.Name, ss.pcsg.Name, 0, 0).
		WithReplicas(7).
		WithLabels(map[string]string{apicommon.LabelPodCliqueSetGenerationHash: "previous-generation"}).
		WithOptions(func(pclq *grovecorev1beta1.PodClique) {
			pclq.UID = "existing-pclq-uid"
			pclq.OwnerReferences = slices.Clone(tc.ownerReferences)
			pclq.Annotations = map[string]string{apiconstants.AnnotationPodCliqueScalingGroupPodIndexOffset: "19"}
			pclq.Finalizers = []string{apiconstants.FinalizerPodClique}
			if tc.terminating {
				pclq.DeletionTimestamp = ptr.To(metav1.Now())
			}
		}).Build()
}

func gpuContainer(name string, gpus int) corev1.Container {
	return corev1.Container{
		Name: name,
		Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{constants.GPUResourceName: resource.MustParse(fmt.Sprintf("%d", gpus))},
		},
	}
}

func cpuContainer(name string, cpus int) corev1.Container {
	return corev1.Container{
		Name: name,
		Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(fmt.Sprintf("%d", cpus))},
		},
	}
}

// newBuildResourcePCS builds a single-clique PodCliqueSet used by buildResource tests, with the given
// clique annotations and containers.
func newBuildResourcePCS(cliqueName string, cliqueAnnotations map[string]string, containers, initContainers []corev1.Container) *grovecorev1beta1.PodCliqueSet {
	cliqueBuilder := testutils.NewPodCliqueTemplateSpecBuilder(cliqueName).
		WithReplicas(1).
		WithMinAvailable(1).
		WithPodSpec(corev1.PodSpec{Containers: containers, InitContainers: initContainers})
	if len(cliqueAnnotations) > 0 {
		cliqueBuilder = cliqueBuilder.WithAnnotations(cliqueAnnotations)
	}
	return testutils.NewPodCliqueSetBuilder("test-pcs", "default", "uid").
		WithPodCliqueSetGenerationHash(new("current-generation")).
		WithCliqueStartupType(ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder)).
		WithPodCliqueTemplateSpec(cliqueBuilder.Build()).
		Build()
}

// newBuildResourcePCSG builds the PodCliqueScalingGroup for replica index 0 that owns the worker
// clique, with the given annotations.
func newBuildResourcePCSG(pcsgAnnotations map[string]string) *grovecorev1beta1.PodCliqueScalingGroup {
	pcsg := testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-sg", "default", "test-pcs", 0).
		WithMinAvailable(1).
		WithCliqueNames([]string{"worker"}).
		Build()
	pcsg.Annotations = pcsgAnnotations
	return pcsg
}

// newAnchorPodGangMap builds a PodGangMap whose anchor entry owns PodCliqueScalingGroup replica index
// 0, so buildResource resolves the PodGang name from this entry's epoch.
func newAnchorPodGangMap() *grovecorev1beta1.PodGangMap {
	return testutils.NewPodGangMapBuilder("test-pcs", "default", "uid", 0).WithEntries(
		testutils.NewPodGangEntryBuilder("hash", "1000").
			WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
			WithPCSGReplicaIndices(map[string][]int32{"sg": {0}}).Build(),
	).Build()
}

// emptyMemberPodClique returns a bare PodClique that buildResource fills in.
func emptyMemberPodClique(name string) *grovecorev1beta1.PodClique {
	return &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
}

// assertPodLevelMNNVLClaim asserts the pod-level MNNVL resource claim and, when set, its resource
// claim template name.
func assertPodLevelMNNVLClaim(t *testing.T, pclq *grovecorev1beta1.PodClique, expectClaim bool, expectedRCTName string) {
	t.Helper()
	if !expectClaim {
		assert.Empty(t, pclq.Spec.PodSpec.ResourceClaims, "expected no pod-level claims")
		return
	}
	require.Len(t, pclq.Spec.PodSpec.ResourceClaims, 1, "expected pod-level MNNVL claim")
	assert.Equal(t, mnnvl.MNNVLClaimName, pclq.Spec.PodSpec.ResourceClaims[0].Name)
	if expectedRCTName != "" {
		require.NotNil(t, pclq.Spec.PodSpec.ResourceClaims[0].ResourceClaimTemplateName)
		assert.Equal(t, expectedRCTName, *pclq.Spec.PodSpec.ResourceClaims[0].ResourceClaimTemplateName)
	}
}

// assertContainerMNNVLClaims asserts which containers carry the MNNVL claim and which do not.
func assertContainerMNNVLClaims(t *testing.T, containers []corev1.Container, wantWithClaim, wantWithoutClaim []string) {
	t.Helper()
	withClaim, withoutClaim := triageContainersByMNNVLClaim(containers)
	assert.ElementsMatch(t, wantWithClaim, withClaim, "containers with MNNVL claims should match expected")
	assert.ElementsMatch(t, wantWithoutClaim, withoutClaim, "containers without MNNVL claims should match expected")
}

// hasEnvVar reports whether an env var with the given name exists in the slice.
func hasEnvVar(envVars []corev1.EnvVar, name string) bool {
	for _, ev := range envVars {
		if ev.Name == name {
			return true
		}
	}
	return false
}

// triageContainersByMNNVLClaim separates containers into those with the MNNVL claim and those without.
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
