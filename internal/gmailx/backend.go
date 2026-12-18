package gmailx

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/api/gmail/v1"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/mailbox"
)

// Backend adapts *Client to the provider-agnostic mailbox.Client interface for
// standalone (Google Gmail OAuth API) mode.
type Backend struct {
	client *Client

	mu      sync.Mutex
	labelID map[string]string
}

var (
	_ mailbox.Client      = (*Backend)(nil)
	_ mailbox.PushWatcher = (*Backend)(nil)
)

func NewBackend(ctx context.Context) (*Backend, error) {
	c, err := New(ctx)
	if err != nil {
		return nil, err
	}
	return WrapBackend(c), nil
}

func WrapBackend(c *Client) *Backend {
	return &Backend{client: c}
}

func (b *Backend) Mode() string      { return config.ModeStandalone }
func (b *Backend) CursorKey() string { return "history_id" }
func (b *Backend) Close() error      { return nil }

func (b *Backend) Info(ctx context.Context) (mailbox.Info, error) {
	p, err := b.client.svc.Users.GetProfile("me").Context(ctx).Do()
	if err != nil {
		return mailbox.Info{}, err
	}
	return mailbox.Info{
		Mode:        config.ModeStandalone,
		Backend:     "gmail-api",
		Account:     p.EmailAddress,
		Strategy:    "gmail-api",
		SpamMailbox: "SPAM",
		Delimiter:   "/",
	}, nil
}

func (b *Backend) CurrentCursor(ctx context.Context) (string, error) {
	h, err := b.client.ProfileHistoryID(ctx)
	if err != nil {
		return "", err
	}
	if h == 0 {
		return "", nil
	}
	return strconv.FormatUint(h, 10), nil
}

func (b *Backend) ListRecentIDs(ctx context.Context, max int64) ([]string, string, error) {
	ids, h, err := b.client.ListRecentIDs(ctx, max)
	if err != nil {
		return nil, "", err
	}
	cursor := ""
	if h != 0 {
		cursor = strconv.FormatUint(h, 10)
	}
	return ids, cursor, nil
}

func (b *Backend) ListIDsSince(ctx context.Context, since time.Time, max int64) ([]string, string, error) {
	q := fmt.Sprintf("after:%d", since.Unix())
	var ids []string
	pageToken := ""
	for {
		pageSize := int64(500)
		if max > 0 {
			rem := max - int64(len(ids))
			if rem <= 0 {
				break
			}
			if rem < pageSize {
				pageSize = rem
			}
		}
		call := b.client.svc.Users.Messages.List("me").Context(ctx).LabelIds("INBOX").Q(q).MaxResults(pageSize)
		if pageToken != "" {
			call = call.PageToken(pageToken)
		}
		r, err := call.Do()
		if err != nil {
			return nil, "", err
		}
		for _, m := range r.Messages {
			if m.Id != "" {
				ids = append(ids, m.Id)
			}
		}
		if r.NextPageToken == "" || (max > 0 && int64(len(ids)) >= max) {
			break
		}
		pageToken = r.NextPageToken
	}
	cur, err := b.CurrentCursor(ctx)
	if err != nil {
		return ids, "", err
	}
	return ids, cur, nil
}

func (b *Backend) AddedIDs(ctx context.Context, cursor string) ([]string, string, error) {
	start, err := strconv.ParseUint(strings.TrimSpace(cursor), 10, 64)
	if err != nil {
		return nil, "", fmt.Errorf("%w: invalid gmail history_id %q", mailbox.ErrCursorExpired, cursor)
	}
	ids, next, err := b.client.HistoryAddedIDs(ctx, start)
	if err != nil {
		if HistoryExpired(err) {
			return nil, "", fmt.Errorf("%w: %v", mailbox.ErrCursorExpired, err)
		}
		return nil, "", err
	}
	nextStr := ""
	if next != 0 {
		nextStr = strconv.FormatUint(next, 10)
	}
	return ids, nextStr, nil
}

func (b *Backend) Fetch(ctx context.Context, id string) (mailbox.Message, error) {
	m, err := b.client.Fetch(ctx, id)
	if err != nil {
		return mailbox.Message{}, err
	}
	cursor := ""
	if m.HistoryID != 0 {
		cursor = strconv.FormatUint(m.HistoryID, 10)
	}
	return mailbox.Message{
		ID:       m.ID,
		ThreadID: m.ThreadID,
		Cursor:   cursor,
		Labels:   m.LabelIDs,
		IsSpam:   HasSpam(m.LabelIDs),
		Email:    m.Email,
	}, nil
}

func (b *Backend) EnsureLabels(ctx context.Context, names []string) error {
	idMap, err := b.client.EnsureLabels(ctx, names)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.labelID = idMap
	b.mu.Unlock()
	return nil
}

func (b *Backend) resolveLabelIDs(ctx context.Context, names []string, createMissing bool) (map[string]string, error) {
	b.mu.Lock()
	cached := b.labelID
	b.mu.Unlock()

	missing := false
	if cached == nil {
		missing = true
	} else {
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n == "" || isSystemLabel(n) {
				continue
			}
			if _, ok := cached[n]; !ok {
				missing = true
				break
			}
		}
	}
	if !missing {
		return cached, nil
	}
	if createMissing {
		idMap, err := b.client.EnsureLabels(ctx, names)
		if err != nil {
			return nil, err
		}
		b.mu.Lock()
		b.labelID = idMap
		b.mu.Unlock()
		return idMap, nil
	}
	existing, err := b.client.svc.Users.Labels.List("me").Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	byName := map[string]string{}
	for _, l := range existing.Labels {
		byName[l.Name] = l.Id
	}
	b.mu.Lock()
	b.labelID = byName
	b.mu.Unlock()
	return byName, nil
}

func isSystemLabel(name string) bool {
	switch name {
	case "INBOX", "SPAM", "TRASH", "UNREAD", "STARRED", "IMPORTANT", "SENT", "DRAFT":
		return true
	default:
		return false
	}
}

func (b *Backend) Apply(ctx context.Context, id string, req mailbox.ApplyRequest) error {
	var needCreate []string
	for _, name := range req.AddLabels {
		if n := strings.TrimSpace(name); n != "" {
			needCreate = append(needCreate, n)
		}
	}
	var needLookup []string
	for _, name := range req.RemoveLabels {
		if n := strings.TrimSpace(name); n != "" {
			needLookup = append(needLookup, n)
		}
	}

	var idMap map[string]string
	var err error
	if len(needCreate) > 0 {
		idMap, err = b.resolveLabelIDs(ctx, needCreate, true)
		if err != nil {
			return err
		}
	} else if len(needLookup) > 0 {
		idMap, err = b.resolveLabelIDs(ctx, needLookup, false)
		if err != nil {
			return err
		}
	}

	mod := &gmail.ModifyMessageRequest{}
	for _, name := range needCreate {
		if isSystemLabel(name) {
			mod.AddLabelIds = append(mod.AddLabelIds, name)
			continue
		}
		lid, ok := idMap[name]
		if !ok {
			return fmt.Errorf("unknown gmail label %q", name)
		}
		mod.AddLabelIds = append(mod.AddLabelIds, lid)
	}
	if req.DumpToSpam {
		mod.AddLabelIds = append(mod.AddLabelIds, "SPAM")
	}
	for _, name := range needLookup {
		if isSystemLabel(name) {
			mod.RemoveLabelIds = append(mod.RemoveLabelIds, name)
			continue
		}
		if lid, ok := idMap[name]; ok {
			mod.RemoveLabelIds = append(mod.RemoveLabelIds, lid)
		}
	}
	if req.RemoveInbox {
		mod.RemoveLabelIds = append(mod.RemoveLabelIds, "INBOX")
	}
	if len(mod.AddLabelIds) == 0 && len(mod.RemoveLabelIds) == 0 {
		return nil
	}
	_, err = b.client.svc.Users.Messages.Modify("me", id, mod).Context(ctx).Do()
	return err
}

func (b *Backend) StripLabelWhere(ctx context.Context, removeName, amongName string) (int, error) {
	return b.client.StripLabelWhere(ctx, removeName, amongName)
}

func (b *Backend) Watch(ctx context.Context, topic string) (string, time.Time, error) {
	h, exp, err := b.client.Watch(ctx, topic)
	if err != nil {
		return "", time.Time{}, err
	}
	cursor := ""
	if h != 0 {
		cursor = strconv.FormatUint(h, 10)
	}
	return cursor, exp, nil
}
