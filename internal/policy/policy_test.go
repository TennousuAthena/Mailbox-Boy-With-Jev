package policy_test

import (
	"testing"

	"mailbox-labeler/configs"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

func noul(v float64) typesafe.Answer {
	return typesafe.Answer{Type: "noul", Noul: &v}
}

func score(v, conf float64) typesafe.Answer {
	return typesafe.Answer{
		Type: "score", Score: &v, Confidence: &conf,
		Legend:        map[string]string{"0": "a", "1": "b", "2": "c"},
		Probabilities: map[string]float64{"0": 0.1, "1": 0.2, "2": 0.7},
	}
}

func TestDumpSpamShortCircuitsLifeLabels(t *testing.T) {
	doc := mustDoc(t)
	email := mail.Email{FromAddress: "evil@phish.example"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.05),
		typesafe.QuestionSafetyFraud: noul(0.95),
		"label.finance":              noul(0.99),
		"scale.notice_level":         score(2, 0.9),
	}}
	dec := policy.Decide(doc, email, resp)
	if !dec.DumpToSpam || !dec.RemoveInbox {
		t.Fatalf("expected dump: %+v", dec)
	}
	if dec.ApplyLife {
		t.Fatal("should not apply life labels")
	}
	foundFinance := false
	for _, l := range dec.Labels {
		if l == "金融" {
			foundFinance = true
		}
	}
	if foundFinance {
		t.Fatalf("finance should not be applied: %v", dec.Labels)
	}
	foundSec := false
	for _, l := range dec.Labels {
		if l == config.SecurityLabel {
			foundSec = true
		}
	}
	if !foundSec {
		t.Fatalf("expected security label, got %v", dec.Labels)
	}
}

func TestSafetyOffDoesNotDump(t *testing.T) {
	doc := mustDoc(t)
	doc.Safety.Spam.Enabled = false
	doc.Safety.Fraud.Enabled = false
	email := mail.Email{FromAddress: "evil@phish.example"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam: noul(0.99),
		"label.campus":              noul(0.8),
	}}
	dec := policy.Decide(doc, email, resp)
	if dec.DumpToSpam {
		t.Fatal("dump despite safety off")
	}
	ok := false
	for _, l := range dec.Labels {
		if l == "校园" {
			ok = true
		}
	}
	if !ok {
		t.Fatalf("expected campus, got %v", dec.Labels)
	}
}

func TestKnownSenderVeto(t *testing.T) {
	doc := mustDoc(t)
	doc.Owner.CampusDomains = []string{"university.edu"}
	email := mail.Email{FromAddress: "bursar@university.edu"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.9),
		typesafe.QuestionSafetyFraud: noul(0.2),
		"label.campus":               noul(0.9),
	}}
	dec := policy.Decide(doc, email, resp)
	if dec.DumpToSpam {
		t.Fatal("campus domain should veto dump")
	}
	if !dec.NeedsReview {
		t.Fatal("expected review")
	}
}

func TestMultiLabelTuition(t *testing.T) {
	doc := mustDoc(t)
	email := mail.Email{FromAddress: "bursar@university.edu"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.02),
		typesafe.QuestionSafetyFraud: noul(0.02),
		"label.campus":               noul(0.92),
		"label.finance":              noul(0.88),
		"scale.notice_level":         score(1, 0.85),
	}}
	dec := policy.Decide(doc, email, resp)
	want := map[string]bool{"校园": true, "金融": true, "通知/重要": true}
	for _, l := range dec.Labels {
		delete(want, l)
	}
	if len(want) != 0 {
		t.Fatalf("missing %v from %v", want, dec.Labels)
	}
}

func TestUrgentNoticeReplacesImportant(t *testing.T) {
	doc := mustDoc(t)
	email := mail.Email{FromAddress: "security@bank.example"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.02),
		typesafe.QuestionSafetyFraud: noul(0.02),
		"label.finance":              noul(0.90),
		"scale.notice_level":         score(2, 0.9),
	}}
	dec := policy.Decide(doc, email, resp)
	got := map[string]bool{}
	for _, l := range dec.Labels {
		got[l] = true
	}
	if !got["通知/紧急"] {
		t.Fatalf("missing 紧急: %v", dec.Labels)
	}
	if got["通知/重要"] {
		t.Fatalf("urgent should not also apply 重要: %v", dec.Labels)
	}
}

func TestRoutineNoticeDoesNotApplyBaseLabel(t *testing.T) {
	doc := mustDoc(t)
	email := mail.Email{FromAddress: "alerts@bank.example"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.02),
		typesafe.QuestionSafetyFraud: noul(0.02),
		"label.finance":              noul(0.90),
		"scale.notice_level":         score(0, 0.9),
	}}
	dec := policy.Decide(doc, email, resp)
	for _, l := range dec.Labels {
		if l == "通知" {
			t.Fatalf("routine notice must not apply 通知: %v", dec.Labels)
		}
	}
	if dec.NeedsReview {
		t.Fatal("finance should keep routine notice off review")
	}
}

func TestRoutineNoticeAloneIsNotReview(t *testing.T) {
	doc := mustDoc(t)
	email := mail.Email{FromAddress: "noreply@example.com"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.02),
		typesafe.QuestionSafetyFraud: noul(0.02),
		"scale.notice_level":         score(0, 0.9),
	}}
	dec := policy.Decide(doc, email, resp)
	if dec.NeedsReview {
		t.Fatalf("routine notice is a valid outcome: %+v", dec)
	}
	for _, l := range dec.Labels {
		if l == "通知" || l == config.ReviewLabel {
			t.Fatalf("unexpected label %s in %v", l, dec.Labels)
		}
	}
}

func TestSafetyAboveThresholdNoDumpMarksReviewAndSecurity(t *testing.T) {
	doc := mustDoc(t)
	doc.Safety.Spam.DumpToGmailSpam = false
	doc.Safety.Fraud.DumpToGmailSpam = false
	email := mail.Email{FromAddress: "evil@phish.example"}
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.10),
		typesafe.QuestionSafetyFraud: noul(0.95),
		"label.finance":              noul(0.80),
	}}
	dec := policy.Decide(doc, email, resp)
	if dec.DumpToSpam || dec.RemoveInbox {
		t.Fatalf("must not dump when dump_to_gmail_spam=false: %+v", dec)
	}
	if !dec.NeedsReview {
		t.Fatalf("expected NeedsReview: %+v", dec)
	}
	got := map[string]bool{}
	for _, l := range dec.Labels {
		got[l] = true
	}
	if !got[config.ReviewLabel] || !got[config.SecurityLabel] {
		t.Fatalf("expected review and security labels, got %v", dec.Labels)
	}
}

func TestCompactChoiceMultiLabelAndOther(t *testing.T) {
	doc := mustDoc(t)
	email := mail.Email{FromAddress: "bursar@university.edu"}
	conf := 0.85
	resp := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.02),
		typesafe.QuestionSafetyFraud: noul(0.02),
		typesafe.QuestionChoiceCategory: {
			Type:          "choice",
			Choice:        "campus",
			Confidence:    &conf,
			Probabilities: map[string]float64{"campus": 0.58, "finance": 0.34, "other": 0.08},
		},
		"label.needs_reply":  noul(0.10),
		"scale.notice_level": score(1, 0.85),
	}}
	dec := policy.Decide(doc, email, resp)
	got := map[string]bool{}
	for _, l := range dec.Labels {
		got[l] = true
	}
	for _, want := range []string{"校园", "金融", "通知/重要"} {
		if !got[want] {
			t.Fatalf("missing %s in %v", want, dec.Labels)
		}
	}

	// "other" dominant -> no review noise
	respOther := &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.02),
		typesafe.QuestionSafetyFraud: noul(0.02),
		typesafe.QuestionChoiceCategory: {
			Type:          "choice",
			Choice:        "other",
			Confidence:    &conf,
			Probabilities: map[string]float64{"other": 0.85, "work": 0.15},
		},
		"label.needs_reply":  noul(0.05),
		"scale.notice_level": score(0, 0.9),
	}}
	decOther := policy.Decide(doc, email, respOther)
	if decOther.NeedsReview || len(decOther.Labels) != 0 {
		t.Fatalf("expected clean no-label for other, got %+v", decOther)
	}
}

func TestSafetyOnlyAndCustomStandaloneLabels(t *testing.T) {
	doc := mustDoc(t)
	email := mail.Email{FromAddress: "hello@example.com"}

	// Safety-only (0 enabled user labels): clean email must NOT be forced to 待复核.
	safetyOnly := doc
	safetyOnly.Labels = []taxonomy.Label{}
	dec := policy.Decide(safetyOnly, email, &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.05),
		typesafe.QuestionSafetyFraud: noul(0.02),
	}})
	if dec.NeedsReview || len(dec.Labels) != 0 {
		t.Fatalf("safety-only clean email should not require review: %+v", dec)
	}

	// Custom standalone label fires independently alongside choice.category.
	custom := doc
	custom.Labels = []taxonomy.Label{
		{ID: "clients", Enabled: true, Type: "noul", Name: "Clients", Gmail: "Clients", Threshold: 0.65, Description: "Client mail"},
		{ID: "bills", Enabled: true, Type: "noul", Name: "Bills", Gmail: "Bills", Threshold: 0.65, Description: "Bills"},
		{ID: "action_required", Enabled: true, Standalone: true, Type: "noul", Name: "Action", Gmail: "Action", Threshold: 0.70, Description: "Needs action"},
	}
	conf := 0.90
	decCustom := policy.Decide(custom, email, &typesafe.Response{Answers: map[string]typesafe.Answer{
		typesafe.QuestionSafetySpam:  noul(0.01),
		typesafe.QuestionSafetyFraud: noul(0.01),
		typesafe.QuestionChoiceCategory: {
			Type:          "choice",
			Choice:        "clients",
			Confidence:    &conf,
			Probabilities: map[string]float64{"clients": 0.85, "bills": 0.10, "other": 0.05},
		},
		"label.action_required": noul(0.88),
	}})
	got := map[string]bool{}
	for _, l := range decCustom.Labels {
		got[l] = true
	}
	if !got["Clients"] || !got["Action"] || decCustom.NeedsReview {
		t.Fatalf("expected Clients + Action without review, got %+v", decCustom)
	}
}

func mustDoc(t *testing.T) taxonomy.Document {
	t.Helper()
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
