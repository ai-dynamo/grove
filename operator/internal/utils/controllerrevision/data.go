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
	"fmt"
	"maps"
	"slices"
	"strings"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// RevisionData is the immutable versioned payload stored in ControllerRevision.Data.
type RevisionData struct {
	// FormatVersion versions the RevisionData JSON schema.
	FormatVersion string `json:"formatVersion"`
	// Config holds the canonical, revision-owned PodCliqueSet configuration.
	Config RevisionConfig `json:"config"`
	// Identities holds the fixed hash identities coupled to Config.
	Identities RevisionIdentities `json:"identities"`
}

// RevisionConfig stores only the roll-relevant PodCliqueSet fields that define a revision
// and must be preserved across rollouts and rollbacks.
type RevisionConfig struct {
	PriorityClassName      string                                `json:"priorityClassName,omitempty"`
	Cliques                []PodCliqueRevisionConfig             `json:"cliques"`
	PodCliqueScalingGroups []PodCliqueScalingGroupRevisionConfig `json:"podCliqueScalingGroups,omitempty"`
}

// PodCliqueRevisionConfig stores the revision-owned fields of one PodCliqueTemplateSpec.
type PodCliqueRevisionConfig struct {
	Name         string            `json:"name"`
	Labels       map[string]string `json:"labels,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	PodSpec      corev1.PodSpec    `json:"podSpec"`
	MinAvailable int32             `json:"minAvailable"`
}

// PodCliqueScalingGroupRevisionConfig stores the revision-owned fields of one PodCliqueScalingGroupConfig.
type PodCliqueScalingGroupRevisionConfig struct {
	Name         string `json:"name"`
	MinAvailable int32  `json:"minAvailable"`
}

// RevisionIdentities holds the immutable hash identities associated with a ControllerRevision.
type RevisionIdentities struct {
	PCSGenerationHash string            `json:"pcsGenerationHash"`
	PodTemplateHashes map[string]string `json:"podTemplateHashes"`
}

// BuildRevisionConfig projects a PodCliqueSetTemplateSpec strictly to its normalized, revision-owned fields.
//
// Cliques are sorted by name only when StartupType is nil or CliqueStartupTypeAnyOrder; InOrder and
// Explicit preserve declared clique order so ControllerRevision.Data reflects the workload's startup
// order. StartupType itself is omitted from RevisionConfig because it is immutable after creation,
// and the validating webhook forbids reordering cliques for any startup type other than AnyOrder.
func BuildRevisionConfig(template *grovecorev1beta1.PodCliqueSetTemplateSpec) *RevisionConfig {
	cfg := RevisionConfig{
		PriorityClassName: template.PriorityClassName,
	}
	if len(template.Cliques) > 0 {
		cfg.Cliques = make([]PodCliqueRevisionConfig, 0, len(template.Cliques))
		for _, clique := range template.Cliques {
			cfg.Cliques = append(cfg.Cliques, PodCliqueRevisionConfig{
				Name:         clique.Name,
				Labels:       maps.Clone(clique.Labels),
				Annotations:  maps.Clone(clique.Annotations),
				PodSpec:      *clique.Spec.PodSpec.DeepCopy(),
				MinAvailable: ptr.Deref(clique.Spec.MinAvailable, clique.Spec.Replicas),
			})
		}
		if template.StartupType == nil || *template.StartupType == grovecorev1beta1.CliqueStartupTypeAnyOrder {
			slices.SortFunc(cfg.Cliques, func(a, b PodCliqueRevisionConfig) int {
				return strings.Compare(a.Name, b.Name)
			})
		}
	}
	if len(template.PodCliqueScalingGroupConfigs) > 0 {
		cfg.PodCliqueScalingGroups = make([]PodCliqueScalingGroupRevisionConfig, 0, len(template.PodCliqueScalingGroupConfigs))
		for i := range template.PodCliqueScalingGroupConfigs {
			pcsg := &template.PodCliqueScalingGroupConfigs[i]
			cfg.PodCliqueScalingGroups = append(cfg.PodCliqueScalingGroups, PodCliqueScalingGroupRevisionConfig{
				Name:         pcsg.Name,
				MinAvailable: ptr.Deref(pcsg.MinAvailable, int32(1)),
			})
		}
	}
	return normalizeConfig(&cfg)
}

// normalizeConfig returns a canonical deep copy of config for deterministic encoding and semantic comparison.
// Clique slice order is preserved as supplied (see BuildRevisionConfig for StartupType-aware sorting),
// PodCliqueScalingGroups are sorted by name, ignored per-clique PodSpec.PriorityClassName is cleared,
// and empty maps and slices are normalized to nil.
func normalizeConfig(config *RevisionConfig) *RevisionConfig {
	normalized := config.deepCopy()
	if len(normalized.Cliques) == 0 {
		normalized.Cliques = nil
	} else {
		for i := range normalized.Cliques {
			normalized.Cliques[i].PodSpec.PriorityClassName = ""
			if len(normalized.Cliques[i].Labels) == 0 {
				normalized.Cliques[i].Labels = nil
			}
			if len(normalized.Cliques[i].Annotations) == 0 {
				normalized.Cliques[i].Annotations = nil
			}
		}
	}
	if len(normalized.PodCliqueScalingGroups) == 0 {
		normalized.PodCliqueScalingGroups = nil
	} else {
		slices.SortFunc(normalized.PodCliqueScalingGroups, func(a, b PodCliqueScalingGroupRevisionConfig) int {
			return strings.Compare(a.Name, b.Name)
		})
	}
	return normalized
}

// deepCopy returns a deep copy of RevisionConfig.
func (c *RevisionConfig) deepCopy() *RevisionConfig {
	out := &RevisionConfig{
		PriorityClassName: c.PriorityClassName,
	}
	if len(c.Cliques) > 0 {
		out.Cliques = make([]PodCliqueRevisionConfig, len(c.Cliques))
		for i := range c.Cliques {
			out.Cliques[i] = PodCliqueRevisionConfig{
				Name:         c.Cliques[i].Name,
				Labels:       maps.Clone(c.Cliques[i].Labels),
				Annotations:  maps.Clone(c.Cliques[i].Annotations),
				PodSpec:      *c.Cliques[i].PodSpec.DeepCopy(),
				MinAvailable: c.Cliques[i].MinAvailable,
			}
		}
	}
	if len(c.PodCliqueScalingGroups) > 0 {
		out.PodCliqueScalingGroups = slices.Clone(c.PodCliqueScalingGroups)
	}
	return out
}

// FindClique returns a pointer to the named PodCliqueRevisionConfig, or nil if not found.
func (c *RevisionConfig) FindClique(name string) *PodCliqueRevisionConfig {
	for i := range c.Cliques {
		if c.Cliques[i].Name == name {
			return &c.Cliques[i]
		}
	}
	return nil
}

// BuildEffectivePodTemplateSpec constructs the canonical per-clique PodTemplateSpec with the PCS
// priorityClassName applied, without mutating clique.
func BuildEffectivePodTemplateSpec(clique *PodCliqueRevisionConfig, priorityClassName string) *corev1.PodTemplateSpec {
	podSpec := *clique.PodSpec.DeepCopy()
	podSpec.PriorityClassName = priorityClassName
	return &corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      maps.Clone(clique.Labels),
			Annotations: maps.Clone(clique.Annotations),
		},
		Spec: podSpec,
	}
}

// EncodeRevisionConfig normalizes config and marshals it to canonical JSON bytes.
// Callers hash these bytes (rather than full RevisionData) to derive the ControllerRevision name
// so retries after a cache miss collide with and reuse the existing revision even if recomputed
// identities would differ.
func EncodeRevisionConfig(config *RevisionConfig) ([]byte, error) {
	normalized := normalizeConfig(config)
	data, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("could not encode PodCliqueSet revision config: %w", err)
	}
	return data, nil
}

// EncodeRevisionData normalizes config, validates identities against config, and marshals the versioned payload.
func EncodeRevisionData(config *RevisionConfig, identities *RevisionIdentities) ([]byte, error) {
	normalized := normalizeConfig(config)
	if err := validateIdentitiesForConfig(normalized, identities); err != nil {
		return nil, fmt.Errorf("invalid PodCliqueSet revision identities: %w", err)
	}
	payload := RevisionData{
		FormatVersion: grovecorev1beta1.SchemeGroupVersion.String(),
		Config:        *normalized,
		Identities:    *identities.deepCopy(),
	}
	data, err := json.Marshal(&payload)
	if err != nil {
		return nil, fmt.Errorf("could not encode PodCliqueSet revision data: %w", err)
	}
	return data, nil
}

// validateIdentitiesForConfig verifies that identities contain a non-empty PCSGenerationHash and an
// exact 1-to-1 map of non-empty PodTemplateHashes matching every clique in config.
func validateIdentitiesForConfig(config *RevisionConfig, identities *RevisionIdentities) error {
	if len(config.Cliques) == 0 {
		return fmt.Errorf("revision config has no cliques")
	}
	if identities.PCSGenerationHash == "" {
		return fmt.Errorf("revision identities missing pcsGenerationHash")
	}
	if len(identities.PodTemplateHashes) != len(config.Cliques) {
		return fmt.Errorf("revision identities podTemplateHashes count (%d) does not match config cliques count (%d)",
			len(identities.PodTemplateHashes), len(config.Cliques))
	}
	for i := range config.Cliques {
		cliqueName := config.Cliques[i].Name
		if cliqueName == "" {
			return fmt.Errorf("revision config contains a clique with an empty name")
		}
		if identities.PodTemplateHashes[cliqueName] == "" {
			return fmt.Errorf("revision identities missing podTemplateHash for clique %q", cliqueName)
		}
	}
	return nil
}

// deepCopy returns a deep copy of RevisionIdentities.
func (r *RevisionIdentities) deepCopy() *RevisionIdentities {
	return &RevisionIdentities{
		PCSGenerationHash: r.PCSGenerationHash,
		PodTemplateHashes: maps.Clone(r.PodTemplateHashes),
	}
}

// DecodeRevisionData decodes and validates a versioned ControllerRevision.Data payload.
//
// Decoding tolerates unknown additive fields for forward compatibility across operator version skew,
// while rejecting wrong formatVersion values, trailing bytes, or incomplete config/identities payloads.
func DecodeRevisionData(data []byte) (*RevisionData, error) {
	var payload RevisionData
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("could not decode PodCliqueSet revision: %w", err)
	}
	if payload.FormatVersion != grovecorev1beta1.SchemeGroupVersion.String() {
		return nil, fmt.Errorf("unsupported PodCliqueSet revision format version %q", payload.FormatVersion)
	}
	payload.Config = *normalizeConfig(&payload.Config)
	if err := validateIdentitiesForConfig(&payload.Config, &payload.Identities); err != nil {
		return nil, fmt.Errorf("invalid PodCliqueSet revision payload: %w", err)
	}
	return &payload, nil
}
