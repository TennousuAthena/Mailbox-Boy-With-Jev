package mail

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"

	"mailbox-labeler/internal/config"
	"mailbox-labeler/internal/typesafe"
)

type Email struct {
	FromName        string
	FromAddress     string
	To              []string
	Subject         string
	Date            string
	BodyText        string
	BodyMode        string
	ListUnsubscribe bool
	HasAttachments  bool
	Snippet         string
	Auth            *typesafe.EmailAuthState
}

// ParseOptions controls how MIME bodies and authentication metadata are extracted.
type ParseOptions struct {
	BodyMode    string // "rendered" (default), "text", "raw_html"
	MaxChars    int    // 0 = config.BodyMaxChars()
	IncludeAuth bool
}

func DefaultParseOptions() ParseOptions {
	return ParseOptions{
		BodyMode:    config.BodyMode(),
		MaxChars:    config.BodyMaxChars(),
		IncludeAuth: config.IncludeAuth(),
	}
}

func ParseEML(raw []byte) (Email, error) {
	return ParseEMLWithOptions(raw, DefaultParseOptions())
}

func ParseEMLWithOptions(raw []byte, opts ParseOptions) (Email, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Email{}, fmt.Errorf("parse eml: %w", err)
	}
	return fromHeaderAndBody(msg.Header, msg.Body, opts)
}

type extractedBody struct {
	plain     string
	rawHTML   string
	hasAttach bool
}

func fromHeaderAndBody(header mail.Header, body io.Reader, opts ParseOptions) (Email, error) {
	if opts.BodyMode == "" {
		opts.BodyMode = config.BodyModeRendered
	}
	if opts.MaxChars <= 0 {
		opts.MaxChars = config.BodyMaxChars()
	}
	if opts.MaxChars > typesafe.BodyTextMaxLength {
		opts.MaxChars = typesafe.BodyTextMaxLength
	}

	fromName, fromAddr := parseAddress(header.Get("From"))
	to := parseAddressList(header.Get("To"))
	subject := decodeHeader(header.Get("Subject"))
	date := header.Get("Date")
	listUnsub := strings.TrimSpace(header.Get("List-Unsubscribe")) != ""

	contentType := header.Get("Content-Type")
	transferEncoding := header.Get("Content-Transfer-Encoding")
	parts, err := extractParts(contentType, transferEncoding, body)
	if err != nil {
		return Email{}, err
	}

	var (
		text        string
		linkDomains []string
		rendered    string
	)
	if parts.rawHTML != "" {
		rendered, linkDomains = RenderHTMLToText(parts.rawHTML)
	}
	if len(linkDomains) == 0 && parts.plain != "" {
		linkDomains = extractPlainURLDomains(parts.plain)
	}

	switch opts.BodyMode {
	case config.BodyModeRawHTML:
		if strings.TrimSpace(parts.rawHTML) != "" {
			text = strings.TrimSpace(parts.rawHTML)
		} else {
			text = strings.TrimSpace(parts.plain)
		}
	case config.BodyModeText:
		if strings.TrimSpace(parts.plain) != "" {
			text = strings.TrimSpace(parts.plain)
		} else if rendered != "" {
			text = rendered
		} else if parts.rawHTML != "" {
			text = HTMLToText(parts.rawHTML)
		}
	default: // BodyModeRendered
		// Prefer DOM-rendered HTML when present and substantive (avoids short
		// 200-char plain-text stubs like marketing/verification emails where all
		// real brand context lives in HTML); fall back to text/plain when plain
		// is richer or HTML is absent.
		plainTrim := strings.TrimSpace(parts.plain)
		if rendered != "" && (plainTrim == "" || len(rendered) >= len(plainTrim)/2 || len(plainTrim) < 400) {
			text = rendered
		} else {
			text = plainTrim
		}
	}

	if opts.BodyMode != config.BodyModeRawHTML {
		text = StripQuotes(text)
	}
	text = Truncate(text, opts.MaxChars)
	snippetSource := text
	if opts.BodyMode == config.BodyModeRawHTML && rendered != "" {
		snippetSource = rendered
	}
	snippet := Truncate(oneLine(snippetSource), typesafe.SnippetMaxLength)

	var auth *typesafe.EmailAuthState
	if opts.IncludeAuth {
		auth = extractAuthSignals(header, fromAddr, linkDomains)
	}

	return Email{
		FromName:        fromName,
		FromAddress:     strings.ToLower(fromAddr),
		To:              to,
		Subject:         subject,
		Date:            date,
		BodyText:        text,
		BodyMode:        opts.BodyMode,
		ListUnsubscribe: listUnsub,
		HasAttachments:  parts.hasAttach,
		Snippet:         snippet,
		Auth:            auth,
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
		BodyMode:        e.BodyMode,
		Auth:            e.Auth,
	}
}

func extractParts(contentType, transferEncoding string, body io.Reader) (extractedBody, error) {
	media, params, err := mime.ParseMediaType(strings.TrimSpace(contentType))
	if err != nil {
		raw, _ := io.ReadAll(body)
		return extractedBody{plain: strings.TrimSpace(decodeCharset(decodeBody(raw, transferEncoding), ""))}, nil
	}
	if strings.HasPrefix(media, "multipart/") {
		return readMultipartParts(body, params["boundary"])
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return extractedBody{}, err
	}
	text := decodeCharset(decodeBody(raw, transferEncoding), params["charset"])
	if media == "text/html" {
		return extractedBody{rawHTML: strings.TrimSpace(text)}, nil
	}
	return extractedBody{plain: strings.TrimSpace(text)}, nil
}

func readMultipartParts(r io.Reader, boundary string) (extractedBody, error) {
	mr := multipart.NewReader(r, boundary)
	var out extractedBody
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if out.plain != "" || out.rawHTML != "" {
				break
			}
			return out, err
		}
		ctype := part.Header.Get("Content-Type")
		disp := part.Header.Get("Content-Disposition")
		media, params, _ := mime.ParseMediaType(ctype)
		if media == "" {
			media = "text/plain"
		}
		if strings.HasPrefix(strings.ToLower(disp), "attachment") || (!strings.HasPrefix(media, "text/") && !strings.HasPrefix(media, "multipart/")) {
			out.hasAttach = true
			_, _ = io.Copy(io.Discard, part)
			continue
		}
		if strings.HasPrefix(media, "multipart/") {
			inner, err := readMultipartParts(part, params["boundary"])
			if err != nil {
				return out, err
			}
			out.hasAttach = out.hasAttach || inner.hasAttach
			if inner.plain != "" {
				if out.plain == "" {
					out.plain = inner.plain
				} else {
					out.plain += "\n" + inner.plain
				}
			}
			if inner.rawHTML != "" && out.rawHTML == "" {
				out.rawHTML = inner.rawHTML
			}
			continue
		}
		raw, err := io.ReadAll(part)
		if err != nil {
			return out, err
		}
		text := decodeCharset(decodeBody(raw, part.Header.Get("Content-Transfer-Encoding")), params["charset"])
		switch media {
		case "text/plain":
			if strings.TrimSpace(text) != "" {
				if out.plain == "" {
					out.plain = strings.TrimSpace(text)
				} else {
					out.plain += "\n" + strings.TrimSpace(text)
				}
			}
		case "text/html":
			if out.rawHTML == "" {
				out.rawHTML = strings.TrimSpace(text)
			}
		default:
			out.hasAttach = true
		}
	}
	return out, nil
}

func decodeBody(raw []byte, transferEncoding string) []byte {
	switch strings.ToLower(strings.TrimSpace(transferEncoding)) {
	case "base64":
		cleaned := strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, string(raw))
		if b, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
			return b
		}
		if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(cleaned, "=")); err == nil {
			return b
		}
	case "quoted-printable":
		if b, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(raw))); err == nil {
			return b
		}
	}
	return raw
}

func lookupCharset(name string) encoding.Encoding {
	cs := strings.ToLower(strings.TrimSpace(strings.Trim(name, `"'`)))
	if cs == "" || cs == "utf-8" || cs == "utf8" || cs == "us-ascii" || cs == "ascii" {
		return nil
	}
	switch cs {
	case "gb2312", "gb_2312", "gb_2312-80", "gbk", "x-gbk", "cp936", "ms936", "gb18030", "csgb2312":
		return simplifiedchinese.GB18030
	case "big5", "big5-hkscs", "csbig5", "x-x-big5", "cp950":
		return traditionalchinese.Big5
	case "windows-1252", "cp1252", "x-cp1252", "ansi_x3.4-1968":
		return charmap.Windows1252
	case "iso-8859-1", "latin1", "latin-1", "l1":
		return charmap.Windows1252
	}
	if enc, err := ianaindex.MIME.Encoding(cs); err == nil && enc != nil {
		return enc
	}
	if enc, err := ianaindex.IANA.Encoding(cs); err == nil && enc != nil {
		return enc
	}
	return nil
}

func newWordDecoder() *mime.WordDecoder {
	return &mime.WordDecoder{
		CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
			enc := lookupCharset(charset)
			if enc == nil {
				cs := strings.ToLower(strings.TrimSpace(charset))
				if cs == "" || cs == "utf-8" || cs == "utf8" || cs == "us-ascii" || cs == "ascii" {
					return input, nil
				}
				return nil, fmt.Errorf("unsupported charset %q", charset)
			}
			return transform.NewReader(input, enc.NewDecoder()), nil
		},
	}
}

func decodeCharset(raw []byte, charset string) string {
	if enc := lookupCharset(charset); enc != nil {
		if decoded, err := enc.NewDecoder().Bytes(raw); err == nil {
			if utf8.Valid(decoded) {
				return string(decoded)
			}
			return strings.ToValidUTF8(string(decoded), "")
		}
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	if decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw); err == nil && utf8.Valid(decoded) {
		return string(decoded)
	}
	if decoded, err := charmap.Windows1252.NewDecoder().Bytes(raw); err == nil && utf8.Valid(decoded) {
		return string(decoded)
	}
	return strings.ToValidUTF8(string(raw), "")
}

func parseAddress(v string) (name, addr string) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", ""
	}
	parser := &mail.AddressParser{WordDecoder: newWordDecoder()}
	if a, err := parser.Parse(v); err == nil {
		return strings.TrimSpace(a.Name), strings.ToLower(strings.TrimSpace(a.Address))
	}
	decoded := decodeHeader(v)
	if a, err := mail.ParseAddress(decoded); err == nil {
		return strings.TrimSpace(a.Name), strings.ToLower(strings.TrimSpace(a.Address))
	}
	return "", strings.ToLower(strings.TrimSpace(decoded))
}

func parseAddressList(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return []string{}
	}
	parser := &mail.AddressParser{WordDecoder: newWordDecoder()}
	list, err := parser.ParseList(v)
	if err != nil {
		decoded := decodeHeader(v)
		list, err = mail.ParseAddressList(decoded)
		if err != nil {
			return []string{strings.TrimSpace(decoded)}
		}
	}
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, strings.ToLower(strings.TrimSpace(a.Address)))
	}
	return out
}

func decodeHeader(v string) string {
	if strings.TrimSpace(v) == "" {
		return ""
	}
	dec := newWordDecoder()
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
	reScript     = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	reStyle      = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	reBR         = regexp.MustCompile(`(?i)<br\s*/?>`)
	rePClose     = regexp.MustCompile(`(?i)</p>`)
	reTag        = regexp.MustCompile(`(?is)<[^>]+>`)
	reSpaces     = regexp.MustCompile(`[ \t]+`)
	reMultiNL    = regexp.MustCompile(`\n{3,}`)
	reAnySpace   = regexp.MustCompile(`\s+`)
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
	s = reScript.ReplaceAllString(s, " ")
	s = reStyle.ReplaceAllString(s, " ")
	s = reBR.ReplaceAllString(s, "\n")
	s = rePClose.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = reSpaces.ReplaceAllString(s, " ")
	s = reMultiNL.ReplaceAllString(s, "\n\n")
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
	s = reAnySpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func DomainOf(addr string) string {
	_, host, ok := strings.Cut(strings.ToLower(addr), "@")
	if !ok {
		return ""
	}
	return host
}
