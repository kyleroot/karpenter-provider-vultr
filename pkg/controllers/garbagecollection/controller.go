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

// Package garbagecollection removes VKE nodes and node pools that no NodeClaim
// needs.
//
// Karpenter core deletes NodeClaims that have no instance, but never
// instances that have no NodeClaim. A node is left behind when the controller
// stops between asking for it and recording it, when a NodeClaim goes before
// its node is listed, or when one is removed without its finalizer running.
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
	// Interval is how often the nodes and pools are checked.
	Interval = time.Minute
	// GracePeriod is how long a node must be seen without a NodeClaim
	// before it is deleted. It gives a restarted controller the time to
	// launch its NodeClaims again, which then take such nodes.
	GracePeriod = 2 * time.Minute
	// An earlier controller may have given a node to a NodeClaim that does
	// not say so yet, so nothing goes before the provider hands nodes out.
	// This does not compile if it could.
	_ = uint64(GracePeriod - vke.LeaveAlone)
	// StuckAfter is how long a node or pool may stay pending before it is
	// reported as stuck. A pool was seen active within a minute of its creation,
	// and one that never became active was still pending after 25 minutes
	// (both on 2026-12-22); half an hour is a guess from those two.
	StuckAfter = 30 * time.Minute

	// ReasonNodePoolStuckPending is the reason of the warning event on a
	// NodeClaim whose node or pool has been pending for StuckAfter or longer.
	ReasonNodePoolStuckPending = "NodePoolStuckPending"

	// RefusedAfter is how long VKE may refuse to delete a node or pool
	// before that is reported. A refusal is normal while a node is being set up, so it
	// is given as long as a pending pool is.
	RefusedAfter = StuckAfter

	// ReasonNodePoolDeletionRefused is the reason of the warning event on a
	// NodeClaim whose node or pool VKE has refused to delete for RefusedAfter
	// or longer, unless ReasonNodePoolStuckPending already says why.
	ReasonNodePoolDeletionRefused = "NodePoolDeletionRefused"
)

// Pools is the part of the VKE provider garbage collection needs.
type Pools interface {
	Machines(ctx context.Context) ([]vke.Machine, error)
	Collect(ctx context.Context, machine vke.Machine) (deleted bool, err error)
}

// Controller deletes nodes of owned pools, and owned pools without a node,
// that have had no NodeClaim for the grace period. It times that itself, from
// when it first saw them so, and does not rely on VKE's dates.
type Controller struct {
	kubeClient client.Client
	pools      Pools
	clock      clock.Clock
	recorder   events.Recorder
	// orphanSince is when each machine was first seen without a NodeClaim.
	orphanSince map[string]time.Time
	// stuckLogged holds the stuck machines already written to the log, and
	// keepsLogged the pools that keep their size.
	stuckLogged sets.Set[string]
	keepsLogged sets.Set[string]
	// refusedSince is when each machine that should go was first seen with a
	// refusal from VKE, and refusedLogged those already written to the log.
	refusedSince  map[string]time.Time
	refusedLogged sets.Set[string]
}

func NewController(kubeClient client.Client, pools Pools, clk clock.Clock, recorder events.Recorder) *Controller {
	return &Controller{
		kubeClient: kubeClient, pools: pools, clock: clk, recorder: recorder,
		orphanSince: map[string]time.Time{}, stuckLogged: sets.New[string](), keepsLogged: sets.New[string](),
		refusedSince: map[string]time.Time{}, refusedLogged: sets.New[string](),
	}
}

func (c *Controller) Name() string {
	return "nodepool.garbagecollection"
}

func (c *Controller) Reconcile(ctx context.Context) (reconciler.Result, error) {
	ctx = injection.WithControllerName(ctx, c.Name())

	machines, err := c.pools.Machines(ctx)
	if err != nil {
		return reconciler.Result{}, err
	}
	nodeClaims := &karpv1.NodeClaimList{}
	if err := c.kubeClient.List(ctx, nodeClaims); err != nil {
		return reconciler.Result{}, err
	}
	owners := make(map[string]*karpv1.NodeClaim, len(nodeClaims.Items))
	for i := range nodeClaims.Items {
		owners[string(nodeClaims.Items[i].UID)] = &nodeClaims.Items[i]
	}

	now := c.clock.Now()
	c.reportStuck(ctx, machines, owners, now)
	c.reportRefused(ctx, machines, owners, now)
	c.reportKeepsSize(ctx, machines)
	metrics.SetNodePools(poolAges(machines, now))

	stillOrphaned := map[string]time.Time{}
	var errs []error
	for _, m := range machines {
		// What the provider says to keep is kept only for so long: a
		// launch or a recycled node takes minutes.
		since, seen := c.orphanSince[m.ID()]
		if !seen {
			since = now
		}
		if m.Deleting || owners[m.NodeClaimUID] != nil {
			continue
		}
		if waited := now.Sub(since); waited < GracePeriod || m.Keep && (m.KeepsSize || waited < StuckAfter) {
			stillOrphaned[m.ID()] = since
			continue
		}
		deleted, err := c.pools.Collect(ctx, m)
		if err != nil {
			// VKE refuses to delete what it is still setting up. That is
			// expected, and the next pass tries again and reports it if
			// it lasts.
			if !errors.Is(err, vke.ErrPending) {
				errs = append(errs, err)
			}
			stillOrphaned[m.ID()] = since
			continue
		}
		if deleted {
			metrics.NodePoolsGarbageCollected.Inc()
			log.FromContext(ctx).Info("deleted a node or node pool with no nodeclaim", "node-pool-id", m.PoolID, "node-id", m.NodeID, "nodeclaim-uid", m.NodeClaimUID)
		}
	}
	// Machines that found their NodeClaim, or are gone, start afresh if they
	// are ever seen orphaned again.
	c.orphanSince = stillOrphaned

	if err := errors.Join(errs...); err != nil {
		return reconciler.Result{}, err
	}
	return reconciler.Result{RequeueAfter: Interval}, nil
}

// poolAges says for each pool what its status is and how long it, or a node
// of it, has been pending.
func poolAges(machines []vke.Machine, now time.Time) []metrics.PoolAge {
	byPool := map[string]metrics.PoolAge{}
	for _, m := range machines {
		age := byPool[m.PoolID]
		age.Status = m.PoolStatus
		if !m.PendingSince.IsZero() {
			age.Pending = max(age.Pending, now.Sub(m.PendingSince))
		}
		byPool[m.PoolID] = age
	}
	out := make([]metrics.PoolAge, 0, len(byPool))
	for _, age := range byPool {
		out = append(out, age)
	}
	return out
}

// Stuck reports whether a machine has been pending for so long that it will
// probably never become active.
func Stuck(m vke.Machine, now time.Time) bool {
	return !m.PendingSince.IsZero() && now.Sub(m.PendingSince) >= StuckAfter
}

// describe names a machine in a message.
func describe(m vke.Machine) string {
	if m.NodeID == "" {
		return "node pool " + m.PoolID
	}
	return fmt.Sprintf("node %s of node pool %s", m.NodeID, m.PoolID)
}

// reportStuck makes nodes that never became active visible. VKE refuses to
// delete a pending pool, so neither Karpenter nor this controller can remove
// one: its NodeClaim, if it still exists, waits in deletion for ever. All
// that can be done here is to say so, on the NodeClaim and in the log. No
// more nodes are added to such a pool.
func (c *Controller) reportStuck(ctx context.Context, machines []vke.Machine, owners map[string]*karpv1.NodeClaim, now time.Time) {
	stuck := sets.New[string]()
	for _, m := range machines {
		if !Stuck(m, now) {
			continue
		}
		stuck.Insert(m.ID())
		age := now.Sub(m.PendingSince).Round(time.Minute)
		if !c.stuckLogged.Has(m.ID()) {
			log.FromContext(ctx).Error(nil, "a node has stayed pending, and VKE may not delete it while it is; it may need Vultr support to remove it",
				"node-pool-id", m.PoolID, "node-id", m.NodeID, "nodeclaim-uid", m.NodeClaimUID, "pending-for", age.String())
		}
		owner := owners[m.NodeClaimUID]
		if owner == nil {
			continue
		}
		c.recorder.Publish(events.Event{
			InvolvedObject: owner,
			Type:           corev1.EventTypeWarning,
			Reason:         ReasonNodePoolStuckPending,
			Message: fmt.Sprintf("VKE %s has been pending for %s. VKE does not let a node pool be deleted while a node of it is pending, so Karpenter "+
				"may be unable to remove it and keeps trying. If it stays pending, ask Vultr support to remove it.", describe(m), age),
			DedupeValues:  []string{m.ID()},
			DedupeTimeout: StuckAfter / 2,
		})
	}
	c.stuckLogged = stuck
}

// reportRefused makes visible what VKE keeps refusing to delete. On
// 2026-12-22 it refused a pool whose status was active, because a node of it
// was not. Deleting is tried again elsewhere: by core for a NodeClaim that is
// being deleted, and by this controller for a node that has none.
func (c *Controller) reportRefused(ctx context.Context, machines []vke.Machine, owners map[string]*karpv1.NodeClaim, now time.Time) {
	since, logged := map[string]time.Time{}, sets.New[string]()
	var longest time.Duration
	for _, m := range machines {
		owner := owners[m.NodeClaimUID]
		// A refusal left over from before the node was wanted again, or
		// from a delete VKE has accepted since, is not one.
		if m.Refusal == "" || m.Deleting || (owner != nil && owner.DeletionTimestamp.IsZero()) {
			continue
		}
		first, seen := c.refusedSince[m.ID()]
		if !seen {
			first = now
		}
		since[m.ID()] = first
		refusedFor := now.Sub(first)
		longest = max(longest, refusedFor)
		// One that is stuck pending has been reported as that.
		if refusedFor < RefusedAfter || Stuck(m, now) {
			continue
		}
		logged.Insert(m.ID())
		if !c.refusedLogged.Has(m.ID()) {
			log.FromContext(ctx).Error(nil, "VKE keeps refusing to delete a node or node pool; it may need Vultr support to remove it",
				"node-pool-id", m.PoolID, "node-id", m.NodeID, "nodeclaim-uid", m.NodeClaimUID, "status", m.PoolStatus,
				"refused-for", refusedFor.Round(time.Minute).String(), "answer", m.Refusal)
		}
		if owner == nil {
			continue
		}
		c.recorder.Publish(events.Event{
			InvolvedObject: owner,
			Type:           corev1.EventTypeWarning,
			Reason:         ReasonNodePoolDeletionRefused,
			Message: fmt.Sprintf("VKE has refused for %s to delete %s; the pool's status is %q. Karpenter keeps trying. If this lasts, "+
				"ask Vultr support to remove it. VKE's last answer: %s", refusedFor.Round(time.Minute), describe(m), m.PoolStatus, m.Refusal),
			DedupeValues:  []string{m.ID()},
			DedupeTimeout: RefusedAfter / 2,
		})
	}
	c.refusedSince, c.refusedLogged = since, logged
	metrics.OldestRefusedNodePoolDeletion.Set(longest.Seconds())
}

// reportKeepsSize logs the pools whose size did not go down when a node was
// deleted. That is not what VKE did when it was tried (2026-12-26), so
// somebody may have resized the pool by hand at the same moment. Such a pool
// is not grown any more, and is deleted when no NodeClaim uses it.
func (c *Controller) reportKeepsSize(ctx context.Context, machines []vke.Machine) {
	keeps := sets.New[string]()
	for _, m := range machines {
		if !m.KeepsSize {
			continue
		}
		if !c.keepsLogged.Has(m.PoolID) && !keeps.Has(m.PoolID) {
			log.FromContext(ctx).Error(nil, "a node pool kept its size when a node of it was deleted; it will not be grown, and goes when no nodeclaim uses it", "node-pool-id", m.PoolID)
		}
		keeps.Insert(m.PoolID)
	}
	c.keepsLogged = keeps
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		WatchesRawSource(singleton.Source()).
		Complete(singleton.AsReconciler(c))
}
