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

// Package garbagecollection removes VKE node pools whose NodeClaim is gone.
//
// Karpenter core deletes NodeClaims that have no instance, but never
// instances that have no NodeClaim. A pool is left behind when the
// controller stops between creating it and recording it, or when a NodeClaim
// is removed without its finalizer running.
package garbagecollection

import (
	"context"
	"errors"
	"time"

	"github.com/awslabs/operatorpkg/reconciler"
	"github.com/awslabs/operatorpkg/singleton"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/clock"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/operator/injection"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
)

const (
	// Interval is how often the pools are checked.
	Interval = time.Minute
	// GracePeriod is how long a pool must be seen without a NodeClaim
	// before it is deleted. It covers the moment when a NodeClaim exists
	// but has not reached this controller's cache yet.
	GracePeriod = 2 * time.Minute
)

// Pools is the part of the VKE provider garbage collection needs.
type Pools interface {
	OwnedPools(ctx context.Context) ([]vke.OrphanCandidate, error)
	DeletePool(ctx context.Context, poolID string) error
}

// Controller deletes owned pools that have had no NodeClaim for the grace
// period. It times that itself, from when it first saw the pool orphaned,
// and does not rely on the pool's creation date.
type Controller struct {
	kubeClient client.Client
	pools      Pools
	clock      clock.Clock
	// orphanSince is when each pool was first seen without a NodeClaim.
	orphanSince map[string]time.Time
}

func NewController(kubeClient client.Client, pools Pools, clk clock.Clock) *Controller {
	return &Controller{kubeClient: kubeClient, pools: pools, clock: clk, orphanSince: map[string]time.Time{}}
}

func (c *Controller) Name() string {
	return "nodepool.garbagecollection"
}

func (c *Controller) Reconcile(ctx context.Context) (reconciler.Result, error) {
	ctx = injection.WithControllerName(ctx, c.Name())

	pools, err := c.pools.OwnedPools(ctx)
	if err != nil {
		return reconciler.Result{}, err
	}
	nodeClaims := &karpv1.NodeClaimList{}
	if err := c.kubeClient.List(ctx, nodeClaims); err != nil {
		return reconciler.Result{}, err
	}
	claimed := sets.New[string]()
	for i := range nodeClaims.Items {
		claimed.Insert(string(nodeClaims.Items[i].UID))
	}

	now := c.clock.Now()
	ages := make([]metrics.PoolAge, 0, len(pools))
	for _, pool := range pools {
		age := metrics.PoolAge{Status: pool.Status}
		if !pool.CreatedAt.IsZero() && now.After(pool.CreatedAt) {
			age.Age = now.Sub(pool.CreatedAt)
		}
		ages = append(ages, age)
	}
	metrics.SetNodePools(ages)

	stillOrphaned := map[string]time.Time{}
	var errs []error
	for _, pool := range pools {
		if pool.Deleting || claimed.Has(pool.NodeClaimUID) {
			continue
		}
		since, seen := c.orphanSince[pool.PoolID]
		if !seen {
			since = now
		}
		if now.Sub(since) < GracePeriod {
			stillOrphaned[pool.PoolID] = since
			continue
		}
		if err := c.pools.DeletePool(ctx, pool.PoolID); err != nil {
			// VKE refuses to delete a pool it is still setting up.
			// That is expected, and the next pass tries again.
			if !errors.Is(err, vke.ErrPoolPending) {
				errs = append(errs, err)
			}
			stillOrphaned[pool.PoolID] = since
			continue
		}
		metrics.NodePoolsGarbageCollected.Inc()
		log.FromContext(ctx).Info("deleted node pool with no nodeclaim", "node-pool-id", pool.PoolID, "nodeclaim-uid", pool.NodeClaimUID)
	}
	// Pools that found their NodeClaim, or are gone, start afresh if they
	// are ever seen orphaned again.
	c.orphanSince = stillOrphaned

	if err := errors.Join(errs...); err != nil {
		return reconciler.Result{}, err
	}
	return reconciler.Result{RequeueAfter: Interval}, nil
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		WatchesRawSource(singleton.Source()).
		Complete(singleton.AsReconciler(c))
}
