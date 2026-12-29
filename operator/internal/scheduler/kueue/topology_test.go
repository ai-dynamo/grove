// /*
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
// */

package kueue

import (
	"context"
	"errors"
	"testing"

	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	testutils "github.com/ai-dynamo/grove/operator/test/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

func TestTopologyGVR(t *testing.T) {
	b := newKueueBackend(testutils.CreateDefaultFakeClient(nil))

	assert.Equal(t, schema.GroupVersionResource{
		Group:    "kueue.x-k8s.io",
		Version:  "v1beta2",
		Resource: "topologies",
	}, b.TopologyGVR())
}

func TestSyncTopologyCreatesKueueTopology(t *testing.T) {
	ctx := context.Background()
	cl := testutils.CreateDefaultFakeClient(nil)
	b := newKueueBackend(cl)
	ct := testClusterTopology()

	require.NoError(t, b.SyncTopology(ctx, cl, ct))

	topology := &kueuev1beta2.Topology{}
	require.NoError(t, cl.Get(ctx, client.ObjectKey{Name: ct.Name}, topology))
	assert.True(t, metav1.IsControlledBy(topology, ct))
	assert.Equal(t, []kueuev1beta2.TopologyLevel{
		{NodeLabel: "topology.ai-dynamo.io/rack"},
		{NodeLabel: "kubernetes.io/hostname"},
	}, topology.Spec.Levels)
}

func TestCheckTopologyDrift(t *testing.T) {
	ctx := context.Background()
	ct := testClusterTopology()
	topology, err := buildKueueTopology(ct, testutils.CreateDefaultFakeClient(nil).Scheme())
	require.NoError(t, err)
	cl := testutils.NewTestClientBuilder().WithObjects(ct, topology).Build()
	b := newKueueBackend(cl)

	inSync, message, _, err := b.CheckTopologyDrift(ctx, ct, grovecorev1beta1.SchedulerTopologyBinding{
		SchedulerName:     string(configv1beta1.SchedulerNameKueue),
		TopologyReference: ct.Name,
	})

	require.NoError(t, err)
	assert.True(t, inSync)
	assert.Empty(t, message)
}

func TestTopologyResourceName(t *testing.T) {
	b := newKueueBackend(testutils.CreateDefaultFakeClient(nil))
	ct := testClusterTopology()

	assert.Equal(t, ct.Name, b.TopologyResourceName(ct))
}

func TestOnTopologyDeleteIsNoOp(t *testing.T) {
	ct := testClusterTopology()
	cl := testutils.NewTestClientBuilder().WithObjects(ct).Build()
	b := newKueueBackend(cl)

	assert.NoError(t, b.OnTopologyDelete(context.Background(), cl, ct))
}

func TestSyncTopologyWhenLevelsUpdated(t *testing.T) {
	ctx := context.Background()
	ct := testClusterTopology()
	existing := testKueueTopology(t, ct.Name, ct, []kueuev1beta2.TopologyLevel{{NodeLabel: "kubernetes.io/hostname"}})
	cl := testutils.NewTestClientBuilder().WithObjects(ct, existing).Build()
	b := newKueueBackend(cl)

	require.NoError(t, b.SyncTopology(ctx, cl, ct))

	topology := &kueuev1beta2.Topology{}
	require.NoError(t, cl.Get(ctx, client.ObjectKey{Name: ct.Name}, topology))
	assert.True(t, metav1.IsControlledBy(topology, ct))
	assert.Equal(t, desiredKueueTopologyLevels(ct), topology.Spec.Levels)
}

func TestSyncTopologyWhenNoChangeRequired(t *testing.T) {
	ctx := context.Background()
	ct := testClusterTopology()
	existing := testKueueTopology(t, ct.Name, ct, desiredKueueTopologyLevels(ct))
	existing.ResourceVersion = "1"
	cl := testutils.NewTestClientBuilder().WithObjects(ct, existing).Build()
	b := newKueueBackend(cl)

	require.NoError(t, b.SyncTopology(ctx, cl, ct))

	topology := &kueuev1beta2.Topology{}
	require.NoError(t, cl.Get(ctx, client.ObjectKey{Name: ct.Name}, topology))
	assert.Equal(t, "1", topology.ResourceVersion, "an unchanged Topology must not be written")
}

func TestSyncTopologyWithUnknownOwner(t *testing.T) {
	ctx := context.Background()
	ct := testClusterTopology()
	otherOwner := testClusterTopology()
	otherOwner.Name = "different-owner"
	existing := testKueueTopology(t, ct.Name, otherOwner, desiredKueueTopologyLevels(ct))
	cl := testutils.NewTestClientBuilder().WithObjects(ct, existing).Build()
	b := newKueueBackend(cl)

	err := b.SyncTopology(ctx, cl, ct)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not owned by")
}

func TestSyncTopologyUsesBackendClientWhenNoneGiven(t *testing.T) {
	ctx := context.Background()
	ct := testClusterTopology()
	cl := testutils.CreateDefaultFakeClient(nil)
	b := newKueueBackend(cl)

	require.NoError(t, b.SyncTopology(ctx, nil, ct))

	topology := &kueuev1beta2.Topology{}
	require.NoError(t, cl.Get(ctx, client.ObjectKey{Name: ct.Name}, topology))
}

func TestSyncTopologyErrors(t *testing.T) {
	tests := []struct {
		name             string
		method           testutils.ClientMethod
		existingTopology func(t *testing.T, ct *grovecorev1beta1.ClusterTopologyBinding) client.Object
	}{
		{
			name:   "GetError",
			method: testutils.ClientMethodGet,
		},
		{
			name:   "CreateError",
			method: testutils.ClientMethodCreate,
		},
		{
			name:   "DeleteError",
			method: testutils.ClientMethodDelete,
			existingTopology: func(t *testing.T, ct *grovecorev1beta1.ClusterTopologyBinding) client.Object {
				return testKueueTopology(t, ct.Name, ct, []kueuev1beta2.TopologyLevel{{NodeLabel: "old-label"}})
			},
		},
		{
			name:   "CreateFailsDuringRecreate",
			method: testutils.ClientMethodCreate,
			existingTopology: func(t *testing.T, ct *grovecorev1beta1.ClusterTopologyBinding) client.Object {
				return testKueueTopology(t, ct.Name, ct, []kueuev1beta2.TopologyLevel{{NodeLabel: "old-label"}})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ct := testClusterTopology()
			objects := []client.Object{ct}
			if tc.existingTopology != nil {
				objects = append(objects, tc.existingTopology(t, ct))
			}
			injectedErr := apierrors.NewInternalError(assert.AnError)
			cl := testutils.NewTestClientBuilder().
				WithObjects(objects...).
				RecordErrorForObjects(tc.method, injectedErr, client.ObjectKey{Name: ct.Name}).
				Build()
			b := newKueueBackend(cl)

			err := b.SyncTopology(context.Background(), cl, ct)
			require.Error(t, err)
			assert.True(t, errors.Is(err, injectedErr))
		})
	}
}

func TestCheckTopologyDrift_Drift(t *testing.T) {
	ctx := context.Background()
	ct := testClusterTopology()
	existing := testKueueTopology(t, ct.Name, ct, []kueuev1beta2.TopologyLevel{{NodeLabel: "kubernetes.io/hostname"}})
	existing.Generation = 3
	cl := testutils.NewTestClientBuilder().WithObjects(ct, existing).Build()
	b := newKueueBackend(cl)

	inSync, message, generation, err := b.CheckTopologyDrift(ctx, ct, kueueTopologyBinding(ct.Name))

	require.NoError(t, err)
	assert.False(t, inSync)
	assert.Contains(t, message, "levels differ")
	assert.Equal(t, int64(3), generation)
}

func TestCheckTopologyDrift_NotFound(t *testing.T) {
	ctx := context.Background()
	ct := testClusterTopology()
	cl := testutils.NewTestClientBuilder().WithObjects(ct).Build()
	b := newKueueBackend(cl)

	inSync, message, _, err := b.CheckTopologyDrift(ctx, ct, kueueTopologyBinding(ct.Name))

	require.NoError(t, err)
	assert.False(t, inSync)
	assert.Contains(t, message, "not found")
}

func TestCheckTopologyDriftErrors(t *testing.T) {
	ct := testClusterTopology()
	injectedErr := apierrors.NewInternalError(assert.AnError)
	cl := testutils.NewTestClientBuilder().
		WithObjects(ct).
		RecordErrorForObjects(testutils.ClientMethodGet, injectedErr, client.ObjectKey{Name: ct.Name}).
		Build()
	b := newKueueBackend(cl)

	_, _, _, err := b.CheckTopologyDrift(context.Background(), ct, kueueTopologyBinding(ct.Name))

	require.Error(t, err)
	assert.True(t, errors.Is(err, injectedErr))
}

func TestIsKueueTopologyChanged(t *testing.T) {
	levels := func(labels ...string) *kueuev1beta2.Topology {
		topology := &kueuev1beta2.Topology{}
		for _, label := range labels {
			topology.Spec.Levels = append(topology.Spec.Levels, kueuev1beta2.TopologyLevel{NodeLabel: label})
		}
		return topology
	}

	tests := []struct {
		name    string
		old     *kueuev1beta2.Topology
		new     *kueuev1beta2.Topology
		changed bool
	}{
		{name: "same levels", old: levels("rack", "host"), new: levels("rack", "host"), changed: false},
		{name: "different order", old: levels("rack", "host"), new: levels("host", "rack"), changed: true},
		{name: "level added", old: levels("host"), new: levels("rack", "host"), changed: true},
		{name: "level removed", old: levels("rack", "host"), new: levels("host"), changed: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.changed, isKueueTopologyChanged(tc.old, tc.new))
		})
	}
}

func testKueueTopology(t *testing.T, name string, owner *grovecorev1beta1.ClusterTopologyBinding, levels []kueuev1beta2.TopologyLevel) *kueuev1beta2.Topology {
	t.Helper()
	topology, err := buildKueueTopology(owner, testutils.CreateDefaultFakeClient(nil).Scheme())
	require.NoError(t, err)
	topology.Name = name
	topology.Spec.Levels = levels
	return topology
}

func kueueTopologyBinding(name string) grovecorev1beta1.SchedulerTopologyBinding {
	return grovecorev1beta1.SchedulerTopologyBinding{
		SchedulerName:     string(configv1beta1.SchedulerNameKueue),
		TopologyReference: name,
	}
}

func newKueueBackend(cl client.Client) scheduler.TopologyAwareBackend {
	recorder := record.NewFakeRecorder(10)
	profile := configv1beta1.SchedulerProfile{Name: configv1beta1.SchedulerNameKueue}
	b := New(cl, cl.Scheme(), recorder, profile)
	return b.(scheduler.TopologyAwareBackend)
}

func testClusterTopology() *grovecorev1beta1.ClusterTopologyBinding {
	return &grovecorev1beta1.ClusterTopologyBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: "grove-kind-topology",
			UID:  uuid.NewUUID(),
		},
		Spec: grovecorev1beta1.ClusterTopologyBindingSpec{
			Levels: []grovecorev1beta1.TopologyLevel{
				{Domain: grovecorev1beta1.TopologyDomainRack, Key: "topology.ai-dynamo.io/rack"},
				{Domain: grovecorev1beta1.TopologyDomainHost, Key: "kubernetes.io/hostname"},
			},
		},
	}
}
