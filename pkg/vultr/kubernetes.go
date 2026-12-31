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

package vultr

import (
	"errors"
	"net/http"
)

// Cluster is a VKE cluster.
type Cluster struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Region  string `json:"region"`
	Version string `json:"version"`
	Status  string `json:"status"`
}

// NodePool is a VKE node pool: a group of worker nodes sharing one plan.
type NodePool struct {
	ID           string            `json:"id"`
	DateCreated  string            `json:"date_created"`
	Label        string            `json:"label"`
	Plan         string            `json:"plan"`
	Status       string            `json:"status"`
	NodeQuantity int               `json:"node_quantity"`
	MinNodes     int               `json:"min_nodes"`
	MaxNodes     int               `json:"max_nodes"`
	AutoScaler   bool              `json:"auto_scaler"`
	Tag          string            `json:"tag"`
	VPCOnly      bool              `json:"vpc_only"`
	Labels       map[string]string `json:"labels"`
	Taints       []Taint           `json:"taints"`
	Nodes        []Node            `json:"nodes"`
}

// Node is a worker in a node pool. Its id is the id of the underlying Vultr
// instance.
type Node struct {
	ID          string `json:"id"`
	DateCreated string `json:"date_created"`
	Label       string `json:"label"`
	Status      string `json:"status"`
}

// Taint is a Kubernetes taint VKE applies to a pool's nodes.
type Taint struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

// NodePoolCreate is the body of a node pool creation request.
type NodePoolCreate struct {
	NodeQuantity int               `json:"node_quantity"`
	Label        string            `json:"label"`
	Plan         string            `json:"plan"`
	Tag          string            `json:"tag,omitempty"`
	MinNodes     int               `json:"min_nodes,omitempty"`
	MaxNodes     int               `json:"max_nodes,omitempty"`
	AutoScaler   bool              `json:"auto_scaler"`
	VPCOnly      bool              `json:"vpc_only,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	Taints       []Taint           `json:"taints,omitempty"`
	// UserData is base64-encoded cloud-init.
	UserData string `json:"user_data,omitempty"`
}

// ErrPlanUnavailable reports that a pool could not be created because VKE
// will not launch the plan in the cluster's region.
//
// The API answers 422 "Invalid NodePool plan" for a plan that is out of
// stock in the region, and gives the same answer for a plan that is too
// small for VKE, not offered in the region or unknown (observed 2026-11-30).
// All of them mean the same to the caller: choose another plan.
var ErrPlanUnavailable = errors.New("plan is not available in the region")

const invalidPlanMessage = "Invalid NodePool plan"

// ErrNameTaken reports that a pool could not be created because another pool
// of the cluster has the same label. The API answers 422 "Cannot add NodePool:
// cannot have duplicate node pool labels" (seen live, 2026-12-30).
var ErrNameTaken = errors.New("another node pool has the same label")

const nameTakenMessage = "cannot have duplicate node pool labels"

// ErrNotActive reports that a pool or a node could not be deleted because it
// is still being set up. For a pool the API answers 403 "Cannot close Node
// Pool until it is active" until the pool's status turns from pending to
// active, which took one to five minutes when observed (2026-11-30). A pool
// that is active while a node of it is not gets the same answer worded "until
// all nodes are active" (2026-12-22), and a node that is pending "Cannot close
// node until it is active" (2026-12-26). Deleting again later works.
var ErrNotActive = errors.New("not active yet")

const (
	// poolNotActiveMessage is the part the two wordings share.
	poolNotActiveMessage = "Cannot close Node Pool until "
	nodeNotActiveMessage = "Cannot close node until "
)

// IsNotActive reports whether err means the pool or node is too new to delete.
func IsNotActive(err error) bool {
	return errors.Is(err, ErrNotActive)
}

// IsNameTaken reports whether err means that another pool has the label.
func IsNameTaken(err error) bool {
	return errors.Is(err, ErrNameTaken)
}

// IsPlanUnavailable reports whether err means the plan is out of stock.
func IsPlanUnavailable(err error) bool {
	return errors.Is(err, ErrPlanUnavailable)
}

// IsNotFound reports whether err is a 404 from the API.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}
