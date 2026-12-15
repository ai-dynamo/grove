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
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestPodCliqueSetRuntimeInfoShard_Envtest(t *testing.T) {
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "api", "core", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	require.NoError(t, err, "envtest is required; run via make test-unit")
	t.Cleanup(func() { require.NoError(t, testEnv.Stop()) })

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, grovecorev1beta1.AddToScheme(scheme))

	cl, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err)

	ctx := context.Background()

	// Create an owning PodCliqueSet to verify lazy creation and OwnerReference persistence.
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pcs",
			Namespace: "default",
		},
		Spec: grovecorev1beta1.PodCliqueSetSpec{
			Replicas: 2,
			Template: grovecorev1beta1.PodCliqueSetTemplateSpec{
				Cliques: []*grovecorev1beta1.PodCliqueTemplateSpec{
					{
						Name: "worker",
						Spec: grovecorev1beta1.PodCliqueSpec{
							RoleName: "worker",
							Replicas: 1,
							PodSpec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "app", Image: "busybox"},
								},
							},
						},
					},
				},
			},
		},
	}
	require.NoError(t, cl.Create(ctx, pcs))

	t.Run("lazy creation: creating a PodCliqueSet creates zero shards", func(t *testing.T) {
		shards, err := ListPodCliqueSetRuntimeInfoShardsForPCS(ctx, cl, pcs.ObjectMeta)
		require.NoError(t, err)
		assert.Empty(t, shards)
	})

	t.Run("CRUD, status subresource isolation, OwnerReference, and empty-shard pruning", func(t *testing.T) {
		shard, err := NewPodCliqueSetRuntimeInfoShard(pcs, 0, scheme)
		require.NoError(t, err)
		require.NoError(t, UpsertReplicaRuntimeInfo(shard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 0}))
		require.NoError(t, cl.Create(ctx, shard))

		// Verify OwnerReference persisted on the API server.
		fetched, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)
		require.Len(t, fetched.OwnerReferences, 1)
		assert.Equal(t, pcs.UID, fetched.OwnerReferences[0].UID)
		assert.Equal(t, ptr.To(true), fetched.OwnerReferences[0].Controller)
		assert.Equal(t, ptr.To(true), fetched.OwnerReferences[0].BlockOwnerDeletion)
		assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 0}}, fetched.Spec.ReplicaRuntimeInfos)
		assert.Empty(t, fetched.Status.ReplicaStates)

		// Update /status independently via Status().Update and verify Spec is preserved.
		require.NoError(t, UpsertReplicaRuntimeState(fetched, 0, grovecorev1beta1.ReplicaRuntimeState{Index: 0}))
		require.NoError(t, cl.Status().Update(ctx, fetched))

		afterStatus, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)
		assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 0}}, afterStatus.Spec.ReplicaRuntimeInfos)
		assert.Equal(t, []grovecorev1beta1.ReplicaRuntimeState{{Index: 0}}, afterStatus.Status.ReplicaStates)

		// Update Spec independently and verify Status is preserved.
		require.NoError(t, UpsertReplicaRuntimeInfo(afterStatus, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 1}))
		require.NoError(t, cl.Update(ctx, afterStatus))

		afterSpec, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)
		assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 0}, {Index: 1}}, afterSpec.Spec.ReplicaRuntimeInfos)
		assert.Equal(t, []grovecorev1beta1.ReplicaRuntimeState{{Index: 0}}, afterSpec.Status.ReplicaStates)

		// Clear Spec and Status and prune the now-empty shard.
		DeleteReplicaRuntimeInfo(afterSpec, 0)
		DeleteReplicaRuntimeInfo(afterSpec, 1)
		require.NoError(t, cl.Update(ctx, afterSpec))

		afterSpecClear, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)
		DeleteReplicaRuntimeState(afterSpecClear, 0)
		require.NoError(t, cl.Status().Update(ctx, afterSpecClear))

		finalShard, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)

		// Simulate a stale empty snapshot racing a concurrent write: the ResourceVersion
		// precondition must reject the delete with 409 Conflict and preserve the new entry.
		staleEmpty := finalShard.DeepCopy()
		require.NoError(t, UpsertReplicaRuntimeInfo(finalShard, 0, grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: 5}))
		require.NoError(t, cl.Update(ctx, finalShard))

		deleted, err := DeleteRuntimeInfoShardIfEmpty(ctx, cl, staleEmpty)
		require.Error(t, err)
		assert.True(t, apierrors.IsConflict(err), "expected Conflict for stale empty delete, got: %v", err)
		assert.False(t, deleted)

		// Clear the concurrently added entry and confirm deleting at the current ResourceVersion succeeds.
		reloaded, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)
		assert.Equal(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 5}}, reloaded.Spec.ReplicaRuntimeInfos)
		DeleteReplicaRuntimeInfo(reloaded, 5)
		require.NoError(t, cl.Update(ctx, reloaded))

		finalEmpty, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		require.NoError(t, err)
		deleted, err = DeleteRuntimeInfoShardIfEmpty(ctx, cl, finalEmpty)
		require.NoError(t, err)
		assert.True(t, deleted)

		_, err = GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 0)
		assert.True(t, apierrors.IsNotFound(err))
	})

	t.Run("OpenAPI schema rejects negative and duplicate replica indices", func(t *testing.T) {
		// Negative index in Spec
		negSpecShard, err := NewPodCliqueSetRuntimeInfoShard(pcs, 1, scheme)
		require.NoError(t, err)
		negSpecShard.Spec.ReplicaRuntimeInfos = []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: -1}}
		err = cl.Create(ctx, negSpecShard)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "expected Invalid error for negative spec index, got: %v", err)

		// Duplicate index in Spec
		dupSpecShard, err := NewPodCliqueSetRuntimeInfoShard(pcs, 1, scheme)
		require.NoError(t, err)
		dupSpecShard.Spec.ReplicaRuntimeInfos = []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{{Index: 1000}, {Index: 1000}}
		err = cl.Create(ctx, dupSpecShard)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "expected Invalid error for duplicate spec index, got: %v", err)

		// Create valid shard to test Status validation
		validShard, err := NewPodCliqueSetRuntimeInfoShard(pcs, 1, scheme)
		require.NoError(t, err)
		require.NoError(t, cl.Create(ctx, validShard))
		t.Cleanup(func() { _ = cl.Delete(ctx, validShard) })

		// Negative index in Status
		negStatus := validShard.DeepCopy()
		negStatus.Status.ReplicaStates = []grovecorev1beta1.ReplicaRuntimeState{{Index: -1}}
		err = cl.Status().Update(ctx, negStatus)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "expected Invalid error for negative status index, got: %v", err)

		// Duplicate index in Status
		dupStatus := validShard.DeepCopy()
		dupStatus.Status.ReplicaStates = []grovecorev1beta1.ReplicaRuntimeState{{Index: 1000}, {Index: 1000}}
		err = cl.Status().Update(ctx, dupStatus)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "expected Invalid error for duplicate status index, got: %v", err)

		// Exceeding MaxItems=1000 in Spec
		overLimitSpec := validShard.DeepCopy()
		overLimitSpec.Spec.ReplicaRuntimeInfos = make([]grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo, grovecorev1beta1.RuntimeInfoShardSize+1)
		for i := range overLimitSpec.Spec.ReplicaRuntimeInfos {
			overLimitSpec.Spec.ReplicaRuntimeInfos[i] = grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{Index: int32(i)}
		}
		err = cl.Update(ctx, overLimitSpec)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "expected Invalid error for >1000 spec items, got: %v", err)

		// Exceeding MaxItems=1000 in Status
		overLimitStatus := validShard.DeepCopy()
		overLimitStatus.Status.ReplicaStates = make([]grovecorev1beta1.ReplicaRuntimeState, grovecorev1beta1.RuntimeInfoShardSize+1)
		for i := range overLimitStatus.Status.ReplicaStates {
			overLimitStatus.Status.ReplicaStates[i] = grovecorev1beta1.ReplicaRuntimeState{Index: int32(i)}
		}
		err = cl.Status().Update(ctx, overLimitStatus)
		require.Error(t, err)
		assert.True(t, apierrors.IsInvalid(err), "expected Invalid error for >1000 status items, got: %v", err)
	})

	t.Run("Server-Side Apply merges listMapKey=index entries across independent field managers", func(t *testing.T) {
		shardName := "test-pcs-runtime-shard-2"
		gvk := grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueSetRuntimeInfoShard")

		applyEntry := func(manager string, index int64) {
			u := &unstructured.Unstructured{
				Object: map[string]any{
					"apiVersion": gvk.GroupVersion().String(),
					"kind":       gvk.Kind,
					"metadata": map[string]any{
						"name":      shardName,
						"namespace": "default",
					},
					"spec": map[string]any{
						"replicaRuntimeInfos": []any{
							map[string]any{"index": index},
						},
					},
				},
			}
			require.NoError(t, cl.Patch(ctx, u, client.Apply, client.FieldOwner(manager)))
		}

		applyEntry("manager-a", 2000)
		applyEntry("manager-b", 2001)

		merged, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), 2)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cl.Delete(ctx, merged) })
		assert.ElementsMatch(t, []grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{
			{Index: 2000},
			{Index: 2001},
		}, merged.Spec.ReplicaRuntimeInfos)
	})

	t.Run("full 1000-replica shard persists in etcd and stays below 1.5 MiB including managedFields", func(t *testing.T) {
		const (
			etcdMaxRequestBytes = 1536 * 1024 // 1.5 MiB (1,572,864 bytes), etcd default --max-request-bytes
			shardNo             = int32(99)
		)

		baseIndex := shardNo * grovecorev1beta1.RuntimeInfoShardSize
		shard, err := NewPodCliqueSetRuntimeInfoShard(pcs, shardNo, scheme)
		require.NoError(t, err)

		shard.Spec.ReplicaRuntimeInfos = make([]grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo, grovecorev1beta1.RuntimeInfoShardSize)
		for i := range grovecorev1beta1.RuntimeInfoShardSize {
			shard.Spec.ReplicaRuntimeInfos[i] = grovecorev1beta1.PodCliqueSetReplicaRuntimeInfo{
				Index: baseIndex + i,
			}
		}

		// Persist all 1,000 Spec entries to real envtest etcd.
		require.NoError(t, cl.Create(ctx, shard))
		t.Cleanup(func() { _ = cl.Delete(ctx, shard) })

		// Exercise Server-Side Apply on Spec with a distinct field manager so managedFields
		// tracks per-index listMapKey entries under SSA as well.
		gvk := grovecorev1beta1.SchemeGroupVersion.WithKind("PodCliqueSetRuntimeInfoShard")
		ssaEntries := make([]any, grovecorev1beta1.RuntimeInfoShardSize)
		for i := range grovecorev1beta1.RuntimeInfoShardSize {
			ssaEntries[i] = map[string]any{"index": int64(baseIndex + i)}
		}
		ssaPatch := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": gvk.GroupVersion().String(),
				"kind":       gvk.Kind,
				"metadata": map[string]any{
					"name":      shard.Name,
					"namespace": shard.Namespace,
				},
				"spec": map[string]any{
					"replicaRuntimeInfos": ssaEntries,
				},
			},
		}
		require.NoError(t, cl.Patch(ctx, ssaPatch, client.Apply, client.FieldOwner("ssa-controller"), client.ForceOwnership))

		// Persist all 1,000 Status entries via the /status subresource.
		fetchedForStatus, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), shardNo)
		require.NoError(t, err)
		fetchedForStatus.Status.ReplicaStates = make([]grovecorev1beta1.ReplicaRuntimeState, grovecorev1beta1.RuntimeInfoShardSize)
		for i := range grovecorev1beta1.RuntimeInfoShardSize {
			fetchedForStatus.Status.ReplicaStates[i] = grovecorev1beta1.ReplicaRuntimeState{
				Index: baseIndex + i,
			}
		}
		require.NoError(t, cl.Status().Update(ctx, fetchedForStatus))

		// Fetch back the complete server-side object (including real metadata.managedFields)
		// and verify total serialized JSON size stays strictly below etcd's 1.5 MiB limit.
		fetched, err := GetPodCliqueSetRuntimeInfoShard(ctx, cl, client.ObjectKeyFromObject(pcs), shardNo)
		require.NoError(t, err)
		require.Len(t, fetched.Spec.ReplicaRuntimeInfos, int(grovecorev1beta1.RuntimeInfoShardSize))
		require.Len(t, fetched.Status.ReplicaStates, int(grovecorev1beta1.RuntimeInfoShardSize))
		require.NotEmpty(t, fetched.ManagedFields, "expected kube-apiserver to populate metadata.managedFields")

		fullJSON, err := json.Marshal(fetched)
		require.NoError(t, err)
		managedFieldsJSON, err := json.Marshal(fetched.ManagedFields)
		require.NoError(t, err)

		t.Logf("Envtest full %d-replica shard JSON size: %d bytes (%.2f KiB), of which managedFields: %d bytes (%.2f KiB); etcd limit: %d bytes (1.50 MiB)",
			grovecorev1beta1.RuntimeInfoShardSize,
			len(fullJSON), float64(len(fullJSON))/1024.0,
			len(managedFieldsJSON), float64(len(managedFieldsJSON))/1024.0,
			etcdMaxRequestBytes)
		assert.Less(t, len(fullJSON), etcdMaxRequestBytes,
			"persisted PodCliqueSetRuntimeInfoShard (%d bytes including managedFields) exceeds etcd's 1.5 MiB limit", len(fullJSON))
	})
}
