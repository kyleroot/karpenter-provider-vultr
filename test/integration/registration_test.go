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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	nodeclaimlifecycle "sigs.k8s.io/karpenter/pkg/controllers/nodeclaim/lifecycle"
	"sigs.k8s.io/karpenter/pkg/state/nodepoolhealth"
	coretest "sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	nodetaints "github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/node"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// These specs run core's own NodeClaim lifecycle controller (launch,
// registration, initialization) against a Node shaped as VKE shapes it, with
// the pool's labels and taints, where the other specs use the Node that
// core's test helper derives from the NodeClaim. They cover what the live run
// of 2026-12-22 found: VKE puts a pool's taints back on a node after
// Karpenter has registered it.
var _ = Describe("Registration on VKE", func() {
	var (
		lifecycle reconcile.Reconciler
		repair    *nodetaints.Controller
		dedicated = corev1.Taint{Key: "dedicated", Value: "batch", Effect: corev1.TaintEffectNoSchedule}
		starting  = corev1.Taint{Key: "example.com/starting", Effect: corev1.TaintEffectNoSchedule}
	)

	BeforeEach(func() {
		setUpDisruption()
		lifecycle = reconcile.AsReconciler(env.Client,
			nodeclaimlifecycle.NewController(env.Clock, env.Client, cloudProvider, recorder, cluster, nodepoolhealth.NewState(), nil))
		repair = nodetaints.NewController(env.Client)
	})

	hasTaint := func(taints []corev1.Taint, want corev1.Taint) bool {
		for i := range taints {
			if taints[i].MatchTaint(&want) {
				return true
			}
		}
		return false
	}
	// reconcileClaim runs one pass of core's lifecycle controller and
	// returns the NodeClaim as stored afterwards.
	reconcileClaim := func(nc *karpv1.NodeClaim) *karpv1.NodeClaim {
		GinkgoHelper()
		_, err := lifecycle.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(nc)})
		Expect(err).ToNot(HaveOccurred())
		stored := &karpv1.NodeClaim{}
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
		return stored
	}
	// stored returns the Node as the API server has it.
	stored := func(node *corev1.Node) *corev1.Node {
		GinkgoHelper()
		out := &corev1.Node{}
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(node), out)).To(Succeed())
		return out
	}
	// launchClaim creates a NodeClaim with a lasting taint and a startup
	// taint and lets core launch it, then has VKE's Node join: carrying
	// the pool's labels and taints, ready, with the resources the
	// NodeClaim was promised.
	launchClaim := func() (*karpv1.NodeClaim, vultr.NodePool, *corev1.Node) {
		GinkgoHelper()
		nc := coretest.NodeClaim(karpv1.NodeClaim{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{karpv1.NodePoolLabelKey: nodePool.Name}},
			Spec: karpv1.NodeClaimSpec{
				NodeClassRef:  &karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: nodeClass.Name},
				Requirements:  []karpv1.NodeSelectorRequirementWithMinValues{onDemand()},
				Resources:     karpv1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
				Taints:        []corev1.Taint{dedicated},
				StartupTaints: []corev1.Taint{starting},
			},
		})
		nc.Status = karpv1.NodeClaimStatus{}
		ExpectApplied(ctx, env.Client, nc)
		Eventually(func() string { return reconcileClaim(nc).Status.ProviderID }).ShouldNot(BeEmpty())
		nc = reconcileClaim(nc)

		Expect(api.Pools()).To(HaveLen(1))
		pool := api.Pools()[0]
		node := fake.NodeFor(pool, region)
		node.Status = corev1.NodeStatus{
			Capacity:    nc.Status.Capacity,
			Allocatable: nc.Status.Allocatable,
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		}
		ExpectApplied(ctx, env.Client, node)
		return nc, pool, node
	}

	It("puts the NodeClaim's taints and the unregistered taint on the pool, and no startup taint", func() {
		_, pool, node := launchClaim()
		Expect(fake.PoolTaints(pool)).To(ConsistOf(dedicated, vke.UnregisteredTaint))
		// The API server adds its own not-ready taint to a new Node, so
		// look for the pool's taints rather than for an exact list.
		joined := stored(node).Spec.Taints
		Expect(hasTaint(joined, dedicated)).To(BeTrue())
		Expect(hasTaint(joined, vke.UnregisteredTaint)).To(BeTrue())
		Expect(hasTaint(joined, starting)).To(BeFalse())
	})

	It("gives the node its startup taints at registration, though they are not on the pool", func() {
		nc, _, node := launchClaim()
		nc = reconcileClaim(nc)

		Expect(nc.StatusConditions().Get(karpv1.ConditionTypeRegistered).IsTrue()).To(BeTrue())
		node = stored(node)
		Expect(node.Labels).To(HaveKeyWithValue(karpv1.NodeRegisteredLabelKey, "true"))
		Expect(hasTaint(node.Spec.Taints, starting)).To(BeTrue(), "startup taint missing from %v", node.Spec.Taints)
		Expect(hasTaint(node.Spec.Taints, dedicated)).To(BeTrue())

		// Only then does the provider let pods on.
		Expect(hasTaint(node.Spec.Taints, vke.UnregisteredTaint)).To(BeTrue())
		ExpectObjectReconciled(ctx, env.Client, repair, node)
		node = stored(node)
		Expect(hasTaint(node.Spec.Taints, vke.UnregisteredTaint)).To(BeFalse())
		Expect(hasTaint(node.Spec.Taints, starting)).To(BeTrue())
	})

	It("leaves the unregistered taint alone until core has registered the node", func() {
		_, _, node := launchClaim()
		ExpectObjectReconciled(ctx, env.Client, repair, node)
		Expect(hasTaint(stored(node).Spec.Taints, vke.UnregisteredTaint)).To(BeTrue())
	})

	It("initializes a node although VKE puts the pool's taints back after registration", func() {
		nc, pool, node := launchClaim()
		reconcileClaim(nc)

		// Whatever owns the startup taint removes it, as a DaemonSet would.
		node = stored(node)
		node.Spec.Taints = []corev1.Taint{dedicated}
		Expect(env.Client.Update(ctx, node)).To(Succeed())

		// VKE applies the pool's taints once more.
		node = stored(node)
		Expect(fake.ReapplyPoolTaints(node, pool)).To(BeTrue())
		Expect(env.Client.Update(ctx, node)).To(Succeed())
		node = stored(node)
		Expect(hasTaint(node.Spec.Taints, vke.UnregisteredTaint)).To(BeTrue())
		Expect(hasTaint(node.Spec.Taints, starting)).To(BeFalse(), "a startup taint came back with the pool's taints")

		// Core does not look at the unregistered taint again once a node
		// is registered: on its own it leaves the taint there for good.
		nc = reconcileClaim(nc)
		Expect(hasTaint(stored(node).Spec.Taints, vke.UnregisteredTaint)).To(BeTrue())

		// The provider's controller lifts it, and only it.
		ExpectObjectReconciled(ctx, env.Client, repair, node)
		node = stored(node)
		Expect(node.Spec.Taints).To(ConsistOf(dedicated))

		nc = reconcileClaim(nc)
		Expect(nc.StatusConditions().Get(karpv1.ConditionTypeInitialized).IsTrue()).To(BeTrue(),
			"NodeClaim not initialized: %v", nc.StatusConditions().Get(karpv1.ConditionTypeInitialized))
		Expect(stored(node).Labels).To(HaveKeyWithValue(karpv1.NodeInitializedLabelKey, "true"))
	})
})
