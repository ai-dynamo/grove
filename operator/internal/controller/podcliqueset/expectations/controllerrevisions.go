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

package expectations

import (
	"fmt"
	"sync"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// ControllerRevisions tracks a ControllerRevision creation or renumbering that must appear in the informer
// cache before PodCliqueSet reconciliation proceeds. Its zero value is ready to use.
// It is safe for concurrent use and must not be copied after first use.
type ControllerRevisions struct {
	expectations sync.Map
}

// controllerRevisionExpectation is an immutable snapshot. Pointer identity prevents acknowledging an older
// snapshot from clearing a newer Record.
type controllerRevisionExpectation struct {
	revisionName   string
	revisionUID    types.UID
	revisionNumber int64
}

// Record stores the ControllerRevision name, UID, and revision number that must be observed through the
// informer cache.
func (e *ControllerRevisions) Record(pcsObjectMeta metav1.ObjectMeta, revisionName string, revisionUID types.UID, revisionNumber int64) {
	e.expectations.Store(controllerRevisionExpectationKey(pcsObjectMeta.Namespace, pcsObjectMeta.Name, pcsObjectMeta.UID), &controllerRevisionExpectation{
		revisionName:   revisionName,
		revisionUID:    revisionUID,
		revisionNumber: revisionNumber,
	})
}

func controllerRevisionExpectationKey(namespace, name string, uid types.UID) string {
	return fmt.Sprintf("%s/%s/%s", namespace, name, uid)
}

// ClearIfSatisfied reports whether no expectation exists or the cached controllerRevisions contain the
// expected revision at or above its recorded revision number.
// A matching expectation is removed only if no newer Record has replaced it.
func (e *ControllerRevisions) ClearIfSatisfied(pcsObjectMeta metav1.ObjectMeta, controllerRevisions []appsv1.ControllerRevision) bool {
	key := controllerRevisionExpectationKey(pcsObjectMeta.Namespace, pcsObjectMeta.Name, pcsObjectMeta.UID)
	stored, found := e.expectations.Load(key)
	if !found {
		return true
	}
	expected := stored.(*controllerRevisionExpectation)
	for i := range controllerRevisions {
		controllerRevision := &controllerRevisions[i]
		if controllerRevision.Name == expected.revisionName && controllerRevision.UID == expected.revisionUID && controllerRevision.Revision >= expected.revisionNumber {
			return e.expectations.CompareAndDelete(key, stored)
		}
	}
	return false
}

// ObserveDeletion clears a pending expectation when the expected ControllerRevision itself is deleted before
// it was observed through the informer cache, preventing a stale expectation from blocking recreation.
func (e *ControllerRevisions) ObserveDeletion(pcsNamespace, pcsName string, pcsUID types.UID, revisionName string, revisionUID types.UID) {
	key := controllerRevisionExpectationKey(pcsNamespace, pcsName, pcsUID)
	stored, found := e.expectations.Load(key)
	if !found {
		return
	}
	expected := stored.(*controllerRevisionExpectation)
	if expected.revisionName == revisionName && expected.revisionUID == revisionUID {
		e.expectations.CompareAndDelete(key, stored)
	}
}

// Forget removes any pending ControllerRevision expectation for the PodCliqueSet.
func (e *ControllerRevisions) Forget(pcsObjectMeta metav1.ObjectMeta) {
	e.expectations.Delete(controllerRevisionExpectationKey(pcsObjectMeta.Namespace, pcsObjectMeta.Name, pcsObjectMeta.UID))
}
