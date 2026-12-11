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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/clock"
)

// defaultControllerRevisionExpectationTTL bounds how long a pending ControllerRevision expectation can wait
// for informer observation before expiring. This prevents a permanent livelock if a newly created revision is
// deleted before Record executes or across a watch relist without emitting a Delete event.
const defaultControllerRevisionExpectationTTL = 5 * time.Minute

// ControllerRevisions tracks a ControllerRevision creation or renumbering that must appear in the informer
// cache before PodCliqueSet replica planning proceeds. Its zero value is ready to use.
// It is safe for concurrent use and must not be copied after first use.
type ControllerRevisions struct {
	expectations sync.Map
	clock        clock.Clock
}

// Record stores the ControllerRevision name, UID, and revision number that must be observed through the
// informer cache.
func (e *ControllerRevisions) Record(pcsObjectMeta metav1.ObjectMeta, name string, uid types.UID, revisionNumber int64) {
	e.expectations.Store(controllerRevisionExpectationKey(pcsObjectMeta.Namespace, pcsObjectMeta.Name, pcsObjectMeta.UID), &controllerRevisionExpectation{
		name:           name,
		uid:            uid,
		revisionNumber: revisionNumber,
		expiresAt:      e.currentTime().Add(defaultControllerRevisionExpectationTTL),
	})
}

// ClearIfSatisfied reports whether no expectation exists, the expectation has expired, or the cached
// controllerRevisions contain the expected revision at or above its recorded revision number.
// A matching or expired expectation is removed only if no newer Record has replaced it.
func (e *ControllerRevisions) ClearIfSatisfied(pcsObjectMeta metav1.ObjectMeta, controllerRevisions []appsv1.ControllerRevision) bool {
	key := controllerRevisionExpectationKey(pcsObjectMeta.Namespace, pcsObjectMeta.Name, pcsObjectMeta.UID)
	stored, found := e.expectations.Load(key)
	if !found {
		return true
	}
	expected := stored.(*controllerRevisionExpectation)
	if !expected.expiresAt.IsZero() && e.currentTime().After(expected.expiresAt) {
		return e.expectations.CompareAndDelete(key, stored)
	}
	for i := range controllerRevisions {
		controllerRevision := &controllerRevisions[i]
		if controllerRevision.Name == expected.name && controllerRevision.UID == expected.uid && controllerRevision.Revision >= expected.revisionNumber {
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
	if expected.name == revisionName && expected.uid == revisionUID {
		e.expectations.CompareAndDelete(key, stored)
	}
}

// Forget removes any pending ControllerRevision expectation for the PodCliqueSet.
func (e *ControllerRevisions) Forget(pcsObjectMeta metav1.ObjectMeta) {
	e.expectations.Delete(controllerRevisionExpectationKey(pcsObjectMeta.Namespace, pcsObjectMeta.Name, pcsObjectMeta.UID))
}

func (e *ControllerRevisions) currentTime() time.Time {
	if e.clock != nil {
		return e.clock.Now()
	}
	return clock.RealClock{}.Now()
}

// controllerRevisionExpectation is an immutable snapshot. Pointer identity prevents acknowledging an older
// snapshot from clearing a newer Record.
type controllerRevisionExpectation struct {
	name           string
	uid            types.UID
	revisionNumber int64
	expiresAt      time.Time
}

func controllerRevisionExpectationKey(namespace, name string, uid types.UID) string {
	return fmt.Sprintf("%s/%s/%s", namespace, name, uid)
}
