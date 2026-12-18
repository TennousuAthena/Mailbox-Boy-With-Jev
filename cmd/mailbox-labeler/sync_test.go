package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"mailbox-labeler/internal/app"
	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/mailbox"
	"mailbox-labeler/internal/store"
	"mailbox-labeler/internal/typesafe"
)

func TestSyncDryRunPreservesPendingLabels(t *testing.T) {
	for _, tc := range []struct {
		name  string
		since time.Time
		batch bool
	}{
		{name: "incremental single"},
		{name: "incremental batch", batch: true},
		{name: "since single", since: time.Now().AddDate(0, 0, -7)},
		{name: "since batch", since: time.Now().AddDate(0, 0, -7), batch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newSyncTestStore(t)
			startSyncTestClassifier(t, nil)
			backend := newSyncTestMailbox("m2", "m1")
			var mb mailbox.Client = backend
			if tc.batch {
				mb = &batchSyncTestMailbox{backend}
			}
			preview, err := runSync(context.Background(), mb, 0, tc.since, 2, false, false, false, true, nil)
			if err != nil || preview.Processed != 2 || preview.Applied != 0 || len(backend.labels) != 0 {
				t.Fatalf("dry run = %+v, %v; labels = %v", preview, err, backend.labels)
			}
			assertSyncCursor(t, db, "before")
			for _, id := range backend.ids {
				if _, exists, err := db.Get(id); err != nil || exists {
					t.Fatalf("dry run cached %s: exists=%v err=%v", id, exists, err)
				}
			}

			applied, err := runSync(context.Background(), mb, 0, tc.since, 2, true, false, false, true, nil)
			if err != nil || applied.Processed != 2 || applied.Applied != 2 {
				t.Fatalf("apply = %+v, %v", applied, err)
			}
			for _, id := range backend.ids {
				if !slices.Contains(backend.labels[id], "校园") {
					t.Fatalf("%s labels = %v, want 校园", id, backend.labels[id])
				}
			}
			assertSyncCursor(t, db, "head")
		})
	}
}

func TestSyncCappedSincePreservesIncrementalCursor(t *testing.T) {
	db := newSyncTestStore(t)
	startSyncTestClassifier(t, nil)
	mb := newSyncTestMailbox("m5", "m4", "m3", "m2", "m1")
	since, err := parseSinceFlag("7d")
	if err != nil {
		t.Fatal(err)
	}
	backfill, err := runSync(context.Background(), mb, 1, since, 2, true, false, false, true, nil)
	if err != nil || backfill.Applied != 1 || len(mb.labels) != 1 || len(mb.labels["m5"]) == 0 {
		t.Fatalf("capped backfill = %+v, %v; labels = %v", backfill, err, mb.labels)
	}
	assertSyncCursor(t, db, "before")

	incremental, err := runSync(context.Background(), mb, 20, time.Time{}, 2, true, false, false, true, nil)
	if err != nil || incremental.Applied != 4 || incremental.Skipped != 1 || len(mb.labels) != 5 {
		t.Fatalf("incremental sync = %+v, %v; labels = %v", incremental, err, mb.labels)
	}
	assertSyncCursor(t, db, "head")
}

func TestSyncSinceFailurePreservesIncrementalCursor(t *testing.T) {
	db := newSyncTestStore(t)
	startSyncTestClassifier(t, nil)
	mb := newSyncTestMailbox("m2", "m1")
	mb.failID = "m1"
	since := time.Now().AddDate(0, 0, -7)
	backfill, err := runSync(context.Background(), &batchSyncTestMailbox{mb}, 2, since, 2, true, false, false, true, nil)
	if err != nil || backfill.Applied != 1 || backfill.Failed != 1 {
		t.Fatalf("partial backfill = %+v, %v", backfill, err)
	}
	assertSyncCursor(t, db, "before")

	mb.failID = ""
	incremental, err := runSync(context.Background(), mb, 20, time.Time{}, 2, true, false, false, true, nil)
	if err != nil || incremental.Applied != 1 || incremental.Skipped != 1 || len(mb.labels["m1"]) == 0 {
		t.Fatalf("incremental retry = %+v, %v; labels = %v", incremental, err, mb.labels)
	}
	assertSyncCursor(t, db, "head")
}

func TestSyncCancelledBatchPreservesIncrementalCursor(t *testing.T) {
	db := newSyncTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startSyncTestClassifier(t, cancel)
	backend := newSyncTestMailbox("m2", "m1")
	mb := &batchSyncTestMailbox{backend}

	_, err := runSync(ctx, mb, 20, time.Time{}, 1, true, false, false, true, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("sync error = %v, want context.Canceled", err)
	}
	if len(backend.labels) != 0 {
		t.Fatalf("cancelled batch wrote labels: %v", backend.labels)
	}
	assertSyncCursor(t, db, "before")
}

const syncTestCursorKey = "imap_cursor:test"

func newSyncTestStore(t *testing.T) *store.DB {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("MAILBOX_LABELER_CONFIG_DIR", tmp)
	t.Setenv("MAILBOX_LABELER_DATA_DIR", tmp)
	if _, err := app.InitTaxonomy(false); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(config.DatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.SetMeta(syncTestCursorKey, "before"); err != nil {
		t.Fatal(err)
	}
	return db
}

func assertSyncCursor(t *testing.T, db *store.DB, want string) {
	t.Helper()
	if got, err := db.Meta(syncTestCursorKey); err != nil || got != want {
		t.Fatalf("stored cursor = %q, %v; want %q", got, err, want)
	}
}

func startSyncTestClassifier(t *testing.T, beforeResponse func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if beforeResponse != nil {
			beforeResponse()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "test",
			"answers": map[string]any{
				typesafe.QuestionChoiceCategory: map[string]any{
					"type": "choice", "choice": "campus", "confidence": 0.95,
					"probabilities": map[string]float64{"campus": 0.95, "other": 0.05},
				},
			},
		})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("DECISION_ENDPOINT", srv.URL)
	t.Setenv("DECISION_API_KEY", "")
	t.Setenv("STARTLUX_ENDPOINT", "")
	t.Setenv("STARTLUX_API_KEY", "")
	t.Setenv("TYPESAFE_ENDPOINT", "")
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("MAILBOX_LABELER_PACK_MODE", "compact")
	t.Setenv("MAILBOXBOY_PACK_MODE", "")
}

type syncTestMailbox struct {
	mailbox.Client
	ids    []string
	failID string
	mu     sync.Mutex
	labels map[string][]string
}

func newSyncTestMailbox(ids ...string) *syncTestMailbox {
	return &syncTestMailbox{ids: ids, labels: make(map[string][]string)}
}

func (*syncTestMailbox) Mode() string      { return "imap" }
func (*syncTestMailbox) CursorKey() string { return syncTestCursorKey }

func (mb *syncTestMailbox) AddedIDs(_ context.Context, cursor string) ([]string, string, error) {
	if cursor == "head" {
		return nil, "head", nil
	}
	return mb.ids, "head", nil
}

func (mb *syncTestMailbox) ListIDsSince(_ context.Context, _ time.Time, max int64) ([]string, string, error) {
	ids := mb.ids
	if max > 0 && int64(len(ids)) > max {
		ids = ids[:max]
	}
	return ids, "head", nil
}

func (mb *syncTestMailbox) Fetch(_ context.Context, id string) (mailbox.Message, error) {
	if id == mb.failID {
		return mailbox.Message{}, errors.New("test fetch failure")
	}
	return mailbox.Message{ID: id, Email: mail.Email{
		FromAddress: "registrar@university.edu", Subject: "Tuition deadline", BodyText: "Tuition is due tomorrow.",
	}}, nil
}

func (*syncTestMailbox) EnsureLabels(context.Context, []string) error { return nil }

func (mb *syncTestMailbox) Apply(_ context.Context, id string, req mailbox.ApplyRequest) error {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	mb.labels[id] = append(mb.labels[id], req.AddLabels...)
	return nil
}

type batchSyncTestMailbox struct{ *syncTestMailbox }

func (mb *batchSyncTestMailbox) FetchBatch(ctx context.Context, ids []string) (map[string]mailbox.Message, error) {
	msgs := make(map[string]mailbox.Message, len(ids))
	for _, id := range ids {
		msg, err := mb.Fetch(ctx, id)
		if err != nil {
			return nil, err
		}
		msgs[id] = msg
	}
	return msgs, nil
}

func (mb *batchSyncTestMailbox) ApplyBatch(ctx context.Context, items []mailbox.BatchApplyItem) (map[string]error, error) {
	for _, it := range items {
		if err := mb.Apply(ctx, it.ID, it.Req); err != nil {
			return nil, err
		}
	}
	return nil, nil
}
