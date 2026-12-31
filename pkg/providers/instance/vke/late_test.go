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
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// lateAPI answers a change with an error if late says so, and carries it out
// when land is called. Whether VKE ever does that is not known.
type lateAPI struct {
	*fake.API
	late func() bool
	todo []lateRequest
	now  func() time.Time
	// listed runs, once, after a listing has been read and before it is
	// answered.
	listed func()
}

type lateRequest struct {
	do    func()
	since time.Time
}

func (l *lateAPI) holds(do func()) bool {
	if !l.late() {
		return false
	}
	l.todo = append(l.todo, lateRequest{do, l.now()})
	return true
}

// land carries out one of the requests that are left.
func (l *lateAPI) land(i int) {
	request := l.todo[i]
	l.todo = slices.Delete(l.todo, i, i+1)
	request.do()
}

func (l *lateAPI) ListNodePools(ctx context.Context, cluster string) ([]vultr.NodePool, error) {
	pools, err := l.API.ListNodePools(ctx, cluster)
	if hook := l.listed; hook != nil {
		l.listed = nil
		hook()
	}
	return pools, err
}

func (l *lateAPI) CreateNodePool(ctx context.Context, cluster string, req vultr.NodePoolCreate) (*vultr.NodePool, error) {
	if l.holds(func() { _, _ = l.API.CreateNodePool(ctx, cluster, req) }) {
		return nil, errInjected
	}
	return l.API.CreateNodePool(ctx, cluster, req)
}

func (l *lateAPI) ResizeNodePool(ctx context.Context, cluster, pool string, size int) (*vultr.NodePool, error) {
	if l.holds(func() { _, _ = l.API.ResizeNodePool(ctx, cluster, pool, size) }) {
		return nil, errInjected
	}
	return l.API.ResizeNodePool(ctx, cluster, pool, size)
}

func (l *lateAPI) DeleteNode(ctx context.Context, cluster, pool, node string) error {
	if l.holds(func() { _ = l.API.DeleteNode(ctx, cluster, pool, node) }) {
		return errInjected
	}
	return l.API.DeleteNode(ctx, cluster, pool, node)
}

func (l *lateAPI) DeleteNodePool(ctx context.Context, cluster, pool string) error {
	if l.holds(func() { _ = l.API.DeleteNodePool(ctx, cluster, pool) }) {
		return errInjected
	}
	return l.API.DeleteNodePool(ctx, cluster, pool)
}

// lateFixture is a fixture whose next change, once late is set, is carried out
// only after its error.
type lateFixture struct {
	*fixture
	vke  *lateAPI
	late bool
}

func newLateFixture() *lateFixture {
	f := &lateFixture{fixture: newFixture()}
	f.vke = &lateAPI{API: f.api, now: f.clock.Now, late: func() bool {
		late := f.late
		f.late = false
		return late
	}}
	f.replace()
	f.started()
	return f
}

// replace starts another controller, which remembers nothing.
func (f *lateFixture) replace() {
	f.unavailable = cache.NewUnavailableOfferings(f.clock, cache.UnavailableOfferingsTTL)
	f.p = vke.NewProvider(f.vke, f.cluster, f.clock, f.unavailable, vke.Options{ClusterID: fake.ClusterID, NodeWait: 1, NodePoll: 1, Gather: 1})
}

func (f *lateFixture) listed(nodeID string) bool {
	return slices.ContainsFunc(f.api.Pools(), func(p vultr.NodePool) bool {
		return slices.ContainsFunc(p.Nodes, func(n vultr.Node) bool { return n.ID == nodeID })
	})
}

func (f *lateFixture) mustWait(t *testing.T, uid string) {
	t.Helper()
	if inst, err := f.launch(request(uid)); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch of %s = %+v, %v, want ErrPending", uid, inst, err)
	}
}

// After a pool's deletion without a clear answer, neither its nodes nor new
// ones in it are given out, since they would go with it.
func TestAPoolThatMayGoIsNotUsed(t *testing.T) {
	for _, collected := range []bool{false, true} {
		t.Run(fmt.Sprintf("collected=%v", collected), func(t *testing.T) {
			f := newLateFixture()
			a := f.mustLaunch(t, "a")
			f.late = true
			var err error
			if collected { // the node is free then
				f.cluster.remove("a")
				_, err = f.p.Collect(f.ctx, vke.Machine{PoolID: a.PoolID, NodeID: a.ID})
			} else {
				f.cluster.set(vke.Claim{Name: "claim-a", UID: "a", InstanceID: a.ID, Deleting: true})
				err = f.p.Delete(f.ctx, "a", a.ID)
			}
			if !errors.Is(err, errInjected) {
				t.Fatalf("deleting = %v", err)
			}
			f.mustWait(t, "b")
			f.clock.Step(vke.LeaveAlone - time.Second)
			f.mustWait(t, "b")
			f.vke.land(0)
			if b := f.mustLaunch(t, "b"); b.ID == a.ID || !f.listed(b.ID) {
				t.Fatalf("b has node %s, a had %s", b.ID, a.ID)
			}
		})
	}
}

// A look that listed the pool before it went must not give out its node,
// although another look has seen since that the pool is gone.
func TestAPoolThatWentDuringALookIsNotUsed(t *testing.T) {
	f := newLateFixture()
	a := f.mustLaunch(t, "a")
	f.cluster.remove("a")
	f.late = true
	if _, err := f.p.Collect(f.ctx, vke.Machine{PoolID: a.PoolID, NodeID: a.ID}); !errors.Is(err, errInjected) {
		t.Fatalf("Collect = %v", err)
	}
	f.vke.listed = func() {
		f.vke.land(0)
		f.clock.Step(vke.LeaveAlone)
		if _, err := f.p.Machines(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := f.launch(request("b")); err == nil && !f.listed(b.ID) {
		t.Fatalf("b was given node %s, which has gone", b.ID)
	}
}

// A resize names the size wanted. One that is carried out late would undo a
// larger one made meanwhile, and VKE would choose the node to remove.
func TestAPoolIsNotGrownWhileAResizeMayComeLate(t *testing.T) {
	f := newLateFixture()
	f.mustLaunch(t, "a")
	f.late = true
	if _, err := f.launch(request("b")); !errors.Is(err, errInjected) {
		t.Fatalf("launch = %v", err)
	}
	f.mustWait(t, "b")
	f.mustWait(t, "c")
	f.vke.land(0)
	f.mustLaunch(t, "b") // the node that came late
	f.mustWait(t, "c")
	f.wantSizes(t, 2) // and no other pool
	f.clock.Step(vke.LeaveAlone)
	f.mustLaunch(t, "c")
	f.wantSizes(t, 3)
	if f.api.Shrunk != 0 {
		t.Error("a resize lowered the size of a pool")
	}
}

// The creation of a pool names the pool, so one that is tried again before VKE
// has carried out the first does not lead to two pools.
func TestAPoolThatComesLateIsNotCreatedTwice(t *testing.T) {
	f := newLateFixture()
	f.late = true
	if _, err := f.launch(request("a")); !errors.Is(err, errInjected) {
		t.Fatalf("launch = %v", err)
	}
	f.mustLaunch(t, "a")
	f.vke.land(0)
	f.wantSizes(t, 1)
}

// The same when VKE carries it out just before it is tried again: the name is
// taken then. The NodeClaim gets the node of that pool, although another plan
// is asked for by now.
func TestAPoolThatComesBeforeTheNextAttemptIsUsed(t *testing.T) {
	f := newLateFixture()
	f.late = true
	if _, err := f.launch(request("a")); !errors.Is(err, errInjected) {
		t.Fatalf("launch = %v", err)
	}
	f.vke.listed = func() { f.vke.land(0) }
	if _, err := f.launch(request("a")); !vultr.IsNameTaken(err) {
		t.Fatalf("launch = %v, want that the name is taken", err)
	}
	other := request("a")
	other.Plan = "vhp-4c-8gb-amd"
	if inst, err := f.launch(other); err != nil || inst.Plan != plan {
		t.Fatalf("launch = %+v, %v, want the node of the first pool", inst, err)
	}
	f.wantSizes(t, 1)
}

// The answer to a request says what became of it, unless it is an error of the
// server or of the connection: only then is the pool left alone.
func TestAClearRefusalDoesNotHoldAPool(t *testing.T) {
	f := newLateFixture()
	f.mustLaunch(t, "a")
	f.api.FailNext(fake.OpResizeNodePool, fake.Before, &vultr.APIError{StatusCode: 429})
	if _, err := f.launch(request("b")); err == nil {
		t.Fatal("the launch did not fail")
	}
	f.mustLaunch(t, "b")
	f.wantSizes(t, 2)
}

// A stopped controller's record of a's node lands after the next controller
// has started. Until then the node looks free.
func TestANodeRecordedAfterATakeoverIsNotGivenAway(t *testing.T) {
	f := newLateFixture()
	f.want("a")
	a := f.mustCreate(t, "a")
	f.replace()
	f.mustWait(t, "b")
	f.clock.Step(vke.LeaveAlone - time.Second)
	f.mustWait(t, "b")
	f.cluster.set(vke.Claim{Name: "claim-a", UID: "a", NodePool: "default", InstanceID: a.ID})
	f.clock.Step(time.Second)
	if b := f.mustLaunch(t, "b"); b.ID == a.ID {
		t.Fatalf("a and b were both given node %s", a.ID)
	}
	f.wantSizes(t, 2)
}

// A provider that has just started uses the pools it creates itself, and other
// kinds of node do not wait. A standby replica may be old when it takes over:
// the time counts from when it first looks at the pools.
func TestOnlyPoolsFoundAtTheStartAreLeftAlone(t *testing.T) {
	f := newLateFixture()
	f.mustLaunch(t, "a")
	f.replace()
	f.clock.Step(24 * time.Hour)
	f.mustWait(t, "b")
	for _, uid := range []string{"c", "d"} {
		req := request(uid)
		req.Plan = "vhp-4c-8gb-amd"
		if _, err := f.launch(req); err != nil {
			t.Fatal(err)
		}
	}
	f.wantSizes(t, 1, 2)
	if can, err := f.p.Growable(f.ctx, request("b"), []string{plan}); err != nil || !can[plan] {
		t.Errorf("Growable = %v, %v; the pool can grow soon", can, err)
	}
}

// Property: whatever VKE carries out late, and whatever a stopped controller
// still records, within LeaveAlone, no node has two NodeClaims, no node in use
// goes, no pool is made smaller by a resize, and in the end every NodeClaim
// has a node.
func TestLateRequestsAndTakeovers(t *testing.T) {
	const step = 30 * time.Second
	rapid.Check(t, func(t *rapid.T) {
		f := newLateFixture()
		type record struct {
			uid, node string
			since     time.Time
		}
		var records, old []record // by this controller, and by stopped ones
		orphanSince := map[string]time.Time{}
		next := 0
		pick := func(pred func(vke.Claim) bool) string {
			var from []string
			for _, uid := range slices.Sorted(maps.Keys(f.cluster.claims)) {
				if pred(f.cluster.claims[uid]) {
					from = append(from, uid)
				}
			}
			if len(from) == 0 {
				t.Skip("no such nodeclaim")
			}
			return rapid.SampledFrom(from).Draw(t, "uid")
		}
		waitsFor := func(uid string) bool {
			return slices.ContainsFunc(records, func(r record) bool { return r.uid == uid })
		}
		write := func(r record) {
			if c, ok := f.cluster.claims[r.uid]; ok {
				c.InstanceID = r.node
				f.cluster.set(c)
			}
		}
		create := func(uid string) {
			inst, err := f.p.Create(f.ctx, request(uid))
			switch {
			case err == nil:
				records = append(records, record{uid, inst.ID, f.clock.Now()})
			case errors.Is(err, instance.ErrInsufficientCapacity) && f.unavailable.IsUnavailable(plan):
				// The deletion of a pool's last node, asked for by an earlier
				// controller, can leave a place that has no node. That looks
				// like a node that never came.
			case !errors.Is(err, instance.ErrPending) && !errors.Is(err, errInjected):
				t.Fatalf("Create(%s): %v", uid, err)
			}
		}
		remove := func(uid string) {
			c := f.cluster.claims[uid]
			c.Deleting = true
			f.cluster.set(c)
			if c.InstanceID == "" {
				f.cluster.remove(uid)
				return
			}
			switch err := f.p.Delete(f.ctx, uid, c.InstanceID); {
			case errors.Is(err, instance.ErrNotFound):
				f.cluster.remove(uid)
			case err != nil && !errors.Is(err, errInjected):
				t.Fatalf("Delete(%s): %v", uid, err)
			}
		}
		// collect is garbage collection with its grace period.
		collect := func() {
			machines, err := f.p.Machines(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			orphans := map[string]time.Time{}
			for _, m := range machines {
				if _, owned := f.cluster.claims[m.NodeClaimUID]; owned {
					continue
				}
				since, seen := orphanSince[m.ID()]
				if !seen {
					since = f.clock.Now()
				}
				orphans[m.ID()] = since
				if m.Keep || f.clock.Since(since) < 2*time.Minute {
					continue
				}
				if _, err := f.p.Collect(f.ctx, m); err != nil && !errors.Is(err, vke.ErrPending) && !errors.Is(err, errInjected) {
					t.Fatalf("Collect: %v", err)
				}
			}
			orphanSince = orphans
		}
		// tick lets time pass. What is late lands before LeaveAlone is over.
		tick := func() {
			due := func(since time.Time) bool { return f.clock.Since(since)+step >= vke.LeaveAlone }
			for i := 0; i < len(f.vke.todo); {
				if due(f.vke.todo[i].since) {
					f.vke.land(i)
				} else {
					i++
				}
			}
			old = slices.DeleteFunc(old, func(r record) bool {
				if due(r.since) {
					write(r)
					return true
				}
				return false
			})
			f.clock.Step(step)
		}
		noID := func(c vke.Claim) bool { return !c.Deleting && c.InstanceID == "" && !waitsFor(c.UID) }

		t.Repeat(map[string]func(*rapid.T){
			"launch": func(*rapid.T) {
				uid := fmt.Sprint("u", next)
				next++
				f.want(uid)
				create(uid)
			},
			"launch again":            func(*rapid.T) { create(pick(noID)) },
			"the next change is late": func(*rapid.T) { f.late = true },
			"a late request lands": func(t *rapid.T) {
				if len(f.vke.todo) == 0 {
					t.Skip("none")
				}
				f.vke.land(rapid.IntRange(0, len(f.vke.todo)-1).Draw(t, "request"))
			},
			"record": func(t *rapid.T) {
				if len(records) == 0 {
					t.Skip("none")
				}
				write(records[0])
				records = records[1:]
			},
			"a stopped controller's record lands": func(t *rapid.T) {
				if len(old) == 0 {
					t.Skip("none")
				}
				write(old[0])
				old = old[1:]
			},
			"another controller takes over": func(*rapid.T) {
				for _, r := range records {
					r.since = f.clock.Now()
					old = append(old, r)
				}
				records, orphanSince = nil, map[string]time.Time{}
				// What was asked just before may be as late as any.
				for i := range f.vke.todo {
					f.vke.todo[i].since = f.clock.Now()
				}
				f.replace()
				collect() // which comes at the start
			},
			"delete": func(*rapid.T) {
				remove(pick(func(c vke.Claim) bool { return !waitsFor(c.UID) }))
			},
			"collect":     func(*rapid.T) { collect() },
			"time passes": func(*rapid.T) { tick() },
			"everything settles": func(t *rapid.T) {
				f.late = false
				for _, r := range records {
					write(r)
				}
				records = nil
				for range 40 {
					tick()
					for _, uid := range slices.Sorted(maps.Keys(f.cluster.claims)) {
						if c := f.cluster.claims[uid]; c.Deleting {
							remove(uid)
						} else if c.InstanceID == "" {
							create(uid)
							for _, r := range records {
								write(r)
							}
							records = nil
						}
					}
					collect()
				}
				nodes := 0
				for _, pool := range f.api.Pools() {
					nodes += len(pool.Nodes)
				}
				if nodes != len(f.cluster.claims) {
					t.Fatalf("%d nodes for %d nodeclaims", nodes, len(f.cluster.claims))
				}
				for uid, c := range f.cluster.claims {
					if c.InstanceID == "" {
						t.Fatalf("%s has no node", uid)
					}
				}
			},
			"": func(t *rapid.T) {
				if f.api.Shrunk != 0 {
					t.Fatal("a resize lowered the size of a pool")
				}
				given := map[string]string{}
				give := func(uid, node string) {
					if other, taken := given[node]; taken && other != uid {
						t.Fatalf("node %s has nodeclaims %s and %s", node, other, uid)
					}
					given[node] = uid
					if !f.cluster.claims[uid].Deleting && !f.listed(node) {
						t.Fatalf("node %s of %s has gone", node, uid)
					}
				}
				for uid, c := range f.cluster.claims {
					if c.InstanceID != "" {
						give(uid, c.InstanceID)
					}
				}
				for _, r := range records {
					if _, exists := f.cluster.claims[r.uid]; exists {
						give(r.uid, r.node)
					}
				}
			},
		})
	})
}
