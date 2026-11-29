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
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/time/rate"
)

const (
	// DefaultBaseURL is the root of the Vultr API.
	DefaultBaseURL = "https://api.vultr.com/v2"
	// The API allows roughly 30 requests per second; stay well under it.
	defaultRequestsPerSecond = 10
	defaultBurst             = 10
	maxAttempts              = 4
	maxErrorBody             = 4 << 10
	maxPages                 = 100
)

// APIError is a non-2xx response from the Vultr API.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("vultr api: status %d: %s", e.StatusCode, e.Body)
}

// Client talks to the Vultr API over HTTP. It limits its own request rate
// and retries rate-limited and server-error responses.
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

// WithBaseURL points the client at a different API root, for tests.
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
		http:    &http.Client{Timeout: 30 * time.Second},
		limiter: rate.NewLimiter(defaultRequestsPerSecond, defaultBurst),
		backoff: func(n int) time.Duration { return time.Duration(n) * 500 * time.Millisecond },
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

func (c *Client) ListPlans(ctx context.Context) ([]Plan, error) {
	var all []Plan
	cursor := ""
	for range maxPages {
		q := url.Values{"per_page": {"500"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var plans []Plan
		var next string
		err := c.get(ctx, "/plans", q, func(r io.Reader) (err error) {
			plans, next, err = DecodePlansPage(r)
			return err
		})
		if err != nil {
			return nil, err
		}
		all = append(all, plans...)
		if next == "" {
			return all, nil
		}
		cursor = next
	}
	return nil, fmt.Errorf("vultr api: plans listing did not end after %d pages", maxPages)
}

func (c *Client) ListAvailablePlans(ctx context.Context, region string) ([]string, error) {
	var out struct {
		AvailablePlans []string `json:"available_plans"`
	}
	err := c.get(ctx, "/regions/"+url.PathEscape(region)+"/availability", nil, func(r io.Reader) error {
		return json.NewDecoder(r).Decode(&out)
	})
	if err != nil {
		return nil, err
	}
	return out.AvailablePlans, nil
}

// get issues a GET and hands a successful response body to decode. It retries
// 429 and 5xx responses and transport errors.
func (c *Client) get(ctx context.Context, path string, query url.Values, decode func(io.Reader) error) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.backoff(attempt - 1)):
			}
		}
		if err := c.limiter.Wait(ctx); err != nil {
			return err
		}
		retry, err := c.getOnce(ctx, u, decode)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			return err
		}
	}
	return lastErr
}

func (c *Client) getOnce(ctx context.Context, u string, decode func(io.Reader) error) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "karpenter-provider-vultr")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		apiErr := &APIError{StatusCode: resp.StatusCode, Body: string(body)}
		return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, apiErr
	}
	return false, decode(resp.Body)
}
