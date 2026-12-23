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

// Package options reads the controller's cluster-level settings.
package options

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/sets"
)

// Environment variables the controller reads.
const (
	EnvAPIKey                  = "VULTR_API_KEY"
	EnvClusterID               = "VKE_CLUSTER_ID"
	EnvPoolQuota               = "VKE_NODE_POOL_QUOTA"
	EnvAllowedPlanTypes        = "VULTR_ALLOWED_PLAN_TYPES"
	EnvVMMemoryOverheadPercent = "VM_MEMORY_OVERHEAD_PERCENT"
)

// Options are the settings that apply to the whole cluster, as opposed to
// those of a VultrNodeClass.
type Options struct {
	// APIKey authenticates to the Vultr API.
	APIKey string
	// ClusterID is the VKE cluster Karpenter runs in and manages.
	ClusterID string
	// PoolQuota is the most node pools the cluster may hold; zero turns
	// the check off.
	PoolQuota int
	// AllowedPlanTypes are the plan families to offer; nil means the
	// defaults.
	AllowedPlanTypes sets.Set[string]
	// VMMemoryOverheadPercent is the share of a plan's memory, between 0
	// and 1, assumed lost to virtualisation; nil means the default.
	VMMemoryOverheadPercent *float64
}

// FromEnv reads the options through getenv, which has the signature of
// os.Getenv, and reports every problem it finds at once.
func FromEnv(getenv func(string) string) (Options, error) {
	var errs []error
	o := Options{
		APIKey:    strings.TrimSpace(getenv(EnvAPIKey)),
		ClusterID: strings.TrimSpace(getenv(EnvClusterID)),
	}
	if o.APIKey == "" {
		errs = append(errs, fmt.Errorf("%s is required", EnvAPIKey))
	}
	if o.ClusterID == "" {
		errs = append(errs, fmt.Errorf("%s is required", EnvClusterID))
	}
	if v := strings.TrimSpace(getenv(EnvPoolQuota)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			errs = append(errs, fmt.Errorf("%s must be a non-negative integer, got %q", EnvPoolQuota, v))
		}
		o.PoolQuota = n
	}
	if v := strings.TrimSpace(getenv(EnvAllowedPlanTypes)); v != "" {
		o.AllowedPlanTypes = sets.New[string]()
		for _, t := range strings.Split(v, ",") {
			if t = strings.TrimSpace(t); t != "" {
				o.AllowedPlanTypes.Insert(t)
			}
		}
		if o.AllowedPlanTypes.Len() == 0 {
			errs = append(errs, fmt.Errorf("%s names no plan types: %q", EnvAllowedPlanTypes, v))
		}
	}
	if v := strings.TrimSpace(getenv(EnvVMMemoryOverheadPercent)); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 || f >= 1 {
			errs = append(errs, fmt.Errorf("%s must be a number from 0 up to but not including 1, got %q", EnvVMMemoryOverheadPercent, v))
		}
		o.VMMemoryOverheadPercent = &f
	}
	if len(errs) > 0 {
		return Options{}, errors.Join(errs...)
	}
	return o, nil
}
