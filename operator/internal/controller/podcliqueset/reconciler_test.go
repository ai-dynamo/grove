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

package podcliqueset

import (
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	ctrlcommon "github.com/ai-dynamo/grove/operator/internal/controller/common"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	"github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/controllerrevision"
	pclqcomponent "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podclique"
	pcsreplicacomponent "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/components/podcliquesetreplica"
	pcsexpectations "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/expectations"
	pcssync "github.com/ai-dynamo/grove/operator/internal/controller/podcliqueset/sync"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestEnsureScalingProgressExpectationSatisfied(t *testing.T) {
	objectMeta := metav1.ObjectMeta{Namespace: "default", Name: "pcs", UID: types.UID("uid")}
	expectedProgress := &grovecorev1beta1.PodCliqueSetScalingProgress{ScaleOutReplicaIndices: []int32{1}}
	expectations := &pcsexpectations.ScalingProgress{}
	expectations.Record(objectMeta, expectedProgress)
	reconciler := &Reconciler{scalingProgressExpectations: expectations}
	pcs := &grovecorev1beta1.PodCliqueSet{ObjectMeta: objectMeta}

	result := reconciler.ensureScalingProgressExpectationSatisfied(pcs)
	assert.True(t, result.NeedsRequeue())

	pcs.Status.ScalingProgress = expectedProgress
	result = reconciler.ensureScalingProgressExpectationSatisfied(pcs)
	assert.False(t, result.NeedsRequeue())
	assert.False(t, ctrlcommon.ShortCircuitReconcileFlow(result))

	pcs.Status.ScalingProgress = nil
	result = reconciler.ensureScalingProgressExpectationSatisfied(pcs)
	assert.False(t, result.NeedsRequeue())
	assert.False(t, ctrlcommon.ShortCircuitReconcileFlow(result))
}

func TestReconcileWaitsForGenerationBeforeFinalizer(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").Build()
	cl := testutils.SetupFakeClient(pcs)
	r := &Reconciler{
		client: cl, reconcileStatusRecorder: ctrlcommon.NewReconcileErrorRecorder(cl),
		scalingProgressExpectations: &pcsexpectations.ScalingProgress{}, currentlyUpdatingExpectations: &pcsexpectations.CurrentlyUpdating{},
		operatorRegistry: component.NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result](),
	}
	r.pcsGenerationStatusExpectations.Record(pcs.ObjectMeta, "persisted-generation", new("persisted-scheduling"))

	result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pcs)})

	require.NoError(t, err)
	assert.Equal(t, constants.InformerCacheSyncRetryInterval, result.RequeueAfter)
	stored := &grovecorev1beta1.PodCliqueSet{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), stored))
	assert.Empty(t, stored.Finalizers, "a stale generation must stop before the first spec write")
	assert.Nil(t, stored.Status.ObservedGeneration)
	assert.False(t, r.pcsGenerationStatusExpectations.ClearIfSatisfied(pcs.ObjectMeta, nil, nil))
}

func TestReconcileDeletionPrecedesGenerationExpectation(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").Build()
	pcs.Finalizers = []string{apiconstants.FinalizerPodCliqueSet}
	pcs.DeletionTimestamp = new(metav1.Now())
	cl := testutils.SetupFakeClient(pcs)
	r := &Reconciler{
		client: cl, reconcileStatusRecorder: ctrlcommon.NewReconcileErrorRecorder(cl),
		scalingProgressExpectations: &pcsexpectations.ScalingProgress{}, currentlyUpdatingExpectations: &pcsexpectations.CurrentlyUpdating{},
		operatorRegistry: component.NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result](),
	}
	r.pcsGenerationStatusExpectations.Record(pcs.ObjectMeta, "persisted-generation", nil)

	result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pcs)})

	require.NoError(t, err)
	assert.Zero(t, result.RequeueAfter)
	assert.True(t, apierrors.IsNotFound(cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), &grovecorev1beta1.PodCliqueSet{})))
	assert.True(t, r.pcsGenerationStatusExpectations.ClearIfSatisfied(pcs.ObjectMeta, nil, nil))
}

func TestGenerationExpectationDoesNotBlockRecreatedPCS(t *testing.T) {
	t.Parallel()
	oldPCS := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "old-uid").Build()
	newPCS := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "new-uid").Build()
	r := &Reconciler{}
	r.pcsGenerationStatusExpectations.Record(oldPCS.ObjectMeta, "old-generation", nil)

	assert.False(t, ctrlcommon.ShortCircuitReconcileFlow(r.ensureGenerationStatusExpectationSatisfied(newPCS)))
	assert.False(t, r.pcsGenerationStatusExpectations.ClearIfSatisfied(oldPCS.ObjectMeta, nil, nil), "another PCS must not consume the old expectation")
}

// TestReconcileRefreshesStatusDuringReplicaCleanup verifies that pending cleanup
// does not leave stale replica counts, even when every expected index is excluded.
func TestReconcileRefreshesStatusDuringReplicaCleanup(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                   string
		desiredReplicas        int32
		existingReplicaIndices []int32
		recreateReplica        bool
		scaleInReplica         bool
		wantAvailableReplicas  int32
	}{
		{
			name:            "same-index recreation with no creation-eligible replicas",
			desiredReplicas: 1, existingReplicaIndices: []int32{0},
			recreateReplica: true, wantAvailableReplicas: 0,
		},
		{
			name:            "same-index recreation retains availability at sparse indices",
			desiredReplicas: 3, existingReplicaIndices: []int32{0, 2, 4},
			recreateReplica: true, wantAvailableReplicas: 2,
		},
		{
			name:            "ordinary scale-in excludes the terminating replica",
			desiredReplicas: 2, existingReplicaIndices: []int32{0, 2, 4},
			scaleInReplica: true, wantAvailableReplicas: 2,
		},
		{
			name:            "scale-in to zero refreshes availability",
			desiredReplicas: 0, existingReplicaIndices: []int32{0},
			scaleInReplica: true, wantAvailableReplicas: 0,
		},
		{
			name:            "a complete expected set does not require cleanup work",
			desiredReplicas: 2, existingReplicaIndices: []int32{2, 4},
			wantAvailableReplicas: 2,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcsBuilder := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithReplicas(tc.desiredReplicas).WithGeneration(1).WithObservedGeneration(new(int64(1))).
				WithTerminationDelay(time.Minute).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(1).WithMinAvailable(1).Build())
			schedulingHash, generationHash := initializeGenerationHashesForTest(t, pcsBuilder.Build())
			pcsBuilder.WithPodCliqueSetGenerationHash(new(generationHash)).WithAppliedSchedulingConfigurationHash(new(schedulingHash))
			if tc.recreateReplica {
				pcsBuilder.WithAppliedSchedulingConfigurationHash(new("previous-scheduling")).
					WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
						RequiresReplicaRecreation: new(true), TargetSchedulingConfigurationHash: new(schedulingHash),
						CurrentlyUpdating: []grovecorev1beta1.PodCliqueSetReplicaUpdateProgress{{
							ReplicaIndex: 0,
							Replacement:  &grovecorev1beta1.PodCliqueSetReplicaReplacementProgress{TargetReplicaIndex: 0},
						}},
					})
			}
			if tc.scaleInReplica {
				pcsBuilder.WithScalingProgress(&grovecorev1beta1.PodCliqueSetScalingProgress{ScaleInReplicaIndices: []int32{0}})
			}
			pcs := pcsBuilder.Build()
			hasCleanup := tc.recreateReplica || tc.scaleInReplica
			objects := []client.Object{pcs}
			initialReplicaIndices := make([]int, 0, len(tc.existingReplicaIndices))
			for _, pcsReplicaIndex := range tc.existingReplicaIndices {
				childGenerationHash := generationHash
				pclqBuilder := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "worker", pcs.Namespace, pcsReplicaIndex).
					WithReplicas(1).WithMinAvailable(1).WithOptions(testutils.WithPCLQAvailable())
				if pcsReplicaIndex == 0 && hasCleanup {
					childGenerationHash = "previous-generation"
					pclqBuilder.WithOptions(func(pclq *grovecorev1beta1.PodClique) {
						pclq.Finalizers = []string{"test.grove.io/hold"}
					})
				}
				pclq := pclqBuilder.WithLabels(map[string]string{apicommon.LabelPodCliqueSetGenerationHash: childGenerationHash}).Build()
				objects = append(objects, markStandalonePCLQConverged(t, pcs, pclq, childGenerationHash))
				initialReplicaIndices = append(initialReplicaIndices, int(pcsReplicaIndex))
			}
			cl := testutils.NewTestClientBuilder().WithObjects(objects...).WithStatusSubresource(pcs, &grovecorev1beta1.PodClique{}).Build()
			r := newReplicaStatusTestReconciler(t, cl)
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), pcs))
			initialStatusResult := r.reconcileStatus(t.Context(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: initialReplicaIndices})
			require.Empty(t, initialStatusResult.GetErrors())
			require.Equal(t, int32(len(tc.existingReplicaIndices)), pcs.Status.AvailableReplicas)

			for pass := range 2 {
				result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pcs)})

				require.NoError(t, err, "reconcile pass %d", pass)
				var wantRequeueAfter time.Duration
				if hasCleanup {
					wantRequeueAfter = constants.ComponentSyncRetryInterval
				}
				assert.Equal(t, wantRequeueAfter, result.RequeueAfter, "reconcile pass %d", pass)
				stored := &grovecorev1beta1.PodCliqueSet{}
				require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), stored))
				assert.Equal(t, tc.desiredReplicas, stored.Status.Replicas)
				assert.Equal(t, tc.wantAvailableReplicas, stored.Status.AvailableReplicas)
				assert.Equal(t, tc.wantAvailableReplicas, stored.Status.UpdatedReplicas)
				if tc.recreateReplica {
					require.NotNil(t, stored.Status.UpdateProgress)
					require.Len(t, stored.Status.UpdateProgress.CurrentlyUpdating, 1)
					require.NotNil(t, stored.Status.UpdateProgress.CurrentlyUpdating[0].Replacement)
					assert.Nil(t, stored.Status.UpdateProgress.CurrentlyUpdating[0].Replacement.SourceCleanupCompletedAt)
					assert.Nil(t, stored.Status.UpdateProgress.UpdateEndedAt)
				}
				if tc.scaleInReplica {
					require.NotNil(t, stored.Status.ScalingProgress)
					assert.Equal(t, []int32{0}, stored.Status.ScalingProgress.ScaleInReplicaIndices)
				}
				if hasCleanup {
					sourcePCLQName := apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: 0}, "worker")
					sourcePCLQ := &grovecorev1beta1.PodClique{}
					require.NoError(t, cl.Get(t.Context(), client.ObjectKey{Namespace: pcs.Namespace, Name: sourcePCLQName}, sourcePCLQ))
					assert.NotNil(t, sourcePCLQ.DeletionTimestamp)
					assert.Equal(t, []string{"test.grove.io/hold"}, sourcePCLQ.Finalizers)
				}
			}
		})
	}
}

// TestReconcilePreservesStatusBeforeReplicaStateIsComputed verifies that the
// generation and selection persistence barriers do not publish an empty plan.
func TestReconcilePreservesStatusBeforeReplicaStateIsComputed(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                         string
		initializeGenerationBaseline bool
	}{
		{name: "generation baseline initialization", initializeGenerationBaseline: true},
		{name: "replacement selection persistence"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pcsBuilder := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
				WithReplicas(1).WithGeneration(1).WithObservedGeneration(new(int64(1))).
				WithTerminationDelay(time.Minute).
				WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(1).WithMinAvailable(1).Build())
			if !tc.initializeGenerationBaseline {
				schedulingHash, generationHash := initializeGenerationHashesForTest(t, pcsBuilder.Build())
				pcsBuilder.WithPodCliqueSetGenerationHash(new(generationHash)).
					WithAppliedSchedulingConfigurationHash(new("previous-scheduling")).
					WithUpdateProgress(&grovecorev1beta1.PodCliqueSetUpdateProgress{
						RequiresReplicaRecreation: new(true), TargetSchedulingConfigurationHash: new(schedulingHash),
					})
			}
			pcs := pcsBuilder.Build()
			pclq := testutils.NewPodCliqueBuilder(pcs.Name, pcs.UID, "worker", pcs.Namespace, 0).
				WithReplicas(1).WithMinAvailable(1).
				WithLabels(map[string]string{apicommon.LabelPodCliqueSetGenerationHash: "previous-generation"}).
				WithOptions(testutils.WithPCLQAvailable()).Build()
			cl := testutils.NewTestClientBuilder().WithObjects(pcs, pclq).WithStatusSubresource(pcs, pclq).Build()
			r := newReplicaStatusTestReconciler(t, cl)
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), pcs))
			initialStatusResult := r.reconcileStatus(t.Context(), logr.Discard(), pcs, &pcssync.State{ExpectedReplicaIndices: []int{0}})
			require.Empty(t, initialStatusResult.GetErrors())
			require.Equal(t, int32(1), pcs.Status.AvailableReplicas)

			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pclq), pclq))
			pclq.Status.ReadyReplicas = 0
			require.NoError(t, cl.Status().Update(t.Context(), pclq))

			result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pcs)})

			require.NoError(t, err)
			assert.Equal(t, constants.InformerCacheSyncRetryInterval, result.RequeueAfter)
			stored := &grovecorev1beta1.PodCliqueSet{}
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), stored))
			assert.Equal(t, pcs.Status.AvailableReplicas, stored.Status.AvailableReplicas, "an uncomputed state must not publish zero availability")
			assert.Equal(t, pcs.Status.UpdatedReplicas, stored.Status.UpdatedReplicas)
			assert.Equal(t, pcs.Status.Conditions, stored.Status.Conditions)
			if tc.initializeGenerationBaseline {
				assert.NotNil(t, stored.Status.CurrentGenerationHash)
				assert.NotNil(t, stored.Status.AppliedSchedulingConfigurationHash)
			} else {
				require.NotNil(t, stored.Status.UpdateProgress)
				require.Len(t, stored.Status.UpdateProgress.CurrentlyUpdating, 1)
				assert.NotNil(t, stored.Status.UpdateProgress.CurrentlyUpdating[0].Replacement)
			}
			require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pclq), pclq))
			assert.Nil(t, pclq.DeletionTimestamp, "child synchronization must not run before the persistence barrier")
		})
	}
}

// TestReconcileCreatesControllerRevisionBeforeReplicaPlanning verifies that G0 creates a ControllerRevision
// and stops with a requeue before replica planning or status reconciliation runs, even at zero replicas.
func TestReconcileCreatesControllerRevisionBeforeReplicaPlanning(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder(testPCSName, testNamespace, "uid").
		WithReplicas(0).
		WithGeneration(1).
		WithTerminationDelay(time.Minute).
		WithPodCliqueTemplateSpec(testutils.NewPodCliqueTemplateSpecBuilder("worker").WithReplicas(1).WithMinAvailable(1).Build()).
		Build()
	cl := testutils.SetupFakeClient(pcs)
	r := newReplicaStatusTestReconciler(t, cl)
	r.operatorRegistry.Register(component.KindControllerRevision, controllerrevision.New(cl, cl, &r.controllerRevisionExpectations))

	// First Reconcile creates the ControllerRevision and requeues without initializing generation hashes or status.
	result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pcs)})
	require.NoError(t, err)
	assert.Equal(t, constants.InformerCacheSyncRetryInterval, result.RequeueAfter)
	controllerRevisions, err := revisionutils.ListOwned(t.Context(), cl, pcs)
	require.NoError(t, err)
	require.Len(t, controllerRevisions, 1)
	assert.Equal(t, int64(1), controllerRevisions[0].Revision)
	stored := &grovecorev1beta1.PodCliqueSet{}
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), stored))
	assert.Nil(t, stored.Status.CurrentGenerationHash, "replica planning must wait for ControllerRevision observation")
	assert.Nil(t, stored.Status.Selector, "status reconciliation must not run before replica planning")

	// Second Reconcile observes the revision and proceeds to replica planning (generation initialization).
	result, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pcs)})
	require.NoError(t, err)
	assert.Equal(t, constants.InformerCacheSyncRetryInterval, result.RequeueAfter)
	require.NoError(t, cl.Get(t.Context(), client.ObjectKeyFromObject(pcs), stored))
	assert.NotNil(t, stored.Status.CurrentGenerationHash)
}

// newReplicaStatusTestReconciler uses real replica planning, PodClique synchronization,
// and cleanup observers so tests exercise status eligibility through Reconcile.
func newReplicaStatusTestReconciler(t *testing.T, cl client.Client) *Reconciler {
	t.Helper()
	eventRecorder := record.NewFakeRecorder(50)
	registry := component.NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, pcssync.State, pcssync.Result]()
	pcsgObserver, pclqObserver := newPCSDescendantObservers(t, cl)
	r := &Reconciler{
		client: cl, eventRecorder: eventRecorder, operatorRegistry: registry,
		pcsgResourceObserver: pcsgObserver, pclqResourceObserver: pclqObserver,
		scalingProgressExpectations:   &pcsexpectations.ScalingProgress{},
		currentlyUpdatingExpectations: &pcsexpectations.CurrentlyUpdating{},
		reconcileStatusRecorder:       ctrlcommon.NewReconcileErrorRecorder(cl),
	}
	registry.Register(component.KindPodCliqueSetReplica, pcsreplicacomponent.New(cl, eventRecorder,
		r.scalingProgressExpectations, r.currentlyUpdatingExpectations, &r.pcsGenerationStatusExpectations,
		clocktesting.NewFakeClock(time.Unix(1000, 0).UTC())))
	registry.Register(component.KindPodClique, pclqcomponent.New(cl, cl.Scheme(), eventRecorder), component.AsReplicaScoped())
	return r
}
