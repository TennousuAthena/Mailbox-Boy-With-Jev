package store_test

import (
	"path/filepath"
	"testing"
	"time"

	"mailboxboy/internal/store"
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
