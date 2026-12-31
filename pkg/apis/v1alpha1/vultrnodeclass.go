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
	"fmt"

	"github.com/mitchellh/hashstructure/v2"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VultrNodeClassSpec holds the settings shared by every node launched from a
// NodePool that references this VultrNodeClass. Cluster-wide settings (the
// VKE cluster id, the API key) are controller options, not NodeClass fields.
type VultrNodeClassSpec struct {
	// Tag is applied to each VKE node pool the provider creates. VKE allows a
	// single tag per pool.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	Tag *string `json:"tag,omitempty"`
	// UserData is extra cloud-init, in plain text, that VKE adds to each
	// node's user data. It runs on first boot only.
	// +kubebuilder:validation:MaxLength=65536
	// +optional
	UserData *string `json:"userData,omitempty"`
	// VPCOnly launches nodes without a public IPv4 address. They still have a
	// public IPv6 address.
	// +optional
	VPCOnly *bool `json:"vpcOnly,omitempty"`
	// PoolReusePremiumPercent is how much more than the cheapest plan that
	// fits, in percent, a node may cost if that lets it join a VKE node pool
	// that exists already. With 0, the default, the cheapest plan is always
	// chosen, even if that takes a new node pool.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	PoolReusePremiumPercent *int32 `json:"poolReusePremiumPercent,omitempty"`
	// Kubelet describes the kubelet settings VKE nodes run with. Karpenter
	// uses it only to estimate allocatable resources: the provider does not
	// configure the kubelet.
	// +optional
	Kubelet *KubeletConfiguration `json:"kubelet,omitempty"`
}

// Hash returns a hash of the settings a node is launched with. A NodeClaim
// whose recorded hash differs from its NodeClass's has drifted. The kubelet
// estimates and the pool reuse premium are left out: they bear on which plan
// is chosen, and changing them does not change any node. An unset
// field and its zero value hash the same, since they launch the same node.
func (in *VultrNodeClass) Hash() string {
	launch := struct {
		Tag      string
		UserData string
		VPCOnly  bool
	}{lo.FromPtr(in.Spec.Tag), lo.FromPtr(in.Spec.UserData), lo.FromPtr(in.Spec.VPCOnly)}
	return fmt.Sprint(lo.Must(hashstructure.Hash(launch, hashstructure.FormatV2, nil)))
}

// KubeletConfiguration is the subset of kubelet settings that affect how much
// of a node's capacity is allocatable to pods.
type KubeletConfiguration struct {
	// MaxPods is the maximum number of pods the kubelet runs on a node.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxPods *int32 `json:"maxPods,omitempty"`
	// KubeReserved is the capacity reserved for Kubernetes system components.
	// +optional
	KubeReserved corev1.ResourceList `json:"kubeReserved,omitempty"`
	// SystemReserved is the capacity reserved for operating system daemons.
	// +optional
	SystemReserved corev1.ResourceList `json:"systemReserved,omitempty"`
	// EvictionHard is the hard eviction thresholds, keyed by signal name
	// (for example "memory.available").
	// +optional
	EvictionHard map[string]string `json:"evictionHard,omitempty"`
}

// VultrNodeClass is the Schema for the VultrNodeClass API.
// +kubebuilder:object:root=true
// +kubebuilder:resource:path=vultrnodeclasses,scope=Cluster,categories=karpenter,shortName={vnc,vncs}
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type==\"Ready\")].status"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type VultrNodeClass struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VultrNodeClassSpec   `json:"spec,omitempty"`
	Status VultrNodeClassStatus `json:"status,omitempty"`
}

// VultrNodeClassList contains a list of VultrNodeClass.
// +kubebuilder:object:root=true
type VultrNodeClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VultrNodeClass `json:"items"`
}
