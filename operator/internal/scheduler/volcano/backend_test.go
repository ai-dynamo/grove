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

package volcano

import (
	"context"
	"strings"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"
	schedulertest "github.com/ai-dynamo/grove/operator/test/utils/scheduler"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	volcanov1beta1 "volcano.sh/apis/pkg/apis/scheduling/v1beta1"
)

func TestBackend_PreparePod(t *testing.T) {
	cl := schedulertest.NewVolcanoClient(t)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
	b := New(cl, cl.Scheme(), recorder, profile)

	pod := testutils.NewPodBuilder("test-pod", "default").Build()
	pod.Labels = map[string]string{apicommon.LabelPodGang: "pg-1"}

	require.NoError(t, b.PreparePod(pod))

	assert.Equal(t, string(configv1beta1.SchedulerNameVolcano), pod.Spec.SchedulerName)
	assert.Equal(t, "pg-1", pod.Annotations[volcanov1beta1.VolcanoGroupNameAnnotationKey])
	assert.Equal(t, "pg-1", pod.Annotations[volcanov1beta1.KubeGroupNameAnnotationKey])
}

func TestBackend_PreparePodFailsWhenPodGangLabelMissing(t *testing.T) {
	cl := schedulertest.NewVolcanoClient(t)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
	b := New(cl, cl.Scheme(), recorder, profile)

	pod := testutils.NewPodBuilder("test-pod", "default").Build()

	require.ErrorContains(t, b.PreparePod(pod), "volcano scheduler requires pod label")
}

func TestBackend_Init(t *testing.T) {
	tests := []struct {
		name    string
		objects []client.Object
		wantErr string
		// wantEvent is the start of the event Init is expected to record; empty means no event.
		wantEvent string
	}{
		{
			name:    "PodGroup CRD exposes subGroupPolicy",
			objects: []client.Object{testutils.NewVolcanoPodGroupCRD(true)},
		},
		{
			name:      "PodGroup CRD missing",
			wantErr:   "failed to get CRD",
			wantEvent: "Warning VolcanoCapabilityUnavailable volcano scheduler backend requires Volcano 1.14 or newer",
		},
		{
			name:      "PodGroup CRD does not expose subGroupPolicy",
			objects:   []client.Object{testutils.NewVolcanoPodGroupCRD(false)},
			wantErr:   "requires Volcano 1.14 or newer",
			wantEvent: "Warning VolcanoCapabilityUnavailable volcano scheduler backend requires Volcano 1.14 or newer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cl := schedulertest.NewVolcanoClient(t, tt.objects...)
			recorder := record.NewFakeRecorder(10)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
			b := New(cl, cl.Scheme(), recorder, profile)

			err := b.Init(cl)
			if tt.wantEvent == "" {
				assert.Empty(t, recorder.Events)
			} else {
				require.Len(t, recorder.Events, 1)
				assert.True(t, strings.HasPrefix(<-recorder.Events, tt.wantEvent))
			}
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestBackend_SyncPodGang(t *testing.T) {
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pg-1",
			Namespace: "default",
			UID:       "uid-1",
			Labels: map[string]string{
				apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
			},
			Annotations: map[string]string{
				QueueAnnotationKey: "gpu-training",
			},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PriorityClassName: "high-priority",
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{Name: "worker", MinReplicas: 2},
				{Name: "ps", MinReplicas: 3},
			},
		},
	}
	cl := schedulertest.NewVolcanoClient(t, podGang)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
	b := New(cl, cl.Scheme(), recorder, profile)

	err := b.SyncPodGang(context.Background(), podGang)
	require.NoError(t, err)

	podGroup := &volcanov1beta1.PodGroup{}
	err = cl.Get(context.Background(), client.ObjectKey{Name: "pg-1", Namespace: "default"}, podGroup)
	require.NoError(t, err)
	assert.Equal(t, int32(5), podGroup.Spec.MinMember)
	assert.Equal(t, "gpu-training", podGroup.Spec.Queue)
	assert.Equal(t, "high-priority", podGroup.Spec.PriorityClassName)
	require.Len(t, podGroup.Spec.SubGroupPolicy, 2)
	assert.Equal(t, "worker", podGroup.Spec.SubGroupPolicy[0].Name)
	assert.Equal(t, map[string]string{apicommon.LabelPodClique: "worker"}, podGroup.Spec.SubGroupPolicy[0].LabelSelector.MatchLabels)
	assert.Equal(t, []string{apicommon.LabelPodClique}, podGroup.Spec.SubGroupPolicy[0].MatchLabelKeys)
	require.NotNil(t, podGroup.Spec.SubGroupPolicy[0].SubGroupSize)
	assert.Equal(t, int32(2), *podGroup.Spec.SubGroupPolicy[0].SubGroupSize)
	require.NotNil(t, podGroup.Spec.SubGroupPolicy[0].MinSubGroups)
	assert.Equal(t, int32(1), *podGroup.Spec.SubGroupPolicy[0].MinSubGroups)
	assert.Equal(t, "ps", podGroup.Spec.SubGroupPolicy[1].Name)
	require.NotNil(t, podGroup.Spec.SubGroupPolicy[1].SubGroupSize)
	assert.Equal(t, int32(3), *podGroup.Spec.SubGroupPolicy[1].SubGroupSize)
	require.NotNil(t, podGroup.Spec.SubGroupPolicy[1].MinSubGroups)
	assert.Equal(t, int32(1), *podGroup.Spec.SubGroupPolicy[1].MinSubGroups)
}

func TestBackend_SyncPodGangPreservesSchedulingConstraintsAfterRelease(t *testing.T) {
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pg-1",
			Namespace: "default",
			UID:       "uid-1",
			Annotations: map[string]string{
				QueueAnnotationKey: "gpu-training",
			},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PriorityClassName: "high-priority",
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{Name: "worker", MinReplicas: 2},
				{Name: "ps", MinReplicas: 3},
			},
		},
	}
	cl := schedulertest.NewVolcanoClient(t, podGang)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
	b := New(cl, cl.Scheme(), recorder, profile)

	err := b.SyncPodGang(context.Background(), podGang)
	require.NoError(t, err)

	podGang.Spec.PriorityClassName = "released-priority"
	podGang.Spec.PodGroups = []groveschedulerv1alpha1.PodGroup{
		{Name: "worker", MinReplicas: 0},
		{Name: "ps", MinReplicas: 0},
	}

	err = b.SyncPodGang(context.Background(), podGang)
	require.NoError(t, err)

	podGroup := &volcanov1beta1.PodGroup{}
	err = cl.Get(context.Background(), client.ObjectKey{Name: "pg-1", Namespace: "default"}, podGroup)
	require.NoError(t, err)
	assert.Equal(t, int32(5), podGroup.Spec.MinMember)
	assert.Equal(t, "released-priority", podGroup.Spec.PriorityClassName)
	require.Len(t, podGroup.Spec.SubGroupPolicy, 2)
	assert.Equal(t, "worker", podGroup.Spec.SubGroupPolicy[0].Name)
	require.NotNil(t, podGroup.Spec.SubGroupPolicy[0].SubGroupSize)
	assert.Equal(t, int32(2), *podGroup.Spec.SubGroupPolicy[0].SubGroupSize)
	assert.Equal(t, "ps", podGroup.Spec.SubGroupPolicy[1].Name)
	require.NotNil(t, podGroup.Spec.SubGroupPolicy[1].SubGroupSize)
	assert.Equal(t, int32(3), *podGroup.Spec.SubGroupPolicy[1].SubGroupSize)
}

func TestBackend_SyncPodGangDefaultQueue(t *testing.T) {
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pg-1",
			Namespace: "default",
			UID:       "uid-1",
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{
				{Name: "worker", MinReplicas: 2},
			},
		},
	}
	cl := schedulertest.NewVolcanoClient(t, podGang)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
	b := New(cl, cl.Scheme(), recorder, profile)

	err := b.SyncPodGang(context.Background(), podGang)
	require.NoError(t, err)

	podGroup := &volcanov1beta1.PodGroup{}
	err = cl.Get(context.Background(), client.ObjectKey{Name: "pg-1", Namespace: "default"}, podGroup)
	require.NoError(t, err)
	assert.Equal(t, DefaultQueue, podGroup.Spec.Queue)
}

func TestBackend_SyncPodGangQueueFromPodCliqueSet(t *testing.T) {
	newPCS := func(uid string, pcsQueue, cliqueQueue string) *grovecorev1beta1.PodCliqueSet {
		pcs := testutils.NewPodCliqueSetBuilder("volcano", "default", types.UID(uid)).
			WithReplicas(1).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("worker").
					WithReplicas(1).
					WithRoleName("worker-role").
					WithMinAvailable(1).
					WithPodSpec(corev1.PodSpec{
						SchedulerName: string(configv1beta1.SchedulerNameVolcano),
						Containers:    []corev1.Container{{Name: "worker", Image: "test:latest"}},
					}).
					Build(),
			).
			Build()
		if pcsQueue != "" {
			pcs.Annotations = map[string]string{QueueAnnotationKey: pcsQueue}
		}
		if cliqueQueue != "" {
			pcs.Spec.Template.Cliques[0].Annotations = map[string]string{QueueAnnotationKey: cliqueQueue}
		}
		return pcs
	}
	newPodGang := func(pcs *grovecorev1beta1.PodCliqueSet, ownerUID string, mirrorAnnotations bool) *groveschedulerv1alpha1.PodGang {
		var annotations map[string]string
		if mirrorAnnotations {
			annotations = pcs.Annotations
		}
		return &groveschedulerv1alpha1.PodGang{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "volcano-0",
				Namespace:   "default",
				UID:         "pg-uid",
				Annotations: annotations,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
					Kind:       "PodCliqueSet",
					Name:       pcs.Name,
					UID:        types.UID(ownerUID),
					Controller: ptr.To(true),
				}},
			},
			Spec: groveschedulerv1alpha1.PodGangSpec{
				PodGroups: []groveschedulerv1alpha1.PodGroup{{Name: "volcano-0-worker", MinReplicas: 1}},
			},
		}
	}

	testCases := []struct {
		description string
		pcsQueue    string
		cliqueQueue string
		pcsExists   bool
		ownerUID    string
		// unmirrored leaves the PodCliqueSet metadata annotations off the PodGang.
		unmirrored    bool
		expectedQueue string
	}{
		{
			description:   "queue set only on the clique templates is resolved from the PodCliqueSet",
			cliqueQueue:   "gpu-training",
			pcsExists:     true,
			ownerUID:      "pcs-uid",
			expectedQueue: "gpu-training",
		},
		{
			description:   "queue mirrored onto the PodGang is used without reading the PodCliqueSet",
			pcsQueue:      "gpu-training",
			pcsExists:     false,
			ownerUID:      "pcs-uid",
			expectedQueue: "gpu-training",
		},
		{
			description:   "queue on the PodCliqueSet metadata is used when the PodGang has no annotation",
			pcsQueue:      "gpu-training",
			pcsExists:     true,
			ownerUID:      "pcs-uid",
			unmirrored:    true,
			expectedQueue: "gpu-training",
		},
		{
			description:   "no queue anywhere defaults to default",
			pcsExists:     true,
			ownerUID:      "pcs-uid",
			expectedQueue: DefaultQueue,
		},
		{
			description:   "missing owning PodCliqueSet defaults to default",
			cliqueQueue:   "gpu-training",
			pcsExists:     false,
			ownerUID:      "pcs-uid",
			expectedQueue: DefaultQueue,
		},
		{
			description:   "PodCliqueSet with a different UID is not used",
			cliqueQueue:   "gpu-training",
			pcsExists:     true,
			ownerUID:      "old-pcs-uid",
			expectedQueue: DefaultQueue,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := newPCS("pcs-uid", tc.pcsQueue, tc.cliqueQueue)
			podGang := newPodGang(pcs, tc.ownerUID, !tc.unmirrored)
			objects := []client.Object{podGang}
			if tc.pcsExists {
				objects = append(objects, pcs)
			}
			cl := schedulertest.NewVolcanoClient(t, objects...)
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano})

			require.NoError(t, b.SyncPodGang(context.Background(), podGang))

			podGroup := &volcanov1beta1.PodGroup{}
			require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Name: "volcano-0", Namespace: "default"}, podGroup))
			assert.Equal(t, tc.expectedQueue, podGroup.Spec.Queue)
		})
	}
}

func TestBackend_SyncPodGangPodCliqueSetReadError(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("volcano", "default", types.UID("pcs-uid")).
		WithReplicas(1).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithReplicas(1).
				WithRoleName("worker-role").
				WithMinAvailable(1).
				WithPodSpec(corev1.PodSpec{
					SchedulerName: string(configv1beta1.SchedulerNameVolcano),
					Containers:    []corev1.Container{{Name: "worker", Image: "test:latest"}},
				}).
				Build(),
		).
		Build()
	pcs.Spec.Template.Cliques[0].Annotations = map[string]string{QueueAnnotationKey: "gpu-training"}
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "volcano-0",
			Namespace: "default",
			UID:       "pg-uid",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
				Kind:       "PodCliqueSet",
				Name:       pcs.Name,
				UID:        pcs.UID,
				Controller: ptr.To(true),
			}},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{{Name: "volcano-0-worker", MinReplicas: 1}},
		},
	}
	readErr := apierrors.NewTimeoutError("fake timeout", 1)

	testCases := []struct {
		description      string
		existingPodGroup bool
	}{
		{
			description:      "PodGroup is not created when the PodCliqueSet read fails",
			existingPodGroup: false,
		},
		{
			description:      "existing PodGroup is left untouched when the PodCliqueSet read fails",
			existingPodGroup: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			objects := []client.Object{podGang.DeepCopy(), pcs.DeepCopy()}
			if tc.existingPodGroup {
				objects = append(objects, &volcanov1beta1.PodGroup{
					ObjectMeta: metav1.ObjectMeta{Name: "volcano-0", Namespace: "default"},
					Spec:       volcanov1beta1.PodGroupSpec{Queue: "existing-queue", MinMember: 1},
				})
			}
			cl := testutils.NewTestClientBuilder().
				WithScheme(schedulertest.NewVolcanoScheme(t)).
				WithObjects(objects...).
				RecordErrorForObjects(testutils.ClientMethodGet, readErr, client.ObjectKeyFromObject(pcs)).
				Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano})

			err := b.SyncPodGang(context.Background(), podGang)
			require.Error(t, err)
			assert.True(t, apierrors.IsTimeout(err))

			podGroup := &volcanov1beta1.PodGroup{}
			getErr := cl.Get(context.Background(), client.ObjectKey{Name: "volcano-0", Namespace: "default"}, podGroup)
			if !tc.existingPodGroup {
				assert.True(t, apierrors.IsNotFound(getErr))
				return
			}
			require.NoError(t, getErr)
			assert.Equal(t, "existing-queue", podGroup.Spec.Queue)
			assert.Equal(t, int32(1), podGroup.Spec.MinMember)
			assert.Empty(t, podGroup.OwnerReferences)
		})
	}
}

func TestBackend_ValidatePodCliqueSet(t *testing.T) {
	cl := schedulertest.NewVolcanoClient(t)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
	b := New(cl, cl.Scheme(), recorder, profile)

	pcs := &grovecorev1beta1.PodCliqueSet{
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				TopologyConstraint: &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainZone},
				},
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{
						Name: "worker",
						Spec: grovecorev1beta1.PodCliqueSpec{
							PodSpec: corev1.PodSpec{},
						},
					},
				},
			},
		},
	}

	err := b.ValidatePodCliqueSet(context.Background(), pcs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not support topologyConstraint")
}

func TestBackend_ValidatePodCliqueSetQueues(t *testing.T) {
	makePCS := func() *grovecorev1beta1.PodCliqueSet {
		return testutils.NewPodCliqueSetBuilder("volcano", "default", "test-uid").
			WithReplicas(1).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("worker").
					WithReplicas(1).
					WithRoleName("worker-role").
					WithMinAvailable(1).
					WithPodSpec(corev1.PodSpec{
						SchedulerName: string(configv1beta1.SchedulerNameVolcano),
						Containers:    []corev1.Container{{Name: "worker", Image: "test:latest"}},
					}).
					Build(),
			).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("ps").
					WithReplicas(1).
					WithRoleName("ps-role").
					WithMinAvailable(1).
					WithPodSpec(corev1.PodSpec{
						SchedulerName: string(configv1beta1.SchedulerNameVolcano),
						Containers:    []corev1.Container{{Name: "ps", Image: "test:latest"}},
					}).
					Build(),
			).
			Build()
	}

	makeQueue := func(name string, state volcanov1beta1.QueueState) *volcanov1beta1.Queue {
		return &volcanov1beta1.Queue{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Status:     volcanov1beta1.QueueStatus{State: state},
		}
	}

	testCases := []struct {
		description      string
		mutate           func(*grovecorev1beta1.PodCliqueSet)
		existingObjs     []client.Object
		errorContains    string
		errorNotContains string
		errorIs          error
	}{
		{
			description: "global queue is used when cliques do not override",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Annotations = map[string]string{QueueAnnotationKey: "gpu-training"}
			},
			existingObjs: []client.Object{makeQueue("gpu-training", volcanov1beta1.QueueStateOpen)},
		},
		{
			description: "cliques can repeat the same queue as metadata",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Annotations = map[string]string{QueueAnnotationKey: "gpu-training"}
				pcs.Spec.Template.Cliques[0].Annotations = map[string]string{QueueAnnotationKey: "gpu-training"}
			},
			existingObjs: []client.Object{makeQueue("gpu-training", volcanov1beta1.QueueStateOpen)},
		},
		{
			description: "conflicting metadata and clique queues are rejected",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Annotations = map[string]string{QueueAnnotationKey: "gpu-training"}
				pcs.Spec.Template.Cliques[0].Annotations = map[string]string{QueueAnnotationKey: "high-priority"}
			},
			errorIs: errConflictingQueueAnnotations,
		},
		{
			description: "all cliques must resolve to the same queue",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Spec.Template.Cliques[0].Annotations = map[string]string{QueueAnnotationKey: "gpu-training"}
				pcs.Spec.Template.Cliques[1].Annotations = map[string]string{QueueAnnotationKey: "high-priority"}
			},
			errorContains: "all PodCliques in a PodCliqueSet using volcano scheduler must resolve to the same queue",
		},
		{
			description: "missing queue defaults to default",
			mutate:      func(_ *grovecorev1beta1.PodCliqueSet) {},
			existingObjs: []client.Object{
				makeQueue(DefaultQueue, volcanov1beta1.QueueStateOpen),
			},
		},
		{
			description: "queue name must be valid",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Annotations = map[string]string{QueueAnnotationKey: "Invalid_Queue"}
			},
			errorContains: "metadata.annotations[scheduling.grove.io/volcano-queue]",
		},
		{
			description: "invalid global queue returns before checking queue object",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Annotations = map[string]string{QueueAnnotationKey: "Invalid_Queue"}
			},
			errorContains:    "metadata.annotations[scheduling.grove.io/volcano-queue]",
			errorNotContains: "does not exist",
		},
		{
			description: "queue must exist",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Annotations = map[string]string{QueueAnnotationKey: "missing"}
			},
			errorContains: `volcano queue "missing" does not exist`,
		},
		{
			description: "queue must be open",
			mutate: func(pcs *grovecorev1beta1.PodCliqueSet) {
				pcs.Annotations = map[string]string{QueueAnnotationKey: "closed"}
			},
			existingObjs:  []client.Object{makeQueue("closed", "Closed")},
			errorContains: `volcano queue "closed" is not Open`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			pcs := makePCS()
			tc.mutate(pcs)
			cl := schedulertest.NewVolcanoClient(t, tc.existingObjs...)
			recorder := record.NewFakeRecorder(10)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
			b := New(cl, cl.Scheme(), recorder, profile)

			err := b.ValidatePodCliqueSet(context.Background(), pcs)
			if tc.errorIs != nil {
				require.ErrorIs(t, err, tc.errorIs)
				return
			}
			if tc.errorContains != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.errorContains)
				if tc.errorNotContains != "" {
					assert.NotContains(t, err.Error(), tc.errorNotContains)
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestBackend_ValidatePodCliqueSetQueueOnUpdate(t *testing.T) {
	makePCS := func(queue string) *grovecorev1beta1.PodCliqueSet {
		pcs := testutils.NewPodCliqueSetBuilder("volcano", "default", "test-uid").
			WithReplicas(1).
			WithPodCliqueTemplateSpec(
				testutils.NewPodCliqueTemplateSpecBuilder("worker").
					WithReplicas(1).
					WithRoleName("worker-role").
					WithMinAvailable(1).
					WithPodSpec(corev1.PodSpec{
						SchedulerName: string(configv1beta1.SchedulerNameVolcano),
						Containers:    []corev1.Container{{Name: "worker", Image: "test:latest"}},
					}).
					Build(),
			).
			Build()
		if queue != "" {
			pcs.Annotations = map[string]string{QueueAnnotationKey: queue}
		}
		return pcs
	}
	makeQueue := func(name string, state volcanov1beta1.QueueState) *volcanov1beta1.Queue {
		return &volcanov1beta1.Queue{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Status:     volcanov1beta1.QueueStatus{State: state},
		}
	}
	now := metav1.Now()

	testCases := []struct {
		description   string
		oldQueue      string
		newQueue      string
		terminating   bool
		existingObjs  []client.Object
		errorContains string
	}{
		{
			description:  "unchanged queue that was closed is not re-checked",
			oldQueue:     "team-a",
			newQueue:     "team-a",
			existingObjs: []client.Object{makeQueue("team-a", volcanov1beta1.QueueStateClosing)},
		},
		{
			description: "unchanged queue that was deleted is not re-checked",
			oldQueue:    "team-a",
			newQueue:    "team-a",
		},
		{
			description: "unchanged default queue is not re-checked",
		},
		{
			// team-b does not exist, so this case only passes through the deletion check.
			description:  "terminating PodCliqueSet is not re-checked even when its queue changes",
			oldQueue:     "team-a",
			newQueue:     "team-b",
			terminating:  true,
			existingObjs: []client.Object{makeQueue("team-a", volcanov1beta1.QueueStateClosed)},
		},
		{
			description:   "moving to a queue that is not Open is rejected",
			oldQueue:      "team-a",
			newQueue:      "team-b",
			existingObjs:  []client.Object{makeQueue("team-a", volcanov1beta1.QueueStateOpen), makeQueue("team-b", volcanov1beta1.QueueStateClosed)},
			errorContains: `volcano queue "team-b" is not Open`,
		},
		{
			description:   "moving to a queue that does not exist is rejected",
			oldQueue:      "team-a",
			newQueue:      "team-b",
			existingObjs:  []client.Object{makeQueue("team-a", volcanov1beta1.QueueStateOpen)},
			errorContains: `volcano queue "team-b" does not exist`,
		},
		{
			description:  "moving to an Open queue is allowed",
			oldQueue:     "team-a",
			newQueue:     "team-b",
			existingObjs: []client.Object{makeQueue("team-b", volcanov1beta1.QueueStateOpen)},
		},
		{
			description:   "an invalid queue name is still rejected",
			oldQueue:      "team-a",
			newQueue:      "Invalid_Queue",
			errorContains: "metadata.annotations[scheduling.grove.io/volcano-queue]",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			oldPCS := makePCS(tc.oldQueue)
			newPCS := makePCS(tc.newQueue)
			if tc.terminating {
				newPCS.DeletionTimestamp = &now
				newPCS.Finalizers = nil
			}
			cl := schedulertest.NewVolcanoClient(t, tc.existingObjs...)
			recorder := record.NewFakeRecorder(10)
			profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano}
			b := New(cl, cl.Scheme(), recorder, profile)

			err := b.ValidatePodCliqueSet(context.Background(), newPCS, scheduler.WithOldPodCliqueSet(oldPCS))
			if tc.errorContains != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.errorContains)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestBackend_SyncPodGangIgnoresTerminatingPodGang(t *testing.T) {
	now := metav1.Now()
	podGang := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "pg-terminating",
			Namespace:         "default",
			UID:               "uid-terminating",
			DeletionTimestamp: &now,
			Finalizers:        []string{"example.com/hold"},
		},
		Spec: groveschedulerv1alpha1.PodGangSpec{
			PodGroups: []groveschedulerv1alpha1.PodGroup{{Name: "worker", MinReplicas: 1}},
		},
	}
	cl := schedulertest.NewVolcanoClient(t, podGang)
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameVolcano})

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))
	err := cl.Get(context.Background(), client.ObjectKeyFromObject(podGang), &volcanov1beta1.PodGroup{})
	assert.True(t, apierrors.IsNotFound(err))
}
