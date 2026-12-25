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

package vultr

import (
	"regexp"
	"strconv"
	"strings"
)

// vramPerGPU is the memory in GB of one GPU of each model that Vultr's plan
// ids name (the plan list of 2026-12-25).
var vramPerGPU = map[string]int{
	"a16": 16, "a40": 48, "a100": 80, "l40s": 48, "h100": 80, "b200": 192, "mi325x": 256, "mi355x": 288,
}

// gpuPlanID matches a GPU plan's id: the model, then the size of the
// instance, then the GPU memory of all its GPUs together, as in
// vcg-a16-12c-120g-32vram.
var gpuPlanID = regexp.MustCompile(`^vcg-([a-z0-9]+)-.*-([0-9]{1,6})vram(?:-|$)`)

// HasGPU reports whether the plan comes with a GPU. A plan without one has
// the brand "none".
func (p Plan) HasGPU() bool {
	brand := strings.TrimSpace(p.GPUBrand)
	return p.GPUCount > 0 || p.GPUType != "" || p.Type == "vcg" || (brand != "" && !strings.EqualFold(brand, "none"))
}

// GPUs returns how many GPUs the plan has, or 0 if that is not known.
//
// The API gives gpu_count for the L40S plans only. For the others (A16, A40,
// A100 and more, all in the family "vdm") it gives the brand and nothing
// else (seen 2026-12-25), so the number is worked out from the plan's id:
// its GPU memory divided by that of one GPU of the model. An id that does
// not divide evenly, or names an unknown model, gives 0 and not a guess.
func (p Plan) GPUs() int {
	if p.GPUCount > 0 {
		return p.GPUCount
	}
	if !p.HasGPU() {
		return 0
	}
	m := gpuPlanID.FindStringSubmatch(p.ID)
	if m == nil {
		return 0
	}
	one, known := vramPerGPU[m[1]]
	total, err := strconv.Atoi(m[2])
	if !known || err != nil || total%one != 0 {
		return 0
	}
	return total / one
}
