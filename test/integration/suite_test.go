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

// Package integration_test runs Karpenter's real scheduler and provisioner
// against this provider, with a real API server (envtest) and the in-memory
// fake of the Vultr API. It checks that what the provider tells Karpenter
// about plans is something Karpenter can schedule with.
//
// The suite needs the envtest binaries; without KUBEBUILDER_ASSETS it is
// skipped. `make test` sets it up.
package integration_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/tools/record"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	coreapis "sigs.k8s.io/karpenter/pkg/apis"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/controllers/dynamicresources/deviceallocation"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	"sigs.k8s.io/karpenter/pkg/events"
	coreoptions "sigs.k8s.io/karpenter/pkg/operator/options"
	"sigs.k8s.io/karpenter/pkg/state/prediction"
	"sigs.k8s.io/karpenter/pkg/state/virtualpods"
	coretest "sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"
	. "sigs.k8s.io/karpenter/pkg/utils/testing"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const region = "ewr"

var (
	ctx           context.Context
	env           *coretest.Environment
	api           *fake.API
	instanceTypes *instancetype.Provider
	vkePools      *vke.Provider
	unavailable   *cache.UnavailableOfferings
	cloudProvider *cloudprovider.CloudProvider
	// shown is what Karpenter's own controllers are given.
	shown     corecloudprovider.CloudProvider
	cluster   *state.Cluster
	prov      *provisioning.Provisioner
	nodeClass *v1alpha1.VultrNodeClass
	nodePool  *karpv1.NodePool
)

// instantClock is the suite's clock, on which waiting takes no real time.
type instantClock struct{ *clocktesting.FakeClock }

func (c instantClock) After(d time.Duration) <-chan time.Time {
	c.Step(d)
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

func TestIntegration(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run `make test` to run the integration suite")
	}
	ctx = TestContextWithLogger(t)
	RegisterFailHandler(Fail)
	RunSpecs(t, "Provisioning on VKE")
}

func plan(id, family string, vcpu, ramMiB int, hourly float64) vultr.Plan {
	return vultr.Plan{ID: id, VCPUCount: vcpu, RAM: ramMiB, Disk: 80, Type: family, HourlyCost: hourly,
		DeployOnDemand: true, StorageType: "local_storage", Locations: []string{region}, CPUVendor: "AMD"}
}

var plans = []vultr.Plan{
	plan("vc2-2c-4gb", "vc2", 2, 4096, 0.030),
	plan("vc2-4c-8gb", "vc2", 4, 8192, 0.060),
	plan("vc2-8c-32gb", "vc2", 8, 32768, 0.240),
	plan("vhp-2c-4gb-amd", "vhp", 2, 4096, 0.036),
	plan("vhp-4c-8gb-amd", "vhp", 4, 8192, 0.071),
	// Never eligible: too small, and a family that is off by default.
	plan("vc2-1c-1gb", "vc2", 1, 1024, 0.007),
	plan("vx1-g-2c-8g", "vx1", 2, 8192, 0.060),
}

var _ = BeforeSuite(func() {
	env = coretest.NewEnvironment(coretest.WithCRDs(coreapis.CRDs...), coretest.WithCRDs(apis.CRDs...),
		coretest.WithFieldIndexers(coretest.NodeProviderIDFieldIndexer(ctx)))
	ctx = coreoptions.ToContext(ctx, coretest.Options())
})

var _ = AfterSuite(func() {
	Expect(env.Stop()).To(Succeed())
})

var _ = BeforeEach(func() {
	ctx = coreoptions.ToContext(ctx, coretest.Options())
	api = fake.NewAPI()
	api.SetRegion(region)
	api.SetPlans(plans)
	instanceTypes = instancetype.NewProvider(api, instancetype.Options{Region: region})
	Expect(instanceTypes.RefreshPlans(ctx)).To(Succeed())
	unavailable = cache.NewUnavailableOfferings(env.Clock, cache.UnavailableOfferingsTTL)
	vkePools = vke.NewProvider(api, vke.NewCluster(env.Client), instantClock{env.Clock}, unavailable, vke.Options{
		ClusterID: fake.ClusterID, NodeWait: time.Nanosecond, NodePoll: time.Nanosecond, Gather: time.Nanosecond, LeaveAlone: time.Nanosecond,
	})
	cloudProvider = cloudprovider.New(env.Client, instanceTypes, vkePools, unavailable, region)
	shown = cloudprovider.ShowReusePrices(cloudProvider, cloudProvider)
	cluster = state.NewCluster(env.Clock, env.Client, shown)
	prov = provisioning.NewProvisioner(env.Client, events.NewRecorder(&record.FakeRecorder{}), shown, cluster, env.Clock,
		deviceallocation.NewController(env.Client), virtualpods.NewVirtualPodCache(env.Client), prediction.NewStore(env.Client))

	nodeClass = &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	nodeClass.StatusConditions().SetTrue(v1alpha1.ConditionTypeValidationSucceeded)
	nodePool = coretest.NodePool(karpv1.NodePool{Spec: karpv1.NodePoolSpec{Template: karpv1.NodeClaimTemplate{Spec: karpv1.NodeClaimTemplateSpec{
		NodeClassRef: &karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: nodeClass.Name},
	}}}})
	ExpectApplied(ctx, env.Client, nodeClass, nodePool)
})

var _ = AfterEach(func() {
	cleanUp()
	cluster.Reset()
})

// cleanUp removes every object a spec created. Core's helper does not know
// about VultrNodeClasses, so those are removed here.
func cleanUp() {
	GinkgoHelper()
	ExpectCleanedUp(ctx, env.Client)
	Expect(env.Client.DeleteAllOf(ctx, &v1alpha1.VultrNodeClass{})).To(Succeed())
	Eventually(func(g Gomega) {
		list := &v1alpha1.VultrNodeClassList{}
		g.Expect(env.Client.List(ctx, list)).To(Succeed())
		g.Expect(list.Items).To(BeEmpty())
	}).Should(Succeed())
}

func pod(cpu, memory string, nodeSelector map[string]string) *corev1.Pod {
	return coretest.UnschedulablePod(coretest.PodOptions{
		NodeSelector: nodeSelector,
		ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(memory),
		}},
	})
}

func poolPlans() []string {
	var out []string
	for _, p := range api.Pools() {
		out = append(out, p.Plan)
	}
	return out
}

var _ = Describe("Published manifests", func() {
	It("accepts the example NodeClass and NodePool as the API server validates them", func() {
		// BeforeEach applied objects named "default" too; clear them first.
		cleanUp()
		data, err := os.ReadFile("../../examples/default.yaml")
		Expect(err).ToNot(HaveOccurred())
		decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		kinds := []string{}
		for {
			obj := &unstructured.Unstructured{}
			if err := decoder.Decode(obj); err != nil {
				Expect(err).To(Equal(io.EOF))
				break
			}
			if obj.GetKind() == "" {
				continue
			}
			Expect(env.Client.Create(ctx, obj)).To(Succeed(), "creating %s %s", obj.GetKind(), obj.GetName())
			kinds = append(kinds, obj.GetKind())
		}
		Expect(kinds).To(ConsistOf("VultrNodeClass", "NodePool"))
	})

	It("accepts a NodeClass with every field set", func() {
		tag, userData, vpcOnly, maxPods, premium := "team-a", "#cloud-config\npackages: [htop]\n", true, int32(60), int32(100)
		full := &v1alpha1.VultrNodeClass{
			ObjectMeta: metav1.ObjectMeta{Name: "full"},
			Spec: v1alpha1.VultrNodeClassSpec{
				Tag: &tag, UserData: &userData, VPCOnly: &vpcOnly, PoolReusePremiumPercent: &premium,
				Kubelet: &v1alpha1.KubeletConfiguration{
					MaxPods:        &maxPods,
					KubeReserved:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
					SystemReserved: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("200Mi")},
					EvictionHard:   map[string]string{"memory.available": "5%"},
				},
			},
		}
		Expect(env.Client.Create(ctx, full)).To(Succeed())
		stored := &v1alpha1.VultrNodeClass{}
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(full), stored)).To(Succeed())
		Expect(stored.Spec).To(Equal(full.Spec))
		Expect(stored.Hash()).To(Equal(full.Hash()))
	})

	It("refuses a pool reuse premium outside 0 to 100", func() {
		for _, percent := range []int32{-1, 101} {
			nc := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "premium"}, Spec: v1alpha1.VultrNodeClassSpec{PoolReusePremiumPercent: &percent}}
			Expect(env.Client.Create(ctx, nc)).To(MatchError(ContainSubstring("poolReusePremiumPercent")))
		}
	})
})

var _ = Describe("Provisioning", func() {
	It("offers Karpenter only the eligible plans", func() {
		types, err := cloudProvider.GetInstanceTypes(ctx, nodePool)
		Expect(err).ToNot(HaveOccurred())
		names := []string{}
		for _, it := range types {
			names = append(names, it.Name)
		}
		Expect(names).To(ConsistOf("vc2-2c-4gb", "vc2-4c-8gb", "vc2-8c-32gb", "vhp-2c-4gb-amd", "vhp-4c-8gb-amd"))
	})

	It("launches the cheapest plan that fits a pending pod, as a node pool of one", func() {
		p := pod("1", "1Gi", nil)
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		node := ExpectScheduled(ctx, env.Client, p)

		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))
		created := api.Pools()[0]
		Expect(created.NodeQuantity).To(Equal(1))
		Expect(created.AutoScaler).To(BeFalse())
		Expect(created.Labels).To(HaveKeyWithValue(vke.LabelManaged, vke.ManagedShared))

		Expect(node.Spec.ProviderID).To(Equal("vultr://" + created.Nodes[0].ID))
		Expect(node.Labels).To(HaveKeyWithValue(corev1.LabelInstanceTypeStable, "vc2-2c-4gb"))
		Expect(node.Labels).To(HaveKeyWithValue(corev1.LabelTopologyZone, region))
		Expect(node.Labels).To(HaveKeyWithValue(corev1.LabelTopologyRegion, region))
		Expect(node.Labels).To(HaveKeyWithValue(karpv1.CapacityTypeLabelKey, karpv1.CapacityTypeOnDemand))
		Expect(node.Labels).To(HaveKeyWithValue(karpv1.NodePoolLabelKey, nodePool.Name))
		Expect(node.Labels).To(HaveKeyWithValue(v1alpha1.InstanceFamilyLabelKey, "vc2"))

		nodeClaims := &karpv1.NodeClaimList{}
		Expect(env.Client.List(ctx, nodeClaims)).To(Succeed())
		Expect(nodeClaims.Items).To(HaveLen(1))
		Expect(nodeClaims.Items[0].Status.ProviderID).To(Equal(node.Spec.ProviderID))
		Expect(nodeClaims.Items[0].Annotations).To(HaveKeyWithValue(v1alpha1.AnnotationNodeClassHash, nodeClass.Hash()))
	})

	It("grows the node pool of a plan for the next node of that plan, and creates one for another plan", func() {
		first, second := pod("1500m", "1Gi", nil), pod("1500m", "1Gi", nil)
		for _, p := range []*corev1.Pod{first, second} {
			ExpectApplied(ctx, env.Client, p)
			ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		}
		Expect(ExpectScheduled(ctx, env.Client, first).Name).ToNot(Equal(ExpectScheduled(ctx, env.Client, second).Name))
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))
		Expect(api.Pools()[0].NodeQuantity).To(Equal(2))
		Expect(api.Calls(fake.OpCreateNodePool)).To(Equal(1))

		third := pod("6", "8Gi", nil)
		ExpectApplied(ctx, env.Client, third)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, third)
		ExpectScheduled(ctx, env.Client, third)
		Expect(poolPlans()).To(ConsistOf("vc2-2c-4gb", "vc2-8c-32gb"))
	})

	It("launches a bigger plan for a bigger pod", func() {
		p := pod("6", "8Gi", nil)
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		ExpectScheduled(ctx, env.Client, p)
		Expect(poolPlans()).To(Equal([]string{"vc2-8c-32gb"}))
	})

	It("packs pods that fit together onto one node", func() {
		a, b := pod("1500m", "2Gi", nil), pod("1500m", "2Gi", nil)
		ExpectApplied(ctx, env.Client, a, b)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, a, b)
		Expect(ExpectScheduled(ctx, env.Client, a).Name).To(Equal(ExpectScheduled(ctx, env.Client, b).Name))
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
	})

	It("honours a node selector on the provider's plan-family label", func() {
		p := pod("1", "1Gi", map[string]string{v1alpha1.InstanceFamilyLabelKey: "vhp"})
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		ExpectScheduled(ctx, env.Client, p)
		Expect(poolPlans()).To(Equal([]string{"vhp-2c-4gb-amd"}))
	})

	It("treats the region as the zone", func() {
		here := pod("1", "1Gi", map[string]string{corev1.LabelTopologyZone: region})
		elsewhere := pod("1", "1Gi", map[string]string{corev1.LabelTopologyZone: "ams"})
		ExpectApplied(ctx, env.Client, here, elsewhere)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, here, elsewhere)
		ExpectScheduled(ctx, env.Client, here)
		ExpectNotScheduled(ctx, env.Client, elsewhere)
		Expect(poolPlans()).To(HaveLen(1))
	})

	It("skips plans that are out of stock in the region", func() {
		api.SetAvailable(region, []string{"vc2-4c-8gb", "vc2-8c-32gb"})
		Expect(instanceTypes.RefreshAvailability(ctx)).To(Succeed())
		p := pod("1", "1Gi", nil)
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		ExpectScheduled(ctx, env.Client, p)
		Expect(poolPlans()).To(Equal([]string{"vc2-4c-8gb"}))
	})

	It("launches nothing for a pod no plan can hold", func() {
		p := pod("64", "1Gi", nil)
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		ExpectNotScheduled(ctx, env.Client, p)
		Expect(api.Pools()).To(BeEmpty())
	})

	It("respects NodePool requirements on instance type", func() {
		nodePool.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{{
			Key: corev1.LabelInstanceTypeStable, Operator: corev1.NodeSelectorOpIn, Values: []string{"vhp-4c-8gb-amd"},
		}}
		ExpectApplied(ctx, env.Client, nodePool)
		p := pod("1", "1Gi", nil)
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, p)
		ExpectScheduled(ctx, env.Client, p)
		Expect(poolPlans()).To(Equal([]string{"vhp-4c-8gb-amd"}))
	})
})
