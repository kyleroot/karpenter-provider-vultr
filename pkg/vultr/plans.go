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

// Package vultr is the provider's narrow view of the Vultr API.
package vultr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Plan is a Vultr compute plan as returned by GET /v2/plans. It carries the
// pricing fields that govultr's Plan struct omits.
type Plan struct {
	ID string `json:"id"`
	// VCPUCount is the number of virtual CPUs.
	VCPUCount int `json:"vcpu_count"`
	// RAM is the memory in MiB.
	RAM int `json:"ram"`
	// Disk is the size of the local disk in GB. Plans that boot from block
	// storage report 1.
	Disk int `json:"disk"`
	// Type is the plan family, for example "vc2", "vhf", "vhp" or "voc".
	Type string `json:"type"`
	// Locations are the ids of the regions that offer the plan.
	Locations   []string `json:"locations"`
	CPUVendor   string   `json:"cpu_vendor"`
	StorageType string   `json:"storage_type"`
	// HourlyCost is the default on-demand price per hour, in US dollars.
	HourlyCost  float64 `json:"hourly_cost"`
	MonthlyCost float64 `json:"monthly_cost"`
	// DeployOnDemand reports whether the plan can be launched on demand.
	DeployOnDemand bool `json:"deploy_ondemand"`
	// LocationCost holds per-region prices that override the default ones.
	LocationCost LocationCosts `json:"location_cost"`
	GPUBrand     string        `json:"gpu_brand"`
	GPUType      string        `json:"gpu_type,omitempty"`
	GPUCount     int           `json:"gpu_count,omitempty"`
}

// LocationCost is a plan's price in one region.
type LocationCost struct {
	HourlyCost  float64 `json:"hourly_cost"`
	MonthlyCost float64 `json:"monthly_cost"`
}

// LocationCosts maps a region id to the plan's price there.
type LocationCosts map[string]LocationCost

// UnmarshalJSON accepts an object, null, or an empty array. The API returns
// {} when a plan has no overrides; an empty array is tolerated because APIs
// that build JSON from associative arrays often emit [] for an empty one.
func (l *LocationCosts) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if bytes.Equal(trimmed, []byte("null")) {
		*l = nil
		return nil
	}
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var arr []json.RawMessage
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return err
		}
		if len(arr) != 0 {
			return fmt.Errorf("location_cost: expected an object, got a non-empty array")
		}
		*l = LocationCosts{}
		return nil
	}
	m := map[string]LocationCost{}
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return err
	}
	*l = m
	return nil
}

// HourlyCostIn returns the plan's hourly price in the given region: the
// region's override when it has a positive one, otherwise the default price.
func (p Plan) HourlyCostIn(region string) float64 {
	if lc, ok := p.LocationCost[region]; ok && lc.HourlyCost > 0 {
		return lc.HourlyCost
	}
	return p.HourlyCost
}

// OfferedIn reports whether the plan lists the region among its locations.
func (p Plan) OfferedIn(region string) bool {
	for _, l := range p.Locations {
		if l == region {
			return true
		}
	}
	return false
}

type plansPage struct {
	Plans []Plan `json:"plans"`
	Meta  struct {
		Links struct {
			Next string `json:"next"`
		} `json:"links"`
	} `json:"meta"`
}

// DecodePlansPage decodes one page of a GET /v2/plans response and returns
// its plans and the cursor of the next page, which is empty on the last page.
func DecodePlansPage(r io.Reader) (plans []Plan, next string, err error) {
	var page plansPage
	if err := json.NewDecoder(r).Decode(&page); err != nil {
		return nil, "", fmt.Errorf("decoding plans: %w", err)
	}
	return page.Plans, page.Meta.Links.Next, nil
}
