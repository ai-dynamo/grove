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

package validation

import (
	"testing"

	"github.com/ai-dynamo/grove/operator/api/core/crds"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"
)

func TestPodCliqueSetCRDRequiresCliques(t *testing.T) {
	var crd apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.Unmarshal([]byte(crds.PodCliqueSetCRD()), &crd))
	// Both versions share the fields under test. Exercise schema validation without a webhook.
	crd.Spec.Conversion = nil
	testEnv := &envtest.Environment{CRDs: []*apiextensionsv1.CustomResourceDefinition{&crd}}
	cfg, err := testEnv.Start()
	require.NoError(t, err, "envtest is required; run via make test-unit")
	t.Cleanup(func() { require.NoError(t, testEnv.Stop()) })
	c, err := client.New(cfg, client.Options{})
	require.NoError(t, err)

	for _, version := range []string{"v1alpha1", "v1beta1"} {
		t.Run(version, func(t *testing.T) {
			pcs := &unstructured.Unstructured{}
			require.NoError(t, yaml.Unmarshal([]byte(`
kind: PodCliqueSet
metadata:
  name: test
  namespace: default
spec:
  replicas: 1
  template:
    cliques:
    - name: worker
      spec:
        roleName: worker
        replicas: 1
        podSpec:
          containers:
          - name: worker
            image: busybox
`), &pcs.Object))
			pcs.SetAPIVersion("grove.io/" + version)
			require.NoError(t, c.Create(t.Context(), pcs.DeepCopy(), client.DryRunAll))
			require.NoError(t, unstructured.SetNestedSlice(pcs.Object, []any{}, "spec", "template", "cliques"))
			err := c.Create(t.Context(), pcs, client.DryRunAll)
			require.True(t, apierrors.IsInvalid(err), "expected invalid PodCliqueSet, got %v", err)
			require.ErrorContains(t, err, "spec.template.cliques")
		})
	}
}
