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

package cloudprovider

import (
	"context"

	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/controllers/nodeoverlay"
	"sigs.k8s.io/karpenter/pkg/operator/options"
)

// WithOverlays gives the provider the store in which Karpenter's overlay
// controller keeps what the NodeOverlays change, so that Create can choose
// among the same prices and resources that the scheduler saw.
//
// GetInstanceTypes does not use it: Karpenter's own decorator applies the
// overlays there, and its overlay controller needs the types without them.
func (c *CloudProvider) WithOverlays(store *nodeoverlay.InstanceTypeStore) *CloudProvider {
	c.overlays = store
	return c
}

// overlaid returns the types with the NodeOverlays for the NodeClaim's
// NodePool applied, if the NodeOverlay feature gate is on. As in Karpenter's
// decorator, it is an error if the NodePool's overlays have not been worked
// out yet; the launch is then tried again.
func (c *CloudProvider) overlaid(ctx context.Context, nodeClaim *karpv1.NodeClaim, types []*cloudprovider.InstanceType) ([]*cloudprovider.InstanceType, error) {
	if c.overlays == nil || !options.FromContext(ctx).FeatureGates.NodeOverlay {
		return types, nil
	}
	nodePool, ok := nodeClaim.Labels[karpv1.NodePoolLabelKey]
	if !ok {
		// Overlays are worked out for each NodePool. A NodeClaim made by
		// hand, without one, has none and would wait for ever.
		return types, nil
	}
	types, err := c.overlays.ApplyAll(nodePool, types)
	if err != nil {
		return nil, cloudprovider.NewCreateError(err, "NodeOverlaysNotEvaluated", "the NodeOverlays for the NodePool have not been evaluated yet")
	}
	return types, nil
}
