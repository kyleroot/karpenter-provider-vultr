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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
)

const (
	// DefaultBaseURL is the root of the Vultr API.
	DefaultBaseURL = "https://api.vultr.com/v2"
	// The API allows roughly 30 requests per second; stay well under it.
	defaultRequestsPerSecond = 10
	defaultBurst             = 10
	maxAttempts              = 4
	maxErrorBody             = 4 << 10
	maxResponseBody          = 16 << 20
	maxPages                 = 100
	maxRetryAfter            = 30 * time.Second
)

// APIError is a non-2xx response from the Vultr API.
type APIError struct {
	StatusCode int
	Body       string
	retryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("vultr api: status %d: %s", e.StatusCode, e.Body)
}

// Is lets errors.Is recognise the responses that have a meaning of their
// own, such as ErrPlanUnavailable.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrPlanUnavailable:
		return e.StatusCode == http.StatusUnprocessableEntity && strings.Contains(e.Body, invalidPlanMessage)
	case ErrNameTaken:
		return e.StatusCode == http.StatusUnprocessableEntity && strings.Contains(e.Body, nameTakenMessage)
	case ErrNotActive:
		return e.StatusCode == http.StatusForbidden &&
			(strings.Contains(e.Body, poolNotActiveMessage) || strings.Contains(e.Body, nodeNotActiveMessage))
	}
	return false
}

// Client talks to the Vultr API over HTTP. It limits its own request rate
// and retries rate-limited requests, and reads after a server error.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
	limiter *rate.Limiter
	// backoff returns how long to wait before retry number n (1-based).
	backoff func(n int) time.Duration
}

var _ API = (*Client)(nil)

// ClientOption customises a Client.
type ClientOption func(*Client)

// WithBaseURL points the client at a different API root, for tests. The API
// key is sent there; options.FromEnv accepts only https addresses.
func WithBaseURL(u string) ClientOption { return func(c *Client) { c.baseURL = u } }

// WithHTTPClient sets the underlying HTTP client.
func WithHTTPClient(h *http.Client) ClientOption { return func(c *Client) { c.http = h } }

// WithBackoff sets the wait before each retry.
func WithBackoff(f func(n int) time.Duration) ClientOption {
	return func(c *Client) { c.backoff = f }
}

// WithRateLimit sets the client's own request rate limit.
func WithRateLimit(requestsPerSecond float64, burst int) ClientOption {
	return func(c *Client) { c.limiter = rate.NewLimiter(rate.Limit(requestsPerSecond), burst) }
}

// NewClient returns a Client. The API key may be empty for the endpoints
// that need no authentication, such as plans and region availability.
func NewClient(apiKey string, opts ...ClientOption) *Client {
	c := &Client{
		baseURL: DefaultBaseURL,
		apiKey:  apiKey,
		// Deleting a node pool took up to 17 seconds on the live API.
		http: &http.Client{
			Timeout: 60 * time.Second,
			// Do not follow redirects automatically so the bearer API key
			// is never forwarded to another host or unexpected endpoint.
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		limiter: rate.NewLimiter(defaultRequestsPerSecond, defaultBurst),
		backoff: defaultBackoff,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// defaultBackoff returns capped exponential backoff with jitter for retry n (1-based).
func defaultBackoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	base := 500 * time.Millisecond * time.Duration(1<<min(n-1, 4))
	half := base / 2
	return half + rand.N(half)
}

func (c *Client) ListPlans(ctx context.Context) ([]Plan, error) {
	var all []Plan
	err := c.pages(ctx, metrics.OpListPlans, "/plans", func(r io.Reader) (string, error) {
		plans, next, err := DecodePlansPage(r)
		all = append(all, plans...)
		return next, err
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

func (c *Client) ListAvailablePlans(ctx context.Context, region string) ([]string, error) {
	var out struct {
		AvailablePlans []string `json:"available_plans"`
	}
	if err := c.do(ctx, metrics.OpListAvailablePlans, http.MethodGet, "/regions/"+url.PathEscape(region)+"/availability", nil, nil, decodeInto(&out)); err != nil {
		return nil, err
	}
	return out.AvailablePlans, nil
}

func (c *Client) GetCluster(ctx context.Context, clusterID string) (*Cluster, error) {
	var out struct {
		Cluster *Cluster `json:"vke_cluster"`
	}
	if err := c.do(ctx, metrics.OpGetCluster, http.MethodGet, clusterPath(clusterID), nil, nil, decodeInto(&out)); err != nil {
		return nil, err
	}
	if out.Cluster == nil {
		return nil, fmt.Errorf("vultr api: cluster %s: empty response", clusterID)
	}
	return out.Cluster, nil
}

func (c *Client) ListNodePools(ctx context.Context, clusterID string) ([]NodePool, error) {
	var all []NodePool
	err := c.pages(ctx, metrics.OpListNodePools, clusterPath(clusterID)+"/node-pools", func(r io.Reader) (string, error) {
		pools, next, err := decodeNodePoolsPage(r)
		if err != nil {
			return "", err
		}
		all = append(all, pools...)
		return next, nil
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// decodeNodePoolsPage decodes one page of a node pool listing and returns
// its pools and the cursor of the next page, which is empty on the last page.
func decodeNodePoolsPage(r io.Reader) (pools []NodePool, next string, err error) {
	var page struct {
		NodePools []NodePool `json:"node_pools"`
		Meta      struct {
			Links struct {
				Next string `json:"next"`
			} `json:"links"`
		} `json:"meta"`
	}
	if err := json.NewDecoder(r).Decode(&page); err != nil {
		return nil, "", fmt.Errorf("decoding node pools: %w", err)
	}
	return page.NodePools, page.Meta.Links.Next, nil
}

func (c *Client) GetNodePool(ctx context.Context, clusterID, poolID string) (*NodePool, error) {
	var out struct {
		NodePool *NodePool `json:"node_pool"`
	}
	if err := c.do(ctx, metrics.OpGetNodePool, http.MethodGet, poolPath(clusterID, poolID), nil, nil, decodeInto(&out)); err != nil {
		return nil, err
	}
	if out.NodePool == nil {
		return nil, fmt.Errorf("vultr api: node pool %s: empty response", poolID)
	}
	return out.NodePool, nil
}

func (c *Client) CreateNodePool(ctx context.Context, clusterID string, req NodePoolCreate) (*NodePool, error) {
	var out struct {
		NodePool *NodePool `json:"node_pool"`
	}
	if err := c.do(ctx, metrics.OpCreateNodePool, http.MethodPost, clusterPath(clusterID)+"/node-pools", nil, req, decodeInto(&out)); err != nil {
		return nil, err
	}
	if out.NodePool == nil {
		return nil, fmt.Errorf("vultr api: creating node pool: empty response")
	}
	return out.NodePool, nil
}

func (c *Client) ResizeNodePool(ctx context.Context, clusterID, poolID string, quantity int) (*NodePool, error) {
	if quantity < 1 {
		return nil, fmt.Errorf("vultr api: resizing node pool %s: %d nodes asked for, want at least 1", poolID, quantity)
	}
	// Only the quantity is sent. The API leaves every setting that is not
	// in the request as it is.
	body := struct {
		NodeQuantity int `json:"node_quantity"`
	}{quantity}
	var out struct {
		NodePool *NodePool `json:"node_pool"`
	}
	if err := c.do(ctx, metrics.OpResizeNodePool, http.MethodPatch, poolPath(clusterID, poolID), nil, body, decodeInto(&out)); err != nil {
		return nil, err
	}
	if out.NodePool == nil {
		return nil, fmt.Errorf("vultr api: resizing node pool %s: empty response", poolID)
	}
	return out.NodePool, nil
}

func (c *Client) DeleteNode(ctx context.Context, clusterID, poolID, nodeID string) error {
	return c.do(ctx, metrics.OpDeleteNode, http.MethodDelete, poolPath(clusterID, poolID)+"/nodes/"+url.PathEscape(nodeID), nil, nil, nil)
}

func (c *Client) DeleteNodePool(ctx context.Context, clusterID, poolID string) error {
	return c.do(ctx, metrics.OpDeleteNodePool, http.MethodDelete, poolPath(clusterID, poolID), nil, nil, nil)
}

func clusterPath(clusterID string) string {
	return "/kubernetes/clusters/" + url.PathEscape(clusterID)
}

func poolPath(clusterID, poolID string) string {
	return clusterPath(clusterID) + "/node-pools/" + url.PathEscape(poolID)
}

func decodeInto(v any) func(io.Reader) error {
	return func(r io.Reader) error { return json.NewDecoder(r).Decode(v) }
}

// pages walks a cursor-paginated listing, calling decode for each page.
// decode returns the cursor of the next page, or "" on the last one.
func (c *Client) pages(ctx context.Context, operation, path string, decode func(io.Reader) (next string, err error)) error {
	cursor := ""
	seen := map[string]struct{}{}
	for range maxPages {
		q := url.Values{"per_page": {"500"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var next string
		err := c.do(ctx, operation, http.MethodGet, path, q, nil, func(r io.Reader) (err error) {
			next, err = decode(r)
			return err
		})
		if err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		if _, dup := seen[next]; dup {
			return fmt.Errorf("vultr api: listing %s returned repeated cursor", path)
		}
		seen[next] = struct{}{}
		cursor = next
	}
	return fmt.Errorf("vultr api: listing %s did not end after %d pages", path, maxPages)
}

// do issues a request and hands a successful response body to decode, which
// may be nil. Rate-limited responses are always retried, since the request
// was not processed. Server errors and transport errors are retried only when
// reading: after such a failure a change may have taken effect or may do so
// yet. The caller has to know that, and a second attempt that succeeds would
// hide it.
func (c *Client) do(ctx context.Context, operation, method, path string, query url.Values, body any, decode func(io.Reader) error) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			wait := c.backoff(attempt - 1)
			var apiErr *APIError
			if errors.As(lastErr, &apiErr) && apiErr.retryAfter > wait {
				wait = apiErr.retryAfter
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		if err := c.limiter.Wait(ctx); err != nil {
			return err
		}
		if attempt > 1 {
			metrics.APIRetries.WithLabelValues(operation).Inc()
		}
		start := time.Now()
		status, err := c.doOnce(ctx, method, u, payload, decode)
		metrics.ObserveAPIRequest(operation, status, time.Since(start))
		if err == nil {
			return nil
		}
		lastErr = err
		if !retryable(method, err) || ctx.Err() != nil {
			return err
		}
	}
	return lastErr
}

func retryable(method string, err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusTooManyRequests {
			return true
		}
		return apiErr.StatusCode >= 500 && method == http.MethodGet
	}
	var transport *transportError
	return errors.As(err, &transport) && method == http.MethodGet
}

// transportError marks a failure to get any response.
type transportError struct{ err error }

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

// doOnce makes one attempt. Beside the error it returns the HTTP status for
// the metrics, which is zero when no usable response arrived: the request
// failed in transport, or the body of a successful response did not decode.
func (c *Client) doOnce(ctx context.Context, method, u string, payload []byte, decode func(io.Reader) error) (int, error) {
	var reqBody io.Reader
	if payload != nil {
		reqBody = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "karpenter-provider-vultr")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, &transportError{err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		apiErr := &APIError{StatusCode: resp.StatusCode, Body: string(b)}
		if resp.StatusCode == http.StatusTooManyRequests {
			apiErr.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
		}
		return resp.StatusCode, apiErr
	}
	if decode == nil {
		return resp.StatusCode, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return 0, &transportError{err}
	}
	if len(body) > maxResponseBody {
		return 0, fmt.Errorf("vultr api: response body exceeds %d bytes", maxResponseBody)
	}
	if err := decode(bytes.NewReader(body)); err != nil {
		return 0, err
	}
	return resp.StatusCode, nil
}

// parseRetryAfter reads a Retry-After header given as a number of seconds,
// capped at maxRetryAfter. Anything else, including the HTTP-date form,
// counts as no hint and gives zero.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	secs, err := strconv.ParseUint(v, 10, 64)
	if errors.Is(err, strconv.ErrRange) {
		return maxRetryAfter
	}
	if err != nil {
		return 0
	}
	if secs >= uint64(maxRetryAfter/time.Second) {
		return maxRetryAfter
	}
	return time.Duration(secs) * time.Second
}
