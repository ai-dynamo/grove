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

package common

// Common label keys to be placed on all resources managed by grove operator.
const (
	// LabelAppNameKey is a key of a label which sets the name of the resource.
	LabelAppNameKey = "app.kubernetes.io/name"
	// LabelManagedByKey is a key of a label which sets the operator which manages this resource.
	LabelManagedByKey = "app.kubernetes.io/managed-by"
	// LabelPartOfKey is a key of a label which sets the type of the resource.
	LabelPartOfKey = "app.kubernetes.io/part-of"
	// LabelManagedByValue is the value for LabelManagedByKey
	LabelManagedByValue = "grove-operator"
	// LabelComponentKey is a key for a label that sets the component type on resources provisioned for a PodCliqueSet.
	LabelComponentKey = "app.kubernetes.io/component"
	// LabelPodClique is a key for a label that sets the PodClique name.
	LabelPodClique = "grove.io/podclique"
	// LabelPodGang is a key for a label that sets the PodGang name.
	LabelPodGang = "grove.io/podgang"
	// LabelBasePodGang is a key for a label that sets the base PodGang name for scaled PodGangs.
	// This label is present on scaled PodGangs (beyond MinAvailable) and points to their base PodGang.
	LabelBasePodGang = "grove.io/base-podgang"
	// LabelPodCliqueSetReplicaIndex is a key for a label that sets the replica index of a PodCliqueSet.
	LabelPodCliqueSetReplicaIndex = "grove.io/podcliqueset-replica-index"
	// LabelPodCliqueSetGenerationHash records the PCS generation whose template was applied to a
	// PodClique or PodCliqueScalingGroup. Frozen resources retain their running generation.
	// On PodGangs it records the generation of the PodGangMap entry they were created from.
	LabelPodCliqueSetGenerationHash = "grove.io/podcliqueset-generation-hash"
	// LabelEpoch is set on PodGang resources to record the batch in which the PodGang was created.
	// The value is a monotonic unix-nano integer used as a distinct orderable key. PodGangs created
	// together share the same epoch. Subsequent batches carry strictly greater values.
	LabelEpoch = "grove.io/epoch"
	// LabelPodGangRole is set on PodGang resources to record the role of the PodGangMap entry the
	// PodGang was materialized from. The value is one of Anchor, Tail, or ScaleOut. It lets the role
	// classification survive on the live PodGang and be selected on.
	LabelPodGangRole = "grove.io/podgang-role"
	// LabelPodCliqueScalingGroup is a key for a label that sets the PodCliqueScalingGroup name.
	LabelPodCliqueScalingGroup = "grove.io/podcliquescalinggroup"
	// LabelPodCliqueScalingGroupReplicaIndex is a key for a label that sets the replica index of a PodCliqueScalingGroup within PodCliqueSet.
	LabelPodCliqueScalingGroupReplicaIndex = "grove.io/podcliquescalinggroup-replica-index"
	// LabelPodCliqueScalingGroupPodIndex is a key for a label that sets the index of a pod within a PodCliqueScalingGroup replica.
	LabelPodCliqueScalingGroupPodIndex = "grove.io/podcliquescalinggroup-pod-index"
	// LabelPodCliquePodIndex is a key for a label that sets the index of a pod within its PodClique.
	LabelPodCliquePodIndex = "grove.io/podclique-pod-index"
	// LabelPodTemplateHash is a key for a label that sets the hash of the PodSpec. This label will be set on a PodClique and will be shared by all pods in the PodClique.
	LabelPodTemplateHash = "grove.io/pod-template-hash"
	// LabelPodCliqueSetRevision records the PodCliqueSet ControllerRevision whose template a PodClique or
	// PodCliqueScalingGroup was built from. The label can reference a new revision without replacing Pods when the
	// resource's pod template is unchanged. It is not propagated to Pods because existing Pod labels are not
	// synchronized when only the parent resource's revision changes.
	LabelPodCliqueSetRevision = "grove.io/podcliqueset-revision"
	// LabelSchedulerName is a label on PodGang that indicates which scheduler backend should sync this PodGang.
	LabelSchedulerName = "grove.io/scheduler-name"
)

// Labels for setting component names for all managed resources whose lifecycle
// is managed by grove operator and are provisioned as part of a PodCliqueSet
// These component names will be set against LabelComponentKey label key on
// respective components.
const (
	// LabelComponentNamePodCliqueSetReplicaHeadlessService is the label key representing the component name for a
	// Headless service for a PodCliqueSet replica.
	LabelComponentNamePodCliqueSetReplicaHeadlessService = "pcs-headless-service"
	// LabelComponentNamePodRole is the label key representing the component name for a role that is associated to all
	// Pods that are created for a PodCliqueSet.
	LabelComponentNamePodRole = "pod-role"
	// LabelComponentNamePodRoleBinding is the label key representing the component name for a RoleBinding to a Role
	// that is associated to all Pods that are created for a PodCliqueSet.
	LabelComponentNamePodRoleBinding = "pod-role-binding"
	// LabelComponentNamePodServiceAccount is the label key representing the component name  for a ServiceAccount that
	// is used by all Pods that are created for a PodCliqueSet.
	LabelComponentNamePodServiceAccount = "pod-service-account"
	// LabelComponentNameServiceAccountTokenSecret is the label key representing the component name for a Secret for
	// generating service account token that is used by an init container responsible for enforcing start-up ordering in
	// each Pod for a PodCliqueSet.
	LabelComponentNameServiceAccountTokenSecret = "pod-sa-token-secret"
	// LabelComponentNamePodCliqueScalingGroup is the label key representing the component name for a
	// PodCliqueScalingGroup resource.
	LabelComponentNamePodCliqueScalingGroup = "pcs-podcliquescalinggroup"
	// LabelComponentNameHorizontalPodAutoscaler is the label key representing the component name for
	// a HorizontalPodAutoscaler that is created for every PodClique and/or PodCliqueScalingGroup that has
	// ScaleConfig defined.
	LabelComponentNameHorizontalPodAutoscaler = "pcs-hpa"
	// LabelComponentNamePodGang is the label key representing the component name for a PodGang resource.
	LabelComponentNamePodGang = "podgang"
	// LabelComponentNamePodGangMap is the label key representing the component name for a PodGangMap resource.
	LabelComponentNamePodGangMap = "pcs-podgangmap"
	// LabelComponentNamePodCliqueSetReplicaPodGroup is the label value for the PodGroup a scheduler backend creates for a PodCliqueSet replica.
	LabelComponentNamePodCliqueSetReplicaPodGroup = "pcs-replica-podgroup"
	// LabelComponentNamePodCliqueSetPodClique is the label key representing the component name for a PodClique
	// whose owner is PodCliqueSet. These PodCliques do not belong to any PodCliqueScalingGroup.
	LabelComponentNamePodCliqueSetPodClique = "pcs-podclique"
	// LabelComponentNamePodCliqueScalingGroupPodClique is the label key representing the component name
	// for a PodClique whose owner is a PodCliqueScalingGroup.
	LabelComponentNamePodCliqueScalingGroupPodClique = "pcsg-podclique"
	// LabelComponentNameResourceClaim is the label key representing the component name
	// for a DRA ResourceClaim managed by the resource sharing subsystem.
	LabelComponentNameResourceClaim = "resource-claim"
	// LabelComponentNameControllerRevision identifies ControllerRevision resources managed for a PodCliqueSet.
	LabelComponentNameControllerRevision = "pcs-controller-revision"
)

// GetDefaultLabelsForPodCliqueSetManagedResources gets the default labels for resources managed by PodCliqueSet.
func GetDefaultLabelsForPodCliqueSetManagedResources(pcsName string) map[string]string {
	return map[string]string{
		LabelManagedByKey: LabelManagedByValue,
		LabelPartOfKey:    pcsName,
	}
}
