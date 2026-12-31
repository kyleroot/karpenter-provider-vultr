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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	nodeclaimdisruption "sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/disruption"
	nodeclaimlifecycle "sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/lifecycle"
	nodepoolhash "sigs.k8s.io/karpenter/pkg/controllers/nodepool/hash"
	"sigs.k8s.io/karpenter/pkg/state/nodepoolhealth"
	coretest "sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
)

// What holds disruption back is core's own logic. These specs guard the
// wiring: that with this provider's instance types and prices, a node core
// would otherwise remove or replace is left alone when the user says so.
var _ = Describe("Holding disruption back", func() {
	BeforeEach(setUpDisruption)

	// An underused node on a plan dearer than its pod needs: without the
	// annotation, the Consolidation specs show it replaced.
	It("does not replace a node that runs a do-not-disrupt pod", func() {
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand(), instanceType("vc2-4c-8gb")}
		ExpectApplied(ctx, env.Client, nodePool)
		launch(coretest.UnschedulablePod(coretest.PodOptions{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{karpv1.DoNotDisruptAnnotationKey: "true"}},
			ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("512Mi"),
			}},
		}))
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand()}
		ExpectApplied(ctx, env.Client, nodePool)
		settle()

		Expect(disrupt()).To(BeNil())
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
	})

	It("does not remove an empty node while the NodePool's budget allows no disruption", func() {
		nodePool.Spec.Disruption.Budgets = []karpv1.Budget{{Nodes: "0"}}
		ExpectApplied(ctx, env.Client, nodePool)
		p := pod("1", "1Gi", nil)
		launch(p)
		removePod(p)
		settle()

		Expect(disrupt()).To(BeNil())
		Expect(api.Pools()).To(HaveLen(1))

		// With the budget opened, the same node goes.
		nodePool.Spec.Disruption.Budgets = []karpv1.Budget{{Nodes: "100%"}}
		ExpectApplied(ctx, env.Client, nodePool)
		cluster.MarkUnconsolidated()
		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		carryOut(cmd)
		Expect(api.Pools()).To(BeEmpty())
	})
})

// Drift from a changed NodePool template is core's own check, made from a
// hash of the template. The provider's part is that the replacement's node
// pool is created from the new template.
var _ = Describe("NodePool template drift", func() {
	BeforeEach(setUpDisruption)

	It("replaces a node after the NodePool's template changes, with a pool made from the new template", func() {
		hash := nodepoolhash.NewController(env.Client, cloudProvider)
		drift := nodeclaimdisruption.NewController(env.Clock, env.Client, cloudProvider)
		nodePool.Spec.Template.Spec.Taints = []corev1.Taint{{Key: "dedicated", Value: "before", Effect: corev1.TaintEffectNoSchedule}}
		ExpectApplied(ctx, env.Client, nodePool)
		ExpectObjectReconciled(ctx, env.Client, hash, nodePool)

		tolerant := func() *corev1.Pod {
			return coretest.UnschedulablePod(coretest.PodOptions{
				Tolerations: []corev1.Toleration{{Key: "dedicated", Operator: corev1.TolerationOpExists}},
				ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi"),
				}},
			})
		}
		nc, _ := launch(tolerant())
		settle()
		ExpectObjectReconciled(ctx, env.Client, drift, nc)
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), nc)).To(Succeed())
		Expect(nc.StatusConditions().Get(karpv1.ConditionTypeDrifted).IsTrue()).To(BeFalse())

		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nodePool), nodePool)).To(Succeed())
		nodePool.Spec.Template.Spec.Taints = []corev1.Taint{{Key: "dedicated", Value: "after", Effect: corev1.TaintEffectNoSchedule}}
		ExpectApplied(ctx, env.Client, nodePool)
		ExpectObjectReconciled(ctx, env.Client, hash, nodePool)
		ExpectObjectReconciled(ctx, env.Client, drift, nc)
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), nc)).To(Succeed())
		cond := nc.StatusConditions().Get(karpv1.ConditionTypeDrifted)
		Expect(cond.IsTrue()).To(BeTrue())
		Expect(cond.Reason).To(Equal(string(nodeclaimdisruption.NodePoolDrifted)))
		settle()

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Replacements).To(HaveLen(1))
		carryOut(cmd)
		Expect(api.Pools()).To(HaveLen(1))
		var values []string
		for _, t := range api.Pools()[0].Taints {
			if t.Key == "dedicated" {
				values = append(values, t.Value)
			}
		}
		Expect(values).To(Equal([]string{"after"}))
	})
})

// The provider keeps no state that matters. A controller that stops after
// asking VKE for a pool, and starts again knowing nothing, has to find that
// pool and not launch a second node.
var _ = Describe("Controller restart", func() {
	BeforeEach(setUpDisruption)

	// A whole new provider and lifecycle controller, as after a restart.
	restarted := func() reconcile.Reconciler {
		types := instancetype.NewProvider(api, instancetype.Options{Region: region})
		Expect(types.RefreshPlans(ctx)).To(Succeed())
		unavailable := cache.NewUnavailableOfferings(env.Clock, cache.UnavailableOfferingsTTL)
		pools := vke.NewProvider(api, vke.NewCluster(env.Client), clock.RealClock{}, unavailable, vke.Options{
			ClusterID: fake.ClusterID, NodeWait: time.Nanosecond, NodePoll: time.Nanosecond, Gather: time.Nanosecond, LeaveAlone: time.Nanosecond,
		})
		cp := cloudprovider.New(env.Client, types, pools, unavailable, region)
		return reconcile.AsReconciler(env.Client, nodeclaimlifecycle.NewController(env.Clock, env.Client, cp, recorder, cluster, nodepoolhealth.NewState(), nil))
	}

	It("launches one node when the controller restarts while the pool has no node yet", func() {
		api.NodeDelay = 1
		nc := coretest.NodeClaim(karpv1.NodeClaim{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{karpv1.NodePoolLabelKey: nodePool.Name}},
			Spec: karpv1.NodeClaimSpec{
				NodeClassRef: &karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: nodeClass.Name},
				Requirements: []karpv1.NodeSelectorRequirementWithMinValues{onDemand()},
				Resources:    karpv1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
			},
		})
		nc.Status = karpv1.NodeClaimStatus{}
		ExpectApplied(ctx, env.Client, nc)
		request := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(nc)}
		providerID := func() string {
			stored := &karpv1.NodeClaim{}
			Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
			return stored.Status.ProviderID
		}

		// Before the restart: the pool is asked for, and has no node.
		first := restarted()
		for range 3 {
			_, _ = first.Reconcile(ctx, request)
		}
		Expect(api.Pools()).To(HaveLen(1))
		Expect(api.Pools()[0].Nodes).To(BeEmpty())
		Expect(providerID()).To(BeEmpty())

		// After it: several passes before the node appears, and after.
		second := restarted()
		for range 3 {
			_, _ = second.Reconcile(ctx, request)
		}
		Expect(providerID()).To(BeEmpty())
		api.Tick()
		Eventually(func() string {
			_, _ = second.Reconcile(ctx, request)
			return providerID()
		}).ShouldNot(BeEmpty())

		Expect(api.Pools()).To(HaveLen(1))
		Expect(providerID()).To(Equal("vultr://" + api.Pools()[0].Nodes[0].ID))
		Expect(api.Calls(fake.OpCreateNodePool)).To(Equal(1))
	})
})
