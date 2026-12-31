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

package vultr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

func TestNodePoolCalls(t *testing.T) {
	var created vultr.NodePoolCreate
	c := newTestClient(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("missing API key on %s %s", r.Method, r.URL.Path)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /kubernetes/clusters/c1":
			fmt.Fprint(w, `{"vke_cluster":{"id":"c1","region":"ewr","version":"v1.36.6+1","status":"active"}}`)
		case "GET /kubernetes/clusters/c1/node-pools":
			if r.URL.Query().Get("cursor") == "" {
				fmt.Fprint(w, `{"node_pools":[{"id":"p1","plan":"vc2-2c-4gb","node_quantity":1,"vpc_only":true,"labels":{"a":"b"},"nodes":[{"id":"n1"}]}],"meta":{"links":{"next":"more"}}}`)
			} else {
				fmt.Fprint(w, `{"node_pools":[{"id":"p2","date_created":"2026-11-29T10:00:00+00:00","nodes":[]}],"meta":{"links":{"next":""}}}`)
			}
		case "GET /kubernetes/clusters/c1/node-pools/p1":
			fmt.Fprint(w, `{"node_pool":{"id":"p1","auto_scaler":true,"vpc_only":true,"taints":[{"key":"k","value":"v","effect":"NoSchedule"}]}}`)
		case "POST /kubernetes/clusters/c1/node-pools":
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
			}
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &created); err != nil {
				t.Errorf("request body: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"node_pool":{"id":"p3","status":"pending","nodes":[]}}`)
		case "DELETE /kubernetes/clusters/c1/node-pools/p1":
			w.WriteHeader(http.StatusNoContent)
		case "DELETE /kubernetes/clusters/c1/node-pools/gone":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	})
	ctx := context.Background()

	cluster, err := c.GetCluster(ctx, "c1")
	if err != nil || cluster.Region != "ewr" || cluster.Version != "v1.36.6+1" {
		t.Errorf("GetCluster = %+v, %v", cluster, err)
	}
	pools, err := c.ListNodePools(ctx, "c1")
	if err != nil || len(pools) != 2 || pools[0].Labels["a"] != "b" || !pools[0].VPCOnly || pools[1].VPCOnly || pools[0].Nodes[0].ID != "n1" {
		t.Errorf("ListNodePools = %+v, %v", pools, err)
	}
	pool, err := c.GetNodePool(ctx, "c1", "p1")
	if err != nil || !pool.AutoScaler || !pool.VPCOnly || len(pool.Taints) != 1 || pool.Taints[0].Effect != "NoSchedule" {
		t.Errorf("GetNodePool = %+v, %v", pool, err)
	}
	pool, err = c.CreateNodePool(ctx, "c1", vultr.NodePoolCreate{NodeQuantity: 1, Label: "x", Plan: "vc2-2c-4gb", MinNodes: 1, MaxNodes: 1, Labels: map[string]string{"k": "v"}})
	if err != nil || pool.ID != "p3" || len(pool.Nodes) != 0 {
		t.Errorf("CreateNodePool = %+v, %v", pool, err)
	}
	if created.NodeQuantity != 1 || created.Plan != "vc2-2c-4gb" || created.Labels["k"] != "v" || created.AutoScaler {
		t.Errorf("request body decoded as %+v", created)
	}
	if err := c.DeleteNodePool(ctx, "c1", "p1"); err != nil {
		t.Errorf("DeleteNodePool = %v", err)
	}
	if err := c.DeleteNodePool(ctx, "c1", "gone"); !vultr.IsNotFound(err) {
		t.Errorf("DeleteNodePool of a missing pool = %v, want a not-found error", err)
	}
}

// The request must say "auto_scaler": false explicitly, not omit it.
func TestCreateSendsAutoScalerFalse(t *testing.T) {
	var raw map[string]any
	c := newTestClient(t, "k", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &raw)
		fmt.Fprint(w, `{"node_pool":{"id":"p"}}`)
	})
	if _, err := c.CreateNodePool(context.Background(), "c1", vultr.NodePoolCreate{NodeQuantity: 1, Plan: "x"}); err != nil {
		t.Fatal(err)
	}
	if v, ok := raw["auto_scaler"]; !ok || v != false {
		t.Errorf("auto_scaler in the request = %v (present: %v), want false", v, ok)
	}
}

// A create that fails with a server error may have taken effect, so it must
// not be sent again; a rate-limited one was not processed and is.
func TestCreateIsNotRepeatedAfterAServerError(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "k", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := c.CreateNodePool(context.Background(), "c1", vultr.NodePoolCreate{NodeQuantity: 1, Plan: "x"})
	var apiErr *vultr.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("err = %v, want a 502 APIError", err)
	}
	if calls.Load() != 1 {
		t.Errorf("sent the create %d times, want once", calls.Load())
	}
}

func TestCreateIsRepeatedWhenRateLimited(t *testing.T) {
	var calls atomic.Int32
	c := newTestClient(t, "k", func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{"node_pool":{"id":"p"}}`)
	})
	if _, err := c.CreateNodePool(context.Background(), "c1", vultr.NodePoolCreate{NodeQuantity: 1, Plan: "x"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Errorf("sent the create %d times, want twice", calls.Load())
	}
}

// A change that ended in an error of the server or the connection may still
// take effect. A second attempt that succeeds would hide that from the caller.
func TestChangesAreNotRepeatedAfterAnUnclearAnswer(t *testing.T) {
	for name, change := range map[string]func(*vultr.Client) error{
		"resize": func(c *vultr.Client) error {
			_, err := c.ResizeNodePool(context.Background(), "c1", "p1", 2)
			return err
		},
		"delete node": func(c *vultr.Client) error { return c.DeleteNode(context.Background(), "c1", "p1", "n1") },
		"delete pool": func(c *vultr.Client) error { return c.DeleteNodePool(context.Background(), "c1", "p1") },
	} {
		for _, broken := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, connection broken=%v", name, broken), func(t *testing.T) {
				var calls atomic.Int32
				c := newTestClient(t, "k", func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					if broken {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(http.StatusInternalServerError)
				})
				if err := change(c); err == nil {
					t.Error("the error was hidden")
				}
				if calls.Load() != 1 {
					t.Errorf("sent the request %d times, want once", calls.Load())
				}
			})
		}
	}
}

// A resize sends the size the pool is to have and no other setting, so it
// can change nothing else. After a 429 it is sent again: it was not processed.
func TestResizeSendsOnlyTheQuantity(t *testing.T) {
	var bodies []string
	c := newTestClient(t, "k", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/kubernetes/clusters/c1/node-pools/p1" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if bodies = append(bodies, string(body)); len(bodies) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"node_pool":{"id":"p1","node_quantity":3,"nodes":[{"id":"n1"},{"id":"n2"},{"id":"n3"}]}}`)
	})
	pool, err := c.ResizeNodePool(context.Background(), "c1", "p1", 3)
	if err != nil || pool.NodeQuantity != 3 || len(pool.Nodes) != 3 {
		t.Fatalf("ResizeNodePool = %+v, %v", pool, err)
	}
	if want := `{"node_quantity":3}`; len(bodies) != 2 || bodies[0] != want || bodies[1] != want {
		t.Errorf("request bodies = %q, want %q twice", bodies, want)
	}
}

func TestResizeRefusesAnEmptyPool(t *testing.T) {
	c := newTestClient(t, "k", func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("sent %s %s", r.Method, r.URL.Path)
	})
	for _, quantity := range []int{0, -1} {
		if _, err := c.ResizeNodePool(context.Background(), "c1", "p1", quantity); err == nil {
			t.Errorf("resizing to %d nodes should fail", quantity)
		}
	}
}

func TestDeleteNode(t *testing.T) {
	c := newTestClient(t, "k", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "DELETE /kubernetes/clusters/c1/node-pools/p1/nodes/n1":
			w.WriteHeader(http.StatusNoContent)
		case "DELETE /kubernetes/clusters/c1/node-pools/p1/nodes/gone":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})
	if err := c.DeleteNode(context.Background(), "c1", "p1", "n1"); err != nil {
		t.Errorf("DeleteNode = %v", err)
	}
	if err := c.DeleteNode(context.Background(), "c1", "p1", "gone"); !vultr.IsNotFound(err) {
		t.Errorf("DeleteNode of a missing node = %v, want a not-found error", err)
	}
}

// What VKE answered to deleting something it was still setting up, on
// 2026-11-30, 2026-12-22 and 2026-12-26, and answers that are none of these.
func TestNotActiveIsRecognised(t *testing.T) {
	for body, want := range map[string]bool{
		`{"error":"VKE request error: Cannot close Node Pool until it is active.","status":403}`:         true,
		`{"error":"VKE request error: Cannot close Node Pool until all nodes are active.","status":403}`: true,
		`{"error":"VKE request error: Cannot close node until it is active.","status":403}`:              true,
		`{"error":"Forbidden","status":403}`:                                                             false,
	} {
		if got := vultr.IsNotActive(&vultr.APIError{StatusCode: http.StatusForbidden, Body: body}); got != want {
			t.Errorf("IsNotActive for %s = %v, want %v", body, got, want)
		}
	}
}
