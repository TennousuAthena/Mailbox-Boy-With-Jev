package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseServeArgsDefaults(t *testing.T) {
	t.Setenv("MAILBOXBOY_MODE", "")
	t.Setenv("IMAP_HOST", "")
	t.Setenv("IMAP_USER", "")
	t.Setenv("IMAP_IDLE", "")
	t.Setenv("MAILBOXBOY_LISTEN", "")
	t.Setenv("MAILBOXBOY_POLL", "")
	t.Setenv("GMAIL_PUBSUB_TOPIC", "")
	t.Setenv("MAILBOXBOY_WEBHOOK_TOKEN", "")
	o, err := parseServeArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.mode != "standalone" || o.listen != ":8080" || o.poll != 5*time.Second || !o.apply || !o.idle {
		t.Fatalf("%+v", o)
	}
}

func TestParseServeArgsFlags(t *testing.T) {
	t.Setenv("MAILBOXBOY_MODE", "")
	t.Setenv("IMAP_HOST", "")
	t.Setenv("IMAP_USER", "")
	o, err := parseServeArgs([]string{"--mode", "imap", "--listen", "127.0.0.1:9", "--poll", "2s", "--no-apply", "--no-idle", "--max", "7", "--topic", "projects/p/topics/t"})
	if err != nil {
		t.Fatal(err)
	}
	if o.mode != "imap" || o.listen != "127.0.0.1:9" || o.poll != 2*time.Second || o.apply || o.idle || o.max != 7 || o.topic != "projects/p/topics/t" {
		t.Fatalf("%+v", o)
	}
}

func TestStatusReportsModeAndStrategy(t *testing.T) {
	s := &liveServer{
		opts:       serveOpts{mode: "imap", apply: true, poll: 5 * time.Second, idle: true},
		kick:       make(chan struct{}, 1),
		idleActive: true,
	}
	s.info.Backend = "imap.gmail.com:993"
	s.info.Strategy = "gmail-labels"

	req := httptest.NewRequest(http.MethodGet, "/status", nil)
	rec := httptest.NewRecorder()
	s.handleStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`"mode":"imap"`, `"strategy":"gmail-labels"`, `"idle_active":true`} {
		if !strings.Contains(body, want) {
			t.Fatalf("status body %s missing %s", body, want)
		}
	}
}

func TestWebhookAuthAndKick(t *testing.T) {
	s := &liveServer{
		opts: serveOpts{token: "secret", apply: true, poll: time.Second},
		kick: make(chan struct{}, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/hooks/sync", s.handleSync)
	mux.HandleFunc("/hooks/gmail", s.handleGmail)

	req := httptest.NewRequest(http.MethodPost, "/hooks/sync", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/hooks/sync?token=secret", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("sync status %d", rec.Code)
	}
	select {
	case <-s.kick:
	default:
		t.Fatal("expected kick")
	}

	inner := `{"emailAddress":"a@b.c","historyId":"1"}`
	data := base64.StdEncoding.EncodeToString([]byte(inner))
	body := `{"message":{"data":"` + data + `"}}`
	req = httptest.NewRequest(http.MethodPost, "/hooks/gmail", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("gmail hook %d %s", rec.Code, rec.Body.String())
	}
}
