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
package cloudprovider_test

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes/scheme"
	"pgregory.net/rapid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corev1alpha1 "sigs.k8s.io/karpenter/pkg/apis/v1alpha1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/cloudprovider/overlay"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

func (e *env) accept(percent int32) {
	e.nodeClass.Spec.PoolReusePremiumPercent = &percent
	if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
		e.failTestFn("updating the NodeClass: %v", err)
	}
}

// launch creates a node for the claim and records it. It returns its plan.
func (e *env) launch(claim *karpv1.NodeClaim) string {
	created, err := e.cp.Create(e.ctx, claim)
	if err != nil {
		e.failTestFn("launching %s: %v", claim.Name, err)
	}
	e.record(claim, created)
	return created.Labels[corev1.LabelInstanceTypeStable]
}

// shown returns the price at which Karpenter sees each plan.
func (e *env) shown(provider corecloudprovider.CloudProvider) map[string]float64 {
	types, err := provider.GetInstanceTypes(e.ctx, e.nodePool())
	if err != nil {
		e.failTestFn("getting instance types: %v", err)
	}
	out := map[string]float64{}
	for _, it := range types {
		out[it.Name] = it.Offerings[0].Price
	}
	return out
}

// stopGrowing makes the provider unable to grow any pool there is.
func (e *env) stopGrowing() {
	for _, pool := range e.api.Pools() {
		e.api.UpdatePool(pool.ID, func(p *vultr.NodePool) { p.AutoScaler = true })
	}
}

var twoPlans = []vultr.Plan{plan("cheap", 2, 4096, 0.030), plan("reused", 2, 4096, 0.033)}

func TestPremiumAtTheLimit(t *testing.T) {
	for percent, want := range map[int32]string{0: "cheap", 9: "cheap", 10: "reused", 11: "reused", 100: "reused"} {
		t.Run(fmt.Sprint(percent), func(t *testing.T) {
			e := newEnv(t.Fatalf, twoPlans)
			e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
			e.accept(percent)
			if got := e.launch(e.claim("1", "1Gi")); got != want {
				t.Errorf("launched %s, want %s", got, want)
			}
		})
	}
}

func TestPremiumIsOnlyPaidForAPoolThatGrows(t *testing.T) {
	e := newEnv(t.Fatalf, twoPlans)
	e.accept(10)
	if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
		t.Errorf("without any pool: launched %s, want cheap", got)
	}

	e = newEnv(t.Fatalf, twoPlans)
	e.accept(10)
	e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
	before := e.shown(cloudprovider.ShowReusePrices(e.cp, e.cp))
	e.stopGrowing()
	if after := e.shown(cloudprovider.ShowReusePrices(e.cp, e.cp)); after["reused"] != before["reused"] {
		t.Errorf("the price shown went from %v to %v because the pool cannot grow", before["reused"], after["reused"])
	}
	if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
		t.Errorf("with a pool that cannot grow: launched %s, want cheap", got)
	}
}

// remove starts the deletion of a NodeClaim, which stays until its node is gone.
func (e *env) remove(claim *karpv1.NodeClaim) {
	claim.Finalizers = []string{karpv1.TerminationFinalizer}
	if err := e.kube.Update(e.ctx, claim); err != nil {
		e.failTestFn("updating the NodeClaim: %v", err)
	}
	if err := e.kube.Delete(e.ctx, claim); err != nil {
		e.failTestFn("deleting the NodeClaim: %v", err)
	}
}

// A pool whose nodes are all on their way out will go with them. Paying to
// keep it would save no pool.
func TestNoPremiumForAPoolOnItsWayOut(t *testing.T) {
	for name, end := range map[string]func(*env, *karpv1.NodeClaim){
		"its last node is being deleted": (*env).remove,
		"its last node is left over": func(e *env, claim *karpv1.NodeClaim) {
			if err := e.kube.Delete(e.ctx, claim); err != nil {
				e.failTestFn("deleting the NodeClaim: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t.Fatalf, twoPlans)
			e.accept(10)
			last := e.claim("1", "1Gi", instanceTypeIn("reused"))
			e.launch(last)
			end(e, last)
			if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
				t.Errorf("launched %s, want cheap", got)
			}
		})
	}
	// The cheapest plan costs no premium, so its pool is kept.
	e := newEnv(t.Fatalf, twoPlans)
	e.accept(10)
	e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
	last := e.claim("1", "1Gi", instanceTypeIn("cheap"))
	e.launch(last)
	e.remove(last)
	if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
		t.Errorf("launched %s, want cheap, whose pool can still grow", got)
	}
}

// The cheapest plan is in use, and so looks the cheapest to consolidation too.
// A node of another plan would be replaced at once, although only the pool of
// that one can grow.
func TestNoPremiumOverAPlanInUse(t *testing.T) {
	e := newEnv(t.Fatalf, twoPlans)
	e.accept(10)
	e.launch(e.claim("1", "1Gi", instanceTypeIn("cheap")))
	e.stopGrowing()
	e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
	if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
		t.Errorf("launched %s, want cheap", got)
	}
}

// VKE may refuse to grow a pool that looked as if it could be grown. The
// launch then takes the cheapest plan, in the same attempt.
func TestPremiumWhenVKERefusesToGrow(t *testing.T) {
	e := newEnv(t.Fatalf, twoPlans)
	e.accept(10)
	e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
	e.api.FailNext(fake.OpResizeNodePool, fake.Before, &vultr.APIError{StatusCode: 400, Body: "no"})
	if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
		t.Errorf("launched %s, want cheap", got)
	}
	if n := len(e.api.Pools()); n != 2 {
		t.Errorf("%d pools, want 2", n)
	}
}

// Nodes with other taints are in other pools.
func TestPremiumLooksAtPoolsOfTheSameKindOnly(t *testing.T) {
	e := newEnv(t.Fatalf, twoPlans)
	e.accept(10)
	tainted := e.claim("1", "1Gi", instanceTypeIn("reused"))
	tainted.Spec.Taints = []corev1.Taint{{Key: "dedicated", Effect: corev1.TaintEffectNoSchedule}}
	e.launch(tainted)
	if got := e.shown(cloudprovider.ShowReusePrices(e.cp, e.cp))["reused"]; got != 0.033 {
		t.Errorf("the price shown is %v, want the real one", got)
	}
	if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
		t.Errorf("launched %s, want cheap", got)
	}
}

// With 0 or no value, Karpenter is given the very same instance types, and
// nothing more is asked of VKE.
func TestNoPremiumChangesNothing(t *testing.T) {
	calls := map[int32]int{}
	for _, percent := range []int32{-1, 0} { // -1 stands for no value
		e := newEnv(t.Fatalf, twoPlans)
		if percent == 0 {
			e.accept(0)
		}
		e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
		inner, _ := e.cp.GetInstanceTypes(e.ctx, e.nodePool())
		wrapped, _ := cloudprovider.ShowReusePrices(fixedTypes{e.cp, inner}, e.cp).GetInstanceTypes(e.ctx, e.nodePool())
		if !slices.Equal(inner, wrapped) {
			t.Errorf("percent %d: the instance types were replaced", percent)
		}
		before := e.api.Calls(fake.OpListNodePools)
		if got := e.launch(e.claim("1", "1Gi")); got != "cheap" {
			t.Errorf("percent %d: launched %s, want cheap", percent, got)
		}
		calls[percent] = e.api.Calls(fake.OpListNodePools) - before
	}
	// One listing before the pool is created: there is none for the choice.
	if calls[-1] != 1 || calls[0] != 1 {
		t.Errorf("listings of the pools for a launch: %v, want 1", calls)
	}
}

type fixedTypes struct {
	corecloudprovider.CloudProvider
	types []*corecloudprovider.InstanceType
}

func (f fixedTypes) GetInstanceTypes(context.Context, *karpv1.NodePool) ([]*corecloudprovider.InstanceType, error) {
	return f.types, nil
}

// The premium counts from the prices that NodeOverlays set, both for the
// choice and in what Karpenter is shown.
func TestPremiumCountsFromOverlaidPrices(t *testing.T) {
	price := func(p string) corev1alpha1.NodeOverlaySpec {
		return corev1alpha1.NodeOverlaySpec{Requirements: onPlans("reused"), Price: &p}
	}
	for overlaid, want := range map[string]string{"0.060": "reused", "0.061": "cheap", "0.020": "reused"} {
		t.Run(overlaid, func(t *testing.T) {
			e := newEnv(t.Fatalf, twoPlans)
			e.ctx = withGate(e.ctx, true)
			store := e.evaluate(price(overlaid))
			e.cp.WithOverlays(store)
			e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
			e.accept(100)

			kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
			shown := e.shown(cloudprovider.ShowReusePrices(overlay.Decorate(e.cp, kube, store), e.cp))
			var real float64
			if _, err := fmt.Sscan(overlaid, &real); err != nil {
				t.Fatal(err)
			}
			if math.Abs(shown["reused"]-real/2) > 1e-6 || shown["cheap"] != 0.030 {
				t.Errorf("shown %v, want half of %s for reused and 0.03 for cheap", shown, overlaid)
			}
			if got := e.launch(e.claim("1", "1Gi")); got != want {
				t.Errorf("launched %s, want %s", got, want)
			}
		})
	}
}

// Lowering a price must not lose what an overlay added.
func TestPremiumKeepsAnOverlaysCapacity(t *testing.T) {
	e := newEnv(t.Fatalf, twoPlans)
	e.ctx = withGate(e.ctx, true)
	e.accept(10)
	store := e.evaluate(corev1alpha1.NodeOverlaySpec{Requirements: onPlans("reused"), Capacity: corev1.ResourceList{device: resource.MustParse("1")}})
	e.cp.WithOverlays(store)
	e.launch(e.claim("1", "1Gi", instanceTypeIn("reused")))
	types, err := cloudprovider.ShowReusePrices(overlay.Decorate(e.cp, e.kube, store), e.cp).GetInstanceTypes(e.ctx, e.nodePool())
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range types {
		if _, ok := it.Capacity[device]; it.Name == "reused" && (!ok || !it.IsCapacityOverlayApplied() || it.Offerings[0].Price >= 0.033) {
			t.Errorf("capacity %v, marked %t, price %v", it.Capacity, it.IsCapacityOverlayApplied(), it.Offerings[0].Price)
		}
		if !it.Offerings[0].Launchable() {
			t.Errorf("%s is not launchable", it.Name)
		}
	}
}

// A copy with a lowered price is made field by field, since core's type cannot
// be copied as a whole. If core adds a field, see to it in withLoweredPrice.
func TestEveryFieldOfAnInstanceTypeIsKnown(t *testing.T) {
	var got []string
	for _, f := range reflect.VisibleFields(reflect.TypeFor[corecloudprovider.InstanceType]()) {
		got = append(got, f.Name)
	}
	want := []string{
		"Name", "Requirements", "Offerings", "Capacity", "VolumeAttachmentLimits", "DynamicResources", "AttributeBindings", "Overhead",
		"once", "allocatableOfferings", // a cache, to be made afresh
		"capacityOverlayApplied",
		// Another cache, made from DynamicResources, AttributeBindings and Offerings.
		"dynamicResourcesOnce", "allDynamicResources", "availableDynamicResources", "resolvedAttributeBindings",
	}
	if !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
}

// For any prices, premium and order of launches, removals and pools that stop
// growing, with NodeClaims that have no node yet or are being deleted:
//
//   - a node costs at most the premium more than the cheapest plan that would
//     have done, and more than that plan only if a node of its plan was there
//     to stay and no pool was created for it;
//   - no plan that would have done looks cheaper than a node just launched, so
//     that consolidation leaves it alone;
//   - what looks cheaper than a running node costs less by more than the
//     premium, or costs less and is in use already;
//   - a pool that stops growing changes no price that Karpenter sees.
//
// Prices are whole thousandths of a dollar here, so the limits are checked
// without rounding.
func TestPropertyPremium(t *testing.T) {
	sizes := []int{2, 2, 4, 4, 8}
	rapid.Check(t, func(t *rapid.T) {
		percent := int(rapid.OneOf(rapid.SampledFrom([]int32{0, 10, 20, 25, 50, 100}), rapid.Int32Range(0, 100)).Draw(t, "percent"))
		var plans []vultr.Plan
		cost, vcpu := map[string]int{}, map[string]int{}
		for i, size := range sizes {
			id := fmt.Sprintf("p%d", i)
			cost[id], vcpu[id] = rapid.IntRange(10, 40).Draw(t, id), size
			plans = append(plans, plan(id, size, 16384, float64(cost[id])/1000))
		}
		e := newEnv(t.Fatalf, plans)
		e.accept(int32(percent))
		provider := cloudprovider.ShowReusePrices(e.cp, e.cp)
		type node struct {
			claim *karpv1.NodeClaim
			plan  string
		}
		var nodes, leaving []node
		used := func() map[string]bool {
			out := map[string]bool{}
			for _, n := range nodes {
				out[n.plan] = true
			}
			return out
		}
		take := func(from *[]node) node {
			i := rapid.IntRange(0, len(*from)-1).Draw(t, "node")
			n := (*from)[i]
			*from = slices.Delete(*from, i, i+1)
			return n
		}

		for range rapid.IntRange(1, 12).Draw(t, "steps") {
			switch rapid.SampledFrom([]string{"launch", "launch", "launch", "stop growing", "remove", "node gone", "vanish", "no node yet"}).Draw(t, "step") {
			case "launch":
				cpu := rapid.SampledFrom([]int{1, 3, 6}).Draw(t, "cpu")
				allowed := rapid.SliceOfNDistinct(rapid.IntRange(0, len(sizes)-1), 1, len(sizes), rapid.ID[int]).Draw(t, "allowed")
				var fitting, names []string
				cheapest := 0
				for _, i := range allowed {
					id := plans[i].ID
					names = append(names, id)
					if vcpu[id] > cpu {
						fitting = append(fitting, id)
						if cheapest == 0 || cost[id] < cheapest {
							cheapest = cost[id]
						}
					}
				}
				if len(fitting) == 0 {
					continue
				}
				pools, inUse := len(e.api.Pools()), used()
				claim := e.claim(fmt.Sprint(cpu), "1Gi", instanceTypeIn(names...))
				got := e.launch(claim)
				nodes = append(nodes, node{claim, got})
				if cost[got]*100 > cheapest*(100+percent) {
					t.Fatalf("launched %s at %d, more than %d%% above %d", got, cost[got], percent, cheapest)
				}
				if cost[got] > cheapest && len(e.api.Pools()) > pools {
					t.Fatalf("a pool was created for %s at %d, although %d would have done", got, cost[got], cheapest)
				}
				if cost[got] > cheapest && !inUse[got] {
					t.Fatalf("%s was launched at %d, although %d would have done and no node of it was there to stay", got, cost[got], cheapest)
				}
				shown := e.shown(provider)
				for _, id := range fitting {
					if shown[id] < shown[got] {
						t.Fatalf("%s was launched, and %s looks cheaper: %v", got, id, shown)
					}
				}
			case "stop growing":
				before := e.shown(provider)
				e.stopGrowing()
				if after := e.shown(provider); fmt.Sprint(after) != fmt.Sprint(before) {
					t.Fatalf("the prices shown went from %v to %v", before, after)
				}
			case "remove":
				if len(nodes) == 0 {
					continue
				}
				n := take(&nodes)
				e.remove(n.claim)
				leaving = append(leaving, n)
			case "node gone":
				if len(leaving) == 0 {
					continue
				}
				n := take(&leaving)
				_ = e.cp.Delete(e.ctx, n.claim)
				if err := e.cp.Delete(e.ctx, n.claim); !corecloudprovider.IsNodeClaimNotFoundError(err) {
					leaving = append(leaving, n) // not yet
					continue
				}
				if err := e.kube.Get(e.ctx, client.ObjectKeyFromObject(n.claim), n.claim); err != nil {
					t.Fatal(err)
				}
				n.claim.Finalizers = nil
				if err := e.kube.Update(e.ctx, n.claim); err != nil {
					t.Fatal(err)
				}
			case "vanish": // the node is left over
				if len(nodes) == 0 {
					continue
				}
				if err := e.kube.Delete(e.ctx, take(&nodes).claim); err != nil {
					t.Fatal(err)
				}
			case "no node yet":
				before := e.shown(provider)
				e.claim("1", "1Gi")
				if after := e.shown(provider); fmt.Sprint(after) != fmt.Sprint(before) {
					t.Fatalf("a NodeClaim without a node changed the prices shown from %v to %v", before, after)
				}
			}
			inUse := used()
			shown := e.shown(provider)
			for _, n := range nodes {
				for id := range cost {
					if shown[id] < shown[n.plan] && cost[id]*(100+percent) >= cost[n.plan]*100 && (!inUse[id] || cost[id] >= cost[n.plan]) {
						t.Fatalf("%s at %d looks cheaper than %s at %d, in use: %v", id, cost[id], n.plan, cost[n.plan], inUse)
					}
				}
			}
		}
	})
}
