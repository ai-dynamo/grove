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

package resourceclaim

import grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

// Scope selects resource sharing entries and names their claims for one reconciliation pass.
type Scope interface {
	selects(base *grovecorev1beta1.ResourceSharingSpec) bool
	claimName(ownerName string, base *grovecorev1beta1.ResourceSharingSpec) string
}

// AllReplicas selects claims shared by every replica of an owner.
func AllReplicas() Scope {
	return allReplicas{}
}

type allReplicas struct{}

func (allReplicas) selects(base *grovecorev1beta1.ResourceSharingSpec) bool {
	return base.Scope == grovecorev1beta1.ResourceSharingScopeAllReplicas
}

func (allReplicas) claimName(ownerName string, base *grovecorev1beta1.ResourceSharingSpec) string {
	return AllReplicasRCName(ownerName, base.Name)
}

// PerReplica selects claims dedicated to the replica at index.
func PerReplica(index int) Scope {
	return perReplica{index: index}
}

type perReplica struct {
	index int
}

func (perReplica) selects(base *grovecorev1beta1.ResourceSharingSpec) bool {
	return base.Scope == grovecorev1beta1.ResourceSharingScopePerReplica
}

func (s perReplica) claimName(ownerName string, base *grovecorev1beta1.ResourceSharingSpec) string {
	return PerReplicaRCName(ownerName, s.index, base.Name)
}
