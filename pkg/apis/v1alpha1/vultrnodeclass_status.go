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
	"github.com/awslabs/operatorpkg/status"
)

const (
	// ConditionTypeValidationSucceeded reports whether the NodeClass's
	// settings were accepted and the VKE cluster is reachable.
	ConditionTypeValidationSucceeded = "ValidationSucceeded"
)

// VultrNodeClassStatus is the observed state of a VultrNodeClass.
type VultrNodeClassStatus struct {
	// ClusterVersion is the Kubernetes version of the VKE cluster as last
	// observed.
	// +optional
	ClusterVersion string `json:"clusterVersion,omitempty"`
	// Region is the Vultr region of the VKE cluster as last observed.
	// +optional
	Region string `json:"region,omitempty"`
	// Conditions contains signals for health and readiness.
	// +optional
	Conditions []status.Condition `json:"conditions,omitempty"`
}

// StatusConditions returns the condition set; Ready is the root condition and
// is true when every dependent condition is true.
func (in *VultrNodeClass) StatusConditions(opts ...status.ForOption) status.ConditionSet {
	return status.NewReadyConditions(ConditionTypeValidationSucceeded).For(in, opts...)
}

func (in *VultrNodeClass) GetConditions() []status.Condition {
	return in.Status.Conditions
}

func (in *VultrNodeClass) SetConditions(conditions []status.Condition) {
	in.Status.Conditions = conditions
}
