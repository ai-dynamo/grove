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
	"k8s.io/utils/ptr"
)

func TestStartupOrderingFor(t *testing.T) {
	// StartsAfter differs from the template order, so that InOrder and Explicit give different dependencies.
	cliques := []*grovecorev1beta1.PodCliqueTemplateSpec{
		{Name: "a"},
		{Name: "b"},
		{Name: "c", Spec: grovecorev1beta1.PodCliqueSpec{StartsAfter: []string{"a"}}},
	}
	tests := []struct {
		name        string
		startupType *grovecorev1beta1.CliqueStartupType
		// wantDependencyNames holds the expected dependencies of each clique, by index.
		wantDependencyNames  [][]string
		wantFixesCliqueOrder bool
		wantReadsStartsAfter bool
	}{
		{
			name:                "AnyOrder has no ordering",
			startupType:         ptr.To(grovecorev1beta1.CliqueStartupTypeAnyOrder),
			wantDependencyNames: [][]string{nil, nil, nil},
		},
		{
			name:                 "InOrder starts each clique after the preceding one",
			startupType:          ptr.To(grovecorev1beta1.CliqueStartupTypeInOrder),
			wantDependencyNames:  [][]string{nil, {"a"}, {"b"}},
			wantFixesCliqueOrder: true,
		},
		{
			name:                 "Explicit starts each clique after its declared StartsAfter",
			startupType:          ptr.To(grovecorev1beta1.CliqueStartupTypeExplicit),
			wantDependencyNames:  [][]string{nil, nil, {"a"}},
			wantFixesCliqueOrder: true,
			wantReadsStartsAfter: true,
		},
		{
			name:                "unset type has no ordering",
			wantDependencyNames: [][]string{nil, nil, nil},
		},
		{
			name:                "unknown type has no ordering",
			startupType:         ptr.To(grovecorev1beta1.CliqueStartupType("Unknown")),
			wantDependencyNames: [][]string{nil, nil, nil},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ordering := StartupOrderingFor(tc.startupType)

			for i, want := range tc.wantDependencyNames {
				assert.Equal(t, want, ordering.DependencyNames(cliques, i), "clique %q", cliques[i].Name)
			}
			assert.Equal(t, tc.wantFixesCliqueOrder, ordering.FixesCliqueOrder())
			assert.Equal(t, tc.wantReadsStartsAfter, ordering.ReadsStartsAfter())
		})
	}
}
