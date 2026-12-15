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

// Package sync defines the data exchanged between the PodCliqueSet reconciler
// and its component operators during one reconciliation.
package sync

import (
	"time"

	appsv1 "k8s.io/api/apps/v1"
)

// State contains PodCliqueSet component input derived once for the current reconciliation.
// Replica index slices are sorted and contain no duplicates. Replica index slices and ControllerRevisions must not
// be modified by component operators.
type State struct {
	// TargetRevision is the ControllerRevision storing the PodCliqueSet's current spec.template.
	// It is populated by the ControllerRevision component before replica planning runs.
	TargetRevision *appsv1.ControllerRevision
	// ControllerRevisions holds all ControllerRevisions controlled by this PodCliqueSet, loaded once by
	// the ControllerRevision component so downstream components avoid repeated List calls.
	ControllerRevisions []appsv1.ControllerRevision
	// ReplicasPlanned reports whether PodCliqueSetReplica completed replica planning in this reconciliation.
	// When false (for example, after an early StopAndRequeue or error), replica index slices are not populated
	// even when spec.replicas is zero.
	ReplicasPlanned bool
	// ExpectedReplicaIndices identifies the exact PCS replica indices whose managed resources should exist
	// in this reconciliation. It is not the committed replica count. A same-index replacement target is
	// temporarily excluded while its source cleanup is pending.
	ExpectedReplicaIndices []int
	// ScaleOutReplicaIndices identifies expected PCS replica indices being provisioned or recreated.
	// Components may create the managed standalone PodCliques and PodCliqueScalingGroups at these indices.
	ScaleOutReplicaIndices []int
	// ScaleInReplicaIndices identifies PCS replica indices whose managed resources must be removed.
	// It includes ordinary scale-in and replacement-owned cleanup, including retired sources. These
	// reconcile-local cleanup indices are not necessarily recorded in PCS.Status.ScalingProgress.
	ScaleInReplicaIndices []int
}

// Result controls the remaining PCS component synchronization.
// A result is usable only when Sync returns a nil error.
// Resource cleanup is observed separately after synchronization.
// The zero value continues without a retry.
type Result struct {
	// RequeueAfter requests another reconciliation after the given positive duration.
	// Nil means no retry is requested.
	RequeueAfter *time.Duration
	// StopAndRequeue prevents dispatch of subsequent component groups.
	// It requires a non-nil RequeueAfter and does not cancel tasks already running in the current group.
	StopAndRequeue bool
}
