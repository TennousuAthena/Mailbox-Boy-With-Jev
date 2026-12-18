package typesafe

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	t.Setenv("DECISION_DEFAULT_ENDPOINT", "")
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
			"DECISION_ENDPOINT", "STARTLUX_ENDPOINT", "TYPESAFE_ENDPOINT", "DECISION_DEFAULT_ENDPOINT",
			"DECISION_API_KEY", "STARTLUX_API_KEY", "TYPESAFE_API_KEY",
		} {
			t.Setenv(k, "")
		}
	}

	t.Run("DECISION_ENDPOINT does not send STARTLUX_API_KEY", func(t *testing.T) {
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
		t.Setenv("TYPESAFE_API_KEY", "legacy-typesafe-secret")

		c, err := NewClient()
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if c.APIKey != "" {
			t.Fatalf("expected empty APIKey for DECISION_ENDPOINT without DECISION_API_KEY, got %q", c.APIKey)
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
			t.Fatalf("unexpected Authorization header sent across namespaces: %q", gotAuth)
		}
	})

	t.Run("STARTLUX_ENDPOINT uses only STARTLUX_API_KEY", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("STARTLUX_ENDPOINT", "https://legacy.example/v1/systemone")
		t.Setenv("DECISION_API_KEY", "other-decision-secret")
		t.Setenv("TYPESAFE_API_KEY", "other-typesafe-secret")
		if got := ResolveAPIKey(); got != "" {
			t.Fatalf("expected empty key, got %q", got)
		}
		t.Setenv("STARTLUX_API_KEY", "matched-startlux-secret")
		if got := ResolveAPIKey(); got != "matched-startlux-secret" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("DECISION_DEFAULT_ENDPOINT acts as fallback and preserves legacy key", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("DECISION_DEFAULT_ENDPOINT", "http://host.docker.internal:8000/v1/systemone")
		t.Setenv("STARTLUX_API_KEY", "host-local-secret")

		c, err := NewClient()
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if c.Endpoint != "http://host.docker.internal:8000/v1/systemone" {
			t.Fatalf("endpoint = %q", c.Endpoint)
		}
		if c.APIKey != "host-local-secret" {
			t.Fatalf("api key = %q", c.APIKey)
		}

		// Explicit legacy endpoint overrides DECISION_DEFAULT_ENDPOINT.
		t.Setenv("STARTLUX_ENDPOINT", "https://remote.example/v1/systemone")
		if got := NormalizeEndpoint(ResolveRawEndpoint()); got != "https://remote.example/v1/systemone" {
			t.Fatalf("explicit STARTLUX_ENDPOINT should override default, got %q", got)
		}
		// Explicit DECISION_ENDPOINT overrides both.
		t.Setenv("DECISION_ENDPOINT", "https://decision.example/v1/decisions")
		if got := NormalizeEndpoint(ResolveRawEndpoint()); got != "https://decision.example/v1/decisions" {
			t.Fatalf("explicit DECISION_ENDPOINT should override all, got %q", got)
		}
		if got := ResolveAPIKey(); got != "" {
			t.Fatalf("DECISION_ENDPOINT must not reuse STARTLUX_API_KEY, got %q", got)
		}
	})
}
