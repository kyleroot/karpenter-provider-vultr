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

package fake

import (
	"maps"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// KubeProxyReadyLabel is a label VKE sets on every node, and which its
// kube-proxy DaemonSet selects on.
const KubeProxyReadyLabel = "node.kubernetes.io/kube-proxy-ds-ready"

// NodeFor returns the Node that VKE registers for a pool's first node, as
// far as the live runs of 2026-11-30 and 2026-12-22 showed: named after the
// pool's node, with
// the instance id as provider id, the pool's labels copied onto it beside
// VKE's own, and the pool's taints. VKE sets the region but no zone label.
// It returns nil for a pool that has no node yet.
//
// The fake API serves only the Vultr side. Tests that need the Kubernetes
// side of what VKE does create this Node themselves.
func NodeFor(pool vultr.NodePool, region string) *corev1.Node {
	if len(pool.Nodes) == 0 {
		return nil
	}
	labels := maps.Clone(pool.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[corev1.LabelHostname] = pool.Nodes[0].Label
	labels[corev1.LabelInstanceTypeStable] = pool.Plan
	labels[corev1.LabelTopologyRegion] = region
	labels[KubeProxyReadyLabel] = "true"
	// Seen on 2026-12-22 on vc2 plans, and private-only-node=true on
	// 2026-12-31 in a VPC-only pool. What a GPU plan gets has not been
	// observed; the fake gives every plan the value that was seen.
	labels["vke.vultr.com/gpu"] = "false"
	labels["vke.vultr.com/private-only-node"] = strconv.FormatBool(pool.VPCOnly)
	labels["vultr.com/baremetal"] = "false"
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: pool.Nodes[0].Label, Labels: labels},
		Spec: corev1.NodeSpec{
			ProviderID: "vultr://" + pool.Nodes[0].ID,
			Taints:     PoolTaints(pool),
		},
	}
}

// PoolTaints returns a pool's taints as Kubernetes taints.
func PoolTaints(pool vultr.NodePool) []corev1.Taint {
	out := make([]corev1.Taint, 0, len(pool.Taints))
	for _, t := range pool.Taints {
		out = append(out, corev1.Taint{Key: t.Key, Value: t.Value, Effect: corev1.TaintEffect(t.Effect)})
	}
	return out
}

// ReapplyPoolTaints does to a Node what VKE does some seconds after the
// node has joined (13 to 40 seconds, seen live on 2026-12-22): it puts back
// each of the pool's taints that the node no longer carries. While a pool
// grows, VKE does it to every node of the pool, about once a minute until the
// new node has joined (seen live on 2026-12-26). The node's other
// taints are left alone here; whether VKE ever removes a taint that is not
// on the pool has not been observed. It reports whether the node changed.
func ReapplyPoolTaints(node *corev1.Node, pool vultr.NodePool) bool {
	changed := false
	for _, taint := range PoolTaints(pool) {
		present := false
		for i := range node.Spec.Taints {
			if node.Spec.Taints[i].MatchTaint(&taint) {
				present = true
				break
			}
		}
		if !present {
			node.Spec.Taints = append(node.Spec.Taints, taint)
			changed = true
		}
	}
	return changed
}
