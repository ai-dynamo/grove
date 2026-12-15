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
	"fmt"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
)

// Constants for operations that an Operator can perform.
const (
	// OperationGetExistingResourceNames represents an operation to get existing resource names.
	OperationGetExistingResourceNames = "GetExistingResourceNames"
	// OperationSync represents a sync operation.
	OperationSync = "Sync"
	// OperationDelete represents a delete operation.
	OperationDelete = "Delete"
	// OperationObservePCSReplicaResources represents an observation of remaining PCS replica resources.
	OperationObservePCSReplicaResources = "ObservePCSReplicaResources"
)

const (
	errCodePCSReplicaResourceObserverMissing    grovecorev1beta1.ErrorCode = "ERR_PCS_REPLICA_RESOURCE_OBSERVER_MISSING"
	errCodeObservePCSReplicaResources           grovecorev1beta1.ErrorCode = "ERR_OBSERVE_PCS_REPLICA_RESOURCES"
	errCodeInvalidPCSReplicaResourceObservation grovecorev1beta1.ErrorCode = "ERR_INVALID_PCS_REPLICA_RESOURCE_OBSERVATION"
)

// GroveCustomResourceType defines a type bound for generic types.
type GroveCustomResourceType interface {
	grovecorev1beta1.PodCliqueSet | grovecorev1beta1.PodClique | grovecorev1beta1.PodCliqueScalingGroup
}

// EmptyState is used by reconcilers that do not share reconcile-scoped input with component operators.
type EmptyState struct{}

// NoResult is used by component operators that do not return observations to their reconciler.
type NoResult struct{}

// PCSReplicaResourceObserver observes replica-scoped resources associated with
// a PodCliqueSet. Component operators observe only resources they directly manage.
// Operator registries combine the observations of their registered operators.
type PCSReplicaResourceObserver interface {
	// ReplicaIndicesWithRemainingResources returns the subset of pcsReplicaIndices
	// for which resources associated with pcs still exist within this observer's scope.
	//
	//   - Resources intentionally retained outside the component's current management
	//     scope do not block replica cleanup.
	//   - An index is included when at least one in-scope resource remains.
	//   - Resources with a deletion timestamp still count as present.
	//   - An empty result with a nil error means no resources remain for any requested
	//     index within this observer's scope. It does not establish cleanup outside
	//     that scope.
	//   - On error, the returned indices must not be used to confirm cleanup.
	//
	// The method uses cached observations and must work even when intermediate
	// PodCliqueScalingGroups or PodCliques no longer exist. It must not modify
	// resources or either input.
	ReplicaIndicesWithRemainingResources(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndices []int) ([]int, error)
}

// Operator manages one kind of component resource for a Grove custom resource.
// - T is the custom resource being reconciled.
// - S is reconciler-specific, reconcile-scoped input shared with the component-operators participating in that
// reconciliation.
// - R is the reconciler-specific result produced by an operator after synchronization. Reconcilers that need no
// shared input or result should use EmptyState and NoResult.
type Operator[T GroveCustomResourceType, S any, R any] interface {
	// GetExistingResourceNames returns the names of all the existing resources that this Operator manages.
	GetExistingResourceNames(ctx context.Context, logger logr.Logger, objMeta metav1.ObjectMeta) ([]string, error)
	// Sync synchronizes the resources managed by this Operator and returns what it observed. State is
	// supplied by the reconciler and is valid only for the current reconciliation. Implementations may
	// create, update, or delete managed resources to converge them with obj.
	Sync(ctx context.Context, logger logr.Logger, obj *T, state *S) (R, error)
	// Delete triggers the deletion of all resources that this Operator manages.
	Delete(ctx context.Context, logger logr.Logger, objMeta metav1.ObjectMeta) error
}

// Kind represents kind of a resource.
type Kind string

const (
	// KindPodClique indicates that the resource is a PodClique.
	KindPodClique Kind = "PodClique"
	// KindServiceAccount indicates that the resource is a ServiceAccount.
	KindServiceAccount Kind = "ServiceAccount"
	// KindRole indicates that the resource is a Role.
	KindRole Kind = "Role"
	// KindRoleBinding indicates that the resource is a RoleBinding.
	KindRoleBinding Kind = "RoleBinding"
	// KindServiceAccountTokenSecret indicates that the resource is a Secret to generate ServiceAccount token.
	KindServiceAccountTokenSecret Kind = "ServiceAccountTokenSecret"
	// KindHeadlessService indicates that the resource is a headless Service.
	KindHeadlessService Kind = "HeadlessService"
	// KindHorizontalPodAutoscaler indicates that the resource is a HorizontalPodAutoscaler.
	KindHorizontalPodAutoscaler Kind = "HorizontalPodAutoscaler"
	// KindPod indicates that the resource is a Pod.
	KindPod Kind = "Pod"
	// KindPodCliqueScalingGroup indicates that the resource is a PodCliqueScalingGroup.
	KindPodCliqueScalingGroup Kind = "PodCliqueScalingGroup"
	// KindPodGang indicates that the resource is a PodGang.
	KindPodGang Kind = "PodGang"
	// KindPodGangMap indicates that the resource is a PodGangMap.
	KindPodGangMap Kind = "PodGangMap"
	// KindPodCliqueSetRuntimeInfoShard indicates that the resource is a PodCliqueSetRuntimeInfoShard.
	KindPodCliqueSetRuntimeInfoShard Kind = "PodCliqueSetRuntimeInfoShard"
	// KindPodCliqueSetReplica indicates that the resource is a PodCliqueSet replica.
	KindPodCliqueSetReplica Kind = "PodCliqueSetReplica"
	// KindComputeDomain indicates that the resource is a ComputeDomain.
	KindComputeDomain Kind = "ComputeDomain"
	// KindResourceClaim indicates that the resource is a DRA ResourceClaim.
	KindResourceClaim Kind = "ResourceClaim"
	// KindPodGangMigrator is an action component (not a managed resource) that migrates a PodCliqueSet
	// from the legacy PodGang naming to the epoch-based PodGang naming and PodGangMap scheme.
	KindPodGangMigrator Kind = "PodGangMigrator"
)

// OperatorRegistry stores the component operators used by one reconciler. T is the reconciled custom resource, S is the
// reconcile-scoped input passed to every registered operator, and R is the result returned by every registered
// operator.
type OperatorRegistry[T GroveCustomResourceType, S any, R any] interface {
	PCSReplicaResourceObserver
	// Register registers a components operator against the kind of components it operates on.
	Register(kind Kind, operator Operator[T, S, R], opts ...RegisterOption)
	// GetOperator gets a components operator that operates on the given kind.
	GetOperator(kind Kind) (Operator[T, S, R], error)
	// GetAllOperators returns all components operators.
	GetAllOperators() map[Kind]Operator[T, S, R]
	// ReplicaScopedKinds returns the kinds whose operators manage replica-scoped resources.
	ReplicaScopedKinds() sets.Set[Kind]
}

// RegisterOption configures how an operator is registered.
type RegisterOption func(*registrationOptions)

type registrationOptions struct {
	replicaScoped bool
}

// AsReplicaScoped marks an operator as managing PCS-replica-scoped resources.
// The operator must implement PCSReplicaResourceObserver before its registry
// can confirm resource absence for PCS replica indices.
func AsReplicaScoped() RegisterOption {
	return func(o *registrationOptions) {
		o.replicaScoped = true
	}
}

type _registry[T GroveCustomResourceType, S any, R any] struct {
	operators                   map[Kind]Operator[T, S, R]
	replicaScopedKinds          sets.Set[Kind]
	pcsReplicaResourceObservers map[Kind]PCSReplicaResourceObserver
}

// NewOperatorRegistry creates an empty registry whose operators share the same T, S, and R contract.
func NewOperatorRegistry[T GroveCustomResourceType, S any, R any]() OperatorRegistry[T, S, R] {
	return &_registry[T, S, R]{
		operators:                   make(map[Kind]Operator[T, S, R]),
		replicaScopedKinds:          sets.New[Kind](),
		pcsReplicaResourceObservers: make(map[Kind]PCSReplicaResourceObserver),
	}
}

// Register registers an operator with its associated kind in the registry.
func (r *_registry[T, S, R]) Register(kind Kind, operator Operator[T, S, R], opts ...RegisterOption) {
	var options registrationOptions
	for _, opt := range opts {
		opt(&options)
	}
	r.operators[kind] = operator
	delete(r.pcsReplicaResourceObservers, kind)
	if observer, ok := operator.(PCSReplicaResourceObserver); ok {
		r.pcsReplicaResourceObservers[kind] = observer
	}
	if options.replicaScoped {
		r.replicaScopedKinds.Insert(kind)
	}
}

// GetOperator gets the operator associated with a kind from the registry.
func (r *_registry[T, S, R]) GetOperator(kind Kind) (Operator[T, S, R], error) {
	operator, ok := r.operators[kind]
	if !ok {
		return nil, fmt.Errorf("operator for kind %s not found", kind)
	}
	return operator, nil
}

// GetAllOperators gets all operators registered.
func (r *_registry[T, S, R]) GetAllOperators() map[Kind]Operator[T, S, R] {
	return r.operators
}

// ReplicaScopedKinds returns the kinds whose operators were registered as managing replica-scoped resources.
func (r *_registry[T, S, R]) ReplicaScopedKinds() sets.Set[Kind] {
	return r.replicaScopedKinds.Clone()
}

// ReplicaIndicesWithRemainingResources returns the sorted union of PCS replica
// indices reported by the registered observers.
//
//   - Every replica-scoped operator must have an observer before any observer is called.
//   - An empty request invokes no observers.
//   - Observer errors and unrequested indices cause the entire result to be discarded.
func (r *_registry[T, S, R]) ReplicaIndicesWithRemainingResources(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndices []int) ([]int, error) {
	for kind := range r.replicaScopedKinds {
		if _, exists := r.pcsReplicaResourceObservers[kind]; !exists {
			return nil, groveerr.New(errCodePCSReplicaResourceObserverMissing, OperationObservePCSReplicaResources,
				fmt.Sprintf("replica-scoped component %s does not implement PCSReplicaResourceObserver", kind))
		}
	}
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	requestedPCSReplicaIndices := sets.New(pcsReplicaIndices...)
	remainingPCSReplicaIndices := sets.New[int]()
	for kind, observer := range r.pcsReplicaResourceObservers {
		pcsReplicaIndicesWithRemainingResources, err := observer.ReplicaIndicesWithRemainingResources(
			ctx, pcs, pcsReplicaIndices,
		)
		if err != nil {
			return nil, groveerr.WrapError(err, errCodeObservePCSReplicaResources, OperationObservePCSReplicaResources,
				fmt.Sprintf("failed to observe resources for component %s of PodCliqueSet %s/%s", kind, pcs.Namespace, pcs.Name))
		}
		for _, pcsReplicaIndex := range pcsReplicaIndicesWithRemainingResources {
			if !requestedPCSReplicaIndices.Has(pcsReplicaIndex) {
				return nil, groveerr.New(errCodeInvalidPCSReplicaResourceObservation, OperationObservePCSReplicaResources,
					fmt.Sprintf("component %s reported unrequested PCS replica index %d for PodCliqueSet %s/%s", kind, pcsReplicaIndex, pcs.Namespace, pcs.Name))
			}
			remainingPCSReplicaIndices.Insert(pcsReplicaIndex)
		}
	}
	return sets.List(remainingPCSReplicaIndices), nil
}
