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
	"strings"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/podclique/expectations"
	"github.com/ai-dynamo/grove/operator/internal/expect"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// TestControllerConstants tests the controller constants
func TestControllerConstants(t *testing.T) {
	// Verifies that controller name is set correctly
	assert.Equal(t, "podclique-controller", controllerName)
}

// TestPodPredicate_Delete tests the pod predicate's Delete path for the scenario:
// when a managed pod (e.g. pending) is manually deleted, the informer sees a Delete event before the next reconcile.
// The predicate must call ObserveDeletions so the pod's UID is removed from create expectations (uidsToAdd),
// allowing the controller to recreate the pod on the next reconcile instead of treating it as "informer slow".
func TestPodPredicate_Delete(t *testing.T) {
	const ns, pclqName, podName, podGangName = "default", "pclq-1", "pclq-1-0", "pclq-1-pg-0"
	pclqObjMeta := metav1.ObjectMeta{Namespace: ns, Name: pclqName}
	// The observer records and lowers expectations under the pod's PodGang-scoped key.
	expectationsKey, err := expectations.PodGangScopedExpectationsStoreKey(pclqObjMeta, podGangName)
	require.NoError(t, err)

	t.Run("managed pod with PodClique owner: ObserveDeletions removes UID from create expectations so pod can be recreated", func(t *testing.T) {
		store := expect.NewExpectationsStore()
		podUID := types.UID("pod-deleted-manually")
		require.NoError(t, store.ExpectCreations(logr.Discard(), expectationsKey, podUID))

		createExpectations := store.GetCreateExpectations(expectationsKey)
		require.Contains(t, createExpectations, podUID, "setup: create expectation should contain pod UID")

		r := &Reconciler{expectationsStore: store}
		pred := r.podPredicate()
		pod := testutils.NewPodBuilder(podName, ns).
			WithOwner(pclqName).
			WithLabels(map[string]string{
				apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
				apicommon.LabelPodGang:      podGangName,
			}).
			Build()
		pod.UID = podUID

		funcs, ok := pred.(predicate.Funcs)
		require.True(t, ok, "predicate must be predicate.Funcs")
		result := funcs.DeleteFunc(event.DeleteEvent{Object: pod})

		createExpectationsAfter := store.GetCreateExpectations(expectationsKey)
		assert.NotContains(t, createExpectationsAfter, podUID,
			"ObserveDeletions should remove the deleted pod UID from uidsToAdd so next reconcile can recreate the pod")
		assert.True(t, result, "predicate should allow the event so the handler enqueues reconcile")
	})
}

// TestPodPredicateUpdate verifies the pod predicate's Update path. A managed pod whose Scheduled or
// Ready condition transitions must enqueue a reconcile so PodClique.Status.ScheduledReplicas and
// ReadyReplicas stay current. Updates with no relevant status change, a spec change, or an
// unmanaged pod must not enqueue.
func TestPodPredicateUpdate(t *testing.T) {
	const ns, pclqName, podName = "default", "pclq-1", "pclq-1-0"
	r := &Reconciler{expectationsStore: expect.NewExpectationsStore()}
	pred, ok := r.podPredicate().(predicate.Funcs)
	require.True(t, ok, "predicate must be predicate.Funcs")

	managedPod := func(conds ...corev1.PodCondition) *corev1.Pod {
		b := testutils.NewPodBuilder(podName, ns).
			WithOwner(pclqName).
			WithLabels(map[string]string{apicommon.LabelManagedByKey: apicommon.LabelManagedByValue})
		for _, c := range conds {
			b = b.WithCondition(c)
		}
		return b.Build()
	}
	withPhase := func(pod *corev1.Pod, phase corev1.PodPhase) *corev1.Pod {
		pod.Status.Phase = phase
		return pod
	}
	scheduled := corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}
	notScheduled := corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse}
	ready := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue}
	notReady := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionFalse}

	tests := []struct {
		name     string
		oldPod   *corev1.Pod
		newPod   *corev1.Pod
		wantFire bool
	}{
		{
			name:     "Scheduled False to True enqueues",
			oldPod:   managedPod(notScheduled),
			newPod:   managedPod(scheduled),
			wantFire: true,
		},
		{
			name:     "Scheduled condition appears as True enqueues",
			oldPod:   managedPod(),
			newPod:   managedPod(scheduled),
			wantFire: true,
		},
		{
			name:     "Ready False to True enqueues",
			oldPod:   managedPod(scheduled, notReady),
			newPod:   managedPod(scheduled, ready),
			wantFire: true,
		},
		{
			// The kubelet fails a Pod whose containers are still waiting, e.g. evicted mid image pull:
			// no condition or container status changes, only the phase.
			name:     "phase Pending to Failed enqueues",
			oldPod:   withPhase(managedPod(scheduled), corev1.PodPending),
			newPod:   withPhase(managedPod(scheduled), corev1.PodFailed),
			wantFire: true,
		},
		{
			name:     "no relevant status change does not enqueue",
			oldPod:   managedPod(scheduled, ready),
			newPod:   managedPod(scheduled, ready),
			wantFire: false,
		},
		{
			name:     "unmanaged pod does not enqueue",
			oldPod:   testutils.NewPodBuilder(podName, ns).WithCondition(notScheduled).Build(),
			newPod:   testutils.NewPodBuilder(podName, ns).WithCondition(scheduled).Build(),
			wantFire: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantFire, pred.UpdateFunc(event.UpdateEvent{ObjectOld: tt.oldPod, ObjectNew: tt.newPod}))
		})
	}

	t.Run("spec change does not enqueue even with a Scheduled transition", func(t *testing.T) {
		oldPod := managedPod(notScheduled)
		newPod := managedPod(scheduled)
		newPod.Generation = oldPod.Generation + 1
		assert.False(t, pred.UpdateFunc(event.UpdateEvent{ObjectOld: oldPod, ObjectNew: newPod}))
	})
}

func TestMapPodCliqueSetToPCLQs(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "test-uid").
		WithReplicas(3).
		WithStandaloneClique("worker").
		WithPodCliqueScalingGroupConfig(grovecorev1beta1.PodCliqueScalingGroupConfig{
			Name:        "group",
			CliqueNames: []string{"member"},
		}).
		WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
			CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 1}, {ReplicaIndex: 4}},
		}).
		Build()

	requests := mapPodCliqueSetToPCLQs()(context.Background(), pcs)

	assert.Equal(t, []reconcile.Request{
		{NamespacedName: types.NamespacedName{Namespace: "default", Name: "test-pcs-1-worker"}},
		{NamespacedName: types.NamespacedName{Namespace: "default", Name: "test-pcs-4-worker"}},
	}, requests)
}

// TestPodCliqueSetPredicateSelectedReplicaChanges verifies that the PodCliqueSet watch predicate
// enqueues PodClique reconciles only when a new PCS replica is selected for update.
func TestPodCliqueSetPredicateSelectedReplicaChanges(t *testing.T) {
	pred, ok := podCliqueSetPredicate().(predicate.Funcs)
	require.True(t, ok, "predicate must be predicate.Funcs")

	tests := []struct {
		name        string
		oldProgress *grovecorev1beta1.PodCliqueSetUpdateProgress
		newProgress *grovecorev1beta1.PodCliqueSetUpdateProgress
		want        bool
	}{
		{
			name: "currently updating starts",
			newProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
			},
			want: true,
		},
		{
			name: "currently updating clears",
			oldProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
			},
			newProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{},
			want:        false,
		},
		{
			name: "currently updating moves",
			oldProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
			},
			newProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 1}},
			},
			want: true,
		},
		{
			name: "currently updating adds a replica",
			oldProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
			},
			newProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}, {ReplicaIndex: 2}},
			},
			want: true,
		},
		{
			name: "currently updating unchanged",
			oldProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
			},
			newProgress: &grovecorev1beta1.PodCliqueSetUpdateProgress{
				CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{ReplicaIndex: 0}},
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pred.UpdateFunc(event.UpdateEvent{
				ObjectOld: &grovecorev1beta1.PodCliqueSet{Status: grovecorev1beta1.PodCliqueSetStatus{CurrentGenerationHash: ptr.To("generation"), UpdateProgress: tt.oldProgress}},
				ObjectNew: &grovecorev1beta1.PodCliqueSet{Status: grovecorev1beta1.PodCliqueSetStatus{CurrentGenerationHash: ptr.To("generation"), UpdateProgress: tt.newProgress}},
			})
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestPodCliqueScalingGroupPredicateGenerationStatusChanges verifies that the
// PodCliqueScalingGroup watch predicate triggers PodClique reconciles when the PCSG's view
// of the PodCliqueSet generation changes during a rolling update.
func TestPodCliqueScalingGroupPredicateGenerationStatusChanges(t *testing.T) {
	pred, ok := podCliqueScalingGroupPredicate().(predicate.Funcs)
	require.True(t, ok, "predicate must be predicate.Funcs")

	tests := []struct {
		name    string
		oldPCSG *grovecorev1beta1.PodCliqueScalingGroup
		newPCSG *grovecorev1beta1.PodCliqueScalingGroup
		want    bool
	}{
		{
			name: "current generation changes",
			oldPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				CurrentPodCliqueSetGenerationHash: ptr.To("old-generation"),
			}},
			newPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				CurrentPodCliqueSetGenerationHash: ptr.To("new-generation"),
			}},
			want: true,
		},
		{
			name: "equal current generation values with different pointers do not enqueue",
			oldPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				CurrentPodCliqueSetGenerationHash: ptr.To("generation"),
			}},
			newPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				CurrentPodCliqueSetGenerationHash: ptr.To("generation"),
			}},
			want: false,
		},
		{
			name: "update target generation changes",
			oldPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				UpdateProgress: &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{PodCliqueSetGenerationHash: "old-generation"},
			}},
			newPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				UpdateProgress: &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{PodCliqueSetGenerationHash: "new-generation"},
			}},
			want: true,
		},
		{
			name: "generation status unchanged",
			oldPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				CurrentPodCliqueSetGenerationHash: ptr.To("generation"),
				UpdateProgress:                    &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{PodCliqueSetGenerationHash: "generation"},
			}},
			newPCSG: &grovecorev1beta1.PodCliqueScalingGroup{Status: grovecorev1beta1.PodCliqueScalingGroupStatus{
				CurrentPodCliqueSetGenerationHash: ptr.To("generation"),
				UpdateProgress:                    &grovecorev1beta1.PodCliqueScalingGroupUpdateProgress{PodCliqueSetGenerationHash: "generation"},
			}},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pred.UpdateFunc(event.UpdateEvent{ObjectOld: tt.oldPCSG, ObjectNew: tt.newPCSG})
			assert.Equal(t, tt.want, got)
		})
	}
}

// Test_isMarkedForDeletion tests if a deletion timestamp is set on the pod
func Test_isMarkedForDeletion(t *testing.T) {
	now := ptr.To(metav1.Now())
	tests := []struct {
		name        string
		updateEvent event.UpdateEvent
		want        bool
	}{
		{
			name: "deletion timestamp set on the pod in the update",
			updateEvent: event.UpdateEvent{
				ObjectOld: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						DeletionTimestamp: nil,
					},
				},
				ObjectNew: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						DeletionTimestamp: now,
					},
				},
			},
			want: true,
		},
		{
			name: "deletion timestamp not set on the pod in the update",
			updateEvent: event.UpdateEvent{
				ObjectOld: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						DeletionTimestamp: nil,
					},
				},
				ObjectNew: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						DeletionTimestamp: nil,
					},
				},
			},
			want: false,
		},
		{
			name: "deletion timestamp was already set on the pod before the update",
			updateEvent: event.UpdateEvent{
				ObjectOld: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						DeletionTimestamp: now,
					},
				},
				ObjectNew: &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						DeletionTimestamp: now,
					},
				},
			},
			want: false,
		},
		{
			name: "objects are not pods (type cast fails)",
			updateEvent: event.UpdateEvent{
				ObjectOld: &corev1.ConfigMap{},
				ObjectNew: &corev1.ConfigMap{},
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(t, tt.want, isMarkedForDeletion(tt.updateEvent), "isMarkedForDeletionChanged(%v)", tt.updateEvent)
		})
	}
}

// TestPodGangMapPredicate verifies the PodGangMap watch predicate. It must fire on Create so a
// reconstructed PodGangMap that already carries a multi-anchor distribution is processed, and on an
// Update that moves a standalone PodClique between entries or changes its count. It must not fire
// when only PodCliqueScalingGroup replica indices change, which the PodClique controller does not
// consume.
func TestPodGangMapPredicate(t *testing.T) {
	const ns, pcsName, hash = "default", "pcs", "gen"
	pred, ok := podGangMapPredicate().(predicate.Funcs)
	require.True(t, ok, "predicate must be predicate.Funcs")

	pgmWith := func(entries ...grovecorev1beta1.PodGangEntry) *grovecorev1beta1.PodGangMap {
		return testutils.NewPodGangMapBuilder(pcsName, ns, "pcs-uid", 0).WithEntries(entries...).Build()
	}
	anchor := func(epoch string, podCliques map[string]int32) grovecorev1beta1.PodGangEntry {
		return testutils.NewPodGangEntryBuilder(hash, epoch).
			WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
			WithPodCliques(podCliques).
			Build()
	}

	tests := []struct {
		name     string
		isCreate bool
		old      *grovecorev1beta1.PodGangMap
		new      *grovecorev1beta1.PodGangMap
		want     bool
	}{
		{
			name:     "create always fires",
			isCreate: true,
			new:      pgmWith(anchor("100", map[string]int32{"frontend": 6})),
			want:     true,
		},
		{
			name: "same-total redistribution across anchors fires",
			old:  pgmWith(anchor("100", map[string]int32{"frontend": 6})),
			new: pgmWith(
				anchor("100", map[string]int32{"frontend": 3}),
				anchor("200", map[string]int32{"frontend": 3}),
			),
			want: true,
		},
		{
			name: "count change on the same anchor fires",
			old:  pgmWith(anchor("100", map[string]int32{"frontend": 6})),
			new:  pgmWith(anchor("100", map[string]int32{"frontend": 5})),
			want: true,
		},
		{
			name: "a standalone PodClique moving entirely to a new epoch fires",
			old:  pgmWith(anchor("100", map[string]int32{"frontend": 3})),
			new:  pgmWith(anchor("200", map[string]int32{"frontend": 3})),
			want: true,
		},
		{
			name: "unchanged distribution does not fire",
			old:  pgmWith(anchor("100", map[string]int32{"frontend": 6})),
			new:  pgmWith(anchor("100", map[string]int32{"frontend": 6})),
			want: false,
		},
		{
			name: "only PodCliqueScalingGroup indices change does not fire",
			old: pgmWith(testutils.NewPodGangEntryBuilder(hash, "100").
				WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
				WithPodCliques(map[string]int32{"frontend": 6}).
				WithPCSGReplicaIndices(map[string][]int32{"sga": {0, 1, 2}}).Build()),
			new: pgmWith(testutils.NewPodGangEntryBuilder(hash, "100").
				WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
				WithPodCliques(map[string]int32{"frontend": 6}).
				WithPCSGReplicaIndices(map[string][]int32{"sga": {0, 1}}).Build()),
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got bool
			if tt.isCreate {
				got = pred.CreateFunc(event.CreateEvent{Object: tt.new})
			} else {
				got = pred.UpdateFunc(event.UpdateEvent{ObjectOld: tt.old, ObjectNew: tt.new})
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestMapPodGangMapToPCLQs verifies that the PodGangMap mapper enqueues one reconcile request per
// standalone PodClique named across the entries, using the PodCliqueSet name from the part-of label
// and the replica index from the spec.
func TestMapPodGangMapToPCLQs(t *testing.T) {
	const ns, pcsName, hash = "default", "pcs", "gen"
	mapFn := mapPodGangMapToPCLQs()

	pgm := testutils.NewPodGangMapBuilder(pcsName, ns, "pcs-uid", 0).WithEntries(
		testutils.NewPodGangEntryBuilder(hash, "100").
			WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
			WithPodCliques(map[string]int32{"frontend": 3, "backend": 2}).Build(),
		testutils.NewPodGangEntryBuilder(hash, "200").
			WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
			WithPodCliques(map[string]int32{"frontend": 3}).Build(),
	).Build()

	actual := mapFn(t.Context(), pgm)

	expected := []reconcile.Request{
		{NamespacedName: types.NamespacedName{Namespace: ns, Name: "pcs-0-frontend"}},
		{NamespacedName: types.NamespacedName{Namespace: ns, Name: "pcs-0-backend"}},
	}
	assert.ElementsMatch(t, expected, actual)
}

// TestMapPodGangToPCLQs verifies that a PodGang maps to the PodCliques named by its PodGroups, including
// a PodClique whose name is long enough that the API server truncates the GenerateName prefix of its Pods.
func TestMapPodGangToPCLQs(t *testing.T) {
	const ns = "default"
	// A standalone PodClique whose PodCliqueSet and clique names use the full 54-character budget allowed
	// by the webhook, in PodCliqueSet replica 10. Its name is 58 characters long.
	longPCLQName := apicommon.GeneratePodCliqueName(
		apicommon.ResourceNameReplica{Name: strings.Repeat("p", 47), Replica: 10}, "prefill")
	require.Len(t, longPCLQName, 58)

	tests := []struct {
		name      string
		podGroups []groveschedulerv1alpha1.PodGroup
		expected  []reconcile.Request
	}{
		{
			name: "short PodClique names",
			podGroups: []groveschedulerv1alpha1.PodGroup{
				newPodGroup("pcs-0-frontend", generatedPodName("pcs-0-frontend-")),
				newPodGroup("pcs-0-backend", generatedPodName("pcs-0-backend-"), generatedPodName("pcs-0-backend-")),
			},
			expected: []reconcile.Request{
				{NamespacedName: types.NamespacedName{Namespace: ns, Name: "pcs-0-frontend"}},
				{NamespacedName: types.NamespacedName{Namespace: ns, Name: "pcs-0-backend"}},
			},
		},
		{
			name: "PodClique name whose Pod GenerateName prefix is truncated by the API server",
			podGroups: []groveschedulerv1alpha1.PodGroup{
				newPodGroup(longPCLQName, generatedPodName(longPCLQName+"-")),
			},
			expected: []reconcile.Request{
				{NamespacedName: types.NamespacedName{Namespace: ns, Name: longPCLQName}},
			},
		},
		{
			name: "PodGroup without Pod references",
			podGroups: []groveschedulerv1alpha1.PodGroup{
				newPodGroup("pcs-0-frontend", generatedPodName("pcs-0-frontend-")),
				newPodGroup("pcs-0-backend"),
			},
			expected: []reconcile.Request{
				{NamespacedName: types.NamespacedName{Namespace: ns, Name: "pcs-0-frontend"}},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			podGang := &groveschedulerv1alpha1.PodGang{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "pcs-0-1700000000"},
				Spec:       groveschedulerv1alpha1.PodGangSpec{PodGroups: tc.podGroups},
			}
			assert.ElementsMatch(t, tc.expected, mapPodGangToPCLQs()(t.Context(), podGang))
		})
	}
}

func newPodGroup(name string, podNames ...string) groveschedulerv1alpha1.PodGroup {
	podGroup := groveschedulerv1alpha1.PodGroup{Name: name}
	for _, podName := range podNames {
		podGroup.PodReferences = append(podGroup.PodReferences, groveschedulerv1alpha1.NamespacedName{Namespace: "default", Name: podName})
	}
	return podGroup
}

// generatedPodName returns the name the API server gives a Pod created with the given GenerateName. Like
// the API server's name generator, it keeps at most 58 characters of the prefix and appends a 5-character
// random suffix, so the generated name stays within 63 characters.
func generatedPodName(generateName string) string {
	const maxGeneratedNameLength = 63 - 5
	if len(generateName) > maxGeneratedNameLength {
		generateName = generateName[:maxGeneratedNameLength]
	}
	return generateName + utilrand.String(5)
}
