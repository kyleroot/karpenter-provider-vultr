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
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"pgregory.net/rapid"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const advice = "They may be out of stock; the cause is not known for certain. Karpenter tries again by itself. " +
	"Allowing more instance types in the NodePool's requirements would give it more to choose from."

func (e *env) stockOnly(ids ...string) {
	e.api.SetAvailable(region, ids)
	if err := e.types.RefreshAvailability(e.ctx); err != nil {
		e.failTestFn("refreshing availability: %v", err)
	}
}

func TestNoPlanAvailableNamesPlansReasonsAndTimes(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	e.stockOnly("vc2-2c-4gb", "vc2-4c-8gb", "vhp-2c-4gb-pricey")
	np := e.nodePool()
	text := func() string {
		t.Helper()
		got, err := e.cp.NoPlanAvailable(e.ctx, np)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	e.unavailable.MarkUndelivered("vc2-2c-4gb", 10*time.Minute)
	e.clock.Step(time.Minute)
	e.unavailable.MarkUnavailable("vc2-4c-8gb")
	if got := text(); got != "" {
		t.Errorf("with a plan left: %q", got)
	}
	np.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{instanceTypeIn("vc2-2c-4gb", "vc2-4c-8gb", "vc2-8c-32gb")}
	want := "None of the plans that this NodePool allows can be launched in " + region + " now. " +
		"Vultr accepted the request, but no working node came: vc2-2c-4gb (since 00:00, tried again from 00:10 UTC). " +
		"Vultr refused the plan: vc2-4c-8gb (since 00:01, tried again from 00:04 UTC). " +
		"Not on Vultr's list of available plans: vc2-8c-32gb. " + advice
	if got := text(); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	e.clock.Step(3 * time.Minute)
	if got := text(); got != "" {
		t.Errorf("after the refused plan may be tried again: %q", got)
	}
	np.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{instanceTypeIn("no-such-plan")}
	if got := text(); got != "" {
		t.Errorf("for a NodePool that allows no plan at all: %q", got)
	}
}

// A NodeClaim that VKE refuses says so in full only if no other plan is left
// for it.
func TestARefusalSaysWhetherAnotherPlanIsLeft(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	e.api.SetOutOfStock("vc2-2c-4gb", true)
	_, err := e.cp.Create(e.ctx, e.claim("1", "1Gi"))
	if !corecloudprovider.IsInsufficientCapacityError(err) || strings.Contains(err.Error(), advice) {
		t.Errorf("with other plans left: %v", err)
	}
	e = newEnv(t.Fatalf, defaultPlans)
	e.api.SetOutOfStock("vc2-2c-4gb", true)
	_, err = e.cp.Create(e.ctx, e.claim("1", "1Gi", instanceTypeIn("vc2-2c-4gb")))
	if !corecloudprovider.IsInsufficientCapacityError(err) || !strings.Contains(err.Error(), "Vultr refused the plan: vc2-2c-4gb (since 00:00, tried again from 00:03 UTC). "+advice) {
		t.Errorf("with none left: %v", err)
	}
	// Not a matter of stock.
	_, err = e.cp.Create(e.ctx, e.claim("64", "1Gi"))
	if !corecloudprovider.IsInsufficientCapacityError(err) || strings.Contains(err.Error(), "stock") {
		t.Errorf("for a NodeClaim that no plan can hold: %v", err)
	}
}

// A node that has come for a waiting NodeClaim is used, though its plan is avoided and no
// other is allowed.
func TestANodeOfAnAvoidedPlanIsUsed(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	only := instanceTypeIn("vc2-2c-4gb")
	e.api.NodeDelay = 1
	claim := e.claim("1", "1Gi", only)
	if _, err := e.cp.Create(e.ctx, claim); err == nil {
		t.Fatal("the node was listed at once")
	}
	e.unavailable.MarkUndelivered("vc2-2c-4gb", 10*time.Minute)
	e.api.Tick()
	if _, err := e.cp.Create(e.ctx, claim); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cp.Create(e.ctx, e.claim("1", "1Gi", only)); !corecloudprovider.IsInsufficientCapacityError(err) {
		t.Fatalf("err = %v, want InsufficientCapacityError", err)
	}
	if pools := e.api.Pools(); len(pools) != 1 || pools[0].NodeQuantity != 1 {
		t.Errorf("pools: %+v", pools)
	}
}

// Property: the warning is there exactly when no plan the NodePool allows can
// be launched, it names each of up to three plans for each reason, and it fits
// into a Kubernetes event however many plans there are.
func TestNoPlanAvailableIsThereExactlyWhenNoneIs(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 40).Draw(t, "plans")
		var all []vultr.Plan
		for i := range n {
			all = append(all, plan(fmt.Sprintf("vc2-with-quite-a-long-name-%d", i), 2, 4096, 0.03))
		}
		e := newEnv(t.Fatalf, all)
		var stock, allowed []string
		launchable := false
		for _, p := range all {
			state := rapid.SampledFrom([]string{"refused", "undelivered", "unlisted", "refused", "undelivered", "unlisted", "there"}).Draw(t, "state")
			if state != "unlisted" {
				stock = append(stock, p.ID)
			}
			switch state {
			case "refused":
				e.unavailable.MarkUnavailable(p.ID)
			case "undelivered":
				e.unavailable.MarkUndelivered(p.ID, time.Hour)
			}
			if rapid.Bool().Draw(t, "allowed") {
				allowed = append(allowed, p.ID)
				launchable = launchable || state == "there"
			}
		}
		if len(allowed) == 0 {
			t.Skip("no plan is allowed")
		}
		e.stockOnly(stock...)
		np := e.nodePool()
		np.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{{Key: corev1.LabelInstanceTypeStable, Operator: corev1.NodeSelectorOpIn, Values: allowed}}
		text, err := e.cp.NoPlanAvailable(e.ctx, np)
		if err != nil {
			t.Fatal(err)
		}
		if (text == "") != launchable {
			t.Fatalf("a plan can be launched: %v; text %q", launchable, text)
		}
		if len(text) > 1024 {
			t.Fatalf("%d characters: %q", len(text), text)
		}
		if named := strings.Count(text, "vc2-with"); !launchable && named < min(3, len(allowed)) {
			t.Fatalf("%d of %d plans are named: %q", named, len(allowed), text)
		}
	})
}
