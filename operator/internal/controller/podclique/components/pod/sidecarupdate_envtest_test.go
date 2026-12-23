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

package pod

import (
	"os"
	"testing"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/core/crds"
	grove "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"
)

// TestSidecarPodAPI checks the strategic merge patch against the Pod API.
// envtest has no kubelet, so container status is supplied explicitly.
func TestSidecarPodAPI(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("requires envtest binaries")
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1.AddToScheme(scheme))
	require.NoError(t, grove.AddToScheme(scheme))
	pcsCRD := &apiextensionsv1.CustomResourceDefinition{}
	require.NoError(t, yaml.Unmarshal([]byte(crds.PodCliqueSetCRD()), pcsCRD))
	e := &envtest.Environment{Scheme: scheme, CRDs: []*apiextensionsv1.CustomResourceDefinition{pcsCRD}}
	cfg, err := e.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, e.Stop()) })
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err)

	ss := sidecarSnapshot()
	r := _resource{client: c, apiReader: c}
	ctx := t.Context()
	for _, p := range ss.existingPCLQPods {
		p.UID, p.ResourceVersion = "", ""
		status := p.Status
		require.NoError(t, c.Create(ctx, p))
		p.Status = status
		p.Status.ObservedGeneration = p.Generation
		require.NoError(t, c.Status().Update(ctx, p))
	}

	before := reloadSidecarPod(t, r, ss, 0)
	targetRuntime(ss, updatedRuntime, string(before.UID))
	ss.pcs.UID = ""
	require.NoError(t, c.Create(ctx, ss.pcs))
	ss.pclq.OwnerReferences[0].UID = ss.pcs.UID
	ss.expectedPodTemplateHash = componentutils.ComputePCLQPodTemplateHash(ss.pcs.Spec.Template.Cliques[0], "")
	ss.pclq.Labels[apicommon.LabelPodTemplateHash] = ss.expectedPodTemplateHash
	err = r.reconcileSidecarUpdate(ctx, ss)
	require.True(t, groveerr.IsRequeueAfter(err), "%v", err)
	changed := reloadSidecarPod(t, r, ss, 0)
	require.NotEmpty(t, changed.Annotations[sidecarProgress])
	require.Equal(t, before.UID, changed.UID)
	expected := before.Spec.DeepCopy()
	expected.InitContainers[1].Image = updatedRuntime
	require.Equal(t, *expected, changed.Spec)
	require.Equal(t, before.Labels, changed.Labels)

	changed.Status.ObservedGeneration = changed.Generation
	changed.Status.InitContainerStatuses[0].ImageID = updatedRuntime
	changed.Status.InitContainerStatuses[0].ContainerID = "runtime-2"
	require.NoError(t, c.Status().Update(ctx, changed))
	err = r.reconcileSidecarUpdate(ctx, ss)
	require.True(t, groveerr.IsRequeueAfter(err), "%v", err)
	finished := reloadSidecarPod(t, r, ss, 0)
	require.Empty(t, finished.Annotations[sidecarProgress])
	require.Equal(t, ss.expectedPodTemplateHash, finished.Labels[apicommon.LabelPodTemplateHash])
	require.Equal(t, before.UID, finished.UID)
}
