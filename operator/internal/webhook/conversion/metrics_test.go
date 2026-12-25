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

package conversion

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

type stubConverter struct {
	err error
}

func (c stubConverter) ConvertObject(context.Context, runtime.Object, runtime.Object) error {
	return c.err
}

func TestInstrumentedConverter(t *testing.T) {
	alpha := &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: "grove.io/v1alpha1"}}
	beta := &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: "grove.io/v1beta1"}}

	for _, tc := range []struct {
		name      string
		src, dst  runtime.Object
		direction string
		err       error
	}{
		{name: "success", src: alpha, dst: beta, direction: "v1alpha1_to_v1beta1"},
		{name: "failure", src: beta, dst: alpha, direction: "v1beta1_to_v1alpha1", err: errors.New("conversion failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := prometheus.Labels{"kind": t.Name(), "direction": tc.direction}
			requests := conversionRequestsTotal.With(labels)
			failures := conversionFailuresTotal.With(labels)
			duration := conversionDurationSeconds.With(labels).(prometheus.Metric)
			observations := func() uint64 {
				t.Helper()
				var m dto.Metric
				require.NoError(t, duration.Write(&m))
				return m.GetHistogram().GetSampleCount()
			}

			requestsBefore := testutil.ToFloat64(requests)
			failuresBefore := testutil.ToFloat64(failures)
			observationsBefore := observations()

			converter := newInstrumentedConverter(t.Name(), stubConverter{err: tc.err})
			err := converter.ConvertObject(t.Context(), tc.src, tc.dst)

			if tc.err != nil {
				assert.Same(t, tc.err, err)
				assert.Equal(t, failuresBefore+1, testutil.ToFloat64(failures))
			} else {
				assert.NoError(t, err)
				assert.Equal(t, failuresBefore, testutil.ToFloat64(failures))
			}
			assert.Equal(t, requestsBefore+1, testutil.ToFloat64(requests))
			assert.Equal(t, observationsBefore+1, observations())
		})
	}
}
