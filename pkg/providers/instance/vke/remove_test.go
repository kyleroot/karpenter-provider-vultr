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
	"slices"
	"testing"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// Collect receives a machine from an earlier listing. If its node has since
// been assigned to a NodeClaim, the fresh look must protect that node. Ownership
// can be recorded on the NodeClaim or only in an in-flight launch.
func TestCollectDoesNotDeleteANodeHeldByAnotherNodeClaim(t *testing.T) {
	tests := []struct {
		name   string
		launch func(*fixture, *testing.T) *instance.Instance
	}{
		{
			name: "recorded on the NodeClaim",
			launch: func(f *fixture, t *testing.T) *instance.Instance {
				inst := f.mustLaunch(t, "a")
				f.mustLaunch(t, "b") // exercise the DeleteNode path, not only deleting the last pool
				return inst
			},
		},
		{
			name: "held by an in-flight launch",
			launch: func(f *fixture, t *testing.T) *instance.Instance {
				f.cluster.set(vke.Claim{Name: "claim-a", UID: "a", NodePool: "default"})
				inst, err := f.p.Create(f.ctx, request("a"))
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				if got := f.cluster.claims["a"].InstanceID; got != "" {
					t.Fatalf("NodeClaim instance = %q, want it unrecorded", got)
				}
				return inst
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture()
			inst := tt.launch(f, t)

			deleted, err := f.p.Collect(f.ctx, vke.Machine{PoolID: inst.PoolID, NodeID: inst.ID})
			if err != nil || deleted {
				t.Fatalf("Collect = %v, %v, want no deletion and no error", deleted, err)
			}
			if got := f.api.Calls(fake.OpDeleteNode); got != 0 {
				t.Errorf("deleted %d nodes, want 0", got)
			}
			if got := f.api.Calls(fake.OpDeleteNodePool); got != 0 {
				t.Errorf("deleted %d pools, want 0", got)
			}
			pools := f.api.Pools()
			if len(pools) != 1 || !slices.ContainsFunc(pools[0].Nodes, func(n vultr.Node) bool { return n.ID == inst.ID }) {
				t.Fatalf("pools after Collect = %+v, want the owned node left alone", pools)
			}
		})
	}
}

// snapshotHookCluster runs a change after the cluster side of a look. The
// pools have already been listed at that point, so this models a change
// between Collect's two looks. beforeSnapshot runs once the pools have been
// listed and before the cluster is read.
type snapshotHookCluster struct {
	*cluster
	beforeSnapshot, afterSnapshot func()
}

func (c *snapshotHookCluster) Snapshot(ctx context.Context) (vke.Snapshot, error) {
	if c.beforeSnapshot != nil {
		c.beforeSnapshot()
	}
	snapshot, err := c.cluster.Snapshot(ctx)
	if c.afterSnapshot != nil {
		c.afterSnapshot()
	}
	return snapshot, err
}

// Ownership can also arrive between Collect's first look and the fresh look
// under the pool lock. The node must stay even though the first view had no owner.
func TestCollectDoesNotDeleteANodeThatGainsAnOwnerBetweenLooks(t *testing.T) {
	f := newFixture()
	inst := f.mustLaunch(t, "a")
	f.cluster.remove("a")

	looks := 0
	cluster := &snapshotHookCluster{cluster: f.cluster}
	cluster.afterSnapshot = func() {
		looks++
		if looks == 1 {
			f.cluster.set(vke.Claim{Name: "claim-a", UID: "a", NodePool: "default", InstanceID: inst.ID})
		}
	}
	f.p = vke.NewProvider(f.api, cluster, f.clock, f.unavailable, vke.Options{ClusterID: fake.ClusterID})

	deleted, err := f.p.Collect(f.ctx, vke.Machine{PoolID: inst.PoolID, NodeID: inst.ID})
	if err != nil || deleted {
		t.Fatalf("Collect = %v, %v, want no deletion and no error", deleted, err)
	}
	if looks < 2 {
		t.Fatalf("Collect made %d looks, want at least 2", looks)
	}
	if got := f.api.Calls(fake.OpDeleteNode); got != 0 {
		t.Errorf("deleted %d nodes, want 0", got)
	}
	if got := f.api.Calls(fake.OpDeleteNodePool); got != 0 {
		t.Errorf("deleted %d pools, want 0", got)
	}
}

// An empty pool in the first listing may have gained a node before the second
// one. Collect must not delete it on the strength of the stale machine.
func TestCollectDoesNotDeleteAPoolThatGainedANode(t *testing.T) {
	f := newFixture()
	inst := f.mustLaunch(t, "a")
	pool := f.api.Pools()[0]
	if err := f.api.DeleteNode(f.ctx, fake.ClusterID, pool.ID, inst.ID); err != nil {
		t.Fatal(err)
	}
	f.cluster.remove("a")
	if nodes := f.api.Pools()[0].Nodes; len(nodes) != 0 {
		t.Fatalf("pool nodes = %+v, want an empty pool", nodes)
	}

	looks := 0
	cluster := &snapshotHookCluster{cluster: f.cluster}
	cluster.afterSnapshot = func() {
		looks++
		if looks == 1 {
			// The first listing was empty; the next one must see this node.
			if _, err := f.api.ResizeNodePool(f.ctx, fake.ClusterID, pool.ID, 2); err != nil {
				t.Errorf("adding a node between looks: %v", err)
			}
		}
	}
	f.p = vke.NewProvider(f.api, cluster, f.clock, f.unavailable, vke.Options{ClusterID: fake.ClusterID})

	deleted, err := f.p.Collect(f.ctx, vke.Machine{PoolID: pool.ID})
	if err != nil || deleted {
		t.Fatalf("Collect = %v, %v, want no deletion and no error", deleted, err)
	}
	if looks < 2 {
		t.Fatalf("Collect made %d looks, want at least 2", looks)
	}
	if got := f.api.Calls(fake.OpDeleteNodePool); got != 0 {
		t.Errorf("deleted %d pools, want 0", got)
	}
	pools := f.api.Pools()
	if len(pools) != 1 || len(pools[0].Nodes) != 1 {
		t.Fatalf("pools after Collect = %+v, want the pool and its new node left alone", pools)
	}
}
