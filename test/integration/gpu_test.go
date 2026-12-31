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
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/controllers/dynamicresources/deviceallocation"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	"sigs.k8s.io/karpenter/pkg/events"
	"sigs.k8s.io/karpenter/pkg/state/prediction"
	"sigs.k8s.io/karpenter/pkg/state/virtualpods"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const gpuScenario = "../e2e/gpu-scale-up-down"

// gpuPlan is a GPU plan as Vultr lists it: a brand, and no count.
func gpuPlan(id string, vcpu, ramMiB int, hourly float64) vultr.Plan {
	p := plan(id, "vdm", vcpu, ramMiB, hourly)
	p.GPUBrand = "NVIDIA"
	return p
}

// scenarioObjects reads the manifests of the live GPU scenario.
func scenarioObjects(file string) []*unstructured.Unstructured {
	GinkgoHelper()
	return manifestObjects(filepath.Join(gpuScenario, file))
}

// manifestObjects reads the manifests of a live test, so that what is tested
// here is what a live run applies.
func manifestObjects(path string) (out []*unstructured.Unstructured) {
	GinkgoHelper()
	data, err := os.ReadFile(path)
	Expect(err).ToNot(HaveOccurred())
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); errors.Is(err, io.EOF) {
			return out
		} else {
			Expect(err).ToNot(HaveOccurred())
		}
		out = append(out, obj)
	}
}

func scenarioPod(file, name string) *corev1.Pod {
	GinkgoHelper()
	return workloadPod(scenarioObjects(file)[0], name)
}

// workloadPod makes a pod of a Deployment.
func workloadPod(deployment *unstructured.Unstructured, name string) *corev1.Pod {
	GinkgoHelper()
	raw, ok, err := unstructured.NestedMap(deployment.Object, "spec", "template")
	Expect(err).ToNot(HaveOccurred())
	Expect(ok).To(BeTrue())
	template := corev1.PodTemplateSpec{}
	Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &template)).To(Succeed())
	p := workloadPods(name, template, 1)[0]
	// The API server does this on a real cluster: a limit without a request
	// is the request too.
	requests := p.Spec.Containers[0].Resources.Requests
	for name, q := range p.Spec.Containers[0].Resources.Limits {
		if _, ok := requests[name]; !ok {
			requests[name] = q
		}
	}
	return p
}

// hack/e2e/survey-run.py tells from the managed fields whether VKE or
// Karpenter gave a node the value of a label.
var _ = Describe("Who set a node's label", func() {
	It("is the first writer, unless a later one changed the value", func() {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "labelled", Labels: map[string]string{"same": "1", "changed": "1"}}}
		Expect(env.Client.Create(ctx, node, client.FieldOwner("vke"))).To(Succeed())
		// As Karpenter registers a node: a merge patch of the difference.
		stored := node.DeepCopy()
		for _, name := range []string{"same", "changed", "added"} {
			node.Labels[name] = map[string]string{"same": "1"}[name] + map[string]string{"changed": "2", "added": "2"}[name]
		}
		Expect(env.Client.Patch(ctx, node, client.MergeFrom(stored), client.FieldOwner("karpenter"))).To(Succeed())
		owners := map[string]string{}
		for _, entry := range node.ManagedFields {
			fields := map[string]map[string]map[string]any{}
			Expect(json.Unmarshal(entry.FieldsV1.Raw, &fields)).To(Succeed())
			for name := range fields["f:metadata"]["f:labels"] {
				owners[strings.TrimPrefix(name, "f:")] += entry.Manager
			}
		}
		Expect(owners).To(And(HaveKeyWithValue("same", "vke"), HaveKeyWithValue("changed", "karpenter"), HaveKeyWithValue("added", "karpenter")))
	})
})

var _ = Describe("GPU plans", func() {
	// offer puts the provider together again with GPU plans in Vultr's list
	// and these families allowed.
	offer := func(options instancetype.Options) {
		GinkgoHelper()
		options.Region = region
		api.SetPlans(append([]vultr.Plan{
			gpuPlan("vcg-a16-12c-120g-32vram", 12, 122880, 0.942),
			gpuPlan("vcg-a16-6c-60g-16vram", 6, 61440, 0.471),
			gpuPlan("vcg-z9-1c-4g-2vram", 1, 4096, 0.010), // a model the provider does not know
		}, plans...))
		instanceTypes = instancetype.NewProvider(api, options)
		Expect(instanceTypes.RefreshPlans(ctx)).To(Succeed())
		cloudProvider = cloudprovider.New(env.Client, instanceTypes, vkePools, cache.NewUnavailableOfferings(env.Clock, cache.UnavailableOfferingsTTL), region)
		cluster = state.NewCluster(env.Clock, env.Client, cloudProvider)
		prov = provisioning.NewProvisioner(env.Client, events.NewRecorder(&record.FakeRecorder{}), cloudProvider, cluster, env.Clock,
			deviceallocation.NewController(env.Client), virtualpods.NewVirtualPodCache(env.Client), prediction.NewStore(env.Client))
	}
	withGPUs := func() instancetype.Options {
		return instancetype.Options{AllowedPlanTypes: instancetype.DefaultAllowedPlanTypes().Insert("vdm")}
	}

	BeforeEach(func() {
		ExpectDeleted(ctx, env.Client, nodePool)
		e2eClass := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "e2e"}}
		e2eClass.StatusConditions().SetTrue(v1alpha1.ConditionTypeValidationSucceeded)
		ExpectApplied(ctx, env.Client, e2eClass)
		for _, obj := range scenarioObjects("nodepools.yaml") {
			np := &karpv1.NodePool{}
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, np)).To(Succeed())
			np.StatusConditions().SetTrue(karpv1.ConditionTypeValidationSucceeded)
			np.StatusConditions().SetTrue(karpv1.ConditionTypeNodeClassReady)
			ExpectApplied(ctx, env.Client, np)
		}
	})

	It("launches one GPU node for a pod that asks for a GPU, and none for one that does not", func() {
		offer(withGPUs())
		ordinary := scenarioPod("ordinary.yaml", "ordinary")
		provision(ordinary)
		ExpectScheduled(ctx, env.Client, ordinary)
		Expect(poolPlans()).To(Equal([]string{"vc2-2c-4gb"}))

		needsGPU := scenarioPod("workload.yaml", "needs-gpu")
		provision(needsGPU)
		node := ExpectScheduled(ctx, env.Client, needsGPU)
		Expect(poolPlans()).To(ConsistOf("vc2-2c-4gb", "vcg-a16-6c-60g-16vram"))
		Expect(node.Labels).To(HaveKeyWithValue(corev1.LabelInstanceTypeStable, "vcg-a16-6c-60g-16vram"))
		Expect(node.Labels).To(HaveKeyWithValue(v1alpha1.InstanceFamilyLabelKey, "vdm"))
		// Nothing is claimed about VKE's own label on a GPU node, since what
		// VKE sets there has not been observed.
		Expect(node.Labels).ToNot(HaveKey(v1alpha1.VKEGPULabelKey))
		for _, claim := range ExpectNodeClaims(ctx, env.Client) {
			gpus := claim.Status.Capacity[instancetype.ResourceNvidiaGPU]
			if claim.Labels[karpv1.NodePoolLabelKey] == "e2e-gpu" {
				Expect(gpus.Value()).To(Equal(int64(1)))
			} else {
				Expect(gpus.IsZero()).To(BeTrue())
			}
		}
		for _, p := range api.Pools() {
			if p.Plan == "vcg-a16-6c-60g-16vram" {
				Expect(poolTaintKeys(p)).To(ContainElement("nvidia.com/gpu"))
			}
		}
	})

	It("never launches a second GPU node in the live scenario", func() {
		offer(withGPUs())
		first, second := scenarioPod("workload.yaml", "first"), scenarioPod("workload.yaml", "second")
		provision(first, second)
		Expect(scheduled([]*corev1.Pod{first, second})).To(Equal(1))
		Expect(poolPlans()).To(Equal([]string{"vcg-a16-6c-60g-16vram"}))
	})

	It("launches no GPU node while GPU plans are not allowed, as by default", func() {
		offer(instancetype.Options{})
		needsGPU := scenarioPod("workload.yaml", "needs-gpu")
		provision(needsGPU)
		ExpectNotScheduled(ctx, env.Client, needsGPU)
		Expect(api.Pools()).To(BeEmpty())
	})

	It("launches for a pod that selects the plan or the family of a GPU node", func() {
		offer(withGPUs())
		p := scenarioPod("workload.yaml", "selects")
		p.Spec.NodeSelector = map[string]string{v1alpha1.InstanceFamilyLabelKey: "vdm", corev1.LabelInstanceTypeStable: "vcg-a16-6c-60g-16vram"}
		provision(p)
		ExpectScheduled(ctx, env.Client, p)
	})

	It("launches nothing for a pod that selects VKE's own GPU label, whose value on a GPU node is not known", func() {
		offer(withGPUs())
		p := scenarioPod("workload.yaml", "selects")
		p.Spec.NodeSelector = map[string]string{v1alpha1.VKEGPULabelKey: "true"}
		provision(p)
		ExpectNotScheduled(ctx, env.Client, p)
		Expect(api.Pools()).To(BeEmpty())
	})

	It("counts the GPUs a pod asks for", func() {
		offer(withGPUs())
		np := &karpv1.NodePool{}
		Expect(env.Client.Get(ctx, types.NamespacedName{Name: "e2e-gpu"}, np)).To(Succeed())
		np.Spec.Limits = nil
		np.Spec.Template.Spec.Requirements = []karpv1.NodeSelectorRequirementWithMinValues{{
			Key: v1alpha1.InstanceFamilyLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"vdm"},
		}}
		ExpectApplied(ctx, env.Client, np)
		p := scenarioPod("workload.yaml", "two")
		p.Spec.Containers[0].Resources.Requests[instancetype.ResourceNvidiaGPU] = resource.MustParse("2")
		p.Spec.Containers[0].Resources.Limits[instancetype.ResourceNvidiaGPU] = resource.MustParse("2")
		provision(p)
		ExpectScheduled(ctx, env.Client, p)
		Expect(poolPlans()).To(Equal([]string{"vcg-a16-12c-120g-32vram"}))
	})
})
