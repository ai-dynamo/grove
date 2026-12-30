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

package components

import (
	"github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	"github.com/ai-dynamo/grove/operator/internal/controller/podclique/components/pod"
	pclqresourceclaim "github.com/ai-dynamo/grove/operator/internal/controller/podclique/components/resourceclaim"
	"github.com/ai-dynamo/grove/operator/internal/expect"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"

	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// CreateOperatorRegistry initializes the operator registry for the PodClique reconciler.
func CreateOperatorRegistry(mgr manager.Manager, eventRecorder record.EventRecorder, expectationsStore *expect.ExpectationsStore, schedRegistry scheduler.Registry) (component.OperatorRegistry[v1beta1.PodClique, component.EmptyState, component.NoResult], error) {
	reg := component.NewOperatorRegistry[v1beta1.PodClique, component.EmptyState, component.NoResult]()
	reg.Register(component.KindResourceClaim, pclqresourceclaim.New(mgr.GetClient(), mgr.GetScheme()), component.AsReplicaScoped())
	podOperator, err := pod.New(mgr.GetClient(), mgr.GetAPIReader(), mgr.GetScheme(), eventRecorder, expectationsStore, schedRegistry)
	if err != nil {
		return nil, err
	}
	reg.Register(component.KindPod, podOperator, component.AsReplicaScoped())
	return reg, nil
}
