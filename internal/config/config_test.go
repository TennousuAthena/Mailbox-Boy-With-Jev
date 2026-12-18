package config

import "testing"

func TestResolveMode(t *testing.T) {
	t.Setenv("MAILBOX_LABELER_MODE", "")
	t.Setenv("MAILBOXBOY_MODE", "")
	t.Setenv("IMAP_HOST", "")
	t.Setenv("IMAP_USER", "")

	m, err := ResolveMode("")
	if err != nil || m != ModeStandalone {
		t.Fatalf("default mode = %q, %v; want %q", m, err, ModeStandalone)
	}

	t.Setenv("IMAP_HOST", "imap.gmail.com")
	m, err = ResolveMode("")
	if err != nil || m != ModeIMAP {
		t.Fatalf("auto imap mode = %q, %v; want %q", m, err, ModeIMAP)
	}

	// Explicit flag overrides env auto-detection.
	m, err = ResolveMode("standalone")
	if err != nil || m != ModeStandalone {
		t.Fatalf("explicit standalone = %q, %v", m, err)
	}

	// Alias works.
	m, err = ResolveMode("gmail")
	if err != nil || m != ModeStandalone {
		t.Fatalf("alias gmail = %q, %v", m, err)
	}

	// Explicit env MAILBOX_LABELER_MODE=standalone overrides IMAP_HOST.
	t.Setenv("MAILBOX_LABELER_MODE", "standalone")
	m, err = ResolveMode("")
	if err != nil || m != ModeStandalone {
		t.Fatalf("env standalone = %q, %v", m, err)
	}

	// Legacy MAILBOXBOY_MODE alias still works when MAILBOX_LABELER_MODE is unset.
	t.Setenv("MAILBOX_LABELER_MODE", "")
	t.Setenv("MAILBOXBOY_MODE", "standalone")
	m, err = ResolveMode("")
	if err != nil || m != ModeStandalone {
		t.Fatalf("legacy env standalone = %q, %v", m, err)
	}

	if _, err := ResolveMode("pop3"); err == nil {
		t.Fatal("expected error for invalid mode")
	}
}

func TestLoadIMAPConfigAndNormalize(t *testing.T) {
	t.Setenv("IMAP_HOST", "imap.example.com")
	t.Setenv("IMAP_USER", "tester@example.com")
	t.Setenv("IMAP_PASS", "")
	t.Setenv("IMAP_PASSWORD", "auth-code-123")
	t.Setenv("IMAP_TLS", "tls")
	t.Setenv("IMAP_LABEL_MODE", "move")
	t.Setenv("IMAP_IDLE", "false")

	cfg := LoadIMAPConfig()
	if cfg.Host != "imap.example.com:993" {
		t.Fatalf("host = %q", cfg.Host)
	}
	if cfg.Pass != "auth-code-123" {
		t.Fatalf("pass = %q", cfg.Pass)
	}
	if cfg.Inbox != "INBOX" || cfg.LabelMode != "move" || cfg.Idle {
		t.Fatalf("cfg = %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	if got := NormalizeIMAPAddr("imap.example.com", "starttls"); got != "imap.example.com:143" {
		t.Fatalf("starttls addr = %q", got)
	}
	if got := NormalizeIMAPAddr("127.0.0.1:1143", "insecure"); got != "127.0.0.1:1143" {
		t.Fatalf("explicit port = %q", got)
	}
}
