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

package catalogue_test

import (
	"context"
	"errors"
	"testing"
	"time"

	clocktesting "k8s.io/utils/clock/testing"
	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/catalogue"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
)

type refresher struct {
	plansCalls, availabilityCalls int
	plansErr, availabilityErr     error
}

func (r *refresher) RefreshPlans(context.Context) error {
	r.plansCalls++
	return r.plansErr
}

func (r *refresher) RefreshAvailability(context.Context) error {
	r.availabilityCalls++
	return r.availabilityErr
}

// Property: over any sequence of runs, waits and failures, every run
// refreshes stock, and plans are refreshed on a run exactly when they have
// never loaded or the last successful load is at least an hour old. A run
// reports an error exactly when one of its refreshes failed.
func TestRefreshSchedule(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := &refresher{}
		fakeClock := clocktesting.NewFakeClock(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC))
		c := catalogue.NewController(r, fakeClock)
		boom := errors.New("boom")

		var lastGood time.Time
		everGood := false
		steps := rapid.IntRange(1, 40).Draw(t, "steps")
		for range steps {
			fakeClock.Step(time.Duration(rapid.IntRange(0, 90).Draw(t, "minutes")) * time.Minute)
			r.plansErr, r.availabilityErr = nil, nil
			if rapid.IntRange(0, 3).Draw(t, "plans fail") == 0 {
				r.plansErr = boom
			}
			if rapid.IntRange(0, 3).Draw(t, "availability fails") == 0 {
				r.availabilityErr = boom
			}
			plansBefore, availabilityBefore := r.plansCalls, r.availabilityCalls
			wantPlans := !everGood || fakeClock.Since(lastGood) >= catalogue.PlansInterval

			result, err := c.Reconcile(context.Background())

			if got := r.plansCalls - plansBefore; got != map[bool]int{true: 1, false: 0}[wantPlans] {
				t.Fatalf("plans refreshed %d times, want refresh = %v", got, wantPlans)
			}
			if got := r.availabilityCalls - availabilityBefore; got != 1 {
				t.Fatalf("stock refreshed %d times in one run, want 1", got)
			}
			wantErr := (wantPlans && r.plansErr != nil) || r.availabilityErr != nil
			if (err != nil) != wantErr {
				t.Fatalf("err = %v, want an error = %v", err, wantErr)
			}
			if err == nil && result.RequeueAfter != catalogue.AvailabilityInterval {
				t.Fatalf("requeue after %v, want %v", result.RequeueAfter, catalogue.AvailabilityInterval)
			}
			if wantPlans && r.plansErr == nil {
				lastGood, everGood = fakeClock.Now(), true
			}
		}
	})
}

// The refresh timestamps move to the clock's time on a successful refresh
// and stay where they were on a failed one.
func TestRefreshTimestamps(t *testing.T) {
	const name = "karpenter_vultr_catalogue_last_refresh_timestamp_seconds"
	at := func(kind string) float64 { return metricstest.Value(t, name, map[string]string{"kind": kind}) }
	r := &refresher{}
	fakeClock := clocktesting.NewFakeClock(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
	c := catalogue.NewController(r, fakeClock)

	if _, err := c.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := float64(fakeClock.Now().Unix())
	if at("plans") != first || at("availability") != first {
		t.Fatalf("after a good run: plans %v, availability %v, want both %v", at("plans"), at("availability"), first)
	}

	fakeClock.Step(2 * time.Hour)
	r.plansErr = errors.New("boom")
	if _, err := c.Reconcile(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if at("plans") != first {
		t.Errorf("a failed plans refresh moved its timestamp to %v", at("plans"))
	}
	if want := float64(fakeClock.Now().Unix()); at("availability") != want {
		t.Errorf("availability timestamp = %v, want %v", at("availability"), want)
	}

	r.plansErr, r.availabilityErr = nil, errors.New("boom")
	fakeClock.Step(time.Minute)
	if _, err := c.Reconcile(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if want := float64(fakeClock.Now().Unix()); at("plans") != want {
		t.Errorf("plans timestamp = %v, want %v", at("plans"), want)
	}
	if want := float64(fakeClock.Now().Add(-time.Minute).Unix()); at("availability") != want {
		t.Errorf("a failed availability refresh moved its timestamp to %v, want %v", at("availability"), want)
	}
}
