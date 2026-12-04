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
	"slices"
	"strconv"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apicommonconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	"github.com/go-logr/logr"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSetInitializedCondition(t *testing.T) {
	pg := &groveschedulerv1alpha1.PodGang{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-1", Namespace: "default", Generation: 1},
	}
	setPodGangCondition(pg, groveschedulerv1alpha1.PodGangConditionTypeInitialized, metav1.ConditionFalse, "PodsPending", "waiting")
	require.Len(t, pg.Status.Conditions, 1)
	assert.Equal(t, string(groveschedulerv1alpha1.PodGangConditionTypeInitialized), pg.Status.Conditions[0].Type)
	assert.Equal(t, metav1.ConditionFalse, pg.Status.Conditions[0].Status)
	assert.Equal(t, "PodsPending", pg.Status.Conditions[0].Reason)
	assert.Equal(t, "waiting", pg.Status.Conditions[0].Message)

	// Update existing condition to ready
	setPodGangCondition(pg, groveschedulerv1alpha1.PodGangConditionTypeInitialized, metav1.ConditionTrue, "Ready", "all ready")
	require.Len(t, pg.Status.Conditions, 1)
	assert.Equal(t, metav1.ConditionTrue, pg.Status.Conditions[0].Status)
	assert.Equal(t, "Ready", pg.Status.Conditions[0].Reason)
}

// TestBuildResource verifies that buildResource correctly populates PodGang labels and annotations.
// PCS owns the non-grove.io key namespace exclusively (additions and removals on the PCS propagate);
// grove.io/-prefixed keys are operator-managed and persist independent of PCS state. The operator
// also stamps a fixed set of managed labels (managed-by, part-of, component, replica-index,
// scheduler-name) plus any entry-derived extra labels (epoch, role, generation-hash).
func TestBuildResource(t *testing.T) {
	const (
		pcsName              = "test-pcs"
		namespace            = "default"
		defaultSchedulerName = "default-scheduler"
		generationHash       = "gen-hash-1"
	)
	// operatorLabels is the literal set of operator-managed labels buildResource stamps on every
	// PodGang for a replica-0 PodGang scheduled by the default scheduler. It is written out by hand
	// (not derived from buildLabels) so the test independently pins the expected label set.
	operatorLabels := func(schedulerName string, replicaIndex string) map[string]string {
		return map[string]string{
			apicommon.LabelManagedByKey:             apicommon.LabelManagedByValue,
			apicommon.LabelPartOfKey:                pcsName,
			apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodGang,
			apicommon.LabelPodCliqueSetReplicaIndex: replicaIndex,
			apicommon.LabelSchedulerName:            schedulerName,
		}
	}
	expectedDefaultLabels := operatorLabels(defaultSchedulerName, "0")

	tests := []struct {
		name                       string
		tasEnabled                 bool
		schedulerName              string
		pcsLabels                  map[string]string
		pcsAnnotations             map[string]string
		pcsTopologyConstraint      *grovecorev1beta1.TopologyConstraint
		pgiTopologyConstraint      *groveschedulerv1alpha1.TopologyConstraint
		pgiReplicaIndex            int
		pgiExtraLabels             map[string]string
		initialPodGangLabels       map[string]string
		initialPodGangAnnotations  map[string]string
		initialPodGangConstraint   *groveschedulerv1alpha1.TopologyConstraint
		expectedLabels             map[string]string
		expectedAnnotations        map[string]string
		expectedTopologyConstraint *groveschedulerv1alpha1.TopologyConstraint
	}{
		{
			name: "create path: mirrors PCS annotations onto empty podgang",
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
		},
		{
			name: "create path: mirrors multiple PCS annotations onto empty podgang",
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue":      "worker-queue",
				"nvidia.com/dynamo-discovery-backend": "kubernetes",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue":      "worker-queue",
				"nvidia.com/dynamo-discovery-backend": "kubernetes",
			},
		},
		{
			name: "create path: mirrors PCS labels onto empty podgang alongside operator labels",
			pcsLabels: map[string]string{
				"team":                   "platform",
				"app.kubernetes.io/name": "demo",
			},
			expectedLabels: lo.Assign(
				map[string]string{
					"team":                   "platform",
					"app.kubernetes.io/name": "demo",
				},
				expectedDefaultLabels,
			),
			expectedAnnotations: map[string]string{},
		},
		{
			name: "mirror path: drops stale non-grove.io annotation that PCS no longer carries",
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			initialPodGangAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
				"nvidia.com/stale-key":           "stale-value",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
		},
		{
			name:                 "mirror path: drops stale non-grove.io label that PCS no longer carries",
			pcsLabels:            map[string]string{"team": "platform"},
			initialPodGangLabels: map[string]string{"team": "platform", "stale.label/key": "stale-value"},
			expectedLabels: lo.Assign(
				map[string]string{"team": "platform"},
				expectedDefaultLabels,
			),
			expectedAnnotations: map[string]string{},
		},
		{
			name: "mirror path: preserves grove.io annotations on the podgang regardless of PCS",
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			initialPodGangAnnotations: map[string]string{
				"grove.io/operator-managed": "controller-set",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
				"grove.io/operator-managed":      "controller-set",
			},
		},
		{
			name: "mirror path: ignores grove.io entries set on the PCS (operator owns that namespace)",
			pcsLabels: map[string]string{
				"grove.io/should-not-mirror": "from-pcs",
			},
			pcsAnnotations: map[string]string{
				"grove.io/should-not-mirror":     "from-pcs",
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
		},
		{
			name:                "scheduler name label reflects the resolved scheduler backend",
			schedulerName:       "custom-scheduler",
			expectedLabels:      operatorLabels("custom-scheduler", "0"),
			expectedAnnotations: map[string]string{},
		},
		{
			name: "stale grove.io/scheduler-name label is overwritten by the resolved scheduler",
			initialPodGangLabels: map[string]string{
				apicommon.LabelSchedulerName: "stale-scheduler",
			},
			expectedLabels:      expectedDefaultLabels,
			expectedAnnotations: map[string]string{},
		},
		{
			name:            "replica index and entry-derived extra labels are stamped",
			pgiReplicaIndex: 2,
			pgiExtraLabels: map[string]string{
				apicommon.LabelEpoch:                      "1000",
				apicommon.LabelPodGangRole:                "Anchor",
				apicommon.LabelPodCliqueSetGenerationHash: generationHash,
			},
			expectedLabels: lo.Assign(
				operatorLabels(defaultSchedulerName, "2"),
				map[string]string{
					apicommon.LabelEpoch:                      "1000",
					apicommon.LabelPodGangRole:                "Anchor",
					apicommon.LabelPodCliqueSetGenerationHash: generationHash,
				},
			),
			expectedAnnotations: map[string]string{},
		},
		{
			// The PCS is at generationHash, but the entry belongs to an earlier generation. The PodGang
			// must carry the entry's generation hash, not the current PodCliqueSet generation hash.
			name:            "generation hash comes from the entry, not the current PodCliqueSet",
			pgiReplicaIndex: 0,
			pgiExtraLabels: map[string]string{
				apicommon.LabelEpoch:                      "1000",
				apicommon.LabelPodGangRole:                "Anchor",
				apicommon.LabelPodCliqueSetGenerationHash: "earlier-hash",
			},
			expectedLabels: lo.Assign(
				operatorLabels(defaultSchedulerName, "0"),
				map[string]string{
					apicommon.LabelEpoch:                      "1000",
					apicommon.LabelPodGangRole:                "Anchor",
					apicommon.LabelPodCliqueSetGenerationHash: "earlier-hash",
				},
			),
			expectedAnnotations: map[string]string{},
		},
		{
			name:       "tas disabled: strips controller-managed topology annotation even if pre-existing",
			tasEnabled: false,
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			initialPodGangAnnotations: map[string]string{
				apicommonconstants.AnnotationTopologyName: "stale-topology",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
		},
		{
			name:       "tas enabled with translated constraints: sets resolved topology annotation",
			tasEnabled: true,
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			pcsTopologyConstraint: &grovecorev1beta1.TopologyConstraint{
				TopologyName: "cluster-topology",
				Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: "rack"},
			},
			pgiTopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{},
			initialPodGangAnnotations: map[string]string{
				apicommonconstants.AnnotationTopologyName: "stale-topology",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue":          "worker-queue",
				apicommonconstants.AnnotationTopologyName: "cluster-topology",
			},
			expectedTopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{},
		},
		{
			name:       "tas enabled without translated constraints: clears stale topology annotation and constraint",
			tasEnabled: true,
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			pcsTopologyConstraint: &grovecorev1beta1.TopologyConstraint{
				TopologyName: "cluster-topology",
				Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: "rack"},
			},
			pgiTopologyConstraint: nil,
			initialPodGangAnnotations: map[string]string{
				apicommonconstants.AnnotationTopologyName: "stale-topology",
			},
			initialPodGangConstraint: &groveschedulerv1alpha1.TopologyConstraint{
				PackConstraint: &groveschedulerv1alpha1.TopologyPackConstraint{Required: ptr.To("topology.kubernetes.io/rack")},
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			expectedTopologyConstraint: nil,
		},
		{
			name:       "tas enabled with constraints but no resolvable topology name: clears topology annotation",
			tasEnabled: true,
			pcsAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			pcsTopologyConstraint: nil,
			pgiTopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{},
			initialPodGangAnnotations: map[string]string{
				apicommonconstants.AnnotationTopologyName: "stale-topology",
			},
			expectedLabels: expectedDefaultLabels,
			expectedAnnotations: map[string]string{
				"nvidia.com/kai-scheduler-queue": "worker-queue",
			},
			expectedTopologyConstraint: &groveschedulerv1alpha1.TopologyConstraint{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        pcsName,
					Namespace:   namespace,
					UID:         "test-uid-123",
					Labels:      test.pcsLabels,
					Annotations: test.pcsAnnotations,
				},
				Spec: grovecorev1beta1.PodCliqueSetSpec{
					Replicas: 1,
					Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
						PriorityClassName:  "default-priority",
						TopologyConstraint: test.pcsTopologyConstraint,
						Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
							{
								Name: "test-clique",
								Spec: grovecorev1beta1.PodCliqueSpec{
									Replicas: 2,
								},
							},
						},
					},
				},
				Status: grovecorev1beta1.PodCliqueSetStatus{
					CurrentGenerationHash: ptr.To(generationHash),
				},
			}

			scheme := runtime.NewScheme()
			require.NoError(t, grovecorev1beta1.AddToScheme(scheme))
			require.NoError(t, groveschedulerv1alpha1.AddToScheme(scheme))

			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(pcs).
				Build()

			schedulerName := defaultSchedulerName
			if test.schedulerName != "" {
				schedulerName = test.schedulerName
			}
			registry := &testutils.FakeSchedulerRegistry{
				Backends:       map[string]scheduler.Backend{schedulerName: testutils.NewFakeSchedulerBackend(schedulerName)},
				DefaultBackend: schedulerName,
			}

			r := &_resource{
				client:        fakeClient,
				scheme:        scheme,
				eventRecorder: record.NewFakeRecorder(10),
				tasConfig: configv1beta1.TopologyAwareSchedulingConfiguration{
					Enabled: test.tasEnabled,
				},
				schedRegistry: registry,
			}

			pg := &groveschedulerv1alpha1.PodGang{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:   namespace,
					Name:        "test-pcs-0",
					Labels:      test.initialPodGangLabels,
					Annotations: test.initialPodGangAnnotations,
				},
				Spec: groveschedulerv1alpha1.PodGangSpec{
					TopologyConstraint: test.initialPodGangConstraint,
				},
			}

			pgi := &podGangInfo{
				fqn:                "test-pcs-0",
				pcsReplicaIndex:    test.pgiReplicaIndex,
				extraLabels:        test.pgiExtraLabels,
				topologyConstraint: test.pgiTopologyConstraint,
				pclqs: []pclqInfo{
					{
						fqn:      "test-clique-0",
						replicas: 2,
					},
				},
			}

			require.NoError(t, r.buildResource(pcs, pgi, pg))

			assert.Equal(t, test.expectedLabels, pg.Labels)
			assert.Equal(t, test.expectedAnnotations, pg.Annotations)
			assert.Equal(t, test.expectedTopologyConstraint, pg.Spec.TopologyConstraint)
		})
	}
}

// TestMirrorPCSMetadataNeverReturnsNil pins the contract that mirrorPCSMetadata
// always returns a non-nil map, which buildResource relies on when it directly
// indexes pg.Labels / pg.Annotations after the mirror.
func TestMirrorPCSMetadataNeverReturnsNil(t *testing.T) {
	assert.NotNil(t, mirrorPCSMetadata(nil, nil, nil))
}

func TestReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").Build()

	testCases := []struct {
		name                                        string
		podGangs                                    []client.Object
		wantPCSReplicaIndicesWithRemainingResources []int
		wantErrorCode                               grovecorev1beta1.ErrorCode
	}{
		{
			name: "no PodGangs",
		},
		{
			name: "returns sorted requested indices without duplicates",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 4, "100"),
				podGangForPCSReplica(pcs, 1, "100"),
				podGangForPCSReplica(pcs, 1, "200"),
				podGangForPCSReplica(pcs, 3, "100"),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1, 4},
		},
		{
			name: "PodGang without epoch label remains present",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						delete(pg.Labels, apicommon.LabelEpoch)
					}),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name: "terminating PodGang remains present",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						pg.DeletionTimestamp = new(metav1.NewTime(time.Unix(1, 0)))
						pg.Finalizers = []string{"test.grove.io/hold"}
					}),
			},
			wantPCSReplicaIndicesWithRemainingResources: []int{1},
		},
		{
			name: "missing replica label prevents confirmation",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						delete(pg.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "unlabeled legacy PodGang prevents confirmation",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						delete(pg.Labels, apicommon.LabelEpoch)
						delete(pg.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "malformed replica label prevents confirmation",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						pg.Labels[apicommon.LabelPodCliqueSetReplicaIndex] = "invalid"
					}),
			},
			wantErrorCode: errCodeGetPCSReplicaIndex,
		},
		{
			name: "excludes previous PCS owner before validating labels",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						pg.OwnerReferences[0].UID = "previous-pcs-uid"
						delete(pg.Labels, apicommon.LabelPodCliqueSetReplicaIndex)
					}),
			},
		},
		{
			name: "excludes non-controller owner reference",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						pg.OwnerReferences[0].Controller = new(false)
					}),
			},
		},
		{
			name: "excludes missing owner reference",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						pg.OwnerReferences = nil
					}),
			},
		},
		{
			name: "excludes another namespace",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						pg.Namespace = "other-namespace"
					}),
			},
		},
		{
			name: "excludes another component",
			podGangs: []client.Object{
				podGangForPCSReplica(pcs, 1, "100",
					func(pg *groveschedulerv1alpha1.PodGang) {
						pg.Labels[apicommon.LabelComponentKey] = apicommon.LabelComponentNamePodGangMap
					}),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cl := testutils.NewTestClientBuilder().WithObjects(tc.podGangs...).Build()
			operator := New(
				cl, cl.Scheme(), record.NewFakeRecorder(10),
				configv1beta1.TopologyAwareSchedulingConfiguration{},
				defaultFakeSchedulerRegistry,
			)
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsObjectMeta := *pcs.ObjectMeta.DeepCopy()
			originalPCSObjectMeta := pcsObjectMeta.DeepCopy()
			pcsReplicaIndices := []int{4, 0, 1, 4}
			originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

			podGangsBeforeObservation := &groveschedulerv1alpha1.PodGangList{}
			require.NoError(t, cl.List(t.Context(), podGangsBeforeObservation))

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcsObjectMeta, pcsReplicaIndices,
			)

			podGangsAfterObservation := &groveschedulerv1alpha1.PodGangList{}
			require.NoError(t, cl.List(t.Context(), podGangsAfterObservation))
			assert.Equal(t, podGangsBeforeObservation, podGangsAfterObservation)
			assert.Equal(t, *originalPCSObjectMeta, pcsObjectMeta)
			assert.Equal(t, originalPCSReplicaIndices, pcsReplicaIndices)

			if tc.wantErrorCode != "" {
				var observationError *groveerr.GroveError
				require.ErrorAs(t, err, &observationError)
				assert.Equal(t, tc.wantErrorCode, observationError.Code)
				assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
				assert.NotNil(t, observationError.Cause)
				assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
				return
			}

			require.NoError(t, err)
			if len(tc.wantPCSReplicaIndicesWithRemainingResources) == 0 {
				assert.Empty(t, pcsReplicaIndicesWithRemainingResources)
				return
			}
			assert.Equal(t, tc.wantPCSReplicaIndicesWithRemainingResources, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

func TestSyncDeletesUnlabeledLegacyPodGangs(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		holdDeletion bool
	}{
		{name: "deletes unlabeled legacy PodGang"},
		{name: "held legacy PodGang blocks confirmation until gone", holdDeletion: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").Build()
			legacyPodGang := testutils.NewPodGangBuilder("pcs-0", pcs.Namespace).
				WithLabels(apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name)).
				WithLabels(map[string]string{
					apicommon.LabelComponentKey: apicommon.LabelComponentNamePodGang,
				}).
				WithOwnerReference(apicommonconstants.KindPodCliqueSet, pcs.Name, pcs.UID).
				WithOptions(func(pg *groveschedulerv1alpha1.PodGang) {
					if tc.holdDeletion {
						pg.Finalizers = []string{"test.grove.io/hold"}
					}
				}).
				Build()
			cl := testutils.NewTestClientBuilder().WithObjects(legacyPodGang).Build()
			operator := New(
				cl, cl.Scheme(), record.NewFakeRecorder(10),
				configv1beta1.TopologyAwareSchedulingConfiguration{},
				defaultFakeSchedulerRegistry,
			)
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs.ObjectMeta, []int{0})
			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeGetPCSReplicaIndex, observationError.Code)
			assert.Nil(t, pcsReplicaIndicesWithRemainingResources)

			result, err := operator.Sync(
				t.Context(), logr.Discard(), pcs,
				&pcssync.State{ScaleInReplicaIndices: []int{0}},
			)
			require.NoError(t, err)
			assert.Equal(t, pcssync.Result{}, result)

			podGangKey := client.ObjectKeyFromObject(legacyPodGang)
			if tc.holdDeletion {
				terminatingPodGang := &groveschedulerv1alpha1.PodGang{}
				require.NoError(t, cl.Get(t.Context(), podGangKey, terminatingPodGang))
				require.NotNil(t, terminatingPodGang.DeletionTimestamp)

				pcsReplicaIndicesWithRemainingResources, err = observer.ReplicaIndicesWithRemainingResources(
					t.Context(), pcs.ObjectMeta, []int{0},
				)
				require.ErrorAs(t, err, &observationError)
				assert.Equal(t, errCodeGetPCSReplicaIndex, observationError.Code)
				assert.Nil(t, pcsReplicaIndicesWithRemainingResources)

				terminatingPodGang.Finalizers = nil
				require.NoError(t, cl.Update(t.Context(), terminatingPodGang))
			}

			err = cl.Get(t.Context(), podGangKey, &groveschedulerv1alpha1.PodGang{})
			require.True(t, apierrors.IsNotFound(err), "expected legacy PodGang to be absent, got %v", err)

			pcsReplicaIndicesWithRemainingResources, err = observer.ReplicaIndicesWithRemainingResources(
				t.Context(), pcs.ObjectMeta, []int{0},
			)
			require.NoError(t, err)
			assert.Empty(t, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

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
			cl := testutils.NewTestClientBuilder().
				RecordErrorForObjectsMatchingLabels(
					testutils.ClientMethodList,
					client.ObjectKey{Namespace: pcs.Namespace},
					groveschedulerv1alpha1.SchemeGroupVersion.WithKind("PodGangList"),
					nil,
					apierrors.NewServiceUnavailable("PodGang list must not be called"),
				).
				Build()
			operator := New(
				cl, cl.Scheme(), record.NewFakeRecorder(10),
				configv1beta1.TopologyAwareSchedulingConfiguration{},
				defaultFakeSchedulerRegistry,
			)
			observer, ok := operator.(component.PCSReplicaResourceObserver)
			require.True(t, ok)

			pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs.ObjectMeta, tc.pcsReplicaIndices)
			require.NoError(t, err)
			assert.Empty(t, pcsReplicaIndicesWithRemainingResources)
		})
	}
}

func TestReplicaIndicesWithRemainingResourcesPropagatesListError(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").Build()
	listError := apierrors.NewServiceUnavailable("PodGang list failed")
	cl := testutils.NewTestClientBuilder().
		RecordErrorForObjectsMatchingLabels(
			testutils.ClientMethodList,
			client.ObjectKey{Namespace: pcs.Namespace},
			groveschedulerv1alpha1.SchemeGroupVersion.WithKind("PodGangList"),
			nil,
			listError,
		).
		Build()
	operator := New(
		cl, cl.Scheme(), record.NewFakeRecorder(10),
		configv1beta1.TopologyAwareSchedulingConfiguration{},
		defaultFakeSchedulerRegistry,
	)
	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)

	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
		t.Context(), pcs.ObjectMeta, []int{0},
	)

	var observationError *groveerr.GroveError
	require.ErrorAs(t, err, &observationError)
	assert.Equal(t, errCodeListPodGangs, observationError.Code)
	assert.Equal(t, component.OperationObservePCSReplicaResources, observationError.Operation)
	assert.ErrorIs(t, observationError.Cause, listError)
	assert.Nil(t, pcsReplicaIndicesWithRemainingResources)
}

func TestSyncRequeuesForPendingPodsWhileDeletingExcessPodGangs(t *testing.T) {
	t.Parallel()

	pcs := testutils.NewPodCliqueSetBuilder("pcs", "default", "pcs-uid").
		WithPodCliqueSetGenerationHash(new("current-generation")).
		WithPodCliqueTemplateSpec(
			testutils.NewPodCliqueTemplateSpecBuilder("worker").
				WithReplicas(1).
				WithMinAvailable(1).
				Build(),
		).
		Build()
	pclq := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "worker", pcs.Namespace, 1).Build()
	entry := testutils.NewPodGangEntryBuilder(*pcs.Status.CurrentGenerationHash, "100").
		WithRole(grovecorev1beta1.PodGangEntryRoleAnchor).
		WithPodCliques(map[string]int32{"worker": 1}).
		Build()
	pgm := testutils.NewPodGangMapBuilder(pcs.Name, pcs.Namespace, pcs.UID, 1).WithEntries(entry).Build()
	excessPodGang := podGangForPCSReplica(pcs, 0, "50")
	cl := testutils.NewTestClientBuilder().
		WithObjects(pclq, pgm, excessPodGang).
		WithStatusSubresource(&groveschedulerv1alpha1.PodGang{}).
		Build()
	operator := New(
		cl, cl.Scheme(), record.NewFakeRecorder(10),
		configv1beta1.TopologyAwareSchedulingConfiguration{},
		defaultFakeSchedulerRegistry,
	)
	state := &pcssync.State{
		ExpectedReplicaIndices: []int{1},
		ScaleInReplicaIndices:  []int{0},
	}

	result, err := operator.Sync(t.Context(), logr.Discard(), pcs, state)

	require.NoError(t, err)
	assert.Equal(t, pcssync.Result{
		RequeueAfter: new(constants.ComponentSyncRetryInterval),
	}, result)

	err = cl.Get(
		t.Context(), client.ObjectKeyFromObject(excessPodGang),
		&groveschedulerv1alpha1.PodGang{},
	)
	require.True(t, apierrors.IsNotFound(err), "expected excess PodGang to be absent, got %v", err)

	pendingPodGangName := apicommon.GenerateAnchorPodGangName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: 1}, entry.Epoch)
	pendingPodGang := &groveschedulerv1alpha1.PodGang{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKey{
		Namespace: pcs.Namespace,
		Name:      pendingPodGangName,
	}, pendingPodGang))
	assert.True(t, meta.IsStatusConditionFalse(
		pendingPodGang.Status.Conditions,
		string(groveschedulerv1alpha1.PodGangConditionTypeInitialized),
	))
	require.Len(t, pendingPodGang.Spec.PodGroups, 1)
	assert.Empty(t, pendingPodGang.Spec.PodGroups[0].PodReferences)

	observer, ok := operator.(component.PCSReplicaResourceObserver)
	require.True(t, ok)
	pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(t.Context(), pcs.ObjectMeta, []int{0, 1})
	require.NoError(t, err)
	assert.Equal(t, []int{1}, pcsReplicaIndicesWithRemainingResources)
	assert.Equal(t, []int{1}, state.ExpectedReplicaIndices)
	assert.Equal(t, []int{0}, state.ScaleInReplicaIndices)
}

func podGangForPCSReplica(
	pcs *grovecorev1beta1.PodCliqueSet,
	pcsReplicaIndex int,
	epoch string,
	options ...func(*groveschedulerv1alpha1.PodGang),
) *groveschedulerv1alpha1.PodGang {
	podGangName := apicommon.GenerateAnchorPodGangName(
		apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex},
		epoch,
	)
	return testutils.NewPodGangBuilder(podGangName, pcs.Namespace).
		WithLabels(apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name)).
		WithLabels(map[string]string{
			apicommon.LabelComponentKey:             apicommon.LabelComponentNamePodGang,
			apicommon.LabelPodCliqueSetReplicaIndex: strconv.Itoa(pcsReplicaIndex),
			apicommon.LabelEpoch:                    epoch,
		}).
		WithOwnerReference(apicommonconstants.KindPodCliqueSet, pcs.Name, pcs.UID).
		WithOptions(options...).
		Build()
}
