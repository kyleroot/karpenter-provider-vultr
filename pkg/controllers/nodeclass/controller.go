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

// Package nodeclass validates VultrNodeClasses and reports their readiness.
package nodeclass

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/awslabs/operatorpkg/status"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/utils/clock"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/karpenter/pkg/operator/injection"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const (
	// RevalidateAfter is how often a NodeClass is looked at again, to pick
	// up a changed cluster version or a recovered API.
	RevalidateAfter = 5 * time.Minute
	// MaxUserDataBytes bounds the extra cloud-init. Vultr's own limit is
	// not documented; this keeps an obviously oversized value out.
	MaxUserDataBytes = 64 << 10
	maxStatusMessage = 256

	ReasonInvalidSpec        = "InvalidSpec"
	ReasonClusterUnreachable = "ClusterUnreachable"
)

// Controller sets the ValidationSucceeded condition, and through it Ready,
// on every VultrNodeClass.
type Controller struct {
	kubeClient client.Client
	api        vultr.API
	clusterID  string
	clock      clock.Clock
}

func NewController(kubeClient client.Client, api vultr.API, clusterID string, clk clock.Clock) *Controller {
	return &Controller{kubeClient: kubeClient, api: api, clusterID: clusterID, clock: clk}
}

func (c *Controller) Name() string {
	return "nodeclass.status"
}

func (c *Controller) Reconcile(ctx context.Context, nodeClass *v1alpha1.VultrNodeClass) (reconcile.Result, error) {
	ctx = injection.WithControllerName(ctx, c.Name())
	if !nodeClass.DeletionTimestamp.IsZero() {
		return reconcile.Result{}, nil
	}
	stored := nodeClass.DeepCopy()
	conditions := nodeClass.StatusConditions(status.WithClock(c.clock))

	var clusterErr error
	if err := Validate(nodeClass); err != nil {
		conditions.SetFalse(v1alpha1.ConditionTypeValidationSucceeded, ReasonInvalidSpec, err.Error())
	} else if cluster, err := c.api.GetCluster(ctx, c.clusterID); err != nil {
		clusterErr = fmt.Errorf("getting VKE cluster %s: %w", c.clusterID, err)
		// An outage must not take down a NodeClass that was working, so
		// only one that has never been validated is marked.
		if !conditions.Get(v1alpha1.ConditionTypeValidationSucceeded).IsTrue() {
			conditions.SetFalse(v1alpha1.ConditionTypeValidationSucceeded, ReasonClusterUnreachable, compactMessage(clusterErr.Error()))
		}
	} else {
		nodeClass.Status.ClusterVersion = cluster.Version
		nodeClass.Status.Region = cluster.Region
		conditions.SetTrue(v1alpha1.ConditionTypeValidationSucceeded)
	}

	if !equality.Semantic.DeepEqual(stored, nodeClass) {
		if err := c.kubeClient.Status().Patch(ctx, nodeClass, client.MergeFromWithOptions(stored, client.MergeFromWithOptimisticLock{})); client.IgnoreNotFound(err) != nil {
			if apierrors.IsConflict(err) {
				return reconcile.Result{Requeue: true}, nil
			}
			return reconcile.Result{}, err
		}
	}
	if clusterErr != nil {
		return reconcile.Result{}, clusterErr
	}
	return reconcile.Result{RequeueAfter: RevalidateAfter}, nil
}

// compactMessage collapses whitespace and truncates a condition message.
func compactMessage(s string) string {
	runes := []rune(strings.Join(strings.Fields(s), " "))
	if len(runes) > maxStatusMessage {
		runes = append(runes[:maxStatusMessage-1], '…')
	}
	return string(runes)
}

// Validate checks the parts of a NodeClass the CRD schema cannot.
func Validate(nodeClass *v1alpha1.VultrNodeClass) error {
	if ud := nodeClass.Spec.UserData; ud != nil {
		if encoded := base64.StdEncoding.EncodedLen(len(*ud)); encoded > MaxUserDataBytes {
			return fmt.Errorf("userData is %d bytes (%d base64-encoded), more than the %d allowed", len(*ud), encoded, MaxUserDataBytes)
		}
	}
	return instancetype.ValidateKubelet(nodeClass.Spec.Kubelet)
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		For(&v1alpha1.VultrNodeClass{}).
		Complete(reconcile.AsReconciler(m.GetClient(), c))
}
