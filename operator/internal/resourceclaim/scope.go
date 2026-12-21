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

import (
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
)

// Scope handles the resource sharing entries of one ResourceSharingScope. It decides which entries a pass over
// the entries of an owner covers and how their ResourceClaims are named, so that the helpers in this package do
// not compare scopes themselves. Use AllReplicas or PerReplica to get one.
type Scope interface {
	// selects reports whether the entry belongs to this scope.
	selects(base *grovecorev1beta1.ResourceSharingSpec) bool
	// claimName returns the name of the ResourceClaim for an entry that this scope selects.
	claimName(ownerName string, base *grovecorev1beta1.ResourceSharingSpec) string
}

// AllReplicas returns the Scope of the entries whose ResourceClaim is shared by all replicas of the owner.
func AllReplicas() Scope {
	return allReplicasScope{}
}

// PerReplica returns the Scope of the entries that have one ResourceClaim per replica of the owner, for the
// replica at replicaIndex.
func PerReplica(replicaIndex int) Scope {
	return perReplicaScope{replicaIndex: replicaIndex}
}

type allReplicasScope struct{}

func (allReplicasScope) selects(base *grovecorev1beta1.ResourceSharingSpec) bool {
	return base.Scope == grovecorev1beta1.ResourceSharingScopeAllReplicas
}

func (allReplicasScope) claimName(ownerName string, base *grovecorev1beta1.ResourceSharingSpec) string {
	return AllReplicasRCName(ownerName, base.Name)
}

type perReplicaScope struct {
	replicaIndex int
}

func (perReplicaScope) selects(base *grovecorev1beta1.ResourceSharingSpec) bool {
	return base.Scope == grovecorev1beta1.ResourceSharingScopePerReplica
}

func (s perReplicaScope) claimName(ownerName string, base *grovecorev1beta1.ResourceSharingSpec) string {
	return PerReplicaRCName(ownerName, s.replicaIndex, base.Name)
}
