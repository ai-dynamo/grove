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
	"strings"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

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

// TestCreateOrUpdatePCLQsDuringCoherentUpdate verifies that an existing PodClique of a replica that keeps its running
// revision keeps its spec and revision, and that a replica under update is built from spec.template.
func TestCreateOrUpdatePCLQsDuringCoherentUpdate(t *testing.T) {
	f := newCoherentUpdateFixture(t)
	leader0 := f.runningPCLQ("leader")
	worker0 := f.runningPCLQ("worker")
	cl := testutils.SetupFakeClient(f.pcs, f.oldRevision, f.newRevision, leader0, worker0)
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: record.NewFakeRecorder(20)}

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name, worker0.Name}, []int{0, 1}))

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

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name}, []int{0}))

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

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name, worker0.Name}, []int{0, 1}))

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
