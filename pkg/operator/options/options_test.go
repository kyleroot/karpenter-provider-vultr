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

package options_test

import (
	"strings"
	"testing"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/operator/options"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestFromEnv(t *testing.T) {
	o, err := options.FromEnv(env(map[string]string{
		options.EnvAPIKey:                  " key ",
		options.EnvClusterID:               "abc",
		options.EnvPoolQuota:               "40",
		options.EnvAllowedPlanTypes:        "vc2, vhp,,vcg",
		options.EnvVMMemoryOverheadPercent: "0.05",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if o.APIKey != "key" || o.ClusterID != "abc" || o.PoolQuota != 40 || o.VMMemoryOverheadPercent != 0.05 {
		t.Errorf("options = %+v", o)
	}
	if !o.AllowedPlanTypes.HasAll("vc2", "vhp", "vcg") || o.AllowedPlanTypes.Len() != 3 {
		t.Errorf("plan types = %v", o.AllowedPlanTypes)
	}
}

func TestFromEnvDefaults(t *testing.T) {
	o, err := options.FromEnv(env(map[string]string{options.EnvAPIKey: "k", options.EnvClusterID: "c"}))
	if err != nil {
		t.Fatal(err)
	}
	if o.PoolQuota != 0 || o.AllowedPlanTypes != nil || o.VMMemoryOverheadPercent != 0 {
		t.Errorf("unset options should be zero: %+v", o)
	}
}

func TestFromEnvReportsEveryProblem(t *testing.T) {
	_, err := options.FromEnv(env(map[string]string{
		options.EnvPoolQuota:               "-1",
		options.EnvAllowedPlanTypes:        " , ",
		options.EnvVMMemoryOverheadPercent: "1.5",
	}))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, name := range []string{options.EnvAPIKey, options.EnvClusterID, options.EnvPoolQuota, options.EnvAllowedPlanTypes, options.EnvVMMemoryOverheadPercent} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}
