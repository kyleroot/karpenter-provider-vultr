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

// Package catalogue keeps the plan catalogue and stock up to date.
package catalogue

import (
	"context"
	"errors"
	"time"

	"github.com/awslabs/operatorpkg/reconciler"
	"github.com/awslabs/operatorpkg/singleton"
	"k8s.io/utils/clock"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/karpenter/pkg/operator/injection"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
)

const (
	// AvailabilityInterval is how often stock is refreshed; it is also how
	// often the controller runs.
	AvailabilityInterval = 5 * time.Minute
	// PlansInterval is how often the plans and their prices are refreshed.
	PlansInterval = time.Hour
)

// Refresher is the part of the instance type provider this controller uses.
type Refresher interface {
	RefreshPlans(ctx context.Context) error
	RefreshAvailability(ctx context.Context) error
}

// Controller refreshes stock on every run and plans once an hour. A failed
// plans refresh is tried again on the next run.
type Controller struct {
	refresher Refresher
	clock     clock.Clock
	plansAt   time.Time
	plansEver bool
}

func NewController(refresher Refresher, clk clock.Clock) *Controller {
	return &Controller{refresher: refresher, clock: clk}
}

func (c *Controller) Name() string {
	return "instancetype.catalogue"
}

func (c *Controller) Reconcile(ctx context.Context) (reconciler.Result, error) {
	ctx = injection.WithControllerName(ctx, c.Name())
	var errs []error
	if !c.plansEver || c.clock.Since(c.plansAt) >= PlansInterval {
		if err := c.refresher.RefreshPlans(ctx); err != nil {
			errs = append(errs, err)
		} else {
			c.plansAt, c.plansEver = c.clock.Now(), true
			metrics.CatalogueRefresh.WithLabelValues(metrics.KindPlans).Set(unixSeconds(c.plansAt))
		}
	}
	if err := c.refresher.RefreshAvailability(ctx); err != nil {
		errs = append(errs, err)
	} else {
		metrics.CatalogueRefresh.WithLabelValues(metrics.KindAvailability).Set(unixSeconds(c.clock.Now()))
	}
	if err := errors.Join(errs...); err != nil {
		return reconciler.Result{}, err
	}
	return reconciler.Result{RequeueAfter: AvailabilityInterval}, nil
}

func unixSeconds(t time.Time) float64 {
	return float64(t.UnixNano()) / float64(time.Second)
}

func (c *Controller) Register(_ context.Context, m manager.Manager) error {
	return controllerruntime.NewControllerManagedBy(m).
		Named(c.Name()).
		WatchesRawSource(singleton.Source()).
		Complete(singleton.AsReconciler(c))
}
