package typesafe

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSystemOneRetryAndParse(t *testing.T) {
	tries := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing auth")
		}
		tries++
		if tries == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			_, _ = io.WriteString(w, `{"error":"slow down"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "jev-1.13.0",
			"answers": map[string]any{
				"safety.spam": map[string]any{"type": "noul", "noul": 0.1},
			},
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 2},
		})
	}))
	defer srv.Close()

	q, err := NoulQuestion("Does this email belong to the user category named in `taxonomy.spam.name`? Use `taxonomy.spam.description` as the complete definition. Answer yes only if the email matches that definition.", "yes", "no")
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{
		Endpoint:   srv.URL,
		APIKey:     "test-key",
		HTTPClient: srv.Client(),
		Retry:      DefaultRetryPolicy(),
	}
	resp, err := client.SystemOne(t.Context(), Request{
		Model: DefaultModel,
		State: State{
			SchemaVersion: StateSchemaVersion,
			Email: EmailState{
				FromName: "A", FromAddress: "a@b.c", To: []string{"c@d.e"},
				Subject: "s", Date: "d", BodyText: "hello", Snippet: "hello",
			},
			Owner: OwnerState{
				Addresses: []string{"c@d.e"}, Note: "note",
				KnownSenders: []string{}, CampusDomains: []string{},
			},
			Taxonomy: map[string]TaxonomyTerm{"spam": {Name: "垃圾邮件", Description: "bulk ads"}},
		},
		Questions: map[string]Question{"safety.spam": q},
	})
	if err != nil {
		t.Fatal(err)
	}
	if tries != 2 {
		t.Fatalf("retries: got %d", tries)
	}
	if resp.Answers["safety.spam"].NoulValue() != 0.1 {
		t.Fatalf("noul=%v", resp.Answers["safety.spam"].Noul)
	}
}

func TestStartLuxLocalDefaultsAndControls(t *testing.T) {
	t.Setenv("DECISION_ENDPOINT", "")
	t.Setenv("MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT", "")
	t.Setenv("MAILBOXBOY_REQUIRE_DECISION_ENDPOINT", "")
	t.Setenv("STARTLUX_ENDPOINT", "")
	t.Setenv("TYPESAFE_ENDPOINT", "")
	t.Setenv("DECISION_API_KEY", "")
	t.Setenv("STARTLUX_API_KEY", "")
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("DECISION_MODEL", "")
	t.Setenv("STARTLUX_MODEL", "")
	t.Setenv("DECISION_THINK_MODE", "")
	t.Setenv("STARTLUX_THINK_MODE", "")
	t.Setenv("DECISION_GATE", "")
	t.Setenv("STARTLUX_GATE", "")
	t.Setenv("DECISION_THINK_BUDGET", "")
	t.Setenv("STARTLUX_THINK_BUDGET", "")
	t.Setenv("DECISION_MIX", "")
	t.Setenv("STARTLUX_MIX", "")
	t.Setenv("DECISION_TIMEOUT", "")
	t.Setenv("STARTLUX_TIMEOUT", "")

	c, err := NewClient()
	if err != nil {
		t.Fatalf("local StartLux should not require API key: %v", err)
	}
	if c.Endpoint != "http://127.0.0.1:8000/v1/systemone" {
		t.Fatalf("default endpoint = %q", c.Endpoint)
	}
	if c.APIKey != "" {
		t.Fatalf("expected empty api key, got %q", c.APIKey)
	}
	if got := NormalizeEndpoint("http://127.0.0.1:8000"); got != "http://127.0.0.1:8000/v1/systemone" {
		t.Fatalf("normalize bare = %q", got)
	}
	if got := NormalizeEndpoint("http://127.0.0.1:8000/v1/decisions"); got != "http://127.0.0.1:8000/v1/decisions" {
		t.Fatalf("normalize decisions = %q", got)
	}

	var gotReq Request
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "StartLux-Decision-v1.1-4B-AutoThink",
			"answers": map[string]any{
				"safety.spam": map[string]any{"type": "noul", "noul": 0.02},
			},
			"usage": map[string]any{"input_tokens": 50, "output_tokens": 0},
		})
	}))
	defer srv.Close()

	t.Setenv("STARTLUX_ENDPOINT", srv.URL)
	t.Setenv("STARTLUX_THINK_MODE", "auto")
	t.Setenv("STARTLUX_GATE", "0.7")
	t.Setenv("STARTLUX_THINK_BUDGET", "512")

	c2, err := NewClient()
	if err != nil {
		t.Fatal(err)
	}
	q, err := NoulQuestion("Is spam?", "yes", "no")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c2.SystemOne(t.Context(), Request{
		Model: DefaultModel,
		State: State{
			SchemaVersion: StateSchemaVersion,
			Email: EmailState{
				FromName: "A", FromAddress: "a@b.c", To: []string{"c@d.e"},
				Subject: "s", Date: "d", BodyText: "hello", Snippet: "hello",
			},
			Owner: OwnerState{
				Addresses: []string{"c@d.e"}, Note: "note",
				KnownSenders: []string{}, CampusDomains: []string{},
			},
			Taxonomy: map[string]TaxonomyTerm{"spam": {Name: "垃圾邮件", Description: "bulk ads"}},
		},
		Questions: map[string]Question{"safety.spam": q},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "" {
		t.Fatalf("expected no Authorization header for local StartLux, got %q", gotAuth)
	}
	if gotReq.ThinkMode != "auto" || gotReq.Gate == nil || *gotReq.Gate != 0.7 || gotReq.ThinkBudget == nil || *gotReq.ThinkBudget != 512 {
		t.Fatalf("unexpected StartLux controls: %+v", gotReq)
	}
	if resp.Model != "StartLux-Decision-v1.1-4B-AutoThink" {
		t.Fatalf("resp.Model = %q", resp.Model)
	}
}

func TestDecisionGenericEnvVars(t *testing.T) {
	t.Setenv("DECISION_ENDPOINT", "https://decision.example/v1/decisions")
	t.Setenv("STARTLUX_ENDPOINT", "http://127.0.0.1:8000/v1/systemone")
	t.Setenv("DECISION_MODEL", "decision-model-1")
	t.Setenv("STARTLUX_MODEL", "legacy-model")
	t.Setenv("DECISION_API_KEY", "decision-secret")
	t.Setenv("STARTLUX_API_KEY", "legacy-secret")
	t.Setenv("DECISION_THINK_MODE", "never")
	t.Setenv("DECISION_GATE", "0.6")
	t.Setenv("DECISION_THINK_BUDGET", "256")
	t.Setenv("DECISION_MIX", "0.5")
	t.Setenv("DECISION_TIMEOUT", "45s")

	c, err := NewClient()
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c.Endpoint != "https://decision.example/v1/decisions" {
		t.Fatalf("endpoint = %q", c.Endpoint)
	}
	if c.Model != "decision-model-1" {
		t.Fatalf("model = %q", c.Model)
	}
	if c.APIKey != "decision-secret" {
		t.Fatalf("api key = %q", c.APIKey)
	}
	if c.ThinkMode != "never" || c.Gate == nil || *c.Gate != 0.6 || c.ThinkBudget == nil || *c.ThinkBudget != 256 || c.Mix == nil || *c.Mix != 0.5 {
		t.Fatalf("unexpected client controls: %+v", c)
	}
	if c.HTTPClient.Timeout.String() != "45s" {
		t.Fatalf("timeout = %v", c.HTTPClient.Timeout)
	}
}

func TestResolveAPIKeyScopedToEndpointNamespace(t *testing.T) {
	clearEnv := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{
			"DECISION_ENDPOINT", "STARTLUX_ENDPOINT", "TYPESAFE_ENDPOINT",
			"DECISION_API_KEY", "STARTLUX_API_KEY", "TYPESAFE_API_KEY",
			"MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT", "MAILBOXBOY_REQUIRE_DECISION_ENDPOINT",
		} {
			t.Setenv(k, "")
		}
	}

	t.Run("different-server legacy key is not sent cross-host", func(t *testing.T) {
		clearEnv(t)
		var gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "test-model",
				"answers": map[string]any{
					"safety.spam": map[string]any{"type": "noul", "noul": 0.05},
				},
			})
		}))
		defer srv.Close()

		t.Setenv("DECISION_ENDPOINT", srv.URL)
		t.Setenv("STARTLUX_ENDPOINT", "https://legacy.example/v1/systemone")
		t.Setenv("STARTLUX_API_KEY", "legacy-startlux-secret")

		c, err := NewClient()
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if c.APIKey != "" {
			t.Fatalf("expected empty APIKey for DECISION_ENDPOINT with different-host STARTLUX_ENDPOINT, got %q", c.APIKey)
		}
		q, err := NoulQuestion("Is spam?", "yes", "no")
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.SystemOne(t.Context(), Request{
			Model: DefaultModel,
			State: State{
				SchemaVersion: StateSchemaVersion,
				Email: EmailState{
					FromName: "A", FromAddress: "a@example.com", To: []string{"b@example.com"},
					Subject: "s", Date: "d", BodyText: "hello", Snippet: "hello",
				},
				Owner: OwnerState{
					Addresses: []string{"b@example.com"}, Note: "note",
					KnownSenders: []string{}, CampusDomains: []string{},
				},
			},
			Questions: map[string]Question{"safety.spam": q},
		})
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if gotAuth != "" {
			t.Fatalf("unexpected Authorization header sent across hosts: %q", gotAuth)
		}
	})

	t.Run("same-server legacy key is reused when origins match", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("DECISION_ENDPOINT", "https://decision.example/v1/decisions")
		t.Setenv("STARTLUX_ENDPOINT", "https://DECISION.EXAMPLE:443/v1/systemone")
		t.Setenv("STARTLUX_API_KEY", "same-server-secret")

		c, err := NewClient()
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if c.Endpoint != "https://decision.example/v1/decisions" {
			t.Fatalf("endpoint = %q", c.Endpoint)
		}
		if c.APIKey != "same-server-secret" {
			t.Fatalf("api key = %q, want same-server-secret", c.APIKey)
		}

		// Scheme downgrade (https -> http) must not reuse the key.
		t.Setenv("DECISION_ENDPOINT", "http://decision.example/v1/decisions")
		c2, err := NewClient()
		if err != nil {
			t.Fatalf("NewClient downgrade: %v", err)
		}
		if c2.APIKey != "" {
			t.Fatalf("scheme downgrade should not reuse https key, got %q", c2.APIKey)
		}
	})

	t.Run("same-server default origin allows unbound legacy and bare keys", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("DECISION_ENDPOINT", "http://127.0.0.1:8000/v1/decisions")
		t.Setenv("STARTLUX_API_KEY", "local-secret")

		c, err := NewClient()
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if c.APIKey != "local-secret" {
			t.Fatalf("api key = %q, want local-secret", c.APIKey)
		}

		// Bare key stored in TYPESAFE_API_KEY by LoadDotEnv also works for default origin.
		t.Setenv("STARTLUX_API_KEY", "")
		t.Setenv("TYPESAFE_API_KEY", "sk-bare-local")
		c2, err := NewClient()
		if err != nil {
			t.Fatalf("NewClient bare key: %v", err)
		}
		if c2.APIKey != "sk-bare-local" {
			t.Fatalf("api key = %q, want sk-bare-local", c2.APIKey)
		}
	})

	t.Run("ambiguous unbound legacy or bare key with remote endpoint returns actionable error", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			keyVar string
			keyVal string
		}{
			{"unbound STARTLUX_API_KEY", "STARTLUX_API_KEY", "legacy-secret"},
			{"bare TYPESAFE_API_KEY", "TYPESAFE_API_KEY", "sk-bare-secret"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				clearEnv(t)
				t.Setenv("DECISION_ENDPOINT", "https://decision.example/v1/decisions")
				t.Setenv(tc.keyVar, tc.keyVal)

				_, err := NewClient()
				if err == nil {
					t.Fatalf("expected actionable error for %s with remote DECISION_ENDPOINT", tc.name)
				}
				if !strings.Contains(err.Error(), "DECISION_API_KEY") || !strings.Contains(err.Error(), tc.keyVar) {
					t.Fatalf("error should guide migration, got: %v", err)
				}
				if strings.Contains(err.Error(), tc.keyVal) {
					t.Fatalf("error must never leak secret value: %v", err)
				}
			})
		}
	})

	t.Run("MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT fails fast when unset", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT", "true")
		t.Setenv("DECISION_API_KEY", "unused-secret")

		if _, err := NewClient(); err == nil || !strings.Contains(err.Error(), "DECISION_ENDPOINT") {
			t.Fatalf("expected missing DECISION_ENDPOINT error, got %v", err)
		}

		// Explicit STARTLUX_ENDPOINT satisfies the requirement for legacy Compose .env files.
		t.Setenv("STARTLUX_ENDPOINT", "https://legacy.example/v1/systemone")
		t.Setenv("DECISION_API_KEY", "")
		t.Setenv("STARTLUX_API_KEY", "legacy-key")
		c, err := NewClient()
		if err != nil {
			t.Fatalf("legacy STARTLUX_ENDPOINT should satisfy requirement: %v", err)
		}
		if c.Endpoint != "https://legacy.example/v1/systemone" || c.APIKey != "legacy-key" {
			t.Fatalf("unexpected client: %+v", c)
		}
	})
}
