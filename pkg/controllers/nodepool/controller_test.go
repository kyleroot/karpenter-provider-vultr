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
package nodepool_test

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"pgregory.net/rapid"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/events"
	"sigs.k8s.io/karpenter/pkg/test"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/nodepool"
)

func pool(group string, labels map[string]string, reqs ...corev1.NodeSelectorRequirement) *karpv1.NodePool {
	np := &karpv1.NodePool{ObjectMeta: metav1.ObjectMeta{Name: "default", UID: "uid-1"}}
	np.Spec.Template.Labels = labels
	np.Spec.Template.Spec.NodeClassRef = &karpv1.NodeClassReference{Group: group, Kind: "VultrNodeClass", Name: "default"}
	for _, r := range reqs {
		np.Spec.Template.Spec.Requirements = append(np.Spec.Template.Spec.Requirements, karpv1.NodeSelectorRequirementWithMinValues{Key: r.Key, Operator: r.Operator, Values: r.Values})
	}
	return np
}

func capacityType(op corev1.NodeSelectorOperator, values ...string) corev1.NodeSelectorRequirement {
	return corev1.NodeSelectorRequirement{Key: karpv1.CapacityTypeLabelKey, Operator: op, Values: values}
}

func TestAllowsOnDemand(t *testing.T) {
	for name, tc := range map[string]struct {
		pool *karpv1.NodePool
		want bool
	}{
		"no requirement":      {pool(apis.Group, nil), true},
		"unrelated":           {pool(apis.Group, nil, corev1.NodeSelectorRequirement{Key: corev1.LabelArchStable, Operator: corev1.NodeSelectorOpIn, Values: []string{"amd64"}}), true},
		"on-demand only":      {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpIn, "on-demand")), true},
		"both":                {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpIn, "on-demand", "spot")), true},
		"spot only":           {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpIn, "spot")), false},
		"not spot":            {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpNotIn, "spot")), true},
		"not on-demand":       {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpNotIn, "on-demand")), false},
		"exists":              {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpExists)), true},
		"does not exist":      {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpDoesNotExist)), false},
		"template label":      {pool(apis.Group, map[string]string{karpv1.CapacityTypeLabelKey: "on-demand"}), true},
		"template label spot": {pool(apis.Group, map[string]string{karpv1.CapacityTypeLabelKey: "spot"}), false},
	} {
		if got := nodepool.AllowsOnDemand(tc.pool); got != tc.want {
			t.Errorf("%s: AllowsOnDemand = %v, want %v", name, got, tc.want)
		}
	}
}

// Property: a NodePool with an In requirement on capacity type allows
// on-demand exactly when "on-demand" is among the values, whatever else it requires.
func TestAllowsOnDemandFollowsTheInRequirement(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		values := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"on-demand", "spot", "reserved"}), 1, 3, rapid.ID[string]).Draw(t, "values")
		reqs := []corev1.NodeSelectorRequirement{capacityType(corev1.NodeSelectorOpIn, values...)}
		if rapid.Bool().Draw(t, "extra requirement") {
			reqs = append(reqs, corev1.NodeSelectorRequirement{Key: corev1.LabelArchStable, Operator: corev1.NodeSelectorOpIn, Values: []string{"amd64"}})
		}
		if rapid.Bool().Draw(t, "reverse") {
			reqs[0], reqs[len(reqs)-1] = reqs[len(reqs)-1], reqs[0]
		}
		want := false
		for _, v := range values {
			want = want || v == "on-demand"
		}
		if got := nodepool.AllowsOnDemand(pool(apis.Group, nil, reqs...)); got != want {
			t.Fatalf("AllowsOnDemand = %v with values %v, want %v", got, values, want)
		}
	})
}

// stock answers for every NodePool.
type stock struct {
	why   string
	err   error
	asked int
}

func (s *stock) NoPlanAvailable(context.Context, *karpv1.NodePool) (string, error) {
	s.asked++
	return s.why, s.err
}

func TestWarnsWhenNoPlanIsAvailable(t *testing.T) {
	failed := errors.New("failed")
	for name, tc := range map[string]struct {
		pool  *karpv1.NodePool
		stock stock
		warns int
		err   error
	}{
		"a plan is there":      {pool(apis.Group, nil), stock{}, 0, nil},
		"none is there":        {pool(apis.Group, nil), stock{why: "none"}, 1, nil},
		"not known":            {pool(apis.Group, nil), stock{err: failed}, 0, failed},
		"spot only is said so": {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpIn, "spot")), stock{why: "none"}, 0, nil},
		"another provider":     {pool("karpenter.k8s.aws", nil), stock{why: "none"}, 0, nil},
	} {
		recorder := test.NewEventRecorder()
		if _, err := nodepool.NewController(recorder, &tc.stock).Reconcile(context.Background(), tc.pool); !errors.Is(err, tc.err) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.err)
		}
		if got := recorder.Calls(nodepool.ReasonNoPlanAvailable); got != tc.warns {
			t.Errorf("%s: %d warnings, want %d", name, got, tc.warns)
		}
	}
}

// Through core's recorder, a NodePool that is looked at every minute is not
// warned of every minute.
func TestTheWarningIsNotRepeatedAtEachLook(t *testing.T) {
	sent := record.NewFakeRecorder(100)
	c := nodepool.NewController(events.NewRecorder(sent), &stock{why: "none"})
	for range 5 {
		if _, err := c.Reconcile(context.Background(), pool(apis.Group, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent.Events) != 1 {
		t.Errorf("%d events, want 1", len(sent.Events))
	}
}

func TestWarnsOnlyVultrNodePoolsWithoutOnDemand(t *testing.T) {
	for name, tc := range map[string]struct {
		pool  *karpv1.NodePool
		warns int
	}{
		"spot only":        {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpIn, "spot")), 1},
		"no requirement":   {pool(apis.Group, nil), 0},
		"on-demand":        {pool(apis.Group, nil, capacityType(corev1.NodeSelectorOpIn, "on-demand")), 0},
		"another provider": {pool("karpenter.k8s.aws", nil, capacityType(corev1.NodeSelectorOpIn, "spot")), 0},
		"no node class":    {&karpv1.NodePool{}, 0},
	} {
		recorder := test.NewEventRecorder()
		result, err := nodepool.NewController(recorder, &stock{}).Reconcile(context.Background(), tc.pool)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := recorder.Calls(nodepool.ReasonOnDemandNotAllowed); got != tc.warns {
			t.Errorf("%s: %d warnings, want %d", name, got, tc.warns)
		}
		if nodepool.UsesVultr(tc.pool) && result.RequeueAfter != nodepool.RecheckAfter {
			t.Errorf("%s: requeue after %v, want %v", name, result.RequeueAfter, nodepool.RecheckAfter)
		}
	}
}
