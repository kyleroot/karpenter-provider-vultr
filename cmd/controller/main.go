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

package main

import (
	"os"

	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/karpenter/pkg/cloudprovider/overlay"
	"sigs.k8s.io/karpenter/pkg/controllers"
	"sigs.k8s.io/karpenter/pkg/controllers/node/health"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	"sigs.k8s.io/karpenter/pkg/operator"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	vultrcontrollers "github.com/kyleroot/karpenter-provider-vultr/pkg/controllers"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/operator/options"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

func main() {
	ctx, op := operator.NewOperator()
	logger := log.FromContext(ctx)

	opts, err := options.FromEnv(os.Getenv)
	if err != nil {
		logger.Error(err, "invalid controller configuration")
		os.Exit(1)
	}
	var clientOptions []vultr.ClientOption
	if opts.APIURL != "" {
		// Never expected in production, so it is said where it will be seen.
		logger.Info("not using Vultr's own API: the API key is sent to the address in "+options.EnvAPIURL, "url", opts.APIURL)
		clientOptions = append(clientOptions, vultr.WithBaseURL(opts.APIURL))
	}
	api := vultr.NewClient(opts.APIKey, clientOptions...)
	// The cluster's region is where every node goes, so there is no
	// starting without it.
	cluster, err := api.GetCluster(ctx, opts.ClusterID)
	if err != nil {
		logger.Error(err, "discovering VKE cluster", "cluster", opts.ClusterID)
		os.Exit(1)
	}
	logger.Info("discovered VKE cluster", "cluster", cluster.ID, "region", cluster.Region, "version", cluster.Version)

	instanceTypes := instancetype.NewProvider(api, instancetype.Options{
		Region:                  cluster.Region,
		AllowedPlanTypes:        opts.AllowedPlanTypes,
		VMMemoryOverheadPercent: opts.VMMemoryOverheadPercent,
	})
	// Load the catalogue before the first scheduling pass; the catalogue
	// controller keeps it fresh afterwards.
	if err := instanceTypes.RefreshPlans(ctx); err != nil {
		logger.Error(err, "loading the plan catalogue; no nodes can be launched")
	}
	if err := instanceTypes.RefreshAvailability(ctx); err != nil {
		logger.Error(err, "loading plan availability; assuming every plan is in stock")
	}
	unavailable := cache.NewUnavailableOfferings(op.Clock, cache.UnavailableOfferingsTTL)
	instances := vke.NewProvider(api, vke.NewCluster(op.GetAPIReader()), op.Clock, unavailable, vke.Options{ClusterID: opts.ClusterID, PoolQuota: opts.PoolQuota})

	undecorated := cloudprovider.New(op.GetClient(), instanceTypes, instances, unavailable, cluster.Region).
		WithOverlays(op.InstanceTypeStore)
	cloudProvider := cloudprovider.ShowReusePrices(overlay.Decorate(undecorated, op.GetClient(), op.InstanceTypeStore), undecorated)
	repairPolicyMatcher, err := health.NewRepairPolicyMatcher(ctx, cloudProvider)
	if err != nil {
		logger.Error(err, "building repair policy matcher")
		os.Exit(1)
	}
	clusterState := state.NewCluster(op.Clock, op.GetClient(), cloudProvider, state.WithRepairPolicyMatcher(repairPolicyMatcher))

	op.
		WithControllers(ctx, vultrcontrollers.NewControllers(op.GetClient(), op.Clock, op.EventRecorder, api, opts.ClusterID, instanceTypes, instances, undecorated)...).
		WithControllers(ctx, controllers.NewControllers(
			ctx,
			op.Manager,
			op.Clock,
			op.GetClient(),
			op.EventRecorder,
			cloudProvider,
			undecorated,
			clusterState,
			op.InstanceTypeStore,
			op.PredictionStore,
		)...).Start(ctx)
}
