package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseServeArgsDefaults(t *testing.T) {
	t.Setenv("MAILBOX_LABELER_MODE", "")
	t.Setenv("MAILBOXBOY_MODE", "")
	t.Setenv("IMAP_HOST", "")
	t.Setenv("IMAP_USER", "")
	t.Setenv("IMAP_IDLE", "")
	t.Setenv("MAILBOX_LABELER_LISTEN", "")
	t.Setenv("MAILBOXBOY_LISTEN", "")
	t.Setenv("MAILBOX_LABELER_POLL", "")
	t.Setenv("MAILBOXBOY_POLL", "")
	t.Setenv("GMAIL_PUBSUB_TOPIC", "")
	t.Setenv("MAILBOX_LABELER_WEBHOOK_TOKEN", "")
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
	t.Setenv("MAILBOX_LABELER_MODE", "")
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

func TestServeDryRunAdvancesInMemoryCheckpointWithoutPersisting(t *testing.T) {
	db := newSyncTestStore(t)
	var classifyCalls atomic.Int32
	startSyncTestClassifier(t, func() { classifyCalls.Add(1) })

	mb := &dryRunDaemonMailbox{
		syncTestMailbox: newSyncTestMailbox("m2", "m1"),
		headCursor:      "head",
	}
	s := &liveServer{
		opts: serveOpts{mode: "imap", apply: false, max: 50, poll: 5 * time.Second},
		mb:   mb,
		kick: make(chan struct{}, 1),
	}

	// Poll 1: previews pending m2, m1 once and advances in-memory dryRunCursor only.
	s.syncOnce(context.Background())
	if s.lastErr != "" {
		t.Fatalf("poll 1 err = %q", s.lastErr)
	}
	if got := classifyCalls.Load(); got != 2 {
		t.Fatalf("poll 1 classify calls = %d, want 2", got)
	}
	if len(mb.labels) != 0 {
		t.Fatalf("dry-run daemon wrote remote labels: %v", mb.labels)
	}
	assertSyncCursor(t, db, "before")
	for _, id := range []string{"m2", "m1"} {
		if _, exists, err := db.Get(id); err != nil || exists {
			t.Fatalf("dry-run daemon cached %s: exists=%v err=%v", id, exists, err)
		}
	}

	// Poll 2: no new mail -> must NOT reclassify m2, m1.
	s.syncOnce(context.Background())
	if got := classifyCalls.Load(); got != 2 {
		t.Fatalf("poll 2 reclassified pending mail: calls = %d, want 2", got)
	}

	// Poll 3: new mail arrives, fails on first attempt -> in-memory checkpoint must not advance.
	mb.mu.Lock()
	mb.ids = []string{"m3"}
	mb.headCursor = "head2"
	mb.failID = "m3"
	mb.mu.Unlock()
	s.syncOnce(context.Background())
	if s.lastErr == "" {
		t.Fatal("expected poll 3 error on failing fetch")
	}

	// Poll 4: transient error clears -> retries m3 once and advances to head2.
	mb.mu.Lock()
	mb.failID = ""
	mb.mu.Unlock()
	s.syncOnce(context.Background())
	if s.lastErr != "" {
		t.Fatalf("poll 4 err = %q", s.lastErr)
	}
	if got := classifyCalls.Load(); got != 3 {
		t.Fatalf("poll 4 classify calls = %d, want 3", got)
	}

	// Poll 5: no new mail after head2 -> 0 additional calls.
	s.syncOnce(context.Background())
	if got := classifyCalls.Load(); got != 3 {
		t.Fatalf("poll 5 reclassified m3: calls = %d, want 3", got)
	}

	// Later apply run still starts from persisted DB cursor "before" and applies all pending mail.
	mb.mu.Lock()
	mb.ids = []string{"m3", "m2", "m1"}
	mb.mu.Unlock()
	applied, err := runSync(context.Background(), mb, 50, time.Time{}, 2, true, false, false, true, nil)
	if err != nil || applied.Applied != 3 {
		t.Fatalf("later apply run = %+v, %v", applied, err)
	}
	assertSyncCursor(t, db, "head2")
}

func TestServeDryRunFromNowOnEmptyDB(t *testing.T) {
	db := newSyncTestStore(t)
	if err := db.SetMeta(syncTestCursorKey, ""); err != nil {
		t.Fatal(err)
	}
	var classifyCalls atomic.Int32
	startSyncTestClassifier(t, func() { classifyCalls.Add(1) })

	mb := &dryRunDaemonMailbox{
		syncTestMailbox: newSyncTestMailbox("old1"),
		headCursor:      "now",
	}
	s := &liveServer{
		opts: serveOpts{mode: "imap", apply: false, max: 50, poll: 5 * time.Second},
		mb:   mb,
		kick: make(chan struct{}, 1),
	}

	// Poll 1 on empty DB starts from CurrentCursor ("now") without backfilling old1 or persisting DB cursor.
	s.syncOnce(context.Background())
	if s.lastErr != "" || classifyCalls.Load() != 0 {
		t.Fatalf("poll 1 err=%q calls=%d, want 0 calls", s.lastErr, classifyCalls.Load())
	}
	assertSyncCursor(t, db, "")

	// Poll 2 still has no new mail -> 0 calls.
	s.syncOnce(context.Background())
	if s.lastErr != "" || classifyCalls.Load() != 0 {
		t.Fatalf("poll 2 err=%q calls=%d, want 0 calls", s.lastErr, classifyCalls.Load())
	}

	// Poll 3: new mail arrives after "now" -> previewed once.
	mb.mu.Lock()
	mb.ids = []string{"new1"}
	mb.headCursor = "after-now"
	mb.mu.Unlock()
	s.syncOnce(context.Background())
	if s.lastErr != "" || classifyCalls.Load() != 1 {
		t.Fatalf("poll 3 err=%q calls=%d, want 1 call", s.lastErr, classifyCalls.Load())
	}
	assertSyncCursor(t, db, "")
}

type dryRunDaemonMailbox struct {
	*syncTestMailbox
	headCursor string
}

func (mb *dryRunDaemonMailbox) CurrentCursor(context.Context) (string, error) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	return mb.headCursor, nil
}

func (mb *dryRunDaemonMailbox) AddedIDs(_ context.Context, cursor string) ([]string, string, error) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if cursor == mb.headCursor {
		return nil, mb.headCursor, nil
	}
	if mb.failID != "" && len(mb.ids) == 0 {
		return nil, mb.headCursor, errors.New("unexpected")
	}
	return append([]string(nil), mb.ids...), mb.headCursor, nil
}

func TestCmdServeFailsFastWhenDecisionEndpointRequired(t *testing.T) {
	t.Setenv("DECISION_ENDPOINT", "")
	t.Setenv("STARTLUX_ENDPOINT", "")
	t.Setenv("TYPESAFE_ENDPOINT", "")
	t.Setenv("MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT", "true")
	t.Setenv("MAILBOXBOY_REQUIRE_DECISION_ENDPOINT", "")
	t.Setenv("MAILBOX_LABELER_MODE", "imap")

	err := cmdServe(context.Background(), "", nil)
	if err == nil {
		t.Fatal("expected cmdServe to fail fast when required decision endpoint is unset")
	}
	if !strings.Contains(err.Error(), "DECISION_ENDPOINT") {
		t.Fatalf("unexpected error: %v", err)
	}
}
