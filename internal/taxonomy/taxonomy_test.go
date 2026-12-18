package taxonomy_test

import (
	"testing"

	"mailbox-labeler/configs"
	"mailbox-labeler/internal/taxonomy"
)

func TestParseDefault(t *testing.T) {
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	if !doc.SpamEnabled() || !doc.FraudEnabled() {
		t.Fatal("safety should start on")
	}
	if doc.PackVersion() == "" {
		t.Fatal("missing pack version")
	}
	v1 := doc.PackVersion()
	doc.Labels[0].Description += " extra"
	if doc.PackVersion() == v1 {
		t.Fatal("description change should bump pack version")
	}
}

func TestToggleSafetyStillValid(t *testing.T) {
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.SetSafetyEnabled("spam", false); err != nil {
		t.Fatal(err)
	}
	if doc.SpamEnabled() {
		t.Fatal("spam still on")
	}
}

func TestCustomLabelValidationAndStandalone(t *testing.T) {
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := doc.LabelByID("needs_reply"); !ok || !l.IsStandalone() {
		t.Fatalf("needs_reply should be standalone: %+v", l)
	}

	// Reserved ID "other" must be rejected so compact mode cannot collide.
	docOther := doc
	docOther.Labels = []taxonomy.Label{{
		ID: "other", Enabled: true, Type: "noul", Name: "Other", Gmail: "Other",
		Threshold: 0.65, Description: "Catch-all",
	}}
	if err := taxonomy.Validate(docOther); err == nil {
		t.Fatal("expected reserved id 'other' to fail validation")
	}

	// Threshold > 1 must be rejected.
	docHigh := doc
	docHigh.Labels = []taxonomy.Label{{
		ID: "clients", Enabled: true, Type: "noul", Name: "Clients", Gmail: "Clients",
		Threshold: 1.5, Description: "Client mail",
	}}
	if err := taxonomy.Validate(docHigh); err == nil {
		t.Fatal("expected threshold > 1 to fail validation")
	}

	// Empty label list is valid when safety checks remain enabled.
	docEmpty := doc
	docEmpty.Labels = []taxonomy.Label{}
	if err := taxonomy.Validate(docEmpty); err != nil {
		t.Fatalf("empty labels with safety enabled should be valid: %v", err)
	}
	docEmpty.Safety.Spam.Enabled = false
	docEmpty.Safety.Fraud.Enabled = false
	if err := taxonomy.Validate(docEmpty); err == nil {
		t.Fatal("empty labels with all safety disabled should fail validation")
	}
}
