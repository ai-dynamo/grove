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

package v1beta1

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

func TestPodCliqueSetRuntimeInfoShardSchemeRegistration(t *testing.T) {
	assert.Equal(t, int32(1000), RuntimeInfoShardSize)

	scheme := runtime.NewScheme()
	require.NoError(t, AddToScheme(scheme))

	shardGVK := SchemeGroupVersion.WithKind("PodCliqueSetRuntimeInfoShard")
	listGVK := SchemeGroupVersion.WithKind("PodCliqueSetRuntimeInfoShardList")

	assert.True(t, scheme.Recognizes(shardGVK))
	assert.True(t, scheme.Recognizes(listGVK))

	obj, err := scheme.New(shardGVK)
	require.NoError(t, err)
	assert.IsType(t, &PodCliqueSetRuntimeInfoShard{}, obj)

	listObj, err := scheme.New(listGVK)
	require.NoError(t, err)
	assert.IsType(t, &PodCliqueSetRuntimeInfoShardList{}, listObj)
}

func TestPodCliqueSetRuntimeInfoShardDeepCopy(t *testing.T) {
	orig := &PodCliqueSetRuntimeInfoShard{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-pcs-runtime-shard-0",
			Namespace: "default",
		},
		Spec: PodCliqueSetRuntimeInfoShardSpec{
			ReplicaRuntimeInfos: []PodCliqueSetReplicaRuntimeInfo{
				{Index: 0},
				{Index: 42},
			},
		},
		Status: PodCliqueSetRuntimeInfoShardStatus{
			ReplicaStates: []ReplicaRuntimeState{
				{Index: 0},
				{Index: 999},
			},
		},
	}

	copied := orig.DeepCopy()
	require.Equal(t, orig, copied)

	// Mutating the copy must not affect the original.
	copied.Spec.ReplicaRuntimeInfos[0].Index = 7
	copied.Status.ReplicaStates[0].Index = 8
	assert.Equal(t, int32(0), orig.Spec.ReplicaRuntimeInfos[0].Index)
	assert.Equal(t, int32(0), orig.Status.ReplicaStates[0].Index)

	listOrig := &PodCliqueSetRuntimeInfoShardList{Items: []PodCliqueSetRuntimeInfoShard{*orig}}
	listCopy := listOrig.DeepCopy()
	require.Equal(t, listOrig, listCopy)
	listCopy.Items[0].Name = "other"
	assert.Equal(t, "my-pcs-runtime-shard-0", listOrig.Items[0].Name)
}

// TestPodCliqueSetRuntimeInfoShardSerializedSize guards against a fully populated
// RuntimeInfoShardSize (1,000-replica) shard approaching etcd's 1.5 MiB default
// --max-request-bytes limit. It asserts a stricter 1.0 MiB budget to leave headroom
// for Kubernetes metadata.managedFields and etcd framing, and uses reflection so
// any future fields added to PodCliqueSetReplicaRuntimeInfo or ReplicaRuntimeState
// are automatically populated with worst-case values.
func TestPodCliqueSetRuntimeInfoShardSerializedSize(t *testing.T) {
	const (
		// Reserve 512 KiB of headroom below etcd's 1.5 MiB default limit for
		// metadata.managedFields (which scales with listMapKey entries) and etcd framing.
		maxUnitSerializedBytes = 1 << 20 // 1.0 MiB (1,048,576 bytes)
		shardNo                = int32(99)
	)

	maxDNSLabel := strings.Repeat("a", 63)
	fixedTime := metav1.NewTime(time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))

	specInfos := make([]PodCliqueSetReplicaRuntimeInfo, RuntimeInfoShardSize)
	statusStates := make([]ReplicaRuntimeState, RuntimeInfoShardSize)
	baseIndex := shardNo * RuntimeInfoShardSize
	for i := range RuntimeInfoShardSize {
		replicaIndex := baseIndex + i
		populateWorstCaseEntry(t, reflect.ValueOf(&specInfos[i]).Elem(), replicaIndex, fixedTime)
		populateWorstCaseEntry(t, reflect.ValueOf(&statusStates[i]).Elem(), replicaIndex, fixedTime)
	}

	shard := &PodCliqueSetRuntimeInfoShard{
		TypeMeta: metav1.TypeMeta{
			APIVersion: SchemeGroupVersion.String(),
			Kind:       "PodCliqueSetRuntimeInfoShard",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:              maxDNSLabel + "-runtime-shard-99",
			Namespace:         maxDNSLabel,
			UID:               types.UID("11111111-2222-3333-4444-555555555555"),
			ResourceVersion:   "9999999999",
			Generation:        999999,
			CreationTimestamp: fixedTime,
			Labels: map[string]string{
				"app.kubernetes.io/part-of":    maxDNSLabel,
				"app.kubernetes.io/managed-by": "grove-operator",
				"app.kubernetes.io/component":  "podcliqueset-runtime-info-shard",
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion:         SchemeGroupVersion.String(),
					Kind:               "PodCliqueSet",
					Name:               maxDNSLabel,
					UID:                types.UID("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"),
					Controller:         ptr.To(true),
					BlockOwnerDeletion: ptr.To(true),
				},
			},
		},
		Spec: PodCliqueSetRuntimeInfoShardSpec{
			ReplicaRuntimeInfos: specInfos,
		},
		Status: PodCliqueSetRuntimeInfoShardStatus{
			ReplicaStates: statusStates,
		},
	}

	data, err := json.Marshal(shard)
	require.NoError(t, err)

	t.Logf("PodCliqueSetRuntimeInfoShard (%d entries in Spec and Status) JSON size: %d bytes (%.2f KiB); unit budget: %d bytes (1.00 MiB)",
		RuntimeInfoShardSize, len(data), float64(len(data))/1024.0, maxUnitSerializedBytes)
	assert.Less(t, len(data), maxUnitSerializedBytes,
		"serialized PodCliqueSetRuntimeInfoShard (%d bytes) exceeds 1.0 MiB unit headroom budget below etcd's 1.5 MiB limit", len(data))
}

var metav1TimeType = reflect.TypeOf(metav1.Time{})

// populateWorstCaseEntry populates every exported field of a replica entry struct with
// deterministic worst-case values, setting Index to replicaIndex.
func populateWorstCaseEntry(t *testing.T, v reflect.Value, replicaIndex int32, fixedTime metav1.Time) {
	t.Helper()
	require.Equal(t, reflect.Struct, v.Kind())
	vt := v.Type()
	for i := range vt.NumField() {
		field := vt.Field(i)
		if !field.IsExported() {
			continue
		}
		fv := v.Field(i)
		if field.Name == "Index" && fv.Kind() == reflect.Int32 {
			fv.SetInt(int64(replicaIndex))
			continue
		}
		populateWorstCaseValue(t, fv, fixedTime)
	}
}

// populateWorstCaseValue recursively populates v with deterministic worst-case values so
// newly added fields are automatically reflected in serialized size tests.
func populateWorstCaseValue(t *testing.T, v reflect.Value, fixedTime metav1.Time) {
	t.Helper()
	if v.Type() == metav1TimeType {
		v.Set(reflect.ValueOf(fixedTime))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(strings.Repeat("x", 63))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int8:
		v.SetInt(math.MaxInt8)
	case reflect.Int16:
		v.SetInt(math.MaxInt16)
	case reflect.Int, reflect.Int32:
		v.SetInt(math.MaxInt32)
	case reflect.Int64:
		v.SetInt(math.MaxInt64)
	case reflect.Uint8:
		v.SetUint(math.MaxUint8)
	case reflect.Uint16:
		v.SetUint(math.MaxUint16)
	case reflect.Uint, reflect.Uint32:
		v.SetUint(math.MaxUint32)
	case reflect.Uint64:
		v.SetUint(math.MaxUint64)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(123456.789)
	case reflect.Pointer:
		elem := reflect.New(v.Type().Elem())
		populateWorstCaseValue(t, elem.Elem(), fixedTime)
		v.Set(elem)
	case reflect.Struct:
		vt := v.Type()
		for i := range vt.NumField() {
			if !vt.Field(i).IsExported() {
				continue
			}
			populateWorstCaseValue(t, v.Field(i), fixedTime)
		}
	case reflect.Slice:
		slice := reflect.MakeSlice(v.Type(), 1, 1)
		populateWorstCaseValue(t, slice.Index(0), fixedTime)
		v.Set(slice)
	case reflect.Map:
		m := reflect.MakeMapWithSize(v.Type(), 1)
		k := reflect.New(v.Type().Key()).Elem()
		val := reflect.New(v.Type().Elem()).Elem()
		populateWorstCaseValue(t, k, fixedTime)
		populateWorstCaseValue(t, val, fixedTime)
		m.SetMapIndex(k, val)
		v.Set(m)
	default:
		t.Fatalf("unsupported field kind %s for type %s: update populateWorstCaseValue to account for worst-case serialized size", v.Kind(), v.Type())
	}
}
