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
	"context"
	"errors"
	"slices"
	"testing"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type testSyncState struct{}

type testSyncResult struct{}

// TestNewOperatorRegistry tests creating a new operator registry.
func TestNewOperatorRegistry(t *testing.T) {
	// Test creating registry for PodCliqueSet
	t.Run("PodCliqueSet registry", func(t *testing.T) {
		registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
		require.NotNil(t, registry)
		assert.Empty(t, registry.GetAllOperators())
		observers := registry.(*_registry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]).pcsReplicaResourceObservers
		require.NotNil(t, observers)
		assert.Empty(t, observers)
	})

	// Test creating registry for PodClique
	t.Run("PodClique registry", func(t *testing.T) {
		registry := NewOperatorRegistry[grovecorev1beta1.PodClique, testSyncState, testSyncResult]()
		require.NotNil(t, registry)
		assert.Empty(t, registry.GetAllOperators())
		observers := registry.(*_registry[grovecorev1beta1.PodClique, testSyncState, testSyncResult]).pcsReplicaResourceObservers
		require.NotNil(t, observers)
		assert.Empty(t, observers)
	})

	// Test creating registry for PodCliqueScalingGroup
	t.Run("PodCliqueScalingGroup registry", func(t *testing.T) {
		registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueScalingGroup, testSyncState, testSyncResult]()
		require.NotNil(t, registry)
		assert.Empty(t, registry.GetAllOperators())
		observers := registry.(*_registry[grovecorev1beta1.PodCliqueScalingGroup, testSyncState, testSyncResult]).pcsReplicaResourceObservers
		require.NotNil(t, observers)
		assert.Empty(t, observers)
	})
}

// TestOperatorRegistryRegister tests registering operators in the registry.
func TestOperatorRegistryRegister(t *testing.T) {
	registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
	operator := &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}

	// Register an operator
	registry.Register(KindPodClique, operator)

	// Verify it was registered
	allOps := registry.GetAllOperators()
	assert.Len(t, allOps, 1)
	assert.Contains(t, allOps, KindPodClique)
	assert.Empty(t, registry.(*_registry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]).pcsReplicaResourceObservers)
}

func TestOperatorRegistryRegisterPCSReplicaResourceObservers(t *testing.T) {
	t.Parallel()
	registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
	pclqOperator := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{remainingPCSReplicaIndices: []int{0}}
	pcsgOperator := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{remainingPCSReplicaIndices: []int{1}}
	roleOperator := &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}

	registry.Register(KindPodClique, pclqOperator, AsReplicaScoped())
	registry.Register(KindPodCliqueScalingGroup, pcsgOperator)
	registry.Register(KindRole, roleOperator)

	allOperators := registry.GetAllOperators()
	require.Len(t, allOperators, 3)
	assert.Same(t, pclqOperator, allOperators[KindPodClique])
	assert.Same(t, pcsgOperator, allOperators[KindPodCliqueScalingGroup])
	assert.Same(t, roleOperator, allOperators[KindRole])

	observers := registry.(*_registry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]).pcsReplicaResourceObservers
	require.Len(t, observers, 2)
	assert.Same(t, pclqOperator, observers[KindPodClique])
	assert.Same(t, pcsgOperator, observers[KindPodCliqueScalingGroup])
	assert.NotContains(t, observers, KindRole)
	assert.True(t, registry.ReplicaScopedKinds().Has(KindPodClique))
	assert.False(t, registry.ReplicaScopedKinds().Has(KindPodCliqueScalingGroup))
}

func TestOperatorRegistryReplacePCSReplicaResourceObserver(t *testing.T) {
	t.Parallel()
	firstObserver := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{remainingPCSReplicaIndices: []int{0}}
	secondObserver := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{remainingPCSReplicaIndices: []int{1}}
	plainOperator := &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}

	testCases := []struct {
		name         string
		initial      Operator[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]
		replacement  Operator[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]
		wantObserver PCSReplicaResourceObserver
	}{
		{
			name:         "observer replaces observer",
			initial:      firstObserver,
			replacement:  secondObserver,
			wantObserver: secondObserver,
		},
		{
			name:        "non-observing operator replaces observer",
			initial:     firstObserver,
			replacement: plainOperator,
		},
		{
			name:         "observer replaces non-observing operator",
			initial:      plainOperator,
			replacement:  firstObserver,
			wantObserver: firstObserver,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
			registry.Register(KindPodClique, tc.initial)
			registry.Register(KindPodClique, tc.replacement)

			registeredOperator, err := registry.GetOperator(KindPodClique)
			require.NoError(t, err)
			assert.Same(t, tc.replacement, registeredOperator)
			observers := registry.(*_registry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]).pcsReplicaResourceObservers
			if tc.wantObserver == nil {
				assert.Empty(t, observers)
				return
			}
			require.Len(t, observers, 1)
			assert.Same(t, tc.wantObserver, observers[KindPodClique])
		})
	}
}

// TestOperatorRegistryGetOperator tests retrieving operators from the registry.
func TestOperatorRegistryGetOperator(t *testing.T) {
	registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
	operator := &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}

	// Test getting non-existent operator
	t.Run("non-existent operator", func(t *testing.T) {
		op, err := registry.GetOperator(KindPodClique)
		assert.Error(t, err)
		assert.Nil(t, op)
		assert.Contains(t, err.Error(), "operator for kind PodClique not found")
	})

	// Register and retrieve operator
	t.Run("existing operator", func(t *testing.T) {
		registry.Register(KindPodClique, operator)

		op, err := registry.GetOperator(KindPodClique)
		require.NoError(t, err)
		assert.NotNil(t, op)
		assert.Equal(t, operator, op)
	})
}

// TestOperatorRegistryGetAllOperators tests retrieving all operators.
func TestOperatorRegistryGetAllOperators(t *testing.T) {
	registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()

	// Initially empty
	assert.Empty(t, registry.GetAllOperators())

	// Register multiple operators
	op1 := &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}
	op2 := &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}
	op3 := &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}

	registry.Register(KindPodClique, op1)
	registry.Register(KindServiceAccount, op2)
	registry.Register(KindRole, op3)

	allOps := registry.GetAllOperators()
	assert.Len(t, allOps, 3)
	assert.Contains(t, allOps, KindPodClique)
	assert.Contains(t, allOps, KindServiceAccount)
	assert.Contains(t, allOps, KindRole)
	assert.Equal(t, op1, allOps[KindPodClique])
	assert.Equal(t, op2, allOps[KindServiceAccount])
	assert.Equal(t, op3, allOps[KindRole])
}

// TestOperatorRegistryMultipleRegistrations tests that registering multiple times overwrites.
func TestOperatorRegistryMultipleRegistrations(t *testing.T) {
	registry := NewOperatorRegistry[grovecorev1beta1.PodClique, testSyncState, testSyncResult]()

	op1 := &mockOperatorImpl[grovecorev1beta1.PodClique, testSyncState, testSyncResult]{}
	op2 := &mockOperatorImpl[grovecorev1beta1.PodClique, testSyncState, testSyncResult]{}

	// Register first operator
	registry.Register(KindPod, op1)
	retrieved1, err := registry.GetOperator(KindPod)
	require.NoError(t, err)
	assert.Equal(t, op1, retrieved1)

	// Register second operator with same kind (should overwrite)
	registry.Register(KindPod, op2)
	retrieved2, err := registry.GetOperator(KindPod)
	require.NoError(t, err)
	assert.Equal(t, op2, retrieved2)
	// Verify it's a different instance (overwritten)
	// Since both op1 and op2 are empty structs, we just verify the second retrieval succeeds
	assert.NotNil(t, retrieved2)
}

// TestKindConstants tests that Kind constants are properly defined.
func TestKindConstants(t *testing.T) {
	assert.Equal(t, Kind("PodClique"), KindPodClique)
	assert.Equal(t, Kind("ServiceAccount"), KindServiceAccount)
	assert.Equal(t, Kind("Role"), KindRole)
	assert.Equal(t, Kind("RoleBinding"), KindRoleBinding)
	assert.Equal(t, Kind("ServiceAccountTokenSecret"), KindServiceAccountTokenSecret)
	assert.Equal(t, Kind("HeadlessService"), KindHeadlessService)
	assert.Equal(t, Kind("HorizontalPodAutoscaler"), KindHorizontalPodAutoscaler)
	assert.Equal(t, Kind("Pod"), KindPod)
	assert.Equal(t, Kind("PodCliqueScalingGroup"), KindPodCliqueScalingGroup)
	assert.Equal(t, Kind("PodGang"), KindPodGang)
	assert.Equal(t, Kind("ControllerRevision"), KindControllerRevision)
	assert.Equal(t, Kind("PodCliqueSetReplica"), KindPodCliqueSetReplica)
}

// TestOperationConstants tests that operation constants are properly defined.
func TestOperationConstants(t *testing.T) {
	assert.Equal(t, "GetExistingResourceNames", OperationGetExistingResourceNames)
	assert.Equal(t, "Sync", OperationSync)
	assert.Equal(t, "Delete", OperationDelete)
	assert.Equal(t, "ObservePCSReplicaResources", OperationObservePCSReplicaResources)
}

func TestOperatorRegistryReplicaIndicesWithRemainingResources(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name                     string
		observedPCSIndicesByKind map[Kind][]int
		wantRemainingPCSIndices  []int
	}{
		{
			name:                    "only non-observing operators",
			wantRemainingPCSIndices: []int{},
		},
		{
			name: "no remaining resources",
			observedPCSIndicesByKind: map[Kind][]int{
				KindPodClique:             nil,
				KindPodCliqueScalingGroup: {},
			},
			wantRemainingPCSIndices: []int{},
		},
		{
			name: "sorts and deduplicates one observer's indices",
			observedPCSIndicesByKind: map[Kind][]int{
				KindPodClique: {2, 0, 2},
			},
			wantRemainingPCSIndices: []int{0, 2},
		},
		{
			name: "combines overlapping observations",
			observedPCSIndicesByKind: map[Kind][]int{
				KindPodClique:             {2, 0},
				KindPodCliqueScalingGroup: {2, 1},
			},
			wantRemainingPCSIndices: []int{0, 1, 2},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
			registry.Register(KindRole, &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{})
			for kind, observedPCSReplicaIndices := range tc.observedPCSIndicesByKind {
				observer := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{remainingPCSReplicaIndices: observedPCSReplicaIndices}
				registry.Register(kind, observer, AsReplicaScoped())
			}

			remainingPCSReplicaIndices, err := registry.ReplicaIndicesWithRemainingResources(t.Context(), &grovecorev1beta1.PodCliqueSet{}, []int{3, 2, 1, 0})

			require.NoError(t, err)
			assert.Equal(t, tc.wantRemainingPCSIndices, remainingPCSReplicaIndices)
		})
	}
}

func TestOperatorRegistryObservationPreservesInputs(t *testing.T) {
	t.Parallel()
	registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
	observer := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{remainingPCSReplicaIndices: []int{2, 0, 2}}
	registry.Register(KindPodClique, observer)
	ctx := t.Context()
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "test-namespace",
			Name:      "test-pcs",
			UID:       "pcs-uid",
			Labels:    map[string]string{"test-label": "test-value"},
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{Replicas: 3},
	}
	pcsReplicaIndices := []int{2, 0, 1, 0}
	originalPCS := pcs.DeepCopy()
	originalPCSReplicaIndices := slices.Clone(pcsReplicaIndices)

	remainingPCSReplicaIndices, err := registry.ReplicaIndicesWithRemainingResources(ctx, pcs, pcsReplicaIndices)

	require.NoError(t, err)
	assert.Equal(t, []int{0, 2}, remainingPCSReplicaIndices)
	assert.Equal(t, 1, observer.observationCalls)
	assert.Same(t, ctx, observer.observedContext)
	assert.Same(t, pcs, observer.observedPCS)
	assert.Equal(t, originalPCSReplicaIndices, observer.observedPCSReplicaIndices)
	assert.Equal(t, originalPCS, pcs)
	assert.Equal(t, originalPCSReplicaIndices, pcsReplicaIndices)
	assert.Equal(t, []int{2, 0, 2}, observer.remainingPCSReplicaIndices)
}

func TestOperatorRegistryObservationSkipsEmptyRequests(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name              string
		pcsReplicaIndices []int
	}{
		{name: "nil request"},
		{name: "empty request", pcsReplicaIndices: []int{}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
			observer := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{observationError: errors.New("must not be called")}
			registry.Register(KindPodClique, observer, AsReplicaScoped())

			remainingPCSReplicaIndices, err := registry.ReplicaIndicesWithRemainingResources(t.Context(), &grovecorev1beta1.PodCliqueSet{}, tc.pcsReplicaIndices)

			require.NoError(t, err)
			assert.Empty(t, remainingPCSReplicaIndices)
			assert.Zero(t, observer.observationCalls)
		})
	}
}

func TestOperatorRegistryObservationRequiresReplicaScopedObservers(t *testing.T) {
	t.Parallel()
	registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
	observer := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}
	registry.Register(KindPodClique, observer, AsReplicaScoped())
	registry.Register(KindPodCliqueScalingGroup, &mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{}, AsReplicaScoped())

	remainingPCSReplicaIndices, err := registry.ReplicaIndicesWithRemainingResources(t.Context(), &grovecorev1beta1.PodCliqueSet{}, []int{0, 1})

	var observationError *groveerr.GroveError
	require.ErrorAs(t, err, &observationError)
	assert.Equal(t, errCodePCSReplicaResourceObserverMissing, observationError.Code)
	assert.Equal(t, OperationObservePCSReplicaResources, observationError.Operation)
	assert.ErrorContains(t, err, string(KindPodCliqueScalingGroup))
	assert.Nil(t, remainingPCSReplicaIndices)
	assert.Zero(t, observer.observationCalls)
}

func TestOperatorRegistryObservationPropagatesErrors(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name  string
		cause error
	}{
		{name: "list failure", cause: errors.New("list failed")},
		{name: "cancellation reported by observer", cause: context.Canceled},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
			observer := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{
				remainingPCSReplicaIndices: []int{0},
				observationError:           tc.cause,
			}
			registry.Register(KindPodClique, observer, AsReplicaScoped())
			pcs := &grovecorev1beta1.PodCliqueSet{ObjectMeta: metav1.ObjectMeta{Namespace: "test-namespace", Name: "test-pcs"}}

			remainingPCSReplicaIndices, err := registry.ReplicaIndicesWithRemainingResources(t.Context(), pcs, []int{0, 1})

			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeObservePCSReplicaResources, observationError.Code)
			assert.Equal(t, OperationObservePCSReplicaResources, observationError.Operation)
			assert.ErrorIs(t, observationError.Cause, tc.cause)
			assert.ErrorContains(t, err, string(KindPodClique))
			assert.ErrorContains(t, err, "test-namespace/test-pcs")
			assert.Nil(t, remainingPCSReplicaIndices)
		})
	}
}

func TestOperatorRegistryObservationRejectsUnrequestedIndices(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name                       string
		unrequestedPCSReplicaIndex int
	}{
		{name: "negative index", unrequestedPCSReplicaIndex: -1},
		{name: "index outside request", unrequestedPCSReplicaIndex: 3},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			registry := NewOperatorRegistry[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]()
			observer := &mockObserverOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult]{remainingPCSReplicaIndices: []int{1, tc.unrequestedPCSReplicaIndex}}
			registry.Register(KindPodClique, observer, AsReplicaScoped())

			remainingPCSReplicaIndices, err := registry.ReplicaIndicesWithRemainingResources(t.Context(), &grovecorev1beta1.PodCliqueSet{}, []int{0, 1, 2})

			var observationError *groveerr.GroveError
			require.ErrorAs(t, err, &observationError)
			assert.Equal(t, errCodeInvalidPCSReplicaResourceObservation, observationError.Code)
			assert.Equal(t, OperationObservePCSReplicaResources, observationError.Operation)
			assert.ErrorContains(t, err, string(KindPodClique))
			assert.Nil(t, remainingPCSReplicaIndices)
		})
	}
}

// Ensure mockOperatorImpl implements Operator interface at compile time
var _ Operator[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult] = (*mockOperatorImpl[grovecorev1beta1.PodCliqueSet, testSyncState, testSyncResult])(nil)

type mockOperatorImpl[T GroveCustomResourceType, S any, R any] struct{}

func (m *mockOperatorImpl[T, S, R]) GetExistingResourceNames(_ context.Context, _ logr.Logger, _ metav1.ObjectMeta) ([]string, error) {
	return []string{"resource1", "resource2"}, nil
}

func (m *mockOperatorImpl[T, S, R]) Sync(_ context.Context, _ logr.Logger, _ *T, _ *S) (R, error) {
	var result R
	return result, nil
}

func (m *mockOperatorImpl[T, S, R]) Delete(_ context.Context, _ logr.Logger, _ metav1.ObjectMeta) error {
	return nil
}

type mockObserverOperatorImpl[T GroveCustomResourceType, S any, R any] struct {
	mockOperatorImpl[T, S, R]
	remainingPCSReplicaIndices []int
	observationError           error
	observationCalls           int
	observedContext            context.Context
	observedPCS                *grovecorev1beta1.PodCliqueSet
	observedPCSReplicaIndices  []int
}

func (m *mockObserverOperatorImpl[T, S, R]) ReplicaIndicesWithRemainingResources(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndices []int) ([]int, error) {
	m.observationCalls++
	m.observedContext = ctx
	m.observedPCS = pcs
	m.observedPCSReplicaIndices = pcsReplicaIndices
	return m.remainingPCSReplicaIndices, m.observationError
}
