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

package podgang

import (
	"context"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apicommonconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	"github.com/ai-dynamo/grove/operator/internal/scheduler/volcano"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"
	testscheduler "github.com/ai-dynamo/grove/operator/test/utils/scheduler"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	volcanov1beta1 "volcano.sh/apis/pkg/apis/scheduling/v1beta1"
)

const (
	resyncPCSName   = "volcano"
	resyncNamespace = "default"
	resyncPCSUID    = types.UID("pcs-uid")
)

func newQueueResyncPCS(cliqueQueue string) *grovecorev1beta1.PodCliqueSet {
	return testutils.NewPodCliqueSetBuilder(resyncPCSName, resyncNamespace, resyncPCSUID).
		WithReplicas(1).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithReplicas(1).
				WithMinAvailable(1).
				WithAnnotations(map[string]string{volcano.QueueAnnotationKey: cliqueQueue}).
				WithPodSpec(corev1.PodSpec{
					SchedulerName: string(configv1beta1.SchedulerNameVolcano),
					Containers:    []corev1.Container{{Name: "worker", Image: "test:latest"}},
				}).
				Build(),
		).
		Build()
}

func newQueueResyncPodGang(name string, ownerUID types.UID) *groveschedulerv1alpha1.PodGang {
	return testutils.NewPodGangBuilder(name, resyncNamespace).
		WithManaged(true).
		WithSchedulerName(string(configv1beta1.SchedulerNameVolcano)).
		WithLabels(map[string]string{apicommon.LabelPartOfKey: resyncPCSName}).
		WithOwnerReference(apicommonconstants.KindPodCliqueSet, resyncPCSName, ownerUID).
		WithPodGroup(name+"-worker", 1).
		Build()
}

func TestPodCliqueTemplateMetadataChangedPredicate(t *testing.T) {
	pred := podCliqueTemplateMetadataChangedPredicate()
	base := newQueueResyncPCS("queue-a")

	queueChanged := base.DeepCopy()
	queueChanged.Spec.Template.Cliques[0].Annotations[volcano.QueueAnnotationKey] = "queue-b"
	labelChanged := base.DeepCopy()
	labelChanged.Spec.Template.Cliques[0].Labels = map[string]string{"kai.scheduler/queue": "queue-b"}
	replicasChanged := base.DeepCopy()
	replicasChanged.Spec.Replicas = 2
	metadataChanged := base.DeepCopy()
	metadataChanged.Annotations = map[string]string{"example.com/note": "x"}

	assert.True(t, pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: queueChanged}), "clique template annotation change")
	assert.True(t, pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: labelChanged}), "clique template label change")
	assert.False(t, pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: base.DeepCopy()}), "no change")
	assert.False(t, pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: replicasChanged}), "unrelated spec change")
	assert.False(t, pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: metadataChanged}), "PodCliqueSet metadata is mirrored onto the PodGang")
	assert.False(t, pred.Create(event.CreateEvent{Object: base}), "Create")
	assert.False(t, pred.Delete(event.DeleteEvent{Object: base}), "Delete")
	assert.False(t, pred.Generic(event.GenericEvent{Object: base}), "Generic")
}

func TestMapPodCliqueSetToPodGangs(t *testing.T) {
	pcs := newQueueResyncPCS("queue-a")
	owned := newQueueResyncPodGang("volcano-0", resyncPCSUID)
	staleOwner := newQueueResyncPodGang("volcano-1", "old-pcs-uid")
	unmanaged := newQueueResyncPodGang("volcano-2", resyncPCSUID)
	delete(unmanaged.Labels, apicommon.LabelManagedByKey)
	otherPCS := testutils.NewPodGangBuilder("other-0", resyncNamespace).
		WithManaged(true).
		WithLabels(map[string]string{apicommon.LabelPartOfKey: "other"}).
		WithOwnerReference(apicommonconstants.KindPodCliqueSet, "other", "other-uid").
		Build()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, owned, staleOwner, unmanaged, otherPCS).Build()

	got := mapPodCliqueSetToPodGangs(cl)(context.Background(), pcs)

	assert.Equal(t, []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(owned)}}, got)
}

// TestReconcileResyncsVolcanoQueueAfterCliqueQueueChange updates the clique-only queue of an existing
// workload and checks that the PodCliqueSet watch resyncs its Volcano PodGroup into the new queue.
func TestReconcileResyncsVolcanoQueueAfterCliqueQueueChange(t *testing.T) {
	ctx := context.Background()
	scheme := testscheduler.NewVolcanoScheme(t)
	pcs := newQueueResyncPCS("queue-a")
	podGang := newQueueResyncPodGang("volcano-0", resyncPCSUID)
	cl := testscheduler.NewVolcanoClient(t, pcs, podGang)
	backend := volcano.New(cl, scheme, record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano})
	reconciler := &Reconciler{Client: cl, schedRegistry: &testutils.FakeSchedulerRegistry{
		Backends:       map[string]scheduler.Backend{backend.Name(): backend},
		DefaultBackend: backend.Name(),
	}}
	podGroupQueue := func() string {
		podGroup := &volcanov1beta1.PodGroup{}
		require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGang), podGroup))
		return podGroup.Spec.Queue
	}

	_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(podGang)})
	require.NoError(t, err)
	require.Equal(t, "queue-a", podGroupQueue())

	oldPCS := &grovecorev1beta1.PodCliqueSet{}
	require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(pcs), oldPCS))
	newPCS := oldPCS.DeepCopy()
	newPCS.Spec.Template.Cliques[0].Annotations[volcano.QueueAnnotationKey] = "queue-b"
	require.NoError(t, cl.Update(ctx, newPCS))

	require.True(t, podCliqueTemplateMetadataChangedPredicate().Update(event.UpdateEvent{ObjectOld: oldPCS, ObjectNew: newPCS}))
	requests := mapPodCliqueSetToPodGangs(cl)(ctx, newPCS)
	require.Equal(t, []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(podGang)}}, requests)
	for _, req := range requests {
		_, err := reconciler.Reconcile(ctx, req)
		require.NoError(t, err)
	}
	assert.Equal(t, "queue-b", podGroupQueue())
}
