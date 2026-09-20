package policy_test

import (
	"testing"

	"mailboxboy/configs"
	"mailboxboy/internal/config"
	"mailboxboy/internal/mail"
	"mailboxboy/internal/policy"
	"mailboxboy/internal/taxonomy"
	"mailboxboy/internal/typesafe"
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

func mustDoc(t *testing.T) taxonomy.Document {
	t.Helper()
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
