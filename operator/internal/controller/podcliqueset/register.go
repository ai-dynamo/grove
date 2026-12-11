// Copyright 2024 The Grove Authors.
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
	"maps"
	"reflect"

	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	grovectrlutils "github.com/ai-dynamo/grove/operator/internal/controller/utils"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	controllerName = "podcliqueset-controller"
)

// RegisterWithManager registers the PodCliqueSet Reconciler with the manager.
func (r *Reconciler) RegisterWithManager(mgr manager.Manager) error {
	return builder.ControllerManagedBy(mgr).
		Named(controllerName).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: *r.config.ConcurrentSyncs,
		}).
		For(&grovecorev1beta1.PodCliqueSet{}, builder.WithPredicates(podCliqueSetPredicate())).
		Owns(&grovecorev1beta1.PodGangMap{}, builder.WithPredicates(deleteOnlyPredicate())).
		Owns(&groveschedulerv1alpha1.PodGang{}, builder.WithPredicates(deleteOnlyPredicate())).
		// Only UpdateRevision can be reconstructed after a deletion, since it stores spec.template. Any other
		// revision, such as CurrentRevision or the revision that a preserved PodCliqueSet replica runs, stores a
		// template that spec.template no longer holds, so a deleted one is lost. The children of a preserved replica
		// that were built from a lost revision are then left unchanged until an update moves the replica to
		// UpdateRevision.
		Owns(&appsv1.ControllerRevision{}, builder.WithPredicates(r.controllerRevisionPredicate())).
		Watches(
			&grovecorev1beta1.ClusterTopologyBinding{},
			handler.EnqueueRequestsFromMapFunc(mapClusterTopologyToPodCliqueSets(r.client)),
		).
		Watches(
			&grovecorev1beta1.PodClique{},
			handler.EnqueueRequestsFromMapFunc(mapPodCliqueToPodCliqueSet()),
			builder.WithPredicates(podCliquePredicate()),
		).
		Watches(
			&grovecorev1beta1.PodCliqueScalingGroup{},
			handler.EnqueueRequestsFromMapFunc(mapPodCliqueScaleGroupToPodCliqueSet()),
			builder.WithPredicates(podCliqueScalingGroupPredicate()),
		).
		Complete(r)
}

// podCliqueSetPredicate returns a predicate that allows spec changes, label changes and explicit no-op reconcile
// triggers. Labels are included because they are mirrored onto the PodCliqueSet's PodGangs, where a scheduler
// backend may act on them (the Kueue backend's priority class, for example); without a reconcile a label edit
// would only reach them on the next unrelated reconcile.
func podCliqueSetPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(_ event.CreateEvent) bool { return true },
		DeleteFunc: func(_ event.DeleteEvent) bool { return true },
		UpdateFunc: func(updateEvent event.UpdateEvent) bool {
			if updateEvent.ObjectOld == nil || updateEvent.ObjectNew == nil {
				return false
			}
			return hasSpecChanged(updateEvent) ||
				!maps.Equal(updateEvent.ObjectOld.GetLabels(), updateEvent.ObjectNew.GetLabels()) ||
				hasAnnotationChanged(updateEvent.ObjectOld.GetAnnotations(), updateEvent.ObjectNew.GetAnnotations(), constants.AnnotationReconcileTrigger)
		},
		GenericFunc: func(_ event.GenericEvent) bool { return true },
	}
}

// controllerRevisionPredicate triggers a reconcile only on delete events and clears any pending expectation
// for the deleted ControllerRevision so an external deletion cannot block recreation.
func (r *Reconciler) controllerRevisionPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(_ event.CreateEvent) bool { return false },
		DeleteFunc: func(e event.DeleteEvent) bool {
			if e.Object == nil {
				return true
			}
			ownerRef := metav1.GetControllerOf(e.Object)
			if ownerRef != nil && ownerRef.Kind == constants.KindPodCliqueSet {
				r.controllerRevisionExpectations.ObserveDeletion(e.Object.GetNamespace(), ownerRef.Name, ownerRef.UID, e.Object.GetName(), e.Object.GetUID())
			}
			return true
		},
		UpdateFunc:  func(_ event.UpdateEvent) bool { return false },
		GenericFunc: func(_ event.GenericEvent) bool { return false },
	}
}

// deleteOnlyPredicate returns a predicate that triggers a reconcile only on a delete event, so an
// externally deleted owned resource is reconstructed when it can be. Create and update events are the
// reconciler's own writes and are ignored.
func deleteOnlyPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(_ event.CreateEvent) bool { return false },
		DeleteFunc:  func(_ event.DeleteEvent) bool { return true },
		UpdateFunc:  func(_ event.UpdateEvent) bool { return false },
		GenericFunc: func(_ event.GenericEvent) bool { return false },
	}
}

// mapPodCliqueToPodCliqueSet returns a function that maps PodClique events to their parent PodCliqueSet.
func mapPodCliqueToPodCliqueSet() handler.MapFunc {
	return func(_ context.Context, obj client.Object) []reconcile.Request {
		pclq, ok := obj.(*grovecorev1beta1.PodClique)
		if !ok {
			return nil
		}
		pcsName := componentutils.GetPodCliqueSetName(pclq.ObjectMeta)
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: pcsName, Namespace: pclq.Namespace}}}
	}
}

// mapPodCliqueScaleGroupToPodCliqueSet returns a function that maps PCSG events to their parent PodCliqueSet.
func mapPodCliqueScaleGroupToPodCliqueSet() handler.MapFunc {
	return func(_ context.Context, obj client.Object) []reconcile.Request {
		pcsg, ok := obj.(*grovecorev1beta1.PodCliqueScalingGroup)
		if !ok {
			return nil
		}
		pcsName := componentutils.GetPodCliqueSetName(pcsg.ObjectMeta)
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: pcsName, Namespace: pcsg.Namespace}}}
	}
}

// mapClusterTopologyToPodCliqueSets returns a function that maps ClusterTopologyBinding events to PodCliqueSets
// whose explicit topology constraints resolve to this ClusterTopologyBinding.
func mapClusterTopologyToPodCliqueSets(cl client.Client) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		ct, ok := obj.(*grovecorev1beta1.ClusterTopologyBinding)
		if !ok {
			return nil
		}

		pcsList := &grovecorev1beta1.PodCliqueSetList{}
		if err := cl.List(ctx, pcsList); err != nil {
			return nil
		}

		requests := make([]reconcile.Request, 0, len(pcsList.Items))
		for i := range pcsList.Items {
			pcs := &pcsList.Items[i]
			topologyName, err := componentutils.FindExplicitTopologyNameForPodCliqueSet(pcs)
			if err != nil || topologyName != ct.Name {
				continue
			}
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: pcs.Name, Namespace: pcs.Namespace},
			})
		}
		return requests
	}
}

// podCliquePredicate returns a predicate that filters PodClique events based on ownership and changes.
func podCliquePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(_ event.CreateEvent) bool { return false },
		DeleteFunc: func(deleteEvent event.DeleteEvent) bool {
			return grovectrlutils.IsManagedPodClique(deleteEvent.Object, constants.KindPodCliqueSet)
		},
		UpdateFunc: func(updateEvent event.UpdateEvent) bool {
			return grovectrlutils.IsManagedPodClique(updateEvent.ObjectOld, constants.KindPodCliqueSet, constants.KindPodCliqueScalingGroup) &&
				(hasSpecChanged(updateEvent) || hasStatusChanged(updateEvent))
		},
		GenericFunc: func(_ event.GenericEvent) bool { return false },
	}
}

// podCliqueScalingGroupPredicate returns a predicate that filters PCSG events for relevant spec or status changes.
func podCliqueScalingGroupPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(_ event.CreateEvent) bool { return false },
		DeleteFunc: func(_ event.DeleteEvent) bool { return false },
		UpdateFunc: func(updateEvent event.UpdateEvent) bool {
			oldPCSG, okOld := updateEvent.ObjectOld.(*grovecorev1beta1.PodCliqueScalingGroup)
			newPCSG, okNew := updateEvent.ObjectNew.(*grovecorev1beta1.PodCliqueScalingGroup)
			if !okOld || !okNew {
				return false
			}
			return hasSpecChanged(updateEvent) ||
				hasPodCliqueScalingGroupStatusChanged(&oldPCSG.Status, &newPCSG.Status)
		},
		GenericFunc: func(_ event.TypedGenericEvent[client.Object]) bool { return false },
	}
}

// hasSpecChanged checks if the resource generation has changed.
// This ensures that any scale-in/out done for a PodCliqueScalingGroup creates a reconcile event
// for the PodCliqueSet reconciler. This allows PodGangMap component to grow or shrink accordingly.
func hasSpecChanged(updateEvent event.UpdateEvent) bool {
	return updateEvent.ObjectOld.GetGeneration() != updateEvent.ObjectNew.GetGeneration()
}

func hasAnnotationChanged(oldAnnotations, newAnnotations map[string]string, key string) bool {
	oldValue, oldOK := oldAnnotations[key]
	newValue, newOK := newAnnotations[key]
	return oldOK != newOK || oldValue != newValue
}

// hasStatusChanged checks if PodClique status fields have changed.
func hasStatusChanged(updateEvent event.UpdateEvent) bool {
	oldPCLQ, okOld := updateEvent.ObjectOld.(*grovecorev1beta1.PodClique)
	newPCLQ, okNew := updateEvent.ObjectNew.(*grovecorev1beta1.PodClique)
	if !okOld || !okNew {
		return false
	}
	return hasAnyStatusReplicasChanged(oldPCLQ.Status, newPCLQ.Status) ||
		hasPodCliqueHashStatusChanged(oldPCLQ.Status, newPCLQ.Status) ||
		hasUpdateStatusChanged(oldPCLQ.Status.UpdateProgress, newPCLQ.Status.UpdateProgress) ||
		hasMinAvailableBreachedConditionChanged(oldPCLQ.Status.Conditions, newPCLQ.Status.Conditions)
}

// hasAnyStatusReplicasChanged checks if any replica count fields have changed.
func hasAnyStatusReplicasChanged(oldPCLQStatus, newPCLQStatus grovecorev1beta1.PodCliqueStatus) bool {
	return oldPCLQStatus.Replicas != newPCLQStatus.Replicas ||
		oldPCLQStatus.ScheduledReplicas != newPCLQStatus.ScheduledReplicas ||
		oldPCLQStatus.ReadyReplicas != newPCLQStatus.ReadyReplicas ||
		oldPCLQStatus.ScheduleGatedReplicas != newPCLQStatus.ScheduleGatedReplicas ||
		oldPCLQStatus.UpdatedReplicas != newPCLQStatus.UpdatedReplicas
}

func hasPodCliqueHashStatusChanged(oldPCLQStatus, newPCLQStatus grovecorev1beta1.PodCliqueStatus) bool {
	return !stringPointersEqual(oldPCLQStatus.CurrentPodTemplateHash, newPCLQStatus.CurrentPodTemplateHash) ||
		!stringPointersEqual(oldPCLQStatus.CurrentPodCliqueSetGenerationHash, newPCLQStatus.CurrentPodCliqueSetGenerationHash) ||
		oldPCLQStatus.CurrentRevision != newPCLQStatus.CurrentRevision ||
		oldPCLQStatus.UpdateRevision != newPCLQStatus.UpdateRevision
}

// hasMinAvailableBreachedConditionChanged checks if the MinAvailableBreached condition has changed.
func hasMinAvailableBreachedConditionChanged(oldConditions, newConditions []metav1.Condition) bool {
	oldMinAvailableBreachedCond := meta.FindStatusCondition(oldConditions, constants.ConditionTypeMinAvailableBreached)
	newMinAvailableBreachedCond := meta.FindStatusCondition(newConditions, constants.ConditionTypeMinAvailableBreached)
	if utils.OnlyOneIsNil(oldMinAvailableBreachedCond, newMinAvailableBreachedCond) {
		return true
	}
	if oldMinAvailableBreachedCond != nil && newMinAvailableBreachedCond != nil {
		return oldMinAvailableBreachedCond.Status != newMinAvailableBreachedCond.Status
	}
	return false
}

// hasPodCliqueScalingGroupStatusChanged reports whether any reconcile-relevant fields of the PodCliqueScalingGroup status have changed.
func hasPodCliqueScalingGroupStatusChanged(oldPCSGStatus, newPCSGStatus *grovecorev1beta1.PodCliqueScalingGroupStatus) bool {
	return oldPCSGStatus.AvailableReplicas != newPCSGStatus.AvailableReplicas ||
		oldPCSGStatus.UpdatedReplicas != newPCSGStatus.UpdatedReplicas ||
		!stringPointersEqual(oldPCSGStatus.CurrentPodCliqueSetGenerationHash, newPCSGStatus.CurrentPodCliqueSetGenerationHash) ||
		oldPCSGStatus.CurrentRevision != newPCSGStatus.CurrentRevision ||
		oldPCSGStatus.UpdateRevision != newPCSGStatus.UpdateRevision ||
		hasUpdateStatusChanged(oldPCSGStatus.UpdateProgress, newPCSGStatus.UpdateProgress) ||
		hasMinAvailableBreachedConditionChanged(oldPCSGStatus.Conditions, newPCSGStatus.Conditions)
}

// hasUpdateStatusChanged reports whether the update progress has changed between the old and new states.
func hasUpdateStatusChanged(oldProgress, newProgress any) bool {
	return !reflect.DeepEqual(oldProgress, newProgress)
}

// stringPointersEqual reports whether two *string values are equal, treating nil pointers as equal only to other nil pointers.
func stringPointersEqual(oldValue, newValue *string) bool {
	if oldValue == nil || newValue == nil {
		return oldValue == newValue
	}
	return *oldValue == *newValue
}
