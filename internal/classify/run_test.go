package classify_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"mailbox-labeler/configs"
	"mailbox-labeler/internal/classify"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

func TestRunWithFakeJev(t *testing.T) {
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../testdata/eml/tuition_en.eml")
	if err != nil {
		t.Fatal(err)
	}
	email, err := mail.ParseEML(raw)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req typesafe.Request
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("req: %v", err)
			http.Error(w, err.Error(), 400)
			return
		}
		if err := typesafe.ValidateRequest(req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		answers := map[string]any{}
		for id, q := range req.Questions {
			switch q.Type {
			case "noul":
				n := 0.05
				if id == "label.campus" || id == "label.finance" {
					n = 0.9
				}
				answers[id] = map[string]any{"type": "noul", "noul": n}
			case "choice":
				answers[id] = map[string]any{
					"type": "choice", "choice": "campus", "confidence": 0.88,
					"probabilities": map[string]float64{"campus": 0.62, "finance": 0.34, "other": 0.04},
				}
			case "score":
				conf := 0.85
				sc := 1.0
				answers[id] = map[string]any{
					"type": "score", "score": sc, "confidence": conf,
					"legend":        map[string]string{"0": "a", "1": "b", "2": "c"},
					"probabilities": map[string]float64{"0": 0.05, "1": 0.8, "2": 0.15},
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "jev-1.13.0",
			"answers": answers,
			"usage":   map[string]any{"input_tokens": 20, "output_tokens": 5},
		})
	}))
	defer srv.Close()

	client := &typesafe.Client{
		Endpoint:   srv.URL,
		APIKey:     "fake",
		HTTPClient: srv.Client(),
		Retry:      typesafe.DefaultRetryPolicy(),
	}
	_, _, dec, err := classify.Run(t.Context(), doc, email, client)
	if err != nil {
		t.Fatal(err)
	}
	if dec.DumpToSpam {
		t.Fatal("tuition should not dump")
	}
	got := map[string]bool{}
	for _, l := range dec.Labels {
		got[l] = true
	}
	for _, want := range []string{"校园", "金融"} {
		if !got[want] {
			t.Fatalf("missing %s in %v", want, dec.Labels)
		}
	}
}

func TestMailStripsQuotesAndListUnsubscribe(t *testing.T) {
	raw := []byte("From: A <a@b.c>\r\nTo: c@d.e\r\nSubject: hi\r\nList-Unsubscribe: <mailto:x>\r\n\r\nHello\r\n> quoted\r\nOn Tue wrote:\r\nold\r\n")
	email, err := mail.ParseEML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !email.ListUnsubscribe {
		t.Fatal("expected list-unsubscribe")
	}
	if email.FromAddress != "a@b.c" {
		t.Fatalf("from=%s", email.FromAddress)
	}
}
