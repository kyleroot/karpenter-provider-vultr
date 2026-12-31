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
	"slices"
	"strconv"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

func TestNodeForCarriesThePoolsLabelsAndTaints(t *testing.T) {
	pool := vultr.NodePool{
		Plan:   "vc2-2c-4gb",
		Labels: map[string]string{"team": "a"},
		Taints: []vultr.Taint{{Key: "dedicated", Value: "batch", Effect: "NoSchedule"}},
		Nodes:  []vultr.Node{{ID: "abc", Label: "pool-node-1"}},
	}
	node := fake.NodeFor(pool, "ewr")
	if node.Name != "pool-node-1" || node.Spec.ProviderID != "vultr://abc" {
		t.Fatalf("name %q, provider id %q", node.Name, node.Spec.ProviderID)
	}
	for key, want := range map[string]string{
		"team": "a", corev1.LabelInstanceTypeStable: "vc2-2c-4gb", corev1.LabelTopologyRegion: "ewr", fake.KubeProxyReadyLabel: "true",
	} {
		if node.Labels[key] != want {
			t.Errorf("label %s = %q, want %q", key, node.Labels[key], want)
		}
	}
	if _, ok := node.Labels[corev1.LabelTopologyZone]; ok {
		t.Error("VKE sets no zone label")
	}
	want := []corev1.Taint{{Key: "dedicated", Value: "batch", Effect: corev1.TaintEffectNoSchedule}}
	if !slices.Equal(node.Spec.Taints, want) {
		t.Errorf("taints %v, want %v", node.Spec.Taints, want)
	}
	if pool.Labels[corev1.LabelHostname] != "" {
		t.Error("NodeFor changed the pool's own labels")
	}
	if fake.NodeFor(vultr.NodePool{}, "ewr") != nil {
		t.Error("a pool with no node has no Node")
	}
}

// VKE says on every node whether its pool is VPC-only (seen on 2026-12-22 and
// 2026-12-31), and the fake keeps what the pool was created with.
func TestNodeForSaysWhetherThePoolIsVPCOnly(t *testing.T) {
	for _, vpcOnly := range []bool{false, true} {
		api := fake.NewAPI()
		pool, err := api.CreateNodePool(context.Background(), fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Label: "a", Plan: "p", VPCOnly: vpcOnly})
		if err != nil {
			t.Fatal(err)
		}
		if pool, err = api.GetNodePool(context.Background(), fake.ClusterID, pool.ID); err != nil {
			t.Fatal(err)
		}
		if got, want := fake.NodeFor(*pool, "ewr").Labels["vke.vultr.com/private-only-node"], strconv.FormatBool(vpcOnly); got != want {
			t.Errorf("a pool with vpc_only=%v gives a node the label %q, want %q", vpcOnly, got, want)
		}
	}
}

func genTaint() *rapid.Generator[vultr.Taint] {
	return rapid.Custom(func(t *rapid.T) vultr.Taint {
		return vultr.Taint{
			Key:    rapid.SampledFrom([]string{"a", "b", "c", "karpenter.sh/unregistered"}).Draw(t, "key"),
			Value:  rapid.SampledFrom([]string{"", "x"}).Draw(t, "value"),
			Effect: rapid.SampledFrom([]string{"NoSchedule", "NoExecute"}).Draw(t, "effect"),
		}
	})
}

// Re-applying a pool's taints only ever adds: afterwards the node has every
// pool taint, every taint it had before in the same order, and nothing else;
// and doing it again changes nothing.
func TestReapplyPoolTaintsOnlyAddsWhatIsMissing(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		pool := vultr.NodePool{Taints: rapid.SliceOfN(genTaint(), 0, 4).Draw(t, "pool")}
		node := &corev1.Node{Spec: corev1.NodeSpec{Taints: fake.PoolTaints(vultr.NodePool{Taints: rapid.SliceOfN(genTaint(), 0, 4).Draw(t, "node")})}}
		before := slices.Clone(node.Spec.Taints)
		has := func(taints []corev1.Taint, want corev1.Taint) bool {
			return slices.ContainsFunc(taints, func(have corev1.Taint) bool { return have.MatchTaint(&want) })
		}

		changed := fake.ReapplyPoolTaints(node, pool)

		if !slices.Equal(node.Spec.Taints[:len(before)], before) {
			t.Fatalf("existing taints changed: %v -> %v", before, node.Spec.Taints)
		}
		for _, taint := range fake.PoolTaints(pool) {
			if !has(node.Spec.Taints, taint) {
				t.Fatalf("pool taint %v missing from %v", taint, node.Spec.Taints)
			}
		}
		for _, taint := range node.Spec.Taints[len(before):] {
			if !has(fake.PoolTaints(pool), taint) || has(before, taint) {
				t.Fatalf("added %v, which the pool lacks or the node already had", taint)
			}
		}
		if changed != (len(node.Spec.Taints) > len(before)) {
			t.Fatalf("reported changed=%v for %d added", changed, len(node.Spec.Taints)-len(before))
		}
		if fake.ReapplyPoolTaints(node, pool) {
			t.Fatal("a second re-apply changed the node")
		}
	})
}
