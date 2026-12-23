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

package instancetype_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"sort"
	"testing"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

var errBoom = errors.New("boom")

// State machine: against an API whose catalogue, stock and failures change at
// random, the provider always serves the catalogue and stock from its last
// successful refresh of each, and never offers an ineligible plan.
func TestCatalogueTracksLastGoodRefresh(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		opts := instancetype.Options{Region: rapid.SampledFrom(fake.Regions).Draw(t, "region")}.WithDefaults()
		api := fake.NewAPI()
		provider := instancetype.NewProvider(api, opts)

		// What the API holds now.
		var apiPlans []vultr.Plan
		var apiStock []string
		plansFailing, stockFailing := false, false
		// The model: what the provider should be serving.
		var goodPlans []vultr.Plan
		var goodStock []string
		plansLoaded, stockLoaded := false, false

		t.Repeat(map[string]func(*rapid.T){
			"change plans": func(t *rapid.T) {
				apiPlans = rapid.SliceOfN(fake.GenPlan(), 0, 12).Draw(t, "plans")
				api.SetPlans(apiPlans)
			},
			"change stock": func(t *rapid.T) {
				ids := []string{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"}
				apiStock = rapid.SliceOfDistinct(rapid.SampledFrom(ids), rapid.ID[string]).Draw(t, "stock")
				api.SetAvailable(opts.Region, apiStock)
			},
			"toggle plans failure": func(t *rapid.T) {
				plansFailing = !plansFailing
				api.FailPlans(map[bool]error{true: errBoom}[plansFailing])
			},
			"toggle stock failure": func(t *rapid.T) {
				stockFailing = !stockFailing
				api.FailAvailability(map[bool]error{true: errBoom}[stockFailing])
			},
			"refresh plans": func(t *rapid.T) {
				err := provider.RefreshPlans(ctx)
				if (err != nil) != plansFailing {
					t.Fatalf("RefreshPlans error = %v, API failing = %v", err, plansFailing)
				}
				if err == nil {
					goodPlans, plansLoaded = slices.Clone(apiPlans), true
				}
			},
			"refresh stock": func(t *rapid.T) {
				err := provider.RefreshAvailability(ctx)
				if (err != nil) != stockFailing {
					t.Fatalf("RefreshAvailability error = %v, API failing = %v", err, stockFailing)
				}
				if err == nil {
					goodStock, stockLoaded = slices.Clone(apiStock), true
				}
			},
			"": func(t *rapid.T) {
				types, err := provider.List(nil)
				if !plansLoaded {
					if !errors.Is(err, instancetype.ErrNotLoaded) {
						t.Fatalf("List before any successful refresh: err = %v, want ErrNotLoaded", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("List: %v", err)
				}

				// Expected: the first eligible plan of each id, by name.
				want := map[string]vultr.Plan{}
				for _, p := range goodPlans {
					if _, dup := want[p.ID]; !dup && instancetype.Eligible(p, opts) {
						want[p.ID] = p
					}
				}
				if len(types) != len(want) {
					t.Fatalf("listed %d instance types, want %d", len(types), len(want))
				}
				names := make([]string, 0, len(types))
				for _, it := range types {
					names = append(names, it.Name)
					p, ok := want[it.Name]
					if !ok {
						t.Fatalf("listed %q, which is not an eligible plan of the last good catalogue", it.Name)
					}
					wantAvailable := p.OfferedIn(opts.Region) && (!stockLoaded || slices.Contains(goodStock, p.ID))
					if got := it.Offerings[0].Available; got != wantAvailable {
						t.Fatalf("%q available = %v, want %v", it.Name, got, wantAvailable)
					}
					if got := it.Offerings[0].Price; got != p.HourlyCostIn(opts.Region) {
						t.Fatalf("%q price = %v, want %v", it.Name, got, p.HourlyCostIn(opts.Region))
					}
				}
				if !sort.StringsAreSorted(names) {
					t.Fatalf("instance types are not sorted by name: %v", names)
				}
				for i := 1; i < len(names); i++ {
					if names[i] == names[i-1] {
						t.Fatalf("duplicate instance type %q", names[i])
					}
				}

				// Listing again without a refresh returns the cached slice.
				again, err := provider.List(nil)
				if err != nil {
					t.Fatalf("second List: %v", err)
				}
				if len(types) > 0 && &types[0] != &again[0] {
					t.Fatalf("List rebuilt the instance types although nothing changed")
				}
			},
		})
	})
}

func TestListCachesPerKubeletConfiguration(t *testing.T) {
	api := fake.NewAPI()
	api.SetPlans([]vultr.Plan{{ID: "vc2-2c-4gb", VCPUCount: 2, RAM: 4096, Disk: 80, Type: "vc2", HourlyCost: 0.03,
		DeployOnDemand: true, StorageType: "local_storage", Locations: []string{"ewr"}}})
	provider := instancetype.NewProvider(api, instancetype.Options{Region: "ewr"})
	if err := provider.RefreshPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	thirty, fifty := int32(30), int32(50)
	a, _ := provider.List(&v1alpha1.KubeletConfiguration{MaxPods: &thirty})
	b, _ := provider.List(&v1alpha1.KubeletConfiguration{MaxPods: &fifty})
	a2, _ := provider.List(&v1alpha1.KubeletConfiguration{MaxPods: &thirty})
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("listed %d and %d instance types, want 1 and 1", len(a), len(b))
	}
	if a[0].Capacity.Pods().Value() != 30 || b[0].Capacity.Pods().Value() != 50 {
		t.Errorf("kubelet configurations were mixed up: %d and %d pods", a[0].Capacity.Pods().Value(), b[0].Capacity.Pods().Value())
	}
	if a[0] != a2[0] {
		t.Error("the same kubelet configuration must hit the cache")
	}
}

// The real catalogue, trimmed: the default options offer the ordinary
// families in ewr and nothing else.
func TestRealCatalogue(t *testing.T) {
	f, err := os.Open("../../vultr/testdata/plans.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	plans, _, err := vultr.DecodePlansPage(f)
	if err != nil {
		t.Fatal(err)
	}
	api := fake.NewAPI()
	api.SetPlans(plans)
	api.SetAvailable("ewr", []string{"vc2-1c-2gb", "vc2-2c-4gb", "vhp-2c-4gb-amd"})

	provider := instancetype.NewProvider(api, instancetype.Options{Region: "ewr"})
	ctx := context.Background()
	if err := provider.RefreshPlans(ctx); err != nil {
		t.Fatal(err)
	}
	if err := provider.RefreshAvailability(ctx); err != nil {
		t.Fatal(err)
	}
	types, err := provider.List(nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, it := range types {
		got[it.Name] = it.Offerings[0].Available
	}
	want := map[string]bool{
		"vc2-1c-2gb":           true,
		"vc2-2c-4gb":           true,
		"vc2-4c-8gb":           false,
		"vhf-2c-4gb":           false,
		"vhp-2c-4gb-amd":       true,
		"vhp-4c-8gb-intel":     false,
		"voc-c-1c-2gb-25s-amd": false,
		"voc-g-2c-8gb-50s-amd": false,
	}
	if len(got) != len(want) {
		t.Errorf("listed %v, want %v", got, want)
	}
	for name, available := range want {
		if a, ok := got[name]; !ok || a != available {
			t.Errorf("%s: listed=%v available=%v, want available=%v", name, ok, a, available)
		}
	}
}

// Property: after any successful refreshes, the plan gauges agree with what
// List serves: the number of instance types, and how many have an available
// offering.
func TestPlanGaugesMatchTheCatalogue(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		opts := instancetype.Options{Region: rapid.SampledFrom(fake.Regions).Draw(t, "region")}.WithDefaults()
		api := fake.NewAPI()
		provider := instancetype.NewProvider(api, opts)
		api.SetPlans(rapid.SliceOfN(fake.GenPlan(), 0, 12).Draw(t, "plans"))
		if err := provider.RefreshPlans(ctx); err != nil {
			t.Fatal(err)
		}
		if rapid.Bool().Draw(t, "stock known") {
			ids := []string{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"}
			api.SetAvailable(opts.Region, rapid.SliceOfDistinct(rapid.SampledFrom(ids), rapid.ID[string]).Draw(t, "stock"))
			if err := provider.RefreshAvailability(ctx); err != nil {
				t.Fatal(err)
			}
		}
		types, err := provider.List(nil)
		if err != nil {
			t.Fatal(err)
		}
		available := 0
		for _, it := range types {
			if len(it.Offerings.Available()) > 0 {
				available++
			}
		}
		if got := metricstest.Value(t, "karpenter_vultr_catalogue_plans", nil); int(got) != len(types) {
			t.Fatalf("catalogue_plans = %v, List serves %d", got, len(types))
		}
		if got := metricstest.Value(t, "karpenter_vultr_catalogue_plans_available", nil); int(got) != available {
			t.Fatalf("catalogue_plans_available = %v, %d types have an available offering", got, available)
		}
	})
}
