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
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"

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
	if o.APIKey != "key" || o.ClusterID != "abc" || o.PoolQuota != 40 || o.VMMemoryOverheadPercent == nil || *o.VMMemoryOverheadPercent != 0.05 {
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
	if o.APIURL != "" || o.PoolQuota != 0 || o.AllowedPlanTypes != nil || o.VMMemoryOverheadPercent != nil {
		t.Errorf("unset options should be zero/nil: %+v", o)
	}
}

func TestFromEnvZeroOverheadIsPreserved(t *testing.T) {
	o, err := options.FromEnv(env(map[string]string{
		options.EnvAPIKey:                  "k",
		options.EnvClusterID:               "c",
		options.EnvVMMemoryOverheadPercent: "0",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if o.VMMemoryOverheadPercent == nil || *o.VMMemoryOverheadPercent != 0 {
		t.Errorf("VMMemoryOverheadPercent = %v, want pointer to 0", o.VMMemoryOverheadPercent)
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

func apiURL(v string) (string, error) {
	o, err := options.FromEnv(env(map[string]string{options.EnvAPIKey: "k", options.EnvClusterID: "c", options.EnvAPIURL: v}))
	return o.APIURL, err
}

func TestAPIURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://fake.example:8443/v2": "https://fake.example:8443/v2",
		" https://fake.example/v2/ ":   "https://fake.example/v2",
		"HTTPS://fake.example":         "https://fake.example",
		"https://[::1]:8443/v2":        "https://[::1]:8443/v2",
		"":                             "",
	} {
		if got, err := apiURL(in); err != nil || got != want {
			t.Errorf("%q gave %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"http://fake.example/v2", "http://localhost:8080", "http://127.0.0.1", // clear text, also when near
		"fake.example/v2", "//fake.example/v2", "ftp://fake.example", "file:///etc/passwd",
		"https://", "https:///v2", "https://:8443/v2", "https:fake.example",
		"https://fake.example/v2?a=b", "https://fake.example/v2?", "https://fake.example/v2#a",
		"https://fake.example:port/", "https://fake example/",
	} {
		if got, err := apiURL(in); err == nil {
			t.Errorf("%q was accepted as %q", in, got)
		}
	}
}

func TestAPIURLErrorDoesNotRepeatAPassword(t *testing.T) {
	for _, in := range []string{"https://user:hunter2@fake.example", "http://user:hunter2@fake.example", "https://user:hunter2@fake example"} {
		if _, err := apiURL(in); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: %v", in, err)
		}
	}
}

// An https address comes back as it was, less trailing slashes; the same
// address under any other scheme is refused.
func TestPropertyAPIURL(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rest := rapid.StringMatching(`[a-z][a-z0-9]{0,8}(\.[a-z]{2,5})?(:[1-9][0-9]{0,3})?(/[a-z0-9]{1,5}){0,3}`).Draw(t, "rest")
		slashes := rapid.StringMatching(`/{0,3}`).Draw(t, "slashes")
		if got, err := apiURL("https://" + rest + slashes); err != nil || got != "https://"+rest {
			t.Fatalf("%q gave %q, %v", rest+slashes, got, err)
		}
		scheme := rapid.StringMatching(`[a-z]{1,6}`).Filter(func(s string) bool { return s != "https" }).Draw(t, "scheme")
		if got, err := apiURL(scheme + "://" + rest); err == nil {
			t.Fatalf("scheme %q was accepted: %q", scheme, got)
		}
	})
}

func FuzzFromEnv(f *testing.F) {
	f.Add("key", "cluster", "40", "vc2,vhp", "0.05", "https://fake.example:8443/v2/")
	f.Add(" key ", " c ", "0", "", "0", "")
	f.Add("", "", "-1", " , ", "1.5", "http://user:pass@fake.example?a#b")
	f.Fuzz(func(t *testing.T, apiKey, clusterID, quota, planTypes, overhead, apiURL string) {
		o, err := options.FromEnv(env(map[string]string{
			options.EnvAPIKey:                  apiKey,
			options.EnvClusterID:               clusterID,
			options.EnvPoolQuota:               quota,
			options.EnvAllowedPlanTypes:        planTypes,
			options.EnvVMMemoryOverheadPercent: overhead,
			options.EnvAPIURL:                  apiURL,
		}))
		if err != nil {
			return
		}
		if o.APIKey == "" || o.ClusterID == "" {
			t.Fatalf("accepted empty required field: %+v", o)
		}
		if o.APIKey != strings.TrimSpace(o.APIKey) || o.ClusterID != strings.TrimSpace(o.ClusterID) {
			t.Fatalf("required fields not trimmed: %+v", o)
		}
		if o.APIURL != "" {
			u, err := url.Parse(o.APIURL)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(o.APIURL, "/") {
				t.Fatalf("unsafe APIURL accepted: %q", o.APIURL)
			}
		}
		if o.PoolQuota < 0 {
			t.Fatalf("negative PoolQuota accepted: %d", o.PoolQuota)
		}
		if o.AllowedPlanTypes != nil && o.AllowedPlanTypes.Len() == 0 {
			t.Fatalf("empty non-nil AllowedPlanTypes accepted")
		}
		if o.VMMemoryOverheadPercent != nil && (*o.VMMemoryOverheadPercent < 0 || *o.VMMemoryOverheadPercent >= 1) {
			t.Fatalf("out-of-range VMMemoryOverheadPercent accepted: %v", *o.VMMemoryOverheadPercent)
		}
	})
}
