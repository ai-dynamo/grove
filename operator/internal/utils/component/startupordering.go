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

	"k8s.io/utils/ptr"
)

// StartupOrdering describes how a PodCliqueSet's startup type affects its cliques.
type StartupOrdering interface {
	// DependencyNames returns the parents of the clique at the given index.
	DependencyNames(cliques []*grovecorev1beta1.PodCliqueTemplateSpec, cliqueIndex int) []string
	// FixesCliqueOrder reports whether admission must reject reordered cliques.
	FixesCliqueOrder() bool
	// ReadsStartsAfter reports whether to use and validate each clique's startsAfter list.
	ReadsStartsAfter() bool
	// CanSortCliques reports whether a revision can safely sort cliques by name.
	CanSortCliques() bool
}

// StartupOrderingFor uses the API default for an unset startup type.
func StartupOrderingFor(startupType *grovecorev1beta1.CliqueStartupType) StartupOrdering {
	switch ptr.Deref(startupType, grovecorev1beta1.CliqueStartupTypeAnyOrder) {
	case grovecorev1beta1.CliqueStartupTypeAnyOrder:
		return unorderedStartup{canSort: true}
	case grovecorev1beta1.CliqueStartupTypeInOrder:
		return inOrderStartup{}
	case grovecorev1beta1.CliqueStartupTypeExplicit:
		return explicitStartup{}
	default:
		// Admission reports unknown values separately. Keep the original order in stored revisions.
		return unorderedStartup{}
	}
}

type unorderedStartup struct {
	canSort bool
}

func (unorderedStartup) DependencyNames([]*grovecorev1beta1.PodCliqueTemplateSpec, int) []string {
	return nil
}

func (unorderedStartup) FixesCliqueOrder() bool { return false }

func (unorderedStartup) ReadsStartsAfter() bool { return false }

func (s unorderedStartup) CanSortCliques() bool { return s.canSort }

type inOrderStartup struct{}

func (inOrderStartup) DependencyNames(cliques []*grovecorev1beta1.PodCliqueTemplateSpec, cliqueIndex int) []string {
	if cliqueIndex == 0 {
		return nil
	}
	return []string{cliques[cliqueIndex-1].Name}
}

func (inOrderStartup) FixesCliqueOrder() bool { return true }

func (inOrderStartup) ReadsStartsAfter() bool { return false }

func (inOrderStartup) CanSortCliques() bool { return false }

type explicitStartup struct{}

func (explicitStartup) DependencyNames(cliques []*grovecorev1beta1.PodCliqueTemplateSpec, cliqueIndex int) []string {
	return cliques[cliqueIndex].Spec.StartsAfter
}

func (explicitStartup) FixesCliqueOrder() bool { return true }

func (explicitStartup) ReadsStartsAfter() bool { return true }

func (explicitStartup) CanSortCliques() bool { return false }
