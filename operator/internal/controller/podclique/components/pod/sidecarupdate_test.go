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

package pod

import (
	"fmt"
	"strings"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grove "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var (
	originalRuntime = "repo/runtime:1.8.0@sha256:" + strings.Repeat("a", 64)
	updatedRuntime  = "repo/runtime:1.8.0@sha256:" + strings.Repeat("b", 64)
)

func targetRuntime(ss *syncSnapshot, image, uid string) {
	template := ss.pcs.Spec.Template.Cliques[0]
	template.Spec.PodSpec.InitContainers[1].Image = image
	ss.expectedPodTemplateHash = componentutils.ComputePCLQPodTemplateHash(template, "")
	ss.pclq.Labels = map[string]string{apicommon.LabelPodTemplateHash: ss.expectedPodTemplateHash}
	ss.pcs.Annotations = map[string]string{
		apiconstants.AnnotationSidecarUpdate: fmt.Sprintf(
			`{"clique":"worker","container":"runtime","image":%q,"podUID":%q}`, image, uid),
	}
}

func sidecarSnapshot() *syncSnapshot {
	pcs := &grove.PodCliqueSet{}
	pcs.Name, pcs.Namespace, pcs.UID = "pcs", "default", "pcs-uid"
	pcs.Spec.Replicas = 1
	pcs.Spec.UpdateStrategy = &grove.PodCliqueSetUpdateStrategy{Type: grove.OnDeleteStrategy}
	template := &grove.PodCliqueTemplateSpec{}
	template.Name = "worker"
	template.Spec.Replicas = 2
	template.Spec.PodSpec = v1.PodSpec{
		Containers: []v1.Container{{Name: "main", Image: "engine"}},
		InitContainers: []v1.Container{
			{Name: "setup", Image: "setup"},
			{Name: "runtime", Image: originalRuntime, RestartPolicy: ptr.To(v1.ContainerRestartPolicyAlways)},
		},
	}
	pcs.Spec.Template.Cliques = []*grove.PodCliqueTemplateSpec{template}
	oldHash := componentutils.ComputePCLQPodTemplateHash(template, "")
	pclq := &grove.PodClique{}
	pclq.Name, pclq.Namespace, pclq.UID = "pcs-0-worker", "default", "owner"
	pclq.OwnerReferences = []metav1.OwnerReference{{UID: pcs.UID, Controller: ptr.To(true)}}
	pclq.Spec.Replicas = 2
	pclq.Spec.MinAvailable = ptr.To(int32(1))
	running := v1.ContainerState{Running: &v1.ContainerStateRunning{}}
	selected := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "a", Namespace: pclq.Namespace, UID: "uid-a",
			Labels: map[string]string{
				apicommon.LabelPodTemplateHash: oldHash,
				apicommon.LabelPodGang:         "gang",
				apicommon.LabelPodClique:       pclq.Name,
			},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(pclq, grove.SchemeGroupVersion.WithKind("PodClique"))},
		},
		Spec: *template.Spec.PodSpec.DeepCopy(),
		Status: v1.PodStatus{
			Conditions: []v1.PodCondition{{Type: v1.PodReady, Status: v1.ConditionTrue}},
			ContainerStatuses: []v1.ContainerStatus{{
				Name: "main", ContainerID: "engine-1", Ready: true, State: running,
			}},
			InitContainerStatuses: []v1.ContainerStatus{{
				Name: "runtime", ContainerID: "runtime-1", Ready: true, State: running,
				Started: ptr.To(true), ImageID: originalRuntime,
			}},
		},
	}
	other := selected.DeepCopy()
	other.Name = "b"
	other.UID = "uid-b"
	return &syncSnapshot{
		pcs: pcs, pclq: pclq, cliqueName: template.Name, isStandalonePCLQ: true,
		existingPCLQPods: []*v1.Pod{selected, other},
	}
}

func sidecarFixture(t *testing.T) (*syncSnapshot, _resource) {
	t.Helper()
	ss := sidecarSnapshot()
	targetRuntime(ss, updatedRuntime, "uid-a")
	scheme := runtime.NewScheme()
	require.NoError(t, v1.AddToScheme(scheme))
	require.NoError(t, grove.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ss.existingPCLQPods[0], ss.existingPCLQPods[1], ss.pcs).Build()
	return ss, _resource{client: c, apiReader: c}
}

func reloadSidecarPod(t *testing.T, r _resource, ss *syncSnapshot, i int) *v1.Pod {
	t.Helper()
	pod := &v1.Pod{}
	require.NoError(t, r.client.Get(t.Context(), client.ObjectKeyFromObject(ss.existingPCLQPods[i]), pod))
	ss.existingPCLQPods[i] = pod
	return pod
}

func TestSidecarUpdate(t *testing.T) {
	for _, auth := range []string{"keep", "revoke", "move"} {
		t.Run(auth, func(t *testing.T) {
			ss, r := sidecarFixture(t)
			before := reloadSidecarPod(t, r, ss, 0)
			other := reloadSidecarPod(t, r, ss, 1)
			reconcile := func() {
				t.Helper()
				err := r.reconcileSidecarUpdate(t.Context(), ss)
				require.True(t, groveerr.IsRequeueAfter(err), "%v", err)
			}
			reconcile()
			pod := reloadSidecarPod(t, r, ss, 0)
			want := before.DeepCopy()
			want.Spec.InitContainers[1].Image = updatedRuntime
			require.Equal(t, want.Spec, pod.Spec)
			require.Equal(t, before.UID, pod.UID)
			require.Equal(t, before.Labels, pod.Labels)
			require.NotEmpty(t, pod.Annotations[sidecarProgress])
			switch auth {
			case "revoke":
				ss.pcs.Annotations = nil
			case "move":
				targetRuntime(ss, updatedRuntime, "uid-b")
			}
			require.NoError(t, r.client.Update(t.Context(), ss.pcs))
			// Neither stale Ready nor a changed ID alone proves the requested image started.
			reconcile()
			pod.Status.InitContainerStatuses[0].ContainerID = "runtime-2"
			require.NoError(t, r.client.Status().Update(t.Context(), pod))
			reconcile()
			pod.Status.InitContainerStatuses[0].ImageID = updatedRuntime
			require.NoError(t, r.client.Status().Update(t.Context(), pod))
			reconcile()
			done := reloadSidecarPod(t, r, ss, 0)
			require.Empty(t, done.Annotations[sidecarProgress])
			require.Equal(t, ss.expectedPodTemplateHash, done.Labels[apicommon.LabelPodTemplateHash])
			require.Equal(t, "gang", done.Labels[apicommon.LabelPodGang])
			require.Equal(t, before.Status.ContainerStatuses, done.Status.ContainerStatuses)
			require.Equal(t, other, reloadSidecarPod(t, r, ss, 1))
			if auth == "move" {
				reconcile()
				second := reloadSidecarPod(t, r, ss, 1)
				require.Equal(t, updatedRuntime, second.Spec.InitContainers[1].Image)
				require.NotEmpty(t, second.Annotations[sidecarProgress])
				require.Equal(t, done, reloadSidecarPod(t, r, ss, 0))
			} else {
				require.NoError(t, r.reconcileSidecarUpdate(t.Context(), ss))
			}
		})
	}
}

func TestSidecarFailedUpdateRollback(t *testing.T) {
	ss, r := sidecarFixture(t)
	before := reloadSidecarPod(t, r, ss, 0)
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	pod := reloadSidecarPod(t, r, ss, 0)
	pod.Status.InitContainerStatuses[0].State = v1.ContainerState{Waiting: &v1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}
	pod.Status.InitContainerStatuses[0].Ready = false
	require.NoError(t, r.client.Status().Update(t.Context(), pod))
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	require.Equal(t, pod, reloadSidecarPod(t, r, ss, 0))
	targetRuntime(ss, originalRuntime, "uid-a")
	require.NoError(t, r.client.Update(t.Context(), ss.pcs))
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	pod = reloadSidecarPod(t, r, ss, 0)
	require.Equal(t, before.Spec, pod.Spec)
	require.NotEmpty(t, pod.Annotations[sidecarProgress])
	pod.Generation = 3
	require.NoError(t, r.client.Update(t.Context(), pod))
	pod.Status = before.Status
	pod.Status.ObservedGeneration = 1
	require.NoError(t, r.client.Status().Update(t.Context(), pod))
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	pod = reloadSidecarPod(t, r, ss, 0)
	require.NotEmpty(t, pod.Annotations[sidecarProgress])
	pod.Status.ObservedGeneration = pod.Generation
	require.NoError(t, r.client.Status().Update(t.Context(), pod))
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	done := reloadSidecarPod(t, r, ss, 0)
	require.Empty(t, done.Annotations[sidecarProgress])
	require.Equal(t, before.Labels, done.Labels)
}

func TestSidecarUpdateGuards(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*syncSnapshot)
	}{
		{"missing UID", "no longer present", func(ss *syncSnapshot) { targetRuntime(ss, updatedRuntime, "gone") }},
		{"wrong owner", "invalid sidecar update owner", func(ss *syncSnapshot) { ss.existingPCLQPods[0].OwnerReferences = nil }},
		{"no budget", "no sidecar disruption budget", func(ss *syncSnapshot) { ss.pclq.Spec.MinAvailable = ptr.To(int32(2)) }},
		{"not native", "restartable init container", func(ss *syncSnapshot) {
			ss.existingPCLQPods[0].Spec.InitContainers[1].RestartPolicy = nil
		}},
		{"changed engine", "old template differs", func(ss *syncSnapshot) {
			ss.pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Image = "other"
			targetRuntime(ss, updatedRuntime, "uid-a")
		}},
		{"different repository", "digest update", func(ss *syncSnapshot) { targetRuntime(ss, "other/"+updatedRuntime, "uid-a") }},
		{"invalid digest", "digest update", func(ss *syncSnapshot) {
			targetRuntime(ss, "repo/runtime:1.8.0@sha256:"+strings.Repeat("z", 64), "uid-a")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ss, r := sidecarFixture(t)
			before := reloadSidecarPod(t, r, ss, 0).DeepCopy()
			tc.change(ss)
			require.NoError(t, r.client.Update(t.Context(), ss.pcs))
			require.ErrorContains(t, r.reconcileSidecarUpdate(t.Context(), ss), tc.reason)
			require.Equal(t, before, reloadSidecarPod(t, r, ss, 0))
		})
	}
}

func TestSidecarUnavailablePeer(t *testing.T) {
	ss, r := sidecarFixture(t)
	before := reloadSidecarPod(t, r, ss, 0)
	// The peer became unavailable before the informer received the update.
	peer := reloadSidecarPod(t, r, ss, 1).DeepCopy()
	peer.Status.Conditions = nil
	require.NoError(t, r.client.Status().Update(t.Context(), peer))
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	require.Equal(t, before, reloadSidecarPod(t, r, ss, 0))
}

func TestSidecarUpdateEngineRestart(t *testing.T) {
	ss, r := sidecarFixture(t)
	reloadSidecarPod(t, r, ss, 0)
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	pod := reloadSidecarPod(t, r, ss, 0)
	pod.Status.ContainerStatuses[0].RestartCount++
	require.ErrorContains(t, r.reconcileSidecarUpdate(t.Context(), ss), "main container changed")
	require.NotEmpty(t, reloadSidecarPod(t, r, ss, 0).Annotations[sidecarProgress])
}

func TestSidecarStaleInformer(t *testing.T) {
	ss, r := sidecarFixture(t)
	reloadSidecarPod(t, r, ss, 0)
	other := reloadSidecarPod(t, r, ss, 1)
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	// Deliver B's authorization while A still appears ready in the cache.
	targetRuntime(ss, updatedRuntime, "uid-b")
	require.NoError(t, r.client.Update(t.Context(), ss.pcs))
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	require.Equal(t, other, reloadSidecarPod(t, r, ss, 1))
	require.NotEmpty(t, reloadSidecarPod(t, r, ss, 0).Annotations[sidecarProgress])
}

func TestSidecarAuthorizationRequired(t *testing.T) {
	for name, change := range map[string]func(*syncSnapshot){
		"no authorization": func(ss *syncSnapshot) { ss.pcs.Annotations = nil },
		"another clique":   func(ss *syncSnapshot) { ss.cliqueName = "other" },
		"scaling group":    func(ss *syncSnapshot) { ss.isStandalonePCLQ = false },
		"coherent":         func(ss *syncSnapshot) { ss.pcs.Spec.UpdateStrategy.Type = grove.CoherentStrategy },
	} {
		t.Run(name, func(t *testing.T) {
			ss, r := sidecarFixture(t)
			before := reloadSidecarPod(t, r, ss, 0)
			change(ss)
			require.NoError(t, r.client.Update(t.Context(), ss.pcs))
			require.NoError(t, r.reconcileSidecarUpdate(t.Context(), ss))
			require.Equal(t, before, reloadSidecarPod(t, r, ss, 0))
		})
	}
}

func TestSidecarRevokedBeforeWrite(t *testing.T) {
	ss, r := sidecarFixture(t)
	before := reloadSidecarPod(t, r, ss, 0)
	live := ss.pcs.DeepCopy()
	live.Annotations = nil
	require.NoError(t, r.client.Update(t.Context(), live))
	require.True(t, groveerr.IsRequeueAfter(r.reconcileSidecarUpdate(t.Context(), ss)))
	require.Equal(t, before, reloadSidecarPod(t, r, ss, 0))
}
