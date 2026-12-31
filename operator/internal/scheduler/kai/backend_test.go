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

package kai

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apicommonconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/podgangmigrator"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	kaischedulingv2alpha2 "github.com/kai-scheduler/api/scheduling/v2alpha2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestBackend_SyncPodGang_ReplicaLockScope(t *testing.T) {
	tests := []struct {
		name          string
		secondReplica int
		wantBlocked   bool
	}{
		{name: "serializes sibling PodGangs", secondReplica: 0, wantBlocked: true},
		{name: "allows another replica concurrently", secondReplica: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcs := newPodCliqueSet("lock-scope", "team-a")
			pcs.Spec.Replicas = 2
			objects := []client.Object{pcs}
			podGangsByReplica := make(map[int][]*groveschedulerv1alpha1.PodGang, 2)
			for replica := range 2 {
				first := testutils.NewPodGangBuilder("first", pcs.Namespace).WithPodGroup("worker", 1).Build()
				second := testutils.NewPodGangBuilder("second", pcs.Namespace).WithPodGroup("worker", 1).Build()
				firstEntry := configureTestAnchorEntry(pcs, first, replica, "1000")
				secondEntry := configureTestAnchorEntry(pcs, second, replica, "2000")
				pgm := testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, replica).
					WithEntries(firstEntry, secondEntry).
					Build()
				objects = append(objects, pgm, first, second)
				podGangsByReplica[replica] = []*groveschedulerv1alpha1.PodGang{first, second}
			}

			baseClient := testutils.NewTestClientBuilder().WithObjects(objects...).Build()
			blockingClient := &blockingPodGangMapGetClient{
				Client:     baseClient,
				blockedKey: testPodGangMapKey(pcs, 0),
				getStarted: make(chan client.ObjectKey, 4),
				release:    make(chan struct{}),
			}
			backend := New(blockingClient, baseClient.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
			initTestBackend(t, backend, blockingClient)

			firstResult := make(chan error, 1)
			go func() { firstResult <- backend.SyncPodGang(context.Background(), podGangsByReplica[0][0]) }()
			require.Equal(t, blockingClient.blockedKey, receiveObjectKey(t, blockingClient.getStarted))

			secondResult := make(chan error, 1)
			go func() {
				secondResult <- backend.SyncPodGang(context.Background(), podGangsByReplica[tt.secondReplica][1])
			}()
			if tt.wantBlocked {
				select {
				case key := <-blockingClient.getStarted:
					t.Fatalf("second reconciliation reached PodGangMap %s before sibling released replica PodGroup lock", key)
				case <-time.After(50 * time.Millisecond):
				}
			} else {
				require.Equal(t, testPodGangMapKey(pcs, 1), receiveObjectKey(t, blockingClient.getStarted))
				require.NoError(t, <-secondResult)
			}

			close(blockingClient.release)
			require.NoError(t, <-firstResult)
			if tt.wantBlocked {
				require.NoError(t, <-secondResult)
			}
		})
	}
}

func TestBackend_DoesNotExposePerPodGangMembership(t *testing.T) {
	// The epoch migrator's name-only capability cannot express replica PodGroup and leaf membership.
	// KAI must leave both fields to PreparePod and replica PodGroup reconciliation.
	cl := testutils.CreateDefaultFakeClient(nil)
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	assert.NotImplements(t, (*podgangmigrator.PodGangMembershipAnnotator)(nil), b)
}

func TestBackend_PreparePod(t *testing.T) {
	cl := testutils.CreateDefaultFakeClient(nil)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai}
	b := New(cl, cl.Scheme(), recorder, profile)

	pod := testutils.NewPodBuilder("test-pod", "default").
		WithSchedulerName("default-scheduler").
		Build()
	pod.Labels = map[string]string{
		apicommon.LabelPartOfKey:                "test-pcs",
		apicommon.LabelPodCliqueSetReplicaIndex: "2",
		apicommon.LabelPodGang:                  "test-pcs-2-1000",
		apicommon.LabelPodClique:                "test-pcs-2-test-clique",
	}
	pod.Annotations = map[string]string{"keep": "me"}

	require.NoError(t, b.PreparePod(pod))

	assert.Equal(t, "kai-scheduler", pod.Spec.SchedulerName)
	assert.Equal(t, "me", pod.Annotations["keep"])
	assert.Equal(t, "true", pod.Annotations["kai.scheduler/skip-podgrouper"])
	assert.Equal(t, replicaPodGroupName("test-pcs", 2), pod.Annotations["pod-group-name"])
	assert.Equal(t, "test-pcs-2-test-clique-1000", pod.Labels["kai.scheduler/subgroup-name"])
}

func TestBackend_PreparePod_PreservesExistingSkipAnnotation(t *testing.T) {
	cl := testutils.CreateDefaultFakeClient(nil)
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai}
	b := New(cl, cl.Scheme(), recorder, profile)

	pod := testutils.NewPodBuilder("test-pod", "default").
		Build()
	pod.Labels = map[string]string{
		apicommon.LabelPartOfKey:                "test-pcs",
		apicommon.LabelPodCliqueSetReplicaIndex: "0",
		apicommon.LabelPodGang:                  "test-pcs-0-1000",
		apicommon.LabelPodClique:                "test-clique",
	}
	pod.Annotations = map[string]string{"kai.scheduler/skip-podgrouper": "custom"}

	require.NoError(t, b.PreparePod(pod))

	assert.Equal(t, "true", pod.Annotations["kai.scheduler/skip-podgrouper"])
}

func TestBackend_PreparePod_RequiresReplicaPodGroupIdentity(t *testing.T) {
	validLabels := map[string]string{
		apicommon.LabelPartOfKey:                "test-pcs",
		apicommon.LabelPodCliqueSetReplicaIndex: "0",
		apicommon.LabelPodGang:                  "test-pcs-0-1000",
		apicommon.LabelPodClique:                "test-clique",
	}
	tests := []struct {
		name          string
		label         string
		value         string
		wantErrSubstr string
	}{
		{name: "PodCliqueSet name", label: apicommon.LabelPartOfKey, wantErrSubstr: apicommon.LabelPartOfKey},
		{name: "replica index", label: apicommon.LabelPodCliqueSetReplicaIndex, wantErrSubstr: apicommon.LabelPodCliqueSetReplicaIndex},
		{name: "invalid replica index", label: apicommon.LabelPodCliqueSetReplicaIndex, value: "invalid", wantErrSubstr: "failed to convert replica index"},
		{name: "negative replica index", label: apicommon.LabelPodCliqueSetReplicaIndex, value: "-1", wantErrSubstr: "invalid grove.io/podcliqueset-replica-index"},
		{name: "PodGang name", label: apicommon.LabelPodGang, wantErrSubstr: apicommon.LabelPodGang},
		{name: "PodClique name", label: apicommon.LabelPodClique, wantErrSubstr: apicommon.LabelPodClique},
	}

	b := &schedulerBackend{name: string(configv1beta1.SchedulerNameKai)}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := &corev1.Pod{}
			pod.Labels = maps.Clone(validLabels)
			if tt.value == "" {
				delete(pod.Labels, tt.label)
			} else {
				pod.Labels[tt.label] = tt.value
			}

			require.ErrorContains(t, b.PreparePod(pod), tt.wantErrSubstr)
		})
	}
}

func TestBackend_SyncPodGang_CreateAndUpdate(t *testing.T) {
	pcs := newPodCliqueSet("test-pcs", "team-a", podCliqueTemplateWithQueue("worker-template", "team-a"))
	podGang := testutils.NewPodGangBuilder("test-podgang", "default").
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		WithPodGroup("worker", 2).
		Build()
	pgm := configureTestAnchorPodGang(pcs, podGang)
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)

	ctx := context.Background()
	require.NoError(t, b.SyncPodGang(ctx, podGang))

	replicaPodGroup := &kaischedulingv2alpha2.PodGroup{}
	require.NoError(t, cl.Get(ctx, replicaPodGroupKey(pcs, 0), replicaPodGroup))
	assert.True(t, metav1.IsControlledBy(replicaPodGroup, pcs))
	assert.Equal(t, "team-a", replicaPodGroup.Spec.Queue)
	assert.Equal(t, int32(2), *requireSubGroup(t, replicaPodGroup, testLeafName(pcs, podGang.Name, "worker")).MinMember)
	current := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGang), current))
	assert.Equal(t, annotationValSkipPGR, current.Annotations[annotationKeySkipPGR])
	assert.Contains(t, current.Finalizers, podGangFinalizer)

	current.Spec.PodGroups[0].MinReplicas = 4
	require.NoError(t, cl.Update(ctx, current))
	require.NoError(t, b.SyncPodGang(ctx, current))
	require.NoError(t, cl.Get(ctx, replicaPodGroupKey(pcs, 0), replicaPodGroup))
	assert.Equal(t, int32(4), *requireSubGroup(t, replicaPodGroup, testLeafName(pcs, podGang.Name, "worker")).MinMember)
}

func TestBackend_SyncLegacyPodGangRemovesReplicaPodGroupFinalizer(t *testing.T) {
	pcs := newPodCliqueSet("legacy-pcs", "team-a")
	podGang := testutils.NewPodGangBuilder(apicommon.GenerateBasePodGangName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: 0}), pcs.Namespace).
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		Build()
	podGang.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
		Kind:       "PodCliqueSet",
		Name:       pcs.Name,
		UID:        pcs.UID,
		Controller: ptr.To(true),
	}}
	podGang.Finalizers = []string{podGangFinalizer}
	pgm := testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 0).
		WithEntries(testutils.NewAnchorEntry("test-generation", "1000", "")).
		Build()

	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))
	updated := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(podGang), updated))
	assert.NotContains(t, updated.Annotations, annotationKeySkipPGR)
	assert.NotContains(t, updated.Finalizers, podGangFinalizer)
}

func TestBackend_SyncStalePodGangDoesNotInstallReplicaPodGroupFinalizer(t *testing.T) {
	pcs := newPodCliqueSet("stale-pcs", "team-a")
	podGang := testutils.NewPodGangBuilder("anchor", pcs.Namespace).
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		Build()
	pgm := configureTestAnchorPodGang(pcs, podGang)
	podGang.Labels[apicommon.LabelPodCliqueSetGenerationHash] = "stale-generation"

	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)

	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), apicommon.LabelPodCliqueSetGenerationHash)
	updated := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(podGang), updated))
	assert.NotContains(t, updated.Finalizers, podGangFinalizer)
}

func TestBackend_SyncPodGang_IncompletePodGangMapPreservesReplicaPodGroupWithoutInstallingFinalizer(t *testing.T) {
	pcs := newPodCliqueSet("incomplete-pcs", "team-a")
	podGang := testutils.NewPodGangBuilder("anchor", pcs.Namespace).
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		WithPodGroup("worker", 1).
		Build()
	pgm := configureTestAnchorPodGang(pcs, podGang)
	pgm.Spec.Entries = append(pgm.Spec.Entries, testutils.NewTailEntry("test-generation", "2000", "workers", 1))
	existing := &kaischedulingv2alpha2.PodGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      replicaPodGroupName(pcs.Name, 0),
			Namespace: pcs.Namespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
				Kind:       "PodCliqueSet",
				Name:       pcs.Name,
				UID:        pcs.UID,
				Controller: ptr.To(true),
			}},
		},
		Spec: kaischedulingv2alpha2.PodGroupSpec{Queue: "preserve-me"},
	}

	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)
	require.NoError(t, cl.Create(t.Context(), existing))

	err := b.SyncPodGang(context.Background(), podGang)
	assert.True(t, apierrors.IsNotFound(err))

	updatedPodGang := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(podGang), updatedPodGang))
	assert.NotContains(t, updatedPodGang.Finalizers, podGangFinalizer)
	assert.NotContains(t, updatedPodGang.Annotations, annotationKeySkipPGR)

	unchanged := &kaischedulingv2alpha2.PodGroup{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(existing), unchanged))
	assert.Equal(t, "preserve-me", unchanged.Spec.Queue)
}

func TestBackend_SyncPodGang_MigratesPodsIdempotently(t *testing.T) {
	pcs := newPodCliqueSet("migration-pcs", "team-a")
	podGang := testutils.NewPodGangBuilder("anchor", pcs.Namespace).
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		WithPodGroup("worker", 2).
		Build()
	podGang.UID = "anchor-uid"
	pgm := configureTestAnchorPodGang(pcs, podGang)
	pod := legacyPodGangPod(pcs, podGang, "worker")

	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang, pod).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))
	replicaPodGroup := &kaischedulingv2alpha2.PodGroup{}
	require.NoError(t, cl.Get(context.Background(), replicaPodGroupKey(pcs, 0), replicaPodGroup))
	assert.True(t, metav1.IsControlledBy(replicaPodGroup, pcs))

	migrated := &corev1.Pod{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(pod), migrated))
	assert.Equal(t, replicaPodGroup.Name, migrated.Annotations[annotationPodGroup])
	assert.Equal(t, annotationValSkipPGR, migrated.Annotations[annotationKeySkipPGR])
	assert.Equal(t, "keep", migrated.Annotations["unrelated"])
	assert.Equal(t, testLeafName(pcs, podGang.Name, "worker"), migrated.Labels[labelSubGroup])
	podResourceVersion := migrated.ResourceVersion
	podGroupResourceVersion := replicaPodGroup.ResourceVersion

	currentPodGang := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(podGang), currentPodGang))
	require.NoError(t, b.SyncPodGang(context.Background(), currentPodGang))
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(pod), migrated))
	require.NoError(t, cl.Get(context.Background(), replicaPodGroupKey(pcs, 0), replicaPodGroup))
	assert.Equal(t, podResourceVersion, migrated.ResourceVersion)
	assert.Equal(t, podGroupResourceVersion, replicaPodGroup.ResourceVersion)
}

func TestBackend_SyncPodGang_CoherentAnchorsPreserveMaterializedMinimums(t *testing.T) {
	pcs := newPodCliqueSet("coherent-pcs", "team-a")
	pcs.Status.CurrentGenerationHash = ptr.To("new-generation")
	oldAnchor := testutils.NewPodGangBuilder("old", pcs.Namespace).WithPodGroup("worker", 3).Build()
	newAnchor := testutils.NewPodGangBuilder("new", pcs.Namespace).WithPodGroup("worker", 2).Build()
	oldEntry := configureTestAnchorEntry(pcs, oldAnchor, 0, "1000")
	newEntry := configureTestAnchorEntry(pcs, newAnchor, 0, "2000")
	oldEntry.PodCliqueSetGenerationHash = "old-generation"
	newEntry.PodCliqueSetGenerationHash = "new-generation"
	oldAnchor.Labels[apicommon.LabelPodCliqueSetGenerationHash] = oldEntry.PodCliqueSetGenerationHash
	newAnchor.Labels[apicommon.LabelPodCliqueSetGenerationHash] = newEntry.PodCliqueSetGenerationHash
	pgm := testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 0).WithEntries(oldEntry, newEntry).Build()
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, oldAnchor, newAnchor).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)

	require.NoError(t, b.SyncPodGang(context.Background(), newAnchor))
	replicaPodGroup := &kaischedulingv2alpha2.PodGroup{}
	require.NoError(t, cl.Get(context.Background(), replicaPodGroupKey(pcs, 0), replicaPodGroup))
	assert.Equal(t, int32(2), *replicaPodGroup.Spec.MinSubGroup)
	assert.Equal(t, int32(3), *requireSubGroup(t, replicaPodGroup, testLeafName(pcs, oldAnchor.Name, "worker")).MinMember)
	assert.Equal(t, int32(2), *requireSubGroup(t, replicaPodGroup, testLeafName(pcs, newAnchor.Name, "worker")).MinMember)

	pgm.Spec.Entries = []grovecorev1beta1.PodGangEntry{newEntry}
	require.NoError(t, cl.Update(context.Background(), pgm))
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(oldAnchor), oldAnchor))
	require.NoError(t, cl.Delete(context.Background(), oldAnchor))
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(oldAnchor), oldAnchor))
	require.NoError(t, b.SyncPodGang(context.Background(), oldAnchor))
	require.NoError(t, cl.Get(context.Background(), replicaPodGroupKey(pcs, 0), replicaPodGroup))
	assert.Equal(t, int32(1), *replicaPodGroup.Spec.MinSubGroup)
	assert.Equal(t, int32(2), *requireSubGroup(t, replicaPodGroup, testLeafName(pcs, newAnchor.Name, "worker")).MinMember)
	for _, group := range replicaPodGroup.Spec.SubGroups {
		assert.NotEqual(t, testLeafName(pcs, oldAnchor.Name, "worker"), group.Name)
	}
	assertPodGangFinalizerRemoved(t, cl, oldAnchor)
}

func TestBackend_SyncPodGang_CreatesReplicaPodGroupBeforePodMigrationFailure(t *testing.T) {
	pcs := newPodCliqueSet("migration-failure-pcs", "team-a")
	podGang := testutils.NewPodGangBuilder("anchor", pcs.Namespace).
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		WithPodGroup("worker", 1).
		Build()
	pgm := configureTestAnchorPodGang(pcs, podGang)
	pod := legacyPodGangPod(pcs, podGang, "worker")
	patchErr := apierrors.NewInternalError(errors.New("pod patch unavailable"))
	cl := testutils.NewTestClientBuilder().
		WithObjects(pcs, pgm, podGang, pod).
		RecordErrorForObjects(testutils.ClientMethodPatch, patchErr, client.ObjectKeyFromObject(pod)).
		Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)

	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "migrate Pod")
	require.NoError(t, cl.Get(context.Background(), replicaPodGroupKey(pcs, 0), &kaischedulingv2alpha2.PodGroup{}))

	unchanged := &corev1.Pod{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(pod), unchanged))
	assert.Equal(t, podGang.Name, unchanged.Annotations[annotationPodGroup])
}

func TestBackend_SyncPodGang_HoldsFinalizerForInvalidPodMembership(t *testing.T) {
	tests := []struct {
		name, label, wantErr string
	}{
		{name: "unknown PodGang", label: apicommon.LabelPodGang, wantErr: "outside replica PodGroup"},
		{name: "unknown PodClique", label: apicommon.LabelPodClique, wantErr: "missing KAI subgroup"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcs := newPodCliqueSet("invalid-membership-pcs", "team-a")
			anchor := testutils.NewPodGangBuilder("anchor", pcs.Namespace).WithPodGroup("server", 1).Build()
			pgm := configureTestAnchorPodGang(pcs, anchor)
			terminating := terminatingPodGang(pcs)
			pod := legacyPodGangPod(pcs, anchor, "server")
			pod.Labels[tt.label] = "unknown"
			cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, anchor, terminating, pod).Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
			initTestBackend(t, b, cl)

			require.ErrorContains(t, b.SyncPodGang(context.Background(), terminating), tt.wantErr)
			require.NoError(t, cl.Get(context.Background(), replicaPodGroupKey(pcs, 0), &kaischedulingv2alpha2.PodGroup{}))
			current := &groveschedulerv1alpha1.PodGang{}
			require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(terminating), current))
			assert.Contains(t, current.Finalizers, podGangFinalizer)
			unchanged := &corev1.Pod{}
			require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(pod), unchanged))
			assert.Equal(t, anchor.Name, unchanged.Annotations[annotationPodGroup])
			assert.NotContains(t, unchanged.Labels, labelSubGroup)
		})
	}
}

func TestBackend_SyncPodGang_DeletesScaledInReplicaPodGroupBeforeFinalizerRemoval(t *testing.T) {
	pcs := newPodCliqueSet("scaled-in-pcs", "team-a")
	pcs.Status.ScalingProgress = &grovecorev1beta1.PodCliqueSetScalingProgress{ScaleInReplicaIndices: []int32{1}}
	podGang := terminatingPodGang(pcs)
	podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "1"
	replicaPodGroup := ownedReplicaPodGroup(pcs, 1)
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)
	require.NoError(t, cl.Create(t.Context(), replicaPodGroup))

	require.NoError(t, b.SyncPodGang(context.Background(), podGang))
	assert.True(t, apierrors.IsNotFound(cl.Get(context.Background(), client.ObjectKeyFromObject(replicaPodGroup), &kaischedulingv2alpha2.PodGroup{})))

	assertPodGangFinalizerRemoved(t, cl, podGang)
}

func TestBackend_SyncPodGang_HoldsScaledInReplicaPodGroupWhileActivePodsRemain(t *testing.T) {
	pcs := newPodCliqueSet("scaled-in-pcs", "team-a")
	pcs.Status.ScalingProgress = &grovecorev1beta1.PodCliqueSetScalingProgress{ScaleInReplicaIndices: []int32{1}}
	podGang := terminatingPodGang(pcs)
	podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "1"
	replicaPodGroup := ownedReplicaPodGroup(pcs, 1)
	pod := legacyPodGangPod(pcs, podGang, "worker")
	pod.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "1"
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang, pod).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)
	require.NoError(t, cl.Create(t.Context(), replicaPodGroup))

	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "waiting for 1 Pods")
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(replicaPodGroup), &kaischedulingv2alpha2.PodGroup{}))

	current := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(podGang), current))
	assert.Contains(t, current.Finalizers, podGangFinalizer)
}

func TestBackend_SyncPodGang_KeepsReplicaPodGroupForRetainedSparseReplica(t *testing.T) {
	pcs := newPodCliqueSet("sparse-pcs", "team-a")
	pcs.Spec.Replicas = 1
	pcs.Status.ScalingProgress = &grovecorev1beta1.PodCliqueSetScalingProgress{ScaleInReplicaIndices: []int32{0}}
	podGang := terminatingPodGang(pcs)
	podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "1"
	replicaPodGroup := ownedReplicaPodGroup(pcs, 1)
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)
	require.NoError(t, cl.Create(t.Context(), replicaPodGroup))

	require.ErrorContains(t, b.SyncPodGang(context.Background(), podGang), "get PodGangMap")
	require.NoError(t, cl.Get(context.Background(), client.ObjectKeyFromObject(replicaPodGroup), &kaischedulingv2alpha2.PodGroup{}))
}

// TestBackend_SyncPodGang_ReplicaRecreationCleanupWithoutPodGangMap verifies cleanup without the source PodGangMap.
func TestBackend_SyncPodGang_ReplicaRecreationCleanupWithoutPodGangMap(t *testing.T) {
	at := metav1.NewTime(time.Unix(100, 0).UTC())
	tests := []struct {
		name        string
		replica     int
		replacement *grovecorev1beta1.PodCliqueSetReplicaReplacementProgress
		wantCleanup bool
	}{
		{
			name: "same-index source",
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex: 0,
			},
			wantCleanup: true,
		},
		{
			name: "same-index target after barrier",
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex:       0,
				SourceCleanupCompletedAt: &at,
			},
		},
		{
			name: "different-index source",
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex: 1,
			},
			wantCleanup: true,
		},
		{
			name: "different-index target", replica: 1,
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex: 1,
			},
		},
		{
			name: "retired source", replica: 3,
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex:          1,
				RetiredSourceReplicaIndices: []int32{3},
			},
			wantCleanup: true,
		},
		{
			name: "canceled source",
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex: 1,
				CanceledAt:         &at,
			},
			wantCleanup: true,
		},
		{
			name: "canceled target", replica: 1,
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex: 1,
				CanceledAt:         &at,
			},
			wantCleanup: true,
		},
		{
			name: "unrelated replica", replica: 4,
			replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex: 1,
			},
		},
		{name: "selection without replacement"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pcs := newPodCliqueSet("recreating-pcs", "team-a")
			pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
				RequiresReplicaRecreation: new(true),
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{
					ReplicaIndex: 0,
					Replacement:  tc.replacement.DeepCopy(),
				}},
			}
			podGang := terminatingPodGang(pcs)
			podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(tc.replica)
			podGroup := ownedReplicaPodGroup(pcs, tc.replica)

			// No PGM exists. Only explicit cleanup intent may bypass its lookup.
			cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang).Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10),
				configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
			initTestBackend(t, b, cl)
			require.NoError(t, cl.Create(ctx, podGroup))

			err := b.SyncPodGang(ctx, podGang)
			if !tc.wantCleanup {
				require.ErrorContains(t, err, "get PodGangMap")
				require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGroup),
					&kaischedulingv2alpha2.PodGroup{}))
				current := &groveschedulerv1alpha1.PodGang{}
				require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGang), current))
				assert.Contains(t, current.Finalizers, podGangFinalizer)
				return
			}

			require.NoError(t, err)
			assert.True(t, apierrors.IsNotFound(
				cl.Get(ctx, client.ObjectKeyFromObject(podGroup), &kaischedulingv2alpha2.PodGroup{}),
			))
			assertPodGangFinalizerRemoved(t, cl, podGang)
		})
	}
}

// TestBackend_SyncPodGang_RecreationCleanupWaitsForActivePods verifies active Pods delay scheduler cleanup.
func TestBackend_SyncPodGang_RecreationCleanupWaitsForActivePods(t *testing.T) {
	ctx := t.Context()
	pcs := newPodCliqueSet("recreating-pcs", "team-a")
	pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
		RequiresReplicaRecreation: new(true),
		CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{
			ReplicaIndex: 0,
			Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
				TargetReplicaIndex: 0,
			},
		}},
	}
	podGang := terminatingPodGang(pcs)
	podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "0"
	podGroup := ownedReplicaPodGroup(pcs, 0)
	pod := legacyPodGangPod(pcs, podGang, "worker")

	cl := testutils.NewTestClientBuilder().WithObjects(pcs, podGang, pod).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10),
		configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	initTestBackend(t, b, cl)
	require.NoError(t, cl.Create(ctx, podGroup))

	require.ErrorContains(t, b.SyncPodGang(ctx, podGang), "waiting for 1 Pods")
	require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGroup),
		&kaischedulingv2alpha2.PodGroup{}))
	current := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGang), current))
	assert.Contains(t, current.Finalizers, podGangFinalizer)

	require.NoError(t, cl.Delete(ctx, pod))
	require.NoError(t, b.SyncPodGang(ctx, podGang))
	assert.True(t, apierrors.IsNotFound(
		cl.Get(ctx, client.ObjectKeyFromObject(podGroup), &kaischedulingv2alpha2.PodGroup{}),
	))
	assertPodGangFinalizerRemoved(t, cl, podGang)
}

// TestBackend_SyncPodGang_RecreationCleanupPreservesDeletionGuards verifies scheduler cleanup retains deletion
// safeguards.
func TestBackend_SyncPodGang_RecreationCleanupPreservesDeletionGuards(t *testing.T) {
	deleteErr := apierrors.NewInternalError(errors.New("delete unavailable"))
	tests := []struct {
		name       string
		foreignUID types.UID
		deleteErr  *apierrors.StatusError
		wantError  string
	}{
		{
			name: "foreign owner", foreignUID: "another-pcs",
			wantError: "refusing to delete KAI PodGroup",
		},
		{
			name: "delete failure", deleteErr: deleteErr,
			wantError: "delete unavailable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pcs := newPodCliqueSet("recreating-pcs", "team-a")
			pcs.Status.UpdateProgress = &grovecorev1beta1.PodCliqueSetUpdateProgress{
				RequiresReplicaRecreation: new(true),
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{
					ReplicaIndex: 0,
					Replacement: &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{
						TargetReplicaIndex: 0,
					},
				}},
			}
			podGang := terminatingPodGang(pcs)
			podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "0"
			podGroup := ownedReplicaPodGroup(pcs, 0)
			if tc.foreignUID != "" {
				podGroup.OwnerReferences[0].UID = tc.foreignUID
			}

			cl := testutils.NewTestClientBuilder().
				WithObjects(pcs, podGang).
				RecordErrorForObjects(
					testutils.ClientMethodDelete,
					tc.deleteErr,
					client.ObjectKeyFromObject(podGroup),
				).
				Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10),
				configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
			initTestBackend(t, b, cl)
			require.NoError(t, cl.Create(ctx, podGroup))

			err := b.SyncPodGang(ctx, podGang)
			require.ErrorContains(t, err, tc.wantError)
			if tc.deleteErr != nil {
				assert.ErrorIs(t, err, tc.deleteErr)
			}
			require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGroup),
				&kaischedulingv2alpha2.PodGroup{}))
			current := &groveschedulerv1alpha1.PodGang{}
			require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(podGang), current))
			assert.Contains(t, current.Finalizers, podGangFinalizer)
		})
	}
}

func TestBackend_SyncPodGang_ReleasesFinalizerWhenPodCliqueSetIsDeletingOrMissing(t *testing.T) {
	tests := []struct {
		name       string
		includePCS bool
		deletePCS  bool
		replacePCS bool
	}{
		{name: "deleting", includePCS: true, deletePCS: true},
		{name: "missing"},
		{name: "recreated with the same name", includePCS: true, replacePCS: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcs := newPodCliqueSet("owned-pcs", "team-a")
			if tt.deletePCS {
				now := metav1.Now()
				pcs.DeletionTimestamp = &now
				pcs.Finalizers = []string{"test.grove.io/hold"}
			}
			podGang := terminatingPodGang(pcs)
			if tt.replacePCS {
				pcs.UID = types.UID("recreated-pcs-uid")
			}
			objects := []client.Object{podGang}
			if tt.includePCS {
				objects = append(objects, pcs)
			}
			cl := testutils.NewTestClientBuilder().WithObjects(objects...).Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
			initTestBackend(t, b, cl)

			require.NoError(t, b.SyncPodGang(context.Background(), podGang))
			assertPodGangFinalizerRemoved(t, cl, podGang)
		})
	}
}

func TestBackend_ValidatePodCliqueSetQueues(t *testing.T) {
	tests := []struct {
		name          string
		pcs           *grovecorev1beta1.PodCliqueSet
		wantErrSubstr string
	}{
		{
			name: "matching PodCliqueSet and template queues",
			pcs: newPodCliqueSet(
				"matching-queues-pcs",
				"team-a",
				podCliqueTemplateWithQueue("worker", "team-a"),
			),
		},
		{
			name: "PodCliqueSet queue without template queue",
			pcs: newPodCliqueSet(
				"pcs-only-queue-pcs",
				"team-a",
				podCliqueTemplateWithQueue("worker", ""),
			),
		},
		{
			name: "matching template-only queues",
			pcs: newPodCliqueSet(
				"template-only-queue-pcs",
				"",
				podCliqueTemplateWithQueue("worker-a", "team-a"),
				podCliqueTemplateWithQueue("worker-b", "team-a"),
			),
		},
		{
			name: "different PodCliqueSet and template queues",
			pcs: newPodCliqueSet(
				"conflicting-pcs-template-queues-pcs",
				"team-a",
				podCliqueTemplateWithQueue("worker", "team-b"),
			),
			wantErrSubstr: "is \"team-a\" but PodClique template \"worker\" resolves to \"team-b\"",
		},
		{
			name: "conflicting template-only queues",
			pcs: newPodCliqueSet(
				"conflicting-template-queues-pcs",
				"",
				podCliqueTemplateWithQueue("worker-a", "team-a"),
				podCliqueTemplateWithQueue("worker-b", "team-b"),
			),
			wantErrSubstr: "conflicting KAI queues",
		},
		{
			name: "missing queue",
			pcs: newPodCliqueSet(
				"missing-queue-pcs",
				"",
				podCliqueTemplateWithQueue("worker", ""),
			),
			wantErrSubstr: "no KAI queue is configured",
		},
		{
			name: "labels override annotations",
			pcs: func() *grovecorev1beta1.PodCliqueSet {
				pcs := newPodCliqueSet(
					"label-precedence-pcs",
					"team-a",
					podCliqueTemplateWithQueue("worker", "team-a"),
				)
				pcs.Annotations = map[string]string{labelKeyQueueName: "team-b"}
				pcs.Spec.Template.Cliques[0].Annotations = map[string]string{labelKeyQueueName: "team-b"}
				return pcs
			}(),
		},
		{
			name: "annotations are used when labels are absent",
			pcs: func() *grovecorev1beta1.PodCliqueSet {
				pcs := newPodCliqueSet(
					"annotation-fallback-pcs",
					"",
					podCliqueTemplateWithQueue("worker", ""),
				)
				pcs.Annotations = map[string]string{labelKeyQueueName: "team-a"}
				pcs.Spec.Template.Cliques[0].Annotations = map[string]string{labelKeyQueueName: "team-a"}
				return pcs
			}(),
		},
	}

	b := &schedulerBackend{queueLabelKey: labelKeyQueueName}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := b.ValidatePodCliqueSet(context.Background(), tt.pcs)
			if tt.wantErrSubstr != "" {
				require.ErrorContains(t, err, tt.wantErrSubstr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestBackend_SyncPodGang_MappingFailuresDoNotCreatePodGroup(t *testing.T) {
	tests := []struct {
		name          string
		pcs           *grovecorev1beta1.PodCliqueSet
		omitPCS       bool
		wantErrSubstr string
	}{
		{
			name:          "missing PodCliqueSet controller owner",
			wantErrSubstr: "has no controlling PodCliqueSet",
		},
		{
			name: "controlling PodCliqueSet is absent",
			pcs: newPodCliqueSet(
				"absent-pcs",
				"team-a",
				podCliqueTemplateWithQueue("worker", "team-b"),
			),
			omitPCS:       true,
			wantErrSubstr: "get controlling PodCliqueSet default/absent-pcs",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podGang := testutils.NewPodGangBuilder("test-podgang", "default").
				WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
				Build()
			objects := []client.Object{podGang}
			if tt.pcs != nil {
				pgm := configureTestAnchorPodGang(tt.pcs, podGang)
				if !tt.omitPCS {
					objects = append(objects, tt.pcs, pgm)
				}
			}

			cl := testutils.NewTestClientBuilder().WithObjects(objects...).Build()
			b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
			initTestBackend(t, b, cl)

			err := b.SyncPodGang(context.Background(), podGang)
			require.ErrorContains(t, err, tt.wantErrSubstr)

			podGroups := &kaischedulingv2alpha2.PodGroupList{}
			require.NoError(t, cl.List(context.Background(), podGroups))
			assert.Empty(t, podGroups.Items, "PodGroup must not be created when PodGang mapping fails")
		})
	}
}

func TestInheritRuntimeManagedFields_TopologyConstraint(t *testing.T) {
	preferred := kaischedulingv2alpha2.TopologyConstraint{Topology: "pool", PreferredTopologyLevel: "host"}
	required := kaischedulingv2alpha2.TopologyConstraint{Topology: "workload", RequiredTopologyLevel: "rack"}
	tests := []struct {
		name    string
		source  string
		desired kaischedulingv2alpha2.TopologyConstraint
		want    kaischedulingv2alpha2.TopologyConstraint
	}{
		{name: "preserve the node pool preference", source: "system", want: preferred},
		{name: "explicit workload placement takes precedence", source: "system", desired: required, want: required},
		{name: "clear stale user placement", source: "user"},
		{name: "clear stale placement without a system source"},
	}

	b := &schedulerBackend{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			existing := &kaischedulingv2alpha2.PodGroup{}
			if tt.source != "" {
				existing.Annotations = map[string]string{"topology.kai/source": tt.source}
			}
			existing.Spec.TopologyConstraint = preferred
			desired := &kaischedulingv2alpha2.PodGroup{}
			desired.Spec.TopologyConstraint = tt.desired

			got := b.inheritRuntimeManagedFields(existing, desired)
			assert.Equal(t, tt.want, got.Spec.TopologyConstraint)
			assert.Equal(t, tt.desired, desired.Spec.TopologyConstraint)
		})
	}
}

func TestPodGroupsEqual_AllowsTargetOnlyMetadata(t *testing.T) {
	desired := &kaischedulingv2alpha2.PodGroup{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      map[string]string{"source-label": "desired"},
			Annotations: map[string]string{"source-annotation": "desired"},
		},
	}
	existing := desired.DeepCopy()
	existing.Labels[labelKeyNodePoolName] = "runtime-node-pool"
	existing.Annotations["kai.scheduler/runtime"] = "preserve"

	assert.True(t, podGroupsEqual(existing, desired))

	existing.Labels["source-label"] = "stale"
	assert.False(t, podGroupsEqual(existing, desired))
}

func TestUpdatePodGroup_CopiesDesiredMetadataAndPreservesTargetOnlyMetadata(t *testing.T) {
	existing := &kaischedulingv2alpha2.PodGroup{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{labelKeyNodePoolName: "runtime-node-pool"},
		},
	}
	desired := &kaischedulingv2alpha2.PodGroup{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      map[string]string{"source-label": "desired"},
			Annotations: map[string]string{"source-annotation": "desired"},
		},
	}

	updatePodGroup(existing, desired)

	assert.Equal(t, map[string]string{
		labelKeyNodePoolName: "runtime-node-pool",
		"source-label":       "desired",
	}, existing.Labels)
	assert.Equal(t, map[string]string{"source-annotation": "desired"}, existing.Annotations)
}

func newPodCliqueSet(name, queue string, cliques ...*grovecorev1beta1.PodCliqueTemplateSpec) *grovecorev1beta1.PodCliqueSet {
	builder := testutils.NewPodCliqueSetBuilder(name, "default", types.UID(name+"-uid"))
	for _, clique := range cliques {
		builder.WithPodCliqueTemplateSpec(clique)
	}
	pcs := builder.Build()
	if queue != "" {
		pcs.Labels = map[string]string{labelKeyQueueName: queue}
	}
	return pcs
}

func podCliqueTemplateWithQueue(name, queue string) *grovecorev1beta1.PodCliqueTemplateSpec {
	labels := map[string]string{}
	if queue != "" {
		labels[labelKeyQueueName] = queue
	}
	return testutils.NewPodCliqueTemplateSpecBuilder(name).WithLabels(labels).Build()
}

func setPodCliqueSetControllerOwner(podGang *groveschedulerv1alpha1.PodGang, pcs *grovecorev1beta1.PodCliqueSet) {
	if podGang.Labels == nil {
		podGang.Labels = map[string]string{}
	}
	podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "0"
	podGang.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
		Kind:       "PodCliqueSet",
		Name:       pcs.Name,
		UID:        pcs.UID,
		Controller: ptr.To(true),
	}}
}

func configureTestAnchorPodGang(pcs *grovecorev1beta1.PodCliqueSet, podGang *groveschedulerv1alpha1.PodGang) *grovecorev1beta1.PodGangMap {
	entry := configureTestAnchorEntry(pcs, podGang, 0, "1000")
	return testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 0).WithEntries(entry).Build()
}

func configureTestAnchorEntry(pcs *grovecorev1beta1.PodCliqueSet, podGang *groveschedulerv1alpha1.PodGang, replica int, epoch string) grovecorev1beta1.PodGangEntry {
	const generationHash = "test-generation"
	entry := testutils.NewPodGangEntryBuilder(generationHash, epoch).
		WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
		Build()
	podGang.Name = apicommon.GenerateAnchorPodGangName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: replica}, epoch)
	setPodCliqueSetControllerOwner(podGang, pcs)
	podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = strconv.Itoa(replica)
	podGang.Labels[apicommon.LabelEpoch] = epoch
	podGang.Labels[apicommon.LabelPodGangRole] = string(entry.Role)
	podGang.Labels[apicommon.LabelPodCliqueSetGenerationHash] = generationHash
	podGang.Labels[apicommon.LabelSchedulerName] = string(configv1beta1.SchedulerNameKai)
	return entry
}

func legacyPodGangPod(pcs *grovecorev1beta1.PodCliqueSet, podGang *groveschedulerv1alpha1.PodGang, podCliqueName string) *corev1.Pod {
	labels := apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name)
	labels[apicommon.LabelPodCliqueSetReplicaIndex] = podGang.Labels[apicommon.LabelPodCliqueSetReplicaIndex]
	labels[apicommon.LabelPodGang] = podGang.Name
	labels[apicommon.LabelPodClique] = podCliqueName
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name:        podGang.Name + "-pod",
		Namespace:   pcs.Namespace,
		Labels:      labels,
		Annotations: map[string]string{annotationPodGroup: podGang.Name, "unrelated": "keep"},
	}}
}

func testLeafName(pcs *grovecorev1beta1.PodCliqueSet, podGangName, podGroupName string) string {
	names, err := newSubGroupNamer(pcs.Name, 0).forPodGang(podGangName)
	if err != nil {
		panic(err)
	}
	return names.podGroupLeaf(podGroupName)
}

func ownedReplicaPodGroup(pcs *grovecorev1beta1.PodCliqueSet, replica int) *kaischedulingv2alpha2.PodGroup {
	return &kaischedulingv2alpha2.PodGroup{ObjectMeta: metav1.ObjectMeta{
		Name:      replicaPodGroupName(pcs.Name, replica),
		Namespace: pcs.Namespace,
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
			Kind:       "PodCliqueSet",
			Name:       pcs.Name,
			UID:        pcs.UID,
			Controller: ptr.To(true),
		}},
	}}
}

func requireSubGroup(t *testing.T, podGroup *kaischedulingv2alpha2.PodGroup, name string) *kaischedulingv2alpha2.SubGroup {
	t.Helper()
	subGroup := findSubGroup(podGroup, name)
	require.NotNil(t, subGroup, "subgroup %q not found", name)
	return subGroup
}

func findSubGroup(podGroup *kaischedulingv2alpha2.PodGroup, name string) *kaischedulingv2alpha2.SubGroup {
	for i := range podGroup.Spec.SubGroups {
		if podGroup.Spec.SubGroups[i].Name == name {
			return &podGroup.Spec.SubGroups[i]
		}
	}
	return nil
}

func terminatingPodGang(pcs *grovecorev1beta1.PodCliqueSet) *groveschedulerv1alpha1.PodGang {
	const name = "terminating-podgang"
	podGang := testutils.NewPodGangBuilder(name, pcs.Namespace).
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		WithDeletionTimestamp().
		Build()
	podGang.UID = types.UID(name + "-uid")
	podGang.Labels[apicommon.LabelEpoch] = "retired-epoch"
	podGang.Finalizers = []string{podGangFinalizer}
	setPodCliqueSetControllerOwner(podGang, pcs)
	return podGang
}

func assertPodGangFinalizerRemoved(t *testing.T, cl client.Client, podGang *groveschedulerv1alpha1.PodGang) {
	t.Helper()
	updated := &groveschedulerv1alpha1.PodGang{}
	err := cl.Get(context.Background(), client.ObjectKeyFromObject(podGang), updated)
	if apierrors.IsNotFound(err) {
		return
	}
	require.NoError(t, err)
	assert.NotContains(t, updated.Finalizers, podGangFinalizer)
}

type blockingPodGangMapGetClient struct {
	client.Client
	blockedKey client.ObjectKey
	getStarted chan client.ObjectKey
	release    chan struct{}
	once       sync.Once
}

func (c *blockingPodGangMapGetClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, isPodGangMap := obj.(*grovecorev1beta1.PodGangMap); isPodGangMap {
		c.getStarted <- key
		if key == c.blockedKey {
			wait := false
			c.once.Do(func() { wait = true })
			if wait {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-c.release:
				}
			}
		}
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func receiveObjectKey(t *testing.T, keys <-chan client.ObjectKey) client.ObjectKey {
	t.Helper()
	select {
	case key := <-keys:
		return key
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for PodGangMap read")
		return client.ObjectKey{}
	}
}

func testPodGangMapKey(pcs *grovecorev1beta1.PodCliqueSet, replica int) client.ObjectKey {
	return client.ObjectKey{
		Namespace: pcs.Namespace,
		Name:      apicommon.GeneratePodGangMapName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: replica}),
	}
}

type kaiBackendInitializer interface {
	Init(client.Client) error
}

func initTestBackend(t *testing.T, backend kaiBackendInitializer, cl client.Client) {
	t.Helper()
	require.NoError(t, backend.Init(cl))
}

func TestBackend_ResolveTopologyName(t *testing.T) {
	externallyManagedCT := &grovecorev1beta1.ClusterTopologyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "externally-managed-binding"},
		Spec: grovecorev1beta1.ClusterTopologyBindingSpec{
			Levels: []grovecorev1beta1.TopologyLevel{{Key: "zone"}},
			SchedulerTopologyBindings: []grovecorev1beta1.SchedulerTopologyBinding{
				{SchedulerName: string(configv1beta1.SchedulerNameKai), TopologyReference: "external-kai-topology"},
			},
		},
	}
	groveManagedCT := &grovecorev1beta1.ClusterTopologyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "grove-managed-binding"},
		Spec:       grovecorev1beta1.ClusterTopologyBindingSpec{Levels: []grovecorev1beta1.TopologyLevel{{Key: "zone"}}},
	}
	otherSchedulerCT := &grovecorev1beta1.ClusterTopologyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "other-scheduler-binding"},
		Spec: grovecorev1beta1.ClusterTopologyBindingSpec{
			Levels: []grovecorev1beta1.TopologyLevel{{Key: "zone"}},
			SchedulerTopologyBindings: []grovecorev1beta1.SchedulerTopologyBinding{
				{SchedulerName: "some-other-scheduler", TopologyReference: "some-other-topology"},
			},
		},
	}

	cl := testutils.NewTestClientBuilder().
		WithObjects(externallyManagedCT, groveManagedCT, otherSchedulerCT).
		Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai}).(*schedulerBackend)

	tests := []struct {
		name        string
		bindingName string
		want        string
	}{
		{name: "empty binding name", bindingName: "", want: ""},
		{name: "externally-managed binding resolves to TopologyReference", bindingName: "externally-managed-binding", want: "external-kai-topology"},
		{name: "grove-managed binding falls back to binding name", bindingName: "grove-managed-binding", want: "grove-managed-binding"},
		{name: "binding without an entry for this scheduler falls back to binding name", bindingName: "other-scheduler-binding", want: "other-scheduler-binding"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := b.resolveTopologyName(context.Background(), tt.bindingName)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("binding not found returns an error", func(t *testing.T) {
		_, err := b.resolveTopologyName(context.Background(), "does-not-exist")
		require.ErrorContains(t, err, "does-not-exist")
	})
}

func TestBackend_SyncPodGang_MissingClusterTopologyBindingFailsLoudly(t *testing.T) {
	pcs := newPodCliqueSet(
		"missing-ct-pcs",
		"team-a",
		podCliqueTemplateWithQueue("worker", "team-a"),
	)
	podGang := testutils.NewPodGangBuilder("missing-ct-podgang", "default").
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		Build()
	pgm := configureTestAnchorPodGang(pcs, podGang)
	// No ClusterTopologyBinding named "deleted-binding" exists; normally the admission webhook
	// would reject this at creation time, but it could have been deleted afterward.
	podGang.Annotations = map[string]string{"grove.io/topology-name": "deleted-binding"}
	podGang.Spec.TopologyConstraint = &groveschedulerv1alpha1.TopologyConstraint{
		PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{
			Required: ptr.To("zone"),
		},
	}
	podGang.Spec.PodGroups = []groveschedulerv1alpha1.PodGroup{
		{Name: "worker", MinReplicas: 1},
	}

	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	require.NoError(t, b.Init(cl))

	err := b.SyncPodGang(context.Background(), podGang)
	require.ErrorContains(t, err, "deleted-binding")

	podGroup := &kaischedulingv2alpha2.PodGroup{}
	err = cl.Get(context.Background(), replicaPodGroupKey(pcs, 0), podGroup)
	assert.True(t, apierrors.IsNotFound(err), "PodGroup must not be created when the ClusterTopologyBinding cannot be resolved")
}

func TestBackend_SyncPodGang_ResolvesExternallyManagedTopologyName(t *testing.T) {
	pcs := newPodCliqueSet(
		"topology-pcs",
		"team-a",
		podCliqueTemplateWithQueue("worker", "team-a"),
	)
	ct := &grovecorev1beta1.ClusterTopologyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "mnnvl-topology-binding"},
		Spec: grovecorev1beta1.ClusterTopologyBindingSpec{
			Levels: []grovecorev1beta1.TopologyLevel{{Key: "zone"}},
			SchedulerTopologyBindings: []grovecorev1beta1.SchedulerTopologyBinding{
				{SchedulerName: string(configv1beta1.SchedulerNameKai), TopologyReference: "mnnvl-topology"},
			},
		},
	}
	podGang := testutils.NewPodGangBuilder("topology-podgang", "default").
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		Build()
	pgm := configureTestAnchorPodGang(pcs, podGang)
	podGang.Annotations = map[string]string{"grove.io/topology-name": ct.Name}
	podGang.Spec.TopologyConstraint = &groveschedulerv1alpha1.TopologyConstraint{
		PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{
			Required: ptr.To("zone"),
		},
	}
	podGang.Spec.PodGroups = []groveschedulerv1alpha1.PodGroup{
		{Name: "worker", MinReplicas: 1},
	}

	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, ct, podGang).Build()
	b := New(cl, cl.Scheme(), record.NewFakeRecorder(10), configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
	require.NoError(t, b.Init(cl))

	ctx := context.Background()
	require.NoError(t, b.SyncPodGang(ctx, podGang))

	podGroup := &kaischedulingv2alpha2.PodGroup{}
	require.NoError(t, cl.Get(ctx, replicaPodGroupKey(pcs, 0), podGroup))
	assert.Equal(t, "mnnvl-topology", podGroup.Spec.TopologyConstraint.Topology)
}

func TestBackend_SyncPodGang_SetsPreemptibilityFromPodCliqueSet(t *testing.T) {
	tests := []struct {
		name        string
		labels      map[string]string
		annotations map[string]string
		want        kaischedulingv2alpha2.Preemptibility
		wantWarning string
	}{
		{
			name: "unset leaves KAI's priority-based default",
			want: "",
		},
		{
			name:   "label",
			labels: map[string]string{labelKeyPreemptibility: "non-preemptible"},
			want:   kaischedulingv2alpha2.NonPreemptible,
		},
		{
			name:        "semi-preemptible is left unset",
			labels:      map[string]string{labelKeyPreemptibility: "semi-preemptible"},
			want:        "",
			wantWarning: "Warning UnsupportedKAIPreemptibility",
		},
		{
			name:        "annotation is ignored, as KAI's podgrouper ignores it",
			annotations: map[string]string{labelKeyPreemptibility: "preemptible"},
			want:        "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcs := newPodCliqueSet("preemptibility-pcs", "team-a", podCliqueTemplateWithQueue("worker", ""))
			for k, v := range tt.labels {
				pcs.Labels[k] = v
			}
			pcs.Annotations = tt.annotations
			podGang := testutils.NewPodGangBuilder("preemptibility-podgang", "default").
				WithPodGroup("worker", 1).
				WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
				Build()
			pgm := configureTestAnchorPodGang(pcs, podGang)

			cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang).Build()
			recorder := record.NewFakeRecorder(10)
			b := New(cl, cl.Scheme(), recorder, configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai})
			require.NoError(t, b.Init(cl))

			ctx := context.Background()
			require.NoError(t, b.SyncPodGang(ctx, podGang))

			podGroup := &kaischedulingv2alpha2.PodGroup{}
			require.NoError(t, cl.Get(ctx, replicaPodGroupKey(pcs, 0), podGroup))
			assert.Equal(t, tt.want, podGroup.Spec.Preemptibility)
			if tt.wantWarning == "" {
				assert.Empty(t, recorder.Events)
			} else {
				require.Len(t, recorder.Events, 1)
				assert.Contains(t, <-recorder.Events, tt.wantWarning)
			}
		})
	}
}

// An invalid value is rejected at admission. A PodCliqueSet admitted before that check keeps its
// PodGroup, without preemptibility, and gets a warning.
func TestBackend_InvalidPreemptibility(t *testing.T) {
	pcs := newPodCliqueSet("invalid-preemptibility-pcs", "team-a", podCliqueTemplateWithQueue("worker", ""))
	pcs.Labels[labelKeyPreemptibility] = "sometimes"

	b := &schedulerBackend{queueLabelKey: labelKeyQueueName}
	require.ErrorContains(t, b.ValidatePodCliqueSet(context.Background(), pcs), "invalid preemptibility value: sometimes")

	podGang := testutils.NewPodGangBuilder("invalid-preemptibility-podgang", "default").
		WithPodGroup("worker", 1).
		WithSchedulerName(string(configv1beta1.SchedulerNameKai)).
		Build()
	pgm := configureTestAnchorPodGang(pcs, podGang)
	cl := testutils.NewTestClientBuilder().WithObjects(pcs, pgm, podGang).Build()
	recorder := record.NewFakeRecorder(10)
	b = New(cl, cl.Scheme(), recorder, configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKai}).(*schedulerBackend)
	require.NoError(t, b.Init(cl))

	ctx := context.Background()
	require.NoError(t, b.SyncPodGang(ctx, podGang))
	podGroup := &kaischedulingv2alpha2.PodGroup{}
	require.NoError(t, cl.Get(ctx, replicaPodGroupKey(pcs, 0), podGroup))
	assert.Empty(t, podGroup.Spec.Preemptibility)
	require.Len(t, recorder.Events, 1)
	assert.Contains(t, <-recorder.Events, "Warning InvalidKAIPreemptibility")
}

func TestGetTopologyName(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		want        string
	}{
		{
			name:        "Grove annotation",
			annotations: map[string]string{apicommonconstants.AnnotationTopologyName: "grove-topology"},
			want:        "grove-topology",
		},
		{
			name:        "legacy KAI annotation",
			annotations: map[string]string{annotationKeyTopology: "kai-topology"},
			want:        "kai-topology",
		},
		{
			name: "both set prefers Grove annotation",
			annotations: map[string]string{
				apicommonconstants.AnnotationTopologyName: "grove-topology",
				annotationKeyTopology:                     "kai-topology",
			},
			want: "grove-topology",
		},
		{
			name: "neither set with nil annotations",
			want: "",
		},
		{
			name:        "neither set with non-nil annotations",
			annotations: map[string]string{"other": "value"},
			want:        "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podGang := &groveschedulerv1alpha1.PodGang{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: tt.annotations,
				},
			}
			assert.Equal(t, tt.want, getTopologyName(podGang))
		})
	}
}
