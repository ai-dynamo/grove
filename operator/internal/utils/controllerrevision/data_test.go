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

package controllerrevision

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
)

func TestEncodeDecodeRevisionDataRoundTrips(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
	config := BuildRevisionConfig(&pcs.Spec.Template)
	identities := &RevisionIdentities{
		PCSGenerationHash: "gen-hash-1",
		PodTemplateHashes: map[string]string{"worker": "tmpl-hash-1"},
	}

	data, err := EncodeRevisionData(config, identities)
	require.NoError(t, err)

	configJSON, err := EncodeRevisionConfig(config)
	require.NoError(t, err)
	identitiesJSON, err := json.Marshal(identities)
	require.NoError(t, err)
	assert.Equal(t, `{"formatVersion":"grove.io/v1beta1","config":`+string(configJSON)+`,"identities":`+string(identitiesJSON)+`}`, string(data))

	decoded, err := DecodeRevisionData(data)
	require.NoError(t, err)
	assert.Equal(t, grovecorev1beta1.SchemeGroupVersion.String(), decoded.FormatVersion)
	assert.Equal(t, *config, decoded.Config)
	assert.Equal(t, *identities, decoded.Identities)
}

func TestDecodeRevisionDataRejectsInvalidPayloads(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
	validConfig := BuildRevisionConfig(&pcs.Spec.Template)
	validIdentities := &RevisionIdentities{
		PCSGenerationHash: "gen-1",
		PodTemplateHashes: map[string]string{"worker": "tmpl-1"},
	}
	validBytes, err := EncodeRevisionData(validConfig, validIdentities)
	require.NoError(t, err)

	tests := []struct {
		name        string
		raw         []byte
		errContains string
	}{
		{
			name:        "unknown formatVersion",
			raw:         []byte(`{"formatVersion":"other/v1","config":{"cliques":[{"name":"worker","podSpec":{},"minAvailable":1}]},"identities":{"pcsGenerationHash":"g1","podTemplateHashes":{"worker":"h1"}}}`),
			errContains: "unsupported PodCliqueSet revision format version",
		},
		{
			name: "trailing garbage bytes",
			raw:  append(slices.Clone(validBytes), []byte(`{}`)...),
		},
		{
			name:        "empty cliques",
			raw:         []byte(`{"formatVersion":"grove.io/v1beta1","config":{"cliques":[]},"identities":{"pcsGenerationHash":"g1","podTemplateHashes":{}}}`),
			errContains: "no cliques",
		},
		{
			name:        "missing pcsGenerationHash",
			raw:         []byte(`{"formatVersion":"grove.io/v1beta1","config":{"cliques":[{"name":"worker","podSpec":{},"minAvailable":1}]},"identities":{"podTemplateHashes":{"worker":"h1"}}}`),
			errContains: "missing pcsGenerationHash",
		},
		{
			name:        "missing clique podTemplateHash",
			raw:         []byte(`{"formatVersion":"grove.io/v1beta1","config":{"cliques":[{"name":"worker","podSpec":{},"minAvailable":1}]},"identities":{"pcsGenerationHash":"g1","podTemplateHashes":{}}}`),
			errContains: "does not match config cliques count",
		},
		{
			name:        "empty clique podTemplateHash",
			raw:         []byte(`{"formatVersion":"grove.io/v1beta1","config":{"cliques":[{"name":"worker","podSpec":{},"minAvailable":1}]},"identities":{"pcsGenerationHash":"g1","podTemplateHashes":{"worker":""}}}`),
			errContains: `missing podTemplateHash for clique "worker"`,
		},
		{
			name:        "extra unknown clique podTemplateHash",
			raw:         []byte(`{"formatVersion":"grove.io/v1beta1","config":{"cliques":[{"name":"worker","podSpec":{},"minAvailable":1}]},"identities":{"pcsGenerationHash":"g1","podTemplateHashes":{"worker":"h1","extra":"h2"}}}`),
			errContains: "does not match config cliques count",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := DecodeRevisionData(tc.raw)
			require.Error(t, err)
			if tc.errContains != "" {
				assert.ErrorContains(t, err, tc.errContains)
			}
		})
	}
}

func TestDecodeRevisionDataToleratesUnknownFields(t *testing.T) {
	t.Parallel()
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("worker", 1, nil).
		Build()
	config := BuildRevisionConfig(&pcs.Spec.Template)
	identities := &RevisionIdentities{
		PCSGenerationHash: "gen-1",
		PodTemplateHashes: map[string]string{"worker": "tmpl-1"},
	}
	data, err := EncodeRevisionData(config, identities)
	require.NoError(t, err)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	raw["futureTopLevel"] = "value"
	raw["config"].(map[string]any)["futureConfigField"] = 42
	raw["identities"].(map[string]any)["futureIdentityField"] = true
	withUnknown, err := json.Marshal(raw)
	require.NoError(t, err)

	decoded, err := DecodeRevisionData(withUnknown)
	require.NoError(t, err)
	assert.Equal(t, *config, decoded.Config)
	assert.Equal(t, *identities, decoded.Identities)
}

func TestBuildAndNormalizeConfigFieldBoundary(t *testing.T) {
	t.Parallel()
	base := BuildRevisionConfig(newRevisionTestTemplate())

	tests := []struct {
		name        string
		edit        func(template *grovecorev1beta1.PodCliqueSetTemplateSpec)
		wantChanged bool
	}{
		{name: "clique order AnyOrder", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.StartupType = new(grovecorev1beta1.CliqueStartupTypeAnyOrder)
			slices.Reverse(tpl.Cliques)
		}},
		{name: "scaling group order", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			slices.Reverse(tpl.PodCliqueScalingGroupConfigs)
		}},
		{name: "nil clique minAvailable equals replicas", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Spec.Replicas = 1
			tpl.Cliques[0].Spec.MinAvailable = nil
		}},
		{name: "nil scaling group minAvailable equals 1", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].MinAvailable = nil
		}},
		{name: "ignored per-clique podSpec.priorityClassName", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Spec.PodSpec.PriorityClassName = "ignored-priority"
		}},
		{name: "clique replicas with explicit minAvailable", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.Replicas = 5
		}},
		{name: "clique autoscaling", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.ScaleConfig = &grovecorev1beta1.AutoScalingConfig{MaxReplicas: 4}
		}},
		{name: "clique rollingUpdate", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].RollingUpdate = &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: new(int32(2))}
		}},
		{name: "termination delay", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.TerminationDelay = &metav1.Duration{Duration: time.Minute}
		}},
		{name: "headless service config", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.HeadlessServiceConfig = &grovecorev1beta1.HeadlessServiceConfig{PublishNotReadyAddresses: false}
		}},
		{name: "scaling group replicas", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].Replicas = new(int32(4))
		}},
		{name: "scaling group annotations", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].Annotations = map[string]string{"key": "value"}
		}},
		{name: "scaling group autoscaling", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].ScaleConfig = &grovecorev1beta1.AutoScalingConfig{MaxReplicas: 5}
		}},
		{name: "scaling group rollingUpdate", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].RollingUpdate = &grovecorev1beta1.RollingUpdateConfiguration{MaxUnavailable: new(int32(1))}
		}},
		{name: "empty vs nil labels and annotations", edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Labels = map[string]string{}
			tpl.Cliques[0].Annotations = map[string]string{}
		}},
		{name: "template priorityClassName", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PriorityClassName = "high"
		}},
		{name: "clique labels", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Labels = map[string]string{"app": "other"}
		}},
		{name: "clique annotations", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Annotations = map[string]string{"rev": "2"}
		}},
		{name: "clique podSpec", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[0].Spec.PodSpec.NodeSelector = map[string]string{"pool": "gpu"}
		}},
		{name: "clique minAvailable", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.MinAvailable = new(int32(2))
		}},
		{name: "clique replicas changes effective minAvailable when minAvailable is nil", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.Cliques[1].Spec.MinAvailable = nil
			tpl.Cliques[1].Spec.Replicas = 3
		}},
		{name: "scaling group minAvailable", wantChanged: true, edit: func(tpl *grovecorev1beta1.PodCliqueSetTemplateSpec) {
			tpl.PodCliqueScalingGroupConfigs[0].MinAvailable = new(int32(2))
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			template := newRevisionTestTemplate()
			tc.edit(template)
			assert.Equal(t, tc.wantChanged, !apiequality.Semantic.DeepEqual(base, BuildRevisionConfig(template)))
		})
	}

	// Input template and slices must not be mutated.
	unsorted := newRevisionTestTemplate()
	slices.Reverse(unsorted.Cliques)
	unsorted.Cliques[0].Spec.PodSpec.PriorityClassName = "per-clique"
	firstBefore := unsorted.Cliques[0].Name
	_ = BuildRevisionConfig(unsorted)
	assert.Equal(t, firstBefore, unsorted.Cliques[0].Name)
	assert.Equal(t, "per-clique", unsorted.Cliques[0].Spec.PodSpec.PriorityClassName)
}

func TestBuildRevisionConfigStartupTypeCliqueOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		startupType *grovecorev1beta1.CliqueStartupType
		wantSorted  bool
	}{
		{name: "nil startup type sorts cliques", startupType: nil, wantSorted: true},
		{name: "AnyOrder sorts cliques", startupType: new(grovecorev1beta1.CliqueStartupTypeAnyOrder), wantSorted: true},
		{name: "InOrder preserves clique order", startupType: new(grovecorev1beta1.CliqueStartupTypeInOrder), wantSorted: false},
		{name: "Explicit preserves clique order", startupType: new(grovecorev1beta1.CliqueStartupTypeExplicit), wantSorted: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			original := newRevisionTestTemplate()
			original.StartupType = tc.startupType
			reversed := newRevisionTestTemplate()
			reversed.StartupType = tc.startupType
			slices.Reverse(reversed.Cliques)

			originalConfig := BuildRevisionConfig(original)
			reversedConfig := BuildRevisionConfig(reversed)
			assert.Equal(t, tc.wantSorted, apiequality.Semantic.DeepEqual(originalConfig, reversedConfig))
			if !tc.wantSorted {
				assert.Equal(t, reversed.Cliques[0].Name, reversedConfig.Cliques[0].Name)

				// Round-tripping through Encode/Decode must preserve the declared clique order.
				hashes := make(map[string]string, len(reversedConfig.Cliques))
				for i := range reversedConfig.Cliques {
					hashes[reversedConfig.Cliques[i].Name] = "h"
				}
				raw, err := EncodeRevisionData(reversedConfig, &RevisionIdentities{
					PCSGenerationHash: "gen-1",
					PodTemplateHashes: hashes,
				})
				require.NoError(t, err)
				decoded, err := DecodeRevisionData(raw)
				require.NoError(t, err)
				assert.Equal(t, reversed.Cliques[0].Name, decoded.Config.Cliques[0].Name)
			}
		})
	}
}

func TestBuildEffectivePodTemplateSpec(t *testing.T) {
	t.Parallel()
	clique := &PodCliqueRevisionConfig{
		Name:        "worker",
		Labels:      map[string]string{"role": "worker"},
		Annotations: map[string]string{"rev": "1"},
	}

	effective := BuildEffectivePodTemplateSpec(clique, "high-priority")
	assert.Equal(t, "high-priority", effective.Spec.PriorityClassName)
	assert.Equal(t, map[string]string{"role": "worker"}, effective.Labels)
	assert.Equal(t, map[string]string{"rev": "1"}, effective.Annotations)

	// Mutating effective output must not mutate source clique config.
	effective.Labels["role"] = "mutated"
	assert.Empty(t, clique.PodSpec.PriorityClassName)
	assert.Equal(t, "worker", clique.Labels["role"])
}

func newRevisionTestTemplate() *grovecorev1beta1.PodCliqueSetTemplateSpec {
	pcs := testutils.NewPodCliqueSetBuilder("test", "default", uuid.NewUUID()).
		WithPodCliqueParameters("leader", 1, nil).
		WithScalingGroupConfig("sg-a", []string{"worker"}, 2, 1).
		WithScalingGroupConfig("sg-b", []string{"worker-b"}, 1, 1).
		Build()
	for _, clique := range pcs.Spec.Template.Cliques {
		clique.Spec.MinAvailable = new(int32(1))
	}
	return &pcs.Spec.Template
}
