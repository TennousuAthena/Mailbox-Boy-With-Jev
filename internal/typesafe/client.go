package typesafe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type RetryPolicy struct {
	MaxRetries     int
	BackoffInitial time.Duration
	BackoffMax     time.Duration
	BackoffJitter  float64
	RetryBudget    time.Duration
}

func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		MaxRetries:     2,
		BackoffInitial: 500 * time.Millisecond,
		BackoffMax:     5 * time.Second,
		BackoffJitter:  0.25,
		RetryBudget:    30 * time.Second,
	}
}

type Client struct {
	Endpoint    string
	Model       string
	APIKey      string
	ThinkMode   string
	Gate        *float64
	ThinkBudget *int
	Mix         *float64
	HTTPClient  *http.Client
	Retry       RetryPolicy
}

// NormalizeEndpoint turns a bare base URL (e.g. "http://127.0.0.1:8080") into
// "<base>/v1/systemone" while leaving explicit paths (e.g. "/v1/decisions" or
// "/v1/systemone") untouched.
func NormalizeEndpoint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultEndpoint
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/systemone"
		return u.String()
	}
	return raw
}

func firstNonEmptyEnvWithName(keys ...string) (string, string) {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return k, v
		}
	}
	return "", ""
}

func firstNonEmptyEnv(keys ...string) string {
	_, v := firstNonEmptyEnvWithName(keys...)
	return v
}

// ResolveRawEndpoint returns the configured decision endpoint from environment
// variables without normalizing or falling back to DefaultEndpoint.
// Explicit endpoint variables take precedence over DECISION_DEFAULT_ENDPOINT
// (used by container setups such as Docker Compose as a host-gateway fallback).
func ResolveRawEndpoint() string {
	return firstNonEmptyEnv(
		"DECISION_ENDPOINT",
		"STARTLUX_ENDPOINT",
		"TYPESAFE_ENDPOINT",
		"DECISION_DEFAULT_ENDPOINT",
	)
}

// ResolveModel returns the configured decision model ID, falling back to DefaultModel.
func ResolveModel() string {
	if model := firstNonEmptyEnv("DECISION_MODEL", "STARTLUX_MODEL"); model != "" {
		return model
	}
	return DefaultModel
}

// ResolveAPIKey returns the configured Bearer token for the active decision
// endpoint namespace, if any. When an explicit endpoint variable is set, only
// the matching namespace's API key is returned so credentials are never sent to
// a different host configured under another variable name.
func ResolveAPIKey() string {
	switch key, _ := firstNonEmptyEnvWithName("DECISION_ENDPOINT", "STARTLUX_ENDPOINT", "TYPESAFE_ENDPOINT"); key {
	case "DECISION_ENDPOINT":
		return firstNonEmptyEnv("DECISION_API_KEY")
	case "STARTLUX_ENDPOINT":
		return firstNonEmptyEnv("STARTLUX_API_KEY")
	case "TYPESAFE_ENDPOINT":
		return firstNonEmptyEnv("TYPESAFE_API_KEY")
	default:
		return firstNonEmptyEnv("DECISION_API_KEY", "STARTLUX_API_KEY", "TYPESAFE_API_KEY")
	}
}

func NewClient() (*Client, error) {
	endpoint := NormalizeEndpoint(ResolveRawEndpoint())
	model := ResolveModel()
	apiKey := ResolveAPIKey()

	timeout := 180 * time.Second
	if key, raw := firstNonEmptyEnvWithName("DECISION_TIMEOUT", "STARTLUX_TIMEOUT"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid %s %q: %w", key, raw, err)
		}
		timeout = d
	}

	c := &Client{
		Endpoint:   endpoint,
		Model:      model,
		APIKey:     apiKey,
		ThinkMode:  firstNonEmptyEnv("DECISION_THINK_MODE", "STARTLUX_THINK_MODE"),
		HTTPClient: &http.Client{Timeout: timeout},
		Retry:      DefaultRetryPolicy(),
	}
	if key, raw := firstNonEmptyEnvWithName("DECISION_GATE", "STARTLUX_GATE"); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid %s %q: %w", key, raw, err)
		}
		c.Gate = &v
	}
	if key, raw := firstNonEmptyEnvWithName("DECISION_THINK_BUDGET", "STARTLUX_THINK_BUDGET"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid %s %q: %w", key, raw, err)
		}
		c.ThinkBudget = &v
	}
	if key, raw := firstNonEmptyEnvWithName("DECISION_MIX", "STARTLUX_MIX"); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid %s %q: %w", key, raw, err)
		}
		c.Mix = &v
	}
	return c, nil
}

func (c *Client) SystemOne(ctx context.Context, req Request) (*Response, error) {
	if req.Model == "" || (req.Model == DefaultModel && c.Model != "") {
		if c.Model != "" {
			req.Model = c.Model
		} else {
			req.Model = DefaultModel
		}
	}
	if req.ThinkMode == "" && c.ThinkMode != "" {
		req.ThinkMode = c.ThinkMode
	}
	if req.Gate == nil && c.Gate != nil {
		req.Gate = c.Gate
	}
	if req.ThinkBudget == nil && c.ThinkBudget != nil {
		req.ThinkBudget = c.ThinkBudget
	}
	if req.Mix == nil && c.Mix != nil {
		req.Mix = c.Mix
	}
	if err := ValidateRequest(req); err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	start := time.Now()
	var lastErr error
	attempts := c.Retry.MaxRetries + 1
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			delay := c.backoff(attempt, lastErr)
			if c.Retry.RetryBudget > 0 && time.Since(start)+delay >= c.Retry.RetryBudget {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		resp, err := c.doOnce(ctx, body)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !isRetryable(err) {
			return nil, err
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("typesafe request failed")
	}
	return nil, lastErr
}

type httpError struct {
	Status     int
	RetryAfter time.Duration
	Body       string
}

func (e *httpError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("typesafe http %d", e.Status)
	}
	return fmt.Sprintf("typesafe http %d: %s", e.Status, e.Body)
}

func (c *Client) doOnce(ctx context.Context, body []byte) (*Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if key := strings.TrimSpace(c.APIKey); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, &httpError{Status: 0, Body: err.Error()}
	}
	defer httpResp.Body.Close()
	raw, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, err
	}
	if httpResp.StatusCode >= 400 {
		return nil, &httpError{
			Status:     httpResp.StatusCode,
			RetryAfter: parseRetryAfter(httpResp),
			Body:       truncate(string(raw), 512),
		}
	}
	if err := ValidateResponseJSON(raw); err != nil {
		return nil, err
	}
	var out Response
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode typesafe response: %w", err)
	}
	return &out, nil
}

func (c *Client) backoff(attempt int, lastErr error) time.Duration {
	if he, ok := lastErr.(*httpError); ok && he.RetryAfter > 0 {
		return he.RetryAfter
	}
	delay := c.Retry.BackoffInitial
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay > c.Retry.BackoffMax {
			delay = c.Retry.BackoffMax
			break
		}
	}
	if delay > c.Retry.BackoffMax {
		delay = c.Retry.BackoffMax
	}
	if c.Retry.BackoffJitter > 0 {
		j := c.Retry.BackoffJitter
		delay = time.Duration(float64(delay) * (1 - j*rand.Float64()))
	}
	return delay
}

func isRetryable(err error) bool {
	he, ok := err.(*httpError)
	if !ok {
		return true
	}
	if he.Status == 0 || he.Status == 408 || he.Status == 429 || he.Status == 529 {
		return true
	}
	return he.Status >= 500 && he.Status <= 599
}

func parseRetryAfter(resp *http.Response) time.Duration {
	if ms := resp.Header.Get("Retry-After-Ms"); ms != "" {
		if n, err := strconv.Atoi(ms); err == nil && n > 0 {
			return time.Duration(n) * time.Millisecond
		}
	}
	if v := resp.Header.Get("Retry-After"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
		if t, err := http.ParseTime(v); err == nil {
			d := time.Until(t)
			if d > 0 {
				return d
			}
		}
	}
	return 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
