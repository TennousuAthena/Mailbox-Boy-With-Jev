package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/store"
	"mailbox-labeler/internal/typesafe"
)

func TestMCPServerEndToEnd(t *testing.T) {
	// 1. In-memory IMAP server.
	mem := imapmemserver.New()
	u := imapmemserver.NewUser("agent-user@example.com", "super-secret-imap-pass")
	if err := u.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	if err := u.Create("Spam", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrJunk}}); err != nil {
		t.Fatal(err)
	}
	rawMsg := "From: bursar@university.edu\r\n" +
		"To: agent-user@example.com\r\n" +
		"Message-ID: <mcp-e2e-1@university.edu>\r\n" +
		"Subject: Tuition Reminder\r\n" +
		"Date: Fri, 18 Dec 2026 12:00:00 +0800\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		"Please submit your tuition before the deadline.\r\n"
	if _, err := u.Append("INBOX", literalBytes{bytes.NewReader([]byte(rawMsg))}, &imap.AppendOptions{Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(u)
	other := imapmemserver.NewUser("other-agent@example.com", "super-secret-imap-pass")
	if err := other.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Append("INBOX", literalBytes{bytes.NewReader([]byte(rawMsg))}, &imap.AppendOptions{Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(other)

	var failStore atomic.Bool
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &testReviewSession{SessionMove: mem.NewSession().(imapserver.SessionMove), failStore: &failStore}, nil, nil
		},
		Caps: imap.CapSet{
			imap.CapIMAP4rev1:  {},
			imap.CapMove:       {},
			imap.CapUIDPlus:    {},
			imap.CapSpecialUse: {},
		},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})

	// 2. Mock StartLux decision server.
	decSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req typesafe.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answers := map[string]any{}
		for qid, q := range req.Questions {
			switch q.Type {
			case "choice":
				answers[qid] = map[string]any{
					"type":          "choice",
					"choice":        "campus",
					"confidence":    0.92,
					"probabilities": map[string]float64{"campus": 0.93, "other": 0.07},
				}
			case "score":
				answers[qid] = map[string]any{
					"type":          "score",
					"score":         1.0,
					"confidence":    0.88,
					"legend":        map[string]string{"0": "a", "1": "b", "2": "c"},
					"probabilities": map[string]float64{"0": 0.06, "1": 0.88, "2": 0.06},
				}
			default:
				v := 0.05
				if qid == typesafe.QuestionSafetySpam {
					v = 0.62 // gray zone -> puts item into review queue
				}
				answers[qid] = map[string]any{"type": "noul", "noul": v}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "startlux-test",
			"answers": answers,
			"usage":   map[string]any{"input_tokens": 100, "output_tokens": 0},
		})
	}))
	defer decSrv.Close()

	// 3. Isolated config/data and env.
	tmp := t.TempDir()
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_MODE", "imap")
	t.Setenv("IMAP_HOST", ln.Addr().String())
	t.Setenv("IMAP_USER", "agent-user@example.com")
	t.Setenv("IMAP_PASS", "super-secret-imap-pass")
	t.Setenv("IMAP_TLS", "insecure")
	t.Setenv("IMAP_LABEL_MODE", "move")
	t.Setenv("DECISION_ENDPOINT", decSrv.URL)
	t.Setenv("DECISION_API_KEY", "super-secret-api-key")
	t.Setenv("DECISION_MODEL", "decision-test")
	t.Setenv("STARTLUX_ENDPOINT", "")
	t.Setenv("STARTLUX_API_KEY", "")
	t.Setenv("STARTLUX_MODEL", "")

	// 4. Drive MCP stdio session through full agent workflow.
	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"mailbox_labels_manage","arguments":{"action":"init"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"mailbox_labels_manage","arguments":{"action":"safety","kind":"spam","dump_to_gmail_spam":false}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"mailbox_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"mailbox_sync","arguments":{"max":5,"apply":true}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"mailbox_sync","arguments":{"max":5,"apply":false}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"mailbox_sync","arguments":{"max":5,"full":true,"apply":true}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"mailbox_sync","arguments":{"max":5,"apply":true}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"mailbox_review_list","arguments":{"limit":10}}}`,
	}

	var out bytes.Buffer
	if err := serveMCP(context.Background(), "", strings.NewReader(strings.Join(requests, "\n")+"\n"), &out); err != nil {
		t.Fatalf("serveMCP: %v", err)
	}

	// Secret leakage guard: neither IMAP_PASS nor STARTLUX_API_KEY may ever appear on stdout.
	if strings.Contains(out.String(), "super-secret-imap-pass") || strings.Contains(out.String(), "super-secret-api-key") {
		t.Fatalf("MCP output leaked a secret:\n%s", out.String())
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 10 {
		t.Fatalf("expected 10 JSON-RPC responses (notification omitted), got %d:\n%s", len(lines), out.String())
	}

	// Decode tools/list response (#2).
	var listResp struct {
		Result struct {
			Tools []mcpToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Result.Tools) != 7 {
		t.Fatalf("expected 7 MCP tools, got %d", len(listResp.Result.Tools))
	}

	// Decode mailbox_status response (#5).
	statusText := extractMCPToolText(t, lines[4])
	var st StatusReport
	if err := json.Unmarshal([]byte(statusText), &st); err != nil {
		t.Fatalf("status json: %v\n%s", err, statusText)
	}
	if !st.BackendConnected || !st.DecisionAPIKeySet || st.DecisionModel != "decision-test" || st.Taxonomy == nil || st.Taxonomy.SpamDumpToSpam {
		t.Fatalf("unexpected status: %+v", st)
	}

	for _, line := range []string{lines[5], lines[7]} {
		var env struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatal(err)
		}
		if !env.Result.IsError || len(env.Result.Content) != 1 ||
			!strings.Contains(env.Result.Content[0].Text, "apply=false") {
			t.Fatalf("expected dry-run preflight rejection: %s", line)
		}
	}

	var preview SyncSummary
	if err := json.Unmarshal([]byte(extractMCPToolText(t, lines[6])), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Apply || preview.Applied != 0 || preview.Processed != 1 || preview.Failed != 0 {
		t.Fatalf("unexpected dry-run summary: %+v", preview)
	}

	// Decode mailbox_sync response (#6).
	syncText := extractMCPToolText(t, lines[8])
	var ss SyncSummary
	if err := json.Unmarshal([]byte(syncText), &ss); err != nil {
		t.Fatalf("sync json: %v\n%s", err, syncText)
	}
	if ss.Processed != 1 || ss.Applied != 1 || ss.Failed != 0 {
		t.Fatalf("unexpected sync summary: %+v", ss)
	}

	// Decode mailbox_review_list response (#7) and resolve via a second call.
	revText := extractMCPToolText(t, lines[9])
	var rev struct {
		Count int          `json:"count"`
		Items []ReviewItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(revText), &rev); err != nil {
		t.Fatalf("review json: %v\n%s", err, revText)
	}
	if rev.Count != 1 || len(rev.Items) != 1 || rev.Items[0].SpamScore == nil {
		t.Fatalf("unexpected review list: %+v", rev)
	}

	var out2 bytes.Buffer
	resolveReq := `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"mailbox_review_resolve","arguments":{"id":"` + rev.Items[0].ID + `","resolution":"accept","apply":true}}}` + "\n"
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertReview := func(want bool) {
		t.Helper()
		rec, ok, err := db.Get(rev.Items[0].ID)
		if err != nil || !ok || rec.NeedsReview != want {
			t.Fatalf("review record: found=%v needs_review=%v err=%v; want needs_review=%v", ok, rec.NeedsReview, err, want)
		}
	}
	assertCount := func(name string, want uint32) {
		t.Helper()
		status, err := u.Status(name, &imap.StatusOptions{NumMessages: true})
		if err != nil || status.NumMessages == nil || *status.NumMessages != want {
			t.Fatalf("status for %q = %+v, %v; want %d messages", name, status, err, want)
		}
	}
	assertResolveError := func(want string) {
		t.Helper()
		var out bytes.Buffer
		if err := serveMCP(context.Background(), "", strings.NewReader(resolveReq), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"isError":true`) || !strings.Contains(out.String(), want) {
			t.Fatalf("expected resolution error %q: %s", want, out.String())
		}
		assertReview(true)
	}

	assertCount("INBOX", 1)
	assertCount(config.ReviewLabel, 1)
	t.Setenv("IMAP_USER", "other-agent@example.com")
	assertResolveError("different mailbox")
	t.Setenv("IMAP_USER", "agent-user@example.com")

	failStore.Store(true)
	assertResolveError("review write rejected")
	if err := cmdReview(context.Background(), "imap", []string{"--id", rev.Items[0].ID, "--accept", "--apply"}); err == nil ||
		!strings.Contains(err.Error(), "review write rejected") {
		t.Fatalf("CLI review should report a remote write error: %v", err)
	}
	assertReview(true)
	assertCount(config.ReviewLabel, 1)
	failStore.Store(false)

	var outPreview bytes.Buffer
	previewReq := strings.Replace(resolveReq, `"apply":true`, `"apply":false`, 1)
	if err := serveMCP(context.Background(), "", strings.NewReader(previewReq), &outPreview); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(extractMCPToolText(t, outPreview.String()), `"applied": false`) {
		t.Fatalf("unexpected review preview: %s", outPreview.String())
	}
	assertReview(true)

	if err := serveMCP(context.Background(), "", strings.NewReader(resolveReq), &out2); err != nil {
		t.Fatalf("serveMCP resolve: %v", err)
	}
	resText := extractMCPToolText(t, strings.TrimSpace(out2.String()))
	if !strings.Contains(resText, `"needs_review": false`) || !strings.Contains(resText, `"applied": true`) {
		t.Fatalf("unexpected resolve output: %s", resText)
	}
	assertReview(false)
	assertCount("INBOX", 1)
	assertCount(config.ReviewLabel, 0)
}

type testReviewSession struct {
	imapserver.SessionMove
	failStore *atomic.Bool
}

func (s *testReviewSession) Store(w *imapserver.FetchWriter, set imap.NumSet, flags *imap.StoreFlags, opts *imap.StoreOptions) error {
	if s.failStore.Load() {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "review write rejected"}
	}
	return s.SessionMove.Store(w, set, flags, opts)
}

func TestStatusRedactsDecisionEndpointCredentials(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)
	t.Setenv("DECISION_ENDPOINT", "")
	t.Setenv("MAILBOX_LABELER_REQUIRE_DECISION_ENDPOINT", "")
	t.Setenv("MAILBOXBOY_REQUIRE_DECISION_ENDPOINT", "")
	t.Setenv("DECISION_MODEL", "")
	t.Setenv("DECISION_API_KEY", "")
	t.Setenv("STARTLUX_ENDPOINT", "")
	t.Setenv("STARTLUX_MODEL", "")
	t.Setenv("STARTLUX_API_KEY", "")
	t.Setenv("TYPESAFE_ENDPOINT", "")
	t.Setenv("TYPESAFE_API_KEY", "")

	const request = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mailbox_status","arguments":{"check_backend":false}}}`
	for _, tc := range []struct {
		name     string
		endpoint string
		want     string
		forbid   []string
	}{
		{"credentials", "http://user:secret@127.0.0.1:8000/v1/systemone", "http://127.0.0.1:8000/v1/systemone", []string{"user:secret"}},
		{"decisions path", "https://user:secret@decision.example/v1/decisions", "https://decision.example/v1/decisions", []string{"user:secret"}},
		{"query and fragment credentials", "https://decision.example/v1/decisions?api_key=query-secret&token=tok#frag-secret", "https://decision.example/v1/decisions", []string{"query-secret", "frag-secret", "api_key=", "token="}},
		{"userinfo and query on bare host", "https://user:secret@decision.example?key=query-secret", "https://decision.example/v1/systemone", []string{"user:secret", "query-secret"}},
		{"trailing question mark", "http://127.0.0.1:8000/v1/systemone?", "http://127.0.0.1:8000/v1/systemone", []string{"?"}},
		{"malformed URL", "http://user:secret@127.0.0.1:bad/v1/systemone?key=query-secret", "(invalid endpoint)", []string{"user:secret", "query-secret"}},
		{"empty uses default", "", typesafe.DefaultEndpoint, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DECISION_ENDPOINT", tc.endpoint)
			var out bytes.Buffer
			if err := serveMCP(context.Background(), "imap", strings.NewReader(request), &out); err != nil {
				t.Fatal(err)
			}
			var status StatusReport
			if err := json.Unmarshal([]byte(extractMCPToolText(t, out.String())), &status); err != nil {
				t.Fatal(err)
			}
			if status.DecisionEndpoint != tc.want {
				t.Fatalf("decision_endpoint = %q, want %q", status.DecisionEndpoint, tc.want)
			}
			for _, secret := range tc.forbid {
				if strings.Contains(out.String(), secret) {
					t.Fatalf("status output leaked %q", secret)
				}
			}
		})
	}

	t.Run("ambiguous legacy key reports config error without leaking key", func(t *testing.T) {
		t.Setenv("DECISION_ENDPOINT", "https://decision.example/v1/decisions")
		t.Setenv("STARTLUX_API_KEY", "super-secret-legacy-token")
		var out bytes.Buffer
		if err := serveMCP(context.Background(), "imap", strings.NewReader(request), &out); err != nil {
			t.Fatal(err)
		}
		var status StatusReport
		if err := json.Unmarshal([]byte(extractMCPToolText(t, out.String())), &status); err != nil {
			t.Fatal(err)
		}
		if status.DecisionAPIKeySet || status.DecisionConfigError == "" || !strings.Contains(status.DecisionConfigError, "DECISION_API_KEY") {
			t.Fatalf("expected decision_config_error, got %+v", status)
		}
		if strings.Contains(out.String(), "super-secret-legacy-token") {
			t.Fatal("status output leaked legacy token")
		}
	})
}

func TestMCPSyncPreflightEmptyFailedAndChangedCursor(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)
	if _, err := app.InitTaxonomy(false); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	var preflight syncPreflight
	mb := &emptySyncMailbox{cursor: "1:0"}
	run := func(apply bool) (SyncSummary, error) {
		return runSync(ctx, mb, 20, time.Time{}, 1, apply, false, false, true, &preflight)
	}
	mb.listErr = errors.New("listing failed")
	if _, err := run(false); !errors.Is(err, mb.listErr) {
		t.Fatalf("failed dry run error = %v", err)
	}
	mb.listErr = nil
	if _, err := run(true); !errors.Is(err, errSyncPreflightRequired) {
		t.Fatalf("apply after failed dry run error = %v", err)
	}
	if rep, err := run(false); err != nil || rep.Processed != 0 || rep.Cursor != "1:0" {
		t.Fatalf("empty dry run = %+v, %v", rep, err)
	}
	mb.cursor = "2:0"
	if _, err := run(true); !errors.Is(err, errSyncPreflightRequired) {
		t.Fatalf("apply after cursor changed error = %v", err)
	}
	if _, err := run(false); err != nil {
		t.Fatal(err)
	}
	if rep, err := run(true); err != nil || !rep.Apply || rep.Applied != 0 {
		t.Fatalf("empty apply = %+v, %v", rep, err)
	}
	if _, err := run(true); !errors.Is(err, errSyncPreflightRequired) {
		t.Fatalf("apply without a fresh dry run error = %v", err)
	}
}

func TestMCPClassifyDryRunDoesNotCacheBeforeApply(t *testing.T) {
	mem := imapmemserver.New()
	u := imapmemserver.NewUser("agent-user@example.com", "secret-pass")
	if err := u.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	rawMsg := "From: bursar@university.edu\r\nTo: agent-user@example.com\r\nMessage-ID: <cls-1@university.edu>\r\nSubject: Notice\r\nContent-Type: text/plain\r\n\r\nTuition due.\r\n"
	if _, err := u.Append("INBOX", literalBytes{bytes.NewReader([]byte(rawMsg))}, &imap.AppendOptions{Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(u)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })

	tmp := t.TempDir()
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_MODE", "imap")
	t.Setenv("IMAP_HOST", ln.Addr().String())
	t.Setenv("IMAP_USER", "agent-user@example.com")
	t.Setenv("IMAP_PASS", "secret-pass")
	t.Setenv("IMAP_TLS", "insecure")
	startSyncTestClassifier(t, nil)
	if _, err := app.InitTaxonomy(false); err != nil {
		t.Fatal(err)
	}

	// Dry-run classify via MCP must NOT persist into SQLite cache.
	reqDry := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mailbox_classify","arguments":{"id":"1","apply":false}}}` + "\n"
	var out bytes.Buffer
	if err := serveMCP(context.Background(), "imap", strings.NewReader(reqDry), &out); err != nil {
		t.Fatal(err)
	}
	var clsResp struct {
		ID      string `json:"id"`
		Applied bool   `json:"applied"`
	}
	if err := json.Unmarshal([]byte(extractMCPToolText(t, strings.TrimSpace(out.String()))), &clsResp); err != nil {
		t.Fatal(err)
	}
	if clsResp.Applied || clsResp.ID == "" {
		t.Fatalf("unexpected dry classify response: %+v", clsResp)
	}
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, exists, err := db.Get(clsResp.ID); err != nil || exists {
		t.Fatalf("dry-run mailbox_classify cached %s: exists=%v err=%v", clsResp.ID, exists, err)
	}

	// Apply classify persists to SQLite only after remote apply succeeds.
	reqApply := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mailbox_classify","arguments":{"id":"` + clsResp.ID + `","apply":true}}}` + "\n"
	out.Reset()
	if err := serveMCP(context.Background(), "imap", strings.NewReader(reqApply), &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(extractMCPToolText(t, strings.TrimSpace(out.String()))), &clsResp); err != nil {
		t.Fatal(err)
	}
	if !clsResp.Applied {
		t.Fatalf("expected applied=true, got %+v", clsResp)
	}
	if _, exists, err := db.Get(clsResp.ID); err != nil || !exists {
		t.Fatalf("applied mailbox_classify did not persist %s: exists=%v err=%v", clsResp.ID, exists, err)
	}
}

type emptySyncMailbox struct {
	mailbox.Client
	cursor  string
	listErr error
}

func (mb *emptySyncMailbox) Mode() string      { return "imap" }
func (mb *emptySyncMailbox) CursorKey() string { return "test_cursor" }
func (mb *emptySyncMailbox) ListRecentIDs(context.Context, int64) ([]string, string, error) {
	return nil, mb.cursor, mb.listErr
}
func (mb *emptySyncMailbox) AddedIDs(context.Context, string) ([]string, string, error) {
	return nil, mb.cursor, mb.listErr
}

func extractMCPToolText(t *testing.T, line string) string {
	t.Helper()
	var env struct {
		Error  *jsonRPCError `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		t.Fatalf("unmarshal response: %v\n%s", err, line)
	}
	if env.Error != nil {
		t.Fatalf("rpc error: %+v", env.Error)
	}
	if env.Result.IsError || len(env.Result.Content) == 0 {
		t.Fatalf("tool error or empty content: %s", line)
	}
	return env.Result.Content[0].Text
}

func TestCategoryCustomizationCLIAndMCP(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)

	// 1. CLI: init --empty -> add (default gmail) -> set -> disable -> enable -> remove.
	if err := run([]string{"labels", "init", "--empty"}); err != nil {
		t.Fatalf("labels init --empty: %v", err)
	}
	doc, err := app.LoadTaxonomy()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Labels) != 0 {
		t.Fatalf("expected 0 labels after --empty, got %d", len(doc.Labels))
	}

	if err := run([]string{"labels", "add", "--id", "clients", "--name", "Clients", "--desc", "Direct client mail"}); err != nil {
		t.Fatalf("labels add: %v", err)
	}
	if err := run([]string{"labels", "add", "--id", "action_required", "--name", "Action", "--desc", "Needs follow-up", "--standalone"}); err != nil {
		t.Fatalf("labels add standalone: %v", err)
	}
	doc, err = app.LoadTaxonomy()
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := doc.LabelByID("clients"); !ok || l.Gmail != "Clients" {
		t.Fatalf("expected default gmail='Clients', got %+v", l)
	}
	if l, ok := doc.LabelByID("action_required"); !ok || !l.Standalone {
		t.Fatalf("expected standalone=true, got %+v", l)
	}
	names := app.CollectGmailNames(doc)
	foundClients := false
	for _, n := range names {
		if n == "Clients" {
			foundClients = true
		}
	}
	if !foundClients {
		t.Fatalf("CollectGmailNames missing Clients: %v", names)
	}

	if err := run([]string{"labels", "disable", "clients"}); err != nil {
		t.Fatalf("labels disable: %v", err)
	}
	if err := run([]string{"labels", "enable", "clients"}); err != nil {
		t.Fatalf("labels enable: %v", err)
	}
	if err := run([]string{"labels", "set", "clients", "--name", "VIP Clients", "--gmail", "VIP", "--standalone", "true"}); err != nil {
		t.Fatalf("labels set: %v", err)
	}
	if err := run([]string{"labels", "remove", "action_required"}); err != nil {
		t.Fatalf("labels remove: %v", err)
	}
	doc, err = app.LoadTaxonomy()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Labels) != 1 || doc.Labels[0].ID != "clients" || doc.Labels[0].Gmail != "VIP" || !doc.Labels[0].Standalone {
		t.Fatalf("unexpected labels after CLI mutations: %+v", doc.Labels)
	}

	// 2. MCP: replace + owner + disable + enable + remove + init(empty=true, force=true).
	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mailbox_labels_manage","arguments":{"action":"replace","labels":[{"id":"bills","name":"Bills","description":"Invoices and receipts"},{"id":"follow_up","name":"Follow Up","description":"Needs a reply","standalone":true}]}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mailbox_labels_manage","arguments":{"action":"owner","note":"English-first inbox.","known_senders":["boss@example.com"],"campus_domains":["university.edu"]}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"mailbox_labels_manage","arguments":{"action":"disable","id":"bills"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"mailbox_labels_manage","arguments":{"action":"enable","id":"bills"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"mailbox_labels_manage","arguments":{"action":"remove","id":"follow_up"}}}`,
	}
	var out bytes.Buffer
	if err := serveMCP(context.Background(), "imap", strings.NewReader(strings.Join(requests, "\n")+"\n"), &out); err != nil {
		t.Fatalf("serveMCP: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d:\n%s", len(lines), out.String())
	}
	for _, line := range lines {
		_ = extractMCPToolText(t, line)
	}
	doc, err = app.LoadTaxonomy()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Labels) != 1 || doc.Labels[0].ID != "bills" || !doc.Labels[0].Enabled || doc.Labels[0].Gmail != "Bills" {
		t.Fatalf("unexpected labels after MCP mutations: %+v", doc.Labels)
	}
	if doc.Owner.Note != "English-first inbox." || len(doc.Owner.KnownSenders) != 1 || doc.Owner.KnownSenders[0] != "boss@example.com" {
		t.Fatalf("unexpected owner after MCP owner update: %+v", doc.Owner)
	}
}
