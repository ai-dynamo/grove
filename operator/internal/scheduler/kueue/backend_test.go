// /*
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
// */

package kueue

import (
	"context"
	"fmt"
	"strings"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

func TestBackend_PreparePod_Defaults(t *testing.T) {
	cl := testutils.CreateDefaultFakeClient(nil)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	assert.NoError(t, b.Init(nil))

	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "test-queue"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}},
				},
			},
		},
	}
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs-0", Namespace: "default"},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{{Name: "test-pcs-0-worker", MinReplicas: 2}},
		},
	}
	require.NoError(t, cl.Create(context.Background(), pcs))
	require.NoError(t, cl.Create(context.Background(), podGang))
	require.NoError(t, cl.Create(context.Background(), newStandalonePodClique("test-pcs-0-worker", "test-pcs")))
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Labels: map[string]string{
				apicommon.LabelPartOfKey: "test-pcs",
				apicommon.LabelPodClique: "test-pcs-0-worker",
				apicommon.LabelPodGang:   "test-pcs-0",
			},
		},
		Spec: corev1.PodSpec{SchedulerName: "kueue"},
	}

	require.NoError(t, b.PreparePod(pod))

	assert.Equal(t, string(configv1beta1.SchedulerNameKube), pod.Spec.SchedulerName)
	assert.Equal(t, "test-queue", pod.Labels[queueNameLabel])
	assert.Equal(t, "test-pcs-0", pod.Labels[podGroupNameLabel])
	assert.Equal(t, "test-pcs-0", pod.Labels[prebuiltWorkloadNameLabel])
	assert.Equal(t, "2", pod.Annotations[podGroupTotalCountAnnotation])
	assert.Equal(t, "test-pcs-0-worker", pod.Annotations[roleHashAnnotation])
	assert.Equal(t, "true", pod.Annotations[podGroupServingAnnotation])
	assert.NotContains(t, pod.Annotations, "kueue.x-k8s.io/retriable-in-group")
}

func TestBackend_Init_Config(t *testing.T) {
	tests := []struct {
		name          string
		config        *runtime.RawExtension
		wantScheduler string
		wantErr       string // substring of the expected error; empty means valid
	}{
		{name: "absent config", wantScheduler: "default-scheduler"},
		{name: "empty raw config", config: &runtime.RawExtension{}, wantScheduler: "default-scheduler"},
		{name: "empty object", config: &runtime.RawExtension{Raw: []byte(`{}`)}, wantScheduler: "default-scheduler"},
		{
			name:          "known fields",
			config:        &runtime.RawExtension{Raw: []byte(`{"underlyingSchedulerName":"custom-scheduler","enablePodSetGroupTopology":true}`)},
			wantScheduler: "custom-scheduler",
		},
		{
			name:    "unknown field is rejected",
			config:  &runtime.RawExtension{Raw: []byte(`{"enablePodSetGroupTopolgy":true}`)},
			wantErr: `unknown field "enablePodSetGroupTopolgy"`,
		},
		{
			name:    "unknown field next to a known field is rejected",
			config:  &runtime.RawExtension{Raw: []byte(`{"underlyingSchedulerName":"custom-scheduler","queue":"x"}`)},
			wantErr: `unknown field "queue"`,
		},
		{
			name:    "malformed json",
			config:  &runtime.RawExtension{Raw: []byte(`{nope`)},
			wantErr: "invalid kueue scheduler config",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue, Config: tt.config}
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), profile).(*schedulerBackend)

			err := b.Init(nil)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantScheduler, b.config.UnderlyingSchedulerName)
		})
	}
}

func TestBackend_RemovePodFinalizers(t *testing.T) {
	const otherFinalizer = "example.com/other"
	newPod := func(finalizers ...string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "worker-0", Namespace: "default", Finalizers: finalizers}}
	}
	tests := []struct {
		name           string
		pod            *corev1.Pod
		stored         bool
		wantFinalizers []string
	}{
		{name: "removes Kueue's finalizer and keeps others", pod: newPod(podFinalizer, otherFinalizer), stored: true, wantFinalizers: []string{otherFinalizer}},
		{name: "leaves a Pod without Kueue's finalizer alone", pod: newPod(otherFinalizer), stored: true, wantFinalizers: []string{otherFinalizer}},
		{name: "ignores a Pod that no longer exists", pod: newPod(podFinalizer)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var existing []client.Object
			if tc.stored {
				existing = append(existing, tc.pod.DeepCopy())
			}
			cl := testutils.CreateDefaultFakeClient(existing)
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
			require.NoError(t, b.Init(nil))

			pod := tc.pod
			if tc.stored {
				pod = &corev1.Pod{}
				require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(tc.pod), pod))
			}
			require.NoError(t, b.(scheduler.Finalizer).RemovePodFinalizers(context.Background(), pod))

			if tc.stored {
				got := &corev1.Pod{}
				require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(tc.pod), got))
				assert.Equal(t, tc.wantFinalizers, got.Finalizers)
			}
		})
	}
}

func TestBackend_PreparePod_ConfigAndExistingMetadata(t *testing.T) {
	cl := testutils.CreateDefaultFakeClient(nil)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{
		Name: configv1beta1.SchedulerNameKueue,
		Config: &runtime.RawExtension{
			Raw: []byte(`{"underlyingSchedulerName":"custom-scheduler"}`),
		},
	}
	b := New(cl, cl.Scheme(), recorder, profile)
	assert.NoError(t, b.Init(nil))

	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "configured-queue"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 7}},
				},
			},
		},
	}
	rackKey := "topology.ai-dynamo.io/rack"
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pcs-0", Namespace: "default"},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{
					Name:        "test-pcs-0-worker",
					MinReplicas: 7,
					TopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{
						PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{Required: &rackKey},
					},
				},
			},
		},
	}
	require.NoError(t, cl.Create(context.Background(), pcs))
	require.NoError(t, cl.Create(context.Background(), podGang))
	require.NoError(t, cl.Create(context.Background(), newStandalonePodClique("test-pcs-0-worker", "test-pcs")))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPartOfKey: "test-pcs",
			apicommon.LabelPodClique: "test-pcs-0-worker",
			apicommon.LabelPodGang:   "test-pcs-0",
		},
	}}

	require.NoError(t, b.PreparePod(pod))

	assert.Equal(t, "custom-scheduler", pod.Spec.SchedulerName)
	assert.Equal(t, "configured-queue", pod.Labels[queueNameLabel])
	assert.Equal(t, "test-pcs-0", pod.Labels[podGroupNameLabel])
	assert.Equal(t, "7", pod.Annotations[podGroupTotalCountAnnotation])
	assert.Equal(t, "topology.ai-dynamo.io/rack", pod.Annotations[podSetRequiredTopologyAnnotation])
}

func TestBackend_PreparePod_PCSGAndTopology(t *testing.T) {
	cl := testutils.CreateDefaultFakeClient(nil)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	require.NoError(t, b.Init(nil))

	pcsgReplicas := int32(2)
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				TopologyConstraint: &grovecorev1beta1.TopologyConstraint{},
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}},
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}},
				},
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "decode", CliqueNames: []string{"leader", "worker"}, Replicas: &pcsgReplicas},
				},
			},
		},
	}
	pclq := newPCSGPodClique("demo-0-decode-0-worker")
	rackKey := "topology.ai-dynamo.io/rack"
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default"},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{Name: "demo-0-decode-0-leader", MinReplicas: 1},
				{
					Name:        "demo-0-decode-0-worker",
					MinReplicas: 2,
					TopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{
						PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{Required: &rackKey},
					},
				},
			},
		},
	}
	require.NoError(t, cl.Create(context.Background(), pcs))
	require.NoError(t, cl.Create(context.Background(), podGang))
	require.NoError(t, cl.Create(context.Background(), newPCSGPodClique("demo-0-decode-0-leader")))
	require.NoError(t, cl.Create(context.Background(), pclq))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPartOfKey: "demo",
			apicommon.LabelPodClique: pclq.Name,
			apicommon.LabelPodGang:   "demo-0",
		},
	}}

	require.NoError(t, b.PreparePod(pod))

	assert.Equal(t, "3", pod.Annotations[podGroupTotalCountAnnotation])
	assert.Equal(t, "demo-0-decode-0-worker", pod.Annotations[roleHashAnnotation])
	assert.Equal(t, rackKey, pod.Annotations[podSetRequiredTopologyAnnotation])
}

func TestBackend_TopologyRequestForPodGroup_CombinesRequiredAndPreferred(t *testing.T) {
	cl := testutils.CreateDefaultFakeClient(nil)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	backend := New(cl, cl.Scheme(), recorder, profile)
	require.NoError(t, backend.Init(nil))
	b := backend.(*schedulerBackend)

	rackKey := "topology.ai-dynamo.io/rack"
	hostKey := "topology.ai-dynamo.io/host"
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default"},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{
					Name: "demo-0-worker",
					TopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{
						PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{Required: &rackKey, Preferred: &hostKey},
					},
				},
			},
		},
	}

	got := b.topologyRequestForPodGroup(podGang, "demo-0-worker")

	require.NotNil(t, got)
	require.NotNil(t, got.request.Required)
	require.NotNil(t, got.request.Preferred)
	assert.Equal(t, rackKey, *got.request.Required)
	assert.Equal(t, hostKey, *got.request.Preferred)
	assert.Equal(t, rackKey, got.annotations[podSetRequiredTopologyAnnotation])
	assert.Equal(t, hostKey, got.annotations[podSetPreferredTopologyAnnotation])
}

func TestBackend_PreparePod_RequiresPodGangForTopology(t *testing.T) {
	cl := testutils.CreateDefaultFakeClient(nil)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	require.NoError(t, b.Init(nil))

	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				TopologyConstraint: &grovecorev1beta1.TopologyConstraint{},
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}},
				},
			},
		},
	}
	require.NoError(t, cl.Create(context.Background(), pcs))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPartOfKey: "demo",
			apicommon.LabelPodClique: "demo-0-worker",
			apicommon.LabelPodGang:   "demo-0",
		},
	}}

	err := b.PreparePod(pod)

	require.ErrorContains(t, err, "failed to get PodGang default/demo-0 when preparing Pod")
}

func TestBackend_SyncPodGang_RequiresPodCliqueSetLabel(t *testing.T) {
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default"},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))

	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), `must set label "app.kubernetes.io/part-of"`)
}

func TestBackend_SyncPodGang_RequiresPodCliqueSetQueueLabel(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}},
				},
			},
		},
	}
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-0",
			Namespace: "default",
			Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{{Name: "demo-0-worker", MinReplicas: 1}},
		},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang).Build()
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	require.NoError(t, b.Init(nil))

	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), `must set label "kueue.x-k8s.io/queue-name"`)
}

func TestBackend_SyncPodGang_CreatesPrebuiltWorkloadForSimplePCS(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4}},
				},
			},
		},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(
		pcs,
		newStandalonePodClique("demo-0-worker", "demo"),
	).Build()
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	require.NoError(t, b.Init(nil))

	rackKey := "topology.ai-dynamo.io/rack"
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-0",
			Namespace: "default",
			UID:       "demo-0-uid",
			Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{
					Name:        "demo-0-worker",
					MinReplicas: 2,
					TopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{
						PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{Required: &rackKey},
					},
				},
			},
		},
	}

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))

	assert.Equal(t, kueuev1beta2.LocalQueueName("grove-poc"), got.Spec.QueueName)
	assert.Equal(t, "true", got.Annotations[isGroupWorkloadAnnotation])

	ownerRefs := got.GetOwnerReferences()
	require.Len(t, ownerRefs, 1)
	assert.Equal(t, "PodGang", ownerRefs[0].Kind)
	assert.Equal(t, "demo-0", ownerRefs[0].Name)

	require.Len(t, got.Spec.PodSets, 1)
	podSet := got.Spec.PodSets[0]
	assert.Equal(t, kueuev1beta2.NewPodSetReference("demo-0-worker"), podSet.Name)
	assert.Equal(t, int32(4), podSet.Count)
	require.NotNil(t, podSet.MinCount)
	assert.Equal(t, int32(2), *podSet.MinCount)
	require.NotNil(t, podSet.TopologyRequest)
	require.NotNil(t, podSet.TopologyRequest.Required)
	assert.Equal(t, rackKey, *podSet.TopologyRequest.Required)
}

// newTestPCSAndPodGang returns a single-clique PodCliqueSet and matching PodGang fixture for the
// ensureWorkload repair tests: a Workload named after the PodGang, and a PodCliqueSet whose
// queueNameLabel differs from the "stale-queue" value the repair tests seed onto a pre-existing
// Workload, so a rebuilt Workload is distinguishable from an untouched one by QueueName alone.
func newTestPCSAndPodGang() (*grovecorev1beta1.PodCliqueSet, *groveschedulerv1alpha1.PodGang) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}},
				},
			},
		},
	}
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-0",
			Namespace: "default",
			UID:       "demo-0-uid",
			Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{{Name: "demo-0-worker", MinReplicas: 2}},
		},
	}
	return pcs, podGang
}

// ownedByPodGang returns the owner reference buildPrebuiltWorkload sets on a Workload it creates for podGang.
func ownedByPodGang(podGang *groveschedulerv1alpha1.PodGang) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion: groveschedulerv1alpha1.SchemeGroupVersion.String(),
		Kind:       "PodGang",
		Name:       podGang.Name,
		UID:        podGang.UID,
	}}
}

func TestBackend_SyncPodGang_LeavesHealthyWorkloadUntouched(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	staleWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "stale-queue"},
	}
	require.NoError(t, cl.Create(context.Background(), staleWorkload))

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("stale-queue"), got.Spec.QueueName, "a healthy existing Workload must not be rebuilt")
}

func TestBackend_SyncPodGang_RecreatesFinishedWorkload(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	finishedWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "stale-queue"},
		Status: kueuev1beta2.WorkloadStatus{
			Conditions: []metav1.Condition{
				{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue, Reason: "Test", Message: "test"},
			},
		},
	}
	require.NoError(t, cl.Create(context.Background(), finishedWorkload))

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("grove-poc"), got.Spec.QueueName, "a Finished Workload must be deleted and rebuilt")
	assert.Empty(t, got.Status.Conditions, "the rebuilt Workload must not carry over the old Finished condition")
}

func TestBackend_SyncPodGang_RecreatesDeactivatedWorkload(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	deactivatedWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "stale-queue", Active: ptr.To(false)},
	}
	require.NoError(t, cl.Create(context.Background(), deactivatedWorkload))

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("grove-poc"), got.Spec.QueueName, "a deactivated Workload must be deleted and rebuilt")
}

func TestBackend_PreparePod_RecreatesFinishedWorkload(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	pclq := newStandalonePodClique("demo-0-worker", "demo")
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang, pclq).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	finishedWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "stale-queue"},
		Status: kueuev1beta2.WorkloadStatus{
			Conditions: []metav1.Condition{
				{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue, Reason: "Test", Message: "test"},
			},
		},
	}
	require.NoError(t, cl.Create(context.Background(), finishedWorkload))

	// A replacement Pod being prepared after Kueue preempted and finished the group.
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPartOfKey: "demo",
			apicommon.LabelPodClique: "demo-0-worker",
			apicommon.LabelPodGang:   "demo-0",
		},
	}}

	require.NoError(t, b.PreparePod(pod))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("grove-poc"), got.Spec.QueueName, "preparing a replacement Pod must repair a Finished Workload")
}

// TestBackend_PreparePod_UsesDirectReaderForFinishedCheck proves PreparePod repairs a Workload that
// only an uncached read can see as Finished: the cached client (passed to New) still holds a healthy
// copy, while the directClient (passed to Init) holds the Finished one.
func TestBackend_PreparePod_UsesDirectReaderForFinishedCheck(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	pclq := newStandalonePodClique("demo-0-worker", "demo")
	cachedCl := testutils.NewTestClientBuilder().Build()
	directCl := testutils.NewTestClientBuilder().Build()
	b := New(cachedCl, cachedCl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(directCl))
	require.NoError(t, cachedCl.Create(context.Background(), pcs))
	require.NoError(t, cachedCl.Create(context.Background(), podGang))
	require.NoError(t, cachedCl.Create(context.Background(), pclq))

	healthyWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "stale-queue"},
	}
	require.NoError(t, cachedCl.Create(context.Background(), healthyWorkload))
	finishedWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "stale-queue"},
		Status: kueuev1beta2.WorkloadStatus{
			Conditions: []metav1.Condition{
				{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue, Reason: "Test", Message: "test"},
			},
		},
	}
	require.NoError(t, directCl.Create(context.Background(), finishedWorkload))

	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPartOfKey: "demo",
			apicommon.LabelPodClique: "demo-0-worker",
			apicommon.LabelPodGang:   "demo-0",
		},
	}}

	require.NoError(t, b.PreparePod(pod))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cachedCl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("grove-poc"), got.Spec.QueueName, "PreparePod must rebuild based on the direct reader's Finished status, even though the cached client still reports the Workload healthy")
}

// fixedReader returns workload for every Get, or NotFound if it is nil, like a cache that has not seen the live Workload.
type fixedReader struct {
	client.Reader
	workload *kueuev1beta2.Workload
}

func (r fixedReader) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if r.workload == nil {
		return apierrors.NewNotFound(kueuev1beta2.Resource("workloads"), key.Name)
	}
	r.workload.DeepCopyInto(obj.(*kueuev1beta2.Workload))
	return nil
}

func TestBackend_EnsureWorkload_StaleReadKeepsReplacement(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	replacement := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "replacement-queue"},
	}
	require.NoError(t, cl.Create(context.Background(), replacement))
	finishedWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang), UID: "finished-uid", ResourceVersion: "stale"},
		Status: kueuev1beta2.WorkloadStatus{
			Conditions: []metav1.Condition{
				{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue, Reason: "Test", Message: "test"},
			},
		},
	}

	err := b.(*schedulerBackend).ensureWorkload(context.Background(), podGang, "demo", fixedReader{workload: finishedWorkload})
	require.Error(t, err)
	assert.True(t, apierrors.IsConflict(err), "deleting from a stale read must fail its preconditions")

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("replacement-queue"), got.Spec.QueueName, "a stale read must not delete the replacement")
}

func TestBackend_EnsureWorkload_AcceptsConcurrentReplacement(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	replacement := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "replacement-queue"},
	}
	require.NoError(t, cl.Create(context.Background(), replacement))

	// The read misses the replacement, so Create returns AlreadyExists.
	require.NoError(t, b.(*schedulerBackend).ensureWorkload(context.Background(), podGang, "demo", fixedReader{}))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("replacement-queue"), got.Spec.QueueName)
}

func TestBackend_SyncPodGang_WaitsForDeletedWorkloadToGo(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	finishedWorkload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang), Finalizers: []string{"test/hold"}},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "stale-queue"},
		Status: kueuev1beta2.WorkloadStatus{
			Conditions: []metav1.Condition{
				{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue, Reason: "Test", Message: "test"},
			},
		},
	}
	require.NoError(t, cl.Create(context.Background(), finishedWorkload))
	key := client.ObjectKey{Namespace: "default", Name: "demo-0"}

	// The finalizer keeps the deleted Workload around, so Create returns AlreadyExists and the
	// first sync fails; the next one fails before Create.
	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "still being replaced")
	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "still being deleted")

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), key, got))
	require.NotNil(t, got.DeletionTimestamp)
	got.Finalizers = nil
	require.NoError(t, cl.Update(context.Background(), got))

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))
	got = &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), key, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("grove-poc"), got.Spec.QueueName, "the Workload must be rebuilt once the old one is gone")
}

// predecessorWorkload is the Workload of an earlier PodGang named demo-0: garbage collection has removed that
// PodGang's owner reference, and the Pod Kueue admitted under it still owns it.
func predecessorWorkload(conditions ...metav1.Condition) *kueuev1beta2.Workload {
	return &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: []metav1.OwnerReference{
			{APIVersion: "v1", Kind: "Pod", Name: "demo-0-worker-old", UID: "old-pod-uid"},
		}},
		Spec:   kueuev1beta2.WorkloadSpec{QueueName: "stale-queue"},
		Status: kueuev1beta2.WorkloadStatus{Conditions: conditions},
	}
}

// TestBackend_EnsureWorkload_LeavesPredecessorWorkloadAlone covers a PodGang recreated under the name of a scaled-in
// one whose Workload is still alive: the new PodGang must neither adopt that Workload nor delete it.
func TestBackend_EnsureWorkload_LeavesPredecessorWorkloadAlone(t *testing.T) {
	finished := metav1.Condition{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue, Reason: "Test", Message: "test"}
	for _, tc := range []struct {
		name     string
		workload *kueuev1beta2.Workload
	}{
		{name: "admitted predecessor", workload: predecessorWorkload()},
		{name: "finished predecessor", workload: predecessorWorkload(finished)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs, podGang := newTestPCSAndPodGang()
			cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
			require.NoError(t, b.Init(nil))
			require.NoError(t, cl.Create(context.Background(), tc.workload))

			require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "is not owned by PodGang UID demo-0-uid")

			got := &kueuev1beta2.Workload{}
			require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
			assert.Equal(t, tc.workload.UID, got.UID, "the predecessor's Workload must not be deleted")
			assert.Equal(t, kueuev1beta2.LocalQueueName("stale-queue"), got.Spec.QueueName)
		})
	}
}

func TestBackend_PreparePod_RefusesPredecessorWorkload(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	require.NoError(t, cl.Create(context.Background(), predecessorWorkload()))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPartOfKey: "demo",
			apicommon.LabelPodClique: "demo-0-worker",
			apicommon.LabelPodGang:   "demo-0",
		},
	}}

	require.ErrorContains(t, b.PreparePod(pod), "is not owned by PodGang UID demo-0-uid")
	assert.NotContains(t, pod.Labels, prebuiltWorkloadNameLabel, "the Pod must not join the predecessor's admission")
}

// A cache that has not seen the predecessor's Workload makes Create return AlreadyExists; that Workload must not be
// taken for a concurrent caller's replacement.
func TestBackend_EnsureWorkload_AlreadyExistsChecksOwner(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	require.NoError(t, cl.Create(context.Background(), predecessorWorkload()))

	err := b.(*schedulerBackend).ensureWorkload(context.Background(), podGang, "demo", fixedReader{})
	require.ErrorContains(t, err, "is not owned by PodGang UID demo-0-uid")
}

func TestBackend_SyncPodGang_CreatesOwnWorkloadOncePredecessorIsGone(t *testing.T) {
	pcs, podGang := newTestPCSAndPodGang()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	predecessor := predecessorWorkload()
	require.NoError(t, cl.Create(context.Background(), predecessor))
	require.Error(t, b.SyncPodGang(context.Background(), podGang))

	// Garbage collection removes the predecessor once the Pods it admitted are gone.
	require.NoError(t, cl.Delete(context.Background(), predecessor))
	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	assert.Equal(t, kueuev1beta2.LocalQueueName("grove-poc"), got.Spec.QueueName)
	assert.True(t, workloadOwnedByPodGang(got, podGang), "the new Workload must be owned by the recreated PodGang")
}

// TestBackend_TailWorkloadWaitsForAnchor covers a scaling group with 2 replicas and minAvailable 1: replica 1
// is a tail PodGang that depends on the anchor, so neither SyncPodGang nor PreparePod creates its Workload
// until the anchor is scheduled.
func TestBackend_TailWorkloadWaitsForAnchor(t *testing.T) {
	const anchorEpoch, tailEpoch = "1000", "1001"
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: map[string]string{queueNameLabel: "grove-poc"}},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}}},
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "decode", CliqueNames: []string{"worker"}, Replicas: ptr.To[int32](2), MinAvailable: ptr.To[int32](1)},
				},
			},
		},
	}
	pgm := testutils.NewPodGangMapBuilder("demo", "default", "pcs-uid", 0).
		WithEntries(
			testutils.NewAnchorEntry("hash", anchorEpoch, "decode", 0),
			testutils.NewPodGangEntryBuilder("hash", tailEpoch).
				WithRole(grovecorev1beta1.PodGangEntryRoleTail).
				WithPCSGReplicaIndices(map[string][]int32{"decode": {1}}).
				WithDependsOn(anchorEpoch).
				Build(),
		).
		Build()
	podGangAtEpoch := func(name, epoch, podGroupName string) *groveschedulerv1alpha1.PodGang {
		return testutils.NewPodGangBuilder(name, "default").
			WithLabels(map[string]string{
				apicommon.LabelPartOfKey:                "demo",
				apicommon.LabelPodCliqueSetReplicaIndex: "0",
				apicommon.LabelEpoch:                    epoch,
			}).
			WithPodGroup(podGroupName, 1).
			Build()
	}
	anchor := podGangAtEpoch("demo-0-1000", anchorEpoch, "demo-0-decode-0-worker")
	tail := podGangAtEpoch("demo-0-1001-decode-1", tailEpoch, "demo-0-decode-1-worker")
	tailPCLQ := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Name:      "demo-0-decode-1-worker",
		Labels: map[string]string{
			apicommon.LabelPodCliqueScalingGroup:             "demo-0-decode",
			apicommon.LabelPodCliqueScalingGroupReplicaIndex: "1",
		},
	}}
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, anchor, tail, tailPCLQ).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	tailKey := client.ObjectKeyFromObject(tail)
	tailPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Labels: map[string]string{
			apicommon.LabelPartOfKey: "demo",
			apicommon.LabelPodClique: "demo-0-decode-1-worker",
			apicommon.LabelPodGang:   tail.Name,
		},
	}}

	require.NoError(t, b.SyncPodGang(context.Background(), tail))
	require.NoError(t, b.PreparePod(tailPod))
	err := cl.Get(context.Background(), tailKey, &kueuev1beta2.Workload{})
	require.True(t, apierrors.IsNotFound(err), "the tail's Workload must wait for the anchor to be scheduled, got %v", err)

	now := metav1.Now()
	anchor.Status.LastScheduled = &now
	require.NoError(t, cl.Update(context.Background(), anchor))

	require.NoError(t, b.SyncPodGang(context.Background(), tail))
	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), tailKey, got))
	require.Len(t, got.Spec.PodSets, 1)
	assert.Equal(t, kueuev1beta2.NewPodSetReference("demo-0-decode-1-worker"), got.Spec.PodSets[0].Name)
}

func TestBackend_SyncPodGang_RejectsInvalidMinReplicas(t *testing.T) {
	testCases := []struct {
		name        string
		minReplicas int32
	}{
		{name: "zero", minReplicas: 0},
		{name: "greater than replicas", minReplicas: 5},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "demo",
					Namespace: "default",
					Labels:    map[string]string{queueNameLabel: "grove-poc"},
				},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4}},
						},
					},
				},
			}
			podGang := &groveschedulerv1alpha1.PodGang{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "demo-0",
					Namespace: "default",
					Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
				},
				Spec: groveschedulerv1alpha1.PodGangSpec{
					PodGroups: []groveschedulerv1alpha1.PodGroup{
						{Name: "demo-0-worker", MinReplicas: tt.minReplicas},
					},
				},
			}
			cl := testutils.NewTestClientBuilder().WithObjects(
				pcs,
				newStandalonePodClique("demo-0-worker", "demo"),
			).Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
			require.NoError(t, b.Init(nil))

			require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "outside the valid range [1, 4]")
		})
	}
}

func TestBackend_SyncPodGang_RejectsMultiplePartiallyAdmittedPodGroups(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4}},
					{Name: "frontend", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 3}},
				},
			},
		},
	}
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-0",
			Namespace: "default",
			Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{Name: "demo-0-worker", MinReplicas: 2},
				{Name: "demo-0-frontend", MinReplicas: 1},
			},
		},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(
		pcs,
		newStandalonePodClique("demo-0-worker", "demo"),
		newStandalonePodClique("demo-0-frontend", "demo"),
	).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))

	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "has more than one partially admitted standalone PodGroup")
}

func TestBackend_SyncPodGang_CreatesPrebuiltWorkloadForPCSGWithMinCountEqualsCount(t *testing.T) {
	pcsgReplicas := int32(2)
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}},
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}},
				},
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "decode", CliqueNames: []string{"leader", "worker"}, Replicas: &pcsgReplicas},
				},
			},
		},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(
		pcs,
		newPCSGPodClique("demo-0-decode-0-worker"),
	).Build()
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	require.NoError(t, b.Init(nil))

	preferredTopologyKey := "kubernetes.io/hostname"
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-0",
			Namespace: "default",
			Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				// MinReplicas is deliberately lower than the clique replicas to prove the PCSG
				// all-or-nothing override forces minCount == count.
				{
					Name:        "demo-0-decode-0-worker",
					MinReplicas: 1,
					TopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{
						PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{Preferred: &preferredTopologyKey},
					},
				},
			},
		},
	}

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))

	require.Len(t, got.Spec.PodSets, 1)
	podSet := got.Spec.PodSets[0]
	assert.Equal(t, kueuev1beta2.NewPodSetReference("demo-0-decode-0-worker"), podSet.Name)
	assert.Equal(t, int32(2), podSet.Count)
	require.NotNil(t, podSet.TopologyRequest)
	require.NotNil(t, podSet.TopologyRequest.Preferred)
	assert.Equal(t, preferredTopologyKey, *podSet.TopologyRequest.Preferred)
	assert.Equal(t, preferredTopologyKey, podSet.Template.Annotations[podSetPreferredTopologyAnnotation])
	// PodCliqueScalingGroup cliques are all-or-nothing: minCount is omitted (Kueue defaults it to count).
	// Kueue also rejects Workloads where more than one podSet sets minCount.
	assert.Nil(t, podSet.MinCount)
}

// TestBackend_SyncPodGang_UsesTopologyConstraintGroupConfig proves buildPrebuiltWorkload reads
// PodGang.Spec.TopologyConstraintGroupConfigs: a PCSG that declares its own topology constraint
// (distinct from each member clique's own) must still reach the Kueue Workload's PodSets, even
// though neither member PodGroup carries a per-PodGroup TopologyConstraint of its own.
func TestBackend_SyncPodGang_UsesTopologyConstraintGroupConfig(t *testing.T) {
	pcsgReplicas := int32(2)
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}},
					{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}},
				},
				PodCliqueScalingGroupConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{Name: "decode", CliqueNames: []string{"leader", "worker"}, Replicas: &pcsgReplicas},
				},
			},
		},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(
		pcs,
		newPCSGPodClique("demo-0-decode-0-leader"),
		newPCSGPodClique("demo-0-decode-0-worker"),
	).Build()
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	require.NoError(t, b.Init(nil))

	groupTopologyKey := "topology.kubernetes.io/rack"
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-0",
			Namespace: "default",
			Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				// Neither PodGroup carries its own TopologyConstraint; the constraint lives only on
				// the PCSG's TopologyConstraintGroupConfig below.
				{Name: "demo-0-decode-0-leader", MinReplicas: 1},
				{Name: "demo-0-decode-0-worker", MinReplicas: 2},
			},
			TopologyConstraintGroupConfigs: []groveschedulerv1alpha1.TopologyConstraintGroupConfig{
				{
					Name:          "decode",
					PodGroupNames: []string{"demo-0-decode-0-leader", "demo-0-decode-0-worker"},
					TopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{
						PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{Required: &groupTopologyKey},
					},
				},
			},
		},
	}

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))

	require.Len(t, got.Spec.PodSets, 2)
	for _, podSet := range got.Spec.PodSets {
		require.NotNilf(t, podSet.TopologyRequest, "podSet %s", podSet.Name)
		require.NotNilf(t, podSet.TopologyRequest.Required, "podSet %s", podSet.Name)
		assert.Equalf(t, groupTopologyKey, *podSet.TopologyRequest.Required, "podSet %s", podSet.Name)
		assert.Equalf(t, groupTopologyKey, podSet.Template.Annotations[podSetRequiredTopologyAnnotation], "podSet %s", podSet.Name)
	}
}

// TestBackend_SyncPodGang_SortsPodSetsByName proves the Workload lists its PodSets in name order (the order
// Kueue checks them in), not in the PodGang's order.
func TestBackend_SyncPodGang_SortsPodSetsByName(t *testing.T) {
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			Labels:    map[string]string{queueNameLabel: "grove-poc"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{Name: "prefill", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2}},
					{Name: "decode", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1}},
				},
			},
		},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(
		pcs,
		newStandalonePodClique("demo-0-prefill", "demo"),
		newStandalonePodClique("demo-0-decode", "demo"),
	).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-0",
			Namespace: "default",
			Labels:    map[string]string{apicommon.LabelPartOfKey: "demo"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{Name: "demo-0-prefill", MinReplicas: 2},
				{Name: "demo-0-decode", MinReplicas: 1},
			},
		},
	}

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got))
	require.Len(t, got.Spec.PodSets, 2)
	assert.Equal(t, kueuev1beta2.NewPodSetReference("demo-0-decode"), got.Spec.PodSets[0].Name)
	assert.Equal(t, int32(1), got.Spec.PodSets[0].Count)
	assert.Equal(t, kueuev1beta2.NewPodSetReference("demo-0-prefill"), got.Spec.PodSets[1].Name)
	assert.Equal(t, int32(2), got.Spec.PodSets[1].Count)
}

func TestBackend_ValidatePodCliqueSet_MinCount(t *testing.T) {
	testCases := []struct {
		description string
		cliques     []*grovecorev1beta1.PodCliqueTemplateSpec
		pcsgConfigs []grovecorev1beta1.PodCliqueScalingGroupConfig
		wantErr     bool
		wantErrMsg  string
	}{
		{
			description: "no partial-gang standalone clique is valid",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](4)}},
			},
		},
		{
			description: "single partial-gang standalone clique is valid",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](2)}},
				{Name: "frontend", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 2, MinAvailable: ptr.To[int32](2)}},
			},
		},
		{
			description: "two partial-gang standalone cliques are rejected",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](2)}},
				{Name: "frontend", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 3, MinAvailable: ptr.To[int32](1)}},
			},
			wantErr:    true,
			wantErrMsg: "at most one standalone PodClique with minAvailable < replicas",
		},
		{
			description: "scaling-group cliques with minAvailable == replicas are valid",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}},
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](4)}},
			},
			pcsgConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{Name: "decode", CliqueNames: []string{"leader", "worker"}},
			},
		},
		{
			description: "scaling-group clique with minAvailable < replicas is rejected",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}},
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](3)}},
			},
			pcsgConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{Name: "decode", CliqueNames: []string{"leader", "worker"}},
			},
			wantErr:    true,
			wantErrMsg: "members of a PodCliqueScalingGroup to set minAvailable == replicas",
		},
		{
			description: "nil minAvailable is treated as full gang",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4}},
				{Name: "frontend", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 3, MinAvailable: ptr.To[int32](1)}},
			},
		},
		{
			description: "PCSG with minAvailable == replicas is valid",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](4)}},
			},
			pcsgConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{Name: "decode", CliqueNames: []string{"leader"}, Replicas: ptr.To[int32](4), MinAvailable: ptr.To[int32](4)},
			},
		},
		{
			description: "PCSG with minAvailable < replicas is valid because each extra replica gets its own PodGang",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}},
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](4)}},
			},
			pcsgConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{Name: "decode", CliqueNames: []string{"leader", "worker"}, Replicas: ptr.To[int32](5), MinAvailable: ptr.To[int32](1)},
			},
		},
		{
			description: "PCSG with nil replicas or minAvailable defers to CRD defaulting",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}},
			},
			pcsgConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{Name: "decode", CliqueNames: []string{"leader"}},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			recorder := record.NewFakeRecorder(10)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
			b := New(cl, cl.Scheme(), recorder, profile)
			require.NoError(t, b.Init(nil))

			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: map[string]string{queueNameLabel: "grove-poc"}},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						Cliques:                      tc.cliques,
						PodCliqueScalingGroupConfigs: tc.pcsgConfigs,
					},
				},
			}

			err := b.ValidatePodCliqueSet(context.Background(), pcs)
			if tc.wantErr {
				require.ErrorContains(t, err, tc.wantErrMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func newStandalonePodClique(name, pcsName string) *grovecorev1beta1.PodClique {
	return &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Name:      name,
		Labels: map[string]string{
			apicommon.LabelPartOfKey:                pcsName,
			apicommon.LabelPodCliqueSetReplicaIndex: "0",
		},
	}}
}

func newPCSGPodClique(name string) *grovecorev1beta1.PodClique {
	return &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{
		Namespace: "default",
		Name:      name,
		Labels: map[string]string{
			apicommon.LabelPodCliqueScalingGroup:             "demo-0-decode",
			apicommon.LabelPodCliqueScalingGroupReplicaIndex: "0",
		},
	}}
}

func TestBackend_ValidatePodCliqueScale(t *testing.T) {
	testCases := []struct {
		description string
		oldReplicas int32
		newReplicas int32
		wantErr     bool
	}{
		{description: "unchanged replica count is allowed", oldReplicas: 4, newReplicas: 4},
		{description: "scale out is rejected", oldReplicas: 4, newReplicas: 7, wantErr: true},
		{description: "scale in is rejected", oldReplicas: 4, newReplicas: 2, wantErr: true},
		{description: "scale to zero is rejected", oldReplicas: 4, newReplicas: 0, wantErr: true},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			recorder := record.NewFakeRecorder(10)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
			b := New(cl, cl.Scheme(), recorder, profile)
			require.NoError(t, b.Init(nil))

			scaleValidator, ok := b.(scheduler.PodCliqueScaleValidator)
			require.True(t, ok, "kueue backend must implement scheduler.PodCliqueScaleValidator")

			err := scaleValidator.ValidatePodCliqueScale(context.Background(), tc.oldReplicas, tc.newReplicas)
			if tc.wantErr {
				require.ErrorContains(t, err, "does not support scaling a PodClique")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestBackend_ValidatePodCliqueSet_QueueLabel(t *testing.T) {
	testCases := []struct {
		description string
		// oldLabels is nil for a create.
		oldLabels  map[string]string
		newLabels  map[string]string
		wantErrMsg string
	}{
		{
			description: "create with the queue label is allowed",
			newLabels:   map[string]string{queueNameLabel: "grove-poc"},
		},
		{
			description: "create without the queue label is rejected",
			newLabels:   map[string]string{},
			wantErrMsg:  `must set label "kueue.x-k8s.io/queue-name"`,
		},
		{
			description: "update that keeps the queue label is allowed",
			oldLabels:   map[string]string{queueNameLabel: "grove-poc"},
			newLabels:   map[string]string{queueNameLabel: "grove-poc", "team": "inference"},
		},
		{
			description: "update that changes the queue label is rejected",
			oldLabels:   map[string]string{queueNameLabel: "grove-poc"},
			newLabels:   map[string]string{queueNameLabel: "other"},
			wantErrMsg:  `does not support changing label "kueue.x-k8s.io/queue-name" ("grove-poc" -> "other")`,
		},
		{
			description: "update that removes the queue label is rejected",
			oldLabels:   map[string]string{queueNameLabel: "grove-poc"},
			newLabels:   map[string]string{},
			wantErrMsg:  `must set label "kueue.x-k8s.io/queue-name"`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
			require.NoError(t, b.Init(nil))

			var opts []scheduler.ValidateOption
			if tc.oldLabels != nil {
				oldPCS := &grovecorev1beta1.PodCliqueSet{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: tc.oldLabels}}
				opts = append(opts, scheduler.WithOldPodCliqueSet(oldPCS))
			}
			pcs := &grovecorev1beta1.PodCliqueSet{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: tc.newLabels}}
			err := b.ValidatePodCliqueSet(context.Background(), pcs, opts...)
			if tc.wantErrMsg != "" {
				require.ErrorContains(t, err, tc.wantErrMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestBackend_ValidatePodCliqueSet_Scheduling(t *testing.T) {
	b := &schedulerBackend{}
	old, _ := newTestPCSAndPodGang()
	worker := old.Spec.Template.Cliques[0]
	worker.Spec.MinAvailable = ptr.To(int32(2))
	requests := corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}
	worker.Spec.PodSpec = corev1.PodSpec{
		SchedulerName:  "kueue",
		Containers:     []corev1.Container{{Name: "worker", Image: "worker:v1", Resources: requests}},
		InitContainers: []corev1.Container{{Name: "init", Image: "init:v1", Resources: requests}},
	}
	withOld := scheduler.WithOldPodCliqueSet(old)
	cpu := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
	gpu := corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}

	for _, tc := range []struct {
		name   string
		change func(*corev1.PodSpec)
	}{
		{"requests", func(p *corev1.PodSpec) { p.Containers[0].Resources.Requests = cpu }},
		{"limits", func(p *corev1.PodSpec) { p.Containers[0].Resources.Limits = gpu }},
		{"init requests", func(p *corev1.PodSpec) { p.InitContainers[0].Resources.Requests = cpu }},
		{"init limits", func(p *corev1.PodSpec) { p.InitContainers[0].Resources.Limits = gpu }},
		{"sidecar", func(p *corev1.PodSpec) {
			p.InitContainers[0].RestartPolicy = ptr.To(corev1.ContainerRestartPolicyAlways)
		}},
		{"ports", func(p *corev1.PodSpec) { p.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 8080}} }},
		{"node selector", func(p *corev1.PodSpec) { p.NodeSelector = map[string]string{"gpu": "h100"} }},
		{"affinity", func(p *corev1.PodSpec) { p.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}} }},
		{"tolerations", func(p *corev1.PodSpec) { p.Tolerations = []corev1.Toleration{{Key: "gpu"}} }},
		{"runtime class", func(p *corev1.PodSpec) { p.RuntimeClassName = ptr.To("nvidia") }},
		{"priority", func(p *corev1.PodSpec) { p.Priority = ptr.To(int32(100)) }},
		{"spread", func(p *corev1.PodSpec) {
			p.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{TopologyKey: "rack", MaxSkew: 1, WhenUnsatisfiable: corev1.DoNotSchedule}}
		}},
		{"overhead", func(p *corev1.PodSpec) { p.Overhead = cpu }},
		{"claims", func(p *corev1.PodSpec) {
			p.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: ptr.To("gpu-1")}}
		}},
		{"pod requests", func(p *corev1.PodSpec) { p.Resources = &corev1.ResourceRequirements{Requests: cpu} }},
		{"pod limits", func(p *corev1.PodSpec) { p.Resources = &corev1.ResourceRequirements{Limits: cpu} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcs := old.DeepCopy()
			tc.change(&pcs.Spec.Template.Cliques[0].Spec.PodSpec)
			require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld), `PodClique "worker"`)
		})
	}

	t.Run("higher memory limit with an explicit request", func(t *testing.T) {
		before := old.DeepCopy()
		pod := &before.Spec.Template.Cliques[0].Spec.PodSpec
		memory := corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
		}
		pod.Containers[0].Resources = memory
		pod.InitContainers[0].Resources = memory
		pod.Resources = &memory
		pcs := before.DeepCopy()
		updated := &pcs.Spec.Template.Cliques[0].Spec.PodSpec
		for _, res := range []*corev1.ResourceRequirements{&updated.Containers[0].Resources, &updated.InitContainers[0].Resources, updated.Resources} {
			res.Limits[corev1.ResourceMemory] = resource.MustParse("8Gi")
		}
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), pcs, scheduler.WithOldPodCliqueSet(before)))
	})

	t.Run("missing requests are filled only on a copy", func(t *testing.T) {
		before := old.DeepCopy()
		before.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Limits = gpu
		pcs := before.DeepCopy()
		pcs.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests["nvidia.com/gpu"] = gpu["nvidia.com/gpu"]
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), pcs, scheduler.WithOldPodCliqueSet(before)))
		require.NotContains(t, before.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests, corev1.ResourceName("nvidia.com/gpu"))
	})

	t.Run("image rollout with a different Pod priority class", func(t *testing.T) {
		before := old.DeepCopy()
		before.Spec.Template.PriorityClassName = "pcs-priority"
		before.Spec.Template.Cliques[0].Spec.PodSpec.PriorityClassName = "low"
		pcs := before.DeepCopy()
		pod := &pcs.Spec.Template.Cliques[0].Spec.PodSpec
		pod.Containers[0].Image = "worker:v2"
		opts := scheduler.WithOldPodCliqueSet(before)
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), pcs, opts))
		pod.PriorityClassName = "high"
		require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, opts), `changing priorityClassName of PodClique "worker"`)
	})

	t.Run("lists changed fields in order", func(t *testing.T) {
		pcs := old.DeepCopy()
		pod := &pcs.Spec.Template.Cliques[0].Spec.PodSpec
		pod.NodeSelector = map[string]string{"rack": "rack-2"}
		pod.Tolerations = []corev1.Toleration{{Key: "gpu"}}
		require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld), `changing nodeSelector, tolerations of PodClique "worker"`)
	})

	t.Run("template priority class", func(t *testing.T) {
		pcs := old.DeepCopy()
		pcs.Spec.Template.PriorityClassName = "high"
		require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld), "spec.template.priorityClassName")
	})

	t.Run("strategy on the updated PodCliqueSet", func(t *testing.T) {
		pcs := old.DeepCopy()
		pcs.Spec.Template.Cliques[0].Spec.PodSpec.NodeSelector = map[string]string{"gpu": "h100"}
		pcs.Spec.UpdateStrategy = &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.RollingRecreateStrategy}
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), pcs))
		require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld), "RollingRecreate")
		pcs.Spec.UpdateStrategy.Type = grovecorev1beta1.OnDeleteStrategy
		require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld), "OnDelete")
		pcs.Spec.UpdateStrategy.Type = grovecorev1beta1.CoherentStrategy
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld))
	})

	t.Run("nodeName change", func(t *testing.T) {
		for _, strategy := range []grovecorev1beta1.UpdateStrategyType{
			grovecorev1beta1.RollingRecreateStrategy,
			grovecorev1beta1.OnDeleteStrategy,
		} {
			pcs := old.DeepCopy()
			pcs.Spec.UpdateStrategy = &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: strategy}
			pcs.Spec.Template.Cliques[0].Spec.PodSpec.NodeName = "node-1"
			require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld), "changing nodeName")
			require.ErrorContains(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld), string(strategy))
		}
	})

	t.Run("switch from Coherent", func(t *testing.T) {
		coherent := old.DeepCopy()
		coherent.Generation = 2
		coherent.Status.ObservedGeneration = ptr.To(int64(1))
		coherent.Spec.UpdateStrategy = &grovecorev1beta1.PodCliqueSetUpdateStrategy{Type: grovecorev1beta1.CoherentStrategy}
		coherent.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests = cpu
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), coherent, withOld))

		next := coherent.DeepCopy()
		next.Spec.UpdateStrategy.Type = grovecorev1beta1.OnDeleteStrategy
		validate := func() error {
			return b.ValidatePodCliqueSet(t.Context(), next, scheduler.WithOldPodCliqueSet(coherent))
		}
		require.ErrorContains(t, validate(), "Coherent")
		next.Spec.UpdateStrategy = nil // defaults to RollingRecreate
		require.ErrorContains(t, validate(), "Coherent")
		coherent.Status.ObservedGeneration = nil
		require.ErrorContains(t, validate(), "Coherent")

		coherent.Status.ObservedGeneration = ptr.To(coherent.Generation)
		require.NoError(t, validate())
		coherent.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{}
		require.ErrorContains(t, validate(), "recreate the PodCliqueSet")

		coherent.Status.UpdateProgress.UpdateEndedAt = ptr.To(metav1.Now())
		require.NoError(t, validate())
		next.Spec.Template.Cliques[0].Spec.PodSpec.Containers[0].Resources.Requests = requests.Requests
		require.ErrorContains(t, validate(), `PodClique "worker"`)
	})

	t.Run("runtime changes and equivalent requests", func(t *testing.T) {
		pcs := old.DeepCopy()
		pod := &pcs.Spec.Template.Cliques[0].Spec.PodSpec
		pod.Containers[0].Image = "worker:v2"
		pod.Containers[0].Resources.Requests[corev1.ResourceCPU] = resource.MustParse("1000m")
		pod.InitContainers[0].Command = []string{"setup"}
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), pcs, withOld))
	})

	t.Run("clique order", func(t *testing.T) {
		before := old.DeepCopy()
		other := worker.DeepCopy()
		other.Name = "leader"
		other.Spec.PodSpec.NodeSelector = map[string]string{"role": "leader"}
		before.Spec.Template.Cliques = append(before.Spec.Template.Cliques, other)
		pcs := before.DeepCopy()
		cliques := pcs.Spec.Template.Cliques
		cliques[0], cliques[1] = cliques[1], cliques[0]
		require.NoError(t, b.ValidatePodCliqueSet(t.Context(), pcs, scheduler.WithOldPodCliqueSet(before)))
	})
}

func TestBackend_ValidatePodCliqueSet_AutoScalingConfig(t *testing.T) {
	testCases := []struct {
		description string
		cliques     []*grovecorev1beta1.PodCliqueTemplateSpec
		pcsgConfigs []grovecorev1beta1.PodCliqueScalingGroupConfig
		wantErr     bool
	}{
		{
			description: "cliques without autoScalingConfig are valid",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](4)}},
			},
		},
		{
			description: "clique declaring autoScalingConfig is rejected",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{
					Replicas:     4,
					MinAvailable: ptr.To[int32](4),
					ScaleConfig:  &grovecorev1beta1.AutoScalingConfig{MaxReplicas: 10},
				}},
			},
			wantErr: true,
		},
		{
			description: "autoScalingConfig on a PodCliqueScalingGroup is allowed",
			cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
				{Name: "leader", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}},
				{Name: "worker", Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](4)}},
			},
			pcsgConfigs: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{
					Name:        "decode",
					CliqueNames: []string{"leader", "worker"},
					ScaleConfig: &grovecorev1beta1.AutoScalingConfig{MaxReplicas: 10},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			recorder := record.NewFakeRecorder(10)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
			b := New(cl, cl.Scheme(), recorder, profile)
			require.NoError(t, b.Init(nil))

			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: map[string]string{queueNameLabel: "grove-poc"}},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						Cliques:                      tc.cliques,
						PodCliqueScalingGroupConfigs: tc.pcsgConfigs,
					},
				},
			}

			err := b.ValidatePodCliqueSet(context.Background(), pcs)
			if tc.wantErr {
				require.ErrorContains(t, err, "does not support autoScalingConfig on a PodClique")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestBackend_ValidatePodCliqueSet_TopologyRequiredAndPreferred(t *testing.T) {
	requiredRack := &grovecorev1beta1.TopologyConstraint{Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: "rack"}}
	preferredHost := &grovecorev1beta1.TopologyConstraint{Pack: &grovecorev1beta1.TopologyPackConstraint{PreferredDomain: "host"}}
	requiredRackPreferredHost := &grovecorev1beta1.TopologyConstraint{Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: "rack", PreferredDomain: "host"}}

	testCases := []struct {
		description      string
		pcsConstraint    *grovecorev1beta1.TopologyConstraint
		pcsgConstraint   *grovecorev1beta1.TopologyConstraint
		cliqueConstraint *grovecorev1beta1.TopologyConstraint
		// wantRejected is the list of cliques the error names, in template order; empty means the PodCliqueSet is valid.
		wantRejected string
	}{
		{
			description: "no topology constraint is valid",
		},
		{
			description:      "clique with only a required domain is valid",
			cliqueConstraint: requiredRack,
		},
		{
			description:      "clique with only a preferred domain is valid",
			cliqueConstraint: preferredHost,
		},
		{
			description:      "clique resolving both required and preferred from its own constraint is rejected",
			cliqueConstraint: requiredRackPreferredHost,
			wantRejected:     "worker",
		},
		{
			description:      "clique inheriting a required domain from the PodCliqueSet on top of its own preferred domain is rejected",
			pcsConstraint:    requiredRack,
			cliqueConstraint: preferredHost,
			wantRejected:     "worker",
		},
		{
			description:   "PodCliqueSet-level required and preferred domains inherited by cliques with no constraint of their own are rejected",
			pcsConstraint: requiredRackPreferredHost,
			wantRejected:  "worker, leader",
		},
		{
			description:    "PodCliqueScalingGroup with only a required domain is valid",
			pcsgConstraint: requiredRack,
		},
		{
			description:    "PodCliqueScalingGroup-level required and preferred domains are rejected for its member clique only",
			pcsgConstraint: requiredRackPreferredHost,
			wantRejected:   "worker",
		},
		{
			description:      "clique inheriting a required domain from its PodCliqueScalingGroup on top of its own preferred domain is rejected",
			pcsgConstraint:   requiredRack,
			cliqueConstraint: preferredHost,
			wantRejected:     "worker",
		},
		{
			description:    "member clique combining a PodCliqueScalingGroup required domain with a PodCliqueSet preferred domain is rejected",
			pcsConstraint:  preferredHost,
			pcsgConstraint: requiredRack,
			wantRejected:   "worker",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			recorder := record.NewFakeRecorder(10)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
			b := New(cl, cl.Scheme(), recorder, profile)
			require.NoError(t, b.Init(nil))

			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: map[string]string{queueNameLabel: "grove-poc"}},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						TopologyConstraint: tc.pcsConstraint,
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{
								Name:               "worker",
								Spec:               grovecorev1beta1.PodCliqueSpec{Replicas: 4, MinAvailable: ptr.To[int32](4)},
								TopologyConstraint: tc.cliqueConstraint,
							},
							{
								Name: "leader",
								Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)},
							},
						},
					},
				},
			}
			// "worker" joins a scaling group when the case sets one; "leader" always stays standalone.
			if tc.pcsgConstraint != nil {
				pcs.Spec.Template.PodCliqueScalingGroupConfigs = []grovecorev1beta1.PodCliqueScalingGroupConfig{{
					Name:               "sg",
					CliqueNames:        []string{"worker"},
					Replicas:           ptr.To[int32](1),
					MinAvailable:       ptr.To[int32](1),
					TopologyConstraint: tc.pcsgConstraint,
				}}
			}

			err := b.ValidatePodCliqueSet(context.Background(), pcs)
			if tc.wantRejected == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "resolving both a required and a preferred topology domain")
			assert.Truef(t, strings.HasSuffix(err.Error(), "resolve both: "+tc.wantRejected), "got %q", err.Error())
		})
	}
}

func TestBackend_ValidatePodCliqueSet_PodSetLimit(t *testing.T) {
	cliques := func(names ...string) []*grovecorev1beta1.PodCliqueTemplateSpec {
		result := make([]*grovecorev1beta1.PodCliqueTemplateSpec, 0, len(names))
		for _, name := range names {
			result = append(result, &grovecorev1beta1.PodCliqueTemplateSpec{Name: name, Spec: grovecorev1beta1.PodCliqueSpec{Replicas: 1, MinAvailable: ptr.To[int32](1)}})
		}
		return result
	}
	numbered := func(prefix string, n int) []string {
		names := make([]string, 0, n)
		for i := range n {
			names = append(names, fmt.Sprintf("%s%d", prefix, i))
		}
		return names
	}
	scalingGroup := func(name string, replicas int32, cliqueNames ...string) grovecorev1beta1.PodCliqueScalingGroupConfig {
		return grovecorev1beta1.PodCliqueScalingGroupConfig{Name: name, CliqueNames: cliqueNames, Replicas: ptr.To(replicas), MinAvailable: ptr.To(replicas)}
	}

	testCases := []struct {
		description   string
		cliques       []*grovecorev1beta1.PodCliqueTemplateSpec
		scalingGroups []grovecorev1beta1.PodCliqueScalingGroupConfig
		// wantErr is a substring of the expected error; empty means the PodCliqueSet is valid.
		wantErr string
	}{
		{
			description: "18 standalone cliques fill the limit",
			cliques:     cliques(numbered("c", 18)...),
		},
		{
			description: "19 standalone cliques exceed the limit",
			cliques:     cliques(numbered("c", 19)...),
			wantErr:     "base PodGang would have 19",
		},
		{
			description:   "a 2-clique scaling group with 9 replicas fills the limit",
			cliques:       cliques("leader", "worker"),
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{scalingGroup("decode", 9, "leader", "worker")},
		},
		{
			description:   "a standalone clique plus a 2-clique scaling group with 9 replicas exceeds the limit",
			cliques:       cliques("router", "leader", "worker"),
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{scalingGroup("decode", 9, "leader", "worker")},
			wantErr:       "base PodGang would have 19",
		},
		{
			description: "scaling groups add up",
			cliques:     cliques("router", "p-leader", "p-worker", "d-leader", "d-worker"),
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				scalingGroup("prefill", 4, "p-leader", "p-worker"),
				scalingGroup("decode", 5, "d-leader", "d-worker"),
			},
			wantErr: "base PodGang would have 19",
		},
		{
			description: "scaling-group replicas above minAvailable get their own PodGangs",
			cliques:     cliques("router", "leader", "worker"),
			scalingGroups: []grovecorev1beta1.PodCliqueScalingGroupConfig{
				{Name: "decode", CliqueNames: []string{"leader", "worker"}, Replicas: ptr.To[int32](20), MinAvailable: ptr.To[int32](1)},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
			require.NoError(t, b.Init(nil))

			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: map[string]string{queueNameLabel: "grove-poc"}},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						Cliques:                      tc.cliques,
						PodCliqueScalingGroupConfigs: tc.scalingGroups,
					},
				},
			}

			err := b.ValidatePodCliqueSet(context.Background(), pcs)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestBackend_IsPodFinalized(t *testing.T) {
	testCases := []struct {
		description string
		nodeName    string
		phase       corev1.PodPhase
		want        bool
	}{
		{description: "a running pod on a node is still counted", nodeName: "node-1", phase: corev1.PodRunning},
		{description: "a pending pod on a node is still counted", nodeName: "node-1", phase: corev1.PodPending},
		{description: "a succeeded pod is still counted until it is removed", nodeName: "node-1", phase: corev1.PodSucceeded},
		{description: "a failed pod is finalized", nodeName: "node-1", phase: corev1.PodFailed, want: true},
		{description: "a pod that never got a node is finalized", phase: corev1.PodPending, want: true},
	}
	b := &schedulerBackend{}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pod := &corev1.Pod{Spec: corev1.PodSpec{NodeName: tc.nodeName}, Status: corev1.PodStatus{Phase: tc.phase}}
			assert.Equal(t, tc.want, b.IsPodFinalized(pod))
		})
	}
}

func TestBackend_SyncPodGang_IgnoresTerminatingPodGang(t *testing.T) {
	now := metav1.Now()
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "demo-0",
			Namespace:         "default",
			DeletionTimestamp: &now,
			Finalizers:        []string{"example.com/hold"},
		},
	}
	cl := testutils.NewTestClientBuilder().WithObjects(podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	require.NoError(t, b.Init(nil))

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))
}

// newPriorityTestBackend returns a backend over a fake client holding the newTestPCSAndPodGang fixture and the
// given WorkloadPriorityClasses, with podGang labeled for priorityClass ("" leaves it unlabeled).
func newPriorityTestBackend(t *testing.T, priorityClass string, classes map[string]int32) (*schedulerBackend, client.Client, *groveschedulerv1alpha1.PodGang) {
	t.Helper()
	pcs, podGang := newTestPCSAndPodGang()
	if priorityClass != "" {
		pcs.Labels[priorityClassLabel] = priorityClass
		podGang.Labels[priorityClassLabel] = priorityClass
	}
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, newStandalonePodClique("demo-0-worker", "demo")).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
	// Init registers the Kueue APIs in the scheme, so it must run before any Kueue object is created.
	require.NoError(t, b.Init(nil))
	for name, value := range classes {
		require.NoError(t, cl.Create(context.Background(), &kueuev1beta2.WorkloadPriorityClass{
			ObjectMeta: metav1.ObjectMeta{Name: name}, Value: value,
		}))
	}
	return b.(*schedulerBackend), cl, podGang
}

func TestBackend_SyncPodGang_WorkloadPriorityClass(t *testing.T) {
	testCases := []struct {
		description   string
		priorityClass string
		wantRef       *kueuev1beta2.PriorityClassRef
		wantPriority  *int32
		wantErrMsg    string
	}{
		{
			description:   "the label resolves the WorkloadPriorityClass into priorityClassRef and priority",
			priorityClass: "high",
			wantRef:       kueuev1beta2.NewWorkloadPriorityClassRef("high"),
			wantPriority:  ptr.To[int32](1000),
		},
		{
			description: "without the label the Workload keeps Kueue's default priority",
		},
		{
			description:   "a missing WorkloadPriorityClass fails the sync instead of creating the Workload at another priority",
			priorityClass: "does-not-exist",
			wantErrMsg:    `failed to get WorkloadPriorityClass "does-not-exist"`,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			b, cl, podGang := newPriorityTestBackend(t, tc.priorityClass, map[string]int32{"high": 1000})

			err := b.SyncPodGang(context.Background(), podGang)

			got := &kueuev1beta2.Workload{}
			getErr := cl.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "demo-0"}, got)
			if tc.wantErrMsg != "" {
				require.ErrorContains(t, err, tc.wantErrMsg)
				assert.True(t, apierrors.IsNotFound(getErr), "no Workload may be created without its priority")
				return
			}
			require.NoError(t, err)
			require.NoError(t, getErr)
			assert.Equal(t, tc.wantRef, got.Spec.PriorityClassRef)
			assert.Equal(t, tc.wantPriority, got.Spec.Priority)
		})
	}
}

func TestBackend_SyncPodGang_SyncsWorkloadPriorityClassInPlace(t *testing.T) {
	quotaReserved := []metav1.Condition{{Type: kueuev1beta2.WorkloadQuotaReserved, Status: metav1.ConditionTrue, Reason: "QuotaReserved", Message: "test"}}
	testCases := []struct {
		description string
		// existingClass is the WorkloadPriorityClass the existing Workload references ("" for none).
		existingClass string
		reserved      bool
		// desiredClass is the PodGang's priorityClassLabel ("" for none).
		desiredClass string
		wantRef      *kueuev1beta2.PriorityClassRef
		wantPriority *int32
	}{
		{
			description:   "changing the class moves a Workload that holds quota to the new class",
			existingClass: "low",
			reserved:      true,
			desiredClass:  "high",
			wantRef:       kueuev1beta2.NewWorkloadPriorityClassRef("high"),
			wantPriority:  ptr.To[int32](1000),
		},
		{
			description:   "an unchanged class is left to Kueue, which keeps priority in step with the class value",
			existingClass: "low",
			reserved:      true,
			desiredClass:  "low",
			wantRef:       kueuev1beta2.NewWorkloadPriorityClassRef("low"),
			wantPriority:  ptr.To[int32](7),
		},
		{
			description:  "a class is added to a Workload that has not reserved quota",
			desiredClass: "high",
			wantRef:      kueuev1beta2.NewWorkloadPriorityClassRef("high"),
			wantPriority: ptr.To[int32](1000),
		},
		{
			description:  "a class is not added to a Workload that has reserved quota, since Kueue rejects it",
			reserved:     true,
			desiredClass: "high",
		},
		{
			description:   "a class is removed from a Workload that has not reserved quota",
			existingClass: "low",
		},
		{
			description:   "a class is not removed from a Workload that has reserved quota, since Kueue rejects it",
			existingClass: "low",
			reserved:      true,
			wantRef:       kueuev1beta2.NewWorkloadPriorityClassRef("low"),
			wantPriority:  ptr.To[int32](7),
		},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			b, cl, podGang := newPriorityTestBackend(t, tc.desiredClass, map[string]int32{"low": 100, "high": 1000})
			existing := &kueuev1beta2.Workload{
				ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
				Spec:       kueuev1beta2.WorkloadSpec{QueueName: "grove-poc"},
			}
			if tc.existingClass != "" {
				existing.Spec.PriorityClassRef = kueuev1beta2.NewWorkloadPriorityClassRef(tc.existingClass)
				// Differs from the class's value, as if Kueue had not yet caught up with a class value change, so
				// the test sees whether Grove rewrote it.
				existing.Spec.Priority = ptr.To[int32](7)
			}
			if tc.reserved {
				existing.Status.Conditions = quotaReserved
			}
			require.NoError(t, cl.Create(context.Background(), existing))
			created := &kueuev1beta2.Workload{}
			require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(existing), created))

			require.NoError(t, b.SyncPodGang(context.Background(), podGang))

			got := &kueuev1beta2.Workload{}
			require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(existing), got))
			assert.Equal(t, created.UID, got.UID, "the Workload must be updated in place, not rebuilt")
			assert.Equal(t, tc.wantRef, got.Spec.PriorityClassRef)
			assert.Equal(t, tc.wantPriority, got.Spec.Priority)
		})
	}
}

func TestBackend_SyncPodGang_LeavesPodPriorityClassRefAlone(t *testing.T) {
	b, cl, podGang := newPriorityTestBackend(t, "high", map[string]int32{"high": 1000})
	existing := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "default", OwnerReferences: ownedByPodGang(podGang)},
		Spec: kueuev1beta2.WorkloadSpec{
			QueueName:        "grove-poc",
			PriorityClassRef: kueuev1beta2.NewPodPriorityClassRef("system-cluster-critical"),
			Priority:         ptr.To[int32](2000000000),
		},
	}
	require.NoError(t, cl.Create(context.Background(), existing))

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))

	got := &kueuev1beta2.Workload{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(existing), got))
	assert.Equal(t, kueuev1beta2.NewPodPriorityClassRef("system-cluster-critical"), got.Spec.PriorityClassRef)
}

// TestBackend_ValidatePodCliqueSet_PriorityClassLabel verifies that the label is never a reason to reject a
// PodCliqueSet: syncWorkloadPriorityClass leaves a Workload that holds quota alone where Kueue would refuse the change.
func TestBackend_ValidatePodCliqueSet_PriorityClassLabel(t *testing.T) {
	testCases := []struct {
		description string
		// oldClass is nil for a create.
		oldClass *string
		newClass string
	}{
		{
			description: "create with the label is allowed",
			newClass:    "high",
		},
		{
			description: "create without the label is allowed",
		},
		{
			description: "changing the value is allowed",
			oldClass:    ptr.To("low"),
			newClass:    "high",
		},
		{
			// Tools that generate PodCliqueSets often set the label only for a non-zero priority setting.
			description: "adding the label is allowed",
			oldClass:    ptr.To(""),
			newClass:    "high",
		},
		{
			description: "removing the label is allowed",
			oldClass:    ptr.To("low"),
		},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue})
			require.NoError(t, b.Init(nil))
			withClass := func(class string) map[string]string {
				labels := map[string]string{queueNameLabel: "grove-poc"}
				if class != "" {
					labels[priorityClassLabel] = class
				}
				return labels
			}

			var opts []scheduler.ValidateOption
			if tc.oldClass != nil {
				oldPCS := &grovecorev1beta1.PodCliqueSet{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: withClass(*tc.oldClass)}}
				opts = append(opts, scheduler.WithOldPodCliqueSet(oldPCS))
			}
			pcs := &grovecorev1beta1.PodCliqueSet{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Labels: withClass(tc.newClass)}}
			require.NoError(t, b.ValidatePodCliqueSet(context.Background(), pcs, opts...))
		})
	}
}

func kueueProfile(raw string) configv1beta1.SchedulerProfile {
	return configv1beta1.SchedulerProfile{
		Name:   configv1beta1.SchedulerNameKueue,
		Config: &runtime.RawExtension{Raw: []byte(raw)},
	}
}

func TestBackend_Init_UnderlyingSchedulerName(t *testing.T) {
	tests := []struct {
		name              string
		profile           configv1beta1.SchedulerProfile
		wantScheduler     string
		wantGroupTopology bool
		wantErr           string // substring of the expected error; empty means valid
	}{
		{name: "no config", profile: configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}, wantScheduler: "default-scheduler"},
		{name: "empty raw config", profile: configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue, Config: &runtime.RawExtension{}}, wantScheduler: "default-scheduler"},
		{name: "empty config", profile: kueueProfile(`{}`), wantScheduler: "default-scheduler"},
		{name: "explicit empty scheduler name", profile: kueueProfile(`{"underlyingSchedulerName":""}`), wantScheduler: "default-scheduler"},
		{name: "other option set keeps default scheduler name", profile: kueueProfile(`{"enablePodSetGroupTopology":true}`), wantScheduler: "default-scheduler", wantGroupTopology: true},
		{name: "custom scheduler name keeps other defaults", profile: kueueProfile(`{"underlyingSchedulerName":"custom-scheduler"}`), wantScheduler: "custom-scheduler"},
		{name: "malformed json", profile: kueueProfile(`{invalid`), wantErr: "invalid kueue scheduler config"},
		{name: "spaces in scheduler name", profile: kueueProfile(`{"underlyingSchedulerName":"Bad Scheduler"}`), wantErr: "config.underlyingSchedulerName"},
		{name: "whitespace-only scheduler name", profile: kueueProfile(`{"underlyingSchedulerName":"   "}`), wantErr: "config.underlyingSchedulerName"},
		{name: "uppercase scheduler name", profile: kueueProfile(`{"underlyingSchedulerName":"CustomScheduler"}`), wantErr: "config.underlyingSchedulerName"},
		{name: "underscores in scheduler name", profile: kueueProfile(`{"underlyingSchedulerName":"default_scheduler"}`), wantErr: "config.underlyingSchedulerName"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := testutils.CreateDefaultFakeClient(nil)
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), tt.profile).(*schedulerBackend)

			err := b.Init(nil)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Equal(t, string(configv1beta1.SchedulerNameKube), b.config.UnderlyingSchedulerName)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantScheduler, b.config.UnderlyingSchedulerName)
			assert.Equal(t, tt.wantGroupTopology, ptr.Deref(b.config.EnablePodSetGroupTopology, false))
		})
	}
}
