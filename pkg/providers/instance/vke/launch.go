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
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// launch is a NodeClaim that needs a node or has just been given one.
type launch struct {
	claim Claim
	req   instance.CreateRequest
	key   string
	since time.Time
	// active counts the calls of Create under way for it.
	active int
	// nodeID is the node it was given, and inst its description.
	nodeID string
	inst   *instance.Instance
	// err is how the last attempt on its behalf failed.
	err error
	// unsure says that VKE may have done what was asked in that attempt.
	unsure bool
	// lookedAt is when the pools were last looked at on its behalf.
	lookedAt time.Time
}

// unconfirmed is how long to wait for a pool to be listed after a create
// whose answer was not about that pool.
const unconfirmed = time.Minute

// Create gives a NodeClaim a node: a free one, or one that is on its way, or
// one more in a pool of its kind, or, failing all that, one in a new pool.
//
// Karpenter calls it at the same time for all the NodeClaims it has decided
// on together. They gather for a moment, and the first to go on acts for all
// that need the same kind of node.
func (p *Provider) Create(ctx context.Context, req instance.CreateRequest) (*instance.Instance, error) {
	if req.NodeClaimUID == "" {
		return nil, fmt.Errorf("creating instance for nodeclaim %q: the nodeclaim has no uid", req.NodeClaimName)
	}
	l, isNew := p.enter(req)
	defer p.leave(l)
	if isNew {
		if err := p.wait(ctx, p.opts.Gather); err != nil {
			return nil, err
		}
	} else if err := p.reconsider(ctx, l, req); err != nil {
		return nil, err
	}
	deadline := p.clock.Now().Add(p.opts.NodeWait)
	for {
		unlock := p.lockLaunch(l)
		err := p.serve(ctx, l)
		inst := p.result(l)
		unlock()
		if err != nil || inst != nil {
			return inst, err
		}
		if !p.clock.Now().Before(deadline) {
			return nil, fmt.Errorf("no node for nodeclaim %s yet: %w", req.NodeClaimName, instance.ErrPending)
		}
		if err := p.wait(ctx, p.opts.NodePoll); err != nil {
			return nil, err
		}
	}
}

func (p *Provider) wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.clock.After(d):
		return nil
	}
}

// enter records that a NodeClaim needs a node. A NodeClaim keeps the kind of
// node it was first launched with: another may have been chosen for it since,
// but a node of the first kind may be on its way.
func (p *Provider) enter(req instance.CreateRequest) (l *launch, isNew bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.launches[req.NodeClaimUID]
	if !ok {
		l = &launch{
			claim: Claim{Name: req.NodeClaimName, UID: req.NodeClaimUID, NodePool: req.NodePoolName},
			req:   req, key: poolKey(req), since: p.clock.Now(),
		}
		p.launches[req.NodeClaimUID] = l
	}
	l.active++
	return l, !ok
}

// lockLaunch returns once the caller alone may change pools of l's kind. Until
// then another call for the same NodeClaim may give l another kind; whoever
// does that holds the lock of the old one.
func (p *Provider) lockLaunch(l *launch) (unlock func()) {
	key := func() string {
		p.mu.Lock()
		defer p.mu.Unlock()
		return l.key
	}
	for {
		locked := key()
		unlock := p.lock(locked)
		if key() == locked {
			return unlock
		}
		unlock()
	}
}

// reconsider lets a launch whose last attempt may or may not have worked have
// the kind of node that is asked for now, unless there is one of the first
// kind for it after all.
func (p *Provider) reconsider(ctx context.Context, l *launch, req instance.CreateRequest) error {
	unsure := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return l.unsure && l.nodeID == "" && l.key != poolKey(req)
	}
	if !unsure() {
		return nil
	}
	defer p.lockLaunch(l)()
	if !unsure() {
		return nil // settled by another call meanwhile
	}
	v, err := p.look(ctx)
	if err != nil {
		return err
	}
	p.assign(l, v)
	p.mu.Lock()
	defer p.mu.Unlock()
	l.unsure = false
	if l.nodeID == "" {
		l.req, l.key = req, poolKey(req)
	}
	return nil
}

// fail ends an attempt. A launch that VKE has refused is forgotten, so that
// the NodeClaim may next be launched with another plan. One for which there
// was no clear answer is remembered: its node may be on its way. So is one
// whose pool could not be created because its name is taken. The name was free
// in the listing, so an earlier creation without an answer may have come
// through since. The caller holds mu.
func (p *Provider) fail(l *launch, err error) {
	var apiErr *vultr.APIError
	refused := errors.As(err, &apiErr) && apiErr.StatusCode < 500 && !vultr.IsNameTaken(err)
	if refused || errors.Is(err, instance.ErrInsufficientCapacity) || errors.Is(err, instance.ErrQuotaExceeded) || errors.Is(err, instance.ErrNoPoolToGrow) {
		delete(p.launches, l.claim.UID)
		return
	}
	l.unsure = true
}

func (p *Provider) leave(l *launch) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l.active--
}

func (p *Provider) result(l *launch) *instance.Instance {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l.inst == nil {
		return nil
	}
	inst := *l.inst
	return &inst
}

// serve looks at the pools once and does what the waiting launches of l's
// kind need. It returns the error for l, if any. The caller holds the lock of
// l's key.
func (p *Provider) serve(ctx context.Context, l *launch) error {
	p.mu.Lock()
	err, recent := l.err, !l.lookedAt.IsZero() && p.clock.Since(l.lookedAt) < p.opts.NodePoll
	l.err = nil
	if err != nil {
		p.fail(l, err) // another launch acted for this one
	}
	p.mu.Unlock()
	if err != nil || recent {
		return err
	}

	v, err := p.look(ctx)
	if err != nil {
		p.drop(l)
		return err
	}
	if served, err := p.serveFromOwnPool(l, v); served {
		return err
	}
	waiting := p.assign(l, v)
	if len(waiting) == 0 {
		return nil
	}
	if failed, err := p.provide(ctx, l.key, v, waiting); err != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, w := range failed {
			// One that nobody is asking for now tries afresh later.
			if w != l && w.nodeID == "" && w.active > 0 {
				w.err = err
			}
		}
		if !slices.Contains(failed, l) {
			return nil // its node is on the way
		}
		p.fail(l, err)
		return err
	}
	p.mu.Lock()
	for _, w := range waiting {
		w.unsure = false
	}
	p.mu.Unlock()
	p.assign(l, v)
	return nil
}

// drop forgets a launch that nothing was asked of VKE for in this call.
func (p *Provider) drop(l *launch) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l.lookedAt.IsZero() {
		delete(p.launches, l.claim.UID)
	}
}

// serveFromOwnPool serves a NodeClaim for which an earlier version of the
// provider has created a pool.
func (p *Provider) serveFromOwnPool(l *launch, v *view) (served bool, err error) {
	for _, pool := range v.pools {
		if !Owned(pool) || Shared(pool) || pool.Status == statusDeleting || pool.Labels[LabelNodeClaimUID] != l.claim.UID {
			continue
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(pool.Nodes) > 0 {
			l.nodeID, l.inst = pool.Nodes[0].ID, toInstance(pool, pool.Nodes[0], l.claim)
		}
		return true, nil
	}
	return false, nil
}

// sameKind returns the shared pools of the given key, by id.
func sameKind(key string, v *view) []vultr.NodePool {
	var out []vultr.NodePool
	for _, pool := range v.pools {
		if Shared(pool) && pool.Labels[LabelPoolKey] == key && pool.Status != statusDeleting {
			out = append(out, pool)
		}
	}
	slices.SortFunc(out, func(a, b vultr.NodePool) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// assign hands the free nodes to the launches of l's kind, longest waiting
// first, and returns the launches that are left without one. A NodeClaim that
// was deleted while Create still runs for it needs none.
func (p *Provider) assign(l *launch, v *view) []*launch {
	p.mu.Lock()
	defer p.mu.Unlock()
	pools := sameKind(l.key, v)
	now := p.clock.Now()
	var waiting []*launch
	for _, w := range p.launches {
		if w.key != l.key {
			continue
		}
		w.lookedAt = now
		// VKE may have replaced the node since it was given out.
		if w.nodeID != "" && !slices.ContainsFunc(pools, func(pool vultr.NodePool) bool { return hasNode(pool, w.nodeID) }) {
			w.nodeID, w.inst = "", nil
		}
		if w.nodeID == "" && v.wanting[w.claim.UID] {
			waiting = append(waiting, w)
		}
	}
	slices.SortFunc(waiting, func(a, b *launch) int {
		return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.claim.UID, b.claim.UID))
	})
	for _, pool := range pools {
		// A plan changed by hand, if VKE allows that, is not this kind.
		if pool.Plan != l.req.Plan {
			continue
		}
		for _, node := range p.room(pool, v).free {
			if len(waiting) == 0 {
				return nil
			}
			w := waiting[0]
			waiting = waiting[1:]
			w.nodeID, w.err = node.ID, nil
			w.inst = toInstance(pool, node, w.claim)
			v.holder[node.ID] = w.claim
			metrics.NodePoolNodeWait.Observe(now.Sub(w.since).Seconds())
		}
	}
	return waiting
}

// provide asks VKE for the nodes that the waiting launches still lack: first
// by growing a pool, and only when none can grow by creating one. The nodes
// it gets listed at once are added to the view. An error is for the launches
// returned with it: when the plan cannot be had, those that wait for a node
// already on its way go on waiting.
func (p *Provider) provide(ctx context.Context, key string, v *view, waiting []*launch) (failed []*launch, err error) {
	plan, lacking := waiting[0].req.Plan, len(waiting)
	var growable []vultr.NodePool
	size := map[string]int{}
	wait := false
	p.mu.Lock()
	pools := sameKind(key, v)
	for _, pool := range pools {
		if pool.Plan != plan {
			continue
		}
		r := p.room(pool, v)
		lacking -= r.coming
		if r.coming > 0 {
			// Nodes that were not waited for at the first look are now.
			p.memoryOf(pool.ID).shortKnown = false
		}
		wait = wait || r.wait
		if r.canGrow {
			growable = append(growable, pool)
			size[pool.ID] = r.size
		}
	}
	p.mu.Unlock()
	if lacking <= 0 {
		return nil, nil
	}
	last := waiting[len(waiting)-lacking:]
	if e, ok := p.unavailable.Get(plan); ok && e.Why == cache.Undelivered {
		return last, fmt.Errorf("%w: a node of plan %s was asked for and did not come", instance.ErrInsufficientCapacity, plan)
	}

	// The largest first, so that small pools empty over time.
	slices.SortStableFunc(growable, func(a, b vultr.NodePool) int { return cmp.Compare(size[b.ID], size[a.ID]) })
	for _, pool := range growable {
		// The API takes the size a pool is to have, never a difference, so
		// a request that is repeated adds nothing.
		target := size[pool.ID] + lacking
		grown, err := p.api.ResizeNodePool(ctx, p.opts.ClusterID, pool.ID, target)
		var apiErr *vultr.APIError
		switch {
		case err == nil:
			log.FromContext(ctx).Info("grew node pool", "node-pool-id", pool.ID, "from", size[pool.ID], "to", target)
			p.changed(pool.ID, target)
			if grown.ID == pool.ID && Shared(*grown) {
				v.replace(*grown)
			}
			return nil, nil
		case vultr.IsPlanUnavailable(err):
			p.unavailable.MarkUnavailable(plan)
			return last, fmt.Errorf("%w: growing node pool %s: %w", instance.ErrInsufficientCapacity, pool.ID, err)
		case !errors.As(err, &apiErr), apiErr.StatusCode >= 500, apiErr.StatusCode == http.StatusTooManyRequests, apiErr.StatusCode == http.StatusUnauthorized:
			if !isClear(err) {
				log.FromContext(ctx).Info("no clear answer when growing a node pool; it will not be grown for a while", "node-pool-id", pool.ID, "size", target, "error", err.Error())
				p.mu.Lock()
				u := p.unclear[pool.ID]
				u.size = p.clock.Now().Add(p.opts.LeaveAlone)
				p.unclear[pool.ID] = u
				p.mu.Unlock()
			}
			return waiting, fmt.Errorf("growing node pool %s: %w", pool.ID, err)
		case vultr.IsNotFound(err), pool.Status != statusActive:
			// Gone since it was listed, or not ready to be changed: look
			// again shortly.
			return nil, nil
		}
		log.FromContext(ctx).Error(err, "VKE refused to grow a node pool; it will not be grown for a while", "node-pool-id", pool.ID, "size", target)
		p.mu.Lock()
		p.memoryOf(pool.ID).refusedAt = p.clock.Now()
		p.mu.Unlock()
	}
	if wait {
		return nil, nil
	}
	// Launches that want no new pool can still have a place in one that is
	// created for others.
	if !slices.ContainsFunc(waiting, func(w *launch) bool { return !w.req.GrowOnly }) {
		return waiting, fmt.Errorf("plan %s: %w", plan, instance.ErrNoPoolToGrow)
	}
	err = p.createPool(ctx, key, v, waiting[0].req, lacking)
	if errors.Is(err, instance.ErrInsufficientCapacity) {
		return last, err
	}
	return waiting, err
}

// Growable implements instance.Provider. Launches come together, so what one
// has seen serves the others for as long as they gather, unless a pool is
// created or deleted meanwhile.
func (p *Provider) Growable(ctx context.Context, req instance.CreateRequest, plans []string) (map[string]bool, error) {
	p.growable.Lock()
	defer p.growable.Unlock()
	p.mu.Lock()
	changes := p.poolChanges
	p.mu.Unlock()
	if p.growable.view == nil || p.growable.changes != changes || p.clock.Since(p.growable.at) >= p.opts.Gather {
		v, err := p.look(ctx)
		if err != nil {
			return nil, err
		}
		p.growable.view, p.growable.at, p.growable.changes = v, p.clock.Now(), changes
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]bool{}
	for _, plan := range plans {
		req.Plan = plan
		for _, pool := range sameKind(poolKey(req), p.growable.view) {
			if pool.Plan != plan {
				continue
			}
			r := p.room(pool, p.growable.view)
			out[plan] = out[plan] || r.canGrow || r.wait
		}
	}
	return out, nil
}

func (p *Provider) countPoolChange() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.poolChanges++
}

func (v *view) replace(pool vultr.NodePool) {
	for i := range v.pools {
		if v.pools[i].ID == pool.ID {
			v.pools[i] = pool
			return
		}
	}
	v.pools = append(v.pools, pool)
}

// changed records the size a pool has after a change that VKE accepted.
func (p *Provider) changed(poolID string, size int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.memoryOf(poolID)
	m.expect, m.expectAt = size, p.clock.Now()
}

func (p *Provider) createPool(ctx context.Context, key string, v *view, req instance.CreateRequest, quantity int) error {
	p.mu.Lock()
	at, asked := p.unlisted[key]
	p.mu.Unlock()
	if asked && p.clock.Since(at) < unconfirmed && len(sameKind(key, v)) == 0 {
		return nil
	}

	p.creating.Lock()
	defer p.creating.Unlock()
	existing := v.pools
	if p.opts.PoolQuota > 0 {
		// Counted again, since pools of other kinds may have been created.
		pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
		if err != nil {
			return fmt.Errorf("listing node pools: %w", err)
		}
		if len(pools) >= p.opts.PoolQuota {
			return fmt.Errorf("cluster has %d node pools of an allowed %d: %w", len(pools), p.opts.PoolQuota, instance.ErrQuotaExceeded)
		}
		existing = pools
	}
	pool, err := p.api.CreateNodePool(ctx, p.opts.ClusterID, poolRequest(req, quantity, existing))
	p.countPoolChange() // also after an error: it may have been created
	if vultr.IsPlanUnavailable(err) {
		p.unavailable.MarkUnavailable(req.Plan)
		return fmt.Errorf("%w: %w", instance.ErrInsufficientCapacity, err)
	}
	if err != nil {
		return fmt.Errorf("creating node pool: %w", err)
	}
	// Vultr's Terraform provider has seen the answer name another pool when
	// several are created at the same time. The right one is then found in
	// the next listing.
	known := slices.ContainsFunc(v.pools, func(have vultr.NodePool) bool { return have.ID == pool.ID })
	p.mu.Lock()
	defer p.mu.Unlock()
	if known || !Shared(*pool) || pool.Labels[LabelPoolKey] != key {
		log.FromContext(ctx).Info("VKE answered the creation of a node pool with another one; looking for the new one", "answered", pool.ID)
		p.unlisted[key] = p.clock.Now()
		return nil
	}
	delete(p.unlisted, key)
	p.memoryOf(pool.ID).created = true
	log.FromContext(ctx).Info("created node pool", "node-pool-id", pool.ID, "plan", req.Plan, "nodes", quantity)
	v.replace(*pool)
	return nil
}
