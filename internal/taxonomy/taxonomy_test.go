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
