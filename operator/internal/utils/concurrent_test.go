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

package utils

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/rand"
)

type taskType int

const (
	successful taskType = iota
	panicky
	erroneous
)

type testTaskConfig struct {
	namePrefix string
	numTasks   int
	taskType   taskType
}

func TestRunConcurrentlyAndWait(t *testing.T) {
	testCases := []struct {
		description             string
		taskConfigs             []testTaskConfig
		expectedSuccessfulTasks []string
		expectedFailedTasks     []string
	}{
		{
			description: "All taskConfigs succeed",
			taskConfigs: []testTaskConfig{
				{namePrefix: "task-a", numTasks: 1, taskType: successful},
				{namePrefix: "task-b", numTasks: 1, taskType: successful},
				{namePrefix: "task-c", numTasks: 1, taskType: successful},
			},
			expectedSuccessfulTasks: []string{"task-a-0", "task-b-0", "task-c-0"},
			expectedFailedTasks:     []string{},
		},
		{
			description: "One task panics, others succeed",
			taskConfigs: []testTaskConfig{
				{namePrefix: "task-a", numTasks: 2, taskType: successful},
				{namePrefix: "task-b", numTasks: 1, taskType: panicky},
			},
			expectedSuccessfulTasks: []string{"task-a-0", "task-a-1"},
			expectedFailedTasks:     []string{"task-b-0"},
		},
		{
			description: "One task panics, one errors out and one succeeds",
			taskConfigs: []testTaskConfig{
				{namePrefix: "task-a", numTasks: 1, taskType: successful},
				{namePrefix: "task-b", numTasks: 1, taskType: panicky},
				{namePrefix: "task-c", numTasks: 1, taskType: erroneous},
			},
			expectedSuccessfulTasks: []string{"task-a-0"},
			expectedFailedTasks:     []string{"task-b-0", "task-c-0"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			actualRunResult := RunConcurrentlyAndWait(context.Background(), logr.Discard(), createTasks(tc.taskConfigs))
			assert.Equal(t, tc.expectedSuccessfulTasks, actualRunResult.SuccessfulTasks)
			failedTaskNames := lo.Map(actualRunResult.FailedTasks, func(failedTask FailedTask, _ int) string {
				return failedTask.Name
			})
			assert.Equal(t, tc.expectedFailedTasks, failedTaskNames)
		})
	}
}

func TestRunConcurrentlyWithSlowStart(t *testing.T) {
	testCases := []struct {
		description             string
		taskConfigs             []testTaskConfig
		initialBatchSize        int
		expectedSuccessfulTasks int
		expectedFailedTasks     int
		expectedSkippedTasks    int
	}{
		{
			description: "All taskConfigs succeed",
			taskConfigs: []testTaskConfig{
				{namePrefix: "task-a", numTasks: 3, taskType: successful},
			},
			initialBatchSize:        1,
			expectedSuccessfulTasks: 3,
		},
		{
			description: "One task panics, some succeed and others are skipped",
			taskConfigs: []testTaskConfig{
				{namePrefix: "task-a", numTasks: 1, taskType: successful},
				{namePrefix: "task-b", numTasks: 1, taskType: panicky},
				{namePrefix: "task-c", numTasks: 4, taskType: successful},
			},
			initialBatchSize:        1,
			expectedSuccessfulTasks: 2,
			expectedFailedTasks:     1,
			expectedSkippedTasks:    3,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			tasks := createTasks(tc.taskConfigs)
			actualRunResult := RunConcurrentlyWithSlowStart(context.Background(), logr.Discard(), tc.initialBatchSize, tasks)

			assert.Len(t, actualRunResult.SuccessfulTasks, tc.expectedSuccessfulTasks)
			assert.Len(t, actualRunResult.FailedTasks, tc.expectedFailedTasks)
			assert.Len(t, actualRunResult.SkippedTasks, tc.expectedSkippedTasks)
		})
	}
}

func TestRunConcurrentlyWithBounds(t *testing.T) {
	for _, bound := range []int{2, 1, 0, -3} {
		t.Run(fmt.Sprintf("bound %d", bound), func(t *testing.T) {
			var running, peak atomic.Int32
			tasks := make([]Task, 0, 6)
			for i := range 6 {
				tasks = append(tasks, Task{
					Name: fmt.Sprintf("task-%d", i),
					Fn: func(ctx context.Context) error {
						current := running.Add(1)
						for {
							observed := peak.Load()
							if current <= observed || peak.CompareAndSwap(observed, current) {
								break
							}
						}
						time.Sleep(20 * time.Millisecond)
						running.Add(-1)
						return nil
					},
				})
			}

			result := RunConcurrentlyWithBounds(context.Background(), logr.Discard(), tasks, bound)

			assert.False(t, result.HasErrors())
			assert.Len(t, result.SuccessfulTasks, len(tasks))
			assert.LessOrEqual(t, peak.Load(), int32(max(bound, 1)), "more tasks ran at once than the bound allows")
			if bound >= 1 {
				assert.Equal(t, int32(bound), peak.Load(), "the bound should still allow that many tasks at once")
			}
		})
	}
}

func TestRunConcurrentlyWithSlowStartNonPositiveInitialBatchSize(t *testing.T) {
	for _, initialBatchSize := range []int{0, -1} {
		t.Run(fmt.Sprintf("initialBatchSize %d", initialBatchSize), func(t *testing.T) {
			tasks := createTasks([]testTaskConfig{{namePrefix: "task-a", numTasks: 3, taskType: successful}})

			result := RunConcurrentlyWithSlowStart(context.Background(), logr.Discard(), initialBatchSize, tasks)

			assert.False(t, result.HasErrors())
			assert.Len(t, result.SuccessfulTasks, len(tasks))
			assert.Empty(t, result.SkippedTasks)
		})
	}
}

func createTasks(taskConfigs []testTaskConfig) []Task {
	var tasks []Task
	for _, taskConfig := range taskConfigs {
		tasks = append(tasks, doCreateTasks(taskConfig.taskType, taskConfig.namePrefix, taskConfig.numTasks)...)
	}
	return tasks
}

func doCreateTasks(taskType taskType, namePrefix string, num int) []Task {
	tasks := make([]Task, 0, num)
	for i := 0; i < num; i++ {
		name := fmt.Sprintf("%s-%d", namePrefix, i)
		task := Task{Name: name}
		switch taskType {
		case successful:
			task.Fn = createSuccessfulTaskFn(name)
		case panicky:
			task.Fn = createPanickyTaskFn(name)
		case erroneous:
			task.Fn = createErringTaskFn(name)
		}
		tasks = append(tasks, task)
	}
	return tasks
}

func createSuccessfulTaskFn(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		tick := time.NewTicker(generateRandomDelay())
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				slog.Info("Task completed successfully", "taskName", name)
				return nil
			}
		}
	}
}

func createPanickyTaskFn(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		tick := time.NewTicker(generateRandomDelay())
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				panic(fmt.Sprintf("task %s panicked", name))
			}
		}
	}
}

func createErringTaskFn(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		tick := time.NewTicker(generateRandomDelay())
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				return fmt.Errorf("task %s encountered an error", name)
			}
		}
	}
}

func generateRandomDelay() time.Duration {
	return time.Duration(5+rand.Intn(15)) * time.Millisecond
}

// TestRunResult_GetAggregatedError tests combining multiple task errors into a single error.
func TestRunResult_GetAggregatedError(t *testing.T) {
	result := RunResult{}
	assert.NoError(t, result.GetAggregatedError())

	err1 := fmt.Errorf("task failed")
	result = RunResult{FailedTasks: []FailedTask{{Name: "task1", Err: err1}}}
	aggregatedErr := result.GetAggregatedError()
	require.Error(t, aggregatedErr)
	assert.ErrorIs(t, aggregatedErr, err1)

	err2 := fmt.Errorf("another failure")
	result = RunResult{FailedTasks: []FailedTask{{Name: "task1", Err: err1}, {Name: "task2", Err: err2}}}
	aggregatedErr = result.GetAggregatedError()
	require.Error(t, aggregatedErr)
	assert.ErrorIs(t, aggregatedErr, err1)
	assert.ErrorIs(t, aggregatedErr, err2)
}

// TestRunResult_GetSummary tests generating a summary string of task execution results.
func TestRunResult_GetSummary(t *testing.T) {
	// Empty result
	result := RunResult{}
	summary := result.GetSummary()
	assert.Contains(t, summary, "SuccessfulTasks: []")
	assert.Contains(t, summary, "FailedTasks: []")
	assert.Contains(t, summary, "SkippedTasks: []")

	// Result with successful tasks
	result = RunResult{
		SuccessfulTasks: []string{"task1", "task2"},
		FailedTasks:     []FailedTask{{Name: "task3", Err: fmt.Errorf("task failed")}},
		SkippedTasks:    []string{"task4", "task5"},
	}
	summary = result.GetSummary()
	assert.Contains(t, summary, "SuccessfulTasks: [task1 task2]")
	assert.Contains(t, summary, "FailedTasks: [task3]")
	assert.Contains(t, summary, "SkippedTasks: [task4 task5]")
}
