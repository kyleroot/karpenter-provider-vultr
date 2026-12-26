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

package fake

import (
	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// Regions are the region ids the generators draw from.
var Regions = []string{"ewr", "sao", "ams", "sgp"}

// PlanTypes are the plan families the generators draw from.
var PlanTypes = []string{"vc2", "vhf", "vhp", "voc", "vcg", "vx1", "vdm"}

// GenPlan generates arbitrary plans for property tests: valid and invalid
// sizes, every plan family, free and priced, with and without regional
// prices. Ids come from a small pool so that duplicates occur.
func GenPlan() *rapid.Generator[vultr.Plan] {
	return rapid.Custom(func(t *rapid.T) vultr.Plan {
		p := vultr.Plan{
			ID:             rapid.SampledFrom([]string{"", "p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"}).Draw(t, "id"),
			VCPUCount:      rapid.IntRange(0, 96).Draw(t, "vcpu"),
			RAM:            rapid.OneOf(rapid.SampledFrom([]int{0, 512, 1024, 2047, 2048, 4096, 8192, 16384, 65536, 262144}), rapid.IntRange(0, 524288)).Draw(t, "ram"),
			Disk:           rapid.IntRange(0, 4000).Draw(t, "disk"),
			Type:           rapid.SampledFrom(PlanTypes).Draw(t, "type"),
			Locations:      rapid.SliceOfDistinct(rapid.SampledFrom(Regions), rapid.ID[string]).Draw(t, "locations"),
			CPUVendor:      rapid.SampledFrom([]string{"AMD", "Intel", ""}).Draw(t, "vendor"),
			StorageType:    rapid.SampledFrom([]string{"local_storage", "local_storage", "local_storage", "block_storage"}).Draw(t, "storage"),
			HourlyCost:     genPrice().Draw(t, "hourly"),
			DeployOnDemand: rapid.IntRange(0, 9).Draw(t, "ondemand") > 0,
			LocationCost:   vultr.LocationCosts{},
			GPUBrand:       "none",
		}
		p.MonthlyCost = p.HourlyCost * 730
		for _, region := range rapid.SliceOfDistinct(rapid.SampledFrom(Regions), rapid.ID[string]).Draw(t, "override regions") {
			hourly := genPrice().Draw(t, "override hourly")
			p.LocationCost[region] = vultr.LocationCost{HourlyCost: hourly, MonthlyCost: hourly * 730}
		}
		if p.Type == "vcg" && rapid.Bool().Draw(t, "gpu") {
			p.GPUBrand = "NVIDIA"
			p.GPUType = "NVIDIA_L40S"
			p.GPUCount = rapid.IntRange(1, 8).Draw(t, "gpu count")
		}
		// These plans come with a brand and nothing else about the GPU.
		if p.Type == "vdm" {
			p.GPUBrand = rapid.SampledFrom([]string{"NVIDIA", "AMD"}).Draw(t, "gpu brand")
		}
		return p
	})
}

func genPrice() *rapid.Generator[float64] {
	return rapid.OneOf(rapid.Just(0.0), rapid.Float64Range(0.001, 20))
}
