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

package podcliqueset

import (
	"context"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apicommonconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Test constants
const (
	testNamespace = "test-namespace"
	testPCSName   = "test-pcs"
)

func TestComputePCSAvailableReplicas(t *testing.T) {
	pcsGenerationHash := string(uuid.NewUUID())
	pcsUID := uuid.NewUUID()
	testCases := []struct {
		name              string
		setupPCS          func() *grovecorev1beta1.PodCliqueSet
		childResources    func() []client.Object
		expectedAvailable int32
	}{
		{
			name: "all healthy - 2 replicas with standalone and scaling groups",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithStandaloneClique("worker").
					WithScalingGroup("compute", []string{"frontend", "backend"}).
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					// Healthy PCSGs
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-compute", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-1-compute", testNamespace, testPCSName, 1).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
					// Healthy standalone PodCliques
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 1).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 2,
		},
		{
			name: "mixed health - 1 healthy, 1 unhealthy",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithStandaloneClique("worker").
					WithScalingGroup("compute", []string{"frontend"}).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-compute", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-1-compute", testNamespace, testPCSName, 1).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGMinAvailableBreached()).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 1).
						WithOptions(testutils.WithPCLQTerminating(), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 1,
		},
		{
			name: "count mismatch - missing resources",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithStandaloneClique("worker").
					WithScalingGroup("compute", []string{"frontend"}).
					Build()
			},
			childResources: func() []client.Object {
				// Missing PCSG, extra standalone PodClique
				return []client.Object{
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "test-pcs-0-worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQAvailable(), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "test-pcs-0-extra", testNamespace, 0).
						WithOptions(testutils.WithPCLQAvailable(), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 0,
		},
		{
			name: "empty configuration",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					Build()
			},
			childResources:    func() []client.Object { return []client.Object{} },
			expectedAvailable: 1,
		},
		{
			name: "only standalone cliques - all healthy",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithStandaloneClique("worker").
					WithStandaloneClique("monitor").
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "monitor", testNamespace, 0).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 1).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "monitor", testNamespace, 1).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 2,
		},
		{
			name: "only scaling groups - all healthy",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithScalingGroup("compute", []string{"frontend", "backend"}).
					WithScalingGroup("storage", []string{"database"}).
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-compute", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-storage", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-1-compute", testNamespace, testPCSName, 1).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-1-storage", testNamespace, testPCSName, 1).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
				}
			},
			expectedAvailable: 2,
		},
		{
			name: "terminating resources",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithStandaloneClique("worker").
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "test-pcs-0-worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQTerminating(), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 0,
		},
		{
			name: "unknown condition status",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithScalingGroup("compute", []string{"frontend"}).
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-compute", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGUnknownCondition()).Build(),
				}
			},
			expectedAvailable: 0,
		},
		{
			name: "no conditions set",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithStandaloneClique("worker").
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "test-pcs-0-worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQNoConditions()).Build(),
				}
			},
			expectedAvailable: 0,
		},
		// Edge cases
		{
			name: "no child resources when expected",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithScalingGroup("compute", []string{"frontend"}).
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources:    func() []client.Object { return []client.Object{} },
			expectedAvailable: 0,
		},
		{
			name: "extra unexpected resources",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithStandaloneClique("worker").
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-unexpected", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithOptions(testutils.WithPCSGAvailableReplicas(1)).Build(),
				}
			},
			expectedAvailable: 1,
		},
		{
			name: "scaled-to-zero scaling group counts as available alongside a healthy standalone",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithStandaloneClique("worker").
					WithScalingGroup("compute", []string{"frontend"}).
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-compute", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithReplicas(0).
						WithOptions(testutils.WithPCSGAvailableReplicas(0)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 1,
		},
		{
			name: "scaled-to-zero standalone PodClique counts as available alongside a healthy standalone",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithStandaloneClique("worker").
					WithStandaloneClique("monitor").
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).
					Build()
			},
			childResources: func() []client.Object {
				return []client.Object{
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).
						WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
					testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "monitor", testNamespace, 0).
						WithReplicas(0).
						WithOptions(testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 1,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			//t.Parallel()
			pcs := tt.setupPCS()
			existingObjects := []client.Object{pcs}
			existingObjects = append(existingObjects, tt.childResources()...)
			cl := testutils.CreateDefaultFakeClient(existingObjects)
			reconciler := &Reconciler{client: cl}
			// Compute available replicas
			standalonePCLQs, pcsgs, err := reconciler.listExpectedPCSChildren(context.Background(), pcs, lo.Range(int(pcs.Spec.Replicas)))
			assert.NoError(t, err)
			stats := reconciler.computeAvailableAndUpdatedReplicas(logr.Discard(), pcs, lo.Range(int(pcs.Spec.Replicas)), standalonePCLQs, pcsgs)
			assert.NoError(t, err)
			assert.Equal(t, tt.expectedAvailable, stats.availableReplicas, "Available replicas mismatch")
		})
	}
}

func TestComputePCSAvailableReplicasUsesExpectedPCSReplicaIndices(t *testing.T) {
	pcsGenerationHash := "generation-hash"
	pcsUID := uuid.NewUUID()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
		WithReplicas(3).
		WithStandaloneClique("worker").
		WithPodCliqueSetGenerationHash(&pcsGenerationHash).
		Build()
	childResources := []client.Object{pcs}
	for _, pcsReplicaIndex := range []int32{0, 2, 4} {
		childResources = append(childResources, testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, pcsReplicaIndex).
			WithOptions(testutils.WithPCLQReplicaReadyStatus(1), testutils.WithPCLQCurrentPCSGenerationHash(pcsGenerationHash)).Build())
	}
	reconciler := &Reconciler{client: testutils.CreateDefaultFakeClient(childResources)}
	expectedPCSReplicaIndices := []int{0, 2, 4}
	standalonePCLQs, pcsgs, err := reconciler.listExpectedPCSChildren(context.Background(), pcs, expectedPCSReplicaIndices)
	require.NoError(t, err)

	stats := reconciler.computeAvailableAndUpdatedReplicas(logr.Discard(), pcs, expectedPCSReplicaIndices, standalonePCLQs, pcsgs)
	assert.Equal(t, int32(3), stats.availableReplicas)
}

func TestComputePCSUpdatedReplicasWithScaledToZeroComponent(t *testing.T) {
	pcsGenerationHash := string(uuid.NewUUID())
	pcsUID := uuid.NewUUID()

	// scaledToZeroPCLQ builds a 0-replica standalone PodClique with no ready pods, whose recorded template
	// and generation hashes are set to the given values. Ready stays 0 so the case genuinely depends on the
	// scale-to-zero availability exemption rather than on ready pods.
	scaledToZeroPCLQ := func(cliqueName, templateHash, genHash string) *grovecorev1beta1.PodClique {
		pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, cliqueName, testNamespace, 0).WithReplicas(0).Build()
		if pclq.Labels == nil {
			pclq.Labels = map[string]string{}
		}
		pclq.Labels[apicommon.LabelPodTemplateHash] = templateHash
		pclq.Status.CurrentPodTemplateHash = ptr.To(templateHash)
		pclq.Status.CurrentPodCliqueSetGenerationHash = ptr.To(genHash)
		return pclq
	}

	testCases := []struct {
		name              string
		setupPCS          func() *grovecorev1beta1.PodCliqueSet
		childResources    func(pcs *grovecorev1beta1.PodCliqueSet) []client.Object
		expectedAvailable int32
		expectedUpdated   int32
	}{
		{
			name: "scaled-to-zero scaling group at the current revision is counted available and updated",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).WithStandaloneClique("worker").
					WithScalingGroup("compute", []string{"frontend"}).
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).Build()
			},
			childResources: func(pcs *grovecorev1beta1.PodCliqueSet) []client.Object {
				worker := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				markStandalonePCLQConverged(t, pcs, worker, pcsGenerationHash)
				return []client.Object{
					worker,
					testutils.NewPodCliqueScalingGroupBuilder("test-pcs-0-compute", testNamespace, testPCSName, 0).
						WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
						WithReplicas(0).
						WithOptions(testutils.WithPCSGCurrentPCSGenerationHash(pcsGenerationHash)).Build(),
				}
			},
			expectedAvailable: 1,
			expectedUpdated:   1,
		},
		{
			name: "scaled-to-zero standalone PodClique at the current revision is counted available and updated",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).WithStandaloneClique("worker").WithStandaloneClique("monitor").
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).Build()
			},
			childResources: func(pcs *grovecorev1beta1.PodCliqueSet) []client.Object {
				worker := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				markStandalonePCLQConverged(t, pcs, worker, pcsGenerationHash)
				monitor := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "monitor", testNamespace, 0).WithReplicas(0).Build()
				expectedHash, err := componentutils.GetExpectedPCLQPodTemplateHash(pcs, monitor.ObjectMeta)
				require.NoError(t, err)
				return []client.Object{worker, scaledToZeroPCLQ("monitor", expectedHash, pcsGenerationHash)}
			},
			expectedAvailable: 1,
			expectedUpdated:   1,
		},
		{
			name: "scaled-to-zero standalone PodClique still on the old revision is available but not updated",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).WithStandaloneClique("worker").WithStandaloneClique("monitor").
					WithPodCliqueSetGenerationHash(&pcsGenerationHash).Build()
			},
			childResources: func(pcs *grovecorev1beta1.PodCliqueSet) []client.Object {
				worker := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
				markStandalonePCLQConverged(t, pcs, worker, pcsGenerationHash)
				return []client.Object{worker, scaledToZeroPCLQ("monitor", "stale-hash", "old-gen")}
			},
			expectedAvailable: 1,
			expectedUpdated:   0,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			pcs := tt.setupPCS()
			existingObjects := append([]client.Object{pcs}, tt.childResources(pcs)...)
			cl := testutils.CreateDefaultFakeClient(existingObjects)
			reconciler := &Reconciler{client: cl}
			standalonePCLQs, pcsgs, err := reconciler.listExpectedPCSChildren(context.Background(), pcs, lo.Range(int(pcs.Spec.Replicas)))
			require.NoError(t, err)
			stats := reconciler.computeAvailableAndUpdatedReplicas(logr.Discard(), pcs, lo.Range(int(pcs.Spec.Replicas)), standalonePCLQs, pcsgs)
			assert.Equal(t, tt.expectedAvailable, stats.availableReplicas, "availableReplicas")
			assert.Equal(t, tt.expectedUpdated, stats.updatedReplicas, "updatedReplicas")
		})
	}
}

// TestMutateTopologyLevelUnavailableConditions tests the mutateTopologyLevelUnavailableConditions function.
// It covers TAS-disabled paths, backward-compat paths (missing topologyName), and fully-specified
// ClusterTopologyBinding paths (not found, unavailable domains, all available).
func TestMutateTopologyLevelUnavailableConditions(t *testing.T) {
	// basePCS returns a PodCliqueSet with a PCS-level TopologyConstraint pointing at "my-topology".
	basePCS := func(topologyName string) *grovecorev1beta1.PodCliqueSet {
		var tc *grovecorev1beta1.TopologyConstraint
		if topologyName != "" {
			tc = &grovecorev1beta1.TopologyConstraint{
				TopologyName: topologyName,
				Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainRack},
			}
		}
		return &grovecorev1beta1.PodCliqueSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:       testPCSName,
				Namespace:  testNamespace,
				Generation: 1,
			},
			Spec: grovecorev1beta1.PodCliqueSetSpec{
				Replicas: 1,
				Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
					TopologyConstraint: tc,
					Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
						{
							Name: "worker",
							Spec: grovecorev1beta1.PodCliqueSpec{
								Replicas:     1,
								MinAvailable: ptr.To(int32(1)),
							},
						},
					},
				},
			},
		}
	}

	// clusterTopology builds a ClusterTopologyBinding with the given levels.
	clusterTopology := func(name string, levels []grovecorev1beta1.TopologyLevel) *grovecorev1beta1.ClusterTopologyBinding {
		return &grovecorev1beta1.ClusterTopologyBinding{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: grovecorev1beta1.ClusterTopologyBindingSpec{
				Levels: levels,
			},
		}
	}

	standardLevels := []grovecorev1beta1.TopologyLevel{
		{Domain: grovecorev1beta1.TopologyDomainZone, Key: "topology.kubernetes.io/zone"},
		{Domain: grovecorev1beta1.TopologyDomainRack, Key: "topology.kubernetes.io/rack"},
	}

	testCases := []struct {
		name           string
		tasEnabled     bool
		setupPCS       func() *grovecorev1beta1.PodCliqueSet
		extraObjects   []client.Object
		wantErr        bool
		wantCondNil    bool // true when we expect the condition to be absent
		wantStatus     metav1.ConditionStatus
		wantReason     string
		wantMsgContain string
	}{
		{
			name:       "TAS disabled, no topology constraints — condition removed",
			tasEnabled: false,
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return basePCS("") // no TopologyConstraint at any level
			},
			wantCondNil: true,
		},
		{
			name:       "TAS disabled, PCS has topology constraints — Unknown/TopologyAwareSchedulingDisabled",
			tasEnabled: false,
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := basePCS("")
				// Add a clique-level constraint so getUniqueTopologyDomainsInPodCliqueSet returns domains.
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainRack},
				}
				return pcs
			},
			wantStatus:     metav1.ConditionUnknown,
			wantReason:     apicommonconstants.ConditionReasonTopologyAwareSchedulingDisabled,
			wantMsgContain: "disabled",
		},
		{
			name:       "TAS enabled, topologyName set, CT exists, all domains available — False/AllClusterTopologyLevelsAvailable",
			tasEnabled: true,
			setupPCS:   func() *grovecorev1beta1.PodCliqueSet { return basePCS("my-topology") },
			extraObjects: []client.Object{
				clusterTopology("my-topology", standardLevels),
			},
			wantStatus:     metav1.ConditionFalse,
			wantReason:     apicommonconstants.ConditionReasonAllTopologyLevelsAvailable,
			wantMsgContain: "available",
		},
		{
			name:       "TAS enabled, required and preferred domains available - False/AllClusterTopologyLevelsAvailable",
			tasEnabled: true,
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := basePCS("my-topology")
				pcs.Spec.Template.TopologyConstraint.Pack = &grovecorev1beta1.TopologyPackConstraint{
					RequiredDomain:  grovecorev1beta1.TopologyDomainRack,
					PreferredDomain: grovecorev1beta1.TopologyDomainZone,
				}
				return pcs
			},
			extraObjects: []client.Object{
				clusterTopology("my-topology", standardLevels),
			},
			wantStatus:     metav1.ConditionFalse,
			wantReason:     apicommonconstants.ConditionReasonAllTopologyLevelsAvailable,
			wantMsgContain: "available",
		},
		{
			name:       "TAS enabled, named ClusterTopologyBinding is used instead of another available topology",
			tasEnabled: true,
			setupPCS:   func() *grovecorev1beta1.PodCliqueSet { return basePCS("selected-topology") },
			extraObjects: []client.Object{
				clusterTopology("selected-topology", standardLevels),
				clusterTopology("other-topology", []grovecorev1beta1.TopologyLevel{
					{Domain: grovecorev1beta1.TopologyDomainZone, Key: "topology.kubernetes.io/zone"},
				}),
			},
			wantStatus:     metav1.ConditionFalse,
			wantReason:     apicommonconstants.ConditionReasonAllTopologyLevelsAvailable,
			wantMsgContain: "available",
		},
		{
			name:       "TAS enabled, topologyName set, CT exists, some domains unavailable — True/ClusterTopologyLevelsUnavailable",
			tasEnabled: true,
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := basePCS("my-topology")
				// Add a clique-level constraint with a domain not present in the CT levels.
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "my-topology",
					Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainHost}, // "host" is not in standardLevels
				}
				return pcs
			},
			extraObjects: []client.Object{
				// CT only has zone and rack — "host" is missing.
				clusterTopology("my-topology", standardLevels),
			},
			wantStatus:     metav1.ConditionTrue,
			wantReason:     apicommonconstants.ConditionReasonTopologyLevelsUnavailable,
			wantMsgContain: "Unavailable",
		},
		{
			name:       "TAS enabled, preferred domain unavailable - True/ClusterTopologyLevelsUnavailable",
			tasEnabled: true,
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := basePCS("my-topology")
				pcs.Spec.Template.TopologyConstraint.Pack = &grovecorev1beta1.TopologyPackConstraint{
					RequiredDomain:  grovecorev1beta1.TopologyDomainRack,
					PreferredDomain: grovecorev1beta1.TopologyDomainHost,
				}
				return pcs
			},
			extraObjects: []client.Object{
				clusterTopology("my-topology", standardLevels),
			},
			wantStatus:     metav1.ConditionTrue,
			wantReason:     apicommonconstants.ConditionReasonTopologyLevelsUnavailable,
			wantMsgContain: "host",
		},
		{
			name:         "TAS enabled, topologyName set, CT not found — Unknown/ClusterTopologyNotFound",
			tasEnabled:   true,
			setupPCS:     func() *grovecorev1beta1.PodCliqueSet { return basePCS("missing-topology") },
			extraObjects: nil, // no CT in fake store
			wantStatus:   metav1.ConditionUnknown,
			wantReason:   apicommonconstants.ConditionReasonClusterTopologyNotFound,
		},
		{
			name:       "TAS enabled, no topologyName, clique has constraints (backward compat) — Unknown/TopologyNameMissing",
			tasEnabled: true,
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := basePCS("") // PCS-level TopologyConstraint is nil
				// Only a clique-level constraint is present, but it is incomplete.
				pcs.Spec.Template.Cliques[0].TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainRack},
				}
				return pcs
			},
			wantStatus:     metav1.ConditionUnknown,
			wantReason:     apicommonconstants.ConditionReasonTopologyNameMissing,
			wantMsgContain: "include topologyName",
		},
		{
			name:           "TAS enabled, no constraints at all — False/AllClusterTopologyLevelsAvailable with no-constraints message",
			tasEnabled:     true,
			setupPCS:       func() *grovecorev1beta1.PodCliqueSet { return basePCS("") },
			extraObjects:   nil,
			wantStatus:     metav1.ConditionFalse,
			wantReason:     apicommonconstants.ConditionReasonAllTopologyLevelsAvailable,
			wantMsgContain: "No topology constraints defined",
		},
		{
			name:       "TAS enabled, incomplete PCS topology constraint with valid PCSG constraint — False/AllClusterTopologyLevelsAvailable",
			tasEnabled: true,
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				pcs := basePCS("")
				pcs.Spec.Template.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
					TopologyName: "my-topology",
				}
				pcs.Spec.Template.PodCliqueScalingGroupConfigs = []grovecorev1beta1.PodCliqueScalingGroupConfig{
					{
						Name:        "workers",
						CliqueNames: []string{"worker"},
						TopologyConstraint: &grovecorev1beta1.TopologyConstraint{
							TopologyName: "my-topology",
							Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainRack},
						},
					},
				}
				return pcs
			},
			extraObjects: []client.Object{
				clusterTopology("my-topology", standardLevels),
			},
			wantStatus:     metav1.ConditionFalse,
			wantReason:     apicommonconstants.ConditionReasonAllTopologyLevelsAvailable,
			wantMsgContain: "All topology levels are available",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			pcs := tc.setupPCS()
			existingObjects := []client.Object{pcs}
			existingObjects = append(existingObjects, tc.extraObjects...)
			fakeClient := testutils.CreateDefaultFakeClient(existingObjects)

			r := &Reconciler{
				client:    fakeClient,
				tasConfig: configv1beta1.TopologyAwareSchedulingConfiguration{Enabled: tc.tasEnabled},
			}

			err := r.mutateTopologyLevelUnavailableConditions(context.Background(), logr.Discard(), pcs)

			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)

			cond := apimeta.FindStatusCondition(pcs.Status.Conditions, apicommonconstants.ConditionTopologyLevelsUnavailable)
			if tc.wantCondNil {
				assert.Nil(t, cond, "expected condition to be absent")
				return
			}
			if !assert.NotNil(t, cond, "expected condition to be present") {
				return
			}
			assert.Equal(t, tc.wantStatus, cond.Status, "condition status mismatch")
			assert.Equal(t, tc.wantReason, cond.Reason, "condition reason mismatch")
			if tc.wantMsgContain != "" {
				assert.Contains(t, cond.Message, tc.wantMsgContain, "condition message mismatch")
			}
			assert.Equal(t, pcs.Generation, cond.ObservedGeneration, "ObservedGeneration should match PCS generation")

			// A spec update must refresh the observed generation even when the topology result is unchanged.
			lastTransitionTime := cond.LastTransitionTime
			pcs.Generation++
			assert.NoError(t, r.mutateTopologyLevelUnavailableConditions(context.Background(), logr.Discard(), pcs))
			cond = apimeta.FindStatusCondition(pcs.Status.Conditions, apicommonconstants.ConditionTopologyLevelsUnavailable)
			if !assert.NotNil(t, cond) {
				return
			}
			assert.Equal(t, pcs.Generation, cond.ObservedGeneration, "ObservedGeneration should follow spec updates")
			assert.Equal(t, lastTransitionTime, cond.LastTransitionTime, "unchanged status should preserve transition time")
		})
	}
}

func TestGetUniqueTopologyDomainsInPodCliqueSet(t *testing.T) {
	makePCS := func(pcsTCFn func(*grovecorev1beta1.PodCliqueSetTemplateSpec)) *grovecorev1beta1.PodCliqueSet {
		pcs := &grovecorev1beta1.PodCliqueSet{
			Spec: grovecorev1beta1.PodCliqueSetSpec{
				Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
					Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
						{Name: "worker"},
					},
				},
			},
		}
		if pcsTCFn != nil {
			pcsTCFn(&pcs.Spec.Template)
		}
		return pcs
	}

	tests := []struct {
		name        string
		setupPCS    func() *grovecorev1beta1.PodCliqueSet
		wantDomains []grovecorev1beta1.TopologyDomain
	}{
		{
			name:        "no constraints — empty result",
			setupPCS:    func() *grovecorev1beta1.PodCliqueSet { return makePCS(nil) },
			wantDomains: nil,
		},
		{
			name: "PCS-level topologyName only, no pack — empty result",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return makePCS(func(tmpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
					tmpl.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
						TopologyName: "my-topology",
						// Pack intentionally empty
					}
				})
			},
			wantDomains: nil,
		},
		{
			name: "PCS-level topologyName and pack.required — required domain included",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return makePCS(func(tmpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
					tmpl.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
						TopologyName: "my-topology",
						Pack:         &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainRack},
					}
				})
			},
			wantDomains: []grovecorev1beta1.TopologyDomain{grovecorev1beta1.TopologyDomainRack},
		},
		{
			name: "PCS-level required and preferred pack domains - both domains included",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return makePCS(func(tmpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
					tmpl.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
						TopologyName: "my-topology",
						Pack: &grovecorev1beta1.TopologyPackConstraint{
							RequiredDomain:  grovecorev1beta1.TopologyDomainRack,
							PreferredDomain: grovecorev1beta1.TopologyDomainHost,
						},
					}
				})
			},
			wantDomains: []grovecorev1beta1.TopologyDomain{grovecorev1beta1.TopologyDomainRack, grovecorev1beta1.TopologyDomainHost},
		},
		{
			name: "PCS-level matching required and preferred pack domains - domain included once",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return makePCS(func(tmpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
					tmpl.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
						TopologyName: "my-topology",
						Pack: &grovecorev1beta1.TopologyPackConstraint{
							RequiredDomain:  grovecorev1beta1.TopologyDomainRack,
							PreferredDomain: grovecorev1beta1.TopologyDomainRack,
						},
					}
				})
			},
			wantDomains: []grovecorev1beta1.TopologyDomain{grovecorev1beta1.TopologyDomainRack},
		},
		{
			name: "PCS without pack + PCSG pack.required — only PCSG domain included",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return makePCS(func(tmpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
					tmpl.TopologyConstraint = &grovecorev1beta1.TopologyConstraint{
						TopologyName: "my-topology",
						// Pack intentionally empty
					}
					tmpl.PodCliqueScalingGroupConfigs = []grovecorev1beta1.PodCliqueScalingGroupConfig{
						{
							Name:        "workers",
							CliqueNames: []string{"worker"},
							TopologyConstraint: &grovecorev1beta1.TopologyConstraint{
								Pack: &grovecorev1beta1.TopologyPackConstraint{RequiredDomain: grovecorev1beta1.TopologyDomainRack},
							},
						},
					}
				})
			},
			wantDomains: []grovecorev1beta1.TopologyDomain{grovecorev1beta1.TopologyDomainRack},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := componentutils.GetUniqueTopologyDomainsInPodCliqueSet(tt.setupPCS())
			assert.ElementsMatch(t, tt.wantDomains, got)
		})
	}
}

// TestComputePCSUpdateProgressCounts exercises the new bounded-count outputs of
// computeAvailableAndUpdatedReplicas. Standalone PCLQs and PCSGs are tallied separately;
// PCSG-owned PCLQs are tracked on their owning PCSG, not here. Terminating children and
// children whose names aren't in the expected set must be excluded from the counts.
func TestComputePCSUpdateProgressCounts(t *testing.T) {
	pcsHash := "gen-hash-current"
	oldHash := "gen-hash-old"
	pcsUID := uuid.NewUUID()

	standalonePCLQ := func(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet, replicaIndex int32, hash string) *grovecorev1beta1.PodClique {
		pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, replicaIndex).Build()
		return markStandalonePCLQConverged(t, pcs, pclq, hash)
	}
	standalonePCLQNoHash := func(replicaIndex int32) *grovecorev1beta1.PodClique {
		return testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, replicaIndex).Build()
	}
	standaloneTerminatingPCLQ := func(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet, replicaIndex int32, hash string) *grovecorev1beta1.PodClique {
		pclq := testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, replicaIndex).
			WithOptions(testutils.WithPCLQTerminating()).Build()
		return markStandalonePCLQConverged(t, pcs, pclq, hash)
	}
	// makePCSG builds a PCSG whose CurrentPodCliqueSetGenerationHash equals `hash` (i.e. updated).
	makePCSG := func(replicaIndex int, hash string) *grovecorev1beta1.PodCliqueScalingGroup {
		return testutils.NewPodCliqueScalingGroupBuilder(
			pcsgName(replicaIndex), testNamespace, testPCSName, replicaIndex,
		).WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).WithOptions(testutils.WithPCSGCurrentPCSGenerationHash(hash)).Build()
	}
	// makePCSGNoHash builds a PCSG with no CurrentPodCliqueSetGenerationHash (not yet updated).
	makePCSGNoHash := func(replicaIndex int) *grovecorev1beta1.PodCliqueScalingGroup {
		return testutils.NewPodCliqueScalingGroupBuilder(
			pcsgName(replicaIndex), testNamespace, testPCSName, replicaIndex,
		).WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).Build()
	}

	testCases := []struct {
		name             string
		setupPCS         func() *grovecorev1beta1.PodCliqueSet
		childResources   func(*testing.T, *grovecorev1beta1.PodCliqueSet) []client.Object
		wantUpdatedPCLQs int32
		wantTotalPCLQs   int32
		wantUpdatedPCSGs int32
		wantTotalPCSGs   int32
	}{
		{
			name: "all standalone PCLQs and PCSGs at current hash",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithStandaloneClique("worker").
					WithScalingGroup("compute", []string{"frontend"}).
					WithPodCliqueSetGenerationHash(&pcsHash).Build()
			},
			childResources: func(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet) []client.Object {
				return []client.Object{
					makePCSG(0, pcsHash), makePCSG(1, pcsHash),
					standalonePCLQ(t, pcs, 0, pcsHash), standalonePCLQ(t, pcs, 1, pcsHash),
				}
			},
			wantUpdatedPCLQs: 2, wantTotalPCLQs: 2,
			wantUpdatedPCSGs: 2, wantTotalPCSGs: 2,
		},
		{
			name: "one PCLQ at old hash, one PCSG missing hash",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithStandaloneClique("worker").
					WithScalingGroup("compute", []string{"frontend"}).
					WithPodCliqueSetGenerationHash(&pcsHash).Build()
			},
			childResources: func(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet) []client.Object {
				return []client.Object{
					makePCSG(0, pcsHash),               // updated
					makePCSGNoHash(1),                  // not updated — no current hash
					standalonePCLQ(t, pcs, 0, pcsHash), // updated
					standalonePCLQ(t, pcs, 1, oldHash), // not updated — old hash
				}
			},
			wantUpdatedPCLQs: 1, wantTotalPCLQs: 2,
			wantUpdatedPCSGs: 1, wantTotalPCSGs: 2,
		},
		{
			name: "terminating standalone PCLQ excluded from updated count",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(2).
					WithStandaloneClique("worker").
					WithPodCliqueSetGenerationHash(&pcsHash).Build()
			},
			childResources: func(t *testing.T, pcs *grovecorev1beta1.PodCliqueSet) []client.Object {
				return []client.Object{
					standalonePCLQ(t, pcs, 0, pcsHash),            // counted
					standaloneTerminatingPCLQ(t, pcs, 1, pcsHash), // skipped — terminating
				}
			},
			wantUpdatedPCLQs: 1, wantTotalPCLQs: 2,
			wantUpdatedPCSGs: 0, wantTotalPCSGs: 0,
		},
		{
			name: "PCLQ with no generation hash is not counted as updated",
			setupPCS: func() *grovecorev1beta1.PodCliqueSet {
				return testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
					WithReplicas(1).
					WithStandaloneClique("worker").
					WithPodCliqueSetGenerationHash(&pcsHash).Build()
			},
			childResources: func(_ *testing.T, _ *grovecorev1beta1.PodCliqueSet) []client.Object {
				return []client.Object{standalonePCLQNoHash(0)}
			},
			wantUpdatedPCLQs: 0, wantTotalPCLQs: 1,
			wantUpdatedPCSGs: 0, wantTotalPCSGs: 0,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			pcs := tt.setupPCS()
			objects := append([]client.Object{pcs}, tt.childResources(t, pcs)...)
			cl := testutils.CreateDefaultFakeClient(objects)
			r := &Reconciler{client: cl}

			standalonePCLQs, pcsgs, err := r.listExpectedPCSChildren(context.Background(), pcs, lo.Range(int(pcs.Spec.Replicas)))
			require.NoError(t, err)
			stats := r.computeAvailableAndUpdatedReplicas(logr.Discard(), pcs, lo.Range(int(pcs.Spec.Replicas)), standalonePCLQs, pcsgs)
			assert.Equal(t, tt.wantUpdatedPCLQs, stats.updatedPCLQs, "updatedPCLQs")
			assert.Equal(t, tt.wantTotalPCLQs, stats.totalPCLQs, "totalPCLQs")
			assert.Equal(t, tt.wantUpdatedPCSGs, stats.updatedPCSGs, "updatedPCSGs")
			assert.Equal(t, tt.wantTotalPCSGs, stats.totalPCSGs, "totalPCSGs")
		})
	}
}

// TestPCSMutateReplicasWritesUpdateProgressCounts asserts that mutateReplicas only writes
// the new bounded count fields when UpdateProgress is non-nil. When UpdateProgress is nil,
// the counts must not be allocated/written (no spurious status churn).
func TestPCSMutateReplicasWritesUpdateProgressCounts(t *testing.T) {
	pcsHash := "gen-hash-current"
	pcsUID := uuid.NewUUID()

	build := func(withProgress bool) (*grovecorev1beta1.PodCliqueSet, []client.Object) {
		b := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
			WithReplicas(2).
			WithStandaloneClique("worker").
			WithScalingGroup("compute", []string{"frontend"}).
			WithPodCliqueSetGenerationHash(&pcsHash)
		if withProgress {
			b = b.WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
				UpdateStartedAt: metav1.Now(),
			})
		}
		pcs := b.Build()
		children := []client.Object{
			testutils.NewPodCliqueScalingGroupBuilder(pcsgName(0), testNamespace, testPCSName, 0).
				WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
				WithOptions(testutils.WithPCSGCurrentPCSGenerationHash(pcsHash)).Build(),
			testutils.NewPodCliqueScalingGroupBuilder(pcsgName(1), testNamespace, testPCSName, 1).
				WithOwnerReference(apicommonconstants.KindPodCliqueSet, testPCSName, pcsUID).
				WithOptions(testutils.WithPCSGCurrentPCSGenerationHash(pcsHash)).Build(),
			markStandalonePCLQConverged(t, pcs, testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build(), pcsHash),
			markStandalonePCLQConverged(t, pcs, testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 1).Build(), pcsHash),
		}
		return pcs, children
	}

	t.Run("UpdateProgress nil — counts not written", func(t *testing.T) {
		pcs, children := build(false)
		cl := testutils.CreateDefaultFakeClient(append([]client.Object{pcs}, children...))
		r := &Reconciler{client: cl}
		standalonePCLQs, pcsgs, err := r.listExpectedPCSChildren(context.Background(), pcs, lo.Range(int(pcs.Spec.Replicas)))
		require.NoError(t, err)
		stats := r.computeAvailableAndUpdatedReplicas(logr.Discard(), pcs, lo.Range(int(pcs.Spec.Replicas)), standalonePCLQs, pcsgs)
		mutateReplicas(pcs, stats)
		assert.Nil(t, pcs.Status.UpdateProgress, "UpdateProgress must remain nil when not initialized")
	})
	t.Run("UpdateProgress non-nil — counts populated from informer cache", func(t *testing.T) {
		pcs, children := build(true)
		cl := testutils.CreateDefaultFakeClient(append([]client.Object{pcs}, children...))
		r := &Reconciler{client: cl}
		standalonePCLQs, pcsgs, err := r.listExpectedPCSChildren(context.Background(), pcs, lo.Range(int(pcs.Spec.Replicas)))
		require.NoError(t, err)
		stats := r.computeAvailableAndUpdatedReplicas(logr.Discard(), pcs, lo.Range(int(pcs.Spec.Replicas)), standalonePCLQs, pcsgs)
		mutateReplicas(pcs, stats)
		require.NotNil(t, pcs.Status.UpdateProgress)
		assert.Equal(t, int32(2), pcs.Status.UpdateProgress.UpdatedPodCliquesCount)
		assert.Equal(t, int32(2), pcs.Status.UpdateProgress.TotalPodCliquesCount)
		assert.Equal(t, int32(2), pcs.Status.UpdateProgress.UpdatedPodCliqueScalingGroupsCount)
		assert.Equal(t, int32(2), pcs.Status.UpdateProgress.TotalPodCliqueScalingGroupsCount)
	})
}

func TestCountUpdatedPCLQs(t *testing.T) {
	hash := "h"
	otherHash := "old"
	pcsUID := uuid.NewUUID()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).
		WithStandaloneClique("worker").
		WithPodCliqueSetGenerationHash(&hash).
		Build()

	matching := *markStandalonePCLQConverged(t, pcs, testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build(), hash)
	nonMatching := *markStandalonePCLQConverged(t, pcs, testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build(), otherHash)

	noHash := *testutils.NewPodCliqueBuilder(testPCSName, pcsUID, "worker", testNamespace, 0).Build()
	staleLabel := *matching.DeepCopy()
	staleLabel.Labels[apicommon.LabelPodTemplateHash] = "old-template"
	staleCurrentTemplate := *matching.DeepCopy()
	staleCurrentTemplate.Status.CurrentPodTemplateHash = ptr.To("old-template")
	notReady := *matching.DeepCopy()
	notReady.Status.ReadyReplicas = 0
	notUpdated := *matching.DeepCopy()
	notUpdated.Status.UpdatedReplicas = 0

	terminatingMatching := *matching.DeepCopy()
	now := metav1.NewTime(time.Now())
	terminatingMatching.DeletionTimestamp = &now
	terminatingMatching.Finalizers = []string{"f"}

	tests := []struct {
		name string
		pcs  *grovecorev1beta1.PodCliqueSet
		in   []grovecorev1beta1.PodClique
		want int32
	}{
		{"nil hash -> 0 (early return guards against uninitialized PCS)", testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, pcsUID).WithStandaloneClique("worker").Build(), []grovecorev1beta1.PodClique{matching}, 0},
		{"empty input -> 0", pcs, nil, 0},
		{"all matching", pcs, []grovecorev1beta1.PodClique{matching, matching}, 2},
		{"none matching", pcs, []grovecorev1beta1.PodClique{nonMatching, noHash}, 0},
		{"stale label hash is not counted", pcs, []grovecorev1beta1.PodClique{staleLabel}, 0},
		{"stale current template hash is not counted", pcs, []grovecorev1beta1.PodClique{staleCurrentTemplate}, 0},
		{"not ready is not counted", pcs, []grovecorev1beta1.PodClique{notReady}, 0},
		{"not updated is not counted", pcs, []grovecorev1beta1.PodClique{notUpdated}, 0},
		{"mixed", pcs, []grovecorev1beta1.PodClique{matching, nonMatching, matching, noHash}, 2},
		{"terminating excluded even if hash matches", pcs, []grovecorev1beta1.PodClique{matching, terminatingMatching}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, countUpdatedPCLQs(tt.pcs, tt.in))
		})
	}
}

func TestCountUpdatedPCSGs(t *testing.T) {
	hash := "h"
	otherHash := "old"

	matching := grovecorev1beta1.PodCliqueScalingGroup{}
	matching.Name = "m"
	matching.Status.CurrentPodCliqueSetGenerationHash = &hash

	nonMatching := grovecorev1beta1.PodCliqueScalingGroup{}
	nonMatching.Name = "n"
	nonMatching.Status.CurrentPodCliqueSetGenerationHash = &otherHash

	terminatingMatching := grovecorev1beta1.PodCliqueScalingGroup{}
	terminatingMatching.Name = "t"
	terminatingMatching.Status.CurrentPodCliqueSetGenerationHash = &hash
	now := metav1.NewTime(time.Now())
	terminatingMatching.DeletionTimestamp = &now
	terminatingMatching.Finalizers = []string{"f"}

	tests := []struct {
		name string
		hash *string
		in   []grovecorev1beta1.PodCliqueScalingGroup
		want int32
	}{
		{"nil hash → 0", nil, []grovecorev1beta1.PodCliqueScalingGroup{matching}, 0},
		{"all matching", &hash, []grovecorev1beta1.PodCliqueScalingGroup{matching, matching}, 2},
		{"mixed", &hash, []grovecorev1beta1.PodCliqueScalingGroup{matching, nonMatching}, 1},
		{"terminating excluded", &hash, []grovecorev1beta1.PodCliqueScalingGroup{matching, terminatingMatching}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, countUpdatedPCSGs(tt.hash, tt.in))
		})
	}
}

// TestMutateSelector verifies the /scale selector is always published for PodCliqueSet, scoped to
// resources managed by Grove for this PodCliqueSet (matched by `app.kubernetes.io/managed-by` and
// `app.kubernetes.io/part-of`). It also asserts the rendered selector parses back into a usable
// label selector that matches a Pod carrying the PCS-managed default labels.
func TestMutateSelector(t *testing.T) {
	tests := []struct {
		name             string
		existingSelector *string
	}{
		{name: "publishes selector for fresh PodCliqueSet"},
		// PCS always rewrites Status.Selector, so a stale value from a previous reconcile must
		// not survive into the new status.
		{name: "overwrites a stale selector", existingSelector: ptr.To("app.kubernetes.io/part-of=stale-pcs")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcs := &grovecorev1beta1.PodCliqueSet{
				ObjectMeta: metav1.ObjectMeta{Name: testPCSName},
				Status:     grovecorev1beta1.PodCliqueSetStatus{Selector: tt.existingSelector},
			}

			err := mutateSelector(pcs)
			require.NoError(t, err)
			require.NotNil(t, pcs.Status.Selector)

			assert.Contains(t, *pcs.Status.Selector, apicommon.LabelManagedByKey+"="+apicommon.LabelManagedByValue)
			assert.Contains(t, *pcs.Status.Selector, apicommon.LabelPartOfKey+"="+testPCSName)

			parsed, err := labels.Parse(*pcs.Status.Selector)
			require.NoError(t, err, "rendered selector must parse as a valid label selector")
			podLabels := labels.Set{
				apicommon.LabelManagedByKey: apicommon.LabelManagedByValue,
				apicommon.LabelPartOfKey:    testPCSName,
			}
			assert.True(t, parsed.Matches(podLabels), "selector should match a Pod carrying the PCS-managed default labels")
		})
	}
}

func TestComputeUpdateInProgressCondition(t *testing.T) {
	tests := []struct {
		description string
		counts      updateInProgressCounts
		wantStatus  metav1.ConditionStatus
		wantReason  string
		wantMessage string
	}{
		{"no rolling children", updateInProgressCounts{}, metav1.ConditionFalse, apicommonconstants.ConditionReasonNoActiveUpdate, "No rolling update is in progress"},
		{"rolling but none stuck", updateInProgressCounts{rollingPCLQs: 2, rollingPCSGs: 1}, metav1.ConditionTrue, apicommonconstants.ConditionReasonProgressing, "Rolling update is in progress"},
		{"stuck PodCliques only", updateInProgressCounts{rollingPCLQs: 2, stuckPCLQs: 2}, metav1.ConditionUnknown, apicommonconstants.ConditionReasonProgressDeadlineExceeded, "2/2 PodCliques stuck"},
		{"stuck PodCliqueScalingGroups only", updateInProgressCounts{rollingPCSGs: 3, stuckPCSGs: 1}, metav1.ConditionUnknown, apicommonconstants.ConditionReasonProgressDeadlineExceeded, "1/3 PodCliqueScalingGroups stuck"},
		{"stuck across both kinds", updateInProgressCounts{rollingPCLQs: 2, stuckPCLQs: 2, rollingPCSGs: 3, stuckPCSGs: 1}, metav1.ConditionUnknown, apicommonconstants.ConditionReasonProgressDeadlineExceeded, "2/2 PodCliques stuck, 1/3 PodCliqueScalingGroups stuck"},
	}
	for _, tc := range tests {
		t.Run(tc.description, func(t *testing.T) {
			cond := computeUpdateInProgressCondition(tc.counts)
			assert.Equal(t, apicommonconstants.ConditionTypeUpdateInProgress, cond.Type)
			assert.Equal(t, tc.wantStatus, cond.Status)
			assert.Equal(t, tc.wantReason, cond.Reason)
			assert.Equal(t, tc.wantMessage, cond.Message)
		})
	}
}

func TestUpdateInProgressState(t *testing.T) {
	withStatus := func(s metav1.ConditionStatus) []metav1.Condition {
		return []metav1.Condition{{Type: apicommonconstants.ConditionTypeUpdateInProgress, Status: s}}
	}
	tests := []struct {
		description string
		conditions  []metav1.Condition
		wantRolling bool
		wantStuck   bool
	}{
		{"condition absent", nil, false, false},
		{"true is rolling", withStatus(metav1.ConditionTrue), true, false},
		{"unknown is rolling and stuck", withStatus(metav1.ConditionUnknown), true, true},
		{"false is not rolling", withStatus(metav1.ConditionFalse), false, false},
	}
	for _, tc := range tests {
		t.Run(tc.description, func(t *testing.T) {
			rolling, stuck := updateInProgressState(tc.conditions)
			assert.Equal(t, tc.wantRolling, rolling)
			assert.Equal(t, tc.wantStuck, stuck)
		})
	}
}

func markStandalonePCLQConverged(t testing.TB, pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique, generationHash string) *grovecorev1beta1.PodClique {
	t.Helper()
	expectedTemplateHash, err := componentutils.GetExpectedPCLQPodTemplateHash(pcs, pclq.ObjectMeta)
	require.NoError(t, err)
	if pclq.Labels == nil {
		pclq.Labels = map[string]string{}
	}
	pclq.Labels[apicommon.LabelPodTemplateHash] = expectedTemplateHash
	pclq.Status.CurrentPodTemplateHash = ptr.To(expectedTemplateHash)
	pclq.Status.CurrentPodCliqueSetGenerationHash = ptr.To(generationHash)
	pclq.Status.ReadyReplicas = *pclq.Spec.MinAvailable
	pclq.Status.UpdatedReplicas = *pclq.Spec.MinAvailable
	return pclq
}

// pcsgName returns the FQN for a PCSG owned by `testPCSName` at the given replica index, using
// the same naming scheme as the expected PodCliqueScalingGroups.
func pcsgName(replicaIndex int) string {
	switch replicaIndex {
	case 0:
		return "test-pcs-0-compute"
	case 1:
		return "test-pcs-1-compute"
	default:
		return ""
	}
}

func TestMutateCurrentRevision(t *testing.T) {
	tests := []struct {
		name            string
		currentRevision *string
		updateProgress  *grovecorev1beta1.PodCliqueSetUpdateProgress
		updatedReplicas int32
		want            string
	}{
		{name: "moves once every replica is updated", updatedReplicas: 2, want: "update"},
		// A PodCliqueSet adopted from an operator without revisions has no CurrentRevision. Under OnDelete its replicas
		// can still run an older template, so it waits for them as well.
		{name: "an adopted PodCliqueSet waits for every replica", currentRevision: new(""), updatedReplicas: 0, want: ""},
		{name: "an adopted PodCliqueSet moves once every replica is updated", currentRevision: new(""), updatedReplicas: 2, want: "update"},
		{name: "waits for every replica", updatedReplicas: 1, want: "current"},
		{
			name:            "waits for an active update",
			updateProgress:  &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: metav1.Now()},
			updatedReplicas: 2,
			want:            "current",
		},
		{
			name:            "moves after an ended update",
			updateProgress:  &grovecorev1beta1.PodCliqueSetUpdateProgress{UpdateStartedAt: metav1.Now(), UpdateEndedAt: new(metav1.Now())},
			updatedReplicas: 2,
			want:            "update",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").WithReplicas(2).Build()
			pcs.Status.CurrentRevision = ptr.Deref(tc.currentRevision, "current")
			pcs.Status.UpdateRevision = "update"
			pcs.Status.UpdateProgress = tc.updateProgress
			pcs.Status.UpdatedReplicas = tc.updatedReplicas

			mutateCurrentRevision(pcs)

			assert.Equal(t, tc.want, pcs.Status.CurrentRevision)
		})
	}
}
