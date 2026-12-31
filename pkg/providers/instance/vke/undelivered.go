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
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// VKE may accept a request for a node and then never list the node, or leave
// it pending. Whether it does so when a plan is out of stock is not known, but
// another pool of the same plan is then no better than the first. So the plan
// is avoided for a while, by launches that wait already and by new ones.
//
// Each node or shortage counts once. The time is therefore over even if the
// node never comes, and the plan is tried again, in another pool if the first
// still cannot grow. It is over early when one of the nodes comes after all,
// unless another is given up on in the same look.

// judge marks the plans of which a node has to be given up on, and ends that
// for those of which one has come after all. The caller holds mu, and has
// called remember with the pools of the view.
func (p *Provider) judge(ctx context.Context, v *view) {
	now := p.clock.Now()
	settled := map[string]bool{} // no longer pending, or gone
	for id := range p.stuckKnown {
		if _, pending := p.pendingSince[id]; !pending {
			settled[id] = true
			delete(p.stuckKnown, id)
		}
	}
	cameIn := map[string]string{} // by plan, a pool in which one has come
	failed := map[string]bool{}   // plans of which one is given up on now
	for _, pool := range v.pools {
		if !Shared(pool) || pool.Status == statusDeleting {
			continue
		}
		m := p.memoryOf(pool.ID)
		stuck, came := p.newlyStuck(pool, v), false
		for _, node := range pool.Nodes {
			if m.shortKnown && !m.listedThen[node.ID] {
				m.listedThen[node.ID], came = true, true
			}
			came = came || settled[node.ID] && node.Status == statusActive
		}
		missing := 0
		switch {
		case m.shortSince.IsZero():
			m.shortKnown, m.listedThen = false, nil
		case m.shortKnown:
		case m.missing(now), v.before.first && len(v.wanting) == 0:
			m.shortKnown, m.listedThen = true, map[string]bool{}
			for _, node := range pool.Nodes {
				m.listedThen[node.ID] = true
			}
			// At the first look, with nobody waiting, it is an old one.
			if m.missing(now) {
				missing = m.size(pool) - len(m.present(pool))
			}
		}
		if came {
			cameIn[pool.Plan] = pool.ID
		}
		if missing == 0 && stuck == 0 {
			continue
		}
		failed[pool.Plan] = true
		avoid := Undelivered
		if p.deadPools(pool.Plan, v) >= manyDeadPools {
			avoid = UndeliveredOften
		}
		until := p.unavailable.MarkUndelivered(pool.Plan, avoid)
		log.FromContext(ctx).Error(nil, "VKE accepted a request for nodes that did not come; their plan is avoided for a while",
			"plan", pool.Plan, "node-pool-id", pool.ID, "never-listed", missing, "still-pending", stuck, "until", until)
	}
	for plan, poolID := range cameIn {
		if !failed[plan] && p.unavailable.Delivered(plan) {
			log.FromContext(ctx).Info("a node that had been given up on has come; its plan is used again", "plan", plan, "node-pool-id", poolID)
		}
	}
}

// newlyStuck counts the nodes of a pool that have just been pending for
// StuckNodeAfter. Those that were pending at the first look and that no
// NodeClaim has any more were given up on by an earlier controller. The caller
// holds mu.
func (p *Provider) newlyStuck(pool vultr.NodePool, v *view) int {
	stuck := 0
	for _, node := range pool.Nodes {
		if _, pending := p.pendingSince[node.ID]; !pending {
			continue
		}
		holder, held := v.holder[node.ID]
		stuckNow := p.stuck(node.ID, p.clock.Now())
		switch {
		case p.stuckKnown[node.ID]:
			if !stuckNow && held && !holder.Deleting {
				delete(p.stuckKnown, node.ID) // somebody waits for it again
			}
		case stuckNow:
			p.stuckKnown[node.ID] = true
			stuck++
		case v.before.first && (!held || holder.Deleting):
			p.stuckKnown[node.ID] = true
		}
	}
	return stuck
}

// deadPools counts the pools of a plan that have no working node, and from
// which none is expected any more. One that is active and empty does not count,
// since it can be deleted. The caller holds mu.
func (p *Provider) deadPools(plan string, v *view) int {
	now, dead := p.clock.Now(), 0
	for _, pool := range v.pools {
		if !Shared(pool) || pool.Plan != plan || pool.Status == statusDeleting {
			continue
		}
		m := p.memoryOf(pool.ID)
		present := m.present(pool)
		if (len(present) > 0 || m.missing(now) && pool.Status != statusActive) && !slices.ContainsFunc(present, func(n vultr.Node) bool { return !p.stuck(n.ID, now) }) {
			dead++
		}
	}
	return dead
}
