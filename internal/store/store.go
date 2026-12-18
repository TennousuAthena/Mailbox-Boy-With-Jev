package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"mailboxboy/internal/policy"
)

type DB struct {
	sql *sql.DB
}

type Record struct {
	MessageID    string
	ThreadID     string
	HistoryID    string
	FromAddress  string
	Subject      string
	Date         string
	Snippet      string
	ClassifiedAt time.Time
	PackVersion  string
	DumpToSpam   bool
	NeedsReview  bool
	Labels       []string
	AnswersJSON  string
	DecisionJSON string
}

func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	sqlDB, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.Exec(`PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000; PRAGMA journal_mode = WAL;`); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	db := &DB{sql: sqlDB}
	if err := db.migrate(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) Close() error { return db.sql.Close() }

func (db *DB) migrate() error {
	_, err := db.sql.Exec(`
CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
  id TEXT PRIMARY KEY,
  thread_id TEXT,
  history_id TEXT,
  from_address TEXT,
  subject TEXT,
  date TEXT,
  snippet TEXT,
  classified_at TEXT,
  pack_version TEXT,
  dump_to_spam INTEGER,
  needs_review INTEGER,
  labels_json TEXT,
  answers_json TEXT,
  decision_json TEXT
);
CREATE TABLE IF NOT EXISTS imap_copy_refs (
  scope TEXT NOT NULL,
  src_validity INTEGER NOT NULL,
  src_uid INTEGER NOT NULL,
  folder TEXT NOT NULL,
  dst_validity INTEGER NOT NULL,
  dst_uid INTEGER NOT NULL,
  PRIMARY KEY (scope, src_validity, src_uid, folder)
);
`)
	return err
}

type CopyRef struct {
	DstValidity uint32
	DstUID      uint32
}

type CopyRefKey struct {
	SrcValidity uint32
	SrcUID      uint32
}

func (db *DB) GetCopyRef(scope string, srcValidity, srcUID uint32, folder string) (CopyRef, bool, error) {
	var ref CopyRef
	err := db.sql.QueryRow(`SELECT dst_validity, dst_uid FROM imap_copy_refs
WHERE scope = ? AND src_validity = ? AND src_uid = ? AND folder = ?`,
		scope, srcValidity, srcUID, folder).Scan(&ref.DstValidity, &ref.DstUID)
	if err == sql.ErrNoRows {
		return CopyRef{}, false, nil
	}
	return ref, err == nil, err
}

func (db *DB) ListFolderCopyRefs(scope, folder string) (map[CopyRefKey]CopyRef, error) {
	rows, err := db.sql.Query(`SELECT src_validity, src_uid, dst_validity, dst_uid FROM imap_copy_refs
WHERE scope = ? AND folder = ?`, scope, folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[CopyRefKey]CopyRef)
	for rows.Next() {
		var k CopyRefKey
		var v CopyRef
		if err := rows.Scan(&k.SrcValidity, &k.SrcUID, &v.DstValidity, &v.DstUID); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func (db *DB) PutCopyRef(scope string, srcValidity, srcUID uint32, folder string, dst CopyRef) error {
	_, err := db.sql.Exec(`INSERT INTO imap_copy_refs(scope, src_validity, src_uid, folder, dst_validity, dst_uid)
VALUES(?, ?, ?, ?, ?, ?)
ON CONFLICT(scope, src_validity, src_uid, folder) DO UPDATE SET
  dst_validity = excluded.dst_validity,
  dst_uid = excluded.dst_uid`,
		scope, srcValidity, srcUID, folder, dst.DstValidity, dst.DstUID)
	return err
}

func (db *DB) DeleteCopyRef(scope string, srcValidity, srcUID uint32, folder string) error {
	_, err := db.sql.Exec(`DELETE FROM imap_copy_refs
WHERE scope = ? AND src_validity = ? AND src_uid = ? AND folder = ?`,
		scope, srcValidity, srcUID, folder)
	return err
}

func (db *DB) DeleteFolderCopyRefsByDest(scope, folder string, dstValidity uint32, dstUIDs []uint32) error {
	for _, uid := range dstUIDs {
		if _, err := db.sql.Exec(`DELETE FROM imap_copy_refs
WHERE scope = ? AND folder = ? AND dst_validity = ? AND dst_uid = ?`,
			scope, folder, dstValidity, uid); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) Meta(key string) (string, error) {
	var v string
	err := db.sql.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

func (db *DB) SetMeta(key, value string) error {
	_, err := db.sql.Exec(`INSERT INTO meta(key, value) VALUES(?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (db *DB) HistoryID() (string, error) { return db.Meta("history_id") }
func (db *DB) SetHistoryID(id string) error {
	return db.SetMeta("history_id", id)
}

func (db *DB) Get(id string) (Record, bool, error) {
	var r Record
	var classified string
	var dump, review int
	var labels, answers, decision string
	err := db.sql.QueryRow(`
SELECT id, thread_id, history_id, from_address, subject, date, snippet,
       classified_at, pack_version, dump_to_spam, needs_review, labels_json, answers_json, decision_json
FROM messages WHERE id = ?`, id).Scan(
		&r.MessageID, &r.ThreadID, &r.HistoryID, &r.FromAddress, &r.Subject, &r.Date, &r.Snippet,
		&classified, &r.PackVersion, &dump, &review, &labels, &answers, &decision,
	)
	if err == sql.ErrNoRows {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	r.DumpToSpam = dump != 0
	r.NeedsReview = review != 0
	r.AnswersJSON = answers
	r.DecisionJSON = decision
	_ = json.Unmarshal([]byte(labels), &r.Labels)
	if classified != "" {
		r.ClassifiedAt, _ = time.Parse(time.RFC3339, classified)
	}
	return r, true, nil
}

func (db *DB) Upsert(r Record) error {
	labels, _ := json.Marshal(r.Labels)
	dump, review := 0, 0
	if r.DumpToSpam {
		dump = 1
	}
	if r.NeedsReview {
		review = 1
	}
	_, err := db.sql.Exec(`INSERT INTO messages(
  id, thread_id, history_id, from_address, subject, date, snippet,
  classified_at, pack_version, dump_to_spam, needs_review, labels_json, answers_json, decision_json
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  thread_id=excluded.thread_id,
  history_id=excluded.history_id,
  from_address=excluded.from_address,
  subject=excluded.subject,
  date=excluded.date,
  snippet=excluded.snippet,
  classified_at=excluded.classified_at,
  pack_version=excluded.pack_version,
  dump_to_spam=excluded.dump_to_spam,
  needs_review=excluded.needs_review,
  labels_json=excluded.labels_json,
  answers_json=excluded.answers_json,
  decision_json=excluded.decision_json`,
		r.MessageID, r.ThreadID, r.HistoryID, r.FromAddress, r.Subject, r.Date, r.Snippet,
		r.ClassifiedAt.UTC().Format(time.RFC3339), r.PackVersion, dump, review, string(labels), r.AnswersJSON, r.DecisionJSON,
	)
	return err
}

func (db *DB) ListReview(limit int) ([]Record, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.sql.Query(`SELECT id, thread_id, from_address, subject, date, snippet, labels_json, pack_version, answers_json, decision_json
FROM messages WHERE needs_review = 1 ORDER BY classified_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		var labels string
		if err := rows.Scan(&r.MessageID, &r.ThreadID, &r.FromAddress, &r.Subject, &r.Date, &r.Snippet, &labels, &r.PackVersion, &r.AnswersJSON, &r.DecisionJSON); err != nil {
			return nil, err
		}
		r.NeedsReview = true
		_ = json.Unmarshal([]byte(labels), &r.Labels)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (db *DB) Stats() (total, needsReview, dumped int, err error) {
	err = db.sql.QueryRow(`SELECT
		COUNT(*),
		COALESCE(SUM(CASE WHEN needs_review != 0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN dump_to_spam != 0 THEN 1 ELSE 0 END), 0)
	FROM messages`).Scan(&total, &needsReview, &dumped)
	return total, needsReview, dumped, err
}

func EncodeDecision(d policy.Decision) string {
	b, _ := json.Marshal(d)
	return string(b)
}

func MustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%q", err.Error())
	}
	return string(b)
}
