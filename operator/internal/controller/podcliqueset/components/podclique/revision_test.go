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
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveclientscheme "github.com/ai-dynamo/grove/operator/internal/client"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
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

// runningPCLQ returns a PodClique built from the old revision.
func (f coherentUpdateFixture) runningPCLQ(cliqueName string, replica int32) *grovecorev1beta1.PodClique {
	return testutils.NewPodCliqueBuilder(f.pcs.Name, f.pcs.UID, cliqueName, f.pcs.Namespace, replica).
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

// TestCreateOrUpdatePCLQsRebuildsMissingPCLQFromReplicaRevision verifies #941: a missing PodClique of a replica
// that keeps its running revision is rebuilt from that revision, so the replica does not mix revisions. A replica
// under update is built from spec.template.
func TestCreateOrUpdatePCLQsRebuildsMissingPCLQFromReplicaRevision(t *testing.T) {
	f := newCoherentUpdateFixture(t)
	leader0 := f.runningPCLQ("leader", 0)
	cl := testutils.SetupFakeClient(f.pcs, f.oldRevision, f.newRevision, leader0)
	r := _resource{client: cl, scheme: groveclientscheme.Scheme, eventRecorder: record.NewFakeRecorder(20)}

	require.NoError(t, r.createOrUpdatePCLQs(t.Context(), logr.Discard(), f.pcs, []string{leader0.Name}, []int{0, 1}))

	get := func(cliqueName string, replica int) *grovecorev1beta1.PodClique {
		pclq := &grovecorev1beta1.PodClique{}
		name := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: f.pcs.Name, Replica: replica}, cliqueName)
		require.NoError(t, cl.Get(t.Context(), client.ObjectKey{Namespace: f.pcs.Namespace, Name: name}, pclq))
		return pclq
	}
	oldTemplate, err := controllerrevision.DecodeTemplate(f.oldRevision.Data.Raw)
	require.NoError(t, err)

	worker0 := get("worker", 0)
	assert.Equal(t, oldTemplate.Cliques[1].Spec.PodSpec.Containers[0].Image, worker0.Spec.PodSpec.Containers[0].Image, "replica 0 must not get the new template")
	assert.Equal(t, f.oldRevision.Name, worker0.Labels[apicommon.LabelPodCliqueSetRevision])
	assert.Equal(t, "old-generation", worker0.Labels[apicommon.LabelPodCliqueSetGenerationHash])
	assert.Equal(t, componentutils.ComputePCLQPodTemplateHash(oldTemplate.Cliques[1], oldTemplate.PriorityClassName), worker0.Labels[apicommon.LabelPodTemplateHash])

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
	leader0 := f.runningPCLQ("leader", 0)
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
