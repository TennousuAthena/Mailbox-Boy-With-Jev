package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/store"
	"mailbox-labeler/internal/typesafe"
)

func TestCLIDumpRequestAndSafetySwitch(t *testing.T) {
	eml, err := filepath.Abs(filepath.Join("..", "..", "testdata", "eml", "tuition_en.eml"))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Chdir(tmp)
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)

	if err := run([]string{"labels", "init"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"safety", "spam", "off"}); err != nil {
		t.Fatal(err)
	}

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = run([]string{"classify", "--eml", eml, "--dump-request"})
	_ = w.Close()
	os.Stdout = old
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1<<20)
	n, readErr := r.Read(buf)
	if readErr != nil && n == 0 {
		t.Fatal(readErr)
	}
	payload := buf[:n]
	var req typesafe.Request
	if err := json.Unmarshal(payload, &req); err != nil {
		t.Fatalf("dump json: %v\n%s", err, payload)
	}
	if err := typesafe.ValidateRequest(req); err != nil {
		t.Fatal(err)
	}
	if _, ok := req.Questions[typesafe.QuestionSafetySpam]; ok {
		t.Fatal("spam switch off should omit question")
	}
	if _, ok := req.Questions[typesafe.QuestionSafetyFraud]; !ok {
		t.Fatal("fraud should remain")
	}
	if !strings.Contains(string(payload), `"schema_version": "mailbox-labeler.state.v1"`) {
		t.Fatal(string(payload))
	}
}

type literalBytes struct {
	*bytes.Reader
}

func (l literalBytes) Size() int64 { return l.Reader.Size() }

func TestCLIIMAPModeEndToEnd(t *testing.T) {
	// 1. Start in-memory IMAP server.
	mem := imapmemserver.New()
	u := imapmemserver.NewUser("alice@example.com", "app-secret")
	if err := u.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	if err := u.Create("Spam", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrJunk}}); err != nil {
		t.Fatal(err)
	}
	rawMsg := "From: registrar@university.edu\r\n" +
		"To: alice@example.com\r\n" +
		"Message-ID: <e2e-1@university.edu>\r\n" +
		"Subject: Tuition deadline\r\n" +
		"Date: Fri, 18 Dec 2026 12:00:00 +0800\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		"Your tuition payment is due tomorrow.\r\n"
	if _, err := u.Append("INBOX", literalBytes{bytes.NewReader([]byte(rawMsg))}, &imap.AppendOptions{Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(u)

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps: imap.CapSet{
			imap.CapIMAP4rev1:  {},
			imap.CapMove:       {},
			imap.CapIdle:       {},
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

	// 2. Start mock TypeSafe Jev endpoint returning campus + gray-zone review.
	jevSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req typesafe.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answers := map[string]any{}
		for qid, q := range req.Questions {
			switch q.Type {
			case "score":
				answers[qid] = map[string]any{
					"type":          "score",
					"score":         1.0,
					"confidence":    0.9,
					"legend":        map[string]string{"0": "a", "1": "b", "2": "c"},
					"probabilities": map[string]float64{"0": 0.05, "1": 0.9, "2": 0.05},
				}
			case "choice":
				answers[qid] = map[string]any{
					"type":          "choice",
					"choice":        "campus",
					"confidence":    0.91,
					"probabilities": map[string]float64{"campus": 0.92, "other": 0.08},
				}
			default:
				val := 0.05
				switch qid {
				case typesafe.QuestionSafetySpam:
					val = 0.60 // gray zone -> triggers 待复核 as well
				case "label.campus":
					val = 0.92
				}
				answers[qid] = map[string]any{"type": "noul", "noul": val}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "req_e2e_1",
			"model":   "jev-1.13.0",
			"answers": answers,
			"usage":   map[string]any{"input_tokens": 120, "output_tokens": 40},
		})
	}))
	defer jevSrv.Close()

	// 3. Configure isolated temp dirs + IMAP env vars.
	tmp := t.TempDir()
	t.Chdir(tmp)
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_MODE", "imap")
	t.Setenv("IMAP_HOST", ln.Addr().String())
	t.Setenv("IMAP_USER", "alice@example.com")
	t.Setenv("IMAP_PASS", "app-secret")
	t.Setenv("IMAP_TLS", "insecure")
	t.Setenv("IMAP_LABEL_MODE", "auto")
	t.Setenv("DECISION_ENDPOINT", jevSrv.URL)
	t.Setenv("DECISION_API_KEY", "")
	t.Setenv("STARTLUX_ENDPOINT", "")
	t.Setenv("STARTLUX_API_KEY", "")
	t.Setenv("TYPESAFE_API_KEY", "")

	// 4. Run full CLI flow: labels init -> auth -> labels ensure -> sync --apply -> review --accept --apply.
	if err := run([]string{"labels", "init"}); err != nil {
		t.Fatalf("labels init: %v", err)
	}
	if err := run([]string{"--mode", "imap", "auth"}); err != nil {
		t.Fatalf("imap auth: %v", err)
	}
	if err := run([]string{"labels", "ensure"}); err != nil {
		t.Fatalf("labels ensure: %v", err)
	}
	if err := run([]string{"sync", "--max", "10", "--apply"}); err != nil {
		t.Fatalf("sync --apply: %v", err)
	}

	// Verify SQLite recorded the message & isolated IMAP cursor (not history_id).
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if h, _ := db.HistoryID(); h != "" {
		t.Fatalf("standalone history_id should remain untouched in imap mode, got %q", h)
	}
	reviewRows, err := db.ListReview(10)
	if err != nil || len(reviewRows) != 1 {
		t.Fatalf("expected 1 review row, got %d err=%v", len(reviewRows), err)
	}
	msgID := reviewRows[0].MessageID
	if !strings.HasPrefix(msgID, "imap:") {
		t.Fatalf("expected imap: message id, got %q", msgID)
	}

	// Verify IMAP folders received the classified message.
	checkCount := func(mbox string) uint32 {
		t.Helper()
		c, err := imapclient.DialInsecure(ln.Addr().String(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.Login("alice@example.com", "app-secret").Wait(); err != nil {
			t.Fatal(err)
		}
		sel, err := c.Select(mbox, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			t.Fatalf("select %s: %v", mbox, err)
		}
		return sel.NumMessages
	}
	if n := checkCount("校园"); n != 1 {
		t.Fatalf("校园 count = %d, want 1", n)
	}
	if n := checkCount("通知/重要"); n != 1 {
		t.Fatalf("通知/重要 count = %d, want 1", n)
	}
	if n := checkCount("待复核"); n != 1 {
		t.Fatalf("待复核 count = %d, want 1", n)
	}

	// Accept review and apply: 待复核 must be removed from IMAP while 校园 stays.
	if err := run([]string{"review", "--id", msgID, "--accept", "--apply"}); err != nil {
		t.Fatalf("review accept: %v", err)
	}
	if n := checkCount("待复核"); n != 0 {
		t.Fatalf("待复核 count after review --accept --apply = %d, want 0", n)
	}
	if n := checkCount("校园"); n != 1 {
		t.Fatalf("校园 count after review = %d, want 1", n)
	}

	// Duplicate no-Message-ID deliveries: each gets its own tracked review copy across CLI calls.
	dupNoID := "From: alerts@university.edu\r\n" +
		"To: alice@example.com\r\n" +
		"Subject: Duplicate notice\r\n" +
		"Date: Fri, 18 Dec 2026 12:30:00 +0800\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		"Identical reminder with no Message-ID header.\r\n"
	if _, err := u.Append("INBOX", literalBytes{bytes.NewReader([]byte(dupNoID))}, &imap.AppendOptions{Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append("INBOX", literalBytes{bytes.NewReader([]byte(dupNoID))}, &imap.AppendOptions{Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"sync", "--max", "10", "--apply"}); err != nil {
		t.Fatalf("sync duplicate deliveries: %v", err)
	}
	if n := checkCount("待复核"); n != 2 {
		t.Fatalf("待复核 count for 2 identical deliveries = %d, want 2", n)
	}
	dupReviewRows, err := db.ListReview(10)
	if err != nil || len(dupReviewRows) != 2 {
		t.Fatalf("expected 2 review rows for duplicate deliveries, got %d err=%v", len(dupReviewRows), err)
	}
	if err := run([]string{"review", "--id", dupReviewRows[0].MessageID, "--accept", "--apply"}); err != nil {
		t.Fatalf("review accept first duplicate: %v", err)
	}
	if n := checkCount("待复核"); n != 1 {
		t.Fatalf("待复核 count after accepting 1st duplicate = %d, want 1", n)
	}
	if err := run([]string{"review", "--id", dupReviewRows[1].MessageID, "--accept", "--apply"}); err != nil {
		t.Fatalf("review accept second duplicate: %v", err)
	}
	if n := checkCount("待复核"); n != 0 {
		t.Fatalf("待复核 count after accepting 2nd duplicate = %d, want 0", n)
	}
}
