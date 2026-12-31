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

package cloudprovider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
	provisioning "sigs.k8s.io/karpenter/pkg/controllers/provisioning/scheduling"
	"sigs.k8s.io/karpenter/pkg/scheduling"
	"sigs.k8s.io/karpenter/pkg/utils/resources"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
)

// NoPlanAvailable says why the NodePool can launch no node now, for an
// operator to read. It is "" if a plan can be launched, and also if the
// NodePool allows none at all, whatever the stock: that is for others to say.
func (c *CloudProvider) NoPlanAvailable(ctx context.Context, nodePool *karpv1.NodePool) (string, error) {
	types, err := c.GetInstanceTypes(ctx, nodePool)
	if errors.Is(err, instancetype.ErrNotLoaded) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	reqs := provisioning.NewNodeClaimTemplate(nodePool).Requirements
	var allowed []string
	for _, it := range types {
		if !allows(reqs, it) {
			continue
		}
		if len(it.Offerings.Available().Compatible(reqs)) > 0 {
			return "", nil
		}
		allowed = append(allowed, it.Name)
	}
	if len(allowed) == 0 {
		return "", nil
	}
	return fmt.Sprintf("None of the plans that this NodePool allows can be launched in %s now. %s", c.region, c.explain(allowed)), nil
}

// allows reports whether the requirements accept the type, in stock or not.
func allows(reqs scheduling.Requirements, it *cloudprovider.InstanceType) bool {
	return reqs.Compatible(it.Requirements, scheduling.AllowUndefinedWellKnownLabels) == nil && len(it.Offerings.Compatible(reqs)) > 0
}

// noPlanLeft is the error for a NodeClaim that cannot be launched because no
// plan that would do for it is to be had.
func (c *CloudProvider) noPlanLeft(types []*cloudprovider.InstanceType, nodeClaim *karpv1.NodeClaim) error {
	reqs := scheduling.NewNodeSelectorRequirementsWithMinValues(nodeClaim.Spec.Requirements...)
	var fitting []string
	for _, it := range types {
		if allows(reqs, it) && resources.Fits(nodeClaim.Spec.Resources.Requests, it.Allocatable()) {
			fitting = append(fitting, it.Name)
		}
	}
	if len(fitting) == 0 {
		return fmt.Errorf("no Vultr plan satisfies the requirements and requests of nodeclaim %q", nodeClaim.Name)
	}
	return fmt.Errorf("none of the plans that this NodeClaim allows can be launched in %s now. %s", c.region, c.explain(fitting))
}

// maxNamed is how many plans are named for each reason. With it the text stays
// within the 1024 characters of a Kubernetes event.
const maxNamed = 3

// explain says what is known of plans that cannot be launched now, and what
// comes next. Why Vultr has no node of a plan to give, it does not say.
func (c *CloudProvider) explain(plans []string) string {
	var undelivered, refused, unlisted []string
	for _, plan := range plans {
		e, ok := c.unavailable.Get(plan)
		if !ok {
			unlisted = append(unlisted, plan)
			continue
		}
		clock := func(t time.Time) string { return t.UTC().Format("15:04") }
		named := fmt.Sprintf("%s (since %s, tried again from %s UTC)", plan, clock(e.Since), clock(e.Until))
		if e.Why == cache.Undelivered {
			undelivered = append(undelivered, named)
		} else {
			refused = append(refused, named)
		}
	}
	var out strings.Builder
	say := func(what string, plans []string) {
		if len(plans) == 0 {
			return
		}
		more := ""
		if len(plans) > maxNamed {
			more = fmt.Sprintf(" and %d more", len(plans)-maxNamed)
			plans = plans[:maxNamed]
		}
		fmt.Fprintf(&out, "%s: %s%s. ", what, strings.Join(plans, ", "), more)
	}
	say("Vultr accepted the request, but no working node came", undelivered)
	say("Vultr refused the plan", refused)
	say("Not on Vultr's list of available plans", unlisted)
	out.WriteString("They may be out of stock; the cause is not known for certain. Karpenter tries again by itself. " +
		"Allowing more instance types in the NodePool's requirements would give it more to choose from.")
	return out.String()
}
