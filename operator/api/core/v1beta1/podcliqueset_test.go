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
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodCliqueSetReplicaUpdateProgressDeepCopy(t *testing.T) {
	sourceCleanupCompletedAt := metav1.Now()
	canceledAt := metav1.Now()
	cancellationMessage := "replica-count reduction selected the replacement target"
	original := &PodCliqueSetReplicaUpdateProgress{
		Replacement: &PodCliqueSetReplicaReplacementProgress{
			TargetReplicaIndex:          3,
			RetiredSourceReplicaIndices: []int32{1, 2},
			SourceCleanupCompletedAt:    &sourceCleanupCompletedAt,
			CanceledAt:                  &canceledAt,
			CancellationMessage:         &cancellationMessage,
		},
	}

	copied := original.DeepCopy()
	copied.Replacement.TargetReplicaIndex = 5
	copied.Replacement.RetiredSourceReplicaIndices[0] = 9
	copied.Replacement.SourceCleanupCompletedAt.Time = copied.Replacement.SourceCleanupCompletedAt.AddDate(0, 0, 1)
	copied.Replacement.CanceledAt.Time = copied.Replacement.CanceledAt.AddDate(0, 0, 1)
	*copied.Replacement.CancellationMessage = "changed"

	assert.Equal(t, int32(3), original.Replacement.TargetReplicaIndex)
	assert.Equal(t, []int32{1, 2}, original.Replacement.RetiredSourceReplicaIndices)
	assert.Equal(t, sourceCleanupCompletedAt, *original.Replacement.SourceCleanupCompletedAt)
	assert.Equal(t, canceledAt, *original.Replacement.CanceledAt)
	assert.Equal(t, cancellationMessage, *original.Replacement.CancellationMessage)
}

// TestPodCliqueSetUpdateProgressJSON verifies optional status values and the previousGenerationHash JSON name.
func TestPodCliqueSetUpdateProgressJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		progressJSON       string
		wantRecreation     *bool
		wantSchedulingHash *string
		wantPreviousHash   *string
	}{
		{
			name:         "legacy progress omits optional values",
			progressJSON: `{"updateStartedAt":"2026-01-01T00:00:00Z"}`,
		},
		{
			name:           "explicit false is preserved",
			progressJSON:   `{"updateStartedAt":"2026-01-01T00:00:00Z","requiresReplicaRecreation":false}`,
			wantRecreation: new(false),
		},
		{
			name:           "explicit true is preserved",
			progressJSON:   `{"updateStartedAt":"2026-01-01T00:00:00Z","requiresReplicaRecreation":true}`,
			wantRecreation: new(true),
		},
		{
			name:               "empty scheduling hash is preserved",
			progressJSON:       `{"updateStartedAt":"2026-01-01T00:00:00Z","targetSchedulingConfigurationHash":""}`,
			wantSchedulingHash: new(""),
		},
		{
			name:               "current progress preserves scheduling hash",
			progressJSON:       `{"updateStartedAt":"2026-01-01T00:00:00Z","targetSchedulingConfigurationHash":"scheduling-target"}`,
			wantSchedulingHash: new("scheduling-target"),
		},
		{
			name:             "previous generation uses the renamed JSON field",
			progressJSON:     `{"updateStartedAt":"2026-01-01T00:00:00Z","previousGenerationHash":"previous"}`,
			wantPreviousHash: new("previous"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var progress PodCliqueSetUpdateProgress
			require.NoError(t, json.Unmarshal([]byte(tc.progressJSON), &progress))
			assert.Equal(t, tc.wantRecreation, progress.RequiresReplicaRecreation)
			assert.Equal(t, tc.wantSchedulingHash, progress.TargetSchedulingConfigurationHash)
			assert.Equal(t, tc.wantPreviousHash, progress.PreviousGenerationHash)

			data, err := json.Marshal(progress)
			require.NoError(t, err)
			assert.JSONEq(t, tc.progressJSON, string(data))
		})
	}
}

// TestPodCliqueSetUpdateProgressDeepCopy verifies that optional status values do not alias their source.
func TestPodCliqueSetUpdateProgressDeepCopy(t *testing.T) {
	t.Parallel()
	original := &PodCliqueSetUpdateProgress{
		RequiresReplicaRecreation:         new(true),
		TargetSchedulingConfigurationHash: new("target"),
		PreviousGenerationHash:            new("previous"),
	}

	copied := original.DeepCopy()
	require.Equal(t, original, copied)
	*copied.RequiresReplicaRecreation = false
	*copied.TargetSchedulingConfigurationHash = "changed-target"
	*copied.PreviousGenerationHash = "changed-previous"

	assert.Equal(t, new(true), original.RequiresReplicaRecreation)
	assert.Equal(t, new("target"), original.TargetSchedulingConfigurationHash)
	assert.Equal(t, new("previous"), original.PreviousGenerationHash)
}

func TestTopologyConstraintPackDomainHelpers(t *testing.T) {
	tests := []struct {
		name              string
		constraint        *TopologyConstraint
		hasAnyPackDomain  bool
		requiredDomain    TopologyDomain
		preferredDomain   TopologyDomain
		referencedDomains []TopologyDomain
	}{
		{
			name:             "nil constraint",
			hasAnyPackDomain: false,
		},
		{
			name:             "empty pack",
			constraint:       &TopologyConstraint{Pack: &TopologyPackConstraint{}},
			hasAnyPackDomain: false,
		},
		{
			name: "new required domain",
			constraint: &TopologyConstraint{
				Pack: &TopologyPackConstraint{RequiredDomain: TopologyDomainHost},
			},
			hasAnyPackDomain:  true,
			requiredDomain:    TopologyDomainHost,
			referencedDomains: []TopologyDomain{TopologyDomainHost},
		},
		{
			name: "preferred-only domain",
			constraint: &TopologyConstraint{
				Pack: &TopologyPackConstraint{PreferredDomain: TopologyDomainHost},
			},
			hasAnyPackDomain:  true,
			preferredDomain:   TopologyDomainHost,
			referencedDomains: []TopologyDomain{TopologyDomainHost},
		},
		{
			name: "required and preferred domains",
			constraint: &TopologyConstraint{
				Pack: &TopologyPackConstraint{
					RequiredDomain:  TopologyDomainRack,
					PreferredDomain: TopologyDomainHost,
				},
			},
			hasAnyPackDomain:  true,
			requiredDomain:    TopologyDomainRack,
			preferredDomain:   TopologyDomainHost,
			referencedDomains: []TopologyDomain{TopologyDomainRack, TopologyDomainHost},
		},
		{
			name: "matching required and preferred domains are returned once",
			constraint: &TopologyConstraint{
				Pack: &TopologyPackConstraint{
					RequiredDomain:  TopologyDomainHost,
					PreferredDomain: TopologyDomainHost,
				},
			},
			hasAnyPackDomain:  true,
			requiredDomain:    TopologyDomainHost,
			preferredDomain:   TopologyDomainHost,
			referencedDomains: []TopologyDomain{TopologyDomainHost},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.hasAnyPackDomain, tt.constraint.HasAnyPackDomain())
			assert.Equal(t, tt.requiredDomain, tt.constraint.RequiredDomain())
			assert.Equal(t, tt.preferredDomain, tt.constraint.PreferredDomain())
			assert.Equal(t, tt.referencedDomains, tt.constraint.ReferencedDomains())
		})
	}
}
