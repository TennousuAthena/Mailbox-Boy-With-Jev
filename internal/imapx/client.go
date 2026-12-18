package imapx

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"mailboxboy/internal/config"
	"mailboxboy/internal/mail"
	"mailboxboy/internal/mailbox"
)

const capGmailExt imap.Cap = "X-GM-EXT-1"

// Client implements mailbox.Client and mailbox.IdleWatcher over standard IMAP,
// with automatic support for Gmail IMAP labels (X-GM-EXT-1), RFC 6154
// SPECIAL-USE (\Junk) discovery, RFC 2971 ID (for 163/126 NetEase), and IDLE.
type Client struct {
	cfg config.IMAPConfig

	mu          sync.Mutex
	conn        *imapclient.Client
	caps        imap.CapSet
	delimiter   rune
	isGmail     bool
	spamMailbox string
	mailboxes   map[string]struct{}
	selected    string
	selData     *imap.SelectData
	selReadOnly bool
}

var (
	_ mailbox.Client       = (*Client)(nil)
	_ mailbox.IdleWatcher  = (*Client)(nil)
	_ mailbox.BatchFetcher = (*Client)(nil)
	_ mailbox.BatchApplier = (*Client)(nil)
)

// New creates an IMAP client from cfg and verifies connectivity + login.
func New(ctx context.Context, cfg config.IMAPConfig) (*Client, error) {
	cfg.Host = config.NormalizeIMAPAddr(cfg.Host, cfg.TLSMode)
	if cfg.Inbox == "" {
		cfg.Inbox = "INBOX"
	}
	if cfg.TLSMode == "" {
		cfg.TLSMode = "tls"
	}
	if cfg.LabelMode == "" {
		cfg.LabelMode = "auto"
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	c := &Client{cfg: cfg, delimiter: '/'}
	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// NewFromEnv loads IMAPConfig from environment / .env and connects.
func NewFromEnv(ctx context.Context) (*Client, error) {
	return New(ctx, config.LoadIMAPConfig())
}

func (c *Client) Mode() string { return config.ModeIMAP }

func (c *Client) CursorKey() string {
	return fmt.Sprintf("imap_cursor:%s:%s:%s", strings.ToLower(c.cfg.Host), strings.ToLower(c.cfg.User), c.cfg.Inbox)
}

func (c *Client) IdleEnabled() bool { return c.cfg.Idle }

func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

func (c *Client) closeLocked() error {
	if c.conn == nil {
		return nil
	}
	conn := c.conn
	c.conn = nil
	c.selected = ""
	c.selData = nil
	c.selReadOnly = false
	_ = conn.Logout().Wait()
	return conn.Close()
}

// idWorkaroundConn works around an upstream go-imap/v2 bug in imapclient.readID
// (which calls dec.ExpectNIL() instead of dec.NIL(), aborting the connection on
// any non-NIL server "* ID (...)" response such as Gmail or NetEase 163).
// It is active only during the brief post-login ID handshake and disabled immediately after.
type idWorkaroundConn struct {
	net.Conn
	br   *bufio.Reader
	buf  []byte
	done atomic.Bool
}

func newIDWorkaroundConn(c net.Conn) *idWorkaroundConn {
	return &idWorkaroundConn{Conn: c, br: bufio.NewReader(c)}
}

func (c *idWorkaroundConn) Disable() { c.done.Store(true) }

func (c *idWorkaroundConn) Read(p []byte) (int, error) {
	if len(c.buf) > 0 {
		n := copy(p, c.buf)
		c.buf = c.buf[n:]
		return n, nil
	}
	if c.done.Load() {
		if c.br.Buffered() > 0 {
			return c.br.Read(p)
		}
		return c.Conn.Read(p)
	}
	line, err := c.br.ReadBytes('\n')
	if len(line) > 0 {
		if len(line) >= 6 && strings.EqualFold(string(line[:5]), "* ID ") && line[5] == '(' {
			line = []byte("* ID NIL\r\n")
		}
		n := copy(p, line)
		if n < len(line) {
			c.buf = append(c.buf[:0], line[n:]...)
		}
		return n, nil
	}
	return 0, err
}

func dialRaw(ctx context.Context, cfg config.IMAPConfig, opts *imapclient.Options) (*imapclient.Client, imap.CapSet, error) {
	host, _, err := net.SplitHostPort(cfg.Host)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid IMAP_HOST %q: %w", cfg.Host, err)
	}
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", cfg.Host)
	if err != nil {
		return nil, nil, fmt.Errorf("dial imap %s: %w", cfg.Host, err)
	}

	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if opts == nil {
		opts = &imapclient.Options{}
	}
	optsCopy := *opts
	if optsCopy.TLSConfig == nil {
		optsCopy.TLSConfig = tlsCfg
	}

	var ic *imapclient.Client
	var idWrap *idWorkaroundConn
	switch cfg.TLSMode {
	case "tls":
		tlsConn := tls.Client(rawConn, optsCopy.TLSConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, nil, fmt.Errorf("imap tls handshake %s: %w", cfg.Host, err)
		}
		idWrap = newIDWorkaroundConn(tlsConn)
		ic = imapclient.New(idWrap, &optsCopy)
		if err := ic.WaitGreeting(); err != nil {
			_ = ic.Close()
			return nil, nil, fmt.Errorf("imap greeting %s: %w", cfg.Host, err)
		}
	case "starttls":
		ic, err = imapclient.NewStartTLS(rawConn, &optsCopy)
		if err != nil {
			_ = rawConn.Close()
			return nil, nil, fmt.Errorf("imap starttls %s: %w", cfg.Host, err)
		}
	case "insecure":
		idWrap = newIDWorkaroundConn(rawConn)
		ic = imapclient.New(idWrap, &optsCopy)
		if err := ic.WaitGreeting(); err != nil {
			_ = ic.Close()
			return nil, nil, fmt.Errorf("imap greeting %s: %w", cfg.Host, err)
		}
	default:
		_ = rawConn.Close()
		return nil, nil, fmt.Errorf("unsupported IMAP_TLS mode %q", cfg.TLSMode)
	}

	if err := ic.Login(cfg.User, cfg.Pass).Wait(); err != nil {
		_ = ic.Close()
		return nil, nil, fmt.Errorf("imap login %s: %w", cfg.User, err)
	}

	// Refresh capabilities after LOGIN (many servers advertise extra caps post-auth).
	caps, err := ic.Capability().Wait()
	if err != nil {
		caps = ic.Caps()
	}
	// Send RFC 2971 ID when supported — required by NetEase 163/126/yeah.net before SELECT.
	if caps.Has(imap.CapID) && idWrap != nil {
		_, _ = ic.ID(&imap.IDData{
			Name:    "MailboxBoy",
			Version: "1.0",
			Vendor:  "MailboxBoy",
		}).Wait()
	}
	if idWrap != nil {
		idWrap.Disable()
	}

	return ic, caps, nil
}

func isGmailHost(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "imap.gmail.com" || host == "imap.googlemail.com"
}

func (c *Client) connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connectLocked(ctx)
}

func (c *Client) connectLocked(ctx context.Context) error {
	if c.conn != nil {
		_ = c.closeLocked()
	}
	ic, caps, err := dialRaw(ctx, c.cfg, nil)
	if err != nil {
		return err
	}
	c.conn = ic
	c.caps = caps
	c.isGmail = caps.Has(capGmailExt) || isGmailHost(c.cfg.Host)
	c.selected = ""
	c.selData = nil
	c.selReadOnly = false

	if err := c.refreshMailboxesLocked(); err != nil {
		_ = c.closeLocked()
		return err
	}
	return nil
}

func (c *Client) ensureConnLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.conn != nil {
		select {
		case <-c.conn.Closed():
			c.conn = nil
		default:
			return nil
		}
	}
	return c.connectLocked(ctx)
}

func (c *Client) withConn(ctx context.Context, fn func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureConnLocked(ctx); err != nil {
		return err
	}
	err := fn()
	if err == nil || ctx.Err() != nil || !isTransientConnErr(err) {
		return err
	}
	// Reconnect once on dropped connection / EOF.
	if rerr := c.connectLocked(ctx); rerr != nil {
		return err
	}
	return fn()
}

func isTransientConnErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mailbox.ErrCursorExpired) {
		return false
	}
	var imapErr *imap.Error
	if errors.As(err, &imapErr) {
		// Protocol NO/BAD responses are logical errors, not dropped sockets.
		return false
	}
	return true
}

func (c *Client) refreshMailboxesLocked() error {
	var listOpts *imap.ListOptions
	if (c.caps.Has(imap.CapSpecialUse) && c.caps.Has(imap.CapListExtended)) || c.caps.Has(imap.CapIMAP4rev2) {
		listOpts = &imap.ListOptions{ReturnSpecialUse: true}
	}
	listData, err := c.conn.List("", "*", listOpts).Collect()
	if err != nil && listOpts != nil {
		// Retry plain LIST if server dislikes RETURN (SPECIAL-USE).
		listData, err = c.conn.List("", "*", nil).Collect()
	}
	if err != nil {
		return fmt.Errorf("imap list mailboxes: %w", err)
	}

	mboxes := make(map[string]struct{}, len(listData))
	var delim rune
	var detectedJunk string
	for _, m := range listData {
		mboxes[m.Mailbox] = struct{}{}
		if delim == 0 && m.Delim != 0 {
			delim = m.Delim
		}
		if detectedJunk == "" {
			for _, attr := range m.Attrs {
				if attr == imap.MailboxAttrJunk {
					detectedJunk = m.Mailbox
					break
				}
			}
		}
	}
	if delim == 0 {
		delim = '/'
	}
	c.delimiter = delim
	c.mailboxes = mboxes

	if c.cfg.SpamMailbox != "" {
		c.spamMailbox = c.cfg.SpamMailbox
	} else if detectedJunk != "" {
		c.spamMailbox = detectedJunk
	} else {
		c.spamMailbox = guessSpamMailbox(listData)
	}
	return nil
}

func guessSpamMailbox(list []*imap.ListData) string {
	candidates := []string{
		"[Gmail]/Spam",
		"[Google Mail]/Spam",
		"[Gmail]/垃圾邮件",
		"Spam",
		"Junk",
		"Junk Mail",
		"Junk E-mail",
		"垃圾邮件",
		"Bulk Mail",
	}
	byLower := make(map[string]string, len(list))
	for _, m := range list {
		byLower[strings.ToLower(m.Mailbox)] = m.Mailbox
	}
	for _, cand := range candidates {
		if actual, ok := byLower[strings.ToLower(cand)]; ok {
			return actual
		}
	}
	return ""
}

func (c *Client) effectiveStrategyLocked() string {
	switch c.cfg.LabelMode {
	case "move":
		return "move"
	case "copy":
		if c.isGmail {
			return "gmail-labels"
		}
		return "copy"
	default: // "auto"
		if c.isGmail {
			return "gmail-labels"
		}
		return "copy"
	}
}

func (c *Client) selectLocked(mbox string, readOnly bool) (*imap.SelectData, error) {
	if c.selected == mbox && c.selData != nil && (readOnly || !c.selReadOnly) {
		return c.selData, nil
	}
	return c.forceSelectLocked(mbox, readOnly)
}

func (c *Client) forceSelectLocked(mbox string, readOnly bool) (*imap.SelectData, error) {
	opts := &imap.SelectOptions{ReadOnly: readOnly}
	data, err := c.conn.Select(mbox, opts).Wait()
	if err != nil {
		c.selected = ""
		c.selData = nil
		c.selReadOnly = false
		return nil, fmt.Errorf("imap select %q: %w", mbox, err)
	}
	c.selected = mbox
	c.selData = data
	c.selReadOnly = readOnly
	return data, nil
}

func (c *Client) formatLabelMailboxLocked(label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return ""
	}
	full := label
	if p := strings.TrimSpace(c.cfg.LabelPrefix); p != "" {
		p = strings.TrimRight(p, "/"+string(c.delimiter))
		full = p + "/" + strings.TrimLeft(label, "/")
	}
	if c.delimiter != 0 && c.delimiter != '/' {
		full = strings.ReplaceAll(full, "/", string(c.delimiter))
	}
	return full
}

func (c *Client) Info(ctx context.Context) (mailbox.Info, error) {
	var info mailbox.Info
	err := c.withConn(ctx, func() error {
		var caps []string
		for _, check := range []imap.Cap{
			imap.CapIMAP4rev2,
			imap.CapIMAP4rev1,
			capGmailExt,
			imap.CapMove,
			imap.CapIdle,
			imap.CapUIDPlus,
			imap.CapSpecialUse,
			imap.CapID,
		} {
			if c.caps.Has(check) {
				caps = append(caps, string(check))
			}
		}
		info = mailbox.Info{
			Mode:         config.ModeIMAP,
			Backend:      c.cfg.Host,
			Account:      c.cfg.User,
			Strategy:     c.effectiveStrategyLocked(),
			Capabilities: caps,
			SpamMailbox:  c.spamMailbox,
			Delimiter:    string(c.delimiter),
		}
		return nil
	})
	return info, err
}

func FormatCursor(uidValidity, lastUID uint32) string {
	return fmt.Sprintf("%d:%d", uidValidity, lastUID)
}

func ParseCursor(raw string) (uidValidity, lastUID uint32, err error) {
	raw = strings.TrimSpace(raw)
	a, b, ok := strings.Cut(raw, ":")
	if !ok {
		return 0, 0, fmt.Errorf("invalid imap cursor %q", raw)
	}
	v, err := strconv.ParseUint(a, 10, 32)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid imap cursor uidvalidity %q: %w", raw, err)
	}
	u, err := strconv.ParseUint(b, 10, 32)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid imap cursor uid %q: %w", raw, err)
	}
	return uint32(v), uint32(u), nil
}

func FormatMessageID(uidValidity uint32, uid imap.UID) string {
	return fmt.Sprintf("imap:%d:%d", uidValidity, uint32(uid))
}

func ParseMessageID(raw string) (uidValidity uint32, hasValidity bool, uid imap.UID, err error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "imap:") {
		rest := strings.TrimPrefix(raw, "imap:")
		a, b, ok := strings.Cut(rest, ":")
		if !ok {
			return 0, false, 0, fmt.Errorf("invalid imap message id %q", raw)
		}
		v, err := strconv.ParseUint(a, 10, 32)
		if err != nil {
			return 0, false, 0, fmt.Errorf("invalid imap message id %q: %w", raw, err)
		}
		u, err := strconv.ParseUint(b, 10, 32)
		if err != nil || u == 0 {
			return 0, false, 0, fmt.Errorf("invalid imap message uid in %q", raw)
		}
		return uint32(v), true, imap.UID(u), nil
	}
	u, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || u == 0 {
		return 0, false, 0, fmt.Errorf("invalid imap message id %q (expected imap:<uidvalidity>:<uid> or numeric uid)", raw)
	}
	return 0, false, imap.UID(u), nil
}

func (c *Client) highestUIDLocked(sel *imap.SelectData) (uint32, error) {
	if sel.NumMessages == 0 {
		if sel.UIDNext > 1 {
			return uint32(sel.UIDNext) - 1, nil
		}
		return 0, nil
	}
	var seq imap.SeqSet
	seq.AddNum(sel.NumMessages)
	msgs, err := c.conn.Fetch(seq, &imap.FetchOptions{UID: true}).Collect()
	if err != nil {
		return 0, fmt.Errorf("imap fetch last uid: %w", err)
	}
	var maxUID uint32
	for _, m := range msgs {
		if uint32(m.UID) > maxUID {
			maxUID = uint32(m.UID)
		}
	}
	if maxUID == 0 && sel.UIDNext > 1 {
		maxUID = uint32(sel.UIDNext) - 1
	}
	return maxUID, nil
}

func (c *Client) CurrentCursor(ctx context.Context) (string, error) {
	var cursor string
	err := c.withConn(ctx, func() error {
		sel, err := c.forceSelectLocked(c.cfg.Inbox, true)
		if err != nil {
			return err
		}
		maxUID, err := c.highestUIDLocked(sel)
		if err != nil {
			return err
		}
		cursor = FormatCursor(sel.UIDValidity, maxUID)
		return nil
	})
	return cursor, err
}

func (c *Client) ListRecentIDs(ctx context.Context, max int64) ([]string, string, error) {
	if max <= 0 {
		max = 50
	}
	var (
		ids    []string
		cursor string
	)
	err := c.withConn(ctx, func() error {
		sel, err := c.forceSelectLocked(c.cfg.Inbox, true)
		if err != nil {
			return err
		}
		if sel.NumMessages == 0 {
			maxUID := uint32(0)
			if sel.UIDNext > 1 {
				maxUID = uint32(sel.UIDNext) - 1
			}
			ids = nil
			cursor = FormatCursor(sel.UIDValidity, maxUID)
			return nil
		}
		start := uint32(1)
		if int64(sel.NumMessages) > max {
			start = sel.NumMessages - uint32(max) + 1
		}
		var seq imap.SeqSet
		seq.AddRange(start, sel.NumMessages)
		msgs, err := c.conn.Fetch(seq, &imap.FetchOptions{UID: true}).Collect()
		if err != nil {
			return fmt.Errorf("imap fetch recent uids: %w", err)
		}
		uids := make([]imap.UID, 0, len(msgs))
		var maxUID uint32
		for _, m := range msgs {
			if m.UID == 0 {
				continue
			}
			uids = append(uids, m.UID)
			if uint32(m.UID) > maxUID {
				maxUID = uint32(m.UID)
			}
		}
		// Newest first, matching Gmail API messages.list ordering.
		sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
		ids = make([]string, 0, len(uids))
		for _, u := range uids {
			ids = append(ids, FormatMessageID(sel.UIDValidity, u))
		}
		cursor = FormatCursor(sel.UIDValidity, maxUID)
		return nil
	})
	return ids, cursor, err
}

func (c *Client) ListIDsSince(ctx context.Context, since time.Time, max int64) ([]string, string, error) {
	var (
		ids    []string
		cursor string
	)
	err := c.withConn(ctx, func() error {
		sel, err := c.forceSelectLocked(c.cfg.Inbox, true)
		if err != nil {
			return err
		}
		highest, err := c.highestUIDLocked(sel)
		if err != nil {
			return err
		}
		cursor = FormatCursor(sel.UIDValidity, highest)
		if sel.NumMessages == 0 {
			ids = nil
			return nil
		}
		data, err := c.conn.UIDSearch(&imap.SearchCriteria{Since: since}, nil).Wait()
		if err != nil {
			return fmt.Errorf("imap uid search since %s: %w", since.Format("2006-01-02"), err)
		}
		uids := data.AllUIDs()
		// Newest first.
		sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
		if max > 0 && int64(len(uids)) > max {
			uids = uids[:max]
		}
		ids = make([]string, 0, len(uids))
		for _, u := range uids {
			ids = append(ids, FormatMessageID(sel.UIDValidity, u))
		}
		return nil
	})
	return ids, cursor, err
}

func (c *Client) AddedIDs(ctx context.Context, cursor string) ([]string, string, error) {
	savedValidity, savedUID, err := ParseCursor(cursor)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", mailbox.ErrCursorExpired, err)
	}
	var (
		ids        []string
		nextCursor string
	)
	err = c.withConn(ctx, func() error {
		sel, err := c.forceSelectLocked(c.cfg.Inbox, true)
		if err != nil {
			return err
		}
		if sel.UIDValidity != savedValidity {
			return fmt.Errorf("%w: imap UIDVALIDITY changed (%d -> %d)", mailbox.ErrCursorExpired, savedValidity, sel.UIDValidity)
		}
		if sel.NumMessages == 0 {
			ids = nil
			nextCursor = FormatCursor(sel.UIDValidity, savedUID)
			return nil
		}
		// Fast path: UIDNext is strictly greater than any existing UID in the mailbox.
		if sel.UIDNext > 0 && uint32(sel.UIDNext) <= savedUID+1 {
			ids = nil
			nextCursor = FormatCursor(sel.UIDValidity, savedUID)
			return nil
		}

		var uidRange imap.UIDSet
		uidRange.AddRange(imap.UID(savedUID+1), 0) // 0 renders as "*" in RFC 3501 / go-imap/v2
		data, err := c.conn.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{uidRange}}, nil).Wait()
		if err != nil {
			return fmt.Errorf("imap uid search: %w", err)
		}
		allUIDs := data.AllUIDs()
		// RFC 3501: "<n>:*" includes the highest existing UID even when maxUID < n,
		// so we MUST filter strictly for uid > savedUID.
		var added []imap.UID
		maxUID := savedUID
		for _, u := range allUIDs {
			if uint32(u) <= savedUID {
				continue
			}
			added = append(added, u)
			if uint32(u) > maxUID {
				maxUID = uint32(u)
			}
		}
		sort.Slice(added, func(i, j int) bool { return added[i] < added[j] })
		ids = make([]string, 0, len(added))
		for _, u := range added {
			ids = append(ids, FormatMessageID(sel.UIDValidity, u))
		}
		nextCursor = FormatCursor(sel.UIDValidity, maxUID)
		return nil
	})
	return ids, nextCursor, err
}

func (c *Client) Fetch(ctx context.Context, id string) (mailbox.Message, error) {
	wantValidity, hasValidity, uid, err := ParseMessageID(id)
	if err != nil {
		return mailbox.Message{}, err
	}
	var out mailbox.Message
	err = c.withConn(ctx, func() error {
		sel, err := c.selectLocked(c.cfg.Inbox, true)
		if err != nil {
			return err
		}
		if hasValidity && sel.UIDValidity != wantValidity {
			return fmt.Errorf("%w: message %s UIDVALIDITY mismatch (current %d)", mailbox.ErrCursorExpired, id, sel.UIDValidity)
		}
		bodySec := &imap.FetchItemBodySection{Peek: true}
		uidSet := imap.UIDSetNum(uid)
		msgs, err := c.conn.Fetch(uidSet, &imap.FetchOptions{
			UID:         true,
			Flags:       true,
			Envelope:    true,
			BodySection: []*imap.FetchItemBodySection{bodySec},
		}).Collect()
		if err != nil {
			return fmt.Errorf("imap fetch uid %d: %w", uid, err)
		}
		if len(msgs) == 0 {
			return fmt.Errorf("imap message %s not found in %s", id, c.cfg.Inbox)
		}
		m := msgs[0]
		raw := m.FindBodySection(bodySec)
		if len(raw) == 0 && len(m.BodySection) > 0 {
			raw = m.BodySection[0].Bytes
		}
		if len(raw) == 0 {
			return fmt.Errorf("imap message %s returned empty body", id)
		}
		eml, err := mail.ParseEML(raw)
		if err != nil {
			return err
		}
		var flags []string
		isSpam := false
		for _, f := range m.Flags {
			fs := string(f)
			flags = append(flags, fs)
			if strings.EqualFold(fs, "$Junk") || strings.EqualFold(fs, "\\Junk") {
				isSpam = true
			}
		}
		threadID := ""
		if m.Envelope != nil {
			if len(m.Envelope.InReplyTo) > 0 {
				threadID = m.Envelope.InReplyTo[0]
			} else if m.Envelope.MessageID != "" {
				threadID = m.Envelope.MessageID
			}
		}
		out = mailbox.Message{
			ID:       FormatMessageID(sel.UIDValidity, uid),
			ThreadID: threadID,
			Cursor:   FormatCursor(sel.UIDValidity, uint32(uid)),
			Labels:   flags,
			IsSpam:   isSpam,
			Email:    eml,
		}
		return nil
	})
	return out, err
}

// FetchBatch retrieves multiple INBOX messages in a single IMAP UID FETCH
// round-trip using BODY.PEEK[] (never setting \Seen).
func (c *Client) FetchBatch(ctx context.Context, ids []string) (map[string]mailbox.Message, error) {
	if len(ids) == 0 {
		return map[string]mailbox.Message{}, nil
	}
	type parsedID struct {
		raw         string
		validity    uint32
		hasValidity bool
		uid         imap.UID
	}
	parsed := make([]parsedID, 0, len(ids))
	byUID := make(map[imap.UID]string, len(ids))
	var uidSet imap.UIDSet
	for _, id := range ids {
		v, hasV, u, err := ParseMessageID(id)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, parsedID{raw: id, validity: v, hasValidity: hasV, uid: u})
		byUID[u] = id
		uidSet.AddNum(u)
	}

	var out map[string]mailbox.Message
	err := c.withConn(ctx, func() error {
		out = make(map[string]mailbox.Message, len(ids))
		sel, err := c.selectLocked(c.cfg.Inbox, true)
		if err != nil {
			return err
		}
		for _, p := range parsed {
			if p.hasValidity && sel.UIDValidity != p.validity {
				return fmt.Errorf("%w: message %s UIDVALIDITY mismatch (current %d)", mailbox.ErrCursorExpired, p.raw, sel.UIDValidity)
			}
		}
		bodySec := &imap.FetchItemBodySection{Peek: true}
		msgs, err := c.conn.Fetch(uidSet, &imap.FetchOptions{
			UID:         true,
			Flags:       true,
			Envelope:    true,
			BodySection: []*imap.FetchItemBodySection{bodySec},
		}).Collect()
		if err != nil {
			return fmt.Errorf("imap batch fetch (%d msgs): %w", len(ids), err)
		}
		for _, m := range msgs {
			raw := m.FindBodySection(bodySec)
			if len(raw) == 0 && len(m.BodySection) > 0 {
				raw = m.BodySection[0].Bytes
			}
			if len(raw) == 0 {
				continue
			}
			eml, err := mail.ParseEML(raw)
			if err != nil {
				continue
			}
			var flags []string
			isSpam := false
			for _, f := range m.Flags {
				fs := string(f)
				flags = append(flags, fs)
				if strings.EqualFold(fs, "$Junk") || strings.EqualFold(fs, "\\Junk") {
					isSpam = true
				}
			}
			threadID := ""
			if m.Envelope != nil {
				if len(m.Envelope.InReplyTo) > 0 {
					threadID = m.Envelope.InReplyTo[0]
				} else if m.Envelope.MessageID != "" {
					threadID = m.Envelope.MessageID
				}
			}
			canonicalID := FormatMessageID(sel.UIDValidity, m.UID)
			msg := mailbox.Message{
				ID:       canonicalID,
				ThreadID: threadID,
				Cursor:   FormatCursor(sel.UIDValidity, uint32(m.UID)),
				Labels:   flags,
				IsSpam:   isSpam,
				Email:    eml,
			}
			out[canonicalID] = msg
			if orig, ok := byUID[m.UID]; ok && orig != canonicalID {
				out[orig] = msg
			}
		}
		return nil
	})
	return out, err
}

func (c *Client) EnsureLabels(ctx context.Context, names []string) error {
	return c.withConn(ctx, func() error {
		return c.ensureMailboxesLocked(names)
	})
}

func (c *Client) ensureMailboxesLocked(names []string) error {
	if c.mailboxes == nil {
		if err := c.refreshMailboxesLocked(); err != nil {
			return err
		}
	}
	uniq := make([]string, 0, len(names))
	seen := map[string]struct{}{}
	for _, raw := range names {
		mb := c.formatLabelMailboxLocked(raw)
		if mb == "" {
			continue
		}
		if _, ok := seen[mb]; ok {
			continue
		}
		seen[mb] = struct{}{}
		uniq = append(uniq, mb)
	}
	delimStr := string(c.delimiter)
	sort.Slice(uniq, func(i, j int) bool {
		return strings.Count(uniq[i], delimStr) < strings.Count(uniq[j], delimStr)
	})
	for _, mb := range uniq {
		if c.mailboxExistsLocked(mb) {
			continue
		}
		if err := c.createMailboxWithParentsLocked(mb); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) mailboxExistsLocked(name string) bool {
	if _, ok := c.mailboxes[name]; ok {
		return true
	}
	if strings.EqualFold(name, "INBOX") {
		for k := range c.mailboxes {
			if strings.EqualFold(k, "INBOX") {
				return true
			}
		}
	}
	return false
}

func (c *Client) createMailboxWithParentsLocked(name string) error {
	if err := c.conn.Create(name, nil).Wait(); err == nil {
		c.mailboxes[name] = struct{}{}
		return nil
	} else {
		// Refresh in case mailbox already existed on the server.
		if rerr := c.refreshMailboxesLocked(); rerr == nil && c.mailboxExistsLocked(name) {
			return nil
		}
		// Some strict servers require parent folders to exist first for nested paths.
		delimStr := string(c.delimiter)
		parts := strings.Split(name, delimStr)
		if len(parts) <= 1 {
			return fmt.Errorf("imap create mailbox %q: %w", name, err)
		}
		for i := 1; i < len(parts); i++ {
			parent := strings.Join(parts[:i], delimStr)
			if parent == "" || c.mailboxExistsLocked(parent) {
				continue
			}
			if perr := c.conn.Create(parent, nil).Wait(); perr == nil {
				c.mailboxes[parent] = struct{}{}
			}
		}
		if err2 := c.conn.Create(name, nil).Wait(); err2 != nil {
			if rerr := c.refreshMailboxesLocked(); rerr == nil && c.mailboxExistsLocked(name) {
				return nil
			}
			return fmt.Errorf("imap create mailbox %q: %w", name, err2)
		}
		c.mailboxes[name] = struct{}{}
		return nil
	}
}

func (c *Client) ensureSpamMailboxLocked() (string, error) {
	if c.spamMailbox != "" {
		if !c.mailboxExistsLocked(c.spamMailbox) {
			if err := c.createMailboxWithParentsLocked(c.spamMailbox); err != nil {
				return "", err
			}
		}
		return c.spamMailbox, nil
	}
	// Last resort when server has no \Junk mailbox at all.
	fallback := "Junk"
	if err := c.createMailboxWithParentsLocked(fallback); err != nil {
		return "", fmt.Errorf("no \\Junk mailbox detected and creating %q failed (set IMAP_SPAM_MAILBOX): %w", fallback, err)
	}
	c.spamMailbox = fallback
	return fallback, nil
}

func (c *Client) expungeUIDsLocked(uidSet imap.UIDSet) error {
	if err := c.conn.Store(uidSet, &imap.StoreFlags{
		Op:     imap.StoreFlagsAdd,
		Silent: true,
		Flags:  []imap.Flag{imap.FlagDeleted},
	}, nil).Close(); err != nil {
		return err
	}
	if c.caps.Has(imap.CapUIDPlus) || c.caps.Has(imap.CapIMAP4rev2) {
		return c.conn.UIDExpunge(uidSet).Close()
	}
	return c.conn.Expunge().Close()
}

func (c *Client) fetchMessageIDHeaderLocked(uid imap.UID) (string, error) {
	msgs, err := c.conn.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{Envelope: true}).Collect()
	if err != nil {
		return "", err
	}
	if len(msgs) == 0 || msgs[0].Envelope == nil {
		return "", nil
	}
	return strings.TrimSpace(msgs[0].Envelope.MessageID), nil
}

func (c *Client) folderHasMessageIDLocked(folder, msgID string) (bool, error) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return false, nil
	}
	if _, err := c.selectLocked(folder, true); err != nil {
		return false, err
	}
	uids, err := c.searchMessageIDLocked(msgID)
	if err != nil {
		return false, err
	}
	return len(uids) > 0, nil
}

func (c *Client) searchMessageIDLocked(msgID string) ([]imap.UID, error) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return nil, nil
	}
	data, err := c.conn.UIDSearch(&imap.SearchCriteria{
		Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: msgID}},
	}, nil).Wait()
	if err != nil {
		return nil, err
	}
	return data.AllUIDs(), nil
}

func (c *Client) removeFromFolderByMsgIDLocked(folder, msgID string) (int, error) {
	if !c.mailboxExistsLocked(folder) {
		return 0, nil
	}
	if _, err := c.selectLocked(folder, false); err != nil {
		return 0, err
	}
	uids, err := c.searchMessageIDLocked(msgID)
	if err != nil || len(uids) == 0 {
		return 0, err
	}
	var set imap.UIDSet
	set.AddNum(uids...)
	if err := c.expungeUIDsLocked(set); err != nil {
		return 0, err
	}
	return len(uids), nil
}

func (c *Client) Apply(ctx context.Context, id string, req mailbox.ApplyRequest) error {
	wantValidity, hasValidity, uid, err := ParseMessageID(id)
	if err != nil {
		return err
	}
	var addNames []string
	for _, n := range req.AddLabels {
		if n = strings.TrimSpace(n); n != "" {
			addNames = append(addNames, n)
		}
	}
	var removeNames []string
	for _, n := range req.RemoveLabels {
		if n = strings.TrimSpace(n); n != "" {
			removeNames = append(removeNames, n)
		}
	}
	if len(addNames) == 0 && len(removeNames) == 0 && !req.DumpToSpam && !req.RemoveInbox {
		return nil
	}

	return c.withConn(ctx, func() error {
		if len(addNames) > 0 {
			if err := c.ensureMailboxesLocked(addNames); err != nil {
				return err
			}
		}

		sel, err := c.selectLocked(c.cfg.Inbox, false)
		if err != nil {
			return err
		}
		if hasValidity && sel.UIDValidity != wantValidity {
			return fmt.Errorf("%w: message %s UIDVALIDITY mismatch (current %d)", mailbox.ErrCursorExpired, id, sel.UIDValidity)
		}

		var msgID string
		needMsgID := len(removeNames) > 0 || (!c.isGmail && c.effectiveStrategyLocked() != "move" && len(addNames) > 0)
		if needMsgID {
			msgID, _ = c.fetchMessageIDHeaderLocked(uid)
		}

		uidSet := imap.UIDSetNum(uid)

		// Remove user labels from their corresponding folders first (before INBOX UID moves).
		if len(removeNames) > 0 && msgID != "" {
			for _, label := range removeNames {
				folder := c.formatLabelMailboxLocked(label)
				if folder == "" {
					continue
				}
				if _, err := c.removeFromFolderByMsgIDLocked(folder, msgID); err != nil {
					return fmt.Errorf("imap remove label %q: %w", label, err)
				}
			}
			// Re-select INBOX for subsequent COPY/MOVE operations.
			if _, err := c.selectLocked(c.cfg.Inbox, false); err != nil {
				return err
			}
		}

		if req.DumpToSpam {
			// Apply any security/safety labels (e.g. 安全) BEFORE moving the UID out of INBOX.
			for _, label := range addNames {
				target := c.formatLabelMailboxLocked(label)
				if target == "" {
					continue
				}
				if err := c.copyIdempotentLocked(uid, uidSet, target, msgID); err != nil {
					return fmt.Errorf("imap copy to %q: %w", target, err)
				}
			}
			spamBox, err := c.ensureSpamMailboxLocked()
			if err != nil {
				return err
			}
			if req.RemoveInbox {
				if _, err := c.conn.Move(uidSet, spamBox).Wait(); err != nil {
					return fmt.Errorf("imap move to spam %q: %w", spamBox, err)
				}
			} else {
				if _, err := c.conn.Copy(uidSet, spamBox).Wait(); err != nil {
					return fmt.Errorf("imap copy to spam %q: %w", spamBox, err)
				}
			}
			return nil
		}

		strategy := c.effectiveStrategyLocked()
		if strategy == "move" && len(addNames) > 0 {
			target := c.formatLabelMailboxLocked(addNames[0])
			if target != "" {
				if _, err := c.conn.Move(uidSet, target).Wait(); err != nil {
					return fmt.Errorf("imap move to %q: %w", target, err)
				}
			}
			return nil
		}

		for _, label := range addNames {
			target := c.formatLabelMailboxLocked(label)
			if target == "" {
				continue
			}
			if err := c.copyIdempotentLocked(uid, uidSet, target, msgID); err != nil {
				return fmt.Errorf("imap copy to %q: %w", target, err)
			}
		}
		if req.RemoveInbox {
			if err := c.expungeUIDsLocked(uidSet); err != nil {
				return fmt.Errorf("imap remove from inbox: %w", err)
			}
		}
		return nil
	})
}

// ApplyBatch groups simple label-additions across messages into one IMAP
// UID COPY <uidSet> <label> command per label (dramatically cutting WAN RTTs on
// Gmail IMAP), and falls back to individual Apply for complex items (spam dump,
// removals, move mode, or non-Gmail Message-ID deduplication).
func (c *Client) ApplyBatch(ctx context.Context, items []mailbox.BatchApplyItem) (map[string]error, error) {
	failed := map[string]error{}
	if len(items) == 0 {
		return failed, nil
	}

	var (
		allLabels []string
		fastItems []mailbox.BatchApplyItem
		slowItems []mailbox.BatchApplyItem
	)
	for _, it := range items {
		req := it.Req
		if len(req.AddLabels) == 0 && len(req.RemoveLabels) == 0 && !req.DumpToSpam && !req.RemoveInbox {
			continue
		}
		allLabels = append(allLabels, req.AddLabels...)
		// Fast grouped UID COPY path applies cleanly on Gmail (COPY is idempotent multi-label).
		if c.isGmail && !req.DumpToSpam && !req.RemoveInbox && len(req.RemoveLabels) == 0 && c.cfg.LabelMode != "move" {
			fastItems = append(fastItems, it)
		} else {
			slowItems = append(slowItems, it)
		}
	}

	if len(fastItems) > 0 {
		err := c.withConn(ctx, func() error {
			for _, it := range fastItems {
				delete(failed, it.ID)
			}
			if len(allLabels) > 0 {
				if err := c.ensureMailboxesLocked(allLabels); err != nil {
					return err
				}
			}
			sel, err := c.selectLocked(c.cfg.Inbox, false)
			if err != nil {
				return err
			}
			byTarget := map[string]*imap.UIDSet{}
			targetOrder := []string{}
			byTargetIDs := map[string][]string{}
			for _, it := range fastItems {
				v, hasV, uid, err := ParseMessageID(it.ID)
				if err != nil {
					failed[it.ID] = err
					continue
				}
				if hasV && sel.UIDValidity != v {
					failed[it.ID] = fmt.Errorf("%w: message %s UIDVALIDITY mismatch", mailbox.ErrCursorExpired, it.ID)
					continue
				}
				for _, lbl := range it.Req.AddLabels {
					target := c.formatLabelMailboxLocked(lbl)
					if target == "" {
						continue
					}
					set, ok := byTarget[target]
					if !ok {
						set = &imap.UIDSet{}
						byTarget[target] = set
						targetOrder = append(targetOrder, target)
					}
					set.AddNum(uid)
					byTargetIDs[target] = append(byTargetIDs[target], it.ID)
				}
			}
			for _, target := range targetOrder {
				set := byTarget[target]
				if _, err := c.conn.Copy(*set, target).Wait(); err != nil {
					if isTransientConnErr(err) {
						return fmt.Errorf("imap batch copy to %q: %w", target, err)
					}
					for _, id := range byTargetIDs[target] {
						failed[id] = fmt.Errorf("imap batch copy to %q: %w", target, err)
					}
				}
			}
			return nil
		})
		if err != nil {
			return failed, err
		}
	}

	for _, it := range slowItems {
		if err := c.Apply(ctx, it.ID, it.Req); err != nil {
			failed[it.ID] = err
		}
	}
	return failed, nil
}

func (c *Client) copyIdempotentLocked(_ imap.UID, uidSet imap.UIDSet, target, msgID string) error {
	// Gmail maps COPY to an existing label cleanly without duplicating; on standard
	// folder-based IMAP servers, check Message-ID first to avoid duplicate copies on re-sync.
	if !c.isGmail && msgID != "" {
		exists, err := c.folderHasMessageIDLocked(target, msgID)
		if err == nil && exists {
			_, _ = c.selectLocked(c.cfg.Inbox, false)
			return nil
		}
		if _, err := c.selectLocked(c.cfg.Inbox, false); err != nil {
			return err
		}
	}
	_, err := c.conn.Copy(uidSet, target).Wait()
	return err
}

func (c *Client) StripLabelWhere(ctx context.Context, removeName, amongName string) (int, error) {
	removeName = strings.TrimSpace(removeName)
	amongName = strings.TrimSpace(amongName)
	if removeName == "" {
		return 0, fmt.Errorf("label name is required")
	}
	if amongName == "" {
		amongName = removeName
	}

	var removed int
	err := c.withConn(ctx, func() error {
		if err := c.refreshMailboxesLocked(); err != nil {
			return err
		}
		removeBox := c.formatLabelMailboxLocked(removeName)
		amongBox := c.formatLabelMailboxLocked(amongName)
		if !c.mailboxExistsLocked(removeBox) || !c.mailboxExistsLocked(amongBox) {
			removed = 0
			return nil
		}

		// Simple case: strip every message from removeBox.
		if removeBox == amongBox {
			sel, err := c.selectLocked(removeBox, false)
			if err != nil {
				return err
			}
			if sel.NumMessages == 0 {
				removed = 0
				return nil
			}
			data, err := c.conn.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
			if err != nil {
				return err
			}
			uids := data.AllUIDs()
			if len(uids) == 0 {
				removed = 0
				return nil
			}
			var set imap.UIDSet
			set.AddNum(uids...)
			if err := c.expungeUIDsLocked(set); err != nil {
				return err
			}
			removed = len(uids)
			return nil
		}

		// Filtered case: remove from removeBox only messages whose Message-ID is also in amongBox.
		selAmong, err := c.selectLocked(amongBox, true)
		if err != nil {
			return err
		}
		if selAmong.NumMessages == 0 {
			removed = 0
			return nil
		}
		var allAmong imap.SeqSet
		allAmong.AddRange(1, selAmong.NumMessages)
		amongMsgs, err := c.conn.Fetch(allAmong, &imap.FetchOptions{Envelope: true}).Collect()
		if err != nil {
			return err
		}
		targetMsgIDs := map[string]struct{}{}
		for _, m := range amongMsgs {
			if m.Envelope != nil {
				if mid := strings.TrimSpace(m.Envelope.MessageID); mid != "" {
					targetMsgIDs[mid] = struct{}{}
				}
			}
		}
		if len(targetMsgIDs) == 0 {
			removed = 0
			return nil
		}

		selRemove, err := c.selectLocked(removeBox, false)
		if err != nil {
			return err
		}
		if selRemove.NumMessages == 0 {
			removed = 0
			return nil
		}
		var allRemove imap.SeqSet
		allRemove.AddRange(1, selRemove.NumMessages)
		removeMsgs, err := c.conn.Fetch(allRemove, &imap.FetchOptions{UID: true, Envelope: true}).Collect()
		if err != nil {
			return err
		}
		var toDelete []imap.UID
		for _, m := range removeMsgs {
			if m.Envelope == nil || m.UID == 0 {
				continue
			}
			if _, ok := targetMsgIDs[strings.TrimSpace(m.Envelope.MessageID)]; ok {
				toDelete = append(toDelete, m.UID)
			}
		}
		if len(toDelete) == 0 {
			removed = 0
			return nil
		}
		var set imap.UIDSet
		set.AddNum(toDelete...)
		if err := c.expungeUIDsLocked(set); err != nil {
			return err
		}
		removed = len(toDelete)
		return nil
	})
	return removed, err
}
