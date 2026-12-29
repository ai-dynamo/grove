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
	"testing"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	"github.com/stretchr/testify/assert"
)

func TestStartupOrderingFor(t *testing.T) {
	cliques := []*grovecorev1beta1.PodCliqueTemplateSpec{
		{Name: "a"},
		{Name: "b"},
		{Name: "c", Spec: grovecorev1beta1.PodCliqueSpec{StartsAfter: []string{"a"}}},
	}
	for _, tc := range []struct {
		name             string
		startupType      *grovecorev1beta1.CliqueStartupType
		dependencies     []string
		fixesCliqueOrder bool
		readsStartsAfter bool
		canSortCliques   bool
	}{
		{
			name:           "AnyOrder",
			startupType:    new(grovecorev1beta1.CliqueStartupTypeAnyOrder),
			canSortCliques: true,
		},
		{
			name:             "InOrder",
			startupType:      new(grovecorev1beta1.CliqueStartupTypeInOrder),
			dependencies:     []string{"b"},
			fixesCliqueOrder: true,
		},
		{
			name:             "Explicit",
			startupType:      new(grovecorev1beta1.CliqueStartupTypeExplicit),
			dependencies:     []string{"a"},
			fixesCliqueOrder: true,
			readsStartsAfter: true,
		},
		{name: "unset", canSortCliques: true},
		{name: "unknown", startupType: new(grovecorev1beta1.CliqueStartupType("unknown"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ordering := StartupOrderingFor(tc.startupType)
			assert.Equal(t, tc.dependencies, ordering.DependencyNames(cliques, 2))
			assert.Equal(t, tc.fixesCliqueOrder, ordering.FixesCliqueOrder())
			assert.Equal(t, tc.readsStartsAfter, ordering.ReadsStartsAfter())
			assert.Equal(t, tc.canSortCliques, ordering.CanSortCliques())
		})
	}
}
