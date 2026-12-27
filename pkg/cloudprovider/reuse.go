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
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/log"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
)

// A VultrNodeClass may accept a price somewhat above the cheapest to have a
// node in a node pool that exists already (spec.poolReusePremiumPercent).
// Two things follow from it, and they have to agree:
//
//   - Create may choose a more expensive plan whose pool can grow.
//   - Karpenter's consolidation must not then replace that node by one of the
//     cheaper plan. It compares prices, so the plans of nodes that are in use
//     are shown to it at a price lowered by the premium.
//
// The prices shown depend on which plans are in use and not on whether their
// pools can grow. If they did, every node of a pool would become a candidate
// for replacement when its pool stopped growing.

// loweredPrice is the price at which a plan in use is shown: the one from
// which the premium leads back to its real price. It is less by a billionth,
// so that rounding never makes a plan at exactly the limit look the more
// expensive.
func loweredPrice(price float64, percent int32) float64 {
	return price * 100 / float64(100+percent) * (1 - 1e-9)
}

func premium(nodeClass *v1alpha1.VultrNodeClass) int32 {
	return max(0, deref(nodeClass.Spec.PoolReusePremiumPercent))
}

// plansInUse returns the plans of the nodes that are of the same kind, but for
// the plan, as those the NodeClass and taints lead to. Such nodes share the
// node pools of new ones. It reads the NodeClaims and not VKE's pools, so the
// answer is right from the start of the controller and costs no request.
func (c *CloudProvider) plansInUse(ctx context.Context, nodeClass *v1alpha1.VultrNodeClass, taints []corev1.Taint) (sets.Set[string], error) {
	nodeClaims := &karpv1.NodeClaimList{}
	if err := c.kubeClient.List(ctx, nodeClaims); err != nil {
		return nil, fmt.Errorf("listing nodeclaims: %w", err)
	}
	hash, plans := nodeClass.Hash(), sets.New[string]()
	for i := range nodeClaims.Items {
		nc := &nodeClaims.Items[i]
		if nc.Status.ProviderID == "" || !nc.DeletionTimestamp.IsZero() || nc.Annotations[v1alpha1.AnnotationNodeClassHash] != hash {
			continue
		}
		if plan := nc.Labels[corev1.LabelInstanceTypeStable]; plan != "" && sameTaints(nc.Spec.Taints, taints) {
			plans.Insert(plan)
		}
	}
	return plans, nil
}

func sameTaints(a, b []corev1.Taint) bool {
	type taint struct {
		key, value string
		effect     corev1.TaintEffect
	}
	set := func(taints []corev1.Taint) sets.Set[taint] {
		out := sets.New[taint]()
		for _, t := range taints {
			out.Insert(taint{t.Key, t.Value, t.Effect})
		}
		return out
	}
	return set(a).Equal(set(b))
}

// choose picks the plan to launch among the candidates, which are in order of
// price. That is the first, unless the NodeClass accepts a premium and the
// cheapest of those in use has a node pool that can be grown. The request says
// what the node is to be like, and reuse whether the plan was chosen only for
// its pool.
//
// No premium is paid for a plan more expensive than one in use: that one is
// shown at a lowered price too, and consolidation would replace the node. Nor
// for the pool of a plan that is not in use: its nodes are on their way out,
// and it goes with them.
func (c *CloudProvider) choose(ctx context.Context, nodeClass *v1alpha1.VultrNodeClass, candidates []candidate, taints []corev1.Taint, req instance.CreateRequest) (chosen candidate, reuse bool, err error) {
	cheapest, percent := candidates[0], premium(nodeClass)
	if percent == 0 || len(candidates) == 1 {
		return cheapest, false, nil
	}
	inUse, err := c.plansInUse(ctx, nodeClass, taints)
	if err != nil {
		return candidate{}, false, err
	}
	i := slices.IndexFunc(candidates, func(cand candidate) bool { return inUse.Has(cand.it.Name) })
	if i <= 0 || loweredPrice(candidates[i].price, percent) > cheapest.price {
		return cheapest, false, nil
	}
	growable, err := c.instances.Growable(ctx, req, []string{cheapest.it.Name, candidates[i].it.Name})
	if err != nil {
		return candidate{}, false, err
	}
	if growable[cheapest.it.Name] || !growable[candidates[i].it.Name] {
		return cheapest, false, nil
	}
	log.FromContext(ctx).Info("choosing a more expensive plan to reuse its node pool",
		"plan", candidates[i].it.Name, "price", candidates[i].price, "cheapest-plan", cheapest.it.Name, "cheapest-price", cheapest.price)
	return candidates[i], true, nil
}

type reuseDecorator struct {
	cloudprovider.CloudProvider
	provider *CloudProvider
}

// ShowReusePrices returns decorated with the prices of plans in use lowered
// for the NodePools whose NodeClass accepts a premium. decorated is provider
// with Karpenter's own decorators around it, so that the premium counts from
// the prices that NodeOverlays set.
func ShowReusePrices(decorated cloudprovider.CloudProvider, provider *CloudProvider) cloudprovider.CloudProvider {
	return &reuseDecorator{CloudProvider: decorated, provider: provider}
}

func (d *reuseDecorator) GetInstanceTypes(ctx context.Context, nodePool *karpv1.NodePool) ([]*cloudprovider.InstanceType, error) {
	types, err := d.CloudProvider.GetInstanceTypes(ctx, nodePool)
	if err != nil || len(types) == 0 {
		return types, err
	}
	nodeClass, err := d.provider.nodeClassFor(ctx, nodePool.Spec.Template.Spec.NodeClassRef)
	if apierrors.IsNotFound(err) {
		return types, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolving node class: %w", err)
	}
	percent := premium(nodeClass)
	if percent == 0 {
		return types, nil
	}
	inUse, err := d.provider.plansInUse(ctx, nodeClass, nodePool.Spec.Template.Spec.Taints)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(types)
	for i, it := range out {
		if inUse.Has(it.Name) {
			out[i] = withLoweredPrice(it, percent)
		}
	}
	return out, nil
}

// withLoweredPrice returns a copy: instance types are shared.
func withLoweredPrice(it *cloudprovider.InstanceType, percent int32) *cloudprovider.InstanceType {
	out := &cloudprovider.InstanceType{
		Name:                   it.Name,
		Requirements:           it.Requirements,
		Offerings:              make(cloudprovider.Offerings, len(it.Offerings)),
		Capacity:               it.Capacity,
		VolumeAttachmentLimits: it.VolumeAttachmentLimits,
		DynamicResources:       it.DynamicResources,
		AttributeBindings:      it.AttributeBindings,
		Overhead:               it.Overhead,
	}
	for i, o := range it.Offerings {
		lowered := *o
		lowered.Price = loweredPrice(o.Price, percent)
		out.Offerings[i] = &lowered
	}
	if it.IsCapacityOverlayApplied() {
		out.ApplyCapacityOverlay(nil) // changes nothing but keeps the mark
	}
	return out
}
