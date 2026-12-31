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

package v1alpha1

import (
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
)

const (
	// Labels that NodePools can select on and that are propagated to nodes.

	// InstanceFamilyLabelKey is the Vultr plan type, for example "vc2" or "vhp".
	InstanceFamilyLabelKey = apis.Group + "/instance-family"
	// InstanceCPULabelKey is the plan's vCPU count.
	InstanceCPULabelKey = apis.Group + "/instance-cpu"
	// InstanceMemoryLabelKey is the plan's memory in MiB.
	InstanceMemoryLabelKey = apis.Group + "/instance-memory"
	// InstanceCPUVendorLabelKey is the plan's CPU vendor, "amd" or "intel".
	InstanceCPUVendorLabelKey = apis.Group + "/instance-cpu-vendor"

	// KubeProxyReadyLabelKey is a label VKE sets to "true" on every node, and
	// that VKE's kube-proxy DaemonSet selects on. Karpenter has to know that
	// its nodes will carry it: it sets aside room on a new node only for the
	// DaemonSets whose node selector it can tell the node will match, and
	// without kube-proxy's share it picks plans too small for their pods.
	KubeProxyReadyLabelKey = "node.kubernetes.io/kube-proxy-ds-ready"

	// Labels VKE itself sets on every node, seen on 2026-12-22 on VKE
	// v1.36.8 with value "false" on vc2 plans in pools that were not
	// VPC-only. On a node of a VPC-only pool private-only-node is "true"
	// (seen 2026-12-31). They are advertised for the same reason as the
	// kube-proxy label, and only with the values that were seen: what a GPU
	// plan gets has not been observed, so there the label is declared absent
	// rather than guessed.

	// VKEGPULabelKey says whether the node has a GPU.
	VKEGPULabelKey = "vke.vultr.com/gpu"
	// VKEPrivateOnlyLabelKey says whether the node has only a private
	// address. VKE's Calico DaemonSets select on it: calico-node-private
	// runs where it is "true", calico-node elsewhere.
	VKEPrivateOnlyLabelKey = "vke.vultr.com/private-only-node"
	// VultrBareMetalLabelKey says whether the node is a bare metal server.
	// The provider offers no bare metal plans.
	VultrBareMetalLabelKey = "vultr.com/baremetal"

	// AnnotationNodeClassHash records the hash of the VultrNodeClass spec a
	// NodeClaim was launched with, for drift detection.
	AnnotationNodeClassHash = apis.Group + "/vultrnodeclass-hash"
)

func init() {
	karpv1.RestrictedLabelDomains = karpv1.RestrictedLabelDomains.Insert(apis.Group)
	karpv1.WellKnownLabels = karpv1.WellKnownLabels.Insert(
		InstanceFamilyLabelKey,
		InstanceCPULabelKey,
		InstanceMemoryLabelKey,
		InstanceCPUVendorLabelKey,
		KubeProxyReadyLabelKey,
		VKEGPULabelKey,
		VKEPrivateOnlyLabelKey,
		VultrBareMetalLabelKey,
	)
}
