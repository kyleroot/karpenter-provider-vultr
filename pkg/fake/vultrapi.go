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

// Package fake provides an in-memory Vultr API for tests.
package fake

import (
	"context"
	"slices"
	"sync"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// API is an in-memory vultr.API. Set its fields through the methods; it is
// safe for concurrent use.
type API struct {
	mu           sync.Mutex
	plans        []vultr.Plan
	available    map[string][]string
	plansErr     error
	availableErr error
	planCalls    int
	availCalls   int
}

var _ vultr.API = (*API)(nil)

func NewAPI() *API {
	return &API{available: map[string][]string{}}
}

// SetPlans replaces the plan catalogue.
func (a *API) SetPlans(plans []vultr.Plan) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plans = slices.Clone(plans)
}

// SetAvailable replaces the ids of the plans deployable in a region.
func (a *API) SetAvailable(region string, planIDs []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.available[region] = slices.Clone(planIDs)
}

// FailPlans makes ListPlans return err until it is called again with nil.
func (a *API) FailPlans(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plansErr = err
}

// FailAvailability makes ListAvailablePlans return err until it is called
// again with nil.
func (a *API) FailAvailability(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.availableErr = err
}

// Calls returns how many times each method has been called.
func (a *API) Calls() (plans, availability int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.planCalls, a.availCalls
}

func (a *API) ListPlans(_ context.Context) ([]vultr.Plan, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.planCalls++
	if a.plansErr != nil {
		return nil, a.plansErr
	}
	return slices.Clone(a.plans), nil
}

func (a *API) ListAvailablePlans(_ context.Context, region string) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.availCalls++
	if a.availableErr != nil {
		return nil, a.availableErr
	}
	return slices.Clone(a.available[region]), nil
}
