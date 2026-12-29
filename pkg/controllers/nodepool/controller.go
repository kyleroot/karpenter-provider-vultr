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
	// RecheckAfter is how often a NodePool is looked at again, so that the
	// warning stays visible while the problem lasts: events expire.
	RecheckAfter = 30 * time.Minute

	ReasonOnDemandNotAllowed = "OnDemandNotAllowed"
	nodeClassKind            = "VultrNodeClass"
)

// Controller publishes a warning event on every NodePool that uses a
// VultrNodeClass and does not accept on-demand capacity.
type Controller struct {
	recorder events.Recorder
}

func NewController(recorder events.Recorder) *Controller {
	return &Controller{recorder: recorder}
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
			DedupeTimeout: RecheckAfter / 2,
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
