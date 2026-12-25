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
package metrics_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
)

var statusLabel = regexp.MustCompile(`^([1-5][0-9][0-9]|error|other)$`)

func TestStatusLabelExamples(t *testing.T) {
	for code, want := range map[int]string{
		0: "error", -1: "error", 99: "other", 100: "100", 200: "200", 403: "403", 429: "429", 599: "599", 600: "other", 1 << 30: "other",
	} {
		if got := metrics.StatusLabel(code); got != want {
			t.Errorf("StatusLabel(%d) = %q, want %q", code, got, want)
		}
	}
}

// Property: whatever number arrives as a status code, the label is one of a
// fixed set of at most 502 values.
func TestStatusLabelIsBounded(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		code := rapid.Int().Draw(t, "code")
		if got := metrics.StatusLabel(code); !statusLabel.MatchString(got) {
			t.Fatalf("StatusLabel(%d) = %q, which is outside the fixed set", code, got)
		}
	})
}

// Property: whatever status a pool reports, its label is one of three.
func TestPoolStatusIsBounded(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		status := rapid.OneOf(rapid.String(), rapid.SampledFrom([]string{"active", "pending", "deleting", ""})).Draw(t, "status")
		got := metrics.PoolStatus(status)
		if !slices.Contains(metrics.PoolStatuses, got) {
			t.Fatalf("PoolStatus(%q) = %q, which is outside the fixed set", status, got)
		}
		if (status == "active" || status == "pending") && got != status {
			t.Fatalf("PoolStatus(%q) = %q, want it unchanged", status, got)
		}
	})
}

// Property: for any set of pools, the gauges by status add up to the number
// of pools and have no series beyond the fixed statuses, and the oldest
// pending age is the greatest age among the pools that are not active.
func TestSetNodePools(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		pools := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) metrics.PoolAge {
			return metrics.PoolAge{
				Status: rapid.OneOf(rapid.SampledFrom([]string{"active", "pending", "deleting"}), rapid.String()).Draw(t, "status"),
				Age:    time.Duration(rapid.IntRange(0, 100000).Draw(t, "seconds")) * time.Second,
			}
		}), 0, 20).Draw(t, "pools")

		metrics.SetNodePools(pools)

		var sum float64
		for _, status := range metrics.PoolStatuses {
			sum += metricstest.Value(t, "karpenter_vultr_node_pools", map[string]string{"status": status})
		}
		if int(sum) != len(pools) {
			t.Fatalf("the gauges add up to %v for %d pools", sum, len(pools))
		}
		for _, v := range metricstest.LabelValues(t, "karpenter_vultr_node_pools", "status") {
			if !slices.Contains(metrics.PoolStatuses, v) {
				t.Fatalf("a series exists for status %q", v)
			}
		}
		var want time.Duration
		for _, pool := range pools {
			if pool.Status != "active" && pool.Age > want {
				want = pool.Age
			}
		}
		if got := metricstest.Value(t, "karpenter_vultr_node_pool_oldest_pending_seconds", nil); got != want.Seconds() {
			t.Fatalf("oldest pending = %v s, want %v s", got, want.Seconds())
		}
	})
}

// Every metric the provider registers carries its prefix and a help text, and
// the Monitoring page names those metrics and no others.
func TestNamesAndHelp(t *testing.T) {
	metrics.ObserveAPIRequest(metrics.OpGetCluster, 200, time.Millisecond)
	metrics.APIRetries.WithLabelValues(metrics.OpGetCluster).Add(0)
	metrics.CatalogueRefresh.WithLabelValues(metrics.KindPlans).Add(0)
	metrics.SetNodePools(nil)
	families, err := crmetrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("../../docs/monitoring.md")
	if err != nil {
		t.Fatal(err)
	}
	// A full name: one that ends in an underscore is a prefix in the text.
	named := map[string]bool{}
	for _, name := range regexp.MustCompile(`karpenter_vultr_[a-z_]*[a-z]`).FindAllString(string(page), -1) {
		named[name] = true
	}
	found := 0
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "karpenter_vultr_") {
			continue
		}
		found++
		if family.GetHelp() == "" {
			t.Errorf("%s has no help text", family.GetName())
		}
		if !named[family.GetName()] {
			t.Errorf("%s is not on the Monitoring page", family.GetName())
		}
		delete(named, family.GetName())
	}
	if found != 11 {
		t.Errorf("found %d karpenter_vultr_ metrics, want 11: update this test and the Monitoring page together", found)
	}
	// The page's tables and its example alerts, which promtool cannot check
	// against the metrics that exist.
	for name := range named {
		t.Errorf("the Monitoring page names %s, which does not exist", name)
	}
}
