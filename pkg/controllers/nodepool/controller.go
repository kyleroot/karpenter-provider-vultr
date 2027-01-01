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
// Package nodepool warns about NodePool settings that cannot work on Vultr.
package nodepool

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/events"
	"sigs.k8s.io/karpenter/pkg/operator/injection"
	"sigs.k8s.io/karpenter/pkg/scheduling"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
)

const (
	// RecheckAfter is how often a NodePool is looked at again. It asks nothing
	// of Vultr.
	RecheckAfter = time.Minute
	// repeatNotAllowed and repeatNoPlan are how often a warning is repeated
	// while the problem lasts: events expire. The second names times, which
	// are ten minutes ahead for a plan of which no node came. It is not
	// repeated sooner when they change: a plan that VKE refuses again and
	// again has new times every few minutes.
	repeatNotAllowed = 15 * time.Minute
	repeatNoPlan     = 10 * time.Minute

	ReasonOnDemandNotAllowed = "OnDemandNotAllowed"
	// ReasonNoPlanAvailable is the reason of the warning on a NodePool that
	// can launch nothing now, because of what Vultr has to give.
	ReasonNoPlanAvailable = "NoPlanAvailable"
	nodeClassKind         = "VultrNodeClass"
)

// Stock knows what can be launched.
type Stock interface {
	// NoPlanAvailable says why the NodePool can launch no node now; "" if it
	// can, or if it allows no plan whatever the stock.
	NoPlanAvailable(ctx context.Context, nodePool *karpv1.NodePool) (string, error)
}

// Controller publishes a warning event on every NodePool that uses a
// VultrNodeClass and does not accept on-demand capacity, or of whose plans none
// can be launched now.
//
// Karpenter's own event for the second, NoCompatibleInstanceTypes, names no
// plan, reason or time, and the NodeClaim whose launch failed is soon gone.
type Controller struct {
	recorder events.Recorder
	stock    Stock
}

func NewController(recorder events.Recorder, stock Stock) *Controller {
	return &Controller{recorder: recorder, stock: stock}
}

func (c *Controller) Name() string {
	return "nodepool.vultrvalidation"
}

func (c *Controller) Reconcile(ctx context.Context, nodePool *karpv1.NodePool) (reconcile.Result, error) {
	ctx = injection.WithControllerName(ctx, c.Name())
	if !nodePool.DeletionTimestamp.IsZero() || !UsesVultr(nodePool) {
		return reconcile.Result{}, nil
	}
	if !AllowsOnDemand(nodePool) {
		c.recorder.Publish(events.Event{
			InvolvedObject: nodePool,
			Type:           corev1.EventTypeWarning,
			Reason:         ReasonOnDemandNotAllowed,
			Message: "Vultr has only on-demand capacity, which this NodePool does not accept, so it can launch no node. " +
				"Remove its requirement on karpenter.sh/capacity-type, or make it In [on-demand].",
			DedupeValues:  []string{string(nodePool.UID)},
			DedupeTimeout: repeatNotAllowed,
		})
		return reconcile.Result{RequeueAfter: RecheckAfter}, nil
	}
	why, err := c.stock.NoPlanAvailable(ctx, nodePool)
	if err != nil {
		return reconcile.Result{}, err
	}
	if why != "" {
		c.recorder.Publish(events.Event{
			InvolvedObject: nodePool,
			Type:           corev1.EventTypeWarning,
			Reason:         ReasonNoPlanAvailable,
			Message:        why,
			DedupeValues:   []string{string(nodePool.UID)},
			DedupeTimeout:  repeatNoPlan,
		})
	}
	return reconcile.Result{RequeueAfter: RecheckAfter}, nil
}

// UsesVultr reports whether a NodePool's nodes come from a VultrNodeClass.
func UsesVultr(nodePool *karpv1.NodePool) bool {
	ref := nodePool.Spec.Template.Spec.NodeClassRef
	return ref != nil && ref.Group == apis.Group && ref.Kind == nodeClassKind
}

// AllowsOnDemand reports whether a NodePool's template labels and requirements
// leave room for on-demand capacity, the only kind Vultr has.
func AllowsOnDemand(nodePool *karpv1.NodePool) bool {
	reqs := scheduling.NewLabelRequirements(nodePool.Spec.Template.Labels)
	reqs.Add(scheduling.NewNodeSelectorRequirementsWithMinValues(nodePool.Spec.Template.Spec.Requirements...).Values()...)
	return reqs.Get(karpv1.CapacityTypeLabelKey).Has(karpv1.CapacityTypeOnDemand)
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		For(&karpv1.NodePool{}).
		Complete(reconcile.AsReconciler(m.GetClient(), c))
}
