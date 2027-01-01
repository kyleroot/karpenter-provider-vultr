/*
Copyright The karpenter-provider-vultr Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package controllers lists the controllers the provider adds to Karpenter
// core's.
package controllers

import (
	"github.com/awslabs/operatorpkg/controller"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/karpenter/pkg/events"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/catalogue"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/garbagecollection"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/node"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/nodeclass"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/nodepool"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// NewControllers returns the provider's own controllers.
func NewControllers(kubeClient client.Client, clk clock.Clock, recorder events.Recorder, api vultr.API, clusterID string,
	instanceTypes *instancetype.Provider, pools *vke.Provider, stock nodepool.Stock) []controller.Controller {
	return []controller.Controller{
		nodeclass.NewController(kubeClient, api, clusterID, clk),
		nodeclass.NewTermination(kubeClient, recorder),
		garbagecollection.NewController(kubeClient, pools, clk, recorder),
		catalogue.NewController(instanceTypes, clk),
		nodepool.NewController(recorder, stock),
		node.NewController(kubeClient),
	}
}
