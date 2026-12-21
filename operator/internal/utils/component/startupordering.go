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

package component

import (
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
)

// StartupOrdering is what one CliqueStartupType means for the cliques of a PodCliqueSet. The controllers and
// the validating webhook ask it instead of comparing against the CliqueStartupType constants, so that adding a
// startup type means implementing this interface and returning it from StartupOrderingFor.
type StartupOrdering interface {
	// DependencyNames returns the names of the cliques that the clique at cliqueIndex starts after.
	// cliqueIndex must be a valid index into cliques.
	DependencyNames(cliques []*grovecorev1beta1.PodCliqueTemplateSpec, cliqueIndex int) []string
	// FixesCliqueOrder reports whether the position of a clique in the template is part of the startup order.
	FixesCliqueOrder() bool
	// ReadsStartsAfter reports whether spec.startsAfter of a clique is used.
	ReadsStartsAfter() bool
}

// StartupOrderingFor returns the StartupOrdering of the given startup type. An unset or unknown type has no
// ordering, the same as CliqueStartupTypeAnyOrder. Callers that must reject such a type check for it themselves.
func StartupOrderingFor(startupType *grovecorev1beta1.CliqueStartupType) StartupOrdering {
	if startupType == nil {
		return anyOrderStartup{}
	}
	switch *startupType {
	case grovecorev1beta1.CliqueStartupTypeInOrder:
		return inOrderStartup{}
	case grovecorev1beta1.CliqueStartupTypeExplicit:
		return explicitStartup{}
	default:
		return anyOrderStartup{}
	}
}

// anyOrderStartup is the StartupOrdering of CliqueStartupTypeAnyOrder: cliques start independently.
type anyOrderStartup struct{}

func (anyOrderStartup) DependencyNames([]*grovecorev1beta1.PodCliqueTemplateSpec, int) []string {
	return nil
}

func (anyOrderStartup) FixesCliqueOrder() bool { return false }

func (anyOrderStartup) ReadsStartsAfter() bool { return false }

// inOrderStartup is the StartupOrdering of CliqueStartupTypeInOrder: each clique starts after the one that
// precedes it in the template.
type inOrderStartup struct{}

func (inOrderStartup) DependencyNames(cliques []*grovecorev1beta1.PodCliqueTemplateSpec, cliqueIndex int) []string {
	if cliqueIndex == 0 {
		return nil
	}
	return []string{cliques[cliqueIndex-1].Name}
}

func (inOrderStartup) FixesCliqueOrder() bool { return true }

func (inOrderStartup) ReadsStartsAfter() bool { return false }

// explicitStartup is the StartupOrdering of CliqueStartupTypeExplicit: each clique starts after the cliques it
// names in spec.startsAfter.
type explicitStartup struct{}

func (explicitStartup) DependencyNames(cliques []*grovecorev1beta1.PodCliqueTemplateSpec, cliqueIndex int) []string {
	return cliques[cliqueIndex].Spec.StartsAfter
}

func (explicitStartup) FixesCliqueOrder() bool { return true }

func (explicitStartup) ReadsStartsAfter() bool { return true }
