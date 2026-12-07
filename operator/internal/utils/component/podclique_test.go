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

package component

import (
	"slices"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestIsStandalonePCLQ(t *testing.T) {
	pcsOwnerRef := metav1.OwnerReference{
		APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
		Kind:       constants.KindPodCliqueSet,
		Controller: ptr.To(true),
	}
	tests := []struct {
		name            string
		ownerReferences []metav1.OwnerReference
		want            bool
	}{
		{name: "PodCliqueSet controller owner", ownerReferences: []metav1.OwnerReference{pcsOwnerRef}, want: true},
		{name: "PodCliqueScalingGroup controller owner", ownerReferences: []metav1.OwnerReference{{APIVersion: grovecorev1beta1.SchemeGroupVersion.String(), Kind: constants.KindPodCliqueScalingGroup, Controller: ptr.To(true)}}},
		{name: "missing owner"},
		{name: "non-controller PodCliqueSet owner", ownerReferences: []metav1.OwnerReference{{APIVersion: grovecorev1beta1.SchemeGroupVersion.String(), Kind: constants.KindPodCliqueSet}}},
		{name: "wrong API version", ownerReferences: []metav1.OwnerReference{{APIVersion: "other.io/v1", Kind: constants.KindPodCliqueSet, Controller: ptr.To(true)}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pclq := &grovecorev1beta1.PodClique{ObjectMeta: metav1.ObjectMeta{OwnerReferences: test.ownerReferences}}
			assert.Equal(t, test.want, IsStandalonePCLQ(pclq))
		})
	}
}

// TestGetPCLQsByOwner tests the GetPCLQsByOwner function
func TestGetPCLQsByOwner(t *testing.T) {
	ownerObjectMeta := metav1.ObjectMeta{Name: "test-pcsg", Namespace: "test-ns", UID: "current-pcsg-uid"}
	controllerRef := metav1.OwnerReference{
		APIVersion: grovecorev1beta1.SchemeGroupVersion.String(),
		Kind:       constants.KindPodCliqueScalingGroup,
		Name:       ownerObjectMeta.Name,
		UID:        ownerObjectMeta.UID,
		Controller: ptr.To(true),
	}
	previousControllerRef := controllerRef
	previousControllerRef.UID = "previous-pcsg-uid"
	nonControllerRef := controllerRef
	nonControllerRef.Controller = ptr.To(false)
	unrelatedOwnerRef := nonControllerRef
	unrelatedOwnerRef.Name = "other-owner"
	unrelatedOwnerRef.UID = "other-owner-uid"
	unspecifiedControllerRef := controllerRef
	unspecifiedControllerRef.Controller = nil
	missingUIDRef := controllerRef
	missingUIDRef.UID = ""
	pcsControllerRef := controllerRef
	pcsControllerRef.Kind = constants.KindPodCliqueSet

	tests := []struct {
		name            string
		ownerReferences []metav1.OwnerReference
		terminating     bool
		wantNames       []string
	}{
		{name: "includes children controlled by the current UID", ownerReferences: []metav1.OwnerReference{controllerRef}, wantNames: []string{"member"}},
		{name: "excludes children controlled by a previous same-name owner", ownerReferences: []metav1.OwnerReference{previousControllerRef}},
		{name: "excludes children without owner references"},
		{name: "excludes non-controller references to the current UID", ownerReferences: []metav1.OwnerReference{nonControllerRef}},
		{name: "excludes references without the controller flag", ownerReferences: []metav1.OwnerReference{unspecifiedControllerRef}},
		{name: "excludes controller references without a UID", ownerReferences: []metav1.OwnerReference{missingUIDRef}},
		{name: "finds the controller after a non-controller reference", ownerReferences: []metav1.OwnerReference{unrelatedOwnerRef, controllerRef}, wantNames: []string{"member"}},
		{name: "does not substitute a matching non-controller for a different controller", ownerReferences: []metav1.OwnerReference{nonControllerRef, previousControllerRef}},
		{name: "includes terminating children of the current owner", ownerReferences: []metav1.OwnerReference{controllerRef}, terminating: true, wantNames: []string{"member"}},
		{name: "excludes terminating children of a previous owner", ownerReferences: []metav1.OwnerReference{previousControllerRef}, terminating: true},
		{name: "supports PodCliqueSet controller ownership", ownerReferences: []metav1.OwnerReference{pcsControllerRef}, wantNames: []string{"member"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			builder := testutils.NewPCSGPodCliqueBuilder("member", ownerObjectMeta.Namespace, "test-pcs", ownerObjectMeta.Name, 0, 0).
				WithOptions(func(pclq *grovecorev1beta1.PodClique) {
					pclq.OwnerReferences = slices.Clone(tc.ownerReferences)
				})
			if tc.terminating {
				builder.WithOptions(testutils.WithPCLQTerminating())
			}
			cl := testutils.SetupFakeClient(builder.Build())
			selectorLabels := map[string]string{apicommon.LabelPodCliqueScalingGroup: ownerObjectMeta.Name}

			pclqs, err := GetPCLQsByOwner(t.Context(), cl, ownerObjectMeta, selectorLabels)

			require.NoError(t, err)
			var names []string
			for _, pclq := range pclqs {
				names = append(names, pclq.Name)
			}
			assert.ElementsMatch(t, tc.wantNames, names)
		})
	}
}

func TestGetPCLQsByOwnerExcludesPreviousOwnerUID(t *testing.T) {
	ownerObjectMeta := metav1.ObjectMeta{Name: "test-pcsg", Namespace: "test-ns", UID: "current-pcsg-uid"}
	oldMember := testutils.NewPCSGPodCliqueBuilder("old-member", "test-ns", "test-pcs", "test-pcsg", 0, 0).
		WithOwnerReference(constants.KindPodCliqueScalingGroup, ownerObjectMeta.Name, "previous-pcsg-uid").Build()
	currentMember := testutils.NewPCSGPodCliqueBuilder("current-member", "test-ns", "test-pcs", "test-pcsg", 0, 1).
		WithOwnerReference(constants.KindPodCliqueScalingGroup, ownerObjectMeta.Name, ownerObjectMeta.UID).Build()
	cl := testutils.SetupFakeClient(oldMember, currentMember)
	selectorLabels := map[string]string{apicommon.LabelPodCliqueScalingGroup: ownerObjectMeta.Name}

	pclqs, err := GetPCLQsByOwner(t.Context(), cl, ownerObjectMeta, selectorLabels)

	require.NoError(t, err)
	require.Len(t, pclqs, 1)
	assert.Equal(t, currentMember.Name, pclqs[0].Name)
	var unchangedOldMember grovecorev1beta1.PodClique
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(oldMember), &unchangedOldMember))
	assert.Equal(t, oldMember.OwnerReferences, unchangedOldMember.OwnerReferences, "lookup must not adopt the excluded member")
}

func TestGetPCLQsByOwnerFiltersNamespaceAndLabels(t *testing.T) {
	ownerObjectMeta := metav1.ObjectMeta{Name: "test-pcsg", Namespace: "test-ns", UID: "current-pcsg-uid"}
	members := []client.Object{
		testutils.NewPCSGPodCliqueBuilder("matching", "test-ns", "test-pcs", "test-pcsg", 0, 0).
			WithOwnerReference(constants.KindPodCliqueScalingGroup, ownerObjectMeta.Name, ownerObjectMeta.UID).Build(),
		testutils.NewPCSGPodCliqueBuilder("other-namespace", "other-ns", "test-pcs", "test-pcsg", 0, 0).
			WithOwnerReference(constants.KindPodCliqueScalingGroup, ownerObjectMeta.Name, ownerObjectMeta.UID).Build(),
		testutils.NewPCSGPodCliqueBuilder("other-labels", "test-ns", "other-pcs", "test-pcsg", 0, 1).
			WithOwnerReference(constants.KindPodCliqueScalingGroup, ownerObjectMeta.Name, ownerObjectMeta.UID).Build(),
		testutils.NewPCSGPodCliqueBuilder("other-owner", "test-ns", "test-pcs", "test-pcsg", 0, 2).
			WithOwnerReference(constants.KindPodCliqueScalingGroup, ownerObjectMeta.Name, "previous-pcsg-uid").Build(),
	}
	tests := []struct {
		name           string
		objects        []client.Object
		selectorLabels map[string]string
		wantNames      []string
	}{
		{
			name:           "requires namespace labels and controller UID to match",
			objects:        members,
			selectorLabels: map[string]string{apicommon.LabelPartOfKey: "test-pcs", apicommon.LabelPodCliqueScalingGroup: ownerObjectMeta.Name},
			wantNames:      []string{"matching"},
		},
		{name: "nil selector still enforces namespace and controller UID", objects: members, wantNames: []string{"matching", "other-labels"}},
		{name: "empty selector still enforces namespace and controller UID", objects: members, selectorLabels: map[string]string{}, wantNames: []string{"matching", "other-labels"}},
		{name: "returns no children when labels do not match", objects: members, selectorLabels: map[string]string{apicommon.LabelPartOfKey: "absent"}},
		{name: "returns no children when none exist"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cl := testutils.SetupFakeClient(tc.objects...)

			pclqs, err := GetPCLQsByOwner(t.Context(), cl, ownerObjectMeta, tc.selectorLabels)

			require.NoError(t, err)
			var names []string
			for _, pclq := range pclqs {
				names = append(names, pclq.Name)
			}
			assert.ElementsMatch(t, tc.wantNames, names)
		})
	}
}

func TestGetPCLQsByOwnerPropagatesListError(t *testing.T) {
	ownerObjectMeta := metav1.ObjectMeta{Name: "test-pcsg", Namespace: "test-ns", UID: "current-pcsg-uid"}
	selectorLabels := map[string]string{apicommon.LabelPodCliqueScalingGroup: ownerObjectMeta.Name}
	listErr := apierrors.NewServiceUnavailable("podclique list unavailable")
	cl := testutils.NewTestClientBuilder().RecordErrorForObjectsMatchingLabels(
		testutils.ClientMethodList,
		client.ObjectKey{Namespace: ownerObjectMeta.Namespace},
		grovecorev1beta1.SchemeGroupVersion.WithKind(constants.KindPodClique+"List"),
		selectorLabels,
		listErr,
	).Build()

	pclqs, err := GetPCLQsByOwner(t.Context(), cl, ownerObjectMeta, selectorLabels)

	require.ErrorIs(t, err, listErr)
	assert.Nil(t, pclqs)
}

// TestGroupPCLQsByPodGangName tests the GroupPCLQsByPodGangName function
func TestGroupPCLQsByPodGangName(t *testing.T) {
	tests := []struct {
		// Test case description
		name string
		// pclqs is the list of PodCliques to group
		pclqs []grovecorev1beta1.PodClique
		// expected is the expected grouping
		expected map[string][]grovecorev1beta1.PodClique
	}{
		{
			// Tests grouping PodCliques by PodGang name
			name: "groups_by_podgang_name",
			pclqs: []grovecorev1beta1.PodClique{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pclq-1",
						Labels: map[string]string{
							apicommon.LabelPodGang: "podgang-1",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pclq-2",
						Labels: map[string]string{
							apicommon.LabelPodGang: "podgang-1",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "pclq-3",
						Labels: map[string]string{
							apicommon.LabelPodGang: "podgang-2",
						},
					},
				},
			},
			expected: map[string][]grovecorev1beta1.PodClique{
				"podgang-1": {
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "pclq-1",
							Labels: map[string]string{
								apicommon.LabelPodGang: "podgang-1",
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "pclq-2",
							Labels: map[string]string{
								apicommon.LabelPodGang: "podgang-1",
							},
						},
					},
				},
				"podgang-2": {
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "pclq-3",
							Labels: map[string]string{
								apicommon.LabelPodGang: "podgang-2",
							},
						},
					},
				},
			},
		},
		{
			// Tests with empty list
			name:     "empty_list",
			pclqs:    []grovecorev1beta1.PodClique{},
			expected: map[string][]grovecorev1beta1.PodClique{},
		},
		{
			// Tests with PodCliques missing PodGang label
			name: "missing_podgang_label",
			pclqs: []grovecorev1beta1.PodClique{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:   "pclq-1",
						Labels: map[string]string{},
					},
				},
			},
			expected: map[string][]grovecorev1beta1.PodClique{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := GroupPCLQsByPodGangName(tc.pclqs)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestIsPCLQRollingUpdateInProgress tests the IsPCLQRollingUpdateInProgress function
func TestIsPCLQRollingUpdateInProgress(t *testing.T) {
	tests := []struct {
		// Test case description
		name string
		// pclq is the PodClique to check
		pclq *grovecorev1beta1.PodClique
		// expected is the expected result
		expected bool
	}{
		{
			// Tests when no rolling update progress exists
			name: "no_rolling_update_progress",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: nil,
				},
			},
			expected: false,
		},
		{
			// Tests when rolling update is in progress
			name: "update_in_progress",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						UpdateStartedAt: metav1.Now(),
					},
				},
			},
			expected: true,
		},
		{
			// Tests when rolling update is completed
			name: "update_completed",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						UpdateStartedAt: metav1.Now(),
						UpdateEndedAt:   &metav1.Time{Time: metav1.Now().Time},
					},
				},
			},
			expected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := IsPCLQRollingUpdateInProgress(tc.pclq)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestIsLastPCLQUpdateCompleted tests the IsLastPCLQUpdateCompleted function
func TestIsLastPCLQUpdateCompleted(t *testing.T) {
	tests := []struct {
		// Test case description
		name string
		// pclq is the PodClique to check
		pclq *grovecorev1beta1.PodClique
		// expected is the expected result
		expected bool
	}{
		{
			// Tests when no rolling update progress exists
			name: "no_rolling_update_progress",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: nil,
				},
			},
			expected: false,
		},
		{
			// Tests when rolling update is in progress
			name: "update_in_progress",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						UpdateStartedAt: metav1.Now(),
					},
				},
			},
			expected: false,
		},
		{
			// Tests when rolling update is completed
			name: "update_completed",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{
					UpdateProgress: &grovecorev1beta1.PodCliqueUpdateProgress{
						UpdateStartedAt: metav1.Now(),
						UpdateEndedAt:   &metav1.Time{Time: metav1.Now().Time},
					},
				},
			},
			expected: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := IsLastPCLQUpdateCompleted(tc.pclq)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// TestIsPCLQUpdateCompleteRejectsActiveUpdate models a PCS rollback during a partially completed
// PCLQ update:
//
//  1. The PCLQ previously completed generation-1.
//  2. The PCS changed to generation-2, and the PCLQ started updating to it.
//  3. Before the PCLQ completed generation-2, the PCS changed back to generation-1.
//
// The PCLQ still reports generation-1 as its last completed generation, but its active progress for
// generation-2 means some Pods may already belong to generation-2. The PCLQ must therefore remain
// incomplete until the generation-2 progress is reset and every Pod converges to generation-1.
func TestIsPCLQUpdateCompleteRejectsActiveUpdate(t *testing.T) {
	pcs := testutils.NewPodCliqueSetBuilder("test-pcs", "default", "uid").
		WithPodCliqueParameters("worker", 1, nil).
		Build()
	pcs.Status.CurrentGenerationHash = new("generation-1")

	pclq := testutils.NewPodCliqueBuilder("test-pcs", "uid", "worker", "default", 0).
		WithReplicas(1).
		WithMinAvailable(1).
		Build()
	expectedTemplateHash, err := GetExpectedPCLQPodTemplateHash(pcs, pclq.ObjectMeta)
	require.NoError(t, err)
	pclq.Labels[apicommon.LabelPodTemplateHash] = expectedTemplateHash
	pclq.Status.CurrentPodTemplateHash = new(expectedTemplateHash)
	// The PCLQ last fully completed generation-1.
	pclq.Status.CurrentPodCliqueSetGenerationHash = new("generation-1")
	pclq.Status.UpdatedReplicas = 1
	pclq.Status.ReadyReplicas = 1
	// A later generation-2 update started but did not complete before the PCS was changed back to
	// generation-1.
	pclq.Status.UpdateProgress = &grovecorev1beta1.PodCliqueUpdateProgress{
		PodCliqueSetGenerationHash: "generation-2",
		PodTemplateHash:            "template-2",
	}

	t.Run("active later update keeps rolled-back generation incomplete", func(t *testing.T) {
		assert.False(t, IsPCLQUpdateComplete(pcs, pclq))
	})

	t.Run("ended update permits otherwise converged generation", func(t *testing.T) {
		pclq.Status.UpdateProgress.UpdateEndedAt = new(metav1.Now())
		assert.True(t, IsPCLQUpdateComplete(pcs, pclq))
	})
}

// TestWasPCLQEverScheduled verifies the signal used to gate gang-termination reads the durable
// Status.LastScheduled marker: set means the PodClique was scheduled at least once, nil means never.
func TestWasPCLQEverScheduled(t *testing.T) {
	scheduledAt := metav1.Now()
	tests := []struct {
		name string
		pclq *grovecorev1beta1.PodClique
		want bool
	}{
		{
			name: "LastScheduled nil (never scheduled)",
			pclq: &grovecorev1beta1.PodClique{},
			want: false,
		},
		{
			name: "LastScheduled set (scheduled at least once)",
			pclq: &grovecorev1beta1.PodClique{
				Status: grovecorev1beta1.PodCliqueStatus{LastScheduled: &scheduledAt},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actual := WasPCLQEverScheduled(tc.pclq)
			assert.Equal(t, tc.want, actual)
		})
	}
}

// TestWasPCSGEverHealthy covers the PCSG analog: MinAvailableBreached=False at some point
// since creation means the PCSG was ever in a healthy state.
func TestWasPCSGEverHealthy(t *testing.T) {
	created := metav1.Now()
	wellAfterCreate := metav1.NewTime(created.Add(InitialScheduleGrace + time.Second))
	withinGraceOfCreate := metav1.NewTime(created.Add(time.Millisecond * 100))

	tests := []struct {
		name string
		pcsg *grovecorev1beta1.PodCliqueScalingGroup
		want bool
	}{
		{
			name: "no MinAvailableBreached condition (fresh) — never healthy",
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created}},
			want: false,
		},
		{
			name: "MinAvailableBreached=True set near creation — never healthy",
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created},
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{Conditions: []metav1.Condition{{
					Type:               constants.ConditionTypeMinAvailableBreached,
					Status:             metav1.ConditionTrue,
					LastTransitionTime: withinGraceOfCreate,
				}}},
			},
			want: false,
		},
		{
			name: "MinAvailableBreached=False now — currently healthy",
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created},
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{Conditions: []metav1.Condition{{
					Type:               constants.ConditionTypeMinAvailableBreached,
					Status:             metav1.ConditionFalse,
					LastTransitionTime: wellAfterCreate,
				}}},
			},
			want: true,
		},
		{
			name: "MinAvailableBreached=True but flipped well after create — was healthy, regressed",
			pcsg: &grovecorev1beta1.PodCliqueScalingGroup{
				ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created},
				Status: grovecorev1beta1.PodCliqueScalingGroupStatus{Conditions: []metav1.Condition{{
					Type:               constants.ConditionTypeMinAvailableBreached,
					Status:             metav1.ConditionTrue,
					LastTransitionTime: wellAfterCreate,
				}}},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, WasPCSGEverHealthy(tc.pcsg))
		})
	}
}

// TestGetMinAvailableBreachedPCLQInfoFiltersNeverScheduled pins the action-gate: PCLQs that
// have MinAvailableBreached=True but were never PodCliqueScheduled=True are excluded from the
// candidate list — gang-termination must not fire on them.
func TestGetMinAvailableBreachedPCLQInfoFiltersNeverScheduled(t *testing.T) {
	scheduledAt := metav1.Now()
	pclqBreachedNeverScheduled := grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{Name: "never-scheduled"},
		Status: grovecorev1beta1.PodCliqueStatus{
			Conditions: []metav1.Condition{{
				Type:   constants.ConditionTypeMinAvailableBreached,
				Status: metav1.ConditionTrue,
			}},
		},
	}
	pclqBreachedAfterScheduled := grovecorev1beta1.PodClique{
		ObjectMeta: metav1.ObjectMeta{Name: "scheduled-once"},
		Status: grovecorev1beta1.PodCliqueStatus{
			LastScheduled: &scheduledAt,
			Conditions: []metav1.Condition{{
				Type:   constants.ConditionTypeMinAvailableBreached,
				Status: metav1.ConditionTrue,
			}},
		},
	}

	pclqs := []grovecorev1beta1.PodClique{pclqBreachedNeverScheduled, pclqBreachedAfterScheduled}
	actual, _ := GetMinAvailableBreachedPCLQInfo(pclqs, time.Hour, time.Now())
	assert.Equal(t, []string{"scheduled-once"}, actual, "never-scheduled PodClique must be filtered out")
}

func TestGroupPCLQsByPCSReplicaIndex(t *testing.T) {
	const (
		pcsName   = "pcs"
		namespace = "default"
		pcsUID    = types.UID("uid")
	)
	tests := []struct {
		name          string
		pclqs         []grovecorev1beta1.PodClique
		expectErr     bool
		expectedIndex map[int]int // replica index -> number of PodCliques in that group
	}{
		{
			name: "groups PodCliques by replica index",
			pclqs: []grovecorev1beta1.PodClique{
				*testutils.NewPodCliqueBuilder(pcsName, pcsUID, "clq-a", namespace, 0).Build(),
				*testutils.NewPodCliqueBuilder(pcsName, pcsUID, "clq-b", namespace, 0).Build(),
				*testutils.NewPodCliqueBuilder(pcsName, pcsUID, "clq-a", namespace, 1).Build(),
			},
			expectedIndex: map[int]int{0: 2, 1: 1},
		},
		{
			name: "non-integer replica-index label is an error",
			pclqs: []grovecorev1beta1.PodClique{
				*testutils.NewPodCliqueBuilder(pcsName, pcsUID, "clq-a", namespace, 0).
					WithLabels(map[string]string{apicommon.LabelPodCliqueSetReplicaIndex: "abc"}).Build(),
			},
			expectErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := GroupPCLQsByPCSReplicaIndex(tt.pclqs)
			if tt.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, actual, len(tt.expectedIndex))
			for idx, count := range tt.expectedIndex {
				assert.Len(t, actual[idx], count)
			}
		})
	}
}

// TestGetPodCliqueNameFromPodCliqueFQN tests extracting unqualified PodClique names from fully qualified names.
// It covers both PodCliqueScalingGroup and PodCliqueSet scenarios, as well as error cases with missing labels.
func TestGetPodCliqueNameFromPodCliqueFQN(t *testing.T) {
	testCases := []struct {
		name           string
		pclqObjectMeta metav1.ObjectMeta
		expectedName   string
		expectedErr    bool
	}{
		{
			name: "pcsg-valid-labels",
			pclqObjectMeta: metav1.ObjectMeta{
				Name:      "my-pcsg-1-worker",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelPodCliqueScalingGroup:             "my-pcsg",
					apicommon.LabelPodCliqueScalingGroupReplicaIndex: "1",
				},
			},
			expectedName: "worker",
			expectedErr:  false,
		},
		{
			name: "pcsg-missing-replica-index",
			pclqObjectMeta: metav1.ObjectMeta{
				Name:      "my-pcsg-1-worker",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelPodCliqueScalingGroup: "my-pcsg",
				},
			},
			expectedErr: true,
		},
		{
			name: "pcs-valid-labels",
			pclqObjectMeta: metav1.ObjectMeta{
				Name:      "my-pcs-2-prefill",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelPartOfKey:                "my-pcs",
					apicommon.LabelPodCliqueSetReplicaIndex: "2",
				},
			},
			expectedName: "prefill",
			expectedErr:  false,
		},
		{
			name: "pcs-missing-part-of-label",
			pclqObjectMeta: metav1.ObjectMeta{
				Name:      "my-pcs-2-prefill",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelPodCliqueSetReplicaIndex: "2",
				},
			},
			expectedErr: true,
		},
		{
			name: "pcs-missing-replica-index",
			pclqObjectMeta: metav1.ObjectMeta{
				Name:      "my-pcs-2-prefill",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelPartOfKey: "my-pcs",
				},
			},
			expectedErr: true,
		},
		{
			name: "pcs-name-with-hyphens",
			pclqObjectMeta: metav1.ObjectMeta{
				Name:      "inference-pipeline-0-prefill-worker",
				Namespace: "default",
				Labels: map[string]string{
					apicommon.LabelPartOfKey:                "inference-pipeline",
					apicommon.LabelPodCliqueSetReplicaIndex: "0",
				},
			},
			expectedName: "prefill-worker",
			expectedErr:  false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			name, err := GetPodCliqueNameFromPodCliqueFQN(tc.pclqObjectMeta)
			if tc.expectedErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedName, name)
			}
		})
	}
}
