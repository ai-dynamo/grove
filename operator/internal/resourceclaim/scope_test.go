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
	entries := []*grovecorev1beta1.ResourceSharingSpec{
		{Name: "all", Scope: grovecorev1beta1.ResourceSharingScopeAllReplicas},
		{Name: "per", Scope: grovecorev1beta1.ResourceSharingScopePerReplica},
		{Name: "unknown", Scope: "Unknown"},
		{Name: "unset"},
	}
	tests := []struct {
		name  string
		scope Scope
		// wantClaimNames maps the name of each entry the scope selects to the name of its ResourceClaim.
		wantClaimNames map[string]string
	}{
		{
			name:           "AllReplicas selects AllReplicas entries",
			scope:          AllReplicas(),
			wantClaimNames: map[string]string{"all": "owner-all-all"},
		},
		{
			name:           "PerReplica selects PerReplica entries",
			scope:          PerReplica(3),
			wantClaimNames: map[string]string{"per": "owner-3-per"},
		},
		{
			// Index 0 is a replica like any other and must not be taken for an unset index.
			name:           "PerReplica selects PerReplica entries for the first replica",
			scope:          PerReplica(0),
			wantClaimNames: map[string]string{"per": "owner-0-per"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			claimNames := map[string]string{}
			for _, entry := range entries {
				if tc.scope.selects(entry) {
					claimNames[entry.Name] = tc.scope.claimName("owner", entry)
				}
			}
			assert.Equal(t, tc.wantClaimNames, claimNames)
		})
	}
}
