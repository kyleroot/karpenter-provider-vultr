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

package integration_test

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	nodeclaimlifecycle "sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/lifecycle"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/state/nodepoolhealth"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/nodepool"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
)

// A plan runs out while a node pool of it grows. That has not been seen on VKE.
// It may refuse the request, or accept it and list no node.
var _ = Describe("A plan that VKE delivers no node of", func() {
	const plan, other = "vc2-2c-4gb", "vhp-2c-4gb-amd"
	var (
		lifecycle reconcile.Reconciler
		warnings  *nodepool.Controller
	)

	allow := func(plans ...string) {
		GinkgoHelper()
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand(), instanceType(plans...)}
		ExpectApplied(ctx, env.Client, nodePool)
	}
	// pass is one round of core's scheduler, for the pods that wait, and of
	// its lifecycle controller, which launches the NodeClaims. Each NodeClaim
	// is told to cluster state, as core's informers do.
	pass := func() {
		GinkgoHelper()
		// Core does not schedule while a NodeClaim is still to be launched.
		launching := lo.ContainsBy(ExpectNodeClaims(ctx, env.Client), func(nc *karpv1.NodeClaim) bool { return nc.Status.ProviderID == "" })
		if !launching {
			results, err := prov.Schedule(ctx)
			Expect(err).ToNot(HaveOccurred())
			results.Record(ctx, recorder, cluster)
			_, err = prov.CreateNodeClaims(ctx, results.NewNodeClaims, provisioning.WithReason("test"), provisioning.RecordPodNomination)
			Expect(err).ToNot(HaveOccurred())
		}
		for _, nc := range ExpectNodeClaims(ctx, env.Client) {
			request := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(nc)}
			for range 3 {
				_, _ = lifecycle.Reconcile(ctx, request) // waiting is an error
			}
			_, err := nodeClaimState.Reconcile(ctx, request)
			Expect(err).ToNot(HaveOccurred())
		}
	}
	wait := func(p *corev1.Pod) *corev1.Pod {
		GinkgoHelper()
		ExpectApplied(ctx, env.Client, p)
		ExpectReconcileSucceeded(ctx, podState, client.ObjectKeyFromObject(p))
		return p
	}
	check := func() {
		GinkgoHelper()
		ExpectObjectReconciled(ctx, env.Client, warnings, nodePool)
	}
	// said returns the messages of the events with a reason.
	said := func(reason string) []string {
		var out []string
		for _, e := range recorder.Events() {
			if e.Reason == reason {
				out = append(out, e.Message)
			}
		}
		return out
	}

	// times is how a plan that is avoided from now on is described.
	times := func(d time.Duration) string {
		from := env.Clock.Now().UTC()
		return fmt.Sprintf("(since %s, tried again from %s UTC)", from.Format("15:04"), from.Add(d).Format("15:04"))
	}

	BeforeEach(func() {
		setUpDisruption()
		lifecycle = reconcile.AsReconciler(env.Client,
			nodeclaimlifecycle.NewController(env.Clock, env.Client, shown, recorder, cluster, nodepoolhealth.NewState(), nil))
		warnings = nodepool.NewController(recorder, cloudProvider)
		// The events name times by the minute, and some conditions of core's
		// have the time of the wall clock.
		env.Clock.SetTime(time.Now().Truncate(time.Minute).Add(30 * time.Second))
	})

	It("moves the pod to another plan when the node never comes, and leaves running nodes alone", func() {
		allow(plan, other)
		running, _ := launch(pod("1500m", "1Gi", nil))
		settle()

		api.NodeDelay = 1 << 30
		wait(pod("1500m", "1Gi", nil))
		pass()
		Expect(poolPlans()).To(Equal([]string{plan}))
		Expect(api.Pools()[0].NodeQuantity).To(Equal(2))
		Expect(ExpectNodeClaims(ctx, env.Client)).To(HaveLen(2))

		api.NodeDelay = 0
		env.Clock.Step(4 * time.Minute)
		pass() // the launch is given up
		Expect(ExpectNodeClaims(ctx, env.Client)).To(HaveLen(1))
		check()
		Expect(said(nodepool.ReasonNoPlanAvailable)).To(BeEmpty(), "there is another plan")
		pass() // and the pod gets a node of the other plan
		Expect(poolPlans()).To(ConsistOf(plan, other))
		Expect(api.Pools()[0].NodeQuantity).To(Equal(2), "the pool was resized downwards")
		launched := 0
		for _, nc := range ExpectNodeClaims(ctx, env.Client) {
			if nc.StatusConditions().Get(karpv1.ConditionTypeLaunched).IsTrue() && nc.Labels[corev1.LabelInstanceTypeStable] == other {
				launched++
			}
		}
		Expect(launched).To(Equal(1))

		// Core looks at the instance type of a NodeClaim after an hour.
		env.Clock.SetTime(running.CreationTimestamp.Add(2 * time.Hour))
		unavailable.MarkUndelivered(plan, vke.Undelivered)
		ExpectObjectReconciled(ctx, env.Client, nodeClaimDisruption, running)
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(running), running)).To(Succeed())
		Expect(running.StatusConditions().Get(karpv1.ConditionTypeDrifted).IsTrue()).To(BeFalse())
	})

	It("does not consolidate a node because its plan is avoided", func() {
		allow(plan, other)
		launch(pod("1500m", "1Gi", nil))
		settle()
		unavailable.MarkUndelivered(plan, vke.Undelivered)
		Expect(disrupt()).To(BeNil())
	})

	It("tells the operator which plans are not to be had when the NodePool allows no other, and recovers by itself", func() {
		allow(plan)
		api.NodeDelay = 1 << 30
		p := wait(pod("1", "1Gi", nil))
		pass()
		check()
		Expect(said(nodepool.ReasonNoPlanAvailable)).To(BeEmpty())
		env.Clock.Step(4 * time.Minute)
		pass()
		Expect(ExpectNodeClaims(ctx, env.Client)).To(BeEmpty())
		why := "Vultr accepted the request, but no working node came: vc2-2c-4gb " + times(vke.Undelivered) + ". " +
			"They may be out of stock; the cause is not known for certain. Karpenter tries again by itself. " +
			"Allowing more instance types in the NodePool's requirements would give it more to choose from."
		// On the NodeClaim, which is gone, and on the pod.
		Expect(said("InsufficientCapacityError")).To(HaveLen(2))
		for _, message := range said("InsufficientCapacityError") {
			Expect(message).To(ContainSubstring("none of the plans that this NodeClaim allows can be launched in ewr now. " + why))
		}
		// The scheduler makes no NodeClaim now. The NodePool says why.
		pass()
		Expect(ExpectNodeClaims(ctx, env.Client)).To(BeEmpty())
		Expect(said("NoCompatibleInstanceTypes")).ToNot(BeEmpty())
		check()
		Expect(said(nodepool.ReasonNoPlanAvailable)).To(Equal([]string{"None of the plans that this NodePool allows can be launched in ewr now. " + why}))
		Expect(api.Pools()).To(HaveLen(1))

		api.NodeDelay = 0
		env.Clock.Step(vke.Undelivered)
		recorder.Reset()
		pass()
		check()
		Expect(said(nodepool.ReasonNoPlanAvailable)).To(BeEmpty())
		nodeClaims := ExpectNodeClaims(ctx, env.Client)
		Expect(nodeClaims).To(HaveLen(1), "for pod "+p.Name)
		Expect(nodeClaims[0].Status.ProviderID).ToNot(BeEmpty())
	})

	It("tells the operator the same when VKE refuses the plan", func() {
		allow(plan)
		api.SetOutOfStock(plan, true)
		wait(pod("1", "1Gi", nil))
		pass()
		check()
		why := "can be launched in ewr now. Vultr refused the plan: vc2-2c-4gb " + times(cache.UnavailableOfferingsTTL) + ". "
		Expect(said(nodepool.ReasonNoPlanAvailable)).To(ConsistOf(ContainSubstring(why)))
		refusals := said("InsufficientCapacityError")
		Expect(refusals).To(HaveLen(2))
		Expect(strings.Count(strings.Join(refusals, ""), why)).To(Equal(2))
	})
})
