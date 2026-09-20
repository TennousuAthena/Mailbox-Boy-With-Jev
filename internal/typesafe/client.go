package typesafe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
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
	Endpoint   string
	APIKey     string
	HTTPClient *http.Client
	Retry      RetryPolicy
}

func NewClient() (*Client, error) {
	key := strings.TrimSpace(os.Getenv("TYPESAFE_API_KEY"))
	if key == "" {
		return nil, fmt.Errorf("TYPESAFE_API_KEY is not set")
	}
	return &Client{
		Endpoint:   DefaultEndpoint,
		APIKey:     key,
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
		Retry:      DefaultRetryPolicy(),
	}, nil
}

func (c *Client) SystemOne(ctx context.Context, req Request) (*Response, error) {
	if req.Model == "" {
		req.Model = DefaultModel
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
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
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
