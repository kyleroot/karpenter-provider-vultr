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
	"fmt"
	"time"

	"github.com/awslabs/operatorpkg/reconciler"
	"github.com/awslabs/operatorpkg/singleton"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/clock"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/events"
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
	// StuckAfter is how long a pool may stay pending before it is reported
	// as stuck. A pool was seen active within a minute of its creation,
	// and one that never became active was still pending after 25 minutes
	// (both on 2026-12-22); half an hour is a guess from those two.
	StuckAfter = 30 * time.Minute

	// ReasonNodePoolStuckPending is the reason of the warning event on a
	// NodeClaim whose pool has been pending for StuckAfter or longer.
	ReasonNodePoolStuckPending = "NodePoolStuckPending"

	// RefusedAfter is how long VKE may refuse to delete a pool before that
	// is reported. A refusal is normal while a node is being set up, so it
	// is given as long as a pending pool is.
	RefusedAfter = StuckAfter

	// ReasonNodePoolDeletionRefused is the reason of the warning event on a
	// NodeClaim whose pool VKE has refused to delete for RefusedAfter or
	// longer, unless ReasonNodePoolStuckPending already says why.
	ReasonNodePoolDeletionRefused = "NodePoolDeletionRefused"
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
	recorder   events.Recorder
	// orphanSince is when each pool was first seen without a NodeClaim.
	orphanSince map[string]time.Time
	// stuckLogged holds the stuck pools already written to the log.
	stuckLogged sets.Set[string]
	// refusedSince is when each pool that should go was first seen with a
	// refusal from VKE, and refusedLogged those already written to the log.
	refusedSince  map[string]time.Time
	refusedLogged sets.Set[string]
}

func NewController(kubeClient client.Client, pools Pools, clk clock.Clock, recorder events.Recorder) *Controller {
	return &Controller{
		kubeClient: kubeClient, pools: pools, clock: clk, recorder: recorder,
		orphanSince: map[string]time.Time{}, stuckLogged: sets.New[string](),
		refusedSince: map[string]time.Time{}, refusedLogged: sets.New[string](),
	}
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
	c.reportStuck(ctx, pools, nodeClaims.Items, now)
	c.reportRefused(ctx, pools, nodeClaims.Items, now)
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
			// That is expected, and the next pass tries again and
			// reports it if it lasts.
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

// Stuck reports whether a pool has been pending for so long that it will
// probably never become active.
func Stuck(pool vke.OrphanCandidate, now time.Time) bool {
	return pool.Status == vke.StatusPending && !pool.CreatedAt.IsZero() && now.Sub(pool.CreatedAt) >= StuckAfter
}

// reportStuck makes pools that never became active visible. VKE refuses to
// delete a pending pool, so neither Karpenter nor this controller can remove
// one: its NodeClaim, if it still exists, waits in deletion for ever. All
// that can be done here is to say so, on the NodeClaim and in the log.
func (c *Controller) reportStuck(ctx context.Context, pools []vke.OrphanCandidate, nodeClaims []karpv1.NodeClaim, now time.Time) {
	stuck := sets.New[string]()
	for _, pool := range pools {
		if !Stuck(pool, now) {
			continue
		}
		stuck.Insert(pool.PoolID)
		age := now.Sub(pool.CreatedAt).Round(time.Minute)
		if !c.stuckLogged.Has(pool.PoolID) {
			log.FromContext(ctx).Error(nil, "node pool has stayed pending and cannot be deleted while it is; it may need Vultr support to remove it",
				"node-pool-id", pool.PoolID, "nodeclaim-uid", pool.NodeClaimUID, "pending-for", age.String())
		}
		for i := range nodeClaims {
			if string(nodeClaims[i].UID) != pool.NodeClaimUID || pool.NodeClaimUID == "" {
				continue
			}
			c.recorder.Publish(events.Event{
				InvolvedObject: &nodeClaims[i],
				Type:           corev1.EventTypeWarning,
				Reason:         ReasonNodePoolStuckPending,
				Message: fmt.Sprintf("VKE node pool %s has been pending for %s. VKE does not let a pending node pool be deleted, so Karpenter "+
					"cannot remove it and keeps trying. If it stays pending, ask Vultr support to remove the node pool.", pool.PoolID, age),
				DedupeValues:  []string{pool.PoolID},
				DedupeTimeout: StuckAfter / 2,
			})
		}
	}
	c.stuckLogged = stuck
}

// reportRefused makes pools visible that VKE keeps refusing to delete. On
// 2026-12-22 it refused one whose status was active, because a node of it was
// not. Deleting is tried again elsewhere: by core for a NodeClaim that is
// being deleted, and by this controller for a pool that has none.
func (c *Controller) reportRefused(ctx context.Context, pools []vke.OrphanCandidate, nodeClaims []karpv1.NodeClaim, now time.Time) {
	owners := make(map[string]*karpv1.NodeClaim, len(nodeClaims))
	for i := range nodeClaims {
		owners[string(nodeClaims[i].UID)] = &nodeClaims[i]
	}
	since, logged := map[string]time.Time{}, sets.New[string]()
	var longest time.Duration
	for _, pool := range pools {
		owner := owners[pool.NodeClaimUID]
		// A refusal left over from before the pool was wanted again, or
		// from a delete VKE has accepted since, is not one.
		if pool.Refusal == "" || pool.Deleting || (owner != nil && owner.DeletionTimestamp.IsZero()) {
			continue
		}
		first, seen := c.refusedSince[pool.PoolID]
		if !seen {
			first = now
		}
		since[pool.PoolID] = first
		refusedFor := now.Sub(first)
		longest = max(longest, refusedFor)
		// A pool that is stuck pending has been reported as that.
		if refusedFor < RefusedAfter || Stuck(pool, now) {
			continue
		}
		logged.Insert(pool.PoolID)
		if !c.refusedLogged.Has(pool.PoolID) {
			log.FromContext(ctx).Error(nil, "VKE keeps refusing to delete a node pool; it may need Vultr support to remove it",
				"node-pool-id", pool.PoolID, "nodeclaim-uid", pool.NodeClaimUID, "status", pool.Status,
				"refused-for", refusedFor.Round(time.Minute).String(), "answer", pool.Refusal)
		}
		if owner == nil {
			continue
		}
		c.recorder.Publish(events.Event{
			InvolvedObject: owner,
			Type:           corev1.EventTypeWarning,
			Reason:         ReasonNodePoolDeletionRefused,
			Message: fmt.Sprintf("VKE has refused for %s to delete node pool %s, whose status is %q. Karpenter keeps trying. If this lasts, "+
				"ask Vultr support to remove the node pool. VKE's last answer: %s", refusedFor.Round(time.Minute), pool.PoolID, pool.Status, pool.Refusal),
			DedupeValues:  []string{pool.PoolID},
			DedupeTimeout: RefusedAfter / 2,
		})
	}
	c.refusedSince, c.refusedLogged = since, logged
	metrics.OldestRefusedNodePoolDeletion.Set(longest.Seconds())
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		WatchesRawSource(singleton.Source()).
		Complete(singleton.AsReconciler(c))
}
