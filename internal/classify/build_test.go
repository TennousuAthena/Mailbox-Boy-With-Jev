package classify_test

import (
	"os"
	"strings"
	"testing"

	"mailbox-labeler/configs"
	"mailbox-labeler/internal/classify"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

func TestBuildRequestDefaultTaxonomyValidates(t *testing.T) {
	t.Setenv("MAILBOX_LABELER_PACK_MODE", "full")
	t.Setenv("MAILBOXBOY_PACK_MODE", "")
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
	req, err := classify.BuildRequest(doc, email)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := req.Questions[typesafe.QuestionSafetySpam]; !ok {
		t.Fatal("missing safety.spam")
	}
	if _, ok := req.Questions["label.campus"]; !ok {
		t.Fatal("missing campus")
	}
	if _, ok := req.Questions["scale.notice_level"]; !ok {
		t.Fatal("missing notice scale")
	}
	instr := req.Questions["label.campus"].Instructions
	if !strings.Contains(instr, "`taxonomy.campus.description`") {
		t.Fatalf("instructions missing path: %s", instr)
	}
}

func TestDisabledSafetyOmitsQuestions(t *testing.T) {
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	doc.Safety.Spam.Enabled = false
	doc.Safety.Fraud.Enabled = false
	email := mail.Email{
		FromAddress: "a@b.c", To: []string{"c@d.e"}, Subject: "s", BodyText: "hello", Snippet: "hello",
	}
	req, err := classify.BuildRequest(doc, email)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := req.Questions[typesafe.QuestionSafetySpam]; ok {
		t.Fatal("spam question should be omitted")
	}
	if _, ok := req.Questions[typesafe.QuestionSafetyFraud]; ok {
		t.Fatal("fraud question should be omitted")
	}
	if _, ok := req.State.Taxonomy["spam"]; ok {
		t.Fatal("spam term should be omitted from state")
	}
}

func TestCustomLabelDescriptionIsInState(t *testing.T) {
	t.Setenv("MAILBOX_LABELER_PACK_MODE", "full")
	t.Setenv("MAILBOXBOY_PACK_MODE", "")
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	doc.Safety.Spam.Enabled = false
	doc.Safety.Fraud.Enabled = false
	doc.Labels = []taxonomy.Label{{
		ID: "pets", Enabled: true, Type: "noul", Name: "宠物",
		Description: "Mail about the owner's cat.", Threshold: 0.65,
		Gmail: "宠物",
	}}
	req, err := classify.BuildRequest(doc, mail.Email{FromAddress: "a@b.c", To: []string{"x@y.z"}, Subject: "cat", BodyText: "feed the cat", Snippet: "feed the cat"})
	if err != nil {
		t.Fatal(err)
	}
	term, ok := req.State.Taxonomy["pets"]
	if !ok || term.Description != "Mail about the owner's cat." {
		t.Fatalf("taxonomy: %+v", req.State.Taxonomy)
	}
	if !strings.Contains(req.Questions["label.pets"].Instructions, "`taxonomy.pets.description`") {
		t.Fatal(req.Questions["label.pets"].Instructions)
	}
}

func TestBuildRequestCompactChoicePack(t *testing.T) {
	t.Setenv("MAILBOX_LABELER_PACK_MODE", "compact")
	t.Setenv("MAILBOXBOY_PACK_MODE", "")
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
	req, err := classify.BuildRequest(doc, email)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Questions) != 5 {
		t.Fatalf("compact mode should send 5 questions (spam, fraud, choice.category, needs_reply, notice_level), got %d: %v", len(req.Questions), req.Questions)
	}
	if _, ok := req.Questions[typesafe.QuestionChoiceCategory]; !ok {
		t.Fatal("missing choice.category")
	}
	if len(req.State.Taxonomy) != 0 {
		t.Fatalf("compact mode should omit redundant state.taxonomy, got %d terms", len(req.State.Taxonomy))
	}
	if req.State.Email.Snippet != "" {
		t.Fatalf("compact mode should clear duplicate snippet when body_text is non-empty, got %q", req.State.Email.Snippet)
	}
}

func TestBuildRequestCompactCustomStandaloneAndEmptyLabels(t *testing.T) {
	t.Setenv("MAILBOX_LABELER_PACK_MODE", "compact")
	t.Setenv("MAILBOXBOY_PACK_MODE", "")

	base, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	email := mail.Email{
		FromAddress: "client@example.com", To: []string{"owner@example.com"},
		Subject: "Contract review", BodyText: "Please sign by Friday.", Snippet: "Please sign",
	}

	// Custom categories + custom standalone action label.
	custom := base
	custom.Labels = []taxonomy.Label{
		{ID: "clients", Enabled: true, Type: "noul", Name: "Clients", Gmail: "Clients", Threshold: 0.65, Description: "Client project mail"},
		{ID: "bills", Enabled: true, Type: "noul", Name: "Bills", Gmail: "Bills", Threshold: 0.65, Description: "Invoices and utility bills"},
		{ID: "action_required", Enabled: true, Standalone: true, Type: "noul", Name: "Action", Gmail: "Action", Threshold: 0.7, Description: "Requires an explicit action"},
	}
	req, err := classify.BuildRequest(custom, email)
	if err != nil {
		t.Fatalf("BuildRequest custom: %v", err)
	}
	if _, ok := req.Questions[typesafe.QuestionChoiceCategory]; !ok {
		t.Fatal("expected choice.category for custom non-standalone categories")
	}
	if _, ok := req.Questions["label.action_required"]; !ok {
		t.Fatal("expected standalone label.action_required question in compact mode")
	}
	if strings.Contains(string(req.Questions[typesafe.QuestionChoiceCategory].Criteria), `"action_required"`) {
		t.Fatal("standalone label should not be folded into choice.category")
	}

	// Empty user labels (safety-only mode) still builds a valid request.
	safetyOnly := base
	safetyOnly.Labels = []taxonomy.Label{}
	reqSafety, err := classify.BuildRequest(safetyOnly, email)
	if err != nil {
		t.Fatalf("BuildRequest safety-only: %v", err)
	}
	if len(reqSafety.Questions) != 2 {
		t.Fatalf("expected 2 safety questions, got %d: %v", len(reqSafety.Questions), reqSafety.Questions)
	}
}
