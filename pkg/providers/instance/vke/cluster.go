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

package vke

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
)

type kubeCluster struct{ reader client.Reader }

// NewCluster returns the Cluster behind a Kubernetes client. The client must
// read from the API server, as a manager's GetAPIReader does, and not from a
// cache.
func NewCluster(reader client.Reader) Cluster {
	return kubeCluster{reader}
}

func (k kubeCluster) Snapshot(ctx context.Context) (Snapshot, error) {
	// Nodes first: a node is registered only once its NodeClaim has the
	// instance id, so a NodeClaim that goes in between leaves its node
	// known as registered.
	nodes := &corev1.NodeList{}
	if err := k.reader.List(ctx, nodes, client.MatchingLabels{karpv1.NodeRegisteredLabelKey: "true"}); err != nil {
		return Snapshot{}, err
	}
	claims := &karpv1.NodeClaimList{}
	if err := k.reader.List(ctx, claims); err != nil {
		return Snapshot{}, err
	}
	out := Snapshot{Registered: make(map[string]bool, len(nodes.Items)), Claims: make([]Claim, 0, len(claims.Items))}
	for i := range nodes.Items {
		if id, err := instance.ParseProviderID(nodes.Items[i].Spec.ProviderID); err == nil {
			out.Registered[id] = true
		}
	}
	for i := range claims.Items {
		c := &claims.Items[i]
		// Without a provider id, or with one that is not Vultr's, there
		// is no instance to name.
		id, _ := instance.ParseProviderID(c.Status.ProviderID)
		out.Claims = append(out.Claims, Claim{
			Name: c.Name, UID: string(c.UID), NodePool: c.Labels[karpv1.NodePoolLabelKey], InstanceID: id, Deleting: !c.DeletionTimestamp.IsZero(),
		})
	}
	return out, nil
}
