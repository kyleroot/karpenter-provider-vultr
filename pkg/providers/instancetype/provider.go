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

package instancetype

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// ErrNotLoaded is returned by List until the plan catalogue has been fetched
// successfully at least once.
var ErrNotLoaded = errors.New("instance type catalogue has not been loaded yet")

// Provider holds the plan catalogue and serves it as instance types. A failed
// refresh keeps the last good copy, so a Vultr API outage does not empty the
// catalogue.
type Provider struct {
	api  vultr.API
	opts Options

	mu sync.RWMutex
	// plans are the eligible plans, unique by id and sorted by id.
	plans       []vultr.Plan
	plansLoaded bool
	// inStock holds the ids deployable in the region; nil until the first
	// successful availability refresh.
	inStock sets.Set[string]
	// generation changes whenever plans or inStock change.
	generation uint64
	cache      map[string]cachedTypes
}

type cachedTypes struct {
	generation uint64
	types      []*cloudprovider.InstanceType
}

func NewProvider(api vultr.API, opts Options) *Provider {
	return &Provider{api: api, opts: opts.WithDefaults(), cache: map[string]cachedTypes{}}
}

// RefreshPlans fetches the plan catalogue. On failure the previous catalogue
// stays in place.
func (p *Provider) RefreshPlans(ctx context.Context) error {
	all, err := p.api.ListPlans(ctx)
	if err != nil {
		return fmt.Errorf("refreshing plans: %w", err)
	}
	seen := sets.New[string]()
	eligible := make([]vultr.Plan, 0, len(all))
	for _, plan := range all {
		if !Eligible(plan, p.opts) || seen.Has(plan.ID) {
			continue
		}
		seen.Insert(plan.ID)
		eligible = append(eligible, plan)
	}
	slices.SortFunc(eligible, func(a, b vultr.Plan) int { return strings.Compare(a.ID, b.ID) })

	p.mu.Lock()
	defer p.mu.Unlock()
	p.plans = eligible
	p.plansLoaded = true
	p.generation++
	p.setPlanMetrics()
	return nil
}

// RefreshAvailability fetches which plans are deployable in the region. On
// failure the previous answer stays in place.
func (p *Provider) RefreshAvailability(ctx context.Context) error {
	ids, err := p.api.ListAvailablePlans(ctx, p.opts.Region)
	if err != nil {
		return fmt.Errorf("refreshing availability in %s: %w", p.opts.Region, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inStock = sets.New(ids...)
	p.generation++
	p.setPlanMetrics()
	return nil
}

// List returns one instance type per eligible plan, sorted by name. Plans
// that cannot be launched in the region right now are still returned, with
// their offering marked unavailable, as Karpenter expects. The returned
// instance types are shared and must not be modified.
func (p *Provider) List(kubelet *v1alpha1.KubeletConfiguration) ([]*cloudprovider.InstanceType, error) {
	key, err := kubeletKey(kubelet)
	if err != nil {
		return nil, err
	}
	p.mu.RLock()
	if !p.plansLoaded {
		p.mu.RUnlock()
		return nil, ErrNotLoaded
	}
	if c, ok := p.cache[key]; ok && c.generation == p.generation {
		p.mu.RUnlock()
		return c.types, nil
	}
	p.mu.RUnlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.cache[key]; ok && c.generation == p.generation {
		return c.types, nil
	}
	types := make([]*cloudprovider.InstanceType, 0, len(p.plans))
	for _, plan := range p.plans {
		types = append(types, NewInstanceType(plan, p.available(plan), kubelet, p.opts))
	}
	// Entries for other generations are stale; drop them so the cache holds
	// at most one entry per kubelet configuration in use.
	for k, c := range p.cache {
		if c.generation != p.generation {
			delete(p.cache, k)
		}
	}
	p.cache[key] = cachedTypes{generation: p.generation, types: types}
	return types, nil
}

// available reports whether the plan can be launched in the region now. The
// caller holds the lock.
func (p *Provider) available(plan vultr.Plan) bool {
	if !plan.OfferedIn(p.opts.Region) {
		return false
	}
	// Until availability has been fetched, trust the plan's own locations.
	return p.inStock == nil || p.inStock.Has(plan.ID)
}

// setPlanMetrics publishes how many plans are offered and how many of them
// can be launched now. The caller holds the lock.
func (p *Provider) setPlanMetrics() {
	available := 0
	for _, plan := range p.plans {
		if p.available(plan) {
			available++
		}
	}
	metrics.CataloguePlans.Set(float64(len(p.plans)))
	metrics.CataloguePlansAvailable.Set(float64(available))
}

func kubeletKey(kubelet *v1alpha1.KubeletConfiguration) (string, error) {
	if kubelet == nil {
		return "", nil
	}
	b, err := json.Marshal(kubelet)
	if err != nil {
		return "", fmt.Errorf("encoding kubelet configuration: %w", err)
	}
	return string(b), nil
}
