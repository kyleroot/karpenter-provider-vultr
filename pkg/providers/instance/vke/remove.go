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

package vke

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// ErrPending reports that VKE refuses to delete a node or a pool for now,
// because it is not active.
var ErrPending = errors.New("not active and cannot be deleted yet")

// Delete removes the node of a NodeClaim, and with a pool's last node the
// pool. A NodeClaim is given up here at once: if it has no node yet, the
// one that may be on its way for it is left to other launches or to garbage
// collection.
func (p *Provider) Delete(ctx context.Context, nodeClaimUID, instanceID string) error {
	v, err := p.look(ctx)
	if err != nil {
		return err
	}
	if instanceID == "" {
		p.mu.Lock()
		if l, ok := p.launches[nodeClaimUID]; ok {
			instanceID = l.nodeID
		}
		p.mu.Unlock()
	}
	for _, pool := range v.pools {
		// Never touch a pool the provider did not create, even if it
		// happens to hold the instance.
		if !Owned(pool) {
			continue
		}
		byUID := !Shared(pool) && nodeClaimUID != "" && pool.Labels[LabelNodeClaimUID] == nodeClaimUID
		byID := instanceID != "" && hasNode(pool, instanceID)
		if !byUID && !byID {
			continue
		}
		if Shared(pool) {
			err = p.release(ctx, pool, instanceID, nodeClaimUID)
		} else if pool.Status != statusDeleting {
			err = p.deletePool(ctx, pool.ID)
		}
		// What VKE refuses to delete yet stays until a later call: the
		// caller keeps calling until it is reported gone. Garbage
		// collection reports a refusal that lasts.
		if errors.Is(err, ErrPending) {
			log.FromContext(ctx).V(1).Info("cannot be deleted yet; trying again later", "node-pool-id", pool.ID, "node-id", instanceID)
			return nil
		}
		return err
	}
	p.mu.Lock()
	delete(p.launches, nodeClaimUID)
	p.mu.Unlock()
	return fmt.Errorf("nodeclaim uid %q, instance %q: %w", nodeClaimUID, instanceID, instance.ErrNotFound)
}

// release removes a node from a shared pool on behalf of the NodeClaim that
// has it, or of nobody if uid is empty. It looks again under the lock, so
// that no launch can be handed the node meanwhile. It returns ErrNotFound if
// there is nothing to remove for that NodeClaim.
func (p *Provider) release(ctx context.Context, pool vultr.NodePool, nodeID, uid string) error {
	defer p.lock(lockKey(pool))()
	v, err := p.look(ctx)
	if err != nil {
		return err
	}
	current := v.find(pool.ID)
	if current == nil || !hasNode(*current, nodeID) {
		return fmt.Errorf("node %s: %w", nodeID, instance.ErrNotFound)
	}
	if other, held := v.heldByOther(nodeID, uid); held {
		log.FromContext(ctx).Info("leaving a node that another nodeclaim has", "node-id", nodeID, "nodeclaim", other.Name)
		return fmt.Errorf("node %s belongs to nodeclaim %s: %w", nodeID, other.Name, instance.ErrNotFound)
	}
	return p.removeNode(ctx, *current, v, nodeID)
}

func (v *view) find(poolID string) *vultr.NodePool {
	for i := range v.pools {
		if v.pools[i].ID == poolID {
			return &v.pools[i]
		}
	}
	return nil
}

// heldByOther reports whether a node belongs to a NodeClaim other than the
// one with the given uid.
func (v *view) heldByOther(nodeID, uid string) (Claim, bool) {
	for _, c := range v.Claims {
		if c.InstanceID == nodeID && c.UID != uid {
			return c, true
		}
	}
	c, held := v.holder[nodeID]
	return c, held && c.UID != uid
}

// removeNode deletes one node of a shared pool, or the whole pool if it is the
// last one. The caller holds the pool's lock and has
// made sure that nobody else has the node.
func (p *Provider) removeNode(ctx context.Context, pool vultr.NodePool, v *view, nodeID string) error {
	if pool.Status == statusDeleting {
		return nil
	}
	p.mu.Lock()
	m := p.memoryOf(pool.ID)
	_, deleted := m.deleted[nodeID]
	size, present, keepsSize := m.size(pool), m.present(pool), m.keepsSize()
	// Whether this may be the last node although others are listed: the pool
	// lists more than its size, or VKE has not said what became of the
	// others, whose deletion was asked for.
	going, staying := false, false
	for _, node := range present {
		if at, tried := m.tried[node.ID]; node.ID == nodeID {
			continue
		} else if tried && p.clock.Since(at) < settleTime {
			going = true
		} else {
			staying = true
		}
	}
	unclear := going && !staying || size <= 1 && !m.crowdedSince.IsZero() && p.clock.Since(m.crowdedSince) < settleTime
	p.mu.Unlock()
	if deleted {
		return nil // accepted, and still listed for a moment
	}
	// Only a pool of one goes as a whole. When a pool of two was deleted
	// with both its nodes, VKE started an instance in place of the first to
	// go, and that instance was still there a minute and a half after the
	// pool was gone (seen live, 2026-12-26).
	last := size <= 1 && !slices.ContainsFunc(present, func(n vultr.Node) bool { return n.ID != nodeID })
	// Nor would one that keeps its size ever become a pool of one.
	if keepsSize {
		last = !slices.ContainsFunc(present, func(n vultr.Node) bool {
			_, held := v.holder[n.ID]
			return held && n.ID != nodeID
		})
	}
	if last {
		return p.deletePool(ctx, pool.ID)
	}
	// VKE keeps the size at 1 when a pool's last node is deleted, with no
	// node (seen live, 2026-12-26). So wait and see.
	if unclear {
		return fmt.Errorf("node %s of node pool %s, while another node goes: %w", nodeID, pool.ID, ErrPending)
	}
	p.mu.Lock()
	first := m.tried[nodeID].IsZero()
	if first {
		m.tried[nodeID] = p.clock.Now()
	}
	p.mu.Unlock()
	err := p.api.DeleteNode(ctx, p.opts.ClusterID, pool.ID, nodeID)
	var apiErr *vultr.APIError
	if first && errors.As(err, &apiErr) && apiErr.StatusCode < 500 && !vultr.IsNotFound(err) {
		// Refused, so the node is not going. After an earlier attempt whose
		// answer was lost, it still may be.
		p.mu.Lock()
		delete(p.memoryOf(pool.ID).tried, nodeID)
		p.mu.Unlock()
	}
	switch {
	case vultr.IsNotFound(err):
		return nil
	case vultr.IsNotActive(err):
		p.setRefusal(nodeID, answer(err))
		return fmt.Errorf("node %s of node pool %s: %w", nodeID, pool.ID, ErrPending)
	case err != nil:
		return fmt.Errorf("deleting node %s of node pool %s: %w", nodeID, pool.ID, err)
	}
	log.FromContext(ctx).Info("deleted node", "node-pool-id", pool.ID, "node-id", nodeID)
	p.setRefusal(nodeID, "")
	p.changed(pool.ID, max(1, size-1))
	p.mu.Lock()
	p.memoryOf(pool.ID).deleted[nodeID] = p.clock.Now()
	p.mu.Unlock()
	return nil
}

// Machine is a node of an owned pool, for garbage collection, or a pool that
// has none.
type Machine struct {
	PoolID string
	// PoolStatus is the pool's status as the API reports it.
	PoolStatus string
	// NodeID is empty if the pool lists no node.
	NodeID string
	// NodeClaimUID is the uid of the NodeClaim the node, or the pool of an
	// earlier version, belongs to; empty if there is none.
	NodeClaimUID string
	// Keep says that the node or pool has no NodeClaim and yet must not be
	// collected now: a launch may be waiting for it, VKE is recycling a
	// node, or VKE would only put another in its place.
	Keep     bool
	Deleting bool
	// PendingSince is since when the node or its pool has been seen not
	// active; zero if it is active.
	PendingSince time.Time
	// Refusal is VKE's answer to the last attempt to delete the node or
	// pool, if it refused because it is not active; else empty.
	Refusal string
	// KeepsSize says that the pool's size did not go down when nodes of it
	// were deleted.
	KeepsSize bool
}

// ID identifies the machine among all others.
func (m Machine) ID() string { return m.PoolID + "/" + m.NodeID }

// Machines returns every node of the pools the provider created, and those
// of the pools that have none, so that what no NodeClaim needs any more can
// be found and removed.
func (p *Provider) Machines(ctx context.Context) ([]Machine, error) {
	v, err := p.look(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	waiting := map[string]bool{}
	for _, l := range p.launches {
		if l.nodeID == "" && v.wanting[l.claim.UID] {
			waiting[l.key] = true
		}
	}
	first := func(ids ...string) (since time.Time, refusal string) {
		for _, id := range ids {
			if since.IsZero() {
				since = p.pendingSince[id]
			}
			if refusal == "" {
				refusal = p.refusals[id]
			}
		}
		return since, refusal
	}
	var out []Machine
	for _, pool := range v.pools {
		if !Owned(pool) {
			continue
		}
		base := Machine{PoolID: pool.ID, PoolStatus: pool.Status, Deleting: pool.Status == statusDeleting}
		if !Shared(pool) {
			base.NodeClaimUID = pool.Labels[LabelNodeClaimUID]
			base.PendingSince, base.Refusal = first(pool.ID)
			if len(pool.Nodes) > 0 {
				base.NodeID = pool.Nodes[0].ID
			}
			out = append(out, base)
			continue
		}
		m := p.memoryOf(pool.ID)
		base.KeepsSize = m.keepsSize()
		present := m.present(pool)
		if len(present) == 0 {
			base.PendingSince, base.Refusal = first(pool.ID)
			base.Keep = waiting[pool.Labels[LabelPoolKey]]
			out = append(out, base)
		}
		inUse := false
		for _, node := range present {
			_, held := v.holder[node.ID]
			inUse = inUse || held
		}
		for _, node := range present {
			machine := base
			machine.NodeID = node.ID
			machine.NodeClaimUID = v.holder[node.ID].UID
			machine.PendingSince, machine.Refusal = first(node.ID, pool.ID)
			if machine.NodeClaimUID == "" {
				_, doubtful := m.doubtful[node.ID]
				free := !v.Registered[node.ID]
				machine.Keep = free && (doubtful || waiting[pool.Labels[LabelPoolKey]]) || m.keepsSize() && inUse
			}
			out = append(out, machine)
		}
	}
	return out, nil
}

// Collect deletes a machine that no NodeClaim has, after making sure once
// more that this is so. It reports whether it asked VKE to delete anything,
// and returns ErrPending if VKE does not let it go yet. It refuses pools the
// provider did not create.
func (p *Provider) Collect(ctx context.Context, machine Machine) (deleted bool, err error) {
	v, err := p.look(ctx)
	if err != nil {
		return false, err
	}
	pool := v.find(machine.PoolID)
	if pool == nil {
		return false, nil
	}
	if !Owned(*pool) {
		return false, fmt.Errorf("refusing to delete node pool %s: it is not managed by Karpenter", pool.ID)
	}
	if !Shared(*pool) {
		for _, c := range v.Claims {
			if c.UID == pool.Labels[LabelNodeClaimUID] {
				return false, nil
			}
		}
		if pool.Status == statusDeleting {
			return false, nil
		}
		err := p.deletePool(ctx, pool.ID)
		return err == nil, err
	}
	if machine.NodeID != "" {
		err := p.release(ctx, *pool, machine.NodeID, "")
		if errors.Is(err, instance.ErrNotFound) {
			return false, nil
		}
		return err == nil, err
	}

	defer p.lock(lockKey(*pool))()
	if v, err = p.look(ctx); err != nil {
		return false, err
	}
	pool = v.find(machine.PoolID)
	if pool == nil || len(pool.Nodes) > 0 || pool.Status == statusDeleting {
		return false, nil
	}
	err = p.deletePool(ctx, pool.ID)
	return err == nil, err
}

// deletePool asks VKE to delete a pool. A pool that is already gone is not
// an error. One that VKE is still setting up yields ErrPending: it has to be
// deleted again later.
func (p *Provider) deletePool(ctx context.Context, poolID string) error {
	err := p.api.DeleteNodePool(ctx, p.opts.ClusterID, poolID)
	p.countPoolChange()
	switch {
	case err == nil, vultr.IsNotFound(err):
		log.FromContext(ctx).Info("deleted node pool", "node-pool-id", poolID)
		p.setRefusal(poolID, "")
		return nil
	case vultr.IsNotActive(err):
		p.setRefusal(poolID, answer(err))
		return fmt.Errorf("node pool %s: %w", poolID, ErrPending)
	}
	if !isClear(err) {
		log.FromContext(ctx).Info("no clear answer when deleting a node pool; its nodes will not be used for a while", "node-pool-id", poolID, "error", err.Error())
		p.mu.Lock()
		u := p.unclear[poolID]
		u.deletion = p.clock.Now().Add(p.opts.LeaveAlone)
		p.unclear[poolID] = u
		p.mu.Unlock()
	}
	return fmt.Errorf("deleting node pool %s: %w", poolID, err)
}

// setRefusal records why VKE refused to delete a node or pool; "" forgets it.
func (p *Provider) setRefusal(id, refusal string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if refusal == "" {
		delete(p.refusals, id)
		return
	}
	p.refusals[id] = refusal
}
