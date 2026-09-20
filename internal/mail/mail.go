package mail

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"strings"
	"unicode/utf8"

	"mailboxboy/internal/typesafe"
)

type Email struct {
	FromName        string
	FromAddress     string
	To              []string
	Subject         string
	Date            string
	BodyText        string
	ListUnsubscribe bool
	HasAttachments  bool
	Snippet         string
}

func ParseEML(raw []byte) (Email, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Email{}, fmt.Errorf("parse eml: %w", err)
	}
	return fromHeaderAndBody(msg.Header, msg.Body)
}

func fromHeaderAndBody(header mail.Header, body io.Reader) (Email, error) {
	fromName, fromAddr := parseAddress(header.Get("From"))
	to := parseAddressList(header.Get("To"))
	subject := decodeHeader(header.Get("Subject"))
	date := header.Get("Date")
	listUnsub := strings.TrimSpace(header.Get("List-Unsubscribe")) != ""

	contentType := header.Get("Content-Type")
	encoding := header.Get("Content-Transfer-Encoding")
	text, hasAttach, err := extractText(contentType, encoding, body)
	if err != nil {
		return Email{}, err
	}
	text = StripQuotes(text)
	text = Truncate(text, typesafe.BodyTextMaxLength)
	snippet := Truncate(oneLine(text), typesafe.SnippetMaxLength)

	return Email{
		FromName:        fromName,
		FromAddress:     strings.ToLower(fromAddr),
		To:              to,
		Subject:         subject,
		Date:            date,
		BodyText:        text,
		ListUnsubscribe: listUnsub,
		HasAttachments:  hasAttach,
		Snippet:         snippet,
	}, nil
}

func (e Email) ToStateEmail() typesafe.EmailState {
	to := e.To
	if to == nil {
		to = []string{}
	}
	return typesafe.EmailState{
		FromName:        e.FromName,
		FromAddress:     e.FromAddress,
		To:              to,
		Subject:         e.Subject,
		Date:            e.Date,
		BodyText:        e.BodyText,
		ListUnsubscribe: e.ListUnsubscribe,
		HasAttachments:  e.HasAttachments,
		Snippet:         e.Snippet,
	}
}

func extractText(contentType, encoding string, body io.Reader) (string, bool, error) {
	media, params, err := mime.ParseMediaType(strings.TrimSpace(contentType))
	if err != nil {
		raw, _ := io.ReadAll(body)
		return decodeBody(string(raw), encoding), false, nil
	}
	if strings.HasPrefix(media, "multipart/") {
		return readMultipart(body, params["boundary"])
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return "", false, err
	}
	text := decodeBody(string(raw), encoding)
	if media == "text/html" {
		text = HTMLToText(text)
	}
	if charset := params["charset"]; charset != "" {
		text = decodeCharset(text, charset)
	}
	return strings.TrimSpace(text), false, nil
}

func readMultipart(r io.Reader, boundary string) (string, bool, error) {
	mr := multipart.NewReader(r, boundary)
	var plain, html string
	hasAttach := false
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", hasAttach, err
		}
		ctype := part.Header.Get("Content-Type")
		disp := part.Header.Get("Content-Disposition")
		media, params, _ := mime.ParseMediaType(ctype)
		if strings.HasPrefix(strings.ToLower(disp), "attachment") || (!strings.HasPrefix(media, "text/") && !strings.HasPrefix(media, "multipart/")) {
			hasAttach = true
			_, _ = io.Copy(io.Discard, part)
			continue
		}
		if strings.HasPrefix(media, "multipart/") {
			inner, innerAttach, err := readMultipart(part, params["boundary"])
			if err != nil {
				return "", hasAttach, err
			}
			hasAttach = hasAttach || innerAttach
			if plain == "" {
				plain = inner
			}
			continue
		}
		raw, err := io.ReadAll(part)
		if err != nil {
			return "", hasAttach, err
		}
		text := decodeBody(string(raw), part.Header.Get("Content-Transfer-Encoding"))
		if charset := params["charset"]; charset != "" {
			text = decodeCharset(text, charset)
		}
		switch media {
		case "text/plain":
			if plain == "" {
				plain = text
			}
		case "text/html":
			if html == "" {
				html = HTMLToText(text)
			}
		default:
			hasAttach = true
		}
	}
	if plain != "" {
		return strings.TrimSpace(plain), hasAttach, nil
	}
	return strings.TrimSpace(html), hasAttach, nil
}

func decodeBody(s, encoding string) string {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		b, err := base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == ' ' {
				return -1
			}
			return r
		}, s))
		if err == nil {
			return string(b)
		}
	case "quoted-printable":
		b, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(s)))
		if err == nil {
			return string(b)
		}
	}
	return s
}

func decodeCharset(s, charset string) string {
	// MIME bodies are typically already UTF-8 after quoted-printable/base64.
	if !utf8.ValidString(s) {
		return strings.ToValidUTF8(s, "")
	}
	_ = charset
	return s
}

func parseAddress(v string) (name, addr string) {
	v = decodeHeader(v)
	if v == "" {
		return "", ""
	}
	a, err := mail.ParseAddress(v)
	if err != nil {
		return "", strings.ToLower(strings.TrimSpace(v))
	}
	return a.Name, strings.ToLower(a.Address)
}

func parseAddressList(v string) []string {
	v = decodeHeader(v)
	if strings.TrimSpace(v) == "" {
		return []string{}
	}
	list, err := mail.ParseAddressList(v)
	if err != nil {
		return []string{strings.TrimSpace(v)}
	}
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, strings.ToLower(a.Address))
	}
	return out
}

func decodeHeader(v string) string {
	dec := new(mime.WordDecoder)
	out, err := dec.DecodeHeader(v)
	if err != nil {
		return v
	}
	return out
}

var (
	quoteOnWrote = regexp.MustCompile(`(?m)^On .+ wrote:$`)
	quoteCN      = regexp.MustCompile(`(?m)^在.+写道[：:]$`)
	quoteLine    = regexp.MustCompile(`(?m)^>.*$`)
)

func StripQuotes(s string) string {
	s = quoteLine.ReplaceAllString(s, "")
	if loc := quoteOnWrote.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	if loc := quoteCN.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	return strings.TrimSpace(s)
}

func HTMLToText(s string) string {
	s = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`).ReplaceAllString(s, " ")
	s = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`).ReplaceAllString(s, " ")
	s = regexp.MustCompile(`(?i)<br\s*/?>`).ReplaceAllString(s, "\n")
	s = regexp.MustCompile(`(?i)</p>`).ReplaceAllString(s, "\n")
	s = regexp.MustCompile(`(?is)<[^>]+>`).ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = regexp.MustCompile(`[ \t]+`).ReplaceAllString(s, " ")
	s = regexp.MustCompile(`\n{3,}`).ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func Truncate(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	ellipsis := "…"
	cut := max - len(ellipsis)
	if cut < 1 {
		return s[:max]
	}
	n := 0
	for i := range s {
		if i > cut {
			return s[:n] + ellipsis
		}
		n = i
	}
	if n > 0 {
		return s[:n] + ellipsis
	}
	return s[:max]
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = regexp.MustCompile(`\s+`).ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func DomainOf(addr string) string {
	_, host, ok := strings.Cut(strings.ToLower(addr), "@")
	if !ok {
		return ""
	}
	return host
}
