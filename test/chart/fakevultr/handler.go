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

// Command fakevultr serves the in-memory Vultr API of pkg/fake over HTTPS, so
// that a controller installed from the chart has something to talk to. It is
// for test/chart only and is no part of the controller's image.
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// maxBody bounds a request body; the largest real one carries user data.
const maxBody = 1 << 20

// NewHandler serves api under /v2, for requests that carry apiKey. Every
// request is logged with its status, never with its key.
//
// A route or a query parameter it does not know is answered with 501 and
// logged as UNKNOWN: a controller that starts to use more of the Vultr API
// must fail against the fake, not be told that something was not found.
func NewHandler(api vultr.API, apiKey string, logger *log.Logger) http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, serve func(*http.Request) (int, any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			for name := range r.URL.Query() {
				if name != "per_page" && name != "cursor" {
					unknown(w, r, logger)
					return
				}
			}
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+apiKey)) != 1 {
				respond(w, r, logger, http.StatusUnauthorized, map[string]any{"error": "Invalid API token.", "status": http.StatusUnauthorized})
				return
			}
			status, body, err := serve(r)
			if err != nil {
				status, body = failure(err)
			}
			respond(w, r, logger, status, body)
		})
	}

	const cluster = "/v2/kubernetes/clusters/{cluster}"
	handle("GET /v2/plans", func(r *http.Request) (int, any, error) {
		plans, err := api.ListPlans(r.Context())
		return http.StatusOK, page("plans", plans, len(plans)), err
	})
	handle("GET /v2/regions/{region}/availability", func(r *http.Request) (int, any, error) {
		plans, err := api.ListAvailablePlans(r.Context(), r.PathValue("region"))
		return http.StatusOK, map[string]any{"available_plans": plans}, err
	})
	handle("GET "+cluster, func(r *http.Request) (int, any, error) {
		c, err := api.GetCluster(r.Context(), r.PathValue("cluster"))
		return http.StatusOK, map[string]any{"vke_cluster": c}, err
	})
	handle("GET "+cluster+"/node-pools", func(r *http.Request) (int, any, error) {
		pools, err := api.ListNodePools(r.Context(), r.PathValue("cluster"))
		return http.StatusOK, page("node_pools", pools, len(pools)), err
	})
	handle("GET "+cluster+"/node-pools/{pool}", func(r *http.Request) (int, any, error) {
		p, err := api.GetNodePool(r.Context(), r.PathValue("cluster"), r.PathValue("pool"))
		return http.StatusOK, map[string]any{"node_pool": p}, err
	})
	handle("POST "+cluster+"/node-pools", func(r *http.Request) (int, any, error) {
		var req vultr.NodePoolCreate
		decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBody))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			return http.StatusBadRequest, map[string]any{"error": err.Error(), "status": http.StatusBadRequest}, nil
		}
		p, err := api.CreateNodePool(r.Context(), r.PathValue("cluster"), req)
		return http.StatusCreated, map[string]any{"node_pool": p}, err
	})
	// Only the size can be changed: the controller sends nothing else.
	handle("PATCH "+cluster+"/node-pools/{pool}", func(r *http.Request) (int, any, error) {
		var req struct {
			NodeQuantity int `json:"node_quantity"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBody))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			return http.StatusBadRequest, map[string]any{"error": err.Error(), "status": http.StatusBadRequest}, nil
		}
		p, err := api.ResizeNodePool(r.Context(), r.PathValue("cluster"), r.PathValue("pool"), req.NodeQuantity)
		return http.StatusAccepted, map[string]any{"node_pool": p}, err
	})
	handle("DELETE "+cluster+"/node-pools/{pool}/nodes/{node}", func(r *http.Request) (int, any, error) {
		return http.StatusNoContent, nil, api.DeleteNode(r.Context(), r.PathValue("cluster"), r.PathValue("pool"), r.PathValue("node"))
	})
	handle("DELETE "+cluster+"/node-pools/{pool}", func(r *http.Request) (int, any, error) {
		return http.StatusNoContent, nil, api.DeleteNodePool(r.Context(), r.PathValue("cluster"), r.PathValue("pool"))
	})

	// Kubernetes asks this one, without a key.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { unknown(w, r, logger) })
	return mux
}

// page is a listing that fits on one page.
func page(key string, items any, total int) map[string]any {
	return map[string]any{key: items, "meta": map[string]any{"total": total, "links": map[string]string{"next": "", "prev": ""}}}
}

// failure turns an error of the fake into the response it stands for.
func failure(err error) (int, any) {
	var apiErr *vultr.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode, json.RawMessage(apiErr.Body)
	}
	if vultr.IsPlanUnavailable(err) {
		return http.StatusUnprocessableEntity, map[string]any{"error": "Invalid NodePool plan", "status": http.StatusUnprocessableEntity}
	}
	return http.StatusInternalServerError, map[string]any{"error": err.Error(), "status": http.StatusInternalServerError}
}

func unknown(w http.ResponseWriter, r *http.Request, logger *log.Logger) {
	logger.Printf("UNKNOWN %s %q", r.Method, r.URL.RequestURI())
	respond(w, r, logger, http.StatusNotImplemented, map[string]any{"error": "the fake Vultr API does not know this request", "status": http.StatusNotImplemented})
}

func respond(w http.ResponseWriter, r *http.Request, logger *log.Logger, status int, body any) {
	logger.Printf("%s %q %d", r.Method, r.URL.Path, status)
	if body == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		logger.Printf("writing the response: %v", err)
	}
}
