package imapx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"mailbox-labeler/configs"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

type testIMAPEnv struct {
	addr   string
	user   *imapmemserver.User
	server *imapserver.Server
	ln     net.Listener
}

func startTestIMAP(t *testing.T, createJunk bool) *testIMAPEnv {
	t.Helper()
	return startTestIMAPWithCaps(t, createJunk, imap.CapSet{
		imap.CapIMAP4rev1: {}, imap.CapMove: {}, imap.CapIdle: {}, imap.CapUIDPlus: {}, imap.CapSpecialUse: {},
	})
}

func startTestIMAPWithCaps(t *testing.T, createJunk bool, caps imap.CapSet, others ...*imapmemserver.User) *testIMAPEnv {
	t.Helper()
	mem := imapmemserver.New()
	u := imapmemserver.NewUser("tester@example.com", "secret-pass")
	if err := u.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	if createJunk {
		if err := u.Create("Spam", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrJunk}}); err != nil {
			t.Fatal(err)
		}
	}
	mem.AddUser(u)
	for _, other := range others {
		mem.AddUser(other)
	}

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         caps,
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
	return &testIMAPEnv{
		addr:   ln.Addr().String(),
		user:   u,
		server: srv,
		ln:     ln,
	}
}

type bytesLiteral struct {
	*bytes.Reader
}

func (b bytesLiteral) Size() int64 { return b.Reader.Size() }

func (e *testIMAPEnv) appendRaw(t *testing.T, mbox string, raw string) imap.UID {
	t.Helper()
	data, err := e.user.Append(mbox, bytesLiteral{bytes.NewReader([]byte(raw))}, &imap.AppendOptions{Time: time.Now()})
	if err != nil {
		t.Fatalf("append to %s: %v", mbox, err)
	}
	return data.UID
}

func (e *testIMAPEnv) countMessages(t *testing.T, mbox string) uint32 {
	t.Helper()
	c, err := imapclient.DialInsecure(e.addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("tester@example.com", "secret-pass").Wait(); err != nil {
		t.Fatal(err)
	}
	sel, err := c.Select(mbox, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		t.Fatalf("select %s: %v", mbox, err)
	}
	return sel.NumMessages
}

func (e *testIMAPEnv) flagsForUID(t *testing.T, mbox string, uid imap.UID) []imap.Flag {
	t.Helper()
	c, err := imapclient.DialInsecure(e.addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("tester@example.com", "secret-pass").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Select(mbox, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		t.Fatal(err)
	}
	msgs, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{Flags: true}).Collect()
	if err != nil || len(msgs) == 0 {
		t.Fatalf("fetch flags uid=%d: %v", uid, err)
	}
	return msgs[0].Flags
}

func sampleEML(msgID, from, subject, body string) string {
	return "From: " + from + "\r\n" +
		"To: tester@example.com\r\n" +
		"Message-ID: <" + msgID + ">\r\n" +
		"Subject: " + subject + "\r\n" +
		"Date: Fri, 18 Dec 2026 10:00:00 +0800\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		body + "\r\n"
}

func TestIMAPSyncFetchCopySpamAndStrip(t *testing.T) {
	env := startTestIMAP(t, true)
	uid1 := env.appendRaw(t, "INBOX", sampleEML("m1@example.com", "registrar@university.edu", "Tuition Notice", "Please pay tuition before Friday."))
	uid2 := env.appendRaw(t, "INBOX", sampleEML("m2@example.com", "alert@phish.test", "Urgent Account Verify", "Click link to verify password immediately."))

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host:      env.addr,
		User:      "tester@example.com",
		Pass:      "secret-pass",
		TLSMode:   "insecure",
		Inbox:     "INBOX",
		LabelMode: "auto",
		Idle:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	info, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode != config.ModeIMAP || info.SpamMailbox != "Spam" || info.Strategy != "copy" {
		t.Fatalf("unexpected info: %+v", info)
	}

	// ListRecentIDs returns newest first.
	ids, cursor, err := c.ListRecentIDs(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 {
		t.Fatalf("got %d ids, want 2 (%v)", len(ids), ids)
	}
	if cursor == "" {
		t.Fatal("empty cursor")
	}

	// ListIDsSince returns all messages since yesterday.
	sinceIDs, _, err := c.ListIDsSince(ctx, time.Now().AddDate(0, 0, -1), 0)
	if err != nil || len(sinceIDs) != 2 {
		t.Fatalf("ListIDsSince = %v err=%v, want 2", sinceIDs, err)
	}

	// Incremental sync with no new mail MUST return 0 messages (no RFC 3501 n:* off-by-one).
	added, nextCur, err := c.AddedIDs(ctx, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 0 || nextCur != cursor {
		t.Fatalf("expected no added ids, got %v next=%q cur=%q", added, nextCur, cursor)
	}

	// Append a third message and verify incremental AddedIDs returns only UID 3.
	uid3 := env.appendRaw(t, "INBOX", sampleEML("m3@example.com", "friend@example.com", "Dinner tonight?", "Are you free at 7pm?"))
	added, nextCur, err = c.AddedIDs(ctx, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 {
		t.Fatalf("expected 1 added id, got %v", added)
	}
	_, _, parsedUID, err := ParseMessageID(added[0])
	if err != nil || parsedUID != uid3 {
		t.Fatalf("added[0] = %q (uid=%d), want uid %d", added[0], parsedUID, uid3)
	}

	// Wrong UIDVALIDITY must signal ErrCursorExpired.
	if _, _, err := c.AddedIDs(ctx, "999999:1"); !errors.Is(err, mailbox.ErrCursorExpired) {
		t.Fatalf("expected ErrCursorExpired, got %v", err)
	}

	// Fetch must parse RFC822 and MUST NOT mark message as \Seen (BODY.PEEK[]).
	msg1, err := c.Fetch(ctx, ids[1]) // uid1
	if err != nil {
		t.Fatal(err)
	}
	if msg1.Email.FromAddress != "registrar@university.edu" || msg1.Email.Subject != "Tuition Notice" {
		t.Fatalf("unexpected fetched email: %+v", msg1.Email)
	}
	for _, f := range env.flagsForUID(t, "INBOX", uid1) {
		if f == imap.FlagSeen {
			t.Fatal("Fetch unexpectedly marked unread message as \\Seen")
		}
	}

	// Bare numeric UID also works for Fetch.
	if _, err := c.Fetch(ctx, "1"); err != nil {
		t.Fatalf("bare numeric uid fetch failed: %v", err)
	}

	// EnsureLabels creates Chinese and nested folders.
	if err := c.EnsureLabels(ctx, []string{"校园", "通知/重要", "待复核", "安全"}); err != nil {
		t.Fatal(err)
	}

	// Apply multi-label in copy mode: uid1 stays in INBOX and is copied to 校园 and 通知/重要.
	if err := c.Apply(ctx, msg1.ID, mailbox.ApplyRequest{
		AddLabels: []string{"校园", "通知/重要", "待复核"},
	}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, "校园"); n != 1 {
		t.Fatalf("校园 count = %d, want 1", n)
	}
	if n := env.countMessages(t, "通知/重要"); n != 1 {
		t.Fatalf("通知/重要 count = %d, want 1", n)
	}

	// Re-applying same labels on non-Gmail IMAP must be idempotent (no duplicate copies).
	if err := c.Apply(ctx, msg1.ID, mailbox.ApplyRequest{
		AddLabels: []string{"校园"},
	}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, "校园"); n != 1 {
		t.Fatalf("校园 count after re-apply = %d, want 1 (idempotent)", n)
	}

	// Apply RemoveLabels removes 待复核 from msg1 without touching 校园 or INBOX.
	if err := c.Apply(ctx, msg1.ID, mailbox.ApplyRequest{
		RemoveLabels: []string{"待复核"},
	}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, "待复核"); n != 0 {
		t.Fatalf("待复核 count after remove = %d, want 0", n)
	}
	if n := env.countMessages(t, "校园"); n != 1 {
		t.Fatalf("校园 count should remain 1, got %d", n)
	}

	// DumpToSpam + RemoveInbox + 安全 label: uid2 gets copied to 安全 and moved from INBOX to Spam.
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{
		AddLabels:   []string{"安全"},
		DumpToSpam:  true,
		RemoveInbox: true,
	}); err != nil {
		t.Fatalf("spam dump apply: %v", err)
	}
	if n := env.countMessages(t, "安全"); n != 1 {
		t.Fatalf("安全 count = %d, want 1", n)
	}
	if n := env.countMessages(t, "Spam"); n != 1 {
		t.Fatalf("Spam count = %d, want 1", n)
	}
	if n := env.countMessages(t, "INBOX"); n != 2 { // uid1 + uid3 remain
		t.Fatalf("INBOX count after spam move = %d, want 2 (uid2=%d moved)", n, uid2)
	}

	// StripLabelWhere: add 待复核 to uid1 and uid3; strip 待复核 only where 校园 is present.
	if err := c.Apply(ctx, msg1.ID, mailbox.ApplyRequest{AddLabels: []string{"待复核"}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Apply(ctx, added[0], mailbox.ApplyRequest{AddLabels: []string{"待复核"}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, "待复核"); n != 2 {
		t.Fatalf("待复核 count = %d, want 2", n)
	}
	stripped, err := c.StripLabelWhere(ctx, "待复核", "校园")
	if err != nil {
		t.Fatal(err)
	}
	if stripped != 1 {
		t.Fatalf("stripped = %d, want 1", stripped)
	}
	if n := env.countMessages(t, "待复核"); n != 1 {
		t.Fatalf("待复核 remaining = %d, want 1", n)
	}
	strippedAll, err := c.StripLabelWhere(ctx, "待复核", "待复核")
	if err != nil {
		t.Fatal(err)
	}
	if strippedAll != 1 || env.countMessages(t, "待复核") != 0 {
		t.Fatalf("strip all = %d remaining=%d", strippedAll, env.countMessages(t, "待复核"))
	}
}

func TestIMAPMoveMode(t *testing.T) {
	env := startTestIMAP(t, true)
	env.appendRaw(t, "INBOX", sampleEML("move1@example.com", "bank@example.com", "Statement", "Monthly bank statement"))

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host:        env.addr,
		User:        "tester@example.com",
		Pass:        "secret-pass",
		TLSMode:     "insecure",
		Inbox:       "INBOX",
		LabelMode:   "move",
		LabelPrefix: "Mailbox-Labeler/",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ids, _, err := c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 1 {
		t.Fatalf("list recent: %v %v", ids, err)
	}
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{
		AddLabels: []string{"金融", "通知/重要"},
	}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, "INBOX"); n != 0 {
		t.Fatalf("INBOX count after move = %d, want 0", n)
	}
	if n := env.countMessages(t, "Mailbox-Labeler/金融"); n != 1 {
		t.Fatalf("Mailbox-Labeler/金融 count = %d, want 1", n)
	}
	if n, err := c.StripLabelWhere(ctx, "金融", ""); err != nil || n != 1 {
		t.Fatalf("strip moved message = %d, %v", n, err)
	}
	if n := env.countMessages(t, "INBOX"); n != 1 {
		t.Fatalf("INBOX count after strip = %d, want 1", n)
	}
	if n := env.countMessages(t, "Mailbox-Labeler/金融"); n != 0 {
		t.Fatalf("category count after strip = %d, want 0", n)
	}
	ids, _, err = c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 1 {
		t.Fatalf("list restored message: %v %v", ids, err)
	}
	msg, err := c.Fetch(ctx, ids[0])
	if err != nil || msg.Email.Subject != "Statement" {
		t.Fatalf("restored message = %+v, %v", msg, err)
	}
}

func TestIMAPStripWithoutUIDExpungeDoesNotSetDeleted(t *testing.T) {
	env := startTestIMAPWithCaps(t, false, imap.CapSet{imap.CapIMAP4rev1: {}})
	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{Host: env.addr, User: "tester@example.com", Pass: "secret-pass", TLSMode: "insecure"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw := sampleEML("target@example.com", "sender@example.com", "Target", "Target body")
	env.appendRaw(t, "INBOX", raw)
	if err := c.EnsureLabels(ctx, []string{"Review", "Match"}); err != nil {
		t.Fatal(err)
	}
	targetUID := env.appendRaw(t, "Review", raw)
	env.appendRaw(t, "Match", raw)
	unrelatedUID := env.appendRaw(t, "Review", sampleEML("other@example.com", "sender@example.com", "Other", "Other body"))
	if err := c.withConn(ctx, func() error {
		if _, err := c.selectLocked("Review", false); err != nil {
			return err
		}
		return c.conn.Store(imap.UIDSetNum(unrelatedUID), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := c.StripLabelWhere(ctx, "Review", "Match"); n != 0 || err == nil || !strings.Contains(err.Error(), "targeted expunge") {
		t.Fatalf("strip without UIDPLUS = %d, %v", n, err)
	}
	if n := env.countMessages(t, "Review"); n != 2 {
		t.Fatalf("review folder lost a message: %d remain", n)
	}
	for _, flag := range env.flagsForUID(t, "Review", targetUID) {
		if flag == imap.FlagDeleted {
			t.Fatal("target was marked deleted")
		}
	}
	foundDeleted := false
	for _, flag := range env.flagsForUID(t, "Review", unrelatedUID) {
		foundDeleted = foundDeleted || flag == imap.FlagDeleted
	}
	if !foundDeleted {
		t.Fatal("unrelated message no longer has its original deleted flag")
	}
}

func TestIMAPScopesMessageIDsByAccount(t *testing.T) {
	other := imapmemserver.NewUser("other@example.com", "secret-pass")
	if err := other.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	env := startTestIMAPWithCaps(t, false, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}}, other)
	raw := sampleEML("same@example.com", "sender@example.com", "Same subject", "Same body")
	env.appendRaw(t, "INBOX", raw)
	if _, err := other.Append("INBOX", bytesLiteral{bytes.NewReader([]byte(raw))}, &imap.AppendOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var clients []*Client
	var ids []string
	for _, account := range []string{"tester@example.com", "other@example.com"} {
		c, err := New(ctx, config.IMAPConfig{Host: env.addr, User: account, Pass: "secret-pass", TLSMode: "insecure"})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		listed, _, err := c.ListRecentIDs(ctx, 1)
		if err != nil || len(listed) != 1 {
			t.Fatalf("list %s: %v, %v", account, listed, err)
		}
		clients = append(clients, c)
		ids = append(ids, listed[0])
	}
	v0, _, uid0, err0 := ParseMessageID(ids[0])
	v1, _, uid1, err1 := ParseMessageID(ids[1])
	if err0 != nil || err1 != nil || v0 != v1 || uid0 != uid1 || ids[0] == ids[1] {
		t.Fatalf("expected distinct scoped IDs for the same UIDVALIDITY and UID: %v", ids)
	}
	if _, err := clients[1].Fetch(ctx, ids[0]); err == nil || !strings.Contains(err.Error(), "different mailbox") {
		t.Fatalf("foreign fetch error = %v", err)
	}
	if err := clients[1].Apply(ctx, ids[0], mailbox.ApplyRequest{AddLabels: []string{"Review"}}); err == nil ||
		!strings.Contains(err.Error(), "different mailbox") {
		t.Fatalf("foreign apply error = %v", err)
	}
}

func TestIMAPReviewRemovalMatchesExactMessage(t *testing.T) {
	env := startTestIMAP(t, false)
	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{Host: env.addr, User: "tester@example.com", Pass: "secret-pass", TLSMode: "insecure", LabelMode: "move"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw := sampleEML("shared@example.com", "sender@example.com", "Same subject", "First message")
	forged := sampleEML("shared@example.com", "sender@example.com", "Same subject", "Other message")
	env.appendRaw(t, "INBOX", raw)
	if err := c.EnsureLabels(ctx, []string{config.ReviewLabel}); err != nil {
		t.Fatal(err)
	}
	forgedUID := env.appendRaw(t, config.ReviewLabel, forged)
	ids, _, err := c.ListRecentIDs(ctx, 1)
	if err != nil || len(ids) != 1 {
		t.Fatalf("list recent: %v, %v", ids, err)
	}
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{AddLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 2 {
		t.Fatalf("review count before removal = %d, want 2", n)
	}
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{RemoveLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 1 {
		t.Fatalf("review count after removal = %d, want 1", n)
	}
	for _, flag := range env.flagsForUID(t, config.ReviewLabel, forgedUID) {
		if flag == imap.FlagDeleted || flag == imap.FlagSeen {
			t.Fatalf("unrelated message flags changed: %s", flag)
		}
	}
}

func TestIMAPMoveModeKeepsTagOnlyFraudInInbox(t *testing.T) {
	env := startTestIMAP(t, true)
	env.appendRaw(t, "INBOX", sampleEML("fraud@example.com", "sender@example.com", "Verify account", "Please verify your account."))
	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{Host: env.addr, User: "tester@example.com", Pass: "secret-pass", TLSMode: "insecure", LabelMode: "move"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ids, _, err := c.ListRecentIDs(ctx, 1)
	if err != nil || len(ids) != 1 {
		t.Fatalf("list recent: %v, %v", ids, err)
	}
	msg, err := c.Fetch(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	doc, err := taxonomy.Parse(configs.DefaultTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	doc.Safety.Fraud.DumpToGmailSpam = false
	fraud := 0.95
	dec := policy.Decide(doc, msg.Email, &typesafe.Response{
		Answers: map[string]typesafe.Answer{typesafe.QuestionSafetyFraud: {Type: "noul", Noul: &fraud}},
	})
	if !dec.NeedsReview || dec.DumpToSpam || dec.RemoveInbox {
		t.Fatalf("expected tag-only fraud decision, got %+v", dec)
	}
	if err := c.Apply(ctx, msg.ID, mailbox.ApplyRequest{AddLabels: dec.Labels, DumpToSpam: dec.DumpToSpam, RemoveInbox: dec.RemoveInbox}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"INBOX", config.ReviewLabel, config.SecurityLabel} {
		if n := env.countMessages(t, name); n != 1 {
			t.Fatalf("%s count = %d, want 1", name, n)
		}
	}
	if n := env.countMessages(t, "Spam"); n != 0 {
		t.Fatalf("Spam count = %d, want 0", n)
	}
}

func TestIMAPWatchIdle(t *testing.T) {
	env := startTestIMAP(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c, err := New(ctx, config.IMAPConfig{
		Host:    env.addr,
		User:    "tester@example.com",
		Pass:    "secret-pass",
		TLSMode: "insecure",
		Inbox:   "INBOX",
		Idle:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	events := make(chan struct{}, 4)
	done := make(chan error, 1)
	go func() {
		done <- c.WatchIdle(ctx, func() {
			select {
			case events <- struct{}{}:
			default:
			}
		})
	}()

	// Give IDLE session a moment to enter IDLE state.
	time.Sleep(150 * time.Millisecond)
	env.appendRaw(t, "INBOX", sampleEML("idle1@example.com", "a@b.c", "Push", "Hello IDLE"))

	select {
	case <-events:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for IDLE notification")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("WatchIdle did not exit promptly on context cancel")
	}
}

func TestIMAPGmailCapabilityDetection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	sawID := make(chan bool, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprint(conn, "* OK Gimap ready for requests\r\n")
		sc := bufio.NewScanner(conn)
		gotID := false
		for sc.Scan() {
			line := sc.Text()
			parts := strings.SplitN(line, " ", 3)
			if len(parts) < 2 {
				continue
			}
			tag, cmd := parts[0], strings.ToUpper(parts[1])
			switch cmd {
			case "LOGIN":
				_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
			case "CAPABILITY":
				_, _ = fmt.Fprint(conn, "* CAPABILITY IMAP4rev1 UNSELECT IDLE NAMESPACE QUOTA ID XLIST CHILDREN X-GM-EXT-1 UIDPLUS MOVE SPECIAL-USE\r\n")
				_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
			case "ID":
				gotID = true
				_, _ = fmt.Fprint(conn, "* ID (\"name\" \"GImap\")\r\n")
				_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
			case "LIST":
				_, _ = fmt.Fprint(conn, "* LIST (\\HasNoChildren) \"/\" \"INBOX\"\r\n")
				_, _ = fmt.Fprint(conn, "* LIST (\\HasNoChildren \\Junk) \"/\" \"[Gmail]/Spam\"\r\n")
				_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
			case "LOGOUT":
				_, _ = fmt.Fprint(conn, "* BYE LOGOUT Requested\r\n")
				_, _ = fmt.Fprintf(conn, "%s OK Good day\r\n", tag)
				sawID <- gotID
				return
			default:
				_, _ = fmt.Fprintf(conn, "%s OK\r\n", tag)
			}
		}
		sawID <- gotID
	}()

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host:      ln.Addr().String(),
		User:      "tester@example.com",
		Pass:      "app-pass",
		TLSMode:   "insecure",
		LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	if info.Strategy != "gmail-labels" {
		t.Fatalf("strategy = %q, want gmail-labels", info.Strategy)
	}
	if info.SpamMailbox != "[Gmail]/Spam" {
		t.Fatalf("spamMailbox = %q, want [Gmail]/Spam", info.SpamMailbox)
	}
	select {
	case ok := <-sawID:
		if !ok {
			t.Fatal("expected client to send RFC 2971 ID when server advertises ID")
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for server goroutine")
	}
}

func TestIMAPFetchBatchAndApplyBatch(t *testing.T) {
	env := startTestIMAP(t, true)
	uid1 := env.appendRaw(t, "INBOX", sampleEML("b1@example.com", "a@university.edu", "Course 1", "Campus body 1"))
	uid2 := env.appendRaw(t, "INBOX", sampleEML("b2@example.com", "b@university.edu", "Course 2", "Campus body 2"))
	uid3 := env.appendRaw(t, "INBOX", sampleEML("b3@example.com", "bank@example.com", "Bank Statement", "Finance body 3"))

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host:      env.addr,
		User:      "tester@example.com",
		Pass:      "secret-pass",
		TLSMode:   "insecure",
		Inbox:     "INBOX",
		LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ids, _, err := c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 3 {
		t.Fatalf("ListRecentIDs = %v err=%v", ids, err)
	}

	// FetchBatch must return all 3 messages in one round-trip and MUST NOT set \Seen.
	fetched, err := c.FetchBatch(ctx, ids)
	if err != nil {
		t.Fatalf("FetchBatch: %v", err)
	}
	if len(fetched) != 3 {
		t.Fatalf("FetchBatch returned %d messages, want 3", len(fetched))
	}
	for _, u := range []imap.UID{uid1, uid2, uid3} {
		for _, f := range env.flagsForUID(t, "INBOX", u) {
			if f == imap.FlagSeen {
				t.Fatalf("FetchBatch marked uid %d as \\Seen", u)
			}
		}
	}

	if err := c.EnsureLabels(ctx, []string{"校园", "金融", "通知/普通"}); err != nil {
		t.Fatal(err)
	}

	// Standard non-Gmail path (slowItems fallback with idempotent dedup).
	failed, err := c.ApplyBatch(ctx, []mailbox.BatchApplyItem{
		{ID: ids[2], Req: mailbox.ApplyRequest{AddLabels: []string{"校园", "通知/普通"}}},
		{ID: ids[1], Req: mailbox.ApplyRequest{AddLabels: []string{"校园"}}},
		{ID: ids[0], Req: mailbox.ApplyRequest{AddLabels: []string{"金融"}}},
	})
	if err != nil || len(failed) != 0 {
		t.Fatalf("ApplyBatch (standard) failed=%v err=%v", failed, err)
	}
	if n := env.countMessages(t, "校园"); n != 2 {
		t.Fatalf("校园 count = %d, want 2", n)
	}
	if n := env.countMessages(t, "金融"); n != 1 {
		t.Fatalf("金融 count = %d, want 1", n)
	}
	if n := env.countMessages(t, "通知/普通"); n != 1 {
		t.Fatalf("通知/普通 count = %d, want 1", n)
	}

	// Gmail grouped UID COPY fast path (simulate isGmail=true against imapmemserver).
	c.mu.Lock()
	c.isGmail = true
	c.mu.Unlock()
	if err := c.EnsureLabels(ctx, []string{"订阅"}); err != nil {
		t.Fatal(err)
	}
	failed, err = c.ApplyBatch(ctx, []mailbox.BatchApplyItem{
		{ID: ids[2], Req: mailbox.ApplyRequest{AddLabels: []string{"订阅"}}},
		{ID: ids[1], Req: mailbox.ApplyRequest{AddLabels: []string{"订阅"}}},
	})
	if err != nil || len(failed) != 0 {
		t.Fatalf("ApplyBatch (gmail fast path) failed=%v err=%v", failed, err)
	}
	if n := env.countMessages(t, "订阅"); n != 2 {
		t.Fatalf("订阅 count = %d, want 2", n)
	}
}

func TestIMAPDuplicateNoMessageIDDeliveriesTrackedIndependently(t *testing.T) {
	env := startTestIMAP(t, true)
	rawNoMsgID := "From: alerts@example.com\r\n" +
		"To: tester@example.com\r\n" +
		"Subject: Duplicate Alert\r\n" +
		"Date: Fri, 18 Dec 2026 10:00:00 +0800\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		"Byte-identical alert without Message-ID.\r\n"
	env.appendRaw(t, "INBOX", rawNoMsgID)
	env.appendRaw(t, "INBOX", rawNoMsgID)

	ctx := context.Background()
	sharedRefs := newMemCopyRefStore()

	// Client 1 simulates a `sync --apply` session copying both deliveries to 待复核.
	c1, err := New(ctx, config.IMAPConfig{
		Host:      env.addr,
		User:      "tester@example.com",
		Pass:      "secret-pass",
		TLSMode:   "insecure",
		Inbox:     "INBOX",
		LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	c1.SetCopyRefStore(sharedRefs, nil)

	ids, _, err := c1.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ListRecentIDs = %v, %v", ids, err)
	}
	if err := c1.EnsureLabels(ctx, []string{config.ReviewLabel}); err != nil {
		t.Fatal(err)
	}

	// Copy delivery 1 -> 1 copy in 待复核.
	if err := c1.Apply(ctx, ids[0], mailbox.ApplyRequest{AddLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 1 {
		t.Fatalf("after first delivery, 待复核 count = %d, want 1", n)
	}

	// Copy byte-identical delivery 2 -> must create a second independent copy (count = 2).
	if err := c1.Apply(ctx, ids[1], mailbox.ApplyRequest{AddLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 2 {
		t.Fatalf("after second identical delivery, 待复核 count = %d, want 2", n)
	}

	// Re-applying delivery 1 must stay idempotent (still 2 copies, not 3).
	if err := c1.Apply(ctx, ids[0], mailbox.ApplyRequest{AddLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 2 {
		t.Fatalf("after re-applying delivery 1, 待复核 count = %d, want 2", n)
	}
	_ = c1.Close()

	// Client 2 simulates a separate `review --accept --apply` process sharing the persisted ref store.
	c2, err := New(ctx, config.IMAPConfig{
		Host:      env.addr,
		User:      "tester@example.com",
		Pass:      "secret-pass",
		TLSMode:   "insecure",
		Inbox:     "INBOX",
		LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.SetCopyRefStore(sharedRefs, nil)

	// Accepting delivery 1 removes only its tracked copy; delivery 2's copy MUST survive.
	if err := c2.Apply(ctx, ids[0], mailbox.ApplyRequest{RemoveLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 1 {
		t.Fatalf("after accepting delivery 1, 待复核 count = %d, want 1", n)
	}

	// Accepting delivery 1 a second time (no-op) must NOT delete delivery 2's copy.
	if err := c2.Apply(ctx, ids[0], mailbox.ApplyRequest{RemoveLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 1 {
		t.Fatalf("after duplicate accept on delivery 1, 待复核 count = %d, want 1", n)
	}

	// Accepting delivery 2 removes the remaining copy cleanly.
	if err := c2.Apply(ctx, ids[1], mailbox.ApplyRequest{RemoveLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 0 {
		t.Fatalf("after accepting delivery 2, 待复核 count = %d, want 0", n)
	}
}

func TestIMAPConditionalStripRespectsPerDeliveryMembership(t *testing.T) {
	env := startTestIMAP(t, true)
	rawNoMsgID := "From: alerts@university.edu\r\n" +
		"To: tester@example.com\r\n" +
		"Subject: Duplicate Campus Notice\r\n" +
		"Date: Fri, 18 Dec 2026 10:00:00 +0800\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		"Identical campus notice without Message-ID.\r\n"
	env.appendRaw(t, "INBOX", rawNoMsgID)
	env.appendRaw(t, "INBOX", rawNoMsgID)

	ctx := context.Background()
	sharedRefs := newMemCopyRefStore()

	c, err := New(ctx, config.IMAPConfig{
		Host:      env.addr,
		User:      "tester@example.com",
		Pass:      "secret-pass",
		TLSMode:   "insecure",
		Inbox:     "INBOX",
		LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetCopyRefStore(sharedRefs, nil)

	ids, _, err := c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ListRecentIDs = %v, %v", ids, err)
	}
	if err := c.EnsureLabels(ctx, []string{"校园", config.ReviewLabel}); err != nil {
		t.Fatal(err)
	}

	// Both identical deliveries receive 校园 and 待复核.
	for _, id := range ids {
		if err := c.Apply(ctx, id, mailbox.ApplyRequest{AddLabels: []string{"校园", config.ReviewLabel}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := env.countMessages(t, "校园"); n != 2 {
		t.Fatalf("校园 count = %d, want 2", n)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 2 {
		t.Fatalf("待复核 count = %d, want 2", n)
	}

	// Accept delivery 1: removes 待复核 only from delivery 1.
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{RemoveLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 1 {
		t.Fatalf("待复核 count after accept = %d, want 1", n)
	}

	// Conditional strip `校园 --if 待复核` must strip ONLY delivery 2; accepted delivery 1 MUST keep 校园.
	stripped, err := c.StripLabelWhere(ctx, "校园", config.ReviewLabel)
	if err != nil {
		t.Fatal(err)
	}
	if stripped != 1 {
		t.Fatalf("stripped = %d, want 1", stripped)
	}
	if n := env.countMessages(t, "校园"); n != 1 {
		t.Fatalf("校园 count after conditional strip = %d, want 1 (accepted delivery must survive)", n)
	}
}

func TestIMAPStripWithInboxFilterMatchesTrackedDuplicates(t *testing.T) {
	env := startTestIMAP(t, true)
	rawDup := "From: alerts@university.edu\r\n" +
		"To: tester@example.com\r\n" +
		"Subject: Identical Notice\r\n" +
		"Date: Fri, 18 Dec 2026 10:00:00 +0800\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		"Identical body for INBOX filter test.\r\n"
	env.appendRaw(t, "INBOX", rawDup)
	env.appendRaw(t, "INBOX", rawDup)

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host:      env.addr,
		User:      "tester@example.com",
		Pass:      "secret-pass",
		TLSMode:   "insecure",
		Inbox:     "INBOX",
		LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ids, _, err := c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ListRecentIDs = %v, %v", ids, err)
	}
	if err := c.EnsureLabels(ctx, []string{"校园"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := c.Apply(ctx, id, mailbox.ApplyRequest{AddLabels: []string{"校园"}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := env.countMessages(t, "校园"); n != 2 {
		t.Fatalf("校园 count = %d, want 2", n)
	}

	// Stripping `校园 --if INBOX` must match both tracked duplicates against INBOX UIDs.
	stripped, err := c.StripLabelWhere(ctx, "校园", "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	if stripped != 2 {
		t.Fatalf("stripped = %d, want 2", stripped)
	}
	if n := env.countMessages(t, "校园"); n != 0 {
		t.Fatalf("校园 count after --if INBOX strip = %d, want 0", n)
	}
	if n := env.countMessages(t, "INBOX"); n != 2 {
		t.Fatalf("INBOX count = %d, want 2 (originals preserved)", n)
	}
}

func TestIMAPConditionalStripDoesNotDeleteMovedIdenticalDelivery(t *testing.T) {
	env := startTestIMAP(t, true)
	raw := sampleEML("dup-moved@example.com", "alerts@university.edu", "Identical", "Same body delivered twice")
	uidA := env.appendRaw(t, "INBOX", raw)
	uidB := env.appendRaw(t, "INBOX", raw)

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host: env.addr, User: "tester@example.com", Pass: "secret-pass",
		TLSMode: "insecure", Inbox: "INBOX", LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := c.EnsureLabels(ctx, []string{"Campus", "Review"}); err != nil {
		t.Fatal(err)
	}
	ids, _, err := c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ListRecentIDs = %v, %v", ids, err)
	}
	// Apply Review to delivery A via Mailbox-Labeler (tracked).
	var idA string
	for _, id := range ids {
		if _, _, u, _ := ParseMessageID(id); u == uidA {
			idA = id
		}
	}
	if err := c.Apply(ctx, idA, mailbox.ApplyRequest{AddLabels: []string{"Review"}}); err != nil {
		t.Fatal(err)
	}

	// Simulate an external mail client moving delivery B out of INBOX into Campus (untracked).
	ext, err := imapclient.DialInsecure(env.addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	if err := ext.Login("tester@example.com", "secret-pass").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ext.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ext.Move(imap.UIDSetNum(uidB), "Campus").Wait(); err != nil {
		t.Fatal(err)
	}

	// INBOX holds A, Review holds tracked A, Campus holds untracked moved B.
	// Conditional strip `Campus --if Review` MUST leave moved delivery B untouched.
	stripped, err := c.StripLabelWhere(ctx, "Campus", "Review")
	if err != nil {
		t.Fatalf("StripLabelWhere error = %v", err)
	}
	if stripped != 0 {
		t.Fatalf("stripped = %d, want 0 (must not delete moved delivery B)", stripped)
	}
	if n := env.countMessages(t, "Campus"); n != 1 {
		t.Fatalf("Campus count = %d, want 1 (moved delivery B must survive)", n)
	}
}

func TestIMAPStripPrefixedInboxLabelNotShadowed(t *testing.T) {
	env := startTestIMAP(t, true)
	raw := sampleEML("pref1@example.com", "boss@example.com", "Work Update", "Prefixed label test")
	env.appendRaw(t, "INBOX", raw)

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host: env.addr, User: "tester@example.com", Pass: "secret-pass",
		TLSMode: "insecure", Inbox: "INBOX", LabelMode: "auto", LabelPrefix: "Labels/",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := c.EnsureLabels(ctx, []string{"INBOX", "Work"}); err != nil {
		t.Fatal(err)
	}
	ids, _, err := c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ListRecentIDs = %v, %v", ids, err)
	}
	// Apply Work (Labels/Work) only; do NOT apply Labels/INBOX.
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{AddLabels: []string{"Work"}}); err != nil {
		t.Fatal(err)
	}

	// `--if INBOX` must resolve to existing `Labels/INBOX` (which is empty), NOT source INBOX.
	stripped, err := c.StripLabelWhere(ctx, "Work", "INBOX")
	if err != nil {
		t.Fatalf("StripLabelWhere(Work, INBOX) err = %v", err)
	}
	if stripped != 0 {
		t.Fatalf("stripped = %d, want 0 (Labels/INBOX is empty)", stripped)
	}
	if n := env.countMessages(t, "Labels/Work"); n != 1 {
		t.Fatalf("Labels/Work count = %d, want 1", n)
	}

	// Apply Labels/INBOX and strip `INBOX` directly -> must strip Labels/INBOX without error.
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{AddLabels: []string{"INBOX"}}); err != nil {
		t.Fatal(err)
	}
	if n := env.countMessages(t, "Labels/INBOX"); n != 1 {
		t.Fatalf("Labels/INBOX count = %d, want 1", n)
	}
	stripped, err = c.StripLabelWhere(ctx, "INBOX", "")
	if err != nil || stripped != 1 {
		t.Fatalf("StripLabelWhere(INBOX) = %d, %v; want 1, nil", stripped, err)
	}
	if n := env.countMessages(t, "Labels/INBOX"); n != 0 {
		t.Fatalf("Labels/INBOX count after strip = %d, want 0", n)
	}
	if n := env.countMessages(t, "INBOX"); n != 1 {
		t.Fatalf("source INBOX count = %d, want 1", n)
	}
}

func TestIMAPStripMoveModeDoesNotDuplicateReturnedInboxOriginal(t *testing.T) {
	env := startTestIMAP(t, true)
	raw := sampleEML("ret1@example.com", "alerts@university.edu", "Returned Mail", "Archived and moved back")
	origUID := env.appendRaw(t, "INBOX", raw)

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host: env.addr, User: "tester@example.com", Pass: "secret-pass",
		TLSMode: "insecure", Inbox: "INBOX", LabelMode: "move",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if err := c.EnsureLabels(ctx, []string{config.ReviewLabel, "Archive"}); err != nil {
		t.Fatal(err)
	}
	ids, _, err := c.ListRecentIDs(ctx, 10)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ListRecentIDs = %v, %v", ids, err)
	}
	// In move mode, Review label copies while preserving original in INBOX (tracked with origUID).
	if err := c.Apply(ctx, ids[0], mailbox.ApplyRequest{AddLabels: []string{config.ReviewLabel}}); err != nil {
		t.Fatal(err)
	}

	// External client moves original from INBOX -> Archive -> back to INBOX (assigning a new UID).
	ext, err := imapclient.DialInsecure(env.addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	if err := ext.Login("tester@example.com", "secret-pass").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ext.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ext.Move(imap.UIDSetNum(origUID), "Archive").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ext.Select("Archive", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	archData, err := ext.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
	if err != nil || len(archData.AllUIDs()) != 1 {
		t.Fatalf("archive search = %v, %v", archData, err)
	}
	if _, err := ext.Move(imap.UIDSetNum(archData.AllUIDs()...), "INBOX").Wait(); err != nil {
		t.Fatal(err)
	}

	// Stripping 待复核 must NOT duplicate the message in INBOX and must NOT expunge ambiguously.
	stripped, err := c.StripLabelWhere(ctx, config.ReviewLabel, "")
	if err == nil || stripped != 0 {
		t.Fatalf("StripLabelWhere = %d, %v; want 0 and ambiguity error", stripped, err)
	}
	if n := env.countMessages(t, "INBOX"); n != 1 {
		t.Fatalf("INBOX count = %d, want 1 (must not duplicate returned original)", n)
	}
	if n := env.countMessages(t, config.ReviewLabel); n != 1 {
		t.Fatalf("待复核 count = %d, want 1 (must remain intact on ambiguity)", n)
	}
}

func TestEncodeMUTF7(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"INBOX", "INBOX"},
		{"Work/Urgent", "Work/Urgent"},
		{"R&D", "R&-D"},
		{"校园", "&aCFW7Q-"},
		{"通知/重要", "&kBp35Q-/&kc2JgQ-"},
		{"待复核", "&X4VZDWg4-"},
	} {
		if got := encodeMUTF7(tc.in); got != tc.want {
			t.Fatalf("encodeMUTF7(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIMAPGmailConditionalStripByXGMMSGID(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu              sync.Mutex
		reviewRemoved   bool
		storeCommands   []string
		sawDeletedFlag  bool
		sawExpungeCmd   bool
		removedLabelsBy = map[string][]string{}
	)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = fmt.Fprint(conn, "* OK Gimap ready for requests\r\n")
				sc := bufio.NewScanner(conn)
				selected := ""
				for sc.Scan() {
					line := sc.Text()
					parts := strings.SplitN(line, " ", 3)
					if len(parts) < 2 {
						continue
					}
					tag, cmd := parts[0], strings.ToUpper(parts[1])
					rest := ""
					if len(parts) == 3 {
						rest = parts[2]
					}
					switch cmd {
					case "LOGIN":
						_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
					case "CAPABILITY":
						_, _ = fmt.Fprint(conn, "* CAPABILITY IMAP4rev1 UNSELECT IDLE ID X-GM-EXT-1 UIDPLUS MOVE SPECIAL-USE\r\n")
						_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
					case "ID":
						_, _ = fmt.Fprint(conn, "* ID (\"name\" \"GImap\")\r\n")
						_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
					case "LIST":
						_, _ = fmt.Fprint(conn, "* LIST (\\HasNoChildren) \"/\" \"INBOX\"\r\n")
						_, _ = fmt.Fprint(conn, "* LIST (\\HasNoChildren) \"/\" \"Work\"\r\n")
						_, _ = fmt.Fprint(conn, "* LIST (\\HasNoChildren) \"/\" \"Review\"\r\n")
						_, _ = fmt.Fprint(conn, "* LIST (\\HasNoChildren \\All) \"/\" \"[Gmail]/All Mail\"\r\n")
						_, _ = fmt.Fprint(conn, "* LIST (\\HasNoChildren \\Junk) \"/\" \"[Gmail]/Spam\"\r\n")
						_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
					case "EXAMINE", "SELECT":
						selected = strings.Trim(rest, `"`)
						switch selected {
						case "Review":
							mu.Lock()
							empty := reviewRemoved
							mu.Unlock()
							if empty {
								_, _ = fmt.Fprint(conn, "* 0 EXISTS\r\n* OK [UIDVALIDITY 20] UIDs valid\r\n")
							} else {
								_, _ = fmt.Fprint(conn, "* 1 EXISTS\r\n* OK [UIDVALIDITY 20] UIDs valid\r\n")
							}
						case "Work":
							_, _ = fmt.Fprint(conn, "* 2 EXISTS\r\n* OK [UIDVALIDITY 30] UIDs valid\r\n")
						default:
							_, _ = fmt.Fprint(conn, "* 2 EXISTS\r\n* OK [UIDVALIDITY 10] UIDs valid\r\n")
						}
						_, _ = fmt.Fprintf(conn, "%s OK [READ-WRITE] %s selected\r\n", tag, selected)
					case "EXPUNGE":
						mu.Lock()
						sawExpungeCmd = true
						mu.Unlock()
						_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
					case "UID":
						upper := strings.ToUpper(rest)
						switch {
						case strings.HasPrefix(upper, "FETCH") && strings.Contains(upper, "X-GM-MSGID"):
							switch selected {
							case "Review":
								// Message with X-GM-MSGID 1000001 has both Review and Work (applied in Gmail Web; no local copy ref).
								_, _ = fmt.Fprint(conn, "* 1 FETCH (X-GM-MSGID 1000001 UID 55 FLAGS (\\Seen))\r\n")
								// Simulate another client removing Review immediately after the condition scan.
								mu.Lock()
								reviewRemoved = true
								mu.Unlock()
							case "Work":
								// Work has both 1000001 (UID 71, matches Review) and 1000002 (UID 72, no Review).
								_, _ = fmt.Fprint(conn, "* 1 FETCH (X-GM-MSGID 1000001 UID 71 FLAGS ())\r\n")
								_, _ = fmt.Fprint(conn, "* 2 FETCH (X-GM-MSGID 1000002 UID 72 FLAGS ())\r\n")
							}
							_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
						case strings.HasPrefix(upper, "STORE"):
							mu.Lock()
							storeCommands = append(storeCommands, rest)
							if strings.Contains(upper, "\\DELETED") {
								sawDeletedFlag = true
							}
							if strings.Contains(upper, "-X-GM-LABELS") {
								removedLabelsBy[selected] = append(removedLabelsBy[selected], rest)
							}
							mu.Unlock()
							_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
						case strings.HasPrefix(upper, "EXPUNGE"):
							mu.Lock()
							sawExpungeCmd = true
							mu.Unlock()
							_, _ = fmt.Fprintf(conn, "%s OK Success\r\n", tag)
						default:
							_, _ = fmt.Fprintf(conn, "%s OK\r\n", tag)
						}
					case "LOGOUT":
						_, _ = fmt.Fprint(conn, "* BYE LOGOUT Requested\r\n")
						_, _ = fmt.Fprintf(conn, "%s OK Good day\r\n", tag)
						return
					default:
						_, _ = fmt.Fprintf(conn, "%s OK\r\n", tag)
					}
				}
			}(conn)
		}
	}()

	ctx := context.Background()
	c, err := New(ctx, config.IMAPConfig{
		Host:      ln.Addr().String(),
		User:      "tester@example.com",
		Pass:      "app-pass",
		TLSMode:   "insecure",
		LabelMode: "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Refuses stripping Gmail system folders.
	if _, err := c.StripLabelWhere(ctx, "[Gmail]/All Mail", ""); err == nil {
		t.Fatal("expected error when attempting to strip [Gmail]/All Mail")
	}

	// Neither Work nor Review has any local copy record; another client removes Review
	// between matching and writing. StripLabelWhere must match by X-GM-MSGID and remove
	// Work using -X-GM-LABELS without ever sending \Deleted or EXPUNGE.
	stripped, err := c.StripLabelWhere(ctx, "Work", "Review")
	if err != nil {
		t.Fatalf("StripLabelWhere(Work, Review) err = %v", err)
	}
	if stripped != 1 {
		t.Fatalf("stripped = %d, want 1", stripped)
	}
	mu.Lock()
	defer mu.Unlock()
	if sawDeletedFlag || sawExpungeCmd {
		t.Fatalf("Gmail label strip sent destructive command: deleted=%v expunge=%v stores=%v", sawDeletedFlag, sawExpungeCmd, storeCommands)
	}
	got := removedLabelsBy["Work"]
	if len(got) != 1 || !strings.Contains(got[0], `71 -X-GM-LABELS.SILENT ("Work")`) {
		t.Fatalf("Gmail label removal commands in Work = %v, want 71 -X-GM-LABELS.SILENT (\"Work\")", got)
	}
}
