// Copyright 2025 The Grove Authors.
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

package components

import (
	"testing"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	"github.com/ai-dynamo/grove/operator/internal/expect"
	"github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// TestCreateOperatorRegistry tests creating the operator registry for PodClique reconciler.
func TestCreateOperatorRegistry(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = grovecorev1beta1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)

	t.Run("creates registry with resourceclaim and pod operators", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithScheme(scheme).Build()
		mgr := &mockManager{client: cl, scheme: scheme}
		eventRecorder := record.NewFakeRecorder(10)
		expectationsStore := expect.NewExpectationsStore()
		schedRegistry := &utils.FakeSchedulerRegistry{}

		registry, err := CreateOperatorRegistry(mgr, eventRecorder, expectationsStore, schedRegistry)
		require.NoError(t, err)

		require.NotNil(t, registry)

		// Verify Pod operator is registered
		podOp, err := registry.GetOperator(component.KindPod)
		require.NoError(t, err)
		assert.NotNil(t, podOp)

		// Verify ResourceClaim operator is registered
		rcOp, err := registry.GetOperator(component.KindResourceClaim)
		require.NoError(t, err)
		assert.NotNil(t, rcOp)

		allOps := registry.GetAllOperators()
		assert.Len(t, allOps, 2)
		assert.Contains(t, allOps, component.KindPod)
		assert.Contains(t, allOps, component.KindResourceClaim)
	})
}

// mockManager is a minimal mock implementation for testing
type mockManager struct {
	manager.Manager
	client client.Client
	scheme *runtime.Scheme
}

func (m *mockManager) GetClient() client.Client {
	return m.client
}

func (m *mockManager) GetAPIReader() client.Reader { return m.client }

func (m *mockManager) GetScheme() *runtime.Scheme {
	return m.scheme
}
