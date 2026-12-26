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
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const (
	requestsTotal = "karpenter_vultr_api_requests_total"
	retriesTotal  = "karpenter_vultr_api_retries_total"
	durations     = "karpenter_vultr_api_request_duration_seconds"
)

func requests(t metricstest.T, operation, status string) float64 {
	return metricstest.Value(t, requestsTotal, map[string]string{"operation": operation, "status": status})
}

func retries(t metricstest.T, operation string) float64 {
	return metricstest.Value(t, retriesTotal, map[string]string{"operation": operation})
}

func observed(t metricstest.T, operation string) float64 {
	return metricstest.Value(t, durations, map[string]string{"operation": operation})
}

func TestEveryAttemptIsCounted(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		default:
			fmt.Fprint(w, `{"available_plans":[]}`)
		}
	})
	op := metrics.OpListAvailablePlans
	before := map[string]float64{"429": requests(t, op, "429"), "502": requests(t, op, "502"), "200": requests(t, op, "200")}
	retriesBefore, observedBefore := retries(t, op), observed(t, op)

	if _, err := c.ListAvailablePlans(context.Background(), "ewr"); err != nil {
		t.Fatal(err)
	}

	for status, was := range before {
		if got := requests(t, op, status) - was; got != 1 {
			t.Errorf("status %s counted %v times, want 1", status, got)
		}
	}
	if got := retries(t, op) - retriesBefore; got != 2 {
		t.Errorf("%v retries counted, want 2", got)
	}
	if got := observed(t, op) - observedBefore; got != 3 {
		t.Errorf("%v durations observed, want 3", got)
	}
}

func TestEachOperationHasItsOwnLabel(t *testing.T) {
	c := newTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"node_pool":{"id":"p"}}`)
		default:
			fmt.Fprint(w, `{"plans":[],"available_plans":[],"vke_cluster":{"id":"c"},"node_pools":[],"node_pool":{"id":"p"}}`)
		}
	})
	ctx := context.Background()
	calls := map[string]struct {
		status string
		call   func() error
	}{
		metrics.OpListPlans:          {"200", func() error { _, err := c.ListPlans(ctx); return err }},
		metrics.OpListAvailablePlans: {"200", func() error { _, err := c.ListAvailablePlans(ctx, "ewr"); return err }},
		metrics.OpGetCluster:         {"200", func() error { _, err := c.GetCluster(ctx, "c"); return err }},
		metrics.OpListNodePools:      {"200", func() error { _, err := c.ListNodePools(ctx, "c"); return err }},
		metrics.OpGetNodePool:        {"200", func() error { _, err := c.GetNodePool(ctx, "c", "p"); return err }},
		metrics.OpCreateNodePool:     {"201", func() error { _, err := c.CreateNodePool(ctx, "c", vultr.NodePoolCreate{}); return err }},
		metrics.OpResizeNodePool:     {"200", func() error { _, err := c.ResizeNodePool(ctx, "c", "p", 2); return err }},
		metrics.OpDeleteNode:         {"204", func() error { return c.DeleteNode(ctx, "c", "p", "n") }},
		metrics.OpDeleteNodePool:     {"204", func() error { return c.DeleteNodePool(ctx, "c", "p") }},
	}
	if len(calls) != len(metrics.Operations) {
		t.Fatalf("%d operations tested, %d defined", len(calls), len(metrics.Operations))
	}
	for op, tc := range calls {
		before := requests(t, op, tc.status)
		if err := tc.call(); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if got := requests(t, op, tc.status) - before; got != 1 {
			t.Errorf("%s counted %v requests with status %s, want 1", op, got, tc.status)
		}
	}
}

func TestNoUsableResponseIsAnError(t *testing.T) {
	op := metrics.OpGetCluster

	// A body that does not decode.
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `not json`) })
	before := requests(t, op, metrics.StatusError)
	if _, err := c.GetCluster(context.Background(), "c"); err == nil {
		t.Fatal("expected an error")
	}
	if got := requests(t, op, metrics.StatusError) - before; got != 1 {
		t.Errorf("an undecodable body counted %v errors, want 1", got)
	}

	// No server at all: four attempts, three of them retries.
	c = vultr.NewClient("", vultr.WithBaseURL("http://127.0.0.1:1"), vultr.WithBackoff(func(int) time.Duration { return 0 }), vultr.WithRateLimit(10000, 10000))
	before, retriesBefore := requests(t, op, metrics.StatusError), retries(t, op)
	if _, err := c.GetCluster(context.Background(), "c"); err == nil {
		t.Fatal("expected an error")
	}
	if got := requests(t, op, metrics.StatusError) - before; got != 4 {
		t.Errorf("a refused connection counted %v errors, want 4", got)
	}
	if got := retries(t, op) - retriesBefore; got != 3 {
		t.Errorf("%v retries counted, want 3", got)
	}
}

var (
	statusLabel    = regexp.MustCompile(`^([1-5][0-9][0-9]|error|other)$`)
	serverStatuses = []int{200, 201, 204, 299, 300, 301, 400, 401, 403, 404, 409, 422, 429, 500, 502, 503, 504, 599}
)

// Property: whatever statuses and bodies the API answers with, every request
// the server sees is counted once, each retry is counted, and no label takes
// a value outside its fixed set.
func TestMetricsStayBoundedWhateverTheAPIReturns(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		answers := rapid.SliceOfN(rapid.SampledFrom(serverStatuses), 1, 8).Draw(rt, "answers")
		body := rapid.SampledFrom([]string{`{}`, `{"vke_cluster":{"id":"c"}}`, `garbage`, ``}).Draw(rt, "body")
		var seen atomic.Int32
		c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
			n := int(seen.Add(1))
			w.WriteHeader(answers[min(n, len(answers))-1])
			fmt.Fprint(w, body)
		})
		op := metrics.OpGetCluster
		// LabelValues repeats a status once per operation that has it.
		distinctTotal := func() float64 {
			statuses := metricstest.LabelValues(t, requestsTotal, "status")
			slices.Sort(statuses)
			var sum float64
			for _, status := range slices.Compact(statuses) {
				sum += requests(t, op, status)
			}
			return sum
		}
		before, retriesBefore, observedBefore := distinctTotal(), retries(t, op), observed(t, op)

		_, _ = c.GetCluster(context.Background(), "c")

		calls := float64(seen.Load())
		if got := distinctTotal() - before; got != calls {
			rt.Fatalf("counted %v requests, the server saw %v", got, calls)
		}
		if got := retries(t, op) - retriesBefore; got != calls-1 {
			rt.Fatalf("counted %v retries for %v requests", got, calls)
		}
		if got := observed(t, op) - observedBefore; got != calls {
			rt.Fatalf("observed %v durations for %v requests", got, calls)
		}
		for _, v := range metricstest.LabelValues(t, requestsTotal, "status") {
			if !statusLabel.MatchString(v) {
				rt.Fatalf("status label %q is outside the fixed set", v)
			}
		}
		for _, name := range []string{requestsTotal, retriesTotal, durations} {
			for _, v := range metricstest.LabelValues(t, name, "operation") {
				if !slices.Contains(metrics.Operations, v) {
					rt.Fatalf("%s has operation label %q, which is outside the fixed set", name, v)
				}
			}
		}
	})
}
