package imapx

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/emersion/go-imap/v2"

	"mailbox-labeler/internal/mailbox"
)

var (
	mutf7Base64 = base64.NewEncoding("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+,").WithPadding(base64.NoPadding)

	reExistsLine      = regexp.MustCompile(`(?i)^\*\s+(\d+)\s+EXISTS\b`)
	reUIDValidityLine = regexp.MustCompile(`(?i)^\*\s+OK\s+\[UIDVALIDITY\s+(\d+)\]`)
	reFetchPrefix     = regexp.MustCompile(`(?i)^\*\s+\d+\s+FETCH\s+\((.*)\)\s*$`)
	reFlagsGroup      = regexp.MustCompile(`(?i)\bFLAGS\s*\(([^)]*)\)`)
	reUIDToken        = regexp.MustCompile(`(?i)\bUID\s+(\d+)\b`)
	reGMMsgIDTok      = regexp.MustCompile(`(?i)\bX-GM-MSGID\s+(\d+)\b`)
)

func isGmailSystemMailbox(box, inbox string) bool {
	low := strings.ToLower(strings.TrimSpace(box))
	return strings.EqualFold(box, inbox) ||
		strings.HasPrefix(low, "[gmail]/") ||
		strings.HasPrefix(low, "[google mail]/") ||
		low == "[gmail]" ||
		low == "[google mail]"
}

// encodeMUTF7 encodes an IMAP mailbox name using RFC 3501 §5.1.3 Modified UTF-7.
func encodeMUTF7(s string) string {
	var b strings.Builder
	var nonASCII []rune
	flush := func() {
		if len(nonASCII) == 0 {
			return
		}
		u16 := utf16.Encode(nonASCII)
		raw := make([]byte, len(u16)*2)
		for i, v := range u16 {
			raw[2*i] = byte(v >> 8)
			raw[2*i+1] = byte(v)
		}
		b.WriteByte('&')
		b.WriteString(mutf7Base64.EncodeToString(raw))
		b.WriteByte('-')
		nonASCII = nonASCII[:0]
	}
	for _, r := range s {
		if r >= 0x20 && r <= 0x7e {
			flush()
			if r == '&' {
				b.WriteString("&-")
			} else {
				b.WriteRune(r)
			}
			continue
		}
		nonASCII = append(nonASCII, r)
	}
	flush()
	return b.String()
}

func isSimpleQuotedIMAP(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

func quoteIMAPString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' || s[i] == '"' {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	b.WriteByte('"')
	return b.String()
}

type rawIMAPSession struct {
	conn net.Conn
	br   *bufio.Reader
	bw   *bufio.Writer
	seq  int
}

func (s *rawIMAPSession) readLine() (string, error) {
	line, err := s.br.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (s *rawIMAPSession) writeArg(arg string) error {
	if isSimpleQuotedIMAP(arg) {
		_, err := s.bw.WriteString(quoteIMAPString(arg))
		return err
	}
	// RFC 3501 synchronizing literal for strings containing CR/LF/NUL/non-ASCII.
	if _, err := fmt.Fprintf(s.bw, "{%d}\r\n", len(arg)); err != nil {
		return err
	}
	if err := s.bw.Flush(); err != nil {
		return err
	}
	line, err := s.readLine()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "+") {
		return fmt.Errorf("imap literal rejected: %s", line)
	}
	_, err = s.bw.WriteString(arg)
	return err
}

func (s *rawIMAPSession) cmd(name string, args ...string) ([]string, error) {
	s.seq++
	tag := fmt.Sprintf("G%03d", s.seq)
	if _, err := fmt.Fprintf(s.bw, "%s %s", tag, name); err != nil {
		return nil, err
	}
	for _, a := range args {
		if err := s.bw.WriteByte(' '); err != nil {
			return nil, err
		}
		if err := s.writeArg(a); err != nil {
			return nil, err
		}
	}
	if _, err := s.bw.WriteString("\r\n"); err != nil {
		return nil, err
	}
	if err := s.bw.Flush(); err != nil {
		return nil, err
	}
	return s.readTagged(tag)
}

func (s *rawIMAPSession) rawCmd(command string) ([]string, error) {
	s.seq++
	tag := fmt.Sprintf("G%03d", s.seq)
	if _, err := fmt.Fprintf(s.bw, "%s %s\r\n", tag, command); err != nil {
		return nil, err
	}
	if err := s.bw.Flush(); err != nil {
		return nil, err
	}
	return s.readTagged(tag)
}

func (s *rawIMAPSession) readTagged(tag string) ([]string, error) {
	prefix := tag + " "
	var untagged []string
	for {
		line, err := s.readLine()
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(line, prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(line, prefix))
			if len(rest) >= 2 && strings.EqualFold(rest[:2], "OK") {
				return untagged, nil
			}
			return untagged, fmt.Errorf("imap %s failed: %s", tag, rest)
		}
		untagged = append(untagged, line)
	}
}

func parseGmailFetchLine(line string) (uid imap.UID, gmID uint64, deleted bool, isFetch bool, err error) {
	m := reFetchPrefix.FindStringSubmatch(line)
	if len(m) < 2 {
		return 0, 0, false, false, nil
	}
	body := m[1]
	if fm := reFlagsGroup.FindStringSubmatch(body); len(fm) >= 2 {
		for _, flag := range strings.Fields(fm[1]) {
			if strings.EqualFold(flag, "\\Deleted") {
				deleted = true
				break
			}
		}
		body = reFlagsGroup.ReplaceAllString(body, "")
	}
	um := reUIDToken.FindStringSubmatch(body)
	gm := reGMMsgIDTok.FindStringSubmatch(body)
	if len(um) < 2 || len(gm) < 2 {
		return 0, 0, deleted, true, fmt.Errorf("imap X-GM-MSGID fetch response missing UID or X-GM-MSGID: %q", line)
	}
	uVal, err := strconv.ParseUint(um[1], 10, 32)
	if err != nil || uVal == 0 {
		return 0, 0, deleted, true, fmt.Errorf("invalid UID in X-GM-MSGID fetch response %q", line)
	}
	gVal, err := strconv.ParseUint(gm[1], 10, 64)
	if err != nil || gVal == 0 {
		return 0, 0, deleted, true, fmt.Errorf("invalid X-GM-MSGID in fetch response %q", line)
	}
	return imap.UID(uVal), gVal, deleted, true, nil
}

type gmailFolderIDs struct {
	uidValidity uint32
	msgIDs      map[imap.UID]uint64
}

func (s *rawIMAPSession) openGmailFolder(folder string, readOnly bool) (exists int, uidValidity uint32, err error) {
	verb := "SELECT"
	if readOnly {
		verb = "EXAMINE"
	}
	lines, err := s.cmd(verb, encodeMUTF7(folder))
	if err != nil {
		return 0, 0, fmt.Errorf("imap %s %q: %w", strings.ToLower(verb), folder, err)
	}
	exists = -1
	for _, l := range lines {
		if m := reExistsLine.FindStringSubmatch(l); len(m) >= 2 {
			if n, perr := strconv.Atoi(m[1]); perr == nil {
				exists = n
			}
		}
		if m := reUIDValidityLine.FindStringSubmatch(l); len(m) >= 2 {
			if v, perr := strconv.ParseUint(m[1], 10, 32); perr == nil {
				uidValidity = uint32(v)
			}
		}
	}
	return exists, uidValidity, nil
}

func (s *rawIMAPSession) fetchGmailFolderIDs(folder string, readOnly bool) (gmailFolderIDs, error) {
	exists, uidValidity, err := s.openGmailFolder(folder, readOnly)
	if err != nil {
		return gmailFolderIDs{}, err
	}
	if exists == 0 {
		return gmailFolderIDs{uidValidity: uidValidity, msgIDs: map[imap.UID]uint64{}}, nil
	}

	fetchLines, err := s.rawCmd("UID FETCH 1:* (UID FLAGS X-GM-MSGID)")
	if err != nil {
		return gmailFolderIDs{}, fmt.Errorf("imap fetch X-GM-MSGID in %q: %w", folder, err)
	}

	out := make(map[imap.UID]uint64, len(fetchLines))
	for _, l := range fetchLines {
		uid, gmID, deleted, isFetch, err := parseGmailFetchLine(l)
		if err != nil {
			return gmailFolderIDs{}, err
		}
		if !isFetch || deleted {
			continue
		}
		out[uid] = gmID
	}
	return gmailFolderIDs{uidValidity: uidValidity, msgIDs: out}, nil
}

func (c *Client) withGmailExtSessionLocked(ctx context.Context, fn func(sess *rawIMAPSession) error) error {
	host, _, err := net.SplitHostPort(c.cfg.Host)
	if err != nil {
		return fmt.Errorf("invalid IMAP_HOST %q: %w", c.cfg.Host, err)
	}
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", c.cfg.Host)
	if err != nil {
		return fmt.Errorf("dial imap %s: %w", c.cfg.Host, err)
	}

	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	var conn net.Conn = rawConn
	switch c.cfg.TLSMode {
	case "tls":
		tlsConn := tls.Client(rawConn, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return fmt.Errorf("imap tls handshake %s: %w", c.cfg.Host, err)
		}
		conn = tlsConn
	case "starttls", "insecure":
	default:
		_ = rawConn.Close()
		return fmt.Errorf("unsupported IMAP_TLS mode %q", c.cfg.TLSMode)
	}
	defer func() { _ = conn.Close() }()

	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = rawConn.SetDeadline(time.Now())
	})
	defer stopCancel()

	sess := &rawIMAPSession{
		conn: conn,
		br:   bufio.NewReader(conn),
		bw:   bufio.NewWriter(conn),
	}

	greeting, err := sess.readLine()
	if err != nil {
		return fmt.Errorf("imap greeting: %w", err)
	}
	if !strings.HasPrefix(greeting, "* OK") && !strings.HasPrefix(greeting, "* PREAUTH") {
		return fmt.Errorf("unexpected imap greeting: %s", greeting)
	}

	if c.cfg.TLSMode == "starttls" {
		if _, err := sess.rawCmd("STARTTLS"); err != nil {
			return err
		}
		tlsConn := tls.Client(rawConn, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("imap starttls handshake %s: %w", c.cfg.Host, err)
		}
		conn = tlsConn
		sess.conn = tlsConn
		sess.br = bufio.NewReader(tlsConn)
		sess.bw = bufio.NewWriter(tlsConn)
	}

	if _, err := sess.cmd("LOGIN", c.cfg.User, c.cfg.Pass); err != nil {
		return fmt.Errorf("imap login %s: %w", c.cfg.User, err)
	}
	defer func() { _, _ = sess.rawCmd("LOGOUT") }()

	return fn(sess)
}

// stripGmailLabelLocked removes removeBox from matching Gmail messages using
// Gmail's native `UID STORE <uids> -X-GM-LABELS.SILENT (<label>)` extension so
// messages are NEVER marked \Deleted or expunged (preventing permanent deletion
// even if All Mail is hidden and auto-expunge is enabled in Gmail settings).
func (c *Client) stripGmailLabelLocked(ctx context.Context, removeBox, amongBox string) (uidValidity uint32, removedUIDs []uint32, err error) {
	if isGmailSystemMailbox(removeBox, c.cfg.Inbox) {
		return 0, nil, fmt.Errorf("cannot strip Gmail system mailbox %q as a label", removeBox)
	}
	filterAmong := amongBox != "" && amongBox != removeBox
	err = c.withGmailExtSessionLocked(ctx, func(sess *rawIMAPSession) error {
		var amongSet map[uint64]bool
		if filterAmong {
			among, err := sess.fetchGmailFolderIDs(amongBox, true)
			if err != nil {
				return err
			}
			if len(among.msgIDs) == 0 {
				return nil
			}
			amongSet = make(map[uint64]bool, len(among.msgIDs))
			for _, gmID := range among.msgIDs {
				amongSet[gmID] = true
			}
		}

		// Select removeBox read-write on the same session so UIDVALIDITY and UIDs
		// are validated atomically with the label removal write.
		remove, err := sess.fetchGmailFolderIDs(removeBox, false)
		if err != nil {
			return err
		}
		if len(remove.msgIDs) == 0 {
			return nil
		}
		if remove.uidValidity == 0 {
			return fmt.Errorf("%w: %s did not report UIDVALIDITY", mailbox.ErrCursorExpired, removeBox)
		}
		uidValidity = remove.uidValidity

		var targetUIDs []imap.UID
		for uid, gmID := range remove.msgIDs {
			if !filterAmong || amongSet[gmID] {
				targetUIDs = append(targetUIDs, uid)
			}
		}
		if len(targetUIDs) == 0 {
			return nil
		}
		sort.Slice(targetUIDs, func(i, j int) bool { return targetUIDs[i] < targetUIDs[j] })
		uidSet := imap.UIDSetNum(targetUIDs...)
		labelAtom := quoteIMAPString(encodeMUTF7(removeBox))
		if _, err := sess.rawCmd(fmt.Sprintf("UID STORE %s -X-GM-LABELS.SILENT (%s)", uidSet.String(), labelAtom)); err != nil {
			return fmt.Errorf("imap gmail remove label %q: %w", removeBox, err)
		}
		removedUIDs = make([]uint32, 0, len(targetUIDs))
		for _, u := range targetUIDs {
			removedUIDs = append(removedUIDs, uint32(u))
		}
		return nil
	})
	return uidValidity, removedUIDs, err
}

// removeGmailLabelsFromInboxLocked removes user labels directly from a specific
// INBOX UID via Gmail's `-X-GM-LABELS.SILENT` extension (never setting \Deleted
// or expunging messages).
func (c *Client) removeGmailLabelsFromInboxLocked(ctx context.Context, wantValidity uint32, uid imap.UID, folders []string) error {
	labelAtoms := make([]string, 0, len(folders))
	for _, folder := range folders {
		if isGmailSystemMailbox(folder, c.cfg.Inbox) {
			return fmt.Errorf("cannot remove Gmail system mailbox %q as a label", folder)
		}
		labelAtoms = append(labelAtoms, quoteIMAPString(encodeMUTF7(folder)))
	}
	if len(labelAtoms) == 0 {
		return nil
	}
	return c.withGmailExtSessionLocked(ctx, func(sess *rawIMAPSession) error {
		_, validity, err := sess.openGmailFolder(c.cfg.Inbox, false)
		if err != nil {
			return err
		}
		if validity == 0 || validity != wantValidity {
			return fmt.Errorf("%w: %s UIDVALIDITY mismatch (%d -> %d)", mailbox.ErrCursorExpired, c.cfg.Inbox, wantValidity, validity)
		}
		cmd := fmt.Sprintf("UID STORE %d -X-GM-LABELS.SILENT (%s)", uint32(uid), strings.Join(labelAtoms, " "))
		if _, err := sess.rawCmd(cmd); err != nil {
			return fmt.Errorf("imap gmail remove labels: %w", err)
		}
		return nil
	})
}
