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

package vultr_test

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// testdata/plans.json is a trimmed copy of a real GET /v2/plans response
// (2026-11-29).
func loadFixture(t testing.TB) []vultr.Plan {
	t.Helper()
	f, err := os.Open("testdata/plans.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	plans, next, err := vultr.DecodePlansPage(f)
	if err != nil {
		t.Fatal(err)
	}
	if next != "" {
		t.Fatalf("fixture has a next cursor %q", next)
	}
	return plans
}

func TestDecodeRealResponse(t *testing.T) {
	plans := loadFixture(t)
	byID := map[string]vultr.Plan{}
	for _, p := range plans {
		byID[p.ID] = p
	}
	if len(byID) != 14 {
		t.Fatalf("decoded %d distinct plans, want 14", len(byID))
	}
	p, ok := byID["vc2-1c-2gb"]
	if !ok {
		t.Fatal("vc2-1c-2gb missing")
	}
	if p.VCPUCount != 1 || p.RAM != 2048 || p.Type != "vc2" || p.StorageType != "local_storage" || !p.DeployOnDemand {
		t.Errorf("vc2-1c-2gb decoded wrongly: %+v", p)
	}
	if p.HourlyCost <= 0 {
		t.Errorf("vc2-1c-2gb has no hourly cost")
	}
	if got := p.HourlyCostIn("sao"); got != 0.021 {
		t.Errorf("vc2-1c-2gb in sao costs %v, want the regional 0.021", got)
	}
	if got := p.HourlyCostIn("ewr"); got != p.HourlyCost {
		t.Errorf("vc2-1c-2gb in ewr costs %v, want the default %v", got, p.HourlyCost)
	}
	if gpu := byID["vcg-l40s-16c-180g-48vram"]; gpu.GPUCount != 1 || gpu.GPUBrand != "NVIDIA" {
		t.Errorf("GPU plan decoded wrongly: %+v", gpu)
	}
	if vx := byID["vx1-g-2c-8g"]; vx.StorageType != "block_storage" {
		t.Errorf("vx1 plan storage type = %q, want block_storage", vx.StorageType)
	}
}

func TestLocationCostAcceptsEmptyForms(t *testing.T) {
	for _, form := range []string{`{}`, `[]`, `null`, ` [ ] `} {
		var p vultr.Plan
		if err := json.Unmarshal([]byte(`{"id":"x","hourly_cost":1,"location_cost":`+form+`}`), &p); err != nil {
			t.Errorf("location_cost %s: %v", form, err)
		}
		if len(p.LocationCost) != 0 || p.HourlyCostIn("ewr") != 1 {
			t.Errorf("location_cost %s: got %+v", form, p)
		}
	}
	var p vultr.Plan
	if err := json.Unmarshal([]byte(`{"location_cost":[1]}`), &p); err == nil {
		t.Error("a non-empty array must be rejected")
	}
}

func encodePage(t interface{ Fatalf(string, ...any) }, plans []vultr.Plan) []byte {
	b, err := json.Marshal(map[string]any{"plans": plans, "meta": map[string]any{"links": map[string]string{"next": ""}}})
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}
	return b
}

// Property: decoding is the inverse of encoding.
func TestDecodeRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		plans := rapid.SliceOf(fake.GenPlan()).Draw(t, "plans")
		got, next, err := vultr.DecodePlansPage(bytes.NewReader(encodePage(t, plans)))
		if err != nil {
			t.Fatalf("decoding: %v", err)
		}
		if next != "" {
			t.Fatalf("next = %q, want empty", next)
		}
		if len(got) != len(plans) {
			t.Fatalf("decoded %d plans, want %d", len(got), len(plans))
		}
		for i := range plans {
			if !reflect.DeepEqual(got[i], plans[i]) {
				t.Fatalf("plan %d: got %+v, want %+v", i, got[i], plans[i])
			}
		}
	})
}

// Property: the price in a region is that region's positive override when
// there is one, otherwise the default price; no other region's override can
// leak in.
func TestHourlyCostIn(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := fake.GenPlan().Draw(t, "plan")
		region := rapid.SampledFrom(append([]string{"nowhere"}, fake.Regions...)).Draw(t, "region")
		got := p.HourlyCostIn(region)
		override, has := p.LocationCost[region]
		want := p.HourlyCost
		if has && override.HourlyCost > 0 {
			want = override.HourlyCost
		}
		if got != want {
			t.Fatalf("HourlyCostIn(%q) = %v, want %v (plan %+v)", region, got, want, p)
		}
	})
}

// Fuzz: the decoder never panics, and whatever it accepts survives a
// re-encode and decode unchanged.
func FuzzDecodePlansPage(f *testing.F) {
	fixture, err := os.ReadFile("testdata/plans.json")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(fixture)
	f.Add([]byte(`{"plans":[{"id":"a","location_cost":[]}],"meta":{"links":{"next":"abc"}}}`))
	f.Add([]byte(`{"plans":null}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		plans, _, err := vultr.DecodePlansPage(bytes.NewReader(data))
		if err != nil {
			if !strings.Contains(err.Error(), "decoding plans") {
				t.Fatalf("error lacks context: %v", err)
			}
			return
		}
		again, _, err := vultr.DecodePlansPage(bytes.NewReader(encodePage(t, plans)))
		if err != nil {
			t.Fatalf("re-decoding accepted input: %v", err)
		}
		if len(plans) != len(again) {
			t.Fatalf("round trip changed the plan count: %d != %d", len(plans), len(again))
		}
		for i := range plans {
			// An absent or null location_cost re-encodes as null, and an
			// empty one as {}: both mean "no overrides".
			if len(plans[i].LocationCost) == 0 && len(again[i].LocationCost) == 0 {
				plans[i].LocationCost, again[i].LocationCost = nil, nil
			}
			if !reflect.DeepEqual(plans[i], again[i]) {
				t.Fatalf("round trip changed plan %d: %+v != %+v", i, plans[i], again[i])
			}
		}
	})
}
