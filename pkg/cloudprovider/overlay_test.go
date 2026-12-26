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
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"pgregory.net/rapid"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corev1alpha1 "sigs.k8s.io/karpenter/pkg/apis/v1alpha1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/controllers/nodeoverlay"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	coreoptions "sigs.k8s.io/karpenter/pkg/operator/options"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
)

const device = corev1.ResourceName("example.com/device")

func withGate(ctx context.Context, on bool) context.Context {
	gates := coreoptions.DefaultFeatureGates()
	gates.NodeOverlay = on
	return coreoptions.ToContext(ctx, &coreoptions.Options{FeatureGates: gates})
}

func onPlans(names ...string) []corev1alpha1.NodeSelectorRequirement {
	return []corev1alpha1.NodeSelectorRequirement{{Key: corev1.LabelInstanceTypeStable, Operator: corev1.NodeSelectorOpIn, Values: names}}
}

// evaluate has Karpenter's own overlay controller work out these overlays,
// into a store that it returns.
func (e *env) evaluate(specs ...corev1alpha1.NodeOverlaySpec) *nodeoverlay.InstanceTypeStore {
	builder := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).
		WithStatusSubresource(&corev1alpha1.NodeOverlay{}).WithObjects(e.nodePool())
	for i, spec := range specs {
		builder = builder.WithObjects(&corev1alpha1.NodeOverlay{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("overlay-%d", i)}, Spec: spec})
	}
	kube, store := builder.Build(), nodeoverlay.NewInstanceTypeStore()
	c := nodeoverlay.NewController(e.clock, kube, e.cp, store, state.NewCluster(e.clock, kube, e.cp))
	if result, err := c.Reconcile(e.ctx, reconcile.Request{}); err != nil || result.RequeueAfter == 0 {
		e.failTestFn("evaluating the overlays: %+v, %v", result, err)
	}
	return store
}

func TestCreateWaitsForTheOverlaysToBeEvaluated(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	ctx := withGate(e.ctx, true)
	claim := e.claim("1", "1Gi")

	// The store has not seen the NodePool, as just after a start.
	e.cp.WithOverlays(nodeoverlay.NewInstanceTypeStore())
	_, err := e.cp.Create(ctx, claim)
	var createErr *corecloudprovider.CreateError
	if !errors.As(err, &createErr) || createErr.ConditionReason != "NodeOverlaysNotEvaluated" || !corecloudprovider.IsUnevaluatedNodePoolError(err) {
		t.Fatalf("err = %v, want a CreateError that holds an UnevaluatedNodePoolError", err)
	}
	// Karpenter deletes the NodeClaim on these two and retries on others.
	if corecloudprovider.IsInsufficientCapacityError(err) || corecloudprovider.IsNodeClassNotReadyError(err) {
		t.Fatalf("err = %v would not be retried", err)
	}
	if len(e.api.Pools()) != 0 {
		t.Fatal("a pool was created on prices that may be wrong")
	}

	e.cp.WithOverlays(e.evaluate())
	if _, err := e.cp.Create(ctx, claim); err != nil || len(e.api.Pools()) != 1 {
		t.Fatalf("once evaluated: %v, %d pools", err, len(e.api.Pools()))
	}
}

func TestCreateWithoutANodePoolHasNoOverlays(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	e.cp.WithOverlays(nodeoverlay.NewInstanceTypeStore())
	claim := e.claim("1", "1Gi")
	delete(claim.Labels, karpv1.NodePoolLabelKey)
	if _, err := e.cp.Create(withGate(e.ctx, true), claim); err != nil {
		t.Fatal(err)
	}
	if got := e.api.Pools()[0].Plan; got != "vc2-2c-4gb" {
		t.Errorf("launched %s, want vc2-2c-4gb", got)
	}
}

// With the gate off, a store does not matter, whatever is in it: not even one
// that has never been filled.
func TestCreateIgnoresOverlaysWhenTheGateIsOff(t *testing.T) {
	half := "-50%"
	for name, store := range map[string]func(*env) *nodeoverlay.InstanceTypeStore{
		"no store":    func(*env) *nodeoverlay.InstanceTypeStore { return nil },
		"empty store": func(*env) *nodeoverlay.InstanceTypeStore { return nodeoverlay.NewInstanceTypeStore() },
		"an overlay": func(e *env) *nodeoverlay.InstanceTypeStore {
			return e.evaluate(corev1alpha1.NodeOverlaySpec{Requirements: onPlans("vhp-2c-4gb-pricey"), PriceAdjustment: &half})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t.Fatalf, defaultPlans)
			e.cp.WithOverlays(store(e))
			got, err := e.cp.Create(withGate(e.ctx, false), e.claim("1", "1Gi"))
			if err != nil {
				t.Fatal(err)
			}
			if plan := e.api.Pools()[0].Plan; plan != "vc2-2c-4gb" {
				t.Errorf("launched %s, want vc2-2c-4gb", plan)
			}
			if _, ok := got.Status.Capacity[device]; ok {
				t.Error("the NodeClaim has a resource from an overlay")
			}
		})
	}
}

// For any overlays: the plan launched is one the NodeClaim allows, holds what
// it asks for, and is the cheapest of those at the overlaid prices, or at
// Vultr's when the gate is off. The expected prices are worked out here.
func TestPropertyCreateChoosesByTheOverlaidPrices(t *testing.T) {
	var names []string
	for _, p := range defaultPlans {
		names = append(names, p.ID)
	}
	rapid.Check(t, func(t *rapid.T) {
		e := newEnv(t.Fatalf, defaultPlans)
		price, hasDevice := map[string]float64{}, map[string]bool{}
		for _, p := range defaultPlans {
			price[p.ID] = p.HourlyCost
		}
		gate := rapid.Bool().Draw(t, "gate")

		// At most one overlay for each plan and field: which of several wins
		// is Karpenter's to decide.
		var specs []corev1alpha1.NodeOverlaySpec
		for _, name := range names {
			if rapid.Bool().Draw(t, name+" has a price") {
				cents := rapid.IntRange(0, 50).Draw(t, name+" cents")
				value := fmt.Sprintf("%d.%02d", cents/100, cents%100)
				specs = append(specs, corev1alpha1.NodeOverlaySpec{Requirements: onPlans(name), Price: &value})
				if gate {
					price[name] = float64(cents) / 100
				}
			}
			if rapid.Bool().Draw(t, name+" has a device") {
				specs = append(specs, corev1alpha1.NodeOverlaySpec{Requirements: onPlans(name), Capacity: corev1.ResourceList{device: resource.MustParse("1")}})
				hasDevice[name] = gate
			}
		}
		e.ctx = withGate(e.ctx, gate)
		e.cp.WithOverlays(e.evaluate(specs...))

		allowed := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, len(names), rapid.ID).Draw(t, "allowed")
		cpu := rapid.SampledFrom([]int{1, 3, 6}).Draw(t, "cpu")
		wantsDevice := rapid.Bool().Draw(t, "wants a device")
		claim := e.claim(fmt.Sprint(cpu), "1Gi", instanceTypeIn(allowed...))
		if wantsDevice {
			claim.Spec.Resources.Requests[device] = resource.MustParse("1")
		}

		want := ""
		for _, p := range defaultPlans {
			// The CPUs asked for are chosen well clear of what a node reserves.
			if !slices.Contains(allowed, p.ID) || p.VCPUCount <= cpu || wantsDevice && !hasDevice[p.ID] {
				continue
			}
			if want == "" || price[p.ID] < price[want] || price[p.ID] == price[want] && p.ID < want {
				want = p.ID
			}
		}

		got, err := e.cp.Create(e.ctx, claim)
		if want == "" {
			if !corecloudprovider.IsInsufficientCapacityError(err) || len(e.api.Pools()) != 0 {
				t.Fatalf("err = %v and %d pools, want InsufficientCapacityError and none", err, len(e.api.Pools()))
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if plan := e.api.Pools()[0].Plan; plan != want {
			t.Fatalf("launched %s, want %s", plan, want)
		}
		if _, ok := got.Status.Allocatable[device]; ok != hasDevice[want] {
			t.Fatalf("the NodeClaim has the overlay's resource: %t, want %t", ok, hasDevice[want])
		}
		// The shared catalogue keeps Vultr's prices.
		base, _ := e.types.List(nil)
		for _, it := range base {
			for _, p := range defaultPlans {
				if p.ID == it.Name && it.Offerings[0].Price != p.HourlyCost {
					t.Fatalf("the catalogue's price of %s became %v", it.Name, it.Offerings[0].Price)
				}
			}
		}
	})
}

// An overlay may select on the provider's own labels.
func TestCreateFollowsAnOverlayOnTheFamilyLabel(t *testing.T) {
	plans := append(slices.Clone(defaultPlans), plan("vhf-2c-4gb", 2, 4096, 0.04))
	plans[len(plans)-1].Type = "vhf"
	e := newEnv(t.Fatalf, plans)
	adjustment := "-0.02"
	e.cp.WithOverlays(e.evaluate(corev1alpha1.NodeOverlaySpec{
		Requirements:    []corev1alpha1.NodeSelectorRequirement{{Key: v1alpha1.InstanceFamilyLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"vhf"}}},
		PriceAdjustment: &adjustment,
	}))
	if _, err := e.cp.Create(withGate(e.ctx, true), e.claim("1", "1Gi")); err != nil {
		t.Fatal(err)
	}
	if got := e.api.Pools()[0].Plan; got != "vhf-2c-4gb" {
		t.Errorf("launched %s, want vhf-2c-4gb", got)
	}
}

// poolSizes returns the size of the node pool of each plan. No plan may have two.
func (e *env) poolSizes() map[string]int {
	sizes := map[string]int{}
	for _, pool := range e.api.Pools() {
		if _, ok := sizes[pool.Plan]; ok {
			e.failTestFn("%s has two node pools", pool.Plan)
		}
		sizes[pool.Plan] = pool.NodeQuantity
	}
	return sizes
}

// The pool that is grown is the one of the plan chosen at the overlaid
// prices, not one that would have been right without the overlay.
func TestPoolsAreMatchedOnThePlanChosenByOverlays(t *testing.T) {
	const usual, discounted = "vc2-2c-4gb", "vhp-2c-4gb-pricey"
	half := "-50%"
	e := newEnv(t.Fatalf, defaultPlans)
	e.ctx = withGate(e.ctx, true)
	for i, step := range []struct {
		overlays []corev1alpha1.NodeOverlaySpec
		want     map[string]int
	}{
		{nil, map[string]int{usual: 1}},
		// A pool of the other plan exists and could grow.
		{[]corev1alpha1.NodeOverlaySpec{{Requirements: onPlans(discounted), PriceAdjustment: &half}}, map[string]int{usual: 1, discounted: 1}},
		{[]corev1alpha1.NodeOverlaySpec{{Requirements: onPlans(discounted), PriceAdjustment: &half}}, map[string]int{usual: 1, discounted: 2}},
		{nil, map[string]int{usual: 2, discounted: 2}},
	} {
		e.cp.WithOverlays(e.evaluate(step.overlays...))
		claim := e.claim("1", "1Gi")
		created, err := e.cp.Create(e.ctx, claim)
		if err != nil {
			t.Fatalf("launch %d: %v", i, err)
		}
		e.record(claim, created)
		if got := e.poolSizes(); !maps.Equal(got, step.want) {
			t.Fatalf("after launch %d the pools are %v, want %v", i, got, step.want)
		}
	}
}

// For any launches while the overlays change and the gate goes on and off:
// there is one pool for each plan that was the cheapest at some launch, with
// as many nodes as there were such launches, and no node is given out twice.
func TestPropertyPoolsFollowTheOverlaidChoice(t *testing.T) {
	// Every plan holds what these NodeClaims ask for.
	rapid.Check(t, func(t *rapid.T) {
		e := newEnv(t.Fatalf, defaultPlans)
		base := e.ctx
		want, nodes := map[string]int{}, map[string]bool{}
		for range rapid.IntRange(1, 8).Draw(t, "launches") {
			gate := rapid.Bool().Draw(t, "gate")
			var specs []corev1alpha1.NodeOverlaySpec
			cheapest, lowest := "", 0.0
			for _, p := range defaultPlans {
				price := p.HourlyCost
				if rapid.Bool().Draw(t, p.ID+" has a price") {
					cents := rapid.IntRange(0, 50).Draw(t, p.ID+" cents")
					value := fmt.Sprintf("%d.%02d", cents/100, cents%100)
					specs = append(specs, corev1alpha1.NodeOverlaySpec{Requirements: onPlans(p.ID), Price: &value})
					if gate {
						price = float64(cents) / 100
					}
				}
				if cheapest == "" || price < lowest || price == lowest && p.ID < cheapest {
					cheapest, lowest = p.ID, price
				}
			}
			e.ctx = withGate(base, gate)
			e.cp.WithOverlays(e.evaluate(specs...))
			claim := e.claim("1", "1Gi")
			created, err := e.cp.Create(e.ctx, claim)
			if err != nil {
				t.Fatal(err)
			}
			e.record(claim, created)
			want[cheapest]++
			if got := created.Labels[corev1.LabelInstanceTypeStable]; got != cheapest {
				t.Fatalf("the NodeClaim says %s, want %s", got, cheapest)
			}
			if nodes[created.Status.ProviderID] {
				t.Fatalf("%s was given out twice", created.Status.ProviderID)
			}
			nodes[created.Status.ProviderID] = true
			if got := e.poolSizes(); !maps.Equal(got, want) {
				t.Fatalf("pools are %v, want %v", got, want)
			}
		}
	})
}
