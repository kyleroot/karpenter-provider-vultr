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

package garbagecollection_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	clocktesting "k8s.io/utils/clock/testing"
	"pgregory.net/rapid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/test"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/garbagecollection"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// testClock is a fake clock on which waiting takes no real time.
type testClock struct{ *clocktesting.FakeClock }

func (c testClock) After(d time.Duration) <-chan time.Time {
	c.Step(d)
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

func newClock() testClock {
	return testClock{clocktesting.NewFakeClock(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC))}
}

func nodeClaim(uid string) *karpv1.NodeClaim {
	return &karpv1.NodeClaim{ObjectMeta: metav1.ObjectMeta{Name: "claim-" + uid, UID: types.UID(uid)}}
}

// oldestRefusal is the gauge of the longest refusal.
func oldestRefusal(t metricstest.T) float64 {
	return metricstest.Value(t, "karpenter_vultr_node_pool_oldest_refused_deletion_seconds", nil)
}

// fixture is garbage collection on the VKE provider and the fake API.
type fixture struct {
	events *test.EventRecorder
	ctx    context.Context
	api    *fake.API
	kube   client.Client
	clock  testClock
	pools  *vke.Provider
	gc     *garbagecollection.Controller
}

func newFixture() *fixture {
	api, clk, recorder := fake.NewAPI(), newClock(), test.NewEventRecorder()
	kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	pools := vke.NewProvider(api, vke.NewCluster(kube), clk, cache.NewUnavailableOfferings(clk, cache.UnavailableOfferingsTTL), vke.Options{
		ClusterID: fake.ClusterID, NodeWait: time.Nanosecond, NodePoll: time.Nanosecond, Gather: time.Nanosecond,
	})
	return &fixture{
		ctx: context.Background(), api: api, kube: kube, clock: clk, pools: pools, events: recorder,
		gc: garbagecollection.NewController(kube, pools, clk, recorder),
	}
}

// launch makes a NodeClaim and launches it, and records its instance.
func (f *fixture) launch(t rapid.TB, uid, plan string) *karpv1.NodeClaim {
	t.Helper()
	claim := nodeClaim(uid)
	claim.Finalizers = []string{"test/keep"}
	if err := f.kube.Create(f.ctx, claim); err != nil {
		t.Fatal(err)
	}
	inst, err := f.pools.Create(f.ctx, instance.CreateRequest{NodeClaimName: claim.Name, NodeClaimUID: uid, Plan: plan})
	if err != nil {
		t.Fatalf("launching %s: %v", uid, err)
	}
	claim.Status.ProviderID = instance.ProviderID(inst.ID)
	if err := f.kube.Update(f.ctx, claim); err != nil {
		t.Fatal(err)
	}
	return claim
}

// lose removes a NodeClaim without its instance being deleted.
func (f *fixture) lose(t rapid.TB, claim *karpv1.NodeClaim) {
	t.Helper()
	claim.Finalizers = nil
	if err := f.kube.Update(f.ctx, claim); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Delete(f.ctx, claim); client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
}

func (f *fixture) pass(t rapid.TB) {
	t.Helper()
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatalf("garbage collection: %v", err)
	}
}

func (f *fixture) nodes() []string {
	var out []string
	for _, p := range f.api.Pools() {
		for _, n := range p.Nodes {
			out = append(out, instance.ProviderID(n.ID))
		}
	}
	return out
}

// An orphaned node goes after the grace period, and the others of its pool
// stay. With the last of them goes the pool.
func TestOrphanedNodeIsTakenOutOfItsPool(t *testing.T) {
	f := newFixture()
	gone, kept := f.launch(t, "gone", "p"), f.launch(t, "kept", "p")
	f.lose(t, gone)
	f.pass(t)
	f.clock.Step(garbagecollection.GracePeriod - time.Second)
	f.pass(t)
	if len(f.nodes()) != 2 {
		t.Fatalf("nodes %v before the grace period ended, want two", f.nodes())
	}
	f.clock.Step(2 * time.Second)
	f.pass(t)
	if got := f.nodes(); !slices.Equal(got, []string{kept.Status.ProviderID}) {
		t.Fatalf("nodes %v, want only %s", got, kept.Status.ProviderID)
	}
	f.lose(t, kept)
	f.pass(t)
	f.clock.Step(garbagecollection.GracePeriod)
	f.pass(t)
	if pools := f.api.Pools(); len(pools) != 0 {
		t.Errorf("pools left: %+v", pools)
	}
}

func TestListFailureDeletesNothing(t *testing.T) {
	f := newFixture()
	f.lose(t, f.launch(t, "gone", "p"))
	f.pass(t)
	f.clock.Step(garbagecollection.GracePeriod)
	f.api.FailNext(fake.OpListNodePools, fake.Before, errors.New("boom"))
	if _, err := f.gc.Reconcile(f.ctx); err == nil {
		t.Fatal("expected the listing failure to be reported")
	}
	if len(f.nodes()) != 1 {
		t.Fatal("a node was deleted although listing failed")
	}
}

// Owned pools of an earlier version that name no NodeClaim are collected. A
// pool the provider does not own never is, whatever its labels say.
func TestOnlyOwnedPoolsAreCollected(t *testing.T) {
	f := newFixture()
	add := func(labels map[string]string) string {
		pool, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: fmt.Sprint("x-", len(f.api.Pools())), Plan: "p", Labels: labels})
		if err != nil {
			t.Fatal(err)
		}
		return pool.ID
	}
	add(map[string]string{vke.LabelManaged: vke.ManagedPerClaim})
	add(map[string]string{vke.LabelManaged: vke.ManagedPerClaim, vke.LabelNodeClaimUID: ""})
	add(map[string]string{vke.LabelManaged: vke.ManagedPerClaim, vke.LabelNodeClaimUID: "nobody"})
	add(map[string]string{vke.LabelManaged: vke.ManagedShared, vke.LabelPoolKey: "k"})
	want := []string{
		add(nil),
		add(map[string]string{vke.LabelNodeClaimUID: "nobody"}),
		add(map[string]string{vke.LabelManaged: "false", vke.LabelPoolKey: "k"}),
	}
	if err := f.kube.Create(f.ctx, nodeClaim("u")); err != nil {
		t.Fatal(err)
	}
	want = append(want, add(map[string]string{vke.LabelManaged: vke.ManagedPerClaim, vke.LabelNodeClaimUID: "u"}))
	f.pass(t)
	if len(f.api.Pools()) != 8 {
		t.Fatalf("%d pools before the grace period, want 8", len(f.api.Pools()))
	}
	f.clock.Step(garbagecollection.GracePeriod)
	f.pass(t)
	var got []string
	for _, p := range f.api.Pools() {
		got = append(got, p.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pools %v left, want %v", got, want)
	}
}

// Each pass publishes the managed pools by status and how long the longest
// pending one has been so, and a collected node moves the counter.
func TestPassPublishesThePools(t *testing.T) {
	pools := func(status string) float64 {
		return metricstest.Value(t, "karpenter_vultr_node_pools", map[string]string{"status": status})
	}
	oldest := func() float64 { return metricstest.Value(t, "karpenter_vultr_node_pool_oldest_pending_seconds", nil) }
	collected := func() float64 { return metricstest.Value(t, "karpenter_vultr_node_pools_garbage_collected_total", nil) }

	f := newFixture()
	a := f.launch(t, "a", "p")
	// A pool the provider does not own is not counted.
	if _, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{Label: "theirs", Plan: "p", NodeQuantity: 1}); err != nil {
		t.Fatal(err)
	}
	f.api.ActiveDelay = 5
	f.launch(t, "b", "q")
	f.pass(t)
	f.clock.Step(10 * time.Minute)
	f.pass(t)
	if pools("active") != 1 || pools("pending") != 1 || pools("other") != 0 {
		t.Errorf("pools: active %v, pending %v, other %v; want 1, 1, 0", pools("active"), pools("pending"), pools("other"))
	}
	if math.Abs(oldest()-600) > 1 {
		t.Errorf("oldest pending = %v s, want 600", oldest())
	}

	before := collected()
	f.lose(t, a)
	for range 2 {
		f.pass(t)
		f.clock.Step(garbagecollection.GracePeriod)
	}
	if got := collected() - before; got != 1 {
		t.Errorf("collected counter moved by %v, want 1", got)
	}
	f.pass(t)
	if pools("active") != 0 || pools("pending") != 1 {
		t.Errorf("after collection: active %v, pending %v; want 0, 1", pools("active"), pools("pending"))
	}
}

// What happened live on 2026-12-22: an instance never started, its pool
// stayed pending, and VKE refused to delete it. The NodeClaim gets a warning
// once that has lasted for StuckAfter, and not before.
func TestStuckNodeIsReportedOnItsNodeClaim(t *testing.T) {
	f := newFixture()
	f.api.NeverActive = true
	f.launch(t, "stuck", "p")
	// A stuck node with no NodeClaim has nothing to carry the event.
	f.lose(t, f.launch(t, "orphan", "q"))
	f.api.NeverActive = false
	f.launch(t, "fine", "r")
	f.pass(t)
	f.clock.Step(garbagecollection.StuckAfter - time.Second)
	f.pass(t)
	if got := f.events.Calls(garbagecollection.ReasonNodePoolStuckPending); got != 0 {
		t.Fatalf("%d warnings before the node had been pending long enough", got)
	}
	f.clock.Step(time.Second)
	f.pass(t)
	if got := f.events.Calls(garbagecollection.ReasonNodePoolStuckPending); got != 1 {
		t.Fatalf("%d warnings, want 1", got)
	}
	evt := f.events.Events()[0]
	if claim, ok := evt.InvolvedObject.(*karpv1.NodeClaim); !ok || claim.UID != "stuck" {
		t.Errorf("the warning is on %+v, want the NodeClaim of the stuck node", evt.InvolvedObject)
	}
	if evt.Type != "Warning" || !strings.Contains(evt.Message, "pending for 30m") {
		t.Errorf("event = %s %q", evt.Type, evt.Message)
	}
	if got := len(f.nodes()); got != 3 {
		t.Errorf("%d nodes left, want 3", got)
	}
}

// A pool that VKE calls active but refuses to delete, as on 2026-12-22, is
// reported on its NodeClaim once that has lasted for RefusedAfter, with
// VKE's answer, and no more once VKE lets it go.
func TestRefusedDeletionIsReportedOnItsNodeClaim(t *testing.T) {
	f := newFixture()
	claim := f.launch(t, "refused", "p")
	poolID := f.api.Pools()[0].ID
	f.api.SetRefusesDelete(poolID, true)
	if err := f.kube.Delete(f.ctx, claim); err != nil {
		t.Fatal(err)
	}
	id, err := instance.ParseProviderID(claim.Status.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	reconcile := func() {
		t.Helper()
		// Core asks again and again while the NodeClaim is being deleted.
		if err := f.pools.Delete(f.ctx, "refused", id); err != nil && !errors.Is(err, instance.ErrNotFound) {
			t.Fatal(err)
		}
		f.pass(t)
	}
	calls := func() int { return f.events.Calls(garbagecollection.ReasonNodePoolDeletionRefused) }

	reconcile()
	f.clock.Step(garbagecollection.RefusedAfter - time.Second)
	reconcile()
	if calls() != 0 {
		t.Fatalf("%d warnings before the refusal had lasted long enough", calls())
	}
	f.clock.Step(time.Second)
	reconcile()
	if calls() != 1 {
		t.Fatalf("%d warnings, want 1", calls())
	}
	if got := oldestRefusal(t); got != garbagecollection.RefusedAfter.Seconds() {
		t.Errorf("gauge = %v s, want %v", got, garbagecollection.RefusedAfter.Seconds())
	}
	evt := f.events.Events()[0]
	if owner, ok := evt.InvolvedObject.(*karpv1.NodeClaim); !ok || owner.UID != "refused" {
		t.Errorf("the warning is on %+v, want the NodeClaim", evt.InvolvedObject)
	}
	for _, want := range []string{"refused for 30m", poolID, id, `"active"`, "until all nodes are active"} {
		if !strings.Contains(evt.Message, want) {
			t.Errorf("message %q lacks %q", evt.Message, want)
		}
	}
	if evt.Type != "Warning" || len(evt.DedupeValues) == 0 || evt.DedupeTimeout < garbagecollection.Interval {
		t.Errorf("event = %+v, want a warning that is not repeated on every pass", evt)
	}
	if f.events.Calls(garbagecollection.ReasonNodePoolStuckPending) != 0 {
		t.Error("an active pool was reported as pending")
	}

	f.api.SetRefusesDelete(poolID, false)
	reconcile()
	if calls() != 1 || oldestRefusal(t) != 0 || len(f.api.Pools()) != 0 {
		t.Errorf("after VKE let go: %d warnings, gauge %v, %d pools; want 1, 0, 0", calls(), oldestRefusal(t), len(f.api.Pools()))
	}
}

// stubPools is a provider that says what a test tells it to.
type stubPools struct {
	machines  map[string]*vke.Machine
	answers   map[string]string // what Collect does: "", "refuses", "fails", "declines"
	collected []string
}

func (s *stubPools) Machines(context.Context) ([]vke.Machine, error) {
	var out []vke.Machine
	for _, id := range slices.Sorted(maps.Keys(s.machines)) {
		out = append(out, *s.machines[id])
	}
	return out, nil
}

func (s *stubPools) Collect(_ context.Context, m vke.Machine) (bool, error) {
	s.collected = append(s.collected, m.NodeID)
	switch s.answers[m.NodeID] {
	case "refuses":
		s.machines[m.NodeID].Refusal = "not now"
		return false, vke.ErrPending
	case "fails":
		return false, errors.New("boom")
	case "declines":
		return false, nil
	}
	delete(s.machines, m.NodeID)
	return true, nil
}

// State machine: nodes come, with every combination of what the provider can
// say about them; their NodeClaims are deleted, vanish and come back; time
// passes; and collection runs.
//
// On each pass, exactly these are deleted: the nodes that have had no
// NodeClaim for the grace period on every pass since, unless the provider
// says to keep them, and then only after StuckAfter, or never if the pool
// keeps its size. Exactly the NodeClaims get a warning whose node has been
// pending for StuckAfter, or whose deletion VKE has refused for RefusedAfter,
// and none gets both. The gauge is the longest refusal. A pass fails only if
// a deletion did, and a refusal is not that.
func TestPropertyPassesDoExactlyWhatIsDue(t *testing.T) {
	const alive, deleting, gone = "alive", "deleting", "gone"
	rapid.Check(t, func(t *rapid.T) {
		ctx, clk, recorder := context.Background(), newClock(), test.NewEventRecorder()
		kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
		pools := &stubPools{machines: map[string]*vke.Machine{}, answers: map[string]string{}}
		gc := garbagecollection.NewController(kube, pools, clk, recorder)
		claims := map[string]string{}
		orphaned, refused := map[string]time.Time{}, map[string]time.Time{}
		next := 0

		makeClaim := func(t *rapid.T, uid string) {
			claim := nodeClaim(uid)
			claim.Finalizers = []string{"test/keep"}
			if err := kube.Create(ctx, claim); err != nil {
				t.Fatal(err)
			}
			claims[uid] = alive
		}
		collect := func(t *rapid.T) {
			now := clk.Now()
			var wantCollected []string
			wantStuck, wantRefused, wantGauge, wantErr := 0, 0, 0.0, false
			for _, id := range slices.Sorted(maps.Keys(pools.machines)) {
				m := pools.machines[id]
				state, named := claims[m.NodeClaimUID]
				owned := named && state != gone
				stuck := !m.PendingSince.IsZero() && now.Sub(m.PendingSince) >= garbagecollection.StuckAfter
				if stuck && owned {
					wantStuck++
				}
				if m.Refusal == "" || m.Deleting || owned && state == alive {
					delete(refused, id)
				} else {
					if _, ok := refused[id]; !ok {
						refused[id] = now
					}
					lasted := now.Sub(refused[id])
					wantGauge = max(wantGauge, lasted.Seconds())
					if lasted >= garbagecollection.RefusedAfter && !stuck && owned {
						wantRefused++
					}
				}
				if m.Deleting || owned {
					delete(orphaned, id)
					continue
				}
				if _, ok := orphaned[id]; !ok {
					orphaned[id] = now
				}
				waited := now.Sub(orphaned[id])
				if waited < garbagecollection.GracePeriod || m.Keep && (m.KeepsSize || waited < garbagecollection.StuckAfter) {
					continue
				}
				wantCollected = append(wantCollected, id)
				switch pools.answers[id] {
				case "fails":
					wantErr = true
				case "refuses":
				default:
					delete(orphaned, id)
				}
			}
			pools.collected = nil
			stuckBefore := recorder.Calls(garbagecollection.ReasonNodePoolStuckPending)
			refusedBefore := recorder.Calls(garbagecollection.ReasonNodePoolDeletionRefused)
			_, err := gc.Reconcile(ctx)
			if (err != nil) != wantErr {
				t.Fatalf("pass = %v, want an error: %v", err, wantErr)
			}
			if !slices.Equal(pools.collected, wantCollected) {
				t.Fatalf("collected %v, want %v", pools.collected, wantCollected)
			}
			if got := recorder.Calls(garbagecollection.ReasonNodePoolStuckPending) - stuckBefore; got != wantStuck {
				t.Fatalf("%d pending nodes reported, want %d", got, wantStuck)
			}
			if got := recorder.Calls(garbagecollection.ReasonNodePoolDeletionRefused) - refusedBefore; got != wantRefused {
				t.Fatalf("%d refusals reported, want %d", got, wantRefused)
			}
			if got := oldestRefusal(t); got != wantGauge {
				t.Fatalf("gauge = %v s, want %v s", got, wantGauge)
			}
		}
		pick := func(t *rapid.T) *vke.Machine {
			if len(pools.machines) == 0 {
				t.Skip("no nodes")
			}
			return pools.machines[rapid.SampledFrom(slices.Sorted(maps.Keys(pools.machines))).Draw(t, "node")]
		}

		t.Repeat(map[string]func(*rapid.T){
			"a node comes": func(t *rapid.T) {
				id := fmt.Sprint("n", next)
				next++
				m := &vke.Machine{PoolID: rapid.SampledFrom([]string{"p", "q"}).Draw(t, "pool"), NodeID: id, PoolStatus: "active"}
				if rapid.Bool().Draw(t, "has a nodeclaim") {
					m.NodeClaimUID = "u" + id
					makeClaim(t, m.NodeClaimUID)
				}
				pools.machines[id] = m
			},
			"the provider sees a node otherwise": func(t *rapid.T) {
				m := pick(t)
				m.Keep, m.KeepsSize = rapid.Bool().Draw(t, "keep"), rapid.Bool().Draw(t, "keeps size")
				m.Deleting = rapid.IntRange(0, 4).Draw(t, "deleting") == 0
				m.Refusal = rapid.SampledFrom([]string{"", "not now"}).Draw(t, "refusal")
				m.PendingSince = time.Time{}
				if rapid.Bool().Draw(t, "pending") {
					m.PendingSince = clk.Now()
				}
				pools.answers[m.NodeID] = rapid.SampledFrom([]string{"", "refuses", "fails", "declines"}).Draw(t, "answer")
			},
			"a nodeclaim moves on": func(t *rapid.T) {
				m := pick(t)
				claim := &karpv1.NodeClaim{}
				switch claims[m.NodeClaimUID] {
				case alive:
					if err := kube.Delete(ctx, nodeClaim(m.NodeClaimUID)); err != nil {
						t.Fatal(err)
					}
					claims[m.NodeClaimUID] = deleting
				case deleting:
					if err := kube.Get(ctx, client.ObjectKeyFromObject(nodeClaim(m.NodeClaimUID)), claim); err != nil {
						t.Fatal(err)
					}
					claim.Finalizers = nil
					if err := kube.Update(ctx, claim); err != nil {
						t.Fatal(err)
					}
					claims[m.NodeClaimUID] = gone
				case gone:
					// Another NodeClaim is given the node.
					next++
					m.NodeClaimUID = fmt.Sprint("later", next)
					makeClaim(t, m.NodeClaimUID)
				default:
					t.Skip("no nodeclaim")
				}
			},
			"time passes": func(t *rapid.T) {
				clk.Step(time.Duration(rapid.IntRange(1, 1200).Draw(t, "seconds")) * time.Second)
			},
			"collect": collect,
			// Random steps seldom add up to just about one of the limits.
			"something lasts": func(t *rapid.T) {
				collect(t)
				d := rapid.SampledFrom([]time.Duration{garbagecollection.GracePeriod, garbagecollection.StuckAfter}).Draw(t, "limit")
				clk.Step(d - time.Duration(rapid.IntRange(0, 1).Draw(t, "seconds short"))*time.Second)
				collect(t)
			},
		})
	})
}
