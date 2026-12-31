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

// Package instance defines how the provider launches, finds and removes the
// machines behind NodeClaims, independently of how a backend does it.
package instance

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// ProviderIDPrefix is the scheme the Vultr cloud controller manager gives
// every node's provider id.
const ProviderIDPrefix = "vultr://"

// ProviderID returns the provider id of the instance with the given id.
func ProviderID(instanceID string) string {
	return ProviderIDPrefix + instanceID
}

// ParseProviderID returns the instance id in a provider id.
func ParseProviderID(providerID string) (string, error) {
	id, ok := strings.CutPrefix(providerID, ProviderIDPrefix)
	if !ok || id == "" || strings.ContainsAny(id, "/ ") {
		return "", fmt.Errorf("provider id %q is not of the form %s<instance-id>", providerID, ProviderIDPrefix)
	}
	return id, nil
}

// Instance is a machine launched for a NodeClaim.
type Instance struct {
	// ID is the Vultr instance id, the part of the provider id after the
	// scheme.
	ID string
	// PoolID is the VKE node pool that holds the instance.
	PoolID string
	// Plan is the Vultr plan the instance runs on.
	Plan string
	// NodeClaimName and NodeClaimUID identify the NodeClaim the instance
	// was launched for. They and NodePoolName are empty where a backend
	// does not know: Get and List may leave them out.
	NodeClaimName string
	NodeClaimUID  string
	// NodePoolName is the Karpenter NodePool the NodeClaim belongs to.
	NodePoolName string
	// NodeClassHash is the VultrNodeClass hash recorded when the backing
	// pool was created, if known.
	NodeClassHash string
	// VPCOnly reports that the instance has no public IPv4 address.
	VPCOnly bool
	// Deleting reports that the instance is on its way out.
	Deleting bool
	// Altered describes how the backing pool no longer has the shape the
	// provider gave it, for example because someone turned its autoscaler
	// on. It is empty when the pool is as the provider wants it.
	Altered string
}

// CreateRequest describes the instance to launch for a NodeClaim.
type CreateRequest struct {
	NodeClaimName string
	NodeClaimUID  string
	NodePoolName  string
	Plan          string
	// Tag, UserData (plain text), VPCOnly and NodeClassHash come from the
	// NodeClass.
	Tag           string
	UserData      string
	VPCOnly       bool
	NodeClassHash string
	// Taints are the NodeClaim's lasting taints.
	Taints []corev1.Taint
	// GrowOnly launches the instance only if that takes no new node pool.
	GrowOnly bool
}

var (
	// ErrNotFound reports that no instance exists for the NodeClaim or id.
	ErrNotFound = errors.New("instance not found")
	// ErrPending reports that the instance has been requested but has no
	// id yet. Create can be called again to pick it up.
	ErrPending = errors.New("instance is still being provisioned")
	// ErrQuotaExceeded reports that the cluster cannot hold another node
	// pool. It is not a capacity problem of any one plan.
	ErrQuotaExceeded = errors.New("node pool quota reached")
	// ErrInsufficientCapacity reports that the plan cannot be had now: it was
	// refused, or a node of it was asked for and did not come. The provider
	// has marked it as one to avoid for a while.
	ErrInsufficientCapacity = errors.New("insufficient capacity for the plan")
	// ErrNoPoolToGrow reports that a request with GrowOnly would have taken
	// a new node pool. Nothing was launched.
	ErrNoPoolToGrow = errors.New("no node pool of the plan can be grown")
)

// Provider launches, finds and removes instances. Every method is safe to
// repeat: a call that failed or whose result was lost can be made again.
type Provider interface {
	// Create launches the instance for a NodeClaim, or returns the one
	// already launched for it. Its Plan may differ from the request's when
	// an earlier call launched it.
	Create(ctx context.Context, req CreateRequest) (*Instance, error)
	// Growable says for which of the plans an instance like the one the
	// request describes could be had by growing a node pool. The request's
	// own plan is ignored.
	Growable(ctx context.Context, req CreateRequest, plans []string) (map[string]bool, error)
	// Get returns the instance with the given id, or ErrNotFound.
	Get(ctx context.Context, instanceID string) (*Instance, error)
	// List returns every instance the provider launched that has an id.
	List(ctx context.Context) ([]*Instance, error)
	// Delete removes what was launched for the NodeClaim with the given
	// uid, or failing that the owned instance with the given id. It
	// returns nil while removal is under way and ErrNotFound once nothing
	// is left.
	Delete(ctx context.Context, nodeClaimUID, instanceID string) error
}
