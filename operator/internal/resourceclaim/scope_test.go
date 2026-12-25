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
	"testing"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	"github.com/stretchr/testify/assert"
)

func TestScope(t *testing.T) {
	all := &grovecorev1beta1.ResourceSharingSpec{Name: "network", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas}
	per := &grovecorev1beta1.ResourceSharingSpec{Name: "gpu", Scope: grovecorev1beta1.ResourceSharingScopePerReplica}

	tests := []struct {
		name              string
		scope             Scope
		selected, skipped *grovecorev1beta1.ResourceSharingSpec
		wantName          string
	}{
		{name: "all replicas", scope: AllReplicas(), selected: all, skipped: per, wantName: "worker-all-network"},
		{name: "replica zero", scope: PerReplica(0), selected: per, skipped: all, wantName: "worker-0-gpu"},
		{name: "replica seven", scope: PerReplica(7), selected: per, skipped: all, wantName: "worker-7-gpu"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.True(t, tt.scope.selects(tt.selected))
			assert.False(t, tt.scope.selects(tt.skipped))
			assert.Equal(t, tt.wantName, tt.scope.claimName("worker", tt.selected))
		})
	}
}
