package store_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mailbox-labeler/internal/store"
)

func TestUpsertAndReview(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.Upsert(store.Record{
		MessageID:    "m1",
		FromAddress:  "a@b.c",
		Subject:      "hello",
		ClassifiedAt: time.Now(),
		NeedsReview:  true,
		Labels:       []string{"待复核"},
		PackVersion:  "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := db.ListReview(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].MessageID != "m1" {
		t.Fatalf("%+v", list)
	}
	if err := db.SetHistoryID("42"); err != nil {
		t.Fatal(err)
	}
	h, err := db.HistoryID()
	if err != nil || h != "42" {
		t.Fatalf("history %s %v", h, err)
	}
}

func TestSingleFileBackupWhileSecondHandleOpen(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mailbox.db")

	// Simulate long-lived IMAP daemon copy-ref connection staying open.
	dbLong, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbLong.Close()
	if err := dbLong.PutCopyRef("scope1", 1, 7, "待复核", store.CopyRef{DstValidity: 2, DstUID: 101}); err != nil {
		t.Fatal(err)
	}

	// Simulate per-sync handle committing review record + cursor and closing while dbLong stays open.
	dbSync, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbSync.Upsert(store.Record{
		MessageID:    "imap:scope1:1:7",
		FromAddress:  "alerts@example.com",
		Subject:      "Review item",
		ClassifiedAt: time.Now(),
		NeedsReview:  true,
		Labels:       []string{"待复核"},
		PackVersion:  "pack1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := dbSync.SetMeta("imap_cursor:test", "1:7"); err != nil {
		t.Fatal(err)
	}
	if err := dbSync.Close(); err != nil {
		t.Fatal(err)
	}

	// Copy ONLY the main database file (no -wal/-shm sidecars) while dbLong is still open.
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(dir, "backup.db")
	if err := os.WriteFile(backupPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	restored, err := store.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()

	if cur, err := restored.Meta("imap_cursor:test"); err != nil || cur != "1:7" {
		t.Fatalf("restored cursor = %q, %v; want 1:7", cur, err)
	}
	if rows, err := restored.ListReview(10); err != nil || len(rows) != 1 || rows[0].MessageID != "imap:scope1:1:7" {
		t.Fatalf("restored review rows = %+v, %v", rows, err)
	}
	if ref, ok, err := restored.GetCopyRef("scope1", 1, 7, "待复核"); err != nil || !ok || ref.DstValidity != 2 || ref.DstUID != 101 {
		t.Fatalf("restored copy ref = %+v, ok=%v, err=%v", ref, ok, err)
	}
}
