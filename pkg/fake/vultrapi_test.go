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

package fake_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// VKE refused a pool with the name of another on 2026-12-30.
func TestNamesOfPoolsAreUnique(t *testing.T) {
	ctx := context.Background()
	api := fake.NewAPI()
	create := func(label string) (*vultr.NodePool, error) {
		return api.CreateNodePool(ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: label, Plan: "p"})
	}
	pool, err := create("a")
	if err != nil {
		t.Fatal(err)
	}
	var apiErr *vultr.APIError
	if _, err := create("a"); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity || vultr.IsPlanUnavailable(err) {
		t.Fatalf("a second pool of the same name: %v, want a 422 that is not about the plan", err)
	}
	if _, err := create("b"); err != nil {
		t.Fatal(err)
	}
	if err := api.DeleteNodePool(ctx, fake.ClusterID, pool.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := create("a"); err != nil {
		t.Fatalf("the name of a deleted pool is not free: %v", err)
	}
}

// State machine: the fake does with a pool's size and nodes what VKE did on
// 2026-12-26. Growing keeps the nodes there are and lists the new ones at
// once. Deleting a node takes that node and no other, and lowers the size by
// one, but never below one. A node that is not active cannot be deleted. A
// new pool is pending until its nodes are active, and one that has been
// active stays so while it grows.
func TestPropertySizesAndNodesFollowTheRequests(t *testing.T) {
	ctx := context.Background()
	rapid.Check(t, func(t *rapid.T) {
		api := fake.NewAPI()
		api.ActiveDelay = rapid.IntRange(0, 2).Draw(t, "active delay")
		size := rapid.IntRange(1, 3).Draw(t, "size")
		pool, err := api.CreateNodePool(ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: size, Plan: "p"})
		if err != nil {
			t.Fatal(err)
		}
		get := func() *vultr.NodePool {
			p, err := api.GetNodePool(ctx, fake.ClusterID, pool.ID)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		ids := func(p *vultr.NodePool) []string {
			var out []string
			for _, n := range p.Nodes {
				out = append(out, n.ID)
			}
			return out
		}
		want, wasActive := ids(pool), false
		t.Repeat(map[string]func(*rapid.T){
			"grow": func(t *rapid.T) {
				size += rapid.IntRange(0, 2).Draw(t, "by")
				grown, err := api.ResizeNodePool(ctx, fake.ClusterID, pool.ID, size)
				if err != nil {
					t.Fatal(err)
				}
				added := max(0, grown.NodeQuantity-len(want))
				got := ids(grown)
				if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
					t.Fatalf("nodes %v became %v", want, got)
				}
				if len(got)-len(want) > added {
					t.Fatalf("%d nodes for a size of %d", len(got), size)
				}
				want = got
			},
			"delete a node": func(t *rapid.T) {
				if len(want) == 0 {
					t.Skip("no nodes")
				}
				p := get()
				node := rapid.SampledFrom(p.Nodes).Draw(t, "node")
				err := api.DeleteNode(ctx, fake.ClusterID, pool.ID, node.ID)
				if p.Status != fake.StatusActive || node.Status != fake.StatusActive {
					if !vultr.IsNotActive(err) {
						t.Fatalf("deleting a node that is not active = %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				want = slices.DeleteFunc(want, func(id string) bool { return id == node.ID })
				size = max(1, size-1)
			},
			"tick": func(*rapid.T) { api.Tick() },
			"": func(t *rapid.T) {
				p := get()
				if p.NodeQuantity != size || !slices.Equal(ids(p), want) {
					t.Fatalf("size %d with nodes %v, want %d with %v", p.NodeQuantity, ids(p), size, want)
				}
				if wasActive && p.Status != fake.StatusActive {
					t.Fatalf("an active pool became %s", p.Status)
				}
				wasActive = p.Status == fake.StatusActive
			},
		})
	})
}
