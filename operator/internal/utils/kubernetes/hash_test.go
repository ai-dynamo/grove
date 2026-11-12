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

package kubernetes

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestComputeHash(t *testing.T) {
	podSpec1 := &corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{"app": "test"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "container-1",
				Image: "image:v1",
			}},
		},
	}
	podSpec2 := &corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{"app": "test"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "container-1",
				Image: "image:v2",
			}},
		},
	}

	hash1 := ComputeHash(podSpec1)
	assert.Equal(t, "9d4767b4889f89769b", hash1)
	assert.Equal(t, hash1, ComputeHash(podSpec1))
	assert.NotEqual(t, hash1, ComputeHash(podSpec2))
	assert.Equal(t, ComputeHash(podSpec1, podSpec2), ComputeHash(podSpec1, podSpec2))
	assert.NotEqual(t, ComputeHash(struct{ Value string }{Value: "one"}), ComputeHash(struct{ Value string }{Value: "two"}))
}

// TestComputeHashWithSalt tests that a hash salt changes every hash and keeps it deterministic.
func TestComputeHashWithSalt(t *testing.T) {
	podSpec := &corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "container-1", Image: "image:v1"}}},
	}
	unsalted := ComputeHash(podSpec)

	hashSalt = "e2e"
	t.Cleanup(func() { hashSalt = "" })

	salted := ComputeHash(podSpec)
	assert.NotEqual(t, unsalted, salted)
	assert.Equal(t, salted, ComputeHash(podSpec))
}
