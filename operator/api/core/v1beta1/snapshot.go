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

import "k8s.io/apimachinery/pkg/runtime"

// SnapshotStartupPolicy determines how a replica starts while its snapshot is pending.
// +kubebuilder:validation:Enum=Immediate;WaitForCheckpoint
type SnapshotStartupPolicy string

const (
	// SnapshotStartupImmediate allows replicas to start cold while they wait for a snapshot.
	SnapshotStartupImmediate SnapshotStartupPolicy = "Immediate"
	// SnapshotStartupWaitForCheckpoint waits for a ready snapshot before creating restore Pods.
	SnapshotStartupWaitForCheckpoint SnapshotStartupPolicy = "WaitForCheckpoint"
)

// SnapshotPolicy configures capture and restore for a scaling group or a standalone PodClique.
type SnapshotPolicy struct {
	// StartupPolicy controls startup while a snapshot is pending. Defaults to Immediate.
	// +optional
	StartupPolicy SnapshotStartupPolicy `json:"startupPolicy,omitempty"`
	// SnapshotRef names an existing snapshot in the same namespace as the PodCliqueSet.
	// It names a PodGroupSnapshot for a scaling group or a PodSnapshot for a standalone PodClique.
	// If omitted, Grove manages capture automatically.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	SnapshotRef string `json:"snapshotRef,omitempty"`
	// CaptureDeadlineSeconds bounds an automatic capture. If omitted, Grove chooses the deadline.
	// +optional
	// +kubebuilder:validation:Minimum=1
	CaptureDeadlineSeconds *int64 `json:"captureDeadlineSeconds,omitempty"`
}

// PodCliqueSnapshot selects the containers to capture in each Pod of a clique.
type PodCliqueSnapshot struct {
	// SnapshotPolicy is set here for a standalone clique. Scaling group members use their group's policy.
	SnapshotPolicy `json:",inline"`
	// Containers selects the regular containers to capture. Exactly one target is supported.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=1
	Containers []SnapshotContainer `json:"containers"`
	// AdditionalContainers lists regular containers that run during capture without being captured.
	// +optional
	// +listType=set
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	AdditionalContainers []string `json:"additionalContainers,omitempty"`
	// MemberIDs maps this clique's Pod indices to the member IDs of an existing group snapshot.
	// It is valid only when the owning scaling group names a snapshot. The list has one entry
	// per Pod in the clique. Omission uses Grove's group-wide Pod indices.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	MemberIDs []string `json:"memberIDs,omitempty"`
}

// SnapshotContainer configures one capture target.
type SnapshotContainer struct {
	// Name identifies a regular container in the Pod template.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`
	// Settings contains Snapshot's per-container settings, such as checkpointReadinessProbe and
	// lifecycle. Grove takes the container name from Name. Settings must omit name.
	// Snapshot validates the remaining fields.
	// +optional
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	Settings *runtime.RawExtension `json:"settings,omitempty"`
}
