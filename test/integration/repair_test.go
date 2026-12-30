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
	"sigs.k8s.io/controller-runtime/pkg/client"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/controllers/disruption"
	"sigs.k8s.io/karpenter/pkg/controllers/node/health"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	coreoptions "sigs.k8s.io/karpenter/pkg/operator/options"
	"sigs.k8s.io/karpenter/pkg/state/cost"
	coretest "sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"
)

// When a node is repaired, and how, is core's logic. These specs show what it
// makes of the provider's repair policies, on nodes that share a VKE pool.
// What VKE itself does with a node that is not Ready is not yet known (O08 in
// the live test plan); the fake does nothing.
var _ = Describe("Node repair", func() {
	const (
		tooEarly = 29 * time.Minute
		due      = 31 * time.Minute
	)

	BeforeEach(func() {
		ctx = coreoptions.ToContext(ctx, coretest.Options(coretest.OptionsFields{FeatureGates: coretest.FeatureGates{NodeRepair: new(true)}}))
		matcher, err := health.NewRepairPolicyMatcher(ctx, shown)
		Expect(err).ToNot(HaveOccurred())
		cluster = state.NewCluster(env.Clock, env.Client, shown, state.WithRepairPolicyMatcher(matcher))
		setUpDisruption()
		// Repair alone, so that nothing else removes a node.
		disruptionCtrl = disruption.NewController(ctx, env.Clock, env.Client, prov, shown, recorder, cluster, queue,
			cost.NewClusterCost(ctx, shown, env.Client),
			disruption.WithMethods(disruption.NewRepair(disruption.MakeConsolidation(env.Clock, cluster, env.Client, prov, shown, recorder, queue))))
	})

	// report sets a condition on a node as of now, in place of any the node has
	// of that type, and tells cluster state.
	report := func(node *corev1.Node, kind corev1.NodeConditionType, status corev1.ConditionStatus) {
		GinkgoHelper()
		node = ExpectExists(ctx, env.Client, node)
		// The API server stamps a node with the real time, in whole seconds.
		if env.Clock.Now().Before(node.CreationTimestamp.Time) {
			env.Clock.SetTime(node.CreationTimestamp.Time)
		}
		conditions := []corev1.NodeCondition{{Type: kind, Status: status, LastTransitionTime: metav1.NewTime(env.Clock.Now())}}
		for _, c := range node.Status.Conditions {
			if c.Type != kind {
				conditions = append(conditions, c)
			}
		}
		node.Status.Conditions = conditions
		ExpectApplied(ctx, env.Client, node)
		ExpectReconcileSucceeded(ctx, nodeState, client.ObjectKeyFromObject(node))
	}

	providerIDs := func() []string {
		var out []string
		for _, nc := range ExpectNodeClaims(ctx, env.Client) {
			out = append(out, nc.Status.ProviderID)
		}
		return out
	}

	DescribeTable("replaces a node that stays unhealthy, once, and leaves the other node of its pool",
		func(status corev1.ConditionStatus) {
			_, broken := launch(pod("1500m", "1Gi", nil))
			_, healthy := launch(pod("1500m", "1Gi", nil))
			settle()
			Expect(api.Pools()).To(HaveLen(1))
			Expect(disrupt()).To(BeNil())

			report(broken, corev1.NodeReady, status)
			env.Clock.Step(tooEarly)
			Expect(disrupt()).To(BeNil())

			env.Clock.Step(due - tooEarly)
			cmd := disrupt()
			Expect(cmd).ToNot(BeNil())
			Expect(cmd.Reason()).To(Equal(karpv1.DisruptionReasonUnhealthy))
			Expect(cmd.Candidates).To(HaveLen(1))
			Expect(cmd.Candidates[0].ProviderID()).To(Equal(broken.Spec.ProviderID))
			Expect(cmd.Replacements).To(HaveLen(1))
			carryOut(cmd)

			Expect(providerIDs()).To(HaveLen(2))
			Expect(providerIDs()).To(ContainElement(healthy.Spec.ProviderID))
			Expect(providerIDs()).ToNot(ContainElement(broken.Spec.ProviderID))
			Expect(api.Pools()).To(HaveLen(1))
			Expect(api.Pools()[0].Nodes).To(HaveLen(2))
			Expect(disrupt()).To(BeNil())
		},
		Entry("when its kubelet says it is not ready", corev1.ConditionFalse),
		Entry("when its kubelet no longer reports", corev1.ConditionUnknown),
	)

	It("leaves alone a node that became ready again, and one short of memory", func() {
		_, recovered := launch(pod("1500m", "1Gi", nil))
		_, short := launch(pod("1500m", "1Gi", nil))
		settle()
		report(recovered, corev1.NodeReady, corev1.ConditionFalse)
		report(short, corev1.NodeMemoryPressure, corev1.ConditionTrue)
		env.Clock.Step(tooEarly)
		report(recovered, corev1.NodeReady, corev1.ConditionTrue)
		env.Clock.Step(due)
		Expect(disrupt()).To(BeNil())
	})

	It("leaves a node that is still joining alone, and replaces it if it never becomes ready", func() {
		_, node := launch(pod("1500m", "1Gi", nil))
		Expect(node.Labels).ToNot(HaveKey(karpv1.NodeInitializedLabelKey))
		report(node, corev1.NodeReady, corev1.ConditionFalse)
		env.Clock.Step(tooEarly)
		Expect(disrupt()).To(BeNil())

		env.Clock.Step(due - tooEarly)
		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Candidates[0].ProviderID()).To(Equal(node.Spec.ProviderID))
	})

	It("gives a pod that must not be disrupted ten minutes, not for ever", func() {
		_, node := launch(coretest.UnschedulablePod(coretest.PodOptions{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{karpv1.DoNotDisruptAnnotationKey: "true"}},
			ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi"),
			}},
		}))
		settle()
		report(node, corev1.NodeReady, corev1.ConditionUnknown)
		env.Clock.Step(due)
		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Candidates[0].TerminationGracePeriod).To(HaveValue(Equal(10 * time.Minute)))
	})

	// What Operations says of core's own rules, so that a new version of core
	// that changes them is noticed.
	It("leaves alone a node annotated do-not-repair", func() {
		_, node := launch(pod("1500m", "1Gi", nil))
		settle()
		node = ExpectExists(ctx, env.Client, node)
		node.Annotations = map[string]string{karpv1.DoNotRepairAnnotationKey: "true"}
		ExpectApplied(ctx, env.Client, node)
		report(node, corev1.NodeReady, corev1.ConditionFalse)
		env.Clock.Step(due)
		Expect(disrupt()).To(BeNil())

		node = ExpectExists(ctx, env.Client, node)
		node.Annotations = nil
		Expect(env.Client.Update(ctx, node)).To(Succeed())
		ExpectReconcileSucceeded(ctx, nodeState, client.ObjectKeyFromObject(node))
		Expect(disrupt()).ToNot(BeNil())
	})

	It("replaces none while more than a fifth of a NodePool's nodes are unhealthy", func() {
		_, first := launch(pod("1500m", "1Gi", nil))
		_, second := launch(pod("1500m", "1Gi", nil))
		settle()
		// A fifth of two nodes, rounded up, is one.
		report(first, corev1.NodeReady, corev1.ConditionFalse)
		report(second, corev1.NodeReady, corev1.ConditionFalse)
		env.Clock.Step(due)
		Expect(disrupt()).To(BeNil())

		report(second, corev1.NodeReady, corev1.ConditionTrue)
		Expect(disrupt()).ToNot(BeNil())
	})

	It("keeps to a disruption budget only if the budget names Unhealthy", func() {
		nodePool.Spec.Disruption.Budgets = []karpv1.Budget{{Nodes: "0", Reasons: []karpv1.DisruptionReason{karpv1.DisruptionReasonUnhealthy}}}
		ExpectApplied(ctx, env.Client, nodePool)
		_, node := launch(pod("1500m", "1Gi", nil))
		settle()
		report(node, corev1.NodeReady, corev1.ConditionFalse)
		env.Clock.Step(due)
		Expect(disrupt()).To(BeNil())

		nodePool.Spec.Disruption.Budgets = []karpv1.Budget{{Nodes: "0"}}
		ExpectApplied(ctx, env.Client, nodePool)
		Expect(disrupt()).ToNot(BeNil())
	})

	It("lets a NodePool's shorter termination grace period cut the ten minutes", func() {
		nodePool.Spec.Template.Spec.TerminationGracePeriod = &metav1.Duration{Duration: 3 * time.Minute}
		ExpectApplied(ctx, env.Client, nodePool)
		_, node := launch(pod("1500m", "1Gi", nil))
		settle()
		report(node, corev1.NodeReady, corev1.ConditionFalse)
		env.Clock.Step(due)
		cmd := disrupt()
		Expect(cmd).ToNot(BeNil())
		Expect(cmd.Candidates[0].TerminationGracePeriod).To(HaveValue(Equal(3 * time.Minute)))
	})
})
