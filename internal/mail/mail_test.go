package mail_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mailboxboy/internal/mail"
)

func TestParseChineseEML(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "eml", "personal_zh.eml"))
	if err != nil {
		t.Fatal(err)
	}
	email, err := mail.ParseEML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if email.FromAddress != "advisor@university.edu" {
		t.Fatalf("from=%s", email.FromAddress)
	}
	if !strings.Contains(email.BodyText, "组会") {
		t.Fatalf("body=%s", email.BodyText)
	}
}

func TestDomainOf(t *testing.T) {
	if mail.DomainOf("a@University.EDU") != "university.edu" {
		t.Fatal(mail.DomainOf("a@University.EDU"))
	}
}
