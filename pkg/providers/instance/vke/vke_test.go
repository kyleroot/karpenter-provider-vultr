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
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/clock"
	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

var errInjected = errors.New("injected failure")

// newProvider returns a provider that does not wait for nodes: a pool
// without a node yields ErrPending at once.
func newProvider(api *fake.API, quota int) *vke.Provider {
	return vke.NewProvider(api, clock.RealClock{}, vke.Options{
		ClusterID: fake.ClusterID,
		PoolQuota: quota,
		NodeWait:  time.Nanosecond,
		NodePoll:  time.Nanosecond,
	})
}

func request(uid string) instance.CreateRequest {
	return instance.CreateRequest{NodeClaimName: "claim-" + uid, NodeClaimUID: uid, NodePoolName: "default", Plan: "vc2-2c-4gb"}
}

type claim struct {
	plan string
	// nodeID is the id the last successful Create returned, "" if none or
	// if the node has been replaced since.
	nodeID  string
	deleted bool
}

// State machine: NodeClaims are created, retried and deleted at random
// while API calls fail before or after taking effect, nodes take time to
// appear, pools take time to go, VKE replaces nodes, the controller restarts
// between every call, and pools the provider does not own come and go.
func TestPoolsStayOneToOneWithClaims(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		api := fake.NewAPI()
		api.NodeDelay = rapid.IntRange(0, 2).Draw(t, "node delay")
		api.ActiveDelay = rapid.IntRange(0, 2).Draw(t, "active delay")
		api.DeleteDelay = rapid.IntRange(0, 2).Draw(t, "delete delay")
		api.PoolCap = rapid.SampledFrom([]int{0, 3, 5}).Draw(t, "pool cap")
		plans := []string{"vc2-2c-4gb", "vhp-4c-8gb-amd"}

		claims := map[string]*claim{}
		foreign := map[string]bool{}
		outOfStock := map[string]bool{}
		// Every call gets a new provider, as after a controller restart.
		provider := func() *vke.Provider { return newProvider(api, api.PoolCap) }

		ownedPools := func(uid string, includeDeleting bool) []vultr.NodePool {
			var out []vultr.NodePool
			for _, p := range api.Pools() {
				if vke.Owned(p) && p.Labels[vke.LabelNodeClaimUID] == uid && (includeDeleting || p.Status != fake.StatusDeleting) {
					out = append(out, p)
				}
			}
			return out
		}
		knownUIDs := func(pred func(*claim) bool) []string {
			var out []string
			for uid, c := range claims {
				if pred(c) {
					out = append(out, uid)
				}
			}
			sort.Strings(out)
			return out
		}

		t.Repeat(map[string]func(*rapid.T){
			"create": func(t *rapid.T) {
				uid := rapid.SampledFrom([]string{"u0", "u1", "u2", "u3", "u4", "u5"}).Draw(t, "uid")
				c, known := claims[uid]
				if known && c.deleted {
					t.Skip("Karpenter does not launch for a NodeClaim it is deleting")
				}
				if !known {
					c = &claim{plan: rapid.SampledFrom(plans).Draw(t, "plan")}
					claims[uid] = c
				}
				switch rapid.SampledFrom([]string{"none", "none", "list fails", "create fails", "create response lost"}).Draw(t, "fault") {
				case "list fails":
					api.FailNext(fake.OpListNodePools, fake.Before, errInjected)
				case "create fails":
					api.FailNext(fake.OpCreateNodePool, fake.Before, errInjected)
				case "create response lost":
					api.FailNext(fake.OpCreateNodePool, fake.After, errInjected)
				}
				existed := len(ownedPools(uid, false)) > 0
				total := len(api.Pools())
				req := request(uid)
				req.Plan = c.plan
				inst, err := provider().Create(ctx, req)
				api.ClearFaults()

				switch {
				case err == nil:
					pools := ownedPools(uid, false)
					if len(pools) != 1 || len(pools[0].Nodes) != 1 {
						t.Fatalf("Create succeeded but the API holds %d pools for %s", len(pools), uid)
					}
					if inst.ID == "" || inst.ID != pools[0].Nodes[0].ID || inst.PoolID != pools[0].ID {
						t.Fatalf("Create returned instance %q in pool %q, API has node %q in pool %q", inst.ID, inst.PoolID, pools[0].Nodes[0].ID, pools[0].ID)
					}
					if inst.NodeClaimUID != uid || inst.Plan != c.plan {
						t.Fatalf("Create returned an instance for uid %q plan %q, want %q %q", inst.NodeClaimUID, inst.Plan, uid, c.plan)
					}
					if c.nodeID != "" && c.nodeID != inst.ID {
						t.Fatalf("Create returned a different node (%s) than before (%s) for %s", inst.ID, c.nodeID, uid)
					}
					c.nodeID = inst.ID
				case errors.Is(err, errInjected):
				case errors.Is(err, instance.ErrPending):
					if api.NodeDelay == 0 {
						t.Fatalf("ErrPending although nodes appear at once")
					}
				case errors.Is(err, instance.ErrQuotaExceeded):
					if existed || api.PoolCap == 0 || total < api.PoolCap {
						t.Fatalf("ErrQuotaExceeded with %d of %d pools (pool existed: %v)", total, api.PoolCap, existed)
					}
				case errors.Is(err, instance.ErrInsufficientCapacity):
					if existed || !outOfStock[c.plan] {
						t.Fatalf("ErrInsufficientCapacity for %s (out of stock: %v, pool existed: %v)", c.plan, outOfStock[c.plan], existed)
					}
				default:
					t.Fatalf("Create: unexpected error: %v", err)
				}
			},
			"delete": func(t *rapid.T) {
				uids := knownUIDs(func(*claim) bool { return true })
				if len(uids) == 0 {
					t.Skip("no claims")
				}
				uid := rapid.SampledFrom(uids).Draw(t, "uid")
				c := claims[uid]
				c.deleted = true
				switch rapid.SampledFrom([]string{"none", "none", "list fails", "delete fails", "delete response lost"}).Draw(t, "fault") {
				case "list fails":
					api.FailNext(fake.OpListNodePools, fake.Before, errInjected)
				case "delete fails":
					api.FailNext(fake.OpDeleteNodePool, fake.Before, errInjected)
				case "delete response lost":
					api.FailNext(fake.OpDeleteNodePool, fake.After, errInjected)
				}
				err := provider().Delete(ctx, uid, c.nodeID)
				api.ClearFaults()
				switch {
				case err == nil, errors.Is(err, errInjected):
				case errors.Is(err, instance.ErrNotFound):
					if left := ownedPools(uid, true); len(left) != 0 {
						t.Fatalf("Delete said not found but %d pools remain for %s", len(left), uid)
					}
				default:
					t.Fatalf("Delete: unexpected error: %v", err)
				}
			},
			"delete until gone": func(t *rapid.T) {
				uids := knownUIDs(func(*claim) bool { return true })
				if len(uids) == 0 {
					t.Skip("no claims")
				}
				uid := rapid.SampledFrom(uids).Draw(t, "uid")
				claims[uid].deleted = true
				for i := 0; ; i++ {
					err := provider().Delete(ctx, uid, claims[uid].nodeID)
					if errors.Is(err, instance.ErrNotFound) {
						break
					}
					if err != nil {
						t.Fatalf("Delete without faults: %v", err)
					}
					if i > api.NodeDelay+api.ActiveDelay+api.DeleteDelay+2 {
						t.Fatalf("Delete did not converge to not-found for %s", uid)
					}
					api.Tick()
				}
				if left := ownedPools(uid, true); len(left) != 0 {
					t.Fatalf("%d pools remain for %s after Delete converged", len(left), uid)
				}
			},
			"tick": func(*rapid.T) { api.Tick() },
			"restock or sell out": func(t *rapid.T) {
				plan := rapid.SampledFrom(plans).Draw(t, "plan")
				outOfStock[plan] = rapid.Bool().Draw(t, "out of stock")
				api.SetOutOfStock(plan, outOfStock[plan])
			},
			"add a pool Karpenter does not own": func(t *rapid.T) {
				if api.PoolCap > 0 && len(api.Pools()) >= api.PoolCap {
					t.Skip("cluster is full")
				}
				labels := map[string]string{}
				if rapid.Bool().Draw(t, "lookalike") {
					// Carries a NodeClaim's uid but not the managed mark.
					labels[vke.LabelNodeClaimUID] = rapid.SampledFrom([]string{"u0", "u1", "u2"}).Draw(t, "uid")
				}
				pool, err := api.CreateNodePool(ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 2, Label: "system", Plan: "system-plan", Labels: labels})
				if err != nil {
					t.Fatalf("adding a foreign pool: %v", err)
				}
				foreign[pool.ID] = true
			},
			"VKE replaces a node": func(t *rapid.T) {
				uids := knownUIDs(func(c *claim) bool { return !c.deleted })
				if len(uids) == 0 {
					t.Skip("no live claims")
				}
				uid := rapid.SampledFrom(uids).Draw(t, "uid")
				for _, p := range ownedPools(uid, false) {
					if api.ReplaceNode(p.ID) {
						claims[uid].nodeID = ""
					}
				}
			},
			"": func(t *rapid.T) {
				pools := api.Pools()
				if api.PoolCap > 0 && len(pools) > api.PoolCap {
					t.Fatalf("%d pools exceed the cap of %d", len(pools), api.PoolCap)
				}
				seenForeign := 0
				live := map[string]int{}
				withNode := map[string]string{}
				for _, p := range pools {
					if foreign[p.ID] {
						seenForeign++
						if p.Status == fake.StatusDeleting {
							t.Fatalf("pool %s, which Karpenter does not own, is being deleted", p.ID)
						}
						for _, n := range p.Nodes {
							if got, err := provider().Get(ctx, n.ID); !errors.Is(err, instance.ErrNotFound) {
								t.Fatalf("Get found node %s of pool %s, which Karpenter does not own: %+v, %v", n.ID, p.ID, got, err)
							}
						}
						continue
					}
					if !vke.Owned(p) {
						t.Fatalf("pool %s is neither foreign nor owned", p.ID)
					}
					uid := p.Labels[vke.LabelNodeClaimUID]
					if _, ok := claims[uid]; !ok {
						t.Fatalf("pool %s exists for uid %q, which was never requested", p.ID, uid)
					}
					if p.NodeQuantity != 1 || p.MinNodes != 1 || p.MaxNodes != 1 || p.AutoScaler || p.Labels[vke.LabelPoolStrategy] != vke.StrategyPerClaim {
						t.Fatalf("owned pool %s has the wrong shape: %+v", p.ID, p)
					}
					if p.Status != fake.StatusDeleting {
						live[uid]++
					}
					if len(p.Nodes) > 0 {
						withNode[p.Nodes[0].ID] = p.ID
					}
				}
				if seenForeign != len(foreign) {
					t.Fatalf("%d of %d pools Karpenter does not own are left", seenForeign, len(foreign))
				}
				for uid, n := range live {
					if n > 1 {
						t.Fatalf("%d live pools for NodeClaim %s, want at most 1", n, uid)
					}
				}

				listed, err := provider().List(ctx)
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				if len(listed) != len(withNode) {
					t.Fatalf("List returned %d instances, the API has %d owned pools with a node", len(listed), len(withNode))
				}
				seen := map[string]bool{}
				for _, inst := range listed {
					if seen[inst.ID] {
						t.Fatalf("List returned instance %s twice", inst.ID)
					}
					seen[inst.ID] = true
					if withNode[inst.ID] != inst.PoolID {
						t.Fatalf("List returned instance %s in pool %s, API says pool %q", inst.ID, inst.PoolID, withNode[inst.ID])
					}
					got, err := provider().Get(ctx, inst.ID)
					if err != nil || got.PoolID != inst.PoolID {
						t.Fatalf("Get(%s) = %+v, %v; List says pool %s", inst.ID, got, err, inst.PoolID)
					}
				}
			},
		})
	})
}

func TestCreateSendsTheExpectedPool(t *testing.T) {
	api := fake.NewAPI()
	req := request("uid-1")
	req.Tag = "team-a"
	req.UserData = "#cloud-config\n"
	req.Taints = []corev1.Taint{{Key: "dedicated", Value: "db", Effect: corev1.TaintEffectNoSchedule}}
	inst, err := newProvider(api, 0).Create(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	pool := api.Pools()[0]
	if inst.PoolID != pool.ID || inst.ID != pool.Nodes[0].ID || inst.NodeClaimName != "claim-uid-1" || inst.NodePoolName != "default" || inst.Altered != "" {
		t.Errorf("instance %+v does not match pool %+v", inst, pool)
	}
	if pool.Plan != "vc2-2c-4gb" || pool.Tag != "team-a" || pool.Label != "claim-uid-1" {
		t.Errorf("pool = %+v", pool)
	}
	if len(pool.Taints) != 1 || pool.Taints[0] != (vultr.Taint{Key: "dedicated", Value: "db", Effect: "NoSchedule"}) {
		t.Errorf("taints = %+v", pool.Taints)
	}
	if got := instance.ProviderID(inst.ID); got != "vultr://"+pool.Nodes[0].ID {
		t.Errorf("provider id = %q", got)
	}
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
	p := vke.NewProvider(api, clock.RealClock{}, vke.Options{ClusterID: fake.ClusterID})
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
	api := fake.NewAPI()
	api.NodeDelay = 1
	p := vke.NewProvider(api, clock.RealClock{}, vke.Options{ClusterID: fake.ClusterID, NodeWait: 5 * time.Second, NodePoll: 5 * time.Millisecond})
	go func() {
		time.Sleep(30 * time.Millisecond)
		api.Tick()
	}()
	inst, err := p.Create(context.Background(), request("uid-1"))
	if err != nil {
		t.Fatal(err)
	}
	if inst.ID == "" {
		t.Error("no instance id after waiting")
	}
	if api.Calls(fake.OpCreateNodePool) != 1 {
		t.Errorf("created %d pools, want 1", api.Calls(fake.OpCreateNodePool))
	}
}

func TestOutOfStockIsInsufficientCapacity(t *testing.T) {
	api := fake.NewAPI()
	api.SetOutOfStock("vc2-2c-4gb", true)
	_, err := newProvider(api, 0).Create(context.Background(), request("uid-1"))
	if !errors.Is(err, instance.ErrInsufficientCapacity) {
		t.Fatalf("err = %v, want ErrInsufficientCapacity", err)
	}
	if len(api.Pools()) != 0 {
		t.Error("a pool was created for an out-of-stock plan")
	}
}

func TestQuotaCountsPoolsKarpenterDoesNotOwn(t *testing.T) {
	api := fake.NewAPI()
	ctx := context.Background()
	for i := range 2 {
		if _, err := api.CreateNodePool(ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: fmt.Sprint("system-", i), Plan: "vc2-2c-4gb"}); err != nil {
			t.Fatal(err)
		}
	}
	p := newProvider(api, 3)
	if _, err := p.Create(ctx, request("uid-1")); err != nil {
		t.Fatalf("third pool should fit: %v", err)
	}
	if _, err := p.Create(ctx, request("uid-2")); !errors.Is(err, instance.ErrQuotaExceeded) {
		t.Fatalf("err = %v, want ErrQuotaExceeded", err)
	}
	// A retry for a NodeClaim that already has its pool is not blocked.
	if _, err := p.Create(ctx, request("uid-1")); err != nil {
		t.Fatalf("retry for an existing pool: %v", err)
	}
}

func TestAlteredPoolIsReported(t *testing.T) {
	api := fake.NewAPI()
	ctx := context.Background()
	p := newProvider(api, 0)
	inst, err := p.Create(ctx, request("uid-1"))
	if err != nil {
		t.Fatal(err)
	}
	api.UpdatePool(inst.PoolID, func(pool *vultr.NodePool) { pool.AutoScaler = true })
	got, err := p.Get(ctx, inst.ID)
	if err != nil || got.Altered == "" {
		t.Fatalf("Get = %+v, %v; want Altered set", got, err)
	}
}

func TestDeletePoolRefusesPoolsItDoesNotOwn(t *testing.T) {
	api := fake.NewAPI()
	ctx := context.Background()
	foreign, _ := api.CreateNodePool(ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: "system", Plan: "vc2-2c-4gb"})
	p := newProvider(api, 0)
	if err := p.DeletePool(ctx, foreign.ID); err == nil {
		t.Fatal("DeletePool deleted a pool Karpenter does not own")
	}
	if len(api.Pools()) != 1 {
		t.Fatal("the foreign pool is gone")
	}
	if err := p.DeletePool(ctx, "no-such-pool"); err != nil {
		t.Errorf("deleting a missing pool should succeed: %v", err)
	}
	// Delete by instance id must not reach into a foreign pool either.
	if err := p.Delete(ctx, "", foreign.Nodes[0].ID); !errors.Is(err, instance.ErrNotFound) {
		t.Errorf("Delete by a foreign node id = %v, want ErrNotFound", err)
	}
	if len(api.Pools()) != 1 {
		t.Fatal("the foreign pool is gone")
	}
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

// A pool that VKE is still setting up cannot be deleted. Delete must say so
// without an error, leave the pool for the next attempt, and finish the job
// once the pool is active.
func TestDeleteWaitsForAPendingPool(t *testing.T) {
	api := fake.NewAPI()
	api.ActiveDelay = 2
	ctx := context.Background()
	p := newProvider(api, 0)
	inst, err := p.Create(ctx, request("uid-1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for tick := range 2 {
		if err := p.Delete(ctx, "uid-1", inst.ID); err != nil {
			t.Fatalf("Delete of a pending pool after %d ticks = %v, want nil", tick, err)
		}
		if len(api.Pools()) != 1 {
			t.Fatalf("the pending pool was deleted after %d ticks", tick)
		}
		api.Tick()
	}
	if err := p.Delete(ctx, "uid-1", inst.ID); err != nil {
		t.Fatalf("Delete of the active pool: %v", err)
	}
	if err := p.Delete(ctx, "uid-1", inst.ID); !errors.Is(err, instance.ErrNotFound) {
		t.Fatalf("Delete after the pool is gone = %v, want ErrNotFound", err)
	}
}

// The wait for a pool's node is observed once, when Create hands the
// instance over, and not while the pool is still without its node.
func TestNodeWaitIsObservedWhenTheNodeIsListed(t *testing.T) {
	const name = "karpenter_vultr_node_pool_node_wait_duration_seconds"
	api := fake.NewAPI()
	api.NodeDelay = 1
	p := newProvider(api, 0)
	before := metricstest.Value(t, name, nil)
	if _, err := p.Create(context.Background(), request("uid-1")); !errors.Is(err, instance.ErrPending) {
		t.Fatalf("Create = %v, want ErrPending", err)
	}
	if got := metricstest.Value(t, name, nil) - before; got != 0 {
		t.Errorf("observed %v waits before the node was listed", got)
	}
	api.Tick()
	if _, err := p.Create(context.Background(), request("uid-1")); err != nil {
		t.Fatal(err)
	}
	if got := metricstest.Value(t, name, nil) - before; got != 1 {
		t.Errorf("observed %v waits, want 1", got)
	}
}

// A pool that never becomes active (seen live on 2026-12-22) can never be
// deleted. Delete keeps reporting that removal is under way, however often
// it is called, and the pool stays.
func TestDeleteOfAPoolThatNeverBecomesActive(t *testing.T) {
	api := fake.NewAPI()
	api.NeverActive = true
	p := newProvider(api, 0)
	inst, err := p.Create(context.Background(), request("uid-1"))
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		api.Tick()
		if err := p.Delete(context.Background(), "uid-1", inst.ID); err != nil {
			t.Fatalf("Delete = %v, want nil while the pool cannot be deleted", err)
		}
	}
	if pools := api.Pools(); len(pools) != 1 || pools[0].Status != fake.StatusPending {
		t.Errorf("pools = %+v, want the one pending pool", pools)
	}
}

// refusals returns what OwnedPools says VKE answered, by pool id.
func refusals(t interface{ Fatalf(string, ...any) }, p *vke.Provider) map[string]string {
	owned, err := p.OwnedPools(context.Background())
	if err != nil {
		t.Fatalf("OwnedPools: %v", err)
	}
	out := map[string]string{}
	for _, pool := range owned {
		if pool.Refusal != "" {
			out[pool.PoolID] = pool.Refusal
		}
	}
	return out
}

// VKE refused on 2026-12-22 to delete a pool whose status was active. The
// refusal is kept with VKE's words until the pool goes; other failures, and
// a pool that is already gone, are not refusals.
func TestRefusedDeletionIsRemembered(t *testing.T) {
	ctx := context.Background()
	api := fake.NewAPI()
	p := newProvider(api, 0)
	inst, err := p.Create(ctx, request("uid-1"))
	if err != nil {
		t.Fatal(err)
	}
	api.FailNext(fake.OpDeleteNodePool, fake.Before, errInjected)
	if err := p.Delete(ctx, "uid-1", inst.ID); !errors.Is(err, errInjected) {
		t.Fatalf("Delete = %v, want the injected failure", err)
	}
	if got := refusals(t, p); len(got) != 0 {
		t.Errorf("a failed request was taken for a refusal: %v", got)
	}

	api.SetRefusesDelete(inst.PoolID, true)
	if err := p.Delete(ctx, "uid-1", inst.ID); err != nil {
		t.Fatalf("Delete = %v, want nil while VKE refuses", err)
	}
	if got := refusals(t, p)[inst.PoolID]; !strings.Contains(got, "HTTP 403") || !strings.Contains(got, "until all nodes are active") {
		t.Errorf("refusal = %q, want VKE's answer", got)
	}
	if err := p.DeletePool(ctx, inst.PoolID); !errors.Is(err, vke.ErrPoolPending) {
		t.Errorf("DeletePool = %v, want ErrPoolPending", err)
	}

	// Accepted, but still listed for a while: no longer refused.
	api.DeleteDelay = 1
	api.SetRefusesDelete(inst.PoolID, false)
	if err := p.Delete(ctx, "uid-1", inst.ID); err != nil {
		t.Fatal(err)
	}
	if got := refusals(t, p); len(got) != 0 {
		t.Errorf("the refusal outlived the delete: %v", got)
	}
	api.Tick()
	if err := p.DeletePool(ctx, inst.PoolID); err != nil {
		t.Errorf("DeletePool of a pool that is gone = %v", err)
	}
	if got := refusals(t, p); len(got) != 0 {
		t.Errorf("a pool that is gone is reported as refused: %v", got)
	}
}

// Property: however long and odd VKE's answer is, what is kept of it is one
// line of valid text, short enough for a Kubernetes event.
func TestRefusalIsShortValidText(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		api := fake.NewAPI()
		p := newProvider(api, 0)
		inst, err := p.Create(context.Background(), request("uid-1"))
		if err != nil {
			t.Fatal(err)
		}
		tail := rapid.OneOf(rapid.String(), rapid.Map(rapid.SliceOf(rapid.Byte()), func(b []byte) string { return string(b) }),
			rapid.Map(rapid.IntRange(0, 5000), func(n int) string { return strings.Repeat("é", n) })).Draw(t, "tail")
		api.FailNext(fake.OpDeleteNodePool, fake.Before,
			&vultr.APIError{StatusCode: http.StatusForbidden, Body: "Cannot close Node Pool until " + tail})
		if err := p.DeletePool(context.Background(), inst.PoolID); !errors.Is(err, vke.ErrPoolPending) {
			t.Fatalf("DeletePool = %v, want ErrPoolPending", err)
		}
		got := refusals(t, p)[inst.PoolID]
		if !strings.HasPrefix(got, "HTTP 403: Cannot close Node Pool until") {
			t.Fatalf("refusal = %q", got)
		}
		if n := utf8.RuneCountInString(got); n > 256 || !utf8.ValidString(got) || strings.ContainsAny(got, "\r\n") {
			t.Fatalf("refusal has %d characters, valid = %v: %q", n, utf8.ValidString(got), got)
		}
	})
}
