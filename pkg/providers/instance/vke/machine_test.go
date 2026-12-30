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

package vke_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// State machine: NodeClaims are launched, retried and deleted, and vanish, at
// random, while API calls fail before or after taking effect, nodes take time
// to be listed, to become active and to go, the reported sizes trail, plans
// sell out, VKE replaces and recycles nodes, the controller restarts, garbage collection
// runs, and pools the provider does not own come and go.
//
// Always: no node is given to two NodeClaims; no node of a NodeClaim that is
// not being deleted goes, unless VKE replaces it; no pool is ever resized
// downwards; pools the provider does not own are left alone; and no pool is
// created while one of its kind could plainly be grown; and the replacement of
// a node that VKE is recycling is neither handed out nor deleted. Once everything has
// settled, there is exactly one node for each NodeClaim, and no empty pool.
func TestNodesMatchNodeClaims(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		f.api.NodeDelay = rapid.IntRange(0, 2).Draw(t, "node delay")
		f.api.ActiveDelay = rapid.IntRange(0, 2).Draw(t, "active delay")
		f.api.DeleteDelay = rapid.IntRange(0, 2).Draw(t, "delete delay")
		f.api.NodeDeleteDelay = rapid.IntRange(0, 2).Draw(t, "node delete delay")
		f.api.CountLag = rapid.IntRange(0, 1).Draw(t, "count lag")
		f.api.PendingRefusesChange = rapid.Bool().Draw(t, "pending refuses change")
		f.api.PoolCap = rapid.SampledFrom([]int{0, 3, 5}).Draw(t, "pool cap")
		f.quota = f.api.PoolCap
		f.restart()

		plans := []string{plan, "vhp-4c-8gb-amd"}
		planOf := map[string]string{}
		foreign := map[string]bool{}
		soldOut := map[string]bool{}
		// held is the node each NodeClaim was given, for as long as it is
		// entitled to it.
		held := map[string]string{}
		// recycling is the replacement of each node VKE is recycling.
		recycling := map[string]string{}
		next := 0

		uids := func(pred func(vke.Claim) bool) []string {
			var out []string
			for uid, c := range f.cluster.claims {
				if pred(c) {
					out = append(out, uid)
				}
			}
			slices.Sort(out)
			return out
		}
		pick := func(t *rapid.T, pred func(vke.Claim) bool) string {
			from := uids(pred)
			if len(from) == 0 {
				t.Skip("no such nodeclaim")
			}
			return rapid.SampledFrom(from).Draw(t, "uid")
		}
		nodes := func() map[string]string {
			out := map[string]string{}
			for _, pool := range f.api.Pools() {
				for _, n := range pool.Nodes {
					out[n.ID] = pool.ID
				}
			}
			return out
		}
		tick := func() {
			f.api.Tick()
			f.clock.Step(time.Minute)
		}
		finishRecycling := func(id string) {
			f.api.FinishRecycle(nodes()[id], id)
			delete(recycling, id)
			for uid, c := range f.cluster.claims {
				if c.InstanceID == id { // core finds the instance gone
					delete(held, uid)
					c.Deleting = true
					f.cluster.set(c)
				}
			}
		}
		// steady says that VKE is not recycling the NodeClaim's node.
		steady := func(c vke.Claim) bool { return recycling[c.InstanceID] == "" }
		// growable says that there is a pool of the plan with nothing about
		// it that could keep it from being grown.
		growable := func(plan string) bool {
			return slices.ContainsFunc(f.api.Pools(), func(p vultr.NodePool) bool {
				return vke.Shared(p) && p.Plan == plan && p.Status == fake.StatusActive && !p.AutoScaler && len(p.Nodes) == p.NodeQuantity &&
					!slices.ContainsFunc(p.Nodes, func(n vultr.Node) bool { return n.Status != fake.StatusActive })
			})
		}
		launch := func(t *rapid.T, uid string, faults bool) error {
			fault := "none"
			if faults {
				fault = rapid.SampledFrom([]string{"none", "none", "list fails", "create fails", "create answer lost", "resize fails", "resize answer lost"}).Draw(t, "fault")
			}
			switch fault {
			case "list fails":
				f.api.FailNext(fake.OpListNodePools, fake.Before, errInjected)
			case "create fails":
				f.api.FailNext(fake.OpCreateNodePool, fake.Before, errInjected)
			case "create answer lost":
				f.api.FailNext(fake.OpCreateNodePool, fake.After, errInjected)
			case "resize fails":
				f.api.FailNext(fake.OpResizeNodePool, fake.Before, errInjected)
			case "resize answer lost":
				f.api.FailNext(fake.OpResizeNodePool, fake.After, errInjected)
			}
			couldGrow, created, pools := growable(planOf[uid]), f.api.Calls(fake.OpCreateNodePool), len(f.api.Pools())
			req := request(uid)
			req.Plan = planOf[uid]
			inst, err := f.launch(req)
			f.api.ClearFaults()
			if couldGrow && f.api.Calls(fake.OpCreateNodePool) != created {
				t.Fatalf("a pool was created although one of plan %s could be grown: %+v", planOf[uid], f.api.Pools())
			}
			switch {
			case err == nil:
				if inst.Plan != planOf[uid] || nodes()[inst.ID] != inst.PoolID {
					t.Fatalf("Create returned %+v; VKE has %v", inst, nodes())
				}
				for other, id := range held {
					if other != uid && id == inst.ID {
						t.Fatalf("node %s was given to %s and %s", id, other, uid)
					}
				}
				for old, replacement := range recycling {
					if inst.ID == replacement {
						t.Fatalf("%s was given %s, the replacement of %s, which VKE is recycling", uid, inst.ID, old)
					}
				}
				if had := held[uid]; had != "" && had != inst.ID {
					t.Fatalf("%s was given %s after %s", uid, inst.ID, had)
				}
				held[uid] = inst.ID
			case errors.Is(err, errInjected), errors.Is(err, instance.ErrPending):
			case errors.Is(err, instance.ErrQuotaExceeded):
				if pools < f.api.PoolCap || f.api.PoolCap == 0 {
					t.Fatalf("ErrQuotaExceeded with %d of %d pools", pools, f.api.PoolCap)
				}
			case errors.Is(err, instance.ErrInsufficientCapacity):
				if !soldOut[planOf[uid]] {
					t.Fatalf("ErrInsufficientCapacity for %s, which is in stock", planOf[uid])
				}
			default:
				t.Fatalf("Create: unexpected error: %v", err)
			}
			return err
		}
		remove := func(t *rapid.T, uid string) (gone bool) {
			claim := f.cluster.claims[uid]
			claim.Deleting = true
			f.cluster.set(claim)
			delete(held, uid)
			if claim.InstanceID == "" { // core does not call Delete then
				f.cluster.remove(uid)
				return true
			}
			err := f.p.Delete(f.ctx, uid, claim.InstanceID)
			switch {
			case errors.Is(err, instance.ErrNotFound):
				if _, left := nodes()[claim.InstanceID]; left {
					t.Fatalf("Delete said not found, but node %s is listed", claim.InstanceID)
				}
				f.cluster.remove(uid)
				return true
			case err != nil && !errors.Is(err, errInjected):
				t.Fatalf("Delete: unexpected error: %v", err)
			}
			return false
		}

		t.Repeat(map[string]func(*rapid.T){
			"launch": func(t *rapid.T) {
				uid := fmt.Sprint("u", next)
				next++
				planOf[uid] = rapid.SampledFrom(plans).Draw(t, "plan")
				_ = launch(t, uid, true)
			},
			"launch again": func(t *rapid.T) {
				_ = launch(t, pick(t, func(c vke.Claim) bool { return !c.Deleting && c.InstanceID == "" }), true)
			},
			"the node registers": func(t *rapid.T) {
				uid := pick(t, func(c vke.Claim) bool { return c.InstanceID != "" })
				f.cluster.registered[f.cluster.claims[uid].InstanceID] = true
			},
			"delete": func(t *rapid.T) {
				uid := pick(t, steady)
				switch rapid.SampledFrom([]string{"none", "none", "list fails", "delete fails", "delete answer lost"}).Draw(t, "fault") {
				case "list fails":
					f.api.FailNext(fake.OpListNodePools, fake.Before, errInjected)
				case "delete fails":
					f.api.FailNext(fake.OpDeleteNodePool, fake.Before, errInjected)
					f.api.FailNext(fake.OpDeleteNode, fake.Before, errInjected)
				case "delete answer lost":
					f.api.FailNext(fake.OpDeleteNodePool, fake.After, errInjected)
					// If the size trailed as well, the pool's last node could
					// be deleted as if it were not, which leaves a pool with a
					// place that has no node. VKE's size did not trail
					// (2026-12-26).
					if f.api.CountLag == 0 {
						f.api.FailNext(fake.OpDeleteNode, fake.After, errInjected)
					}
				}
				remove(t, uid)
				f.api.ClearFaults()
			},
			"a nodeclaim vanishes, its node stays": func(t *rapid.T) {
				uid := pick(t, steady)
				f.cluster.remove(uid)
				delete(held, uid)
			},
			"time passes": func(*rapid.T) { tick() },
			"collect":     func(t *rapid.T) { f.collect(t) },
			"restart": func(*rapid.T) {
				// If VKE went on listing a deleted node, and also was slow
				// to lower the size or to list new nodes, a controller that
				// has restarted would take that node for a spare one, or
				// the last node for one of two. Core would replace the
				// NodeClaim that is given such a node. VKE does none of
				// this (2026-12-26), and a restart takes longer than this.
				if f.api.CountLag > 0 || f.api.NodeDelay > 0 {
					for range max(f.api.NodeDeleteDelay, f.api.CountLag) {
						tick()
					}
				}
				f.restart()
			},
			"restock or sell out": func(t *rapid.T) {
				plan := rapid.SampledFrom(plans).Draw(t, "plan")
				soldOut[plan] = rapid.Bool().Draw(t, "sold out")
				f.api.SetOutOfStock(plan, soldOut[plan])
			},
			"add a pool Karpenter does not own": func(t *rapid.T) {
				if f.api.PoolCap > 0 && len(f.api.Pools()) >= f.api.PoolCap || len(foreign) > 1 {
					t.Skip("cluster is full")
				}
				labels := map[string]string{}
				if rapid.Bool().Draw(t, "lookalike") {
					// Looks like a pool to share but lacks the managed mark.
					for _, p := range f.api.Pools() {
						labels[vke.LabelPoolKey] = p.Labels[vke.LabelPoolKey]
					}
				}
				pool, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 2, Label: fmt.Sprint("system-", f.api.Calls(fake.OpCreateNodePool)), Plan: "system-plan", Labels: labels})
				if err != nil {
					t.Fatalf("adding a foreign pool: %v", err)
				}
				foreign[pool.ID] = true
			},
			"VKE replaces a node": func(t *rapid.T) {
				uid := pick(t, func(c vke.Claim) bool { return c.InstanceID != "" && !c.Deleting && steady(c) })
				id := f.cluster.claims[uid].InstanceID
				if f.api.ReplaceNodeByID(id) {
					// Core finds the instance gone and deletes the NodeClaim.
					delete(held, uid)
					claim := f.cluster.claims[uid]
					claim.Deleting = true
					f.cluster.set(claim)
				}
			},
			"VKE starts to recycle a node": func(t *rapid.T) {
				// A new node that is not listed yet would make up for the
				// one too many, and hide it. VKE lists nodes at once
				// (2026-12-26).
				if f.api.NodeDelay > 0 {
					t.Skip("nodes are listed late")
				}
				uid := pick(t, func(c vke.Claim) bool { return c.InstanceID != "" && !c.Deleting && steady(c) })
				id := f.cluster.claims[uid].InstanceID
				f.collect(t) // which looks at the pools every minute
				for _, pool := range f.api.Pools() {
					if pool.ID != nodes()[id] {
						continue
					}
					if pool.Status != fake.StatusActive || len(pool.Nodes) != pool.NodeQuantity {
						t.Skip("the pool is changing")
					}
					recycling[id] = f.api.StartRecycle(pool.ID, id)
				}
			},
			"VKE is done recycling a node": func(t *rapid.T) {
				if len(recycling) == 0 {
					t.Skip("none")
				}
				finishRecycling(rapid.SampledFrom(slices.Sorted(maps.Keys(recycling))).Draw(t, "node"))
			},
			"everything settles": func(t *rapid.T) {
				for _, id := range slices.Sorted(maps.Keys(recycling)) {
					finishRecycling(id)
				}
				for _, plan := range plans {
					soldOut[plan] = false
					f.api.SetOutOfStock(plan, false)
				}
				for range 12 {
					for _, uid := range uids(func(c vke.Claim) bool { return c.Deleting }) {
						remove(t, uid)
					}
					for _, uid := range uids(func(c vke.Claim) bool { return !c.Deleting && c.InstanceID == "" }) {
						if err := launch(t, uid, false); errors.Is(err, instance.ErrQuotaExceeded) {
							remove(t, uid)
						}
					}
					tick()
				}
				for range 5 {
					f.collect(t)
					tick()
				}
				want := 0
				for uid, c := range f.cluster.claims {
					if c.InstanceID == "" {
						t.Fatalf("%s still has no node; pools: %+v", uid, f.api.Pools())
					}
					want++
				}
				got := 0
				for _, p := range f.api.Pools() {
					if foreign[p.ID] {
						continue
					}
					got += len(p.Nodes)
					if len(p.Nodes) == 0 || len(p.Nodes) != p.NodeQuantity {
						t.Fatalf("pool %s has %d nodes and size %d", p.ID, len(p.Nodes), p.NodeQuantity)
					}
				}
				if got != want {
					t.Fatalf("%d nodes for %d NodeClaims: %+v", got, want, f.api.Pools())
				}
			},
			"": func(t *rapid.T) {
				if f.api.Shrunk != 0 {
					t.Fatal("a pool was resized downwards")
				}
				pools := f.api.Pools()
				if f.api.PoolCap > 0 && len(pools) > f.api.PoolCap {
					t.Fatalf("%d pools exceed the cap of %d", len(pools), f.api.PoolCap)
				}
				seenForeign := 0
				listed := nodes()
				for _, p := range pools {
					if foreign[p.ID] {
						seenForeign++
						if p.NodeQuantity != 2 || p.Status == fake.StatusDeleting {
							t.Fatalf("pool %s, which Karpenter does not own, was changed: %+v", p.ID, p)
						}
					} else if !vke.Owned(p) {
						t.Fatalf("pool %s is neither foreign nor owned", p.ID)
					}
				}
				if seenForeign != len(foreign) {
					t.Fatalf("%d of %d pools Karpenter does not own are left", seenForeign, len(foreign))
				}
				for uid, id := range held {
					if _, ok := listed[id]; !ok {
						t.Fatalf("node %s of NodeClaim %s, which is not being deleted, is gone", id, uid)
					}
				}

				for old, replacement := range recycling {
					if _, ok := listed[replacement]; !ok {
						t.Fatalf("node %s is gone, the replacement of %s, which VKE is recycling", replacement, old)
					}
				}

				instances, err := f.p.List(f.ctx)
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				seen := map[string]bool{}
				for _, inst := range instances {
					if seen[inst.ID] || listed[inst.ID] != inst.PoolID || foreign[inst.PoolID] {
						t.Fatalf("List returned %+v; VKE has %v", inst, listed)
					}
					seen[inst.ID] = true
					if got, err := f.p.Get(f.ctx, inst.ID); err != nil || got.PoolID != inst.PoolID {
						t.Fatalf("Get(%s) = %+v, %v", inst.ID, got, err)
					}
				}
				for id, pool := range listed {
					if !seen[id] && !foreign[pool] {
						t.Fatalf("List left out node %s of pool %s", id, pool)
					}
				}
			},
		})
	})
}
