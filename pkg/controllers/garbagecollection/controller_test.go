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
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/clock"
	clocktesting "k8s.io/utils/clock/testing"
	"pgregory.net/rapid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/test"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/garbagecollection"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

type fixture struct {
	events *test.EventRecorder
	ctx    context.Context
	api    *fake.API
	kube   client.Client
	clock  *clocktesting.FakeClock
	pools  *vke.Provider
	gc     *garbagecollection.Controller
}

func newFixture() *fixture {
	api := fake.NewAPI()
	kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	fakeClock := clocktesting.NewFakeClock(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC))
	pools := vke.NewProvider(api, clock.RealClock{}, vke.Options{ClusterID: fake.ClusterID, NodeWait: time.Nanosecond, NodePoll: time.Nanosecond})
	recorder := test.NewEventRecorder()
	return &fixture{
		ctx: context.Background(), api: api, kube: kube, clock: fakeClock, pools: pools, events: recorder,
		gc: garbagecollection.NewController(kube, pools, fakeClock, recorder),
	}
}

func nodeClaim(uid string) *karpv1.NodeClaim {
	return &karpv1.NodeClaim{ObjectMeta: metav1.ObjectMeta{Name: "claim-" + uid, UID: types.UID(uid)}}
}

func (f *fixture) launch(uid string) error {
	_, err := f.pools.Create(f.ctx, instance.CreateRequest{NodeClaimName: "claim-" + uid, NodeClaimUID: uid, NodePoolName: "default", Plan: "vc2-2c-4gb"})
	return err
}

func (f *fixture) livePools() map[string]vultr.NodePool {
	out := map[string]vultr.NodePool{}
	for _, p := range f.api.Pools() {
		if p.Status != fake.StatusDeleting {
			out[p.ID] = p
		}
	}
	return out
}

func TestOrphanIsDeletedOnlyAfterTheGracePeriod(t *testing.T) {
	f := newFixture()
	if err := f.launch("gone"); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Create(f.ctx, nodeClaim("kept")); err != nil {
		t.Fatal(err)
	}
	if err := f.launch("kept"); err != nil {
		t.Fatal(err)
	}

	reconcile := func() {
		t.Helper()
		if _, err := f.gc.Reconcile(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	f.clock.Step(garbagecollection.GracePeriod - time.Second)
	reconcile()
	if len(f.livePools()) != 2 {
		t.Fatalf("%d pools left before the grace period ended, want 2", len(f.livePools()))
	}
	f.clock.Step(2 * time.Second)
	reconcile()
	left := f.livePools()
	if len(left) != 1 {
		t.Fatalf("%d pools left after the grace period, want 1", len(left))
	}
	for _, p := range left {
		if p.Labels[vke.LabelNodeClaimUID] != "kept" {
			t.Errorf("the pool with a NodeClaim was deleted and the orphan kept")
		}
	}
}

func TestPoolThatGetsItsNodeClaimBackIsSpared(t *testing.T) {
	f := newFixture()
	if err := f.launch("late"); err != nil {
		t.Fatal(err)
	}
	// First seen orphaned: the NodeClaim is not in the cache yet.
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Create(f.ctx, nodeClaim("late")); err != nil {
		t.Fatal(err)
	}
	f.clock.Step(10 * garbagecollection.GracePeriod)
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.livePools()) != 1 {
		t.Fatal("a pool whose NodeClaim appeared was deleted")
	}
	// Orphaned again later: the grace period starts over.
	if err := f.kube.Delete(f.ctx, nodeClaim("late")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.livePools()) != 1 {
		t.Fatal("the grace period did not start over")
	}
}

func TestListFailureDeletesNothing(t *testing.T) {
	f := newFixture()
	if err := f.launch("gone"); err != nil {
		t.Fatal(err)
	}
	f.api.FailNext(fake.OpListNodePools, fake.Before, errors.New("boom"))
	if _, err := f.gc.Reconcile(f.ctx); err == nil {
		t.Fatal("expected the listing failure to be reported")
	}
	if len(f.livePools()) != 1 {
		t.Fatal("a pool was deleted although listing failed")
	}
}

func TestOwnedPoolWithoutUIDLabelIsCollectedAfterGracePeriod(t *testing.T) {
	f := newFixture()
	// Owned pool with nodeclaim-uid label completely missing.
	if _, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{
		NodeQuantity: 1, Label: "missing-uid", Plan: "vc2-2c-4gb",
		Labels: map[string]string{vke.LabelManaged: "true"},
	}); err != nil {
		t.Fatal(err)
	}
	// Owned pool with empty nodeclaim-uid label.
	if _, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{
		NodeQuantity: 1, Label: "empty-uid", Plan: "vc2-2c-4gb",
		Labels: map[string]string{vke.LabelManaged: "true", vke.LabelNodeClaimUID: ""},
	}); err != nil {
		t.Fatal(err)
	}
	// Unowned pool with no labels at all must survive.
	foreign, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{
		NodeQuantity: 1, Label: "system", Plan: "system-plan",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.clock.Step(garbagecollection.GracePeriod - time.Second)
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.livePools()) != 3 {
		t.Fatalf("%d pools left before grace period ended, want 3", len(f.livePools()))
	}

	f.clock.Step(2 * time.Second)
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	left := f.livePools()
	if len(left) != 1 || left[foreign.ID].ID != foreign.ID {
		t.Fatalf("pools left = %+v, want only unowned pool %s", left, foreign.ID)
	}
}

// State machine: NodeClaims and their pools come and go, NodeClaims vanish
// without their pool being deleted, pools Karpenter does not own are added,
// API calls fail, and garbage collection runs at random moments.
//
// Always: a pool whose NodeClaim exists is never deleted, and neither is a
// pool Karpenter does not own. Once collection has run across a full grace
// period with a working API, no owned pool is left without a NodeClaim.
func TestNoPoolOutlivesItsNodeClaim(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		f.api.ActiveDelay = rapid.IntRange(0, 2).Draw(t, "active delay")
		f.api.DeleteDelay = rapid.IntRange(0, 2).Draw(t, "delete delay")
		claims := map[string]bool{} // uid -> NodeClaim object exists
		launched := map[string]bool{}
		foreign := map[string]bool{}
		next := 0

		existing := func() []string {
			var out []string
			for i := range next {
				if uid := fmt.Sprint("u", i); claims[uid] {
					out = append(out, uid)
				}
			}
			return out
		}
		collect := func(t *rapid.T) {
			if _, err := f.gc.Reconcile(f.ctx); err != nil {
				t.Fatalf("garbage collection: %v", err)
			}
		}

		t.Repeat(map[string]func(*rapid.T){
			"new nodeclaim": func(t *rapid.T) {
				uid := fmt.Sprint("u", next)
				next++
				if err := f.kube.Create(f.ctx, nodeClaim(uid)); err != nil {
					t.Fatalf("creating nodeclaim: %v", err)
				}
				claims[uid] = true
			},
			"launch": func(t *rapid.T) {
				uids := existing()
				if len(uids) == 0 {
					t.Skip("no nodeclaims")
				}
				uid := rapid.SampledFrom(uids).Draw(t, "uid")
				if rapid.Bool().Draw(t, "response lost") {
					f.api.FailNext(fake.OpCreateNodePool, fake.After, errors.New("lost"))
				}
				if err := f.launch(uid); err == nil {
					launched[uid] = true
				}
				f.api.ClearFaults()
			},
			"nodeclaim vanishes, pool stays": func(t *rapid.T) {
				uids := existing()
				if len(uids) == 0 {
					t.Skip("no nodeclaims")
				}
				uid := rapid.SampledFrom(uids).Draw(t, "uid")
				if err := f.kube.Delete(f.ctx, nodeClaim(uid)); err != nil {
					t.Fatalf("deleting nodeclaim: %v", err)
				}
				claims[uid] = false
			},
			"add a pool Karpenter does not own": func(t *rapid.T) {
				labels := map[string]string{}
				if rapid.Bool().Draw(t, "lookalike") {
					labels[vke.LabelNodeClaimUID] = "u-nobody"
				}
				pool, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: "system", Plan: "system-plan", Labels: labels})
				if err != nil {
					t.Fatalf("adding a foreign pool: %v", err)
				}
				foreign[pool.ID] = true
			},
			"collect": func(t *rapid.T) {
				switch rapid.SampledFrom([]string{"none", "none", "list fails", "delete fails"}).Draw(t, "fault") {
				case "list fails":
					f.api.FailNext(fake.OpListNodePools, fake.Before, errors.New("boom"))
				case "delete fails":
					f.api.FailNext(fake.OpDeleteNodePool, fake.Before, errors.New("boom"))
				}
				_, _ = f.gc.Reconcile(f.ctx)
				f.api.ClearFaults()
			},
			"time passes": func(t *rapid.T) {
				f.clock.Step(time.Duration(rapid.IntRange(1, 200).Draw(t, "seconds")) * time.Second)
				f.api.Tick()
			},
			"collect across a grace period": func(t *rapid.T) {
				collect(t)
				f.clock.Step(garbagecollection.GracePeriod)
				collect(t)
				// A pool that is still pending cannot be deleted; it
				// goes on a later pass, once it is active.
				for range f.api.NodeDelay + f.api.ActiveDelay {
					f.api.Tick()
					collect(t)
				}
				for range f.api.DeleteDelay {
					f.api.Tick()
				}
				for _, p := range f.api.Pools() {
					if vke.Owned(p) && !claims[p.Labels[vke.LabelNodeClaimUID]] {
						t.Fatalf("pool %s for vanished NodeClaim %s survived collection", p.ID, p.Labels[vke.LabelNodeClaimUID])
					}
				}
			},
			"": func(t *rapid.T) {
				live := f.livePools()
				owners := map[string]bool{}
				seenForeign := 0
				for id, p := range live {
					if foreign[id] {
						seenForeign++
						continue
					}
					owners[p.Labels[vke.LabelNodeClaimUID]] = true
				}
				if seenForeign != len(foreign) {
					t.Fatalf("%d of %d pools Karpenter does not own are left", seenForeign, len(foreign))
				}
				for uid := range launched {
					if claims[uid] && !owners[uid] {
						t.Fatalf("the pool of NodeClaim %s, which still exists, was deleted", uid)
					}
				}
			},
		})
	})
}

// Each pass publishes the managed pools by status and the age of the oldest
// one that is not active, and a collected pool moves the counter.
func TestPassPublishesThePools(t *testing.T) {
	pools := func(status string) float64 {
		return metricstest.Value(t, "karpenter_vultr_node_pools", map[string]string{"status": status})
	}
	oldest := func() float64 { return metricstest.Value(t, "karpenter_vultr_node_pool_oldest_pending_seconds", nil) }
	collected := func() float64 { return metricstest.Value(t, "karpenter_vultr_node_pools_garbage_collected_total", nil) }

	f := newFixture()
	if err := f.launch("a"); err != nil {
		t.Fatal(err)
	}
	// A pool the provider does not own is not counted.
	if _, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{Label: "theirs", Plan: "vc2-2c-4gb", NodeQuantity: 1}); err != nil {
		t.Fatal(err)
	}
	// The next pool's node is slow, so the pool stays pending.
	f.api.NodeDelay = 5
	if err := f.launch("b"); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending", err)
	}
	for _, uid := range []string{"a", "b"} {
		if err := f.kube.Create(f.ctx, nodeClaim(uid)); err != nil {
			t.Fatal(err)
		}
	}
	f.clock.Step(10 * time.Minute)
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if pools("active") != 1 || pools("pending") != 1 || pools("other") != 0 {
		t.Errorf("pools: active %v, pending %v, other %v; want 1, 1, 0", pools("active"), pools("pending"), pools("other"))
	}
	if oldest() != 600 {
		t.Errorf("oldest pending = %v s, want 600", oldest())
	}

	// The NodeClaim of the active pool goes; after the grace period so
	// does the pool.
	before := collected()
	if err := f.kube.Delete(f.ctx, nodeClaim("a")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.gc.Reconcile(f.ctx); err != nil {
			t.Fatal(err)
		}
		f.clock.Step(garbagecollection.GracePeriod)
	}
	if got := collected() - before; got != 1 {
		t.Errorf("collected counter moved by %v, want 1", got)
	}
	if _, err := f.gc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if pools("active") != 0 || pools("pending") != 1 {
		t.Errorf("after collection: active %v, pending %v; want 0, 1", pools("active"), pools("pending"))
	}
}

// What happened live on 2026-12-22: a pool's instance never started, the
// pool stayed pending, and VKE refused to delete it. The NodeClaim gets a
// warning once the pool has been pending for StuckAfter, and not before.
func TestStuckPoolIsReportedOnItsNodeClaim(t *testing.T) {
	f := newFixture()
	f.api.NeverActive = true
	if err := f.kube.Create(f.ctx, nodeClaim("stuck")); err != nil {
		t.Fatal(err)
	}
	if err := f.launch("stuck"); err != nil {
		t.Fatal(err)
	}
	// A stuck pool with no NodeClaim has nothing to carry the event.
	if err := f.launch("orphan"); err != nil {
		t.Fatal(err)
	}
	f.api.NeverActive = false
	if err := f.kube.Create(f.ctx, nodeClaim("fine")); err != nil {
		t.Fatal(err)
	}
	if err := f.launch("fine"); err != nil {
		t.Fatal(err)
	}

	reconcile := func() {
		t.Helper()
		if _, err := f.gc.Reconcile(f.ctx); err != nil {
			t.Fatalf("a stuck pool must not fail the pass: %v", err)
		}
	}
	f.clock.Step(garbagecollection.StuckAfter - time.Second)
	reconcile()
	if got := f.events.Calls(garbagecollection.ReasonNodePoolStuckPending); got != 0 {
		t.Fatalf("%d warnings before the pool had been pending long enough", got)
	}
	f.clock.Step(time.Second)
	reconcile()
	if got := f.events.Calls(garbagecollection.ReasonNodePoolStuckPending); got != 1 {
		t.Fatalf("%d warnings, want 1", got)
	}
	evt := f.events.Events()[0]
	if claim, ok := evt.InvolvedObject.(*karpv1.NodeClaim); !ok || claim.UID != "stuck" {
		t.Errorf("the warning is on %+v, want the NodeClaim of the stuck pool", evt.InvolvedObject)
	}
	if evt.Type != "Warning" || !strings.Contains(evt.Message, "pending for 30m") {
		t.Errorf("event = %s %q", evt.Type, evt.Message)
	}
	// Nothing was deleted that should not have been, and the stuck pools
	// are still there.
	if got := len(f.livePools()); got != 3 {
		t.Errorf("%d pools left, want 3", got)
	}
}

// State machine: pools that become active and pools that never do are
// launched, NodeClaims vanish, time passes and collection runs.
//
// Always: a pass never fails because of a stuck pool; on each pass exactly
// the NodeClaims that exist and whose pool has been pending for StuckAfter
// get a warning; a stuck pool is never deleted; and once collection has run
// across a grace period, every pool without a NodeClaim that could be
// deleted is gone.
func TestStuckPoolsAreReportedAndDoNotBlockCollection(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		claims := map[string]bool{}
		stuck := map[string]bool{}
		next := 0

		wantWarnings := func() int {
			n := 0
			for _, p := range f.api.Pools() {
				uid := p.Labels[vke.LabelNodeClaimUID]
				if p.Status == fake.StatusPending && claims[uid] && f.clock.Since(p.CreatedAt()) >= garbagecollection.StuckAfter {
					n++
				}
			}
			return n
		}
		collect := func(t *rapid.T) {
			before, want := f.events.Calls(garbagecollection.ReasonNodePoolStuckPending), wantWarnings()
			if _, err := f.gc.Reconcile(f.ctx); err != nil {
				t.Fatalf("garbage collection: %v", err)
			}
			if got := f.events.Calls(garbagecollection.ReasonNodePoolStuckPending) - before; got != want {
				t.Fatalf("%d warnings in a pass, want %d", got, want)
			}
		}

		t.Repeat(map[string]func(*rapid.T){
			"launch": func(t *rapid.T) {
				uid := fmt.Sprint("u", next)
				next++
				f.api.NeverActive = rapid.Bool().Draw(t, "never active")
				stuck[uid] = f.api.NeverActive
				if err := f.kube.Create(f.ctx, nodeClaim(uid)); err != nil {
					t.Fatalf("creating nodeclaim: %v", err)
				}
				if err := f.launch(uid); err != nil {
					t.Fatalf("launching: %v", err)
				}
				claims[uid] = true
			},
			"nodeclaim vanishes, pool stays": func(t *rapid.T) {
				var uids []string
				for i := range next {
					if uid := fmt.Sprint("u", i); claims[uid] {
						uids = append(uids, uid)
					}
				}
				if len(uids) == 0 {
					t.Skip("no nodeclaims")
				}
				uid := rapid.SampledFrom(uids).Draw(t, "uid")
				if err := f.kube.Delete(f.ctx, nodeClaim(uid)); err != nil {
					t.Fatalf("deleting nodeclaim: %v", err)
				}
				claims[uid] = false
			},
			"time passes": func(t *rapid.T) {
				f.clock.Step(time.Duration(rapid.IntRange(1, 20).Draw(t, "minutes")) * time.Minute)
				f.api.Tick()
			},
			"collect": collect,
			"collect across a grace period": func(t *rapid.T) {
				collect(t)
				f.clock.Step(garbagecollection.GracePeriod)
				collect(t)
				for _, p := range f.api.Pools() {
					uid := p.Labels[vke.LabelNodeClaimUID]
					if !claims[uid] && !stuck[uid] {
						t.Fatalf("pool %s, which has no NodeClaim and is not stuck, survived collection", p.ID)
					}
				}
			},
			"": func(t *rapid.T) {
				left := map[string]bool{}
				for _, p := range f.api.Pools() {
					left[p.Labels[vke.LabelNodeClaimUID]] = true
				}
				for uid := range claims {
					if (claims[uid] || stuck[uid]) && !left[uid] {
						t.Fatalf("the pool of NodeClaim %s is gone: exists = %v, stuck = %v", uid, claims[uid], stuck[uid])
					}
				}
			},
		})
	})
}
