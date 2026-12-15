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

package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RuntimeInfoShardSize is the fixed number of PodCliqueSet replica indices stored per
// PodCliqueSetRuntimeInfoShard. Shard N covers replica indices [N*1000, (N+1)*1000 - 1].
const RuntimeInfoShardSize int32 = 1000

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:resource:shortName={pcsris}
// +kubebuilder:printcolumn:name="Owner",type=string,JSONPath=`.metadata.ownerReferences[0].name`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PodCliqueSetRuntimeInfoShard stores sharded per-replica desired metadata and
// controller-maintained runtime state for a contiguous range of PodCliqueSet replica indices.
type PodCliqueSetRuntimeInfoShard struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec holds desired per-replica runtime metadata (extensible for future fields such as
	// revision pinning and deletion cost).
	// +optional
	Spec PodCliqueSetRuntimeInfoShardSpec `json:"spec,omitempty"`
	// Status holds controller-maintained per-replica runtime state (extensible by downstream
	// features such as GREP-0877 in v1beta2).
	// +optional
	Status PodCliqueSetRuntimeInfoShardStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PodCliqueSetRuntimeInfoShardList is a list of PodCliqueSetRuntimeInfoShard resources.
type PodCliqueSetRuntimeInfoShardList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// Items is the list of PodCliqueSetRuntimeInfoShard resources.
	Items []PodCliqueSetRuntimeInfoShard `json:"items"`
}

// PodCliqueSetRuntimeInfoShardSpec defines desired per-replica runtime metadata within a shard.
type PodCliqueSetRuntimeInfoShardSpec struct {
	// ReplicaRuntimeInfos is a sparse list of per-replica metadata keyed by replica index.
	// +listType=map
	// +listMapKey=index
	// +kubebuilder:validation:MaxItems=1000
	// +optional
	ReplicaRuntimeInfos []PodCliqueSetReplicaRuntimeInfo `json:"replicaRuntimeInfos,omitempty"`
}

// PodCliqueSetReplicaRuntimeInfo holds desired runtime metadata for a single PodCliqueSet replica.
type PodCliqueSetReplicaRuntimeInfo struct {
	// Index is the zero-based replica index within the owning PodCliqueSet.
	// +kubebuilder:validation:Minimum=0
	Index int32 `json:"index"`
}

// PodCliqueSetRuntimeInfoShardStatus defines controller-maintained per-replica runtime state within a shard.
type PodCliqueSetRuntimeInfoShardStatus struct {
	// ReplicaStates is a sparse list of per-replica runtime state keyed by replica index.
	// +listType=map
	// +listMapKey=index
	// +kubebuilder:validation:MaxItems=1000
	// +optional
	ReplicaStates []ReplicaRuntimeState `json:"replicaStates,omitempty"`
}

// ReplicaRuntimeState holds controller-maintained runtime state for a single replica index.
type ReplicaRuntimeState struct {
	// Index is the zero-based replica index within the owning PodCliqueSet.
	// +kubebuilder:validation:Minimum=0
	Index int32 `json:"index"`
}
