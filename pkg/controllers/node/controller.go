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
// Package node holds the provider's controller for Karpenter's Nodes.
package node

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/operator/injection"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
)

// Controller lifts the unregistered taint from nodes that Karpenter has
// registered.
//
// The taint is on the node pool so that a node joins with it and takes no pod
// before Karpenter has taken it on. Karpenter knows nothing of the provider's
// taint (vke.UnregisteredTaint), so it is this controller that removes it, on
// registration. VKE applies a pool's taints to its nodes again: some time
// after a node joins (up to 40 seconds, seen live on 2026-12-22), and to every
// node of the pool about once a minute while the pool grows (2026-12-26). So
// the taint is removed each time it is seen; a node that kept it would take
// no pod.
//
// The pools of earlier versions carry Karpenter's own taint instead, which
// Karpenter removes only once. It is lifted here as well.
type Controller struct {
	kubeClient client.Client
}

func NewController(kubeClient client.Client) *Controller {
	return &Controller{kubeClient: kubeClient}
}

func (c *Controller) Name() string {
	return "node.vultrtaints"
}

func (c *Controller) Reconcile(ctx context.Context, node *corev1.Node) (reconcile.Result, error) {
	ctx = injection.WithControllerName(ctx, c.Name())
	if !NeedsRepair(node) {
		return reconcile.Result{}, nil
	}
	stored := node.DeepCopy()
	node.Spec.Taints = WithoutUnregistered(node.Spec.Taints)
	// The optimistic lock matters: a merge patch replaces the whole taint
	// list, and must not undo a change made since the Node was read.
	if err := c.kubeClient.Patch(ctx, node, client.MergeFromWithOptions(stored, client.MergeFromWithOptimisticLock{})); err != nil {
		if errors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	metrics.UnregisteredTaintsRemoved.Inc()
	log.FromContext(ctx).V(1).Info("removed the unregistered taint from a registered node")
	return reconcile.Result{}, nil
}

// NeedsRepair reports whether a Node is one of Karpenter's VKE nodes,
// already registered, and yet carrying the unregistered taint.
func NeedsRepair(node *corev1.Node) bool {
	if !node.DeletionTimestamp.IsZero() {
		return false
	}
	if !vke.OwnedValue(node.Labels[vke.LabelManaged]) || node.Labels[karpv1.NodeRegisteredLabelKey] != "true" {
		return false
	}
	return len(WithoutUnregistered(node.Spec.Taints)) != len(node.Spec.Taints)
}

// WithoutUnregistered returns taints without the provider's unregistered taint
// and Karpenter's, in the same order.
func WithoutUnregistered(taints []corev1.Taint) []corev1.Taint {
	out := make([]corev1.Taint, 0, len(taints))
	for _, taint := range taints {
		if !taint.MatchTaint(&vke.UnregisteredTaint) && !taint.MatchTaint(&karpv1.UnregisteredNoExecuteTaint) {
			out = append(out, taint)
		}
	}
	return out
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		For(&corev1.Node{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
			node, ok := o.(*corev1.Node)
			return ok && NeedsRepair(node)
		}))).
		Complete(reconcile.AsReconciler(m.GetClient(), c))
}
