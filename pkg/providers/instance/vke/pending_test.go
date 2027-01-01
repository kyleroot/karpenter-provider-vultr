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
)

// Nodes stay pending for ever, as one did on VKE on 2026-12-22, or are never
// listed, which has not been seen, while NodeClaims come and go and the
// controller restarts. This is what test/model/Listings.tla checks in the
// design.
//
// Always: no node has two NodeClaims, no node of a NodeClaim that is not being
// deleted goes, no pool is resized downwards, and a launch is only refused
// while the plan is avoided. VKE has only one plan here, so pods then wait.
// Once VKE sets nodes up again, the plan is avoided for no longer than the
// nodes asked for before that call for; and when that is over, every pod has a
// node before core would give the launch up. In the end every NodeClaim has an
// active node, and nothing else is left but the pools that VKE refuses to
// delete.
func TestNodesThatStayPendingOrNeverCome(t *testing.T) {
	const (
		launchTimeout       = 5 * time.Minute  // core's LaunchTimeout
		registrationTimeout = 15 * time.Minute // core's RegistrationTimeout
		lateTicks           = 6                // minutes: later than the provider waits
	)
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		launchedAt, wantedAt := map[string]time.Time{}, map[string]time.Time{}
		next := 0
		pods := 0 // those that wait and have no NodeClaim

		uids := func() []string { return slices.Sorted(maps.Keys(f.cluster.claims)) }
		status := func() map[string]string {
			out := map[string]string{}
			for _, pool := range f.api.Pools() {
				for _, n := range pool.Nodes {
					out[n.ID] = n.Status
				}
			}
			return out
		}
		launch := func(t *rapid.T, uid string) {
			if _, ok := wantedAt[uid]; !ok {
				wantedAt[uid] = f.clock.Now()
			}
			inst, err := f.launch(request(uid))
			switch {
			case errors.Is(err, instance.ErrInsufficientCapacity):
				if !f.unavailable.IsUnavailable(plan) {
					t.Fatalf("%s was refused, though the plan is not avoided", uid)
				}
				f.cluster.remove(uid) // as core does
				pods++
			case err == nil:
				launchedAt[uid] = f.clock.Now()
				if _, ok := status()[inst.ID]; !ok {
					t.Fatalf("%s was given %s, which VKE does not list", uid, inst.ID)
				}
			case !errors.Is(err, instance.ErrPending):
				t.Fatalf("Create: %v", err)
			}
		}
		remove := func(t *rapid.T, uid string) {
			claim := f.cluster.claims[uid]
			claim.Deleting = true
			f.cluster.set(claim)
			if claim.InstanceID == "" { // core does not call Delete then
				f.cluster.remove(uid)
				return
			}
			if err := f.p.Delete(f.ctx, uid, claim.InstanceID); errors.Is(err, instance.ErrNotFound) {
				f.cluster.remove(uid)
			} else if err != nil {
				t.Fatalf("Delete: %v", err)
			}
		}
		// minute is what core and garbage collection do every minute.
		minute := func(t *rapid.T) {
			for _, uid := range uids() {
				claim := f.cluster.claims[uid]
				switch {
				case claim.Deleting:
					remove(t, uid)
				case claim.InstanceID == "":
					launch(t, uid)
				case status()[claim.InstanceID] == fake.StatusActive:
					f.cluster.registered[claim.InstanceID] = true
				case f.clock.Now().Sub(launchedAt[uid]) >= registrationTimeout:
					remove(t, uid)
					pods++
				}
				if c, ok := f.cluster.claims[uid]; ok && c.InstanceID == "" && !c.Deleting && f.clock.Since(wantedAt[uid]) >= launchTimeout {
					remove(t, uid)
					pods++
				}
			}
			// The scheduler makes no NodeClaim for a plan that is avoided.
			for n := pods; n > 0 && !f.unavailable.IsUnavailable(plan); n-- {
				pods--
				launch(t, fmt.Sprint("u", next))
				next++
			}
			f.collect(t)
			f.api.Tick()
			f.clock.Step(time.Minute)
		}

		t.Repeat(map[string]func(*rapid.T){
			"launch": func(t *rapid.T) {
				launch(t, fmt.Sprint("u", next))
				next++
			},
			"delete": func(t *rapid.T) {
				if len(f.cluster.claims) == 0 {
					t.Skip("no nodeclaim")
				}
				remove(t, rapid.SampledFrom(uids()).Draw(t, "uid"))
			},
			"what becomes of new nodes": func(t *rapid.T) {
				f.api.NeverActive = rapid.Bool().Draw(t, "stay pending")
				f.api.NodeDelay = rapid.SampledFrom([]int{0, 0, lateTicks, never}).Draw(t, "listed after")
			},
			"time passes": func(t *rapid.T) {
				for range rapid.SampledFrom([]int{1, 4, 16}).Draw(t, "minutes") {
					minute(t)
				}
			},
			"restart": func(*rapid.T) { f.restart() },
			"": func(t *rapid.T) {
				if f.api.Shrunk != 0 {
					t.Fatal("a pool was resized downwards")
				}
				has, listed := map[string]string{}, status()
				for uid, c := range f.cluster.claims {
					if c.InstanceID == "" {
						continue
					}
					if other, ok := has[c.InstanceID]; ok {
						t.Fatalf("%s and %s both have node %s", uid, other, c.InstanceID)
					}
					has[c.InstanceID] = uid
					if _, ok := listed[c.InstanceID]; !ok && !c.Deleting {
						t.Fatalf("node %s of %s, which is not being deleted, is gone", c.InstanceID, uid)
					}
				}
			},
		})

		f.api.NeverActive, f.api.NodeDelay = false, 0
		// The last node asked for before may be listed late, and then stay
		// pending.
		for range lateTicks + (registrationTimeout+time.Minute)/time.Minute {
			minute(t)
		}
		if e, ok := f.unavailable.Get(plan); ok {
			left := e.Until.Sub(f.clock.Now())
			if left > vke.UndeliveredOften || left > vke.Undelivered && len(f.api.Pools()) < 3 {
				t.Fatalf("the plan is avoided for %s more, with %d pools", left, len(f.api.Pools()))
			}
			for f.unavailable.IsUnavailable(plan) {
				minute(t)
			}
		}
		for range launchTimeout / time.Minute {
			minute(t)
		}
		if f.unavailable.IsUnavailable(plan) || pods > 0 {
			t.Fatalf("%d pods still wait; pools: %+v", pods, f.api.Pools())
		}
		for _, uid := range uids() {
			if c := f.cluster.claims[uid]; !c.Deleting && c.InstanceID == "" {
				t.Fatalf("%s still has no node; pools: %+v", uid, f.api.Pools())
			}
		}
		for range 40 {
			minute(t)
		}
		holder, listed := map[string]bool{}, status()
		for uid, c := range f.cluster.claims {
			holder[c.InstanceID] = true
			if !c.Deleting && listed[c.InstanceID] != fake.StatusActive {
				t.Fatalf("%s has node %q, which is not active; pools: %+v", uid, c.InstanceID, f.api.Pools())
			}
		}
		for _, pool := range f.api.Pools() {
			// VKE deletes no pool, and no node of a pool, that is pending.
			if pool.Status == fake.StatusPending {
				continue
			}
			for _, n := range pool.Nodes {
				if n.Status == fake.StatusActive && !holder[n.ID] {
					t.Fatalf("node %s has no NodeClaim: %+v", n.ID, pool)
				}
			}
			if len(pool.Nodes) == 0 {
				t.Fatalf("pool %s has no node", pool.ID)
			}
		}
	})
}
