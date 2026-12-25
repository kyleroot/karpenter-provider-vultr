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
	"fmt"
	"testing"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// The GPU plans of 2026-12-25, as GET /v2/plans gives them: only the L40S
// plans have a count.
func TestGPUsOfVultrsPlans(t *testing.T) {
	for _, c := range []struct {
		id    string
		brand string
		count int
		want  int
	}{
		{"vcg-a16-6c-60g-16vram", "NVIDIA", 0, 1},
		{"vcg-a16-12c-120g-32vram", "NVIDIA", 0, 2},
		{"vcg-a16-96c-960g-256vram", "NVIDIA", 0, 16},
		{"vcg-a40-24c-120g-48vram", "NVIDIA", 0, 1},
		{"vcg-a40-96c-480g-192vram", "NVIDIA", 0, 4},
		{"vcg-a100-12c-120g-80vram", "NVIDIA", 0, 1},
		{"vcg-a100-96c-960g-640vram", "NVIDIA", 0, 8},
		{"vcg-h100-216c-1914gb-640vram", "NVIDIA", 0, 8},
		{"vcg-b200-248c-2826g-1536vram", "NVIDIA", 0, 8},
		{"vcg-b200-248c-2826g-1536vram-roce", "NVIDIA", 0, 8},
		{"vcg-mi325x-252c-2872g-1536vram", "AMD", 0, 6},
		{"vcg-mi355x-252c-2872g-2304vram", "AMD", 0, 8},
		{"vcg-l40s-16c-180g-48vram", "NVIDIA", 1, 1},
		{"vcg-l40s-64c-750g-192vram", "NVIDIA", 4, 4},
		// Not to be guessed at: an unknown model, a part of a GPU, no size.
		{"vcg-z9-6c-60g-16vram", "NVIDIA", 0, 0},
		{"vcg-a16-1c-8g-2vram", "NVIDIA", 0, 0},
		{"vcg-a16-6c-60g", "NVIDIA", 0, 0},
		{"vc2-2c-4gb", "none", 0, 0},
	} {
		p := vultr.Plan{ID: c.id, GPUBrand: c.brand, GPUCount: c.count}
		if got := p.GPUs(); got != c.want {
			t.Errorf("%s: %d GPUs, want %d", c.id, got, c.want)
		}
		if got, want := p.HasGPU(), c.brand != "none"; got != want {
			t.Errorf("%s: HasGPU = %v, want %v", c.id, got, want)
		}
	}
}

func TestGPUPlanInTheRecordedResponse(t *testing.T) {
	for _, p := range loadFixture(t) {
		if want := p.GPUBrand == "NVIDIA"; p.HasGPU() != want || (p.GPUs() == 1) != want {
			t.Errorf("%s: HasGPU %v, %d GPUs; brand %q", p.ID, p.HasGPU(), p.GPUs(), p.GPUBrand)
		}
	}
}

// Property: n GPUs' worth of memory in the id is read back as n, and a count
// that the API does give always wins over the id.
func TestPropertyGPUsFromTheID(t *testing.T) {
	models := map[string]int{"a16": 16, "a40": 48, "a100": 80, "h100": 80, "b200": 192, "mi355x": 288}
	rapid.Check(t, func(t *rapid.T) {
		model := rapid.SampledFrom([]string{"a16", "a40", "a100", "h100", "b200", "mi355x"}).Draw(t, "model")
		n := rapid.IntRange(1, 16).Draw(t, "gpus")
		p := vultr.Plan{
			ID: fmt.Sprintf("vcg-%s-%dc-%dg-%dvram", model, rapid.IntRange(1, 256).Draw(t, "vcpus"),
				rapid.IntRange(1, 4096).Draw(t, "memory"), n*models[model]),
			GPUBrand: rapid.SampledFrom([]string{"NVIDIA", "AMD"}).Draw(t, "brand"), Type: "vdm",
		}
		if got := p.GPUs(); got != n {
			t.Fatalf("%s: %d GPUs, want %d", p.ID, got, n)
		}
		p.GPUCount = rapid.IntRange(1, 16).Draw(t, "count")
		if got := p.GPUs(); got != p.GPUCount {
			t.Fatalf("%s with gpu_count %d: %d GPUs", p.ID, p.GPUCount, got)
		}
	})
}

// Whatever the API sends, the count is never negative, and a plan with a
// count has a GPU.
func FuzzPlanGPUs(f *testing.F) {
	f.Add("vcg-a16-6c-60g-16vram", "NVIDIA", "vdm", 0)
	f.Add("vcg-l40s-16c-180g-48vram", "NVIDIA", "vcg", 1)
	f.Add("vc2-1c-2gb", "none", "vc2", 0)
	f.Add("vcg-a16--999999vram", "", "", -1)
	f.Fuzz(func(t *testing.T, id, brand, family string, count int) {
		p := vultr.Plan{ID: id, GPUBrand: brand, Type: family, GPUCount: count}
		if n := p.GPUs(); n < 0 || (n > 0 && !p.HasGPU()) {
			t.Fatalf("%+v: %d GPUs, HasGPU %v", p, n, p.HasGPU())
		}
	})
}
