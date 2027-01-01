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
	"context"
	"errors"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/controllers/disruption"
	"sigs.k8s.io/karpenter/pkg/controllers/dynamicresources/deviceallocation"
	nodeclaimdisruption "sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/disruption"
	"sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/expiration"
	nodeclaimgc "sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/garbagecollection"
	nodeclaimlifecycle "sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/lifecycle"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/controllers/state/informer"
	"sigs.k8s.io/karpenter/pkg/state/cost"
	"sigs.k8s.io/karpenter/pkg/state/nodepoolbackoff"
	"sigs.k8s.io/karpenter/pkg/state/nodepoolhealth"
	"sigs.k8s.io/karpenter/pkg/state/prediction"
	"sigs.k8s.io/karpenter/pkg/state/virtualpods"
	coretest "sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/garbagecollection"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// nopValidator accepts every disruption command at once. Core's own
// validator waits out a real-time delay first, to see whether pods churn.
type nopValidator struct{}

func (nopValidator) Validate(_ context.Context, cmd disruption.Command, _ time.Duration) (disruption.Command, error) {
	return cmd, nil
}

var (
	recorder            *coretest.EventRecorder
	nodeState           *informer.NodeController
	nodeClaimState      *informer.NodeClaimController
	podState            *informer.PodController
	queue               *disruption.Queue
	disruptionCtrl      *disruption.Controller
	nodeClaimDisruption *nodeclaimdisruption.Controller
)

func onDemand() karpv1.NodeSelectorRequirementWithMinValues {
	return karpv1.NodeSelectorRequirementWithMinValues{Key: karpv1.CapacityTypeLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{karpv1.CapacityTypeOnDemand}}
}

func instanceType(names ...string) karpv1.NodeSelectorRequirementWithMinValues {
	return karpv1.NodeSelectorRequirementWithMinValues{Key: corev1.LabelInstanceTypeStable, Operator: corev1.NodeSelectorOpIn, Values: names}
}

// setUpDisruption builds core's disruption machinery around the provider, as
// core's own disruption suite does around its fake provider.
func setUpDisruption() {
	GinkgoHelper()
	recorder = coretest.NewEventRecorder()
	prov = provisioning.NewProvisioner(env.Client, recorder, shown, cluster, env.Clock,
		deviceallocation.NewController(env.Client), virtualpods.NewVirtualPodCache(env.Client), prediction.NewStore(env.Client))
	clusterCost := cost.NewClusterCost(ctx, shown, env.Client)
	ExpectSingletonReconciled(ctx, informer.NewPricingController(env.Client, shown, clusterCost))
	nodeState = informer.NewNodeController(env.Client, cluster)
	nodeClaimState = informer.NewNodeClaimController(env.Client, shown, cluster, clusterCost)
	podState = informer.NewPodController(env.Client, cluster)
	driftBackoff := nodepoolbackoff.NewState(env.Clock)
	queue = disruption.NewQueue(env.Client, recorder, cluster, env.Clock, prov, driftBackoff)
	consolidation := disruption.MakeConsolidation(env.Clock, cluster, env.Client, prov, shown, recorder, queue)
	disruptionCtrl = disruption.NewController(ctx, env.Clock, env.Client, prov, shown, recorder, cluster, queue, clusterCost,
		disruption.WithMethods(
			disruption.NewStaticDrift(env.Client, cluster, prov, shown, recorder, env.Clock, driftBackoff),
			disruption.NewDrift(env.Client, cluster, prov, shown, recorder, env.Clock, driftBackoff),
			disruption.NewEmptiness(consolidation, disruption.WithValidator(nopValidator{})),
			disruption.NewMultiNodeConsolidation(consolidation, disruption.WithValidator(nopValidator{})),
			disruption.NewSingleNodeConsolidation(consolidation, disruption.WithValidator(nopValidator{})),
		))
	nodeClaimDisruption = nodeclaimdisruption.NewController(env.Clock, env.Client, shown)
	env.Clock.SetTime(time.Now())
	cluster.MarkUnconsolidated()

	nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand()}
	nodePool.Spec.Disruption.ConsolidationPolicy = karpv1.ConsolidationPolicyWhenEmptyOrUnderutilized
	nodePool.Spec.Disruption.ConsolidateAfter = karpv1.MustParseNillableDuration("0s")
	ExpectApplied(ctx, env.Client, nodePool)
}

// launch provisions a node for the pod and returns its NodeClaim and Node.
func launch(p *corev1.Pod) (*karpv1.NodeClaim, *corev1.Node) {
	GinkgoHelper()
	ExpectApplied(ctx, env.Client, p)
	ExpectProvisioned(ctx, env.Client, cluster, shown, prov, p)
	node := ExpectScheduled(ctx, env.Client, p)
	for _, nc := range ExpectNodeClaims(ctx, env.Client) {
		if nc.Status.ProviderID == node.Spec.ProviderID {
			return nc, node
		}
	}
	Fail("no NodeClaim for node " + node.Name)
	return nil, nil
}

// settle marks every node and NodeClaim initialized and consolidatable, and
// brings cluster state up to date, standing in for the kubelet and for the
// controllers this suite does not run.
func settle() {
	GinkgoHelper()
	nodeClaims := ExpectNodeClaims(ctx, env.Client)
	for _, nc := range nodeClaims {
		nc.StatusConditions().SetTrue(karpv1.ConditionTypeConsolidatable)
		ExpectApplied(ctx, env.Client, nc)
	}
	ExpectMakeNodesAndNodeClaimsInitializedAndStateUpdated(ctx, env.Client, env.Clock, nodeState, nodeClaimState, ExpectNodes(ctx, env.Client), nodeClaims)
}

// removePod deletes a pod and tells cluster state.
func removePod(p *corev1.Pod) {
	GinkgoHelper()
	ExpectDeleted(ctx, env.Client, p)
	ExpectReconcileSucceeded(ctx, podState, client.ObjectKeyFromObject(p))
}

// disrupt runs one pass of the disruption controller and returns the one
// command it queued, or nil if it queued none.
func disrupt() *disruption.Command {
	GinkgoHelper()
	// Core does not look again until something has changed since its last
	// pass, by a clock that stands still here.
	env.Clock.Step(time.Second)
	cluster.MarkUnconsolidated()
	ExpectSingletonReconciled(ctx, disruptionCtrl)
	cmds := queue.GetCommands()
	if len(cmds) == 0 {
		return nil
	}
	Expect(cmds).To(HaveLen(1))
	return cmds[0]
}

// carryOut launches a command's replacements through the provider, lets the
// queue delete the candidates, and finishes their termination.
func carryOut(cmd *disruption.Command) {
	GinkgoHelper()
	for _, replacement := range cmd.Replacements {
		nc := &karpv1.NodeClaim{}
		Expect(env.Client.Get(ctx, client.ObjectKey{Name: replacement.Name}, nc)).To(Succeed())
		nc, node := ExpectNodeClaimDeployedAndStateUpdated(ctx, env.Client, cluster, shown, nc)
		ExpectMakeNodeClaimsInitialized(ctx, env.Client, env.Clock, nc)
		ExpectMakeNodesInitialized(ctx, env.Client, env.Clock, node)
	}
	for _, candidate := range cmd.Candidates {
		ExpectObjectReconciled(ctx, env.Client, queue, candidate.NodeClaim)
		terminate(candidate.NodeClaim)
	}
}

// terminate does what core's termination does to a NodeClaim that has been
// deleted: asks the provider to delete the instance until it reports it
// gone, then lets the NodeClaim and its Node go.
func terminate(nodeClaim *karpv1.NodeClaim) {
	GinkgoHelper()
	// Without core's lifecycle controller the NodeClaim has no finalizer,
	// so it may be gone already; otherwise it must at least be deleting.
	stored := &karpv1.NodeClaim{}
	err := env.Client.Get(ctx, client.ObjectKeyFromObject(nodeClaim), stored)
	if apierrors.IsNotFound(err) {
		stored = nodeClaim
	} else {
		Expect(err).ToNot(HaveOccurred())
		Expect(stored.DeletionTimestamp.IsZero()).To(BeFalse(), "NodeClaim %s was not deleted", stored.Name)
	}
	Eventually(func() bool {
		return corecloudprovider.IsNodeClaimNotFoundError(cloudProvider.Delete(ctx, stored))
	}).Should(BeTrue())
	ExpectNodeClaimsCascadeDeletion(ctx, env.Client, stored)
	ExpectNotFound(ctx, env.Client, stored)
}

var _ = Describe("Consolidation", func() {
	BeforeEach(setUpDisruption)

	It("removes a node once it is empty, and its node pool with it", func() {
		p := pod("1", "1Gi", nil)
		launch(p)
		Expect(api.Pools()).To(HaveLen(1))
		removePod(p)
		settle()

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Replacements).To(BeEmpty())
		carryOut(cmd)
		Expect(api.Pools()).To(BeEmpty())
		Expect(ExpectNodeClaims(ctx, env.Client)).To(BeEmpty())
	})

	It("removes one node of a pool and leaves the other where it is", func() {
		goes, stays := pod("1500m", "1Gi", nil), pod("1500m", "1Gi", nil)
		launch(goes)
		_, kept := launch(stays)
		Expect(api.Pools()).To(HaveLen(1))
		Expect(api.Pools()[0].NodeQuantity).To(Equal(2))
		removePod(goes)
		settle()

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		carryOut(cmd)
		Expect(api.Pools()).To(HaveLen(1))
		left := api.Pools()[0]
		Expect(left.NodeQuantity).To(Equal(1))
		Expect(left.Nodes).To(HaveLen(1))
		Expect("vultr://" + left.Nodes[0].ID).To(Equal(kept.Spec.ProviderID))
		Expect(api.Calls(fake.OpDeleteNodePool)).To(BeZero())
	})

	It("replaces an underused node with a cheaper plan", func() {
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand(), instanceType("vc2-4c-8gb")}
		ExpectApplied(ctx, env.Client, nodePool)
		launch(pod("500m", "512Mi", nil))
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))

		// Every plan is allowed again, so a smaller one would do.
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand()}
		ExpectApplied(ctx, env.Client, nodePool)
		settle()

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Replacements).To(HaveLen(1))
		carryOut(cmd)
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))
		Expect(ExpectNodeClaims(ctx, env.Client)).To(HaveLen(1))
	})

	// The larger plan costs exactly twice as much as the smaller.
	DescribeTable("replaces an underused node when that saves more than the pool reuse premium", func(percent int, replaced bool) {
		nodeClass.Spec.PoolReusePremiumPercent = lo.ToPtr(int32(percent))
		ExpectApplied(ctx, env.Client, nodeClass)
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand(), instanceType("vc2-4c-8gb")}
		ExpectApplied(ctx, env.Client, nodePool)
		launch(pod("500m", "512Mi", nil))
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{onDemand()}
		ExpectApplied(ctx, env.Client, nodePool)
		settle()

		cmd := disrupt()
		if !replaced {
			Expect(cmd).To(BeNil())
			return
		}
		Expect(cmd).ToNot(BeNil())
		carryOut(cmd)
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))
	},
		Entry("at 20%", 20, true),
		Entry("just below the difference", 99, true),
		Entry("at the difference", 100, false),
	)

	It("leaves a node alone when no cheaper plan would hold its pods", func() {
		launch(pod("1", "1Gi", nil))
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))
		settle()
		Expect(disrupt()).To(BeNil())
		Expect(api.Pools()).To(HaveLen(1))
	})

	// Vultr has on-demand capacity only. Core narrows a replacement to spot
	// only if a plan offers it, so a NodePool that allows spot loses nothing.
	DescribeTable("replaces an underused node when the NodePool also allows spot", func(capacityTypes ...string) {
		var reqs []karpv1.NodeSelectorRequirementWithMinValues
		if len(capacityTypes) > 0 {
			reqs = append(reqs, karpv1.NodeSelectorRequirementWithMinValues{Key: karpv1.CapacityTypeLabelKey, Operator: corev1.NodeSelectorOpIn, Values: capacityTypes})
		}
		nodePool.Spec.Template.Spec.Requirements = append(reqs, instanceType("vc2-4c-8gb"))
		ExpectApplied(ctx, env.Client, nodePool)
		launch(pod("500m", "512Mi", nil))
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
		nodePool.Spec.Template.Spec.Requirements = append(reqs, instanceType("vc2-2c-4gb", "vc2-4c-8gb"))
		ExpectApplied(ctx, env.Client, nodePool)
		settle()

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Replacements).To(HaveLen(1))
		carryOut(cmd)
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))
		claims := ExpectNodeClaims(ctx, env.Client)
		Expect(claims).To(HaveLen(1))
		Expect(claims[0].Labels).To(HaveKeyWithValue(karpv1.CapacityTypeLabelKey, karpv1.CapacityTypeOnDemand))
	},
		Entry("having no requirement on the capacity type"),
		Entry("requiring on-demand or spot", karpv1.CapacityTypeOnDemand, karpv1.CapacityTypeSpot),
	)
})

// vhp-2c-4gb-amd costs exactly 20% more than vc2-2c-4gb.
var _ = Describe("Pool reuse premium", func() {
	const cheap, reused = "vc2-2c-4gb", "vhp-2c-4gb-amd"

	accept := func(percent int32) {
		GinkgoHelper()
		nodeClass.Spec.PoolReusePremiumPercent = &percent
		ExpectApplied(ctx, env.Client, nodeClass)
	}
	allow := func(requirements ...karpv1.NodeSelectorRequirementWithMinValues) {
		GinkgoHelper()
		nodePool.Spec.Template.Spec.Requirements = append(requirements, onDemand())
		ExpectApplied(ctx, env.Client, nodePool)
	}
	sizes := func() map[string]int {
		out := map[string]int{}
		for _, p := range api.Pools() {
			out[p.Plan] += p.NodeQuantity
		}
		return out
	}
	// fill launches a node for a pod that leaves no room for another.
	fill := func() *karpv1.NodeClaim {
		GinkgoHelper()
		nc, _ := launch(pod("1500m", "1Gi", nil))
		return nc
	}
	consolidate := func() (rounds int) {
		GinkgoHelper()
		for ; rounds < 10; rounds++ {
			settle()
			cmd := disrupt()
			if cmd == nil {
				return rounds
			}
			carryOut(cmd)
			// Core's informers would tell cluster state that the nodes and
			// their pods are gone. Until then they count against the budget.
			for _, candidate := range cmd.Candidates {
				pods := &corev1.PodList{}
				Expect(env.Client.List(ctx, pods)).To(Succeed())
				for i := range pods.Items {
					if pods.Items[i].Spec.NodeName == candidate.Node.Name {
						removePod(&pods.Items[i])
					}
				}
				ExpectReconcileSucceeded(ctx, nodeState, client.ObjectKeyFromObject(candidate.Node))
				ExpectReconcileSucceeded(ctx, nodeClaimState, client.ObjectKeyFromObject(candidate.NodeClaim))
			}
			// The evicted pods are bound to the replacement by hand.
			for _, replacement := range cmd.Replacements {
				nc := &karpv1.NodeClaim{}
				Expect(env.Client.Get(ctx, client.ObjectKey{Name: replacement.Name}, nc)).To(Succeed())
				for _, node := range ExpectNodes(ctx, env.Client) {
					if node.Spec.ProviderID == nc.Status.ProviderID {
						p := pod("1500m", "1Gi", nil)
						ExpectApplied(ctx, env.Client, p)
						ExpectManualBinding(ctx, env.Client, p, node)
						ExpectReconcileSucceeded(ctx, podState, client.ObjectKeyFromObject(p))
					}
				}
			}
		}
		Fail("consolidation does not come to an end")
		return
	}

	BeforeEach(func() {
		setUpDisruption()
		// A pool of the more expensive plan, from when nothing else was allowed.
		allow(instanceType(reused))
		fill()
		allow()
		Expect(sizes()).To(Equal(map[string]int{reused: 1}))
	})

	It("grows the pool of a plan at the limit, and consolidation leaves its nodes alone", func() {
		accept(20)
		fill()
		Expect(sizes()).To(Equal(map[string]int{reused: 2}))
		settle()
		Expect(disrupt()).To(BeNil())
	})

	It("takes the cheapest plan beyond the limit, and consolidates as ever", func() {
		accept(19)
		fill()
		Expect(sizes()).To(Equal(map[string]int{reused: 1, cheap: 1}))
		consolidate()
		Expect(sizes()).To(Equal(map[string]int{cheap: 2}))
	})

	It("consolidates to the cheapest plan without a premium", func() {
		consolidate()
		Expect(sizes()).To(Equal(map[string]int{cheap: 1}))
	})

	It("does not replace nodes because their pool stops growing", func() {
		accept(20)
		fill()
		Expect(api.UpdatePool(api.Pools()[0].ID, func(p *vultr.NodePool) { p.AutoScaler = true })).To(BeTrue())
		settle()
		Expect(disrupt()).To(BeNil())

		// The next node takes the cheapest plan, as there is no pool to
		// reuse. Now that this plan has a pool too, moving there costs no new
		// pool, and Karpenter does so, once.
		fill()
		Expect(sizes()).To(Equal(map[string]int{reused: 2, cheap: 1}))
		Expect(consolidate()).To(BeNumerically(">", 0))
		Expect(sizes()).To(Equal(map[string]int{cheap: 3}))
		settle()
		Expect(disrupt()).To(BeNil())
	})

	It("does not count a change of the premium as drift", func() {
		accept(20)
		nc := fill()
		accept(50)
		ExpectObjectReconciled(ctx, env.Client, nodeClaimDisruption, nc)
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), nc)).To(Succeed())
		Expect(nc.StatusConditions().Get(karpv1.ConditionTypeDrifted).IsTrue()).To(BeFalse())
	})
})

var _ = Describe("Drift", func() {
	BeforeEach(setUpDisruption)

	drifted := func(nc *karpv1.NodeClaim) (bool, string) {
		GinkgoHelper()
		ExpectObjectReconciled(ctx, env.Client, nodeClaimDisruption, nc)
		stored := &karpv1.NodeClaim{}
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
		cond := stored.StatusConditions().Get(karpv1.ConditionTypeDrifted)
		if cond == nil {
			return false, ""
		}
		return cond.IsTrue(), cond.Reason
	}

	It("does not report drift when nothing has changed", func() {
		nc, _ := launch(pod("1", "1Gi", nil))
		settle()
		isDrifted, _ := drifted(nc)
		Expect(isDrifted).To(BeFalse())
		Expect(disrupt()).To(BeNil())
	})

	It("replaces a node after its VultrNodeClass changes", func() {
		nc, _ := launch(pod("1", "1Gi", nil))
		tag := "team-b"
		nodeClass.Spec.Tag = &tag
		ExpectApplied(ctx, env.Client, nodeClass)

		isDrifted, reason := drifted(nc)
		Expect(isDrifted).To(BeTrue())
		Expect(reason).To(Equal(string(cloudprovider.NodeClassDrift)))
		settle()

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Replacements).To(HaveLen(1))
		carryOut(cmd)
		Expect(api.Pools()).To(HaveLen(1))
		Expect(api.Pools()[0].Tag).To(Equal("team-b"))
	})

	// On VKE the replacement failed on 2026-12-30: the new pool had the name
	// of the altered one, which VKE refuses.
	It("replaces a node whose pool had VKE's autoscaler turned on behind Karpenter's back", func() {
		nc, _ := launch(pod("1", "1Gi", nil))
		altered := api.Pools()[0].ID
		Expect(api.UpdatePool(api.Pools()[0].ID, func(p *vultr.NodePool) { p.AutoScaler = true })).To(BeTrue())
		isDrifted, reason := drifted(nc)
		Expect(isDrifted).To(BeTrue())
		Expect(reason).To(Equal(string(cloudprovider.NodePoolAlteredDrift)))
		settle()

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Replacements).To(HaveLen(1))
		carryOut(cmd)
		Expect(api.Pools()).To(HaveLen(1))
		Expect(api.Pools()[0].ID).ToNot(Equal(altered))
		Expect(api.Pools()[0].AutoScaler).To(BeFalse())
	})
})

var _ = Describe("Limits, daemons and storage", func() {
	BeforeEach(setUpDisruption)

	It("stops launching at the NodePool's limits", func() {
		nodePool.Spec.Limits = karpv1.Limits{corev1.ResourceCPU: resource.MustParse("3")}
		ExpectApplied(ctx, env.Client, nodePool)
		launch(pod("1500m", "1Gi", nil))

		second := pod("1500m", "1Gi", nil)
		ExpectApplied(ctx, env.Client, second)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, second)
		ExpectNotScheduled(ctx, env.Client, second)
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))
	})

	It("sizes a node for its DaemonSet pods too", func() {
		ExpectApplied(ctx, env.Client, coretest.DaemonSet(coretest.DaemonSetOptions{PodOptions: coretest.PodOptions{
			ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
		}}))
		// 1500m alone fits a 2-vCPU plan (1800m allocatable); with the
		// daemon's 1000m it does not.
		launch(pod("1500m", "1Gi", nil))
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
	})

	// VKE's kube-proxy DaemonSet selects nodes by a label VKE sets on every
	// node. Seen live on 2026-12-22: left out of the sizing, it made Karpenter
	// launch node after node too small for the pod.
	It("sizes a node for a DaemonSet that selects VKE's kube-proxy label", func() {
		ExpectApplied(ctx, env.Client, coretest.DaemonSet(coretest.DaemonSetOptions{PodOptions: coretest.PodOptions{
			NodeSelector:         map[string]string{corev1.LabelOSStable: "linux", v1alpha1.KubeProxyReadyLabelKey: "true"},
			ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
		}}))
		_, node := launch(pod("1500m", "1Gi", nil))
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
		Expect(node.Labels).To(HaveKeyWithValue(v1alpha1.KubeProxyReadyLabelKey, "true"))
	})

	// VKE sets three more labels on every node (seen on 2026-12-22). A
	// DaemonSet that selects on them has to be counted too, and a pod that
	// selects on them has to find an instance type.
	It("sizes a node for a DaemonSet that selects the other labels VKE sets", func() {
		selector := map[string]string{
			v1alpha1.VKEGPULabelKey:         "false",
			v1alpha1.VKEPrivateOnlyLabelKey: "false",
			v1alpha1.VultrBareMetalLabelKey: "false",
		}
		ExpectApplied(ctx, env.Client, coretest.DaemonSet(coretest.DaemonSetOptions{PodOptions: coretest.PodOptions{
			NodeSelector:         selector,
			ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
		}}))
		_, node := launch(pod("1500m", "1Gi", selector))
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
		for key := range selector {
			Expect(node.Labels).To(HaveKeyWithValue(key, "false"))
		}
	})

	// VKE runs calico-node on ordinary nodes and calico-node-private on
	// private ones, each asking for 250m CPU (seen 2026-12-31 on v1.36.8).
	// Left out of the sizing, it made Karpenter launch six nodes in a row that
	// were too small for one pod.
	It("sizes a private node for VKE's calico-node-private", func() {
		small := []vultr.Plan{plan("vc2-1c-2gb", "vc2", 1, 2048, 0.014), plan("vc2-2c-2gb", "vc2", 2, 2048, 0.021)}
		api.SetPlans(append(small, plans...))
		Expect(instanceTypes.RefreshPlans(ctx)).To(Succeed())
		linux := corev1.NodeSelectorRequirement{Key: corev1.LabelOSStable, Operator: corev1.NodeSelectorOpIn, Values: []string{"linux"}}
		private := func(op corev1.NodeSelectorOperator, values ...string) corev1.NodeSelectorTerm {
			return corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{
				linux, {Key: v1alpha1.VKEPrivateOnlyLabelKey, Operator: op, Values: values},
			}}
		}
		for name, terms := range map[string][]corev1.NodeSelectorTerm{
			"calico-node":         {private(corev1.NodeSelectorOpDoesNotExist), private(corev1.NodeSelectorOpIn, "false")},
			"calico-node-private": {private(corev1.NodeSelectorOpIn, "true")},
		} {
			ds := coretest.DaemonSet(coretest.DaemonSetOptions{ObjectMeta: metav1.ObjectMeta{Name: name}, PodOptions: coretest.PodOptions{
				ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m")}},
			}})
			ds.Spec.Template.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: terms},
			}}
			ExpectApplied(ctx, env.Client, ds)
		}
		// kube-proxy
		ExpectApplied(ctx, env.Client, coretest.DaemonSet(coretest.DaemonSetOptions{PodOptions: coretest.PodOptions{
			ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}},
		}}))
		// An ordinary NodePool that Karpenter looks at first. calico-node has
		// two alternative terms, and Karpenter drops the first for good when it
		// does not fit a NodePool. So had the label only been declared absent,
		// calico-node would be counted here by chance if this NodePool were not
		// there, as in the first live run of the scenario.
		ordinary := nodeClass.DeepCopy()
		ordinary.ObjectMeta = metav1.ObjectMeta{Name: "ordinary"}
		other := nodePool.DeepCopy()
		other.ObjectMeta = metav1.ObjectMeta{Name: "ordinary"}
		other.Spec.Template.Spec.NodeClassRef.Name = ordinary.Name
		weight := int32(10)
		other.Spec.Weight = &weight
		vpcOnly := true
		nodeClass.Spec.VPCOnly = &vpcOnly
		ExpectApplied(ctx, env.Client, nodeClass, ordinary, other)

		// 100m + 250m + 500m is more than the 800m a vc2-1c-2gb offers.
		_, node := launch(pod("500m", "256Mi", map[string]string{karpv1.NodePoolLabelKey: nodePool.Name}))
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-2gb"}))
		Expect(node.Labels).To(HaveKeyWithValue(v1alpha1.VKEPrivateOnlyLabelKey, "true"))
	})

	Context("beside VKE's calico-typha", func() {
		// What the live run of 2026-12-30 showed on VKE v1.36.8: DaemonSets
		// that ask for 350m CPU on each node, and calico-typha, a Deployment
		// whose pods ask for 250m and are not planned for.
		var typha *corev1.Pod

		BeforeEach(func() {
			small := []vultr.Plan{plan("vc2-1c-2gb", "vc2", 1, 2048, 0.014), plan("vc2-2c-2gb", "vc2", 2, 2048, 0.021)}
			api.SetPlans(append(small, plans...))
			Expect(instanceTypes.RefreshPlans(ctx)).To(Succeed())
			ExpectApplied(ctx, env.Client, coretest.DaemonSet(coretest.DaemonSetOptions{PodOptions: coretest.PodOptions{
				ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("350m"), corev1.ResourceMemory: resource.MustParse("50Mi"),
				}},
			}}))
			typha = pod("250m", "256Mi", nil)
		})

		It("launches a second node when the first has no room for it", func() {
			_, node := launch(pod("250m", "256Mi", nil))
			_, other := launch(typha)
			Expect(other.Name).ToNot(Equal(node.Name))
			Expect(api.Pools()).To(HaveLen(1))
			Expect(poolPlans()).To(Equal([]string{"vc2-1c-2gb"}))
		})

		It("has room for it on the first node with the NodeClass in the documentation", func() {
			documented := guideObject("../resources.md", "VultrNodeClass", "room-for-vke-pods", &v1alpha1.VultrNodeClass{})
			nodeClass.Spec.Kubelet = documented.Spec.Kubelet
			ExpectApplied(ctx, env.Client, nodeClass)

			_, node := launch(pod("250m", "256Mi", nil))
			_, other := launch(typha)
			Expect(other.Name).To(Equal(node.Name))
			Expect(poolPlans()).To(Equal([]string{"vc2-2c-2gb"}))
		})

		It("has room for it on the first node when plans with 1 vCPU are left out", func() {
			nodePool.Spec.Template.Spec.Requirements = append(nodePool.Spec.Template.Spec.Requirements, karpv1.NodeSelectorRequirementWithMinValues{
				Key: v1alpha1.InstanceCPULabelKey, Operator: corev1.NodeSelectorOpGt, Values: []string{"1"},
			})
			ExpectApplied(ctx, env.Client, nodePool)

			_, node := launch(pod("250m", "256Mi", nil))
			_, other := launch(typha)
			Expect(other.Name).To(Equal(node.Name))
			Expect(poolPlans()).To(Equal([]string{"vc2-2c-2gb"}))
		})

		It("still launches the smallest plan for a pod that leaves room for it there", func() {
			documented := guideObject("../resources.md", "VultrNodeClass", "room-for-vke-pods", &v1alpha1.VultrNodeClass{})
			nodeClass.Spec.Kubelet = documented.Spec.Kubelet
			ExpectApplied(ctx, env.Client, nodeClass)

			launch(pod("200m", "256Mi", nil))
			Expect(poolPlans()).To(Equal([]string{"vc2-1c-2gb"}))
		})
	})

	// The live suite's own NodePool for such pods: a calico-typha left alone on
	// a scenario's node must not get a node in another scenario's NodePool.
	DescribeTable("replaces a live scenario's node that holds only VKE's pods", func(replacedIn string, dirs ...string) {
		api.SetPlans(append([]vultr.Plan{plan("vc2-2c-2gb", "vc2", 2, 2048, 0.021)}, plans...))
		Expect(instanceTypes.RefreshPlans(ctx)).To(Succeed())
		ExpectDeleted(ctx, env.Client, nodePool)
		for _, dir := range dirs {
			np := &karpv1.NodePool{}
			manifest := manifestObjects(filepath.Join("../e2e", dir, "nodepool.yaml"))[0]
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(manifest.Object, np)).To(Succeed())
			np.Spec.Template.Spec.NodeClassRef.Name = nodeClass.Name
			np.Spec.Disruption.ConsolidateAfter = karpv1.MustParseNillableDuration("0s")
			for _, condition := range []string{karpv1.ConditionTypeValidationSucceeded, karpv1.ConditionTypeNodeClassReady} {
				np.StatusConditions().SetTrue(condition)
			}
			ExpectApplied(ctx, env.Client, np)
		}
		tolerant := func(cpu string, selector map[string]string) *corev1.Pod {
			p := pod(cpu, "256Mi", selector)
			p.Spec.Tolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
			return p
		}
		workload := tolerant("3", map[string]string{karpv1.NodePoolLabelKey: "e2e-replace"})
		_, node := launch(workload)
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
		typha := tolerant("250m", nil)
		_, other := launch(typha)
		Expect(other.Name).To(Equal(node.Name))
		removePod(workload)
		settle()
		env.Clock.Step(time.Minute) // the node was nominated for the second pod

		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Replacements).To(HaveLen(1))
		Expect(cmd.Replacements[0].NodePoolName).To(Equal(replacedIn))
		carryOut(cmd)
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-2gb"}))
	},
		Entry("in another scenario's NodePool, if there is none for them", "e2e-taints", "scheduling-taints-tolerations", "consolidation-replace-node"),
		Entry("in the NodePool for them, if there is", "e2e-vke-pods", "scheduling-taints-tolerations", "consolidation-replace-node", "common"),
	)

	storagePod := func(size string) *corev1.Pod {
		return coretest.UnschedulablePod(coretest.PodOptions{ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceEphemeralStorage: resource.MustParse(size),
		}}})
	}

	It("schedules an ephemeral-storage request the plan's disk can hold", func() {
		launch(storagePod("50Gi"))
		Expect(api.Pools()).To(HaveLen(1))
	})

	It("launches nothing for an ephemeral-storage request no plan's disk can hold", func() {
		p := storagePod("200Gi")
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		ExpectNotScheduled(ctx, env.Client, p)
		Expect(api.Pools()).To(BeEmpty())
	})
})

var _ = Describe("Several NodePools", func() {
	BeforeEach(setUpDisruption)

	It("keeps each NodePool's nodes, plans and taints apart", func() {
		batch := coretest.NodePool(karpv1.NodePool{
			ObjectMeta: metav1.ObjectMeta{Name: "batch"},
			Spec: karpv1.NodePoolSpec{Template: karpv1.NodeClaimTemplate{Spec: karpv1.NodeClaimTemplateSpec{
				NodeClassRef: &karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: nodeClass.Name},
				Requirements: []karpv1.NodeSelectorRequirementWithMinValues{onDemand(),
					{Key: "karpenter.ksroot.com/instance-family", Operator: corev1.NodeSelectorOpIn, Values: []string{"vhp"}}},
				Taints: []corev1.Taint{{Key: "dedicated", Value: "batch", Effect: corev1.TaintEffectNoSchedule}},
			}}},
		})
		ExpectApplied(ctx, env.Client, batch)

		plain := pod("1", "1Gi", nil)
		tolerant := coretest.UnschedulablePod(coretest.PodOptions{
			NodeSelector: map[string]string{karpv1.NodePoolLabelKey: "batch"},
			Tolerations:  []corev1.Toleration{{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "batch", Effect: corev1.TaintEffectNoSchedule}},
			ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi"),
			}},
		})
		ExpectApplied(ctx, env.Client, plain, tolerant)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, plain, tolerant)
		plainNode, tolerantNode := ExpectScheduled(ctx, env.Client, plain), ExpectScheduled(ctx, env.Client, tolerant)
		Expect(plainNode.Name).ToNot(Equal(tolerantNode.Name))

		byNodePool := map[string]vultr.NodePool{}
		for _, p := range api.Pools() {
			// The two differ in plan and taints, so they share no pool.
			name := nodePool.Name
			if p.Plan == "vhp-2c-4gb-amd" {
				name = "batch"
			}
			byNodePool[name] = p
		}
		Expect(byNodePool).To(HaveLen(2))
		Expect(byNodePool[nodePool.Name].Plan).To(Equal("vc2-2c-4gb"))
		Expect(byNodePool["batch"].Plan).To(Equal("vhp-2c-4gb-amd"))
		hasDedicated := func(p vultr.NodePool) bool {
			for _, t := range p.Taints {
				if t.Key == "dedicated" {
					return true
				}
			}
			return false
		}
		Expect(hasDedicated(byNodePool["batch"])).To(BeTrue())
		Expect(hasDedicated(byNodePool[nodePool.Name])).To(BeFalse())
	})
})

var _ = Describe("NodeClaim lifecycle", func() {
	BeforeEach(setUpDisruption)

	It("launches one node when the response to creating the pool is lost", func() {
		lifecycle := nodeclaimlifecycle.NewController(env.Clock, env.Client, cloudProvider, recorder, cluster, nodepoolhealth.NewState(), nil)
		nc := coretest.NodeClaim(karpv1.NodeClaim{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{karpv1.NodePoolLabelKey: nodePool.Name}},
			Spec: karpv1.NodeClaimSpec{
				NodeClassRef: &karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: nodeClass.Name},
				Requirements: []karpv1.NodeSelectorRequirementWithMinValues{onDemand()},
				Resources:    karpv1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
			},
		})
		// The test helper fills in a provider id; this claim has not
		// been launched yet.
		nc.Status = karpv1.NodeClaimStatus{}
		ExpectApplied(ctx, env.Client, nc)
		api.FailNext(fake.OpCreateNodePool, fake.After, errors.New("connection reset"))

		reconciler := reconcile.AsReconciler(env.Client, lifecycle)
		Eventually(func() string {
			_, _ = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(nc)})
			stored := &karpv1.NodeClaim{}
			Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
			return stored.Status.ProviderID
		}).ShouldNot(BeEmpty())

		Expect(api.Pools()).To(HaveLen(1))
		stored := &karpv1.NodeClaim{}
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
		Expect(stored.Status.ProviderID).To(Equal("vultr://" + api.Pools()[0].Nodes[0].ID))
	})

	It("reports a NodeClaim whose active pool VKE refuses to delete, and removes it once VKE agrees", func() {
		lifecycle := reconcile.AsReconciler(env.Client,
			nodeclaimlifecycle.NewController(env.Clock, env.Client, cloudProvider, recorder, cluster, nodepoolhealth.NewState(), nil))
		collection := garbagecollection.NewController(env.Client, vkePools, env.Clock, recorder)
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
		Eventually(func() string {
			_, _ = lifecycle.Reconcile(ctx, request)
			stored := &karpv1.NodeClaim{}
			Expect(env.Client.Get(ctx, request.NamespacedName, stored)).To(Succeed())
			return stored.Status.ProviderID
		}).ShouldNot(BeEmpty())
		Expect(api.SetRefusesDelete(api.Pools()[0].ID, true)).To(BeTrue())

		// Core's own finalizer keeps the NodeClaim while VKE refuses.
		Expect(env.Client.Delete(ctx, nc)).To(Succeed())
		pass := func() {
			GinkgoHelper()
			_, err := lifecycle.Reconcile(ctx, request)
			Expect(err).ToNot(HaveOccurred())
			ExpectSingletonReconciled(ctx, collection)
		}
		pass()
		Expect(recorder.Calls(garbagecollection.ReasonNodePoolDeletionRefused)).To(Equal(0))
		env.Clock.Step(garbagecollection.RefusedAfter)
		pass()
		Expect(recorder.Calls(garbagecollection.ReasonNodePoolDeletionRefused)).To(Equal(1))
		Expect(env.Client.Get(ctx, request.NamespacedName, &karpv1.NodeClaim{})).To(Succeed())

		Expect(api.SetRefusesDelete(api.Pools()[0].ID, false)).To(BeTrue())
		Eventually(func() bool {
			_, _ = lifecycle.Reconcile(ctx, request)
			return apierrors.IsNotFound(env.Client.Get(ctx, request.NamespacedName, &karpv1.NodeClaim{}))
		}).Should(BeTrue())
		Expect(api.Pools()).To(BeEmpty())
	})

	It("retires a NodeClaim whose instance VKE replaced", func() {
		nc, node := launch(pod("1", "1Gi", nil))
		settle()
		Expect(api.ReplaceNode(api.Pools()[0].ID)).To(BeTrue())

		_, err := cloudProvider.Get(ctx, nc.Status.ProviderID)
		Expect(corecloudprovider.IsNodeClaimNotFoundError(err)).To(BeTrue(), "Get returned %v", err)

		// The old Node object goes with its instance; core then sees a
		// registered NodeClaim that the provider no longer lists.
		ExpectDeleted(ctx, env.Client, node)
		ExpectSingletonReconciled(ctx, nodeclaimgc.NewController(env.Clock, env.Client, cloudProvider))
		terminate(nc)

		// The replacement belongs to no NodeClaim, so garbage collection
		// takes it, and the pool with it.
		Expect(api.Pools()).To(HaveLen(1))
		collection := garbagecollection.NewController(env.Client, vkePools, env.Clock, recorder)
		ExpectSingletonReconciled(ctx, collection)
		env.Clock.Step(garbagecollection.GracePeriod)
		ExpectSingletonReconciled(ctx, collection)
		Expect(api.Pools()).To(BeEmpty())
	})

	It("removes a node and its pool when the NodeClaim expires", func() {
		nodePool.Spec.Template.Spec.ExpireAfter = karpv1.MustParseNillableDuration("1h")
		ExpectApplied(ctx, env.Client, nodePool)
		nc, _ := launch(pod("1", "1Gi", nil))
		settle()

		expiry := expiration.NewController(env.Clock, env.Client, cloudProvider)
		ExpectObjectReconciled(ctx, env.Client, expiry, nc)
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), nc)).To(Succeed())
		Expect(nc.DeletionTimestamp.IsZero()).To(BeTrue(), "expired early")

		env.Clock.Step(2 * time.Hour)
		ExpectObjectReconciled(ctx, env.Client, expiry, nc)
		terminate(nc)
		Expect(api.Pools()).To(BeEmpty())
	})
})
