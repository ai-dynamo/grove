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

	grovecorev1alpha1 "github.com/ai-dynamo/grove/operator/api/core/v1alpha1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

// stubConverter is a Converter that records its arguments and returns err.
type stubConverter struct {
	err      error
	calls    int
	src, dst runtime.Object
}

func (s *stubConverter) ConvertObject(_ context.Context, src, dst runtime.Object) error {
	s.calls++
	s.src, s.dst = src, dst
	return s.err
}

// TestInstrumentedConverterRecordsMetrics tests that every conversion is passed to the wrapped converter and
// recorded under its kind and direction. The metrics are package-level, so each case uses its own kind and
// asserts on deltas.
func TestInstrumentedConverterRecordsMetrics(t *testing.T) {
	alpha := &grovecorev1alpha1.PodCliqueSet{TypeMeta: metav1.TypeMeta{APIVersion: grovecorev1alpha1.SchemeGroupVersion.String(), Kind: "PodCliqueSet"}}
	beta := &grovecorev1beta1.PodCliqueSet{TypeMeta: metav1.TypeMeta{APIVersion: grovecorev1beta1.SchemeGroupVersion.String(), Kind: "PodCliqueSet"}}

	tests := []struct {
		name          string
		kind          string
		src, dst      runtime.Object
		convertErr    error
		wantDirection string
		wantFailures  float64
	}{
		{
			name:          "successful conversion increments only the request counter",
			kind:          "MetricsTestSuccess",
			src:           alpha,
			dst:           beta,
			wantDirection: "v1alpha1_to_v1beta1",
		},
		{
			name:          "failing conversion increments both counters and returns the error unchanged",
			kind:          "MetricsTestFailure",
			src:           alpha,
			dst:           beta,
			convertErr:    errors.New("conversion failed"),
			wantDirection: "v1alpha1_to_v1beta1",
			wantFailures:  1,
		},
		{
			name:          "direction follows the source and destination versions",
			kind:          "MetricsTestReverse",
			src:           beta,
			dst:           alpha,
			wantDirection: "v1beta1_to_v1alpha1",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			labels := prometheus.Labels{"kind": tc.kind, "direction": tc.wantDirection}
			requestsBefore := testutil.ToFloat64(conversionRequestsTotal.With(labels))
			failuresBefore := testutil.ToFloat64(conversionFailuresTotal.With(labels))
			durationsBefore := durationObservations(t, labels)
			stub := &stubConverter{err: tc.convertErr}

			err := newInstrumentedConverter(tc.kind, stub).ConvertObject(t.Context(), tc.src, tc.dst)

			// Same rather than ErrorIs: the wrapper must not wrap the error.
			if tc.convertErr != nil {
				assert.Same(t, tc.convertErr, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, 1, stub.calls)
			assert.Same(t, tc.src, stub.src)
			assert.Same(t, tc.dst, stub.dst)
			assert.InDelta(t, 1, testutil.ToFloat64(conversionRequestsTotal.With(labels))-requestsBefore, 0, "requests")
			assert.InDelta(t, tc.wantFailures, testutil.ToFloat64(conversionFailuresTotal.With(labels))-failuresBefore, 0, "failures")
			assert.Equal(t, uint64(1), durationObservations(t, labels)-durationsBefore, "duration observations")
		})
	}
}

// durationObservations returns how many observations grove_conversion_duration_seconds holds for the given
// labels. It reads the registry because testutil.ToFloat64 does not support histograms.
func durationObservations(t *testing.T, labels prometheus.Labels) uint64 {
	t.Helper()
	families, err := ctrlmetrics.Registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "grove_conversion_duration_seconds" {
			continue
		}
		for _, metric := range family.GetMetric() {
			got := prometheus.Labels{}
			for _, label := range metric.GetLabel() {
				got[label.GetName()] = label.GetValue()
			}
			if assert.ObjectsAreEqual(labels, got) {
				return metric.GetHistogram().GetSampleCount()
			}
		}
	}
	return 0
}
