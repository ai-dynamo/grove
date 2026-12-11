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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	testingclock "k8s.io/utils/clock/testing"
)

func TestControllerRevisionsExpectations(t *testing.T) {
	t.Parallel()
	pcsMeta := metav1.ObjectMeta{Namespace: "default", Name: "pcs", UID: types.UID("pcs-uid")}

	t.Run("zero value is satisfied", func(t *testing.T) {
		var exp ControllerRevisions
		assert.True(t, exp.ClearIfSatisfied(pcsMeta, nil))
	})

	t.Run("waits until matching name, UID, and revision number appear", func(t *testing.T) {
		var exp ControllerRevisions
		exp.Record(pcsMeta, "pcs-abc", types.UID("rev-uid"), 2)

		assert.False(t, exp.ClearIfSatisfied(pcsMeta, nil))
		assert.False(t, exp.ClearIfSatisfied(pcsMeta, []appsv1.ControllerRevision{
			{ObjectMeta: metav1.ObjectMeta{Name: "pcs-abc", UID: types.UID("rev-uid")}, Revision: 1},
		}), "older revision number does not satisfy expectation")
		assert.False(t, exp.ClearIfSatisfied(pcsMeta, []appsv1.ControllerRevision{
			{ObjectMeta: metav1.ObjectMeta{Name: "pcs-abc", UID: types.UID("other-uid")}, Revision: 2},
		}), "mismatched UID does not satisfy expectation")

		assert.True(t, exp.ClearIfSatisfied(pcsMeta, []appsv1.ControllerRevision{
			{ObjectMeta: metav1.ObjectMeta{Name: "pcs-abc", UID: types.UID("rev-uid")}, Revision: 2},
		}))
		assert.True(t, exp.ClearIfSatisfied(pcsMeta, nil), "cleared expectation stays satisfied")
	})

	t.Run("ObserveDeletion clears matching expectation only", func(t *testing.T) {
		var exp ControllerRevisions
		exp.Record(pcsMeta, "pcs-abc", types.UID("rev-uid"), 1)

		exp.ObserveDeletion(pcsMeta.Namespace, pcsMeta.Name, pcsMeta.UID, "pcs-other", types.UID("rev-uid"))
		assert.False(t, exp.ClearIfSatisfied(pcsMeta, nil))

		exp.ObserveDeletion(pcsMeta.Namespace, pcsMeta.Name, pcsMeta.UID, "pcs-abc", types.UID("rev-uid"))
		assert.True(t, exp.ClearIfSatisfied(pcsMeta, nil))
	})

	t.Run("Forget removes expectation", func(t *testing.T) {
		var exp ControllerRevisions
		exp.Record(pcsMeta, "pcs-abc", types.UID("rev-uid"), 1)
		exp.Forget(pcsMeta)
		assert.True(t, exp.ClearIfSatisfied(pcsMeta, nil))
	})

	t.Run("expires after TTL to prevent livelock when delete event is missed", func(t *testing.T) {
		fakeClock := testingclock.NewFakeClock(time.Unix(1000, 0).UTC())
		exp := ControllerRevisions{clock: fakeClock}
		exp.Record(pcsMeta, "pcs-abc", types.UID("rev-uid"), 1)

		fakeClock.Step(defaultControllerRevisionExpectationTTL)
		assert.False(t, exp.ClearIfSatisfied(pcsMeta, nil))

		fakeClock.Step(time.Second)
		assert.True(t, exp.ClearIfSatisfied(pcsMeta, nil))
		assert.True(t, exp.ClearIfSatisfied(pcsMeta, nil), "expired expectation is removed")
	})
}
