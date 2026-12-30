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
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

func newTestClient(t *testing.T, apiKey string, handler http.HandlerFunc) *vultr.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return vultr.NewClient(apiKey,
		vultr.WithBaseURL(srv.URL),
		vultr.WithBackoff(func(int) time.Duration { return 0 }),
		vultr.WithRateLimit(10000, 10000),
	)
}

func TestListPlansFollowsPages(t *testing.T) {
	c := newTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/plans" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("no Authorization header expected without an API key")
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			fmt.Fprint(w, `{"plans":[{"id":"a"},{"id":"b"}],"meta":{"links":{"next":"page2"}}}`)
		case "page2":
			fmt.Fprint(w, `{"plans":[{"id":"c"}],"meta":{"links":{"next":""}}}`)
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("cursor"))
		}
	})
	plans, err := c.ListPlans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 3 || plans[0].ID != "a" || plans[2].ID != "c" {
		t.Errorf("got %+v, want plans a, b, c", plans)
	}
}

func TestListPlansStopsOnEndlessPaging(t *testing.T) {
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"plans":[{"id":"a"}],"meta":{"links":{"next":"again"}}}`)
	})
	if _, err := c.ListPlans(context.Background()); err == nil {
		t.Fatal("expected an error when paging never ends")
	}
}

func TestRetriesServerErrorsAndRateLimits(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("Authorization = %q", got)
		}
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		default:
			fmt.Fprint(w, `{"available_plans":["vc2-1c-2gb"],"available_vpc_only_plans":[]}`)
		}
	})
	ids, err := c.ListAvailablePlans(context.Background(), "ewr")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "vc2-1c-2gb" {
		t.Errorf("got %v", ids)
	}
	if calls.Load() != 3 {
		t.Errorf("made %d calls, want 3", calls.Load())
	}
}

func TestRateLimitHonoursRetryAfter(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "secret", func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{"available_plans":["vc2-1c-2gb"],"available_vpc_only_plans":[]}`)
	})
	start := time.Now()
	if _, err := c.ListAvailablePlans(context.Background(), "ewr"); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Errorf("elapsed = %v, want at least ~1s from Retry-After", elapsed)
	}
	if calls.Load() != 2 {
		t.Errorf("made %d calls, want 2", calls.Load())
	}
}

func TestRateLimitIgnoresInvalidRetryAfter(t *testing.T) {
	for _, header := range []string{"", "0", "-5", "not-a-number", "Wed, 21 Oct 2015 07:28:00 GMT"} {
		t.Run("header="+header, func(t *testing.T) {
			var calls atomic.Int32
			c := newTestClient(t, "secret", func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					if header != "" {
						w.Header().Set("Retry-After", header)
					}
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				fmt.Fprint(w, `{"available_plans":["vc2-1c-2gb"],"available_vpc_only_plans":[]}`)
			})
			start := time.Now()
			if _, err := c.ListAvailablePlans(context.Background(), "ewr"); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
				t.Errorf("elapsed = %v, invalid Retry-After %q should fall back to zero backoff", elapsed, header)
			}
			if calls.Load() != 2 {
				t.Errorf("made %d calls, want 2", calls.Load())
			}
		})
	}
}

func TestGivesUpAfterRepeatedServerErrors(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	_, err := c.ListPlans(context.Background())
	var apiErr *vultr.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("err = %v, want a 500 APIError", err)
	}
	if calls.Load() != 4 {
		t.Errorf("made %d calls, want 4", calls.Load())
	}
}

func TestDoesNotRetryClientErrors(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.EscapedPath() != "/regions/no%2Fsuch/availability" {
			t.Errorf("region was not escaped: %s", r.URL.EscapedPath())
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":"Invalid region"}`)
	})
	_, err := c.ListAvailablePlans(context.Background(), "no/such")
	var apiErr *vultr.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || apiErr.Body == "" {
		t.Fatalf("err = %v, want a 404 APIError with its body", err)
	}
	if calls.Load() != 1 {
		t.Errorf("made %d calls, want 1", calls.Load())
	}
}

func TestHonoursCancelledContext(t *testing.T) {
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.ListPlans(ctx); err == nil {
		t.Fatal("expected an error from a cancelled context")
	}
}

// The body is what the live API returned for an out-of-stock plan.
func TestCreateNodePoolReportsAnUnavailablePlan(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"error":"Invalid NodePool plan","status":422}`)
	})
	_, err := c.CreateNodePool(context.Background(), "cluster", vultr.NodePoolCreate{Plan: "vc2-16c-64gb", NodeQuantity: 1})
	if !vultr.IsPlanUnavailable(err) {
		t.Fatalf("err = %v, want it to report an unavailable plan", err)
	}
	if calls.Load() != 1 {
		t.Errorf("made %d calls, want 1", calls.Load())
	}
}

// Property: only a 422 that names the plan counts as an unavailable plan, only
// the 422 about duplicate labels as a name that is taken, and only the 403 about an inactive pool counts as a pool that is not active.
func TestOnlyInvalidPlanResponsesAreUnavailablePlans(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		status := rapid.SampledFrom([]int{400, 401, 403, 404, 422, 429, 500, 503}).Draw(t, "status")
		body := rapid.SampledFrom([]string{
			`{"error":"Invalid NodePool plan","status":422}`,
			`{"error":"Invalid NodePool label","status":422}`,
			`{"error":"Cannot add NodePool: cannot have duplicate node pool labels","status":422}`,
			`{"error":"VKE request error: Cannot close Node Pool until it is active.","status":403}`,
			`{"error":"VKE request error: Cannot close Node Pool until all nodes are active.","status":403}`,
			`{"error":"Nodepool not found.","status":404}`,
			``,
		}).Draw(t, "body")
		err := fmt.Errorf("creating: %w", &vultr.APIError{StatusCode: status, Body: body})
		want := status == 422 && body == `{"error":"Invalid NodePool plan","status":422}`
		if got := vultr.IsPlanUnavailable(err); got != want {
			t.Fatalf("IsPlanUnavailable(%d, %q) = %v, want %v", status, body, got, want)
		}
		wantTaken := status == 422 && strings.Contains(body, "cannot have duplicate node pool labels")
		if got := vultr.IsNameTaken(err); got != wantTaken {
			t.Fatalf("IsNameTaken(%d, %q) = %v, want %v", status, body, got, wantTaken)
		}
		wantPending := status == 403 && strings.Contains(body, "Cannot close Node Pool until ")
		if got := vultr.IsNotActive(err); got != wantPending {
			t.Fatalf("IsNotActive(%d, %q) = %v, want %v", status, body, got, wantPending)
		}
	})
}

func TestListPlansStopsImmediatelyOnRepeatedCursor(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"plans":[{"id":"a"}],"meta":{"links":{"next":"again"}}}`)
	})
	err := func() error {
		_, err := c.ListPlans(context.Background())
		return err
	}()
	if err == nil || !strings.Contains(err.Error(), "repeated cursor") {
		t.Fatalf("err = %v, want repeated cursor error", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("made %d calls, want 2", calls.Load())
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	var targetHit atomic.Bool
	c := newTestClient(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			targetHit.Store(true)
			w.WriteHeader(http.StatusOK)
			return
		}
		// A same-host redirect is the case where Go would otherwise keep
		// the Authorization header.
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	_, err := c.ListAvailablePlans(context.Background(), "ewr")
	var apiErr *vultr.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusFound {
		t.Fatalf("err = %v, want a 302 APIError", err)
	}
	if targetHit.Load() {
		t.Fatal("client followed redirect and could have leaked Authorization header")
	}
}

func TestClientRejectsOversizedResponseBody(t *testing.T) {
	const oversized = (16 << 20) + 1
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"available_plans":["` + strings.Repeat("a", oversized) + `"]}`))
	})
	_, err := c.ListAvailablePlans(context.Background(), "ewr")
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("err = %v, want oversized response error", err)
	}
}
