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
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const (
	guidesDir   = "../../docs/guides"
	chartValues = "../../charts/karpenter-provider-vultr/values.yaml"
)

// thirdPartyGroups are the API groups of other projects whose manifests the
// guides show. This suite's API server does not have their kinds.
var thirdPartyGroups = map[string]bool{
	"argoproj.io":              true,
	"external-secrets.io":      true,
	"helm.toolkit.fluxcd.io":   true,
	"keda.sh":                  true,
	"source.toolkit.fluxcd.io": true,
}

var yamlBlock = regexp.MustCompile("(?ms)^```yaml\n(.*?)^```$")

// guideObjects returns every object in the YAML blocks of a guide, in order.
func guideObjects(name string) []*unstructured.Unstructured {
	GinkgoHelper()
	text, err := os.ReadFile(filepath.Join(guidesDir, name))
	Expect(err).ToNot(HaveOccurred())
	var out []*unstructured.Unstructured
	for _, block := range yamlBlock.FindAllSubmatch(text, -1) {
		decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(block[1]), 4096)
		for {
			obj := &unstructured.Unstructured{}
			err := decoder.Decode(obj)
			if errors.Is(err, io.EOF) {
				break
			}
			Expect(err).ToNot(HaveOccurred(), "in %s:\n%s", name, block[1])
			Expect(obj.GetName()).ToNot(BeEmpty(), "%s has an object with no name", name)
			out = append(out, obj)
		}
	}
	return out
}

// guideObject returns the one object of that kind and name, as a typed object.
func guideObject[T client.Object](guide, kind, name string, into T) T {
	GinkgoHelper()
	for _, obj := range guideObjects(guide) {
		if obj.GetKind() == kind && obj.GetName() == name {
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, into)).To(Succeed())
			return into
		}
	}
	Fail(fmt.Sprintf("%s has no %s named %s", guide, kind, name))
	return into
}

// applyGuideNodePool puts a guide's NodePool in place of the suite's own.
func applyGuideNodePool(guide, name string) *karpv1.NodePool {
	GinkgoHelper()
	ExpectDeleted(ctx, env.Client, nodePool)
	np := guideObject(guide, "NodePool", name, &karpv1.NodePool{})
	// Core's readiness controllers, which this suite does not run, set these.
	for _, condition := range []string{karpv1.ConditionTypeValidationSucceeded, karpv1.ConditionTypeNodeClassReady} {
		np.StatusConditions().SetTrue(condition)
	}
	ExpectApplied(ctx, env.Client, np)
	return np
}

// workloadPods makes the pods a workload's controller would, already found
// unschedulable by kube-scheduler.
func workloadPods(name string, template corev1.PodTemplateSpec, n int) []*corev1.Pod {
	pods := make([]*corev1.Pod, n)
	for i := range pods {
		pods[i] = &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", name, i), Namespace: "default",
				Labels: template.Labels, Annotations: template.Annotations},
			Spec: *template.Spec.DeepCopy(),
			Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			}}},
		}
	}
	return pods
}

// guidePods makes the pods of a guide's Deployment or Job.
func guidePods(guide, kind, name string, n int) []*corev1.Pod {
	GinkgoHelper()
	obj := guideObject(guide, kind, name, &unstructured.Unstructured{})
	raw, ok, err := unstructured.NestedMap(obj.Object, "spec", "template")
	Expect(err).ToNot(HaveOccurred())
	Expect(ok).To(BeTrue())
	template := corev1.PodTemplateSpec{}
	Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &template)).To(Succeed())
	return workloadPods(name, template, n)
}

func provision(pods ...*corev1.Pod) {
	GinkgoHelper()
	for _, p := range pods {
		ExpectApplied(ctx, env.Client, p)
	}
	ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, pods...)
}

func scheduled(pods []*corev1.Pod) (n int) {
	GinkgoHelper()
	for _, p := range pods {
		stored := &corev1.Pod{}
		Expect(env.Client.Get(ctx, client.ObjectKeyFromObject(p), stored)).To(Succeed())
		if stored.Spec.NodeName != "" {
			n++
		}
	}
	return n
}

func planOf(p vultr.NodePool) vultr.Plan {
	GinkgoHelper()
	for _, plan := range plans {
		if plan.ID == p.Plan {
			return plan
		}
	}
	Fail("unknown plan " + p.Plan)
	return vultr.Plan{}
}

func poolTaintKeys(p vultr.NodePool) []string {
	var keys []string
	for _, t := range p.Taints {
		keys = append(keys, t.Key)
	}
	return keys
}

// missingValues lists the paths set in a Helm values tree that the chart's
// own values do not have. An empty map in the chart takes any key.
func missingValues(set, chart map[string]any, prefix string) []string {
	var out []string
	for key, value := range set {
		path := prefix + key
		have, ok := chart[key]
		if !ok {
			out = append(out, path)
			continue
		}
		if inner, isMap := value.(map[string]any); isMap {
			haveMap, isMap := have.(map[string]any)
			if !isMap {
				out = append(out, path)
			} else if len(haveMap) > 0 {
				out = append(out, missingValues(inner, haveMap, path+".")...)
			}
		}
	}
	return out
}

// The guides promise manifests that can be applied as written.
var _ = Describe("Guides", func() {
	guides := func() []string {
		GinkgoHelper()
		paths, err := filepath.Glob(filepath.Join(guidesDir, "*.md"))
		Expect(err).ToNot(HaveOccurred())
		var names []string
		for _, p := range paths {
			if filepath.Base(p) != "_index.md" {
				names = append(names, filepath.Base(p))
			}
		}
		Expect(names).ToNot(BeEmpty())
		return names
	}

	It("has manifests the API server accepts, with no unknown field", func() {
		cleanUp()
		for _, guide := range guides() {
			objects := guideObjects(guide)
			Expect(objects).ToNot(BeEmpty(), "%s shows no manifest", guide)
			for _, obj := range objects {
				if thirdPartyGroups[obj.GroupVersionKind().Group] {
					continue
				}
				Expect(env.Client.Create(ctx, obj, client.DryRunAll, client.FieldValidation(metav1.FieldValidationStrict))).
					To(Succeed(), "%s: %s %s", guide, obj.GetKind(), obj.GetName())
			}
		}
	})

	It("has NodePools that follow the guides' own advice", func() {
		names := map[string]string{}
		for _, guide := range guides() {
			for _, obj := range guideObjects(guide) {
				if obj.GetKind() != "NodePool" {
					continue
				}
				np := guideObject(guide, "NodePool", obj.GetName(), &karpv1.NodePool{})
				Expect(names).ToNot(HaveKey(np.Name), "%s and %s both have a NodePool %s", guide, names[np.Name], np.Name)
				names[np.Name] = guide
				Expect(np.RuntimeValidate(ctx)).To(Succeed(), "%s: %s", guide, np.Name)
				Expect(np.Spec.Limits).ToNot(BeEmpty(), "%s: %s has no limits", guide, np.Name)
				Expect(np.Spec.Template.Spec.Requirements).To(ContainElement(onDemand()), "%s: %s does not require on-demand", guide, np.Name)
				ref := np.Spec.Template.Spec.NodeClassRef
				Expect(*ref).To(Equal(karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: "default"}))
			}
		}
		guideObject("first-nodepool.md", "VultrNodeClass", "default", &v1alpha1.VultrNodeClass{})
	})

	It("sets only values the chart has", func() {
		data, err := os.ReadFile(chartValues)
		Expect(err).ToNot(HaveOccurred())
		chart := map[string]any{}
		Expect(utilyaml.Unmarshal(data, &chart)).To(Succeed())
		// The check itself notices a misspelt value.
		Expect(missingValues(map[string]any{"vultr": map[string]any{"clusterId": "x"}}, chart, "")).To(Equal([]string{"vultr.clusterId"}))
		for kind, path := range map[string][]string{
			"Application": {"spec", "source", "helm", "valuesObject"},
			"HelmRelease": {"spec", "values"},
		} {
			obj := guideObject("gitops.md", kind, "karpenter", &unstructured.Unstructured{})
			values, ok, err := unstructured.NestedMap(obj.Object, path...)
			Expect(err).ToNot(HaveOccurred())
			Expect(ok).To(BeTrue(), "%s has no %s", kind, strings.Join(path, "."))
			Expect(missingValues(values, chart, "")).To(BeEmpty(), kind)
		}
	})

	It("first NodePool: puts the three pods on one node of that NodePool", func() {
		np := applyGuideNodePool("first-nodepool.md", "default")
		pods := guidePods("first-nodepool.md", "Deployment", "hello", 3)
		provision(pods...)
		Expect(scheduled(pods)).To(Equal(3))
		Expect(api.Pools()).To(HaveLen(1))
		Expect(api.Pools()[0].Nodes).To(HaveLen(1))
		claims := ExpectNodeClaims(ctx, env.Client)
		Expect(claims).To(HaveLen(1))
		Expect(claims[0].Labels).To(HaveKeyWithValue(karpv1.NodePoolLabelKey, np.Name))
	})

	It("cost bounds: stops at the limits, and launches no node above the size allowed", func() {
		applyGuideNodePool("cost-bounds.md", "bounded")
		var pods []*corev1.Pod
		for i := range 10 {
			p := pod("1500m", "1Gi", nil)
			p.Name = fmt.Sprintf("load-%d", i)
			pods = append(pods, p)
		}
		provision(pods...)
		vcpus := 0
		for _, p := range api.Pools() {
			size := planOf(p).VCPUCount
			Expect(size).To(BeNumerically("<=", 4))
			vcpus += size
		}
		Expect(vcpus).To(BeNumerically(">", 0))
		Expect(vcpus).To(BeNumerically("<=", 12))
		Expect(scheduled(pods)).To(And(BeNumerically(">", 0), BeNumerically("<", 10)))
	})

	It("dedicated nodes: runs the job on a tainted node, and nothing else there", func() {
		applyGuideNodePool("dedicated-nodes.md", "batch")
		job := guidePods("dedicated-nodes.md", "Job", "nightly-report", 1)
		other := pod("100m", "64Mi", nil)
		provision(append([]*corev1.Pod{other}, job...)...)
		Expect(scheduled(job)).To(Equal(1))
		ExpectNotScheduled(ctx, env.Client, other)
		Expect(api.Pools()).To(HaveLen(1))
		Expect(poolTaintKeys(api.Pools()[0])).To(ContainElement("dedicated"))
	})

	It("dedicated nodes: launches for a pod that does not tolerate the startup taint, and keeps that taint off the pool", func() {
		applyGuideNodePool("dedicated-nodes.md", "with-agent")
		provision(pod("1", "1Gi", nil))
		Expect(api.Pools()).To(HaveLen(1))
		Expect(poolTaintKeys(api.Pools()[0])).ToNot(ContainElement("example.com/agent-not-ready"))
		nodeClaims := ExpectNodeClaims(ctx, env.Client)
		Expect(nodeClaims).To(HaveLen(1))
		Expect(nodeClaims[0].Spec.StartupTaints).To(ContainElement(HaveField("Key", "example.com/agent-not-ready")))
	})

	It("workload scaling: launches nodes for the pods the autoscalers add", func() {
		applyGuideNodePool("first-nodepool.md", "default")
		pods := append(guidePods("workload-scaling.md", "Deployment", "web", 4), guidePods("workload-scaling.md", "Deployment", "worker", 2)...)
		provision(pods...)
		Expect(scheduled(pods)).To(Equal(len(pods)))
	})

	It("safe disruption: spreads the service over three nodes", func() {
		np := applyGuideNodePool("safe-disruption.md", "steady")
		pods := guidePods("safe-disruption.md", "Deployment", "shop", 3)
		provision(pods...)
		Expect(scheduled(pods)).To(Equal(3))
		Expect(ExpectNodeClaims(ctx, env.Client)).To(HaveLen(3))
		Expect(np.Spec.Template.Spec.TerminationGracePeriod).ToNot(BeNil())
	})

	It("beside VKE's own pools: launches nothing for a workload kept on ordinary nodes", func() {
		pods := guidePods("beside-vke-node-pools.md", "Deployment", "cluster-service", 2)
		provision(pods...)
		Expect(scheduled(pods)).To(BeZero())
		Expect(api.Pools()).To(BeEmpty())
	})
})
