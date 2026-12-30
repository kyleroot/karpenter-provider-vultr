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
package nodeclass

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/events"
	"sigs.k8s.io/karpenter/pkg/operator/injection"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
)

const (
	// TerminationFinalizer keeps a VultrNodeClass from being removed while
	// NodeClaims still use it. Drift, and launching a claim that is already
	// in flight, both need to read the NodeClass.
	TerminationFinalizer = apis.Group + "/termination"
	// RecheckDeletionAfter is how often a NodeClass that is waiting to be
	// deleted is looked at again.
	RecheckDeletionAfter = 10 * time.Second

	ReasonWaitingOnNodeClaims = "WaitingOnNodeClaimTermination"
	nodeClassKind             = "VultrNodeClass"
)

// Termination puts a finalizer on every VultrNodeClass and, once the
// NodeClass is being deleted, lifts it when no NodeClaim refers to it any
// more.
type Termination struct {
	kubeClient client.Client
	recorder   events.Recorder
}

func NewTermination(kubeClient client.Client, recorder events.Recorder) *Termination {
	return &Termination{kubeClient: kubeClient, recorder: recorder}
}

func (c *Termination) Name() string {
	return "nodeclass.termination"
}

func (c *Termination) Reconcile(ctx context.Context, nodeClass *v1alpha1.VultrNodeClass) (reconcile.Result, error) {
	ctx = injection.WithControllerName(ctx, c.Name())
	stored := nodeClass.DeepCopy()

	if nodeClass.DeletionTimestamp.IsZero() {
		if controllerutil.AddFinalizer(nodeClass, TerminationFinalizer) {
			if err := c.kubeClient.Patch(ctx, nodeClass, client.MergeFromWithOptions(stored, client.MergeFromWithOptimisticLock{})); err != nil {
				if apierrors.IsConflict(err) {
					return reconcile.Result{Requeue: true}, nil
				}
				return reconcile.Result{}, client.IgnoreNotFound(err)
			}
		}
		return reconcile.Result{}, nil
	}
	if !controllerutil.ContainsFinalizer(nodeClass, TerminationFinalizer) {
		return reconcile.Result{}, nil
	}

	using, err := c.nodeClaimsUsing(ctx, nodeClass.Name)
	if err != nil {
		return reconcile.Result{}, err
	}
	if len(using) > 0 {
		c.recorder.Publish(events.Event{
			InvolvedObject: nodeClass,
			Type:           corev1.EventTypeNormal,
			Reason:         ReasonWaitingOnNodeClaims,
			Message:        fmt.Sprintf("Waiting on %d NodeClaim(s) that use this VultrNodeClass, for example %s; delete their NodePools or point them at another VultrNodeClass", len(using), using[0]),
			DedupeValues:   []string{string(nodeClass.UID)},
		})
		return reconcile.Result{RequeueAfter: RecheckDeletionAfter}, nil
	}

	controllerutil.RemoveFinalizer(nodeClass, TerminationFinalizer)
	if err := c.kubeClient.Patch(ctx, nodeClass, client.MergeFromWithOptions(stored, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	return reconcile.Result{}, nil
}

// nodeClaimsUsing returns the names of the NodeClaims that refer to the
// VultrNodeClass of the given name.
func (c *Termination) nodeClaimsUsing(ctx context.Context, name string) ([]string, error) {
	nodeClaims := &karpv1.NodeClaimList{}
	if err := c.kubeClient.List(ctx, nodeClaims); err != nil {
		return nil, fmt.Errorf("listing nodeclaims: %w", err)
	}
	var using []string
	for i := range nodeClaims.Items {
		if UsesNodeClass(&nodeClaims.Items[i], name) {
			using = append(using, nodeClaims.Items[i].Name)
		}
	}
	return using, nil
}

// UsesNodeClass reports whether a NodeClaim refers to the VultrNodeClass of
// the given name.
func UsesNodeClass(nodeClaim *karpv1.NodeClaim, name string) bool {
	ref := nodeClaim.Spec.NodeClassRef
	return ref != nil && ref.Group == apis.Group && ref.Kind == nodeClassKind && ref.Name == name
}

func (c *Termination) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		For(&v1alpha1.VultrNodeClass{}).
		// A NodeClaim going away may be what a deletion is waiting for.
		Watches(&karpv1.NodeClaim{}, handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []reconcile.Request {
			nodeClaim, ok := o.(*karpv1.NodeClaim)
			if !ok || nodeClaim.Spec.NodeClassRef == nil || nodeClaim.Spec.NodeClassRef.Group != apis.Group || nodeClaim.Spec.NodeClassRef.Kind != nodeClassKind {
				return nil
			}
			return []reconcile.Request{{NamespacedName: client.ObjectKey{Name: nodeClaim.Spec.NodeClassRef.Name}}}
		})).
		Complete(reconcile.AsReconciler(m.GetClient(), c))
}
