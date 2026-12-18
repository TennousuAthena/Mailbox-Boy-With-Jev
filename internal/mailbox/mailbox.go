package mailbox

import (
	"context"
	"errors"
	"time"

	"mailbox-labeler/internal/mail"
)

// ErrCursorExpired indicates the persisted incremental sync cursor is no longer
// valid (e.g. Gmail history expired or IMAP UIDVALIDITY changed).
var ErrCursorExpired = errors.New("mailbox sync cursor expired")

// Message is the provider-agnostic representation of a fetched email.
type Message struct {
	ID       string
	ThreadID string
	Cursor   string
	Labels   []string
	IsSpam   bool
	Email    mail.Email
}

// ApplyRequest describes the label/folder updates produced by policy.
type ApplyRequest struct {
	AddLabels    []string
	RemoveLabels []string
	DumpToSpam   bool
	RemoveInbox  bool
}

// Info describes the connected backend for status/auth diagnostics.
type Info struct {
	Mode         string   `json:"mode"`
	Backend      string   `json:"backend"`
	Account      string   `json:"account,omitempty"`
	Strategy     string   `json:"strategy,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	SpamMailbox  string   `json:"spam_mailbox,omitempty"`
	Delimiter    string   `json:"delimiter,omitempty"`
}

// Client abstracts mailbox sync, fetch, and label/folder mutations across
// standalone (Gmail OAuth API) and IMAP modes.
type Client interface {
	Mode() string
	CursorKey() string
	Info(ctx context.Context) (Info, error)
	CurrentCursor(ctx context.Context) (string, error)
	ListRecentIDs(ctx context.Context, max int64) (ids []string, cursor string, err error)
	ListIDsSince(ctx context.Context, since time.Time, max int64) (ids []string, cursor string, err error)
	AddedIDs(ctx context.Context, cursor string) (ids []string, nextCursor string, err error)
	Fetch(ctx context.Context, id string) (Message, error)
	EnsureLabels(ctx context.Context, names []string) error
	Apply(ctx context.Context, id string, req ApplyRequest) error
	StripLabelWhere(ctx context.Context, removeName, amongName string) (int, error)
	Close() error
}

// PushWatcher is implemented by backends that support cloud push registration
// (standalone Gmail API Pub/Sub users.watch).
type PushWatcher interface {
	Watch(ctx context.Context, topic string) (cursor string, expires time.Time, err error)
}

// IdleWatcher is implemented by backends that support real-time mailbox IDLE
// notifications (IMAP RFC 2177).
type IdleWatcher interface {
	WatchIdle(ctx context.Context, onEvent func()) error
}

// BatchFetcher is an optional fast path for fetching multiple messages in a
// single network round-trip (e.g. IMAP UID FETCH <set> BODY.PEEK[]).
type BatchFetcher interface {
	FetchBatch(ctx context.Context, ids []string) (map[string]Message, error)
}

// BatchApplyItem pairs a message ID with its label/folder mutation.
type BatchApplyItem struct {
	ID  string
	Req ApplyRequest
}

// BatchApplier is an optional fast path for grouping label writes across
// multiple messages (e.g. IMAP UID COPY <uidSet> <label>).
type BatchApplier interface {
	ApplyBatch(ctx context.Context, items []BatchApplyItem) (failed map[string]error, err error)
}
