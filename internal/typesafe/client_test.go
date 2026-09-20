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
