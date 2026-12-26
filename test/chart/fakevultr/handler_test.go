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

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const testKey = "dummy-key"

// serve starts the fake over TLS and returns the provider's own client for
// it, the server, and the fake's log.
func serve(t testing.TB, api vultr.API, key string) (*vultr.Client, *httptest.Server, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	srv := httptest.NewTLSServer(NewHandler(api, testKey, log.New(out, "", 0)))
	t.Cleanup(srv.Close)
	return vultr.NewClient(key, vultr.WithBaseURL(srv.URL+"/v2"), vultr.WithHTTPClient(srv.Client()),
		vultr.WithBackoff(func(int) time.Duration { return 0 }), vultr.WithRateLimit(1e6, 1e6)), srv, out
}

func TestServesTheRecordedPlans(t *testing.T) {
	api, err := newAPI("../../../pkg/vultr/testdata/plans.json")
	if err != nil {
		t.Fatal(err)
	}
	client, _, _ := serve(t, api, testKey)
	plans, err := client.ListPlans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := api.ListPlans(context.Background())
	if len(plans) == 0 || !reflect.DeepEqual(plans, want) {
		t.Errorf("got %d plans, want the %d recorded ones unchanged", len(plans), len(want))
	}
	available, err := client.ListAvailablePlans(context.Background(), "ewr")
	if err != nil || len(available) != len(plans) {
		t.Errorf("available = %v, %v", available, err)
	}
	if _, err := newAPI("no-such-file"); err == nil {
		t.Error("a missing plans file was accepted")
	}
}

func TestTheKeyIsCheckedAndNeverLogged(t *testing.T) {
	for _, key := range []string{"another-key", ""} {
		client, _, out := serve(t, fake.NewAPI(), key)
		_, err := client.GetCluster(context.Background(), fake.ClusterID)
		var apiErr *vultr.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
			t.Errorf("key %q: %v, want 401", key, err)
		}
		if key != "" && strings.Contains(out.String(), key) {
			t.Errorf("the log holds the key: %s", out)
		}
	}
}

func TestUnknownRequestsFailLoudly(t *testing.T) {
	_, srv, out := serve(t, fake.NewAPI(), testKey)
	for _, c := range []struct{ method, path string }{
		{"GET", "/v2/instances"},
		{"GET", "/v2/kubernetes/clusters"},
		{"PUT", "/v2/kubernetes/clusters/cluster-1/node-pools/pool-1"},
		{"POST", "/v2/kubernetes/clusters/cluster-1/node-pools/pool-1/nodes/node-1/recycle"},
		{"GET", "/plans"},
		{"GET", "/v2/plans?type=vc2"},
	} {
		out.Reset()
		req, _ := http.NewRequest(c.method, srv.URL+c.path, nil)
		req.Header.Set("Authorization", "Bearer "+testKey)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(out.String(), "UNKNOWN "+c.method) {
			t.Errorf("%s %s: %d, log %q", c.method, c.path, resp.StatusCode, out)
		}
	}
}

func TestErrorsKeepTheirMeaning(t *testing.T) {
	api := fake.NewAPI()
	api.SetOutOfStock("gone", true)
	api.ActiveDelay = 1
	client, _, _ := serve(t, api, testKey)
	ctx := context.Background()
	if _, err := client.GetCluster(ctx, "another"); !vultr.IsNotFound(err) {
		t.Errorf("unknown cluster: %v", err)
	}
	if _, err := client.CreateNodePool(ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Plan: "gone"}); !vultr.IsPlanUnavailable(err) {
		t.Errorf("out of stock: %v", err)
	}
	pool, err := client.CreateNodePool(ctx, fake.ClusterID, vultr.NodePoolCreate{NodeQuantity: 1, Plan: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteNodePool(ctx, fake.ClusterID, pool.ID); !vultr.IsNotActive(err) {
		t.Errorf("deleting a pending pool: %v", err)
	}
}

// Through the provider's client and the server, the fake behaves as it does
// when called directly.
func TestPropertyTheServerIsTransparent(t *testing.T) {
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		served, direct := fake.NewAPI(), fake.NewAPI()
		client, srv, _ := serve(t, served, testKey)
		defer srv.Close()
		plans := rapid.SliceOfN(fake.GenPlan(), 0, 5).Draw(rt, "plans")
		served.SetPlans(plans)
		direct.SetPlans(plans)
		same := func(what string, a, b any, errA, errB error) {
			if (errA == nil) != (errB == nil) || vultr.IsNotFound(errA) != vultr.IsNotFound(errB) || vultr.IsNotActive(errA) != vultr.IsNotActive(errB) {
				rt.Fatalf("%s: %v through the server, %v directly", what, errA, errB)
			}
			if errA == nil && !reflect.DeepEqual(a, b) {
				rt.Fatalf("%s: %+v through the server, %+v directly", what, a, b)
			}
		}
		ids := rapid.SampledFrom([]string{"pool-1", "pool-3", "pool-5", "none"})
		rt.Repeat(map[string]func(*rapid.T){
			"create": func(rt *rapid.T) {
				req := vultr.NodePoolCreate{
					NodeQuantity: rapid.IntRange(0, 2).Draw(rt, "quantity"),
					Label:        rapid.String().Draw(rt, "label"),
					Plan:         "p",
					Labels:       map[string]string{"a": rapid.StringMatching(`[a-z]{0,5}`).Draw(rt, "value")},
					Taints:       []vultr.Taint{{Key: "k", Effect: "NoSchedule"}},
				}
				a, errA := client.CreateNodePool(ctx, fake.ClusterID, req)
				b, errB := direct.CreateNodePool(ctx, fake.ClusterID, req)
				same("create", a, b, errA, errB)
			},
			"get": func(rt *rapid.T) {
				id := ids.Draw(rt, "id")
				a, errA := client.GetNodePool(ctx, fake.ClusterID, id)
				b, errB := direct.GetNodePool(ctx, fake.ClusterID, id)
				same("get", a, b, errA, errB)
			},
			"resize": func(rt *rapid.T) {
				id, quantity := ids.Draw(rt, "id"), rapid.IntRange(1, 4).Draw(rt, "quantity")
				a, errA := client.ResizeNodePool(ctx, fake.ClusterID, id, quantity)
				b, errB := direct.ResizeNodePool(ctx, fake.ClusterID, id, quantity)
				same("resize", a, b, errA, errB)
			},
			"delete a node": func(rt *rapid.T) {
				nodes := []string{"none"}
				for _, p := range direct.Pools() {
					for _, n := range p.Nodes {
						nodes = append(nodes, n.ID)
					}
				}
				id, node := ids.Draw(rt, "id"), rapid.SampledFrom(nodes).Draw(rt, "node")
				same("delete node", nil, nil, client.DeleteNode(ctx, fake.ClusterID, id, node), direct.DeleteNode(ctx, fake.ClusterID, id, node))
			},
			"delete": func(rt *rapid.T) {
				id := ids.Draw(rt, "id")
				same("delete", nil, nil, client.DeleteNodePool(ctx, fake.ClusterID, id), direct.DeleteNodePool(ctx, fake.ClusterID, id))
			},
			"": func(rt *rapid.T) {
				a, errA := client.ListNodePools(ctx, fake.ClusterID)
				b, errB := direct.ListNodePools(ctx, fake.ClusterID)
				if len(a)+len(b) > 0 {
					same("list", a, b, errA, errB)
				}
			},
		})
	})
}
