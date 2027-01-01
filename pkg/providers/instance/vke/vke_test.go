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
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/clock"
	clocktesting "k8s.io/utils/clock/testing"
	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

var errInjected = errors.New("injected failure")

// cluster is the Kubernetes side: the NodeClaims and the registered nodes.
type cluster struct {
	mu         sync.Mutex
	claims     map[string]vke.Claim
	registered map[string]bool
	err        error
}

func newCluster() *cluster {
	return &cluster{claims: map[string]vke.Claim{}, registered: map[string]bool{}}
}

func (c *cluster) Snapshot(context.Context) (vke.Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return vke.Snapshot{Claims: slices.Collect(maps.Values(c.claims)), Registered: maps.Clone(c.registered)}, c.err
}

func (c *cluster) set(claim vke.Claim) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims[claim.UID] = claim
}

func (c *cluster) remove(uid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.claims, uid)
}

// testClock is a fake clock on which waiting takes no real time.
type testClock struct {
	*clocktesting.FakeClock
	// waited is called after every wait.
	waited func()
}

func newClock() *testClock {
	return &testClock{FakeClock: clocktesting.NewFakeClock(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)), waited: func() {}}
}

func (c *testClock) After(d time.Duration) <-chan time.Time {
	c.Step(d)
	c.waited()
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

// fixture is a provider with both sides it talks to.
type fixture struct {
	ctx     context.Context
	api     *fake.API
	cluster *cluster
	clock   *testClock
	quota   int
	// unavailable is what the controller avoids; a restart forgets it.
	unavailable *cache.UnavailableOfferings
	p           *vke.Provider
}

func newFixture() *fixture {
	f := &fixture{ctx: context.Background(), api: fake.NewAPI(), cluster: newCluster(), clock: newClock()}
	f.restart()
	f.started()
	return f
}

// started lets the time pass in which a provider leaves the pools alone that
// it finds at its start.
func (f *fixture) started() {
	if _, err := f.p.Machines(f.ctx); err != nil {
		panic(err)
	}
	f.clock.Step(vke.LeaveAlone)
}

// restart replaces the provider by one that remembers nothing. It waits for
// nothing: what has no node at once is ErrPending.
func (f *fixture) restart() {
	f.unavailable = cache.NewUnavailableOfferings(f.clock, cache.UnavailableOfferingsTTL)
	f.p = vke.NewProvider(f.api, f.cluster, f.clock, f.unavailable, vke.Options{
		ClusterID: fake.ClusterID, PoolQuota: f.quota, NodeWait: time.Nanosecond, NodePoll: time.Nanosecond, Gather: time.Nanosecond,
	})
}

const plan = "vc2-2c-4gb"

func request(uid string) instance.CreateRequest {
	return instance.CreateRequest{NodeClaimName: "claim-" + uid, NodeClaimUID: uid, NodePoolName: "default", Plan: plan}
}

// launch makes a NodeClaim, if there is none, and calls Create once. As core
// does, it records the instance on the NodeClaim.
func (f *fixture) launch(req instance.CreateRequest) (*instance.Instance, error) {
	claim, ok := f.cluster.claims[req.NodeClaimUID]
	if !ok {
		claim = vke.Claim{Name: req.NodeClaimName, UID: req.NodeClaimUID, NodePool: req.NodePoolName}
		f.cluster.set(claim)
	}
	inst, err := f.p.Create(f.ctx, req)
	if err == nil {
		claim.InstanceID = inst.ID
		f.cluster.set(claim)
	}
	return inst, err
}

func (f *fixture) mustLaunch(t rapid.TB, uid string) *instance.Instance {
	t.Helper()
	inst, err := f.launch(request(uid))
	if err != nil {
		t.Fatalf("launching %s: %v", uid, err)
	}
	return inst
}

// finish deletes a NodeClaim as core does: Delete is called until it says
// that nothing is left, and then the NodeClaim goes.
func (f *fixture) finish(t rapid.TB, uid string) {
	t.Helper()
	claim := f.cluster.claims[uid]
	claim.Deleting = true
	f.cluster.set(claim)
	for range 20 {
		err := f.p.Delete(f.ctx, uid, claim.InstanceID)
		if errors.Is(err, instance.ErrNotFound) {
			f.cluster.remove(uid)
			return
		}
		if err != nil {
			t.Fatalf("Delete of %s: %v", uid, err)
		}
		f.api.Tick()
	}
	t.Fatalf("Delete of %s did not converge", uid)
}

// collect removes every machine that nobody has and that need not be kept.
func (f *fixture) collect(t rapid.TB) {
	t.Helper()
	machines, err := f.p.Machines(f.ctx)
	if err != nil {
		t.Fatalf("Machines: %v", err)
	}
	for _, m := range machines {
		if _, exists := f.cluster.claims[m.NodeClaimUID]; exists || m.Keep || m.Deleting {
			continue
		}
		if _, err := f.p.Collect(f.ctx, m); err != nil && !errors.Is(err, vke.ErrPending) {
			t.Fatalf("Collect(%+v): %v", m, err)
		}
	}
}

func (f *fixture) sizes() []int {
	var out []int
	for _, pool := range f.api.Pools() {
		out = append(out, pool.NodeQuantity)
	}
	return out
}

func (f *fixture) wantSizes(t rapid.TB, want ...int) {
	t.Helper()
	if got := f.sizes(); !slices.Equal(got, want) {
		t.Fatalf("node pools have sizes %v, want %v", got, want)
	}
}

// The core of the design: an existing pool of the right kind is scaled up,
// and a new one is created only when there is none.
func TestAnExistingPoolIsGrownBeforeOneIsCreated(t *testing.T) {
	f := newFixture()
	first := f.mustLaunch(t, "a")
	second := f.mustLaunch(t, "b")
	if first.PoolID != second.PoolID || first.ID == second.ID {
		t.Fatalf("instances %+v and %+v, want two nodes of one pool", first, second)
	}
	f.wantSizes(t, 2)

	// Another Karpenter NodePool shares it; another plan does not.
	other := request("c")
	other.NodePoolName = "other"
	if inst, err := f.launch(other); err != nil || inst.PoolID != first.PoolID || inst.NodePoolName != "other" {
		t.Fatalf("launch from another NodePool = %+v, %v", inst, err)
	}
	bigger := request("d")
	bigger.Plan = "vhp-4c-8gb-amd"
	if _, err := f.launch(bigger); err != nil {
		t.Fatal(err)
	}
	f.wantSizes(t, 3, 1)
}

// Property: two launches share a pool exactly if they ask for the same plan,
// NodeClass settings and taints, in whatever order the taints come.
func TestPoolsAreSharedExactlyByEqualKinds(t *testing.T) {
	gen := rapid.Custom(func(t *rapid.T) instance.CreateRequest {
		req := instance.CreateRequest{
			Plan:          rapid.SampledFrom([]string{"p", "q"}).Draw(t, "plan"),
			Tag:           rapid.SampledFrom([]string{"", "t"}).Draw(t, "tag"),
			UserData:      rapid.SampledFrom([]string{"", "t"}).Draw(t, "user data"),
			VPCOnly:       rapid.Bool().Draw(t, "vpc only"),
			NodeClassHash: rapid.SampledFrom([]string{"1", "2"}).Draw(t, "hash"),
		}
		for _, key := range []string{"a", "b", "c"} {
			if rapid.Bool().Draw(t, "has "+key) {
				req.Taints = append(req.Taints, corev1.Taint{Key: key, Value: rapid.SampledFrom([]string{"", "x"}).Draw(t, "value"), Effect: corev1.TaintEffectNoSchedule})
			}
		}
		return req
	})
	same := func(a, b instance.CreateRequest) bool {
		return a.Plan == b.Plan && a.Tag == b.Tag && a.UserData == b.UserData && a.VPCOnly == b.VPCOnly &&
			a.NodeClassHash == b.NodeClassHash && slices.Equal(a.Taints, b.Taints)
	}
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		a, b := gen.Draw(t, "a"), gen.Draw(t, "b")
		if rapid.Bool().Draw(t, "equal") {
			b = a
		}
		equal := same(a, b)
		b.Taints = rapid.Permutation(b.Taints).Draw(t, "order")
		a.NodeClaimUID, b.NodeClaimUID = "a", "b"
		first, err := f.launch(a)
		if err != nil {
			t.Fatal(err)
		}
		second, err := f.launch(b)
		if err != nil {
			t.Fatal(err)
		}
		if shared := first.PoolID == second.PoolID; shared != equal {
			t.Fatalf("shared a pool: %v; the same kind: %v\n%+v\n%+v", shared, equal, a, b)
		}
	})
}

func TestCreateSendsTheExpectedPool(t *testing.T) {
	f := newFixture()
	req := request("uid-1")
	req.Tag = "team-a"
	req.NodeClassHash = "123"
	req.Taints = []corev1.Taint{{Key: "dedicated", Value: "db", Effect: corev1.TaintEffectNoSchedule}}
	inst, err := f.launch(req)
	if err != nil {
		t.Fatal(err)
	}
	pool := f.api.Pools()[0]
	if inst.PoolID != pool.ID || inst.ID != pool.Nodes[0].ID || inst.NodeClaimName != "claim-uid-1" || inst.NodeClaimUID != "uid-1" ||
		inst.NodePoolName != "default" || inst.NodeClassHash != "123" || inst.Altered != "" {
		t.Errorf("instance %+v does not match pool %+v", inst, pool)
	}
	if pool.Plan != plan || pool.Tag != "team-a" || pool.AutoScaler || pool.NodeQuantity != 1 || !strings.HasPrefix(pool.Label, plan+"-") {
		t.Errorf("pool = %+v", pool)
	}
	if len(pool.Taints) != 1 || pool.Taints[0] != (vultr.Taint{Key: "dedicated", Value: "db", Effect: "NoSchedule"}) {
		t.Errorf("taints = %+v", pool.Taints)
	}
	if got := instance.ProviderID(inst.ID); got != "vultr://"+pool.Nodes[0].ID {
		t.Errorf("provider id = %q", got)
	}
	// An earlier version recognises its pools by "true", and deletes those
	// whose NodeClaim it does not know. It must not take this for one.
	if got := pool.Labels[vke.LabelManaged]; got != vke.ManagedShared || got == vke.ManagedPerClaim {
		t.Errorf("managed label = %q", got)
	}
}

// Property: a pool's display name fits VKE's limit and its label values are
// ones Kubernetes accepts, whatever the plan is called.
func TestPoolNamesAndLabelsAreValid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		req := request("a")
		req.Plan = rapid.StringMatching(`[a-z0-9][a-z0-9.-]{0,80}`).Draw(t, "plan")
		if _, err := f.launch(req); err != nil {
			t.Fatal(err)
		}
		pool := f.api.Pools()[0]
		if len(pool.Label) == 0 || len(pool.Label) > 40 {
			t.Fatalf("display name %q has %d characters", pool.Label, len(pool.Label))
		}
		for key, value := range pool.Labels {
			if len(value) > 63 || value == "" {
				t.Fatalf("label %s = %q", key, value)
			}
		}
	})
}

// A pool that is not grown any more has the name of its kind, and VKE wants
// names to be unique in a cluster: a further pool of the kind needs another.
// This is how the replacement of a node in an altered pool failed on VKE on
// 2026-12-30.
func TestFurtherPoolsOfAKindAreNumbered(t *testing.T) {
	f := newFixture()
	alter := func(poolID string) {
		f.api.UpdatePool(poolID, func(pool *vultr.NodePool) { pool.AutoScaler = true })
	}
	names := func() []string {
		var out []string
		for _, pool := range f.api.Pools() {
			out = append(out, pool.Label)
		}
		return out
	}
	alter(f.mustLaunch(t, "a").PoolID)
	name := names()[0]
	alter(f.mustLaunch(t, "b").PoolID)
	third := f.mustLaunch(t, "c")
	if got, want := names(), []string{name, name + "-2", name + "-3"}; !slices.Equal(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
	// The altered pool goes with its last node, and its name is free again.
	f.finish(t, "a")
	alter(third.PoolID)
	f.mustLaunch(t, "d")
	if got, want := names(), []string{name + "-2", name + "-3", name}; !slices.Equal(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
}

// Property: however many pools of a kind cannot be grown, and whatever pools
// Karpenter does not own are called, the next pool gets a name that VKE
// accepts: no longer than its limit, and not in use.
func TestPropertyANewPoolHasANameOfItsOwn(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		req := request("0")
		req.Plan = rapid.StringMatching(`[a-z0-9][a-z0-9.-]{0,60}`).Draw(t, "plan")
		// The names that the pools of this kind get, one after another.
		var names []string
		other := newFixture()
		for i := range 8 {
			req.NodeClaimUID = fmt.Sprint(i)
			inst, err := other.launch(req)
			if err != nil {
				t.Fatal(err)
			}
			other.api.UpdatePool(inst.PoolID, func(pool *vultr.NodePool) { pool.AutoScaler = true })
			pools := other.api.Pools()
			names = append(names, pools[len(pools)-1].Label)
		}

		f := newFixture()
		if rapid.Bool().Draw(t, "quota") {
			f.quota = 100
			f.restart()
			f.started()
		}
		for i := range 4 {
			free := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
				return slices.ContainsFunc(f.api.Pools(), func(pool vultr.NodePool) bool { return pool.Label == name })
			})
			if rapid.Bool().Draw(t, "somebody takes a name") {
				name := rapid.SampledFrom(free).Draw(t, "name")
				free = slices.DeleteFunc(free, func(n string) bool { return n == name })
				if _, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: name, Plan: "system"}); err != nil {
					t.Fatal(err)
				}
			}
			req.NodeClaimUID = fmt.Sprint(i)
			inst, err := f.launch(req)
			if err != nil {
				t.Fatal(err)
			}
			pools := f.api.Pools()
			if got := pools[len(pools)-1].Label; got != free[0] || len(got) > 40 {
				t.Fatalf("the new pool is called %q, want %q", got, free[0])
			}
			f.api.UpdatePool(inst.PoolID, func(pool *vultr.NodePool) { pool.AutoScaler = true })
		}
	})
}

type recordingAPI struct {
	*fake.API
	last vultr.NodePoolCreate
}

func (r *recordingAPI) CreateNodePool(ctx context.Context, clusterID string, req vultr.NodePoolCreate) (*vultr.NodePool, error) {
	r.last = req
	return r.API.CreateNodePool(ctx, clusterID, req)
}

func TestUserDataIsBase64Encoded(t *testing.T) {
	api := &recordingAPI{API: fake.NewAPI()}
	req := request("uid-1")
	req.UserData = "#cloud-config\npackages: [htop]\n"
	req.VPCOnly = true
	c := newCluster()
	c.set(vke.Claim{UID: "uid-1"})
	p := vke.NewProvider(api, c, newClock(), cache.NewUnavailableOfferings(clock.RealClock{}, cache.UnavailableOfferingsTTL), vke.Options{ClusterID: fake.ClusterID})
	if _, err := p.Create(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(api.last.UserData)
	if err != nil || string(decoded) != req.UserData {
		t.Errorf("user data %q decodes to %q, %v", api.last.UserData, decoded, err)
	}
	if !api.last.VPCOnly {
		t.Error("vpc_only was not passed on")
	}
}

func TestCreateWaitsForTheNode(t *testing.T) {
	f := newFixture()
	f.api.NodeDelay = 3
	f.clock.waited = f.api.Tick
	f.cluster.set(vke.Claim{UID: "uid-1"})
	p := vke.NewProvider(f.api, f.cluster, f.clock, f.unavailable, vke.Options{ClusterID: fake.ClusterID})
	inst, err := p.Create(f.ctx, request("uid-1"))
	if err != nil || inst.ID == "" {
		t.Fatalf("Create = %+v, %v", inst, err)
	}
	if got := f.api.Calls(fake.OpCreateNodePool); got != 1 {
		t.Errorf("created %d pools, want 1", got)
	}
}

// launchTogether launches NodeClaims at the same time, as core does with
// those it has decided on in one go, on a real clock.
func launchTogether(t *testing.T, api *fake.API, uids ...string) map[string]*instance.Instance {
	t.Helper()
	c := newCluster()
	for _, uid := range uids {
		c.set(vke.Claim{UID: uid})
	}
	p := vke.NewProvider(api, c, clock.RealClock{}, cache.NewUnavailableOfferings(clock.RealClock{}, cache.UnavailableOfferingsTTL), vke.Options{ClusterID: fake.ClusterID, Gather: 100 * time.Millisecond, NodePoll: 10 * time.Millisecond, NodeWait: 10 * time.Second})
	var wg sync.WaitGroup
	var mu sync.Mutex
	out := map[string]*instance.Instance{}
	for _, uid := range uids {
		wg.Go(func() {
			inst, err := p.Create(context.Background(), request(uid))
			if err != nil {
				t.Errorf("Create(%s): %v", uid, err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			out[uid] = inst
		})
	}
	wg.Wait()
	nodes := map[string]bool{}
	for _, inst := range out {
		nodes[inst.ID] = true
	}
	if len(nodes) != len(uids) {
		t.Fatalf("%d NodeClaims got %d different nodes", len(uids), len(nodes))
	}
	return out
}

// NodeClaims launched together get one new pool of the full size, or one
// resize of the pool there is.
func TestLaunchesMadeTogetherAreOneRequest(t *testing.T) {
	uids := make([]string, 20)
	for i := range uids {
		uids[i] = fmt.Sprint("u", i)
	}
	api := fake.NewAPI()
	launchTogether(t, api, uids...)
	if created, resized := api.Calls(fake.OpCreateNodePool), api.Calls(fake.OpResizeNodePool); created != 1 || resized != 0 {
		t.Errorf("%d creates and %d resizes for a new pool, want 1 and 0", created, resized)
	}

	f := newFixture()
	f.mustLaunch(t, "first")
	registered := newCluster()
	registered.registered[f.api.Pools()[0].Nodes[0].ID] = true
	p := vke.NewProvider(f.api, registered, clock.RealClock{}, cache.NewUnavailableOfferings(clock.RealClock{}, cache.UnavailableOfferingsTTL), vke.Options{ClusterID: fake.ClusterID, Gather: 100 * time.Millisecond, LeaveAlone: time.Nanosecond})
	var wg sync.WaitGroup
	for _, uid := range uids {
		registered.set(vke.Claim{UID: uid})
		wg.Go(func() {
			if _, err := p.Create(context.Background(), request(uid)); err != nil {
				t.Errorf("Create(%s): %v", uid, err)
			}
		})
	}
	wg.Wait()
	if created, resized := f.api.Calls(fake.OpCreateNodePool), f.api.Calls(fake.OpResizeNodePool); created != 1 || resized != 1 {
		t.Errorf("%d creates and %d resizes with a pool there, want 1 and 1", created, resized)
	}
	f.wantSizes(t, 21)
}

// Launches that come while a new pool is still being set up, and VKE does not
// let it be resized yet, wait for it and do not get a pool of their own.
func TestLateLaunchesWaitForAPendingPool(t *testing.T) {
	f := newFixture()
	f.api.ActiveDelay = 2
	f.api.PendingRefusesChange = true
	f.mustLaunch(t, "a")
	for range 2 {
		for _, uid := range []string{"b", "c"} {
			if _, err := f.launch(request(uid)); !errors.Is(err, instance.ErrPending) {
				t.Fatalf("launch while the pool is pending = %v, want ErrPending", err)
			}
		}
		f.wantSizes(t, 1)
		f.api.Tick()
	}
	f.mustLaunch(t, "b")
	f.mustLaunch(t, "c")
	f.wantSizes(t, 3)
}

// The answer of a full resize or create can be lost. The next attempt finds
// what it did and asks for nothing more.
func TestALostAnswerIsNotRepeated(t *testing.T) {
	f := newFixture()
	f.api.FailNext(fake.OpCreateNodePool, fake.After, errInjected)
	if _, err := f.launch(request("a")); !errors.Is(err, errInjected) {
		t.Fatalf("launch = %v", err)
	}
	f.mustLaunch(t, "a")
	f.wantSizes(t, 1)
	f.api.FailNext(fake.OpResizeNodePool, fake.After, errInjected)
	if _, err := f.launch(request("b")); !errors.Is(err, errInjected) {
		t.Fatalf("launch = %v", err)
	}
	f.mustLaunch(t, "b")
	f.wantSizes(t, 2)
}

func TestOutOfStockIsInsufficientCapacity(t *testing.T) {
	f := newFixture()
	f.api.SetOutOfStock(plan, true)
	if _, err := f.launch(request("a")); !errors.Is(err, instance.ErrInsufficientCapacity) {
		t.Fatalf("err = %v, want ErrInsufficientCapacity", err)
	}
	if len(f.api.Pools()) != 0 {
		t.Error("a pool was created for an out-of-stock plan")
	}
	// The same when a pool of the plan is there and cannot grow.
	f.api.SetOutOfStock(plan, false)
	f.mustLaunch(t, "b")
	f.api.SetOutOfStock(plan, true)
	if _, err := f.launch(request("c")); !errors.Is(err, instance.ErrInsufficientCapacity) {
		t.Fatalf("err = %v, want ErrInsufficientCapacity", err)
	}
	f.wantSizes(t, 1)
}

// Whether VKE words the refusal of a resize like that of a creation is not
// known. If it does not, the attempt to create another pool tells.
func TestOutOfStockWithAnotherAnswerToAResize(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.api.SetOutOfStock(plan, true)
	f.api.FailNext(fake.OpResizeNodePool, fake.Before, &vultr.APIError{StatusCode: http.StatusBadRequest, Body: `{"error":"no"}`})
	if _, err := f.launch(request("b")); !errors.Is(err, instance.ErrInsufficientCapacity) {
		t.Fatalf("err = %v, want ErrInsufficientCapacity", err)
	}
	f.wantSizes(t, 1)
	if e, ok := f.unavailable.Get(plan); !ok || e.Why != cache.Refused {
		t.Errorf("the plan is marked %+v, %v; want refused", e, ok)
	}
}

func TestQuotaCountsPoolsKarpenterDoesNotOwn(t *testing.T) {
	f := newFixture()
	f.quota = 3
	f.restart()
	for i := range 2 {
		if _, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: fmt.Sprint("system-", i), Plan: plan}); err != nil {
			t.Fatal(err)
		}
	}
	f.mustLaunch(t, "a") // the third pool fits
	other := request("b")
	other.Plan = "vhp-4c-8gb-amd"
	if _, err := f.launch(other); !errors.Is(err, instance.ErrQuotaExceeded) {
		t.Fatalf("err = %v, want ErrQuotaExceeded", err)
	}
	// Growing a pool needs no room for another.
	f.mustLaunch(t, "c")
	f.wantSizes(t, 1, 1, 2)
}

func TestAlteredPoolIsReported(t *testing.T) {
	f := newFixture()
	inst := f.mustLaunch(t, "a")
	altered := func() string {
		got, err := f.p.Get(f.ctx, inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Altered
	}
	f.api.UpdatePool(inst.PoolID, func(pool *vultr.NodePool) { pool.NodeQuantity = 5 })
	if got := altered(); got != "" {
		t.Errorf("a pool of another size is reported as altered: %s", got)
	}
	f.api.UpdatePool(inst.PoolID, func(pool *vultr.NodePool) { pool.NodeQuantity, pool.AutoScaler = 1, true })
	if altered() == "" {
		t.Error("a pool with its autoscaler on is not reported as altered")
	}
	// VKE decides the size of such a pool, so the provider does not.
	f.mustLaunch(t, "b")
	f.wantSizes(t, 1, 1)
}

func TestPoolsItDoesNotOwnAreLeftAlone(t *testing.T) {
	f := newFixture()
	foreign, _ := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: "system", Plan: plan})
	if _, err := f.p.Collect(f.ctx, vke.Machine{PoolID: foreign.ID, NodeID: foreign.Nodes[0].ID}); err == nil {
		t.Error("Collect accepted a node Karpenter does not own")
	}
	if deleted, err := f.p.Collect(f.ctx, vke.Machine{PoolID: "no-such-pool"}); err != nil || deleted {
		t.Errorf("collecting from a missing pool = %v, %v", deleted, err)
	}
	if err := f.p.Delete(f.ctx, "", foreign.Nodes[0].ID); !errors.Is(err, instance.ErrNotFound) {
		t.Errorf("Delete by a foreign node id = %v, want ErrNotFound", err)
	}
	f.mustLaunch(t, "a")
	f.wantSizes(t, 1, 1)
}

func TestParseProviderID(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.StringMatching(`[a-z0-9-]{1,40}`).Draw(t, "id")
		got, err := instance.ParseProviderID(instance.ProviderID(id))
		if err != nil || got != id {
			t.Fatalf("round trip of %q = %q, %v", id, got, err)
		}
	})
	for _, bad := range []string{"", "vultr://", "aws:///us-east-1a/i-123", "vultr://a/b", "abc"} {
		if _, err := instance.ParseProviderID(bad); err == nil {
			t.Errorf("ParseProviderID(%q) should fail", bad)
		}
	}
}

// Deleting a NodeClaim's node lowers its pool by that node and no other, and
// the pool goes with the last one.
func TestDeleteRemovesTheOneNode(t *testing.T) {
	f := newFixture()
	insts := []*instance.Instance{f.mustLaunch(t, "a"), f.mustLaunch(t, "b"), f.mustLaunch(t, "c")}
	f.finish(t, "b")
	f.wantSizes(t, 2)
	left := f.api.Pools()[0].Nodes
	if len(left) != 2 || left[0].ID != insts[0].ID || left[1].ID != insts[2].ID {
		t.Fatalf("nodes left = %+v, want those of a and c", left)
	}
	f.finish(t, "a")
	f.wantSizes(t, 1)
	f.finish(t, "c")
	f.wantSizes(t)
	if f.api.Calls(fake.OpDeleteNode) != 2 || f.api.Calls(fake.OpDeleteNodePool) != 1 {
		t.Errorf("%d nodes and %d pools deleted, want 2 and 1", f.api.Calls(fake.OpDeleteNode), f.api.Calls(fake.OpDeleteNodePool))
	}
}

// A launch and the removal of the pool's only node overlap. A node being
// drained is in use until it is gone, so a launch that comes first grows the
// pool; one that comes when the pool has gone gets a new one.
func TestLaunchAndRemovalOfTheLastNodeOverlap(t *testing.T) {
	t.Run("launch first", func(t *testing.T) {
		f := newFixture()
		old := f.mustLaunch(t, "old")
		claim := f.cluster.claims["old"]
		claim.Deleting = true
		f.cluster.set(claim)
		inst := f.mustLaunch(t, "new")
		if inst.ID == old.ID || inst.PoolID != old.PoolID {
			t.Fatalf("new instance %+v beside %+v, want another node of the pool", inst, old)
		}
		f.finish(t, "old")
		f.wantSizes(t, 1)
		if got := f.api.Pools()[0].Nodes[0].ID; got != inst.ID {
			t.Errorf("node %s is left, want the new %s", got, inst.ID)
		}
	})
	t.Run("removal first", func(t *testing.T) {
		f := newFixture()
		f.api.DeleteDelay = 2
		old := f.mustLaunch(t, "old")
		if err := f.p.Delete(f.ctx, "old", old.ID); err != nil {
			t.Fatal(err)
		}
		inst := f.mustLaunch(t, "new")
		if inst.PoolID == old.PoolID {
			t.Fatal("launched into a pool that is being deleted")
		}
		f.finish(t, "old")
		f.wantSizes(t, 1)
	})
	// Asked for before the removal and not listed yet: the pool must stay.
	t.Run("launch first, its node not listed yet", func(t *testing.T) {
		f := newFixture()
		f.mustLaunch(t, "old")
		f.api.NodeDelay = 2
		if _, err := f.launch(request("new")); !errors.Is(err, instance.ErrPending) {
			t.Fatalf("launch = %v, want ErrPending", err)
		}
		if err := f.p.Delete(f.ctx, "old", f.cluster.claims["old"].InstanceID); err != nil {
			t.Fatal(err)
		}
		f.wantSizes(t, 1)
		f.finish(t, "old")
		f.api.Tick()
		f.api.Tick()
		f.mustLaunch(t, "new")
		f.wantSizes(t, 1)
	})
}

// VKE may go on reporting the size a pool had before a node was deleted. A
// launch at that moment must neither take the old size for a node on its way
// and wait for ever, nor get a node too many.
func TestLaunchWhileTheOldSizeIsStillReported(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%v", restarted), func(t *testing.T) {
			f := newFixture()
			f.mustLaunch(t, "a")
			gone := f.mustLaunch(t, "b")
			f.api.CountLag, f.api.NodeDeleteDelay = 2, 1
			if err := f.p.Delete(f.ctx, "b", gone.ID); err != nil {
				t.Fatal(err)
			}
			f.wantSizes(t, 2) // the old size
			if restarted {
				f.restart()
				f.started()
				f.api.Tick() // the node itself has gone from the list
			}
			var inst *instance.Instance
			var err error
			for i := 0; inst == nil; i++ {
				if i > 5 {
					t.Fatal("the launch still waits")
				}
				if inst, err = f.launch(request("c")); err != nil && !errors.Is(err, instance.ErrPending) {
					t.Fatal(err)
				}
				f.api.Tick()
			}
			if inst.ID == gone.ID {
				t.Fatal("the launch got the node that was deleted")
			}
			for range 3 {
				f.api.Tick()
			}
			f.wantSizes(t, 2)
			if f.api.Shrunk != 0 {
				t.Error("a resize lowered the size of a pool")
			}
		})
	}
}

// If deleting a node did not lower the size, VKE would put another in its
// place. The pool is then not grown any more, what uses it is left alone,
// single nodes are not deleted over and over, and the pool goes in the end.
func TestAPoolThatKeepsItsSize(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.mustLaunch(t, "b")
	f.api.DeleteReplaces = true
	f.finish(t, "b")
	f.clock.Step(3 * time.Minute)
	f.collect(t) // once more, in case somebody had resized the pool
	f.clock.Step(3 * time.Minute)
	deletes := f.api.Calls(fake.OpDeleteNode)
	for range 3 {
		f.collect(t)
	}
	if got := f.api.Calls(fake.OpDeleteNode); got != deletes {
		t.Errorf("%d more nodes deleted, though VKE replaces each", got-deletes)
	}
	machines, _ := f.p.Machines(f.ctx)
	if len(machines) != 2 || !machines[0].KeepsSize {
		t.Fatalf("machines = %+v, want two that keep the pool's size", machines)
	}
	// The replacement is a node like any other; after that, a new pool.
	f.mustLaunch(t, "c")
	f.wantSizes(t, 2)
	f.mustLaunch(t, "d")
	f.wantSizes(t, 2, 1)

	f.finish(t, "a")
	f.finish(t, "c")
	f.collect(t)
	f.wantSizes(t, 1)
}

// A node that stays pending keeps VKE from deleting its pool, so no more
// nodes are added to that pool.
func TestAPoolWithAStuckNodeIsNotGrown(t *testing.T) {
	f := newFixture()
	healthy := f.mustLaunch(t, "a")
	f.api.NeverActive = true
	f.mustLaunch(t, "stuck")
	f.api.NeverActive = false
	f.mustLaunch(t, "b") // not known to be stuck yet
	f.wantSizes(t, 3)
	f.clock.Step(vke.StuckNodeAfter)
	if _, err := f.launch(request("c")); !errors.Is(err, instance.ErrInsufficientCapacity) {
		t.Fatalf("launch = %v, want ErrInsufficientCapacity", err)
	}
	f.clock.Step(vke.Undelivered)
	inst := f.mustLaunch(t, "c")
	if inst.PoolID == healthy.PoolID {
		t.Fatal("a pool with a stuck node was grown")
	}
	f.wantSizes(t, 3, 1)
	// The healthy nodes can still go; the stuck one stays and is reported.
	f.finish(t, "a")
	f.wantSizes(t, 2, 1)
	claim := f.cluster.claims["stuck"]
	if err := f.p.Delete(f.ctx, "stuck", claim.InstanceID); err != nil {
		t.Fatal(err)
	}
	if got := refusals(t, f.p)[claim.InstanceID]; !strings.Contains(got, "HTTP 403") {
		t.Errorf("refusal = %q", got)
	}
}

// Nodes that are never listed are given up on in time for the launch to go to
// another plan. After the pause this one is tried again, in another pool.
func TestNodesThatAreNeverListed(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.api.NodeDelay = 1000
	if _, err := f.launch(request("b")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending", err)
	}
	f.wantSizes(t, 2)
	f.api.NodeDelay = 0
	f.clock.Step(3 * time.Minute)
	if _, err := f.launch(request("b")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending", err)
	}
	f.clock.Step(time.Minute)
	if _, err := f.launch(request("b")); !errors.Is(err, instance.ErrInsufficientCapacity) {
		t.Fatalf("launch = %v, want ErrInsufficientCapacity", err)
	}
	f.wantSizes(t, 2)
	f.clock.Step(vke.Undelivered)
	f.mustLaunch(t, "b")
	f.wantSizes(t, 2, 1)
}

func TestWhenVKERefusesToGrowAPool(t *testing.T) {
	refuse := func(status int) error {
		return &vultr.APIError{StatusCode: status, Body: `{"error":"no"}`}
	}
	f := newFixture()
	f.mustLaunch(t, "a")
	// It may work in a moment, and may even have worked: no new pool.
	for _, err := range []error{errInjected, refuse(500), refuse(429), refuse(401)} {
		f.api.FailNext(fake.OpResizeNodePool, fake.Before, err)
		if _, got := f.launch(request("b")); !errors.Is(got, err) {
			t.Fatalf("launch = %v, want %v", got, err)
		}
		f.clock.Step(vke.LeaveAlone)
	}
	f.wantSizes(t, 1)
	// This pool cannot grow, for a reason of its own: another one.
	f.api.FailNext(fake.OpResizeNodePool, fake.Before, refuse(400))
	f.mustLaunch(t, "b")
	f.mustLaunch(t, "c")
	f.wantSizes(t, 1, 2)
	f.finish(t, "b")
	f.finish(t, "c")
	f.clock.Step(10 * time.Minute)
	f.mustLaunch(t, "d")
	f.wantSizes(t, 2)
}

func TestGrowable(t *testing.T) {
	const other = "vc2-4c-8gb"
	f := newFixture()
	growable := func() map[string]bool {
		t.Helper()
		f.clock.Step(time.Second) // what was seen is remembered for a moment
		req := request("new")
		req.Plan = "ignored"
		out, err := f.p.Growable(f.ctx, req, []string{plan, other})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := growable(); got[plan] || got[other] {
		t.Errorf("without a pool: %v", got)
	}
	f.mustLaunch(t, "a")
	if got := growable(); !got[plan] || got[other] {
		t.Errorf("with a pool of %s: %v", plan, got)
	}
	f.api.FailNext(fake.OpListNodePools, fake.Before, errInjected)
	f.clock.Step(time.Second)
	if _, err := f.p.Growable(f.ctx, request("new"), []string{plan}); !errors.Is(err, errInjected) {
		t.Errorf("err = %v, want the one from the listing", err)
	}
	f.api.UpdatePool(f.api.Pools()[0].ID, func(p *vultr.NodePool) { p.AutoScaler = true })
	if got := growable(); got[plan] {
		t.Errorf("with a pool that cannot grow: %v", got)
	}
}

// What Growable remembers for a moment is forgotten when a pool is created or
// deleted meanwhile.
func TestGrowableAfterAPoolComesOrGoes(t *testing.T) {
	f := newFixture()
	f.p = vke.NewProvider(f.api, f.cluster, f.clock, f.unavailable, vke.Options{ClusterID: fake.ClusterID, Gather: time.Second})
	growable := func() bool {
		t.Helper()
		out, err := f.p.Growable(f.ctx, request("new"), []string{plan})
		if err != nil {
			t.Fatal(err)
		}
		return out[plan]
	}
	f.clock.waited = func() {
		if growable() {
			t.Error("growable before there is a pool")
		}
	}
	f.mustLaunch(t, "a") // no time passes from the look just taken
	if !growable() {
		t.Error("a new pool was not seen")
	}
	f.finish(t, "a")
	if growable() {
		t.Error("a pool that is gone was said to be growable")
	}
}

// A launch that is only to grow a pool creates none. It leaves nothing behind
// that would keep the NodeClaim from being launched with another plan.
func TestGrowOnly(t *testing.T) {
	f := newFixture()
	req := request("a")
	req.GrowOnly = true
	if _, err := f.launch(req); !errors.Is(err, instance.ErrNoPoolToGrow) {
		t.Fatalf("launch = %v, want ErrNoPoolToGrow", err)
	}
	if n := f.api.Calls(fake.OpCreateNodePool); n != 0 {
		t.Fatalf("%d pools were asked for", n)
	}
	other := request("a")
	other.Plan = "vc2-4c-8gb"
	inst, err := f.launch(other)
	if err != nil || inst.Plan != other.Plan {
		t.Fatalf("launch with another plan = %+v, %v", inst, err)
	}
	f.mustLaunch(t, "b")
	req = request("c")
	req.GrowOnly = true
	if _, err := f.launch(req); err != nil {
		t.Fatalf("launch with a pool there: %v", err)
	}
	f.wantSizes(t, 1, 2)
}

// The answer to a create may name another pool. That one is not touched, and
// the new one is found in the listing.
func TestCreateAnsweredWithAnotherPool(t *testing.T) {
	f := newFixture()
	foreign, _ := f.api.CreateNodePool(f.ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: "system", Plan: plan})
	f.api.WrongPool = true
	inst, err := f.launch(request("a"))
	for range 3 {
		if errors.Is(err, instance.ErrPending) {
			inst, err = f.launch(request("a"))
		}
	}
	if err != nil || inst.PoolID == foreign.ID {
		t.Fatalf("launch = %+v, %v", inst, err)
	}
	f.wantSizes(t, 1, 1)
}

// While VKE recycles a node, the pool lists its replacement beside it. That
// one is not garbage and does not count as spare, so a launch grows the pool.
// When the old node has gone, its NodeClaim goes too, and the node left over
// serves the next launch.
func TestARecycledNode(t *testing.T) {
	f := newFixture()
	old := f.mustLaunch(t, "a")
	f.api.StartRecycle(old.PoolID, old.ID)
	f.collect(t)
	if nodes := f.api.Pools()[0].Nodes; len(nodes) != 2 {
		t.Fatalf("nodes = %+v, want the old one and its replacement", nodes)
	}
	f.mustLaunch(t, "b")
	f.wantSizes(t, 2)
	f.collect(t)
	if nodes := f.api.Pools()[0].Nodes; len(nodes) != 3 {
		t.Fatalf("nodes = %+v, want the old one, its replacement and a new one", nodes)
	}
	f.api.FinishRecycle(old.PoolID, old.ID)
	f.finish(t, "a") // core finds the instance gone
	if _, err := f.launch(request("c")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending until it is sure which node stays", err)
	}
	f.clock.Step(2 * time.Minute)
	f.mustLaunch(t, "c")
	f.wantSizes(t, 2)
	if got := f.api.Calls(fake.OpResizeNodePool); got != 1 {
		t.Errorf("%d resizes, want 1: the replacement serves the last launch", got)
	}
}

// The same in a pool that has been grown: that its newest node came with the
// last growth says nothing about which node goes once that growth is done.
func TestARecycledNodeOfAGrownPool(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	newest := f.mustLaunch(t, "b")
	f.collect(t)
	replacement := f.api.StartRecycle(newest.PoolID, newest.ID)
	f.collect(t)
	f.clock.Step(3 * time.Minute)
	f.collect(t)
	if nodes := f.api.Pools()[0].Nodes; len(nodes) != 3 {
		t.Fatalf("nodes = %+v, want the replacement left alone", nodes)
	}
	if inst := f.mustLaunch(t, "c"); inst.ID == replacement {
		t.Fatal("the replacement was handed out while VKE was recycling a node")
	}
	f.wantSizes(t, 3)
}

// A deletion that VKE has refused has not taken place, so it does not hold up
// that of the pool's other node.
func TestARefusedDeletionDoesNotDelayAnother(t *testing.T) {
	for name, refusal := range map[string]error{
		"not active":  nil, // the fake's own answer
		"rate limits": &vultr.APIError{StatusCode: 429},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			f.mustLaunch(t, "a")
			f.api.NeverActive = refusal == nil
			b := f.mustLaunch(t, "b")
			if refusal != nil {
				f.api.FailNext(fake.OpDeleteNode, fake.Before, refusal)
			}
			if err := f.p.Delete(f.ctx, "b", b.ID); !errors.Is(err, refusal) {
				t.Fatalf("Delete = %v, want %v", err, refusal)
			}
			f.wantSizes(t, 2)
			f.finish(t, "a") // while no time passes
			f.wantSizes(t, 1)
		})
	}
}

// A NodeClaim that is deleted, or gone, while Create still runs for it gets no
// node, whether that call or one for another NodeClaim acts next.
func TestNoNodeForANodeClaimThatWentMeanwhile(t *testing.T) {
	for name, end := range map[string]func(*cluster){
		"gone":     func(c *cluster) { c.remove("a") },
		"deleting": func(c *cluster) { c.set(vke.Claim{UID: "a", Deleting: true}) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			f.clock.waited = func() {
				f.clock.waited = func() {}
				end(f.cluster)
				f.mustLaunch(t, "b")
				f.wantSizes(t, 1)
			}
			f.cluster.set(vke.Claim{UID: "a"})
			if inst, err := f.p.Create(f.ctx, request("a")); !errors.Is(err, instance.ErrPending) {
				t.Fatalf("Create = %+v, %v, want ErrPending", inst, err)
			}
			f.wantSizes(t, 1)
		})
	}
}

// A launch that failed without a clear answer and was then made again keeps
// its kind of node: that node is on its way.
func TestARepeatedLaunchKeepsItsKind(t *testing.T) {
	f := newFixture()
	f.api.NodeDelay = 1
	f.api.FailNext(fake.OpCreateNodePool, fake.Before, errInjected)
	if _, err := f.launch(request("a")); !errors.Is(err, errInjected) {
		t.Fatalf("launch = %v", err)
	}
	if _, err := f.launch(request("a")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending", err)
	}
	other := request("a")
	other.Plan = "vhp-4c-8gb-amd"
	if _, err := f.launch(other); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending", err)
	}
	f.wantSizes(t, 1)
	f.api.Tick()
	if inst, err := f.launch(other); err != nil || inst.Plan != plan {
		t.Fatalf("launch = %+v, %v, want the node of the first kind", inst, err)
	}
	f.wantSizes(t, 1)
}

// Core makes one call at a time for a NodeClaim. Calls that overlap all the
// same, and ask for different kinds, agree on one node. (With -race, this also
// checks how the launch's kind is read.)
func TestOverlappingCallsForOneNodeClaim(t *testing.T) {
	for range 50 {
		f := newFixture()
		f.api.FailNext(fake.OpCreateNodePool, fake.Before, errInjected)
		if _, err := f.launch(request("a")); !errors.Is(err, errInjected) {
			t.Fatalf("launch = %v", err)
		}
		ids := make([]string, 6)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				req := request("a")
				if i%2 == 1 {
					req.Plan = "vhp-4c-8gb-amd"
				}
				inst, err := f.p.Create(f.ctx, req)
				switch {
				case err == nil:
					ids[i] = inst.ID
				case !errors.Is(err, instance.ErrPending):
					t.Errorf("Create: %v", err)
				}
			})
		}
		wg.Wait()
		want := f.mustLaunch(t, "a").ID
		for _, id := range ids {
			if id != "" && id != want {
				t.Fatalf("one NodeClaim was given the nodes %v and %s", ids, want)
			}
		}
		f.wantSizes(t, 1)
	}
}

// A node that has been in use is never handed on, even if its NodeClaim went
// without its node: it may still run pods.
func TestAUsedNodeIsNotHandedOn(t *testing.T) {
	f := newFixture()
	used := f.mustLaunch(t, "a")
	f.cluster.registered[used.ID] = true
	f.cluster.remove("a")
	f.restart()
	f.started()
	if inst := f.mustLaunch(t, "b"); inst.ID == used.ID {
		t.Fatal("a used node was handed to another NodeClaim")
	}
	f.collect(t)
	f.wantSizes(t, 1)
	if f.api.Pools()[0].Nodes[0].ID == used.ID {
		t.Error("the used node was kept and the new one deleted")
	}
}

// A restarted controller knows nothing of the launches under way, and must
// not ask for their nodes again.
func TestRestartWhileANodeIsOnItsWay(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.api.NodeDelay = 1
	if _, err := f.launch(request("b")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending", err)
	}
	f.restart()
	if _, err := f.launch(request("b")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("launch = %v, want ErrPending", err)
	}
	f.api.Tick()
	f.clock.Step(vke.LeaveAlone)
	f.mustLaunch(t, "b")
	f.wantSizes(t, 2)
}

// The node of a NodeClaim that went before it got the node is taken by the
// next launch, or else collected.
func TestASpareNodeIsReusedOrCollected(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.api.NodeDelay = 1
	for _, uid := range []string{"b", "c"} {
		if _, err := f.launch(request(uid)); !errors.Is(err, instance.ErrPending) {
			t.Fatalf("launch = %v, want ErrPending", err)
		}
		f.cluster.remove(uid)
	}
	f.api.Tick()
	f.mustLaunch(t, "d")
	f.wantSizes(t, 2)
	f.cluster.remove("d")
	f.collect(t)
	f.wantSizes(t, 1)
}

// legacyPool is a pool as earlier versions made one for each NodeClaim.
func legacyPool(uid string) vultr.NodePoolCreate {
	return vultr.NodePoolCreate{NodeQuantity: 1, MinNodes: 1, MaxNodes: 1, Label: "claim-" + uid, Plan: plan, Labels: map[string]string{
		vke.LabelManaged: vke.ManagedPerClaim, vke.LabelPoolStrategy: vke.StrategyPerClaim,
		vke.LabelNodeClaim: "claim-" + uid, vke.LabelNodeClaimUID: uid, vke.LabelNodePool: "default",
	}}
}

// The pools of an earlier version keep serving their NodeClaim, are never
// grown, and go with it.
func TestPoolsOfEarlierVersions(t *testing.T) {
	f := newFixture()
	old, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, legacyPool("a"))
	if err != nil {
		t.Fatal(err)
	}
	if inst := f.mustLaunch(t, "a"); inst.PoolID != old.ID || inst.NodeClaimUID != "a" || inst.NodePoolName != "default" {
		t.Fatalf("instance = %+v, want the one of the pool there is", inst)
	}
	if inst := f.mustLaunch(t, "b"); inst.PoolID == old.ID {
		t.Fatal("a pool of an earlier version was grown")
	}
	f.collect(t)
	f.wantSizes(t, 1, 1)
	f.finish(t, "a")
	f.wantSizes(t, 1)

	if _, err := f.api.CreateNodePool(f.ctx, fake.ClusterID, legacyPool("nobody")); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	f.wantSizes(t, 1)
}

// A pool that VKE is still setting up cannot be deleted. Delete must say so
// without an error, leave the pool for the next attempt, and finish the job
// once the pool is active.
func TestDeleteWaitsForAPendingPool(t *testing.T) {
	f := newFixture()
	f.api.ActiveDelay = 2
	inst := f.mustLaunch(t, "uid-1")
	for tick := range 2 {
		if err := f.p.Delete(f.ctx, "uid-1", inst.ID); err != nil {
			t.Fatalf("Delete of a pending pool after %d ticks = %v, want nil", tick, err)
		}
		if len(f.api.Pools()) != 1 {
			t.Fatalf("the pending pool was deleted after %d ticks", tick)
		}
		f.api.Tick()
	}
	if err := f.p.Delete(f.ctx, "uid-1", inst.ID); err != nil {
		t.Fatalf("Delete of the active pool: %v", err)
	}
	if err := f.p.Delete(f.ctx, "uid-1", inst.ID); !errors.Is(err, instance.ErrNotFound) {
		t.Fatalf("Delete after the pool is gone = %v, want ErrNotFound", err)
	}
}

// The wait for a node is observed once, when Create hands the instance over,
// and not while the node is still to be listed.
func TestNodeWaitIsObservedWhenTheNodeIsListed(t *testing.T) {
	const name = "karpenter_vultr_node_pool_node_wait_duration_seconds"
	f := newFixture()
	f.api.NodeDelay = 1
	before := metricstest.Value(t, name, nil)
	if _, err := f.launch(request("uid-1")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("Create = %v, want ErrPending", err)
	}
	if got := metricstest.Value(t, name, nil) - before; got != 0 {
		t.Errorf("observed %v waits before the node was listed", got)
	}
	f.api.Tick()
	f.mustLaunch(t, "uid-1")
	f.mustLaunch(t, "uid-1")
	if got := metricstest.Value(t, name, nil) - before; got != 1 {
		t.Errorf("observed %v waits, want 1", got)
	}
}

// refusals returns what VKE answered about each node or pool, by id.
func refusals(t interface{ Fatalf(string, ...any) }, p *vke.Provider) map[string]string {
	machines, err := p.Machines(context.Background())
	if err != nil {
		t.Fatalf("Machines: %v", err)
	}
	out := map[string]string{}
	for _, m := range machines {
		if m.Refusal != "" {
			out[m.PoolID], out[m.NodeID] = m.Refusal, m.Refusal
		}
	}
	return out
}

// VKE refused on 2026-12-22 to delete a pool whose status was active. The
// refusal is kept with VKE's words until the pool goes; other failures, and
// a pool that is already gone, are not refusals.
func TestRefusedDeletionIsRemembered(t *testing.T) {
	f := newFixture()
	inst := f.mustLaunch(t, "uid-1")
	f.api.FailNext(fake.OpDeleteNodePool, fake.Before, errInjected)
	if err := f.p.Delete(f.ctx, "uid-1", inst.ID); !errors.Is(err, errInjected) {
		t.Fatalf("Delete = %v, want the injected failure", err)
	}
	if got := refusals(t, f.p); len(got) != 0 {
		t.Errorf("a failed request was taken for a refusal: %v", got)
	}

	f.api.SetRefusesDelete(inst.PoolID, true)
	if err := f.p.Delete(f.ctx, "uid-1", inst.ID); err != nil {
		t.Fatalf("Delete = %v, want nil while VKE refuses", err)
	}
	if got := refusals(t, f.p)[inst.PoolID]; !strings.Contains(got, "HTTP 403") || !strings.Contains(got, "until all nodes are active") {
		t.Errorf("refusal = %q, want VKE's answer", got)
	}

	// Accepted, but still listed for a while: no longer refused.
	f.api.DeleteDelay = 1
	f.api.SetRefusesDelete(inst.PoolID, false)
	if err := f.p.Delete(f.ctx, "uid-1", inst.ID); err != nil {
		t.Fatal(err)
	}
	if got := refusals(t, f.p); len(got) != 0 {
		t.Errorf("the refusal outlived the delete: %v", got)
	}
	f.api.Tick()
	if got := refusals(t, f.p); len(got) != 0 {
		t.Errorf("a pool that is gone is reported as refused: %v", got)
	}
}

// Property: however long and odd VKE's answer is, what is kept of it is one
// line of valid text, short enough for a Kubernetes event.
func TestRefusalIsShortValidText(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		inst := f.mustLaunch(t, "uid-1")
		tail := rapid.OneOf(rapid.String(), rapid.Map(rapid.SliceOf(rapid.Byte()), func(b []byte) string { return string(b) }),
			rapid.Map(rapid.IntRange(0, 5000), func(n int) string { return strings.Repeat("é", n) })).Draw(t, "tail")
		f.api.FailNext(fake.OpDeleteNodePool, fake.Before,
			&vultr.APIError{StatusCode: http.StatusForbidden, Body: "Cannot close Node Pool until " + tail})
		if err := f.p.Delete(f.ctx, "uid-1", inst.ID); err != nil {
			t.Fatalf("Delete = %v, want nil", err)
		}
		got := refusals(t, f.p)[inst.PoolID]
		if !strings.HasPrefix(got, "HTTP 403: Cannot close Node Pool until") {
			t.Fatalf("refusal = %q", got)
		}
		if n := utf8.RuneCountInString(got); n > 256 || !utf8.ValidString(got) || strings.ContainsAny(got, "\r\n") {
			t.Fatalf("refusal has %d characters, valid = %v: %q", n, utf8.ValidString(got), got)
		}
	})
}
