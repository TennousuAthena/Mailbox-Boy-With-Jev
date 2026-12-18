package typesafe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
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
func ResolveRawEndpoint() string {
	return firstNonEmptyEnv(
		"DECISION_ENDPOINT",
		"STARTLUX_ENDPOINT",
		"TYPESAFE_ENDPOINT",
	)
}

// RequireDecisionEndpoint reports whether an explicit decision endpoint env var
// (DECISION_ENDPOINT, STARTLUX_ENDPOINT, or TYPESAFE_ENDPOINT) is required.
func RequireDecisionEndpoint() bool {
	switch strings.ToLower(firstNonEmptyEnv("MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT", "MAILBOXBOY_REQUIRE_DECISION_ENDPOINT")) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ResolveModel returns the configured decision model ID, falling back to DefaultModel.
func ResolveModel() string {
	if model := firstNonEmptyEnv("DECISION_MODEL", "STARTLUX_MODEL"); model != "" {
		return model
	}
	return DefaultModel
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(NormalizeEndpoint(raw))
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port), true
}

func sameOrigin(a, b string) bool {
	oa, oka := canonicalOrigin(a)
	ob, okb := canonicalOrigin(b)
	return oka && okb && oa == ob
}

type endpointKeyPair struct {
	epVar  string
	epVal  string
	keyVar string
	keyVal string
}

// ResolveEndpointAndAPIKey resolves the active decision endpoint and Bearer
// token safely across DECISION_*, STARTLUX_*, and TYPESAFE_* env vars:
//   - If MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT=true and no explicit endpoint is
//     configured, returns an actionable error rather than falling back to
//     loopback or an implicit host gateway.
//   - When an explicit endpoint is set and its matching API key is set, uses
//     that exact pair.
//   - Legacy/alias keys are reused only when endpoint settings establish the
//     same scheme+host+port (including default http://127.0.0.1:8000 when the
//     alias endpoint is unset).
//   - Keys explicitly bound to a different origin are ignored so tokens never
//     leak across hosts.
//   - Unbound legacy/bare keys paired with a non-default explicit endpoint
//     return an actionable migration error instead of leaking or silently
//     failing with HTTP 401.
func ResolveEndpointAndAPIKey() (string, string, error) {
	pairs := []endpointKeyPair{
		{
			epVar:  "DECISION_ENDPOINT",
			epVal:  strings.TrimSpace(os.Getenv("DECISION_ENDPOINT")),
			keyVar: "DECISION_API_KEY",
			keyVal: strings.TrimSpace(os.Getenv("DECISION_API_KEY")),
		},
		{
			epVar:  "STARTLUX_ENDPOINT",
			epVal:  strings.TrimSpace(os.Getenv("STARTLUX_ENDPOINT")),
			keyVar: "STARTLUX_API_KEY",
			keyVal: strings.TrimSpace(os.Getenv("STARTLUX_API_KEY")),
		},
		{
			epVar:  "TYPESAFE_ENDPOINT",
			epVal:  strings.TrimSpace(os.Getenv("TYPESAFE_ENDPOINT")),
			keyVar: "TYPESAFE_API_KEY",
			keyVal: strings.TrimSpace(os.Getenv("TYPESAFE_API_KEY")),
		},
	}

	activeIdx := -1
	for i, p := range pairs {
		if p.epVal != "" {
			activeIdx = i
			break
		}
	}

	if activeIdx < 0 {
		if RequireDecisionEndpoint() {
			return "", "", fmt.Errorf("decision endpoint not configured (MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT=true): set DECISION_ENDPOINT (or legacy STARTLUX_ENDPOINT / TYPESAFE_ENDPOINT) in .env, e.g. https://your-decision-host/v1/systemone or http://host.docker.internal:8000/v1/systemone for a trusted local host server")
		}
		return DefaultEndpoint, firstNonEmptyEnv("DECISION_API_KEY", "STARTLUX_API_KEY", "TYPESAFE_API_KEY"), nil
	}

	active := pairs[activeIdx]
	endpoint := NormalizeEndpoint(active.epVal)
	if active.keyVal != "" {
		return endpoint, active.keyVal, nil
	}

	var ambiguousKeys []string
	for i, p := range pairs {
		if i == activeIdx || p.keyVal == "" {
			continue
		}
		if p.epVal != "" {
			if sameOrigin(endpoint, p.epVal) {
				return endpoint, p.keyVal, nil
			}
			// Explicitly bound to a different server: never send cross-host.
			continue
		}
		// Unbound key implicitly targets DefaultEndpoint; reuse only if active
		// endpoint points to that same origin.
		if sameOrigin(endpoint, DefaultEndpoint) {
			return endpoint, p.keyVal, nil
		}
		ambiguousKeys = append(ambiguousKeys, p.keyVar)
	}

	if len(ambiguousKeys) > 0 {
		keys := strings.Join(ambiguousKeys, "/")
		return endpoint, "", fmt.Errorf(
			"ambiguous API key configuration: %s is set without %s, while %s is set without a matching endpoint; set %s explicitly for %s (or unset %s if %s does not require authentication)",
			active.epVar, active.keyVar, keys, active.keyVar, active.epVar, keys, active.epVar,
		)
	}
	return endpoint, "", nil
}

// ResolveAPIKey returns the safely resolved Bearer token for the active
// decision endpoint, or empty string if unset or ambiguous.
func ResolveAPIKey() string {
	_, key, err := ResolveEndpointAndAPIKey()
	if err != nil {
		return ""
	}
	return key
}

func NewClient() (*Client, error) {
	endpoint, apiKey, err := ResolveEndpointAndAPIKey()
	if err != nil {
		return nil, err
	}
	model := ResolveModel()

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
