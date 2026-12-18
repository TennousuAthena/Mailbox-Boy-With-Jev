package mail_test

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"

	"mailbox-labeler/internal/mail"
)

func TestParseChineseEML(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "eml", "personal_zh.eml"))
	if err != nil {
		t.Fatal(err)
	}
	email, err := mail.ParseEML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if email.FromAddress != "advisor@university.edu" {
		t.Fatalf("from=%s", email.FromAddress)
	}
	if !strings.Contains(email.BodyText, "组会") {
		t.Fatalf("body=%s", email.BodyText)
	}
}

func TestDecodeWindows1252AndGBKAndBig5(t *testing.T) {
	// 1. Windows-1252 Q-encoded Subject and body
	winEML := "From: =?Windows-1252?Q?Dean=92s_Office?= <engineering@university.edu>\r\n" +
		"To: student@example.com\r\n" +
		"Subject: =?Windows-1252?Q?Season=92s_Greetings_from_Faculty_of_Engineering?=\r\n" +
		"Content-Type: text/html; charset=windows-1252\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"<p>Season=92s Greetings &amp; Best Wishes&rsquo;!</p>\r\n"
	gotWin, err := mail.ParseEML([]byte(winEML))
	if err != nil {
		t.Fatal(err)
	}
	if gotWin.Subject != "Season’s Greetings from Faculty of Engineering" {
		t.Fatalf("win1252 subject = %q", gotWin.Subject)
	}
	if gotWin.FromName != "Dean’s Office" || gotWin.FromAddress != "engineering@university.edu" {
		t.Fatalf("win1252 from = %q <%s>", gotWin.FromName, gotWin.FromAddress)
	}
	if !strings.Contains(gotWin.BodyText, "Season’s Greetings & Best Wishes’!") {
		t.Fatalf("win1252 body = %q", gotWin.BodyText)
	}

	// 2. GB2312/GBK B-encoded Subject + base64 GBK body
	gbkSubj, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("信用卡账单通知"))
	if err != nil {
		t.Fatal(err)
	}
	gbkBody, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("尊敬的客户，您的本期账单金额为 1280 元。"))
	if err != nil {
		t.Fatal(err)
	}
	gbkEML := "From: bank@example.cn\r\n" +
		"To: user@example.com\r\n" +
		"Subject: =?GB2312?B?" + base64.StdEncoding.EncodeToString(gbkSubj) + "?=\r\n" +
		"Content-Type: text/plain; charset=gbk\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString(gbkBody) + "\r\n"
	gotGBK, err := mail.ParseEML([]byte(gbkEML))
	if err != nil {
		t.Fatal(err)
	}
	if gotGBK.Subject != "信用卡账单通知" {
		t.Fatalf("gbk subject = %q", gotGBK.Subject)
	}
	if !strings.Contains(gotGBK.BodyText, "本期账单金额为 1280 元") {
		t.Fatalf("gbk body = %q", gotGBK.BodyText)
	}

	// 3. Big5 B-encoded Subject + Big5 body
	big5Subj, err := traditionalchinese.Big5.NewEncoder().Bytes([]byte("獎賞計劃通知"))
	if err != nil {
		t.Fatal(err)
	}
	big5Body, err := traditionalchinese.Big5.NewEncoder().Bytes([]byte("請驗證您的電郵地址。"))
	if err != nil {
		t.Fatal(err)
	}
	big5EML := "From: service@example.hk\r\n" +
		"To: user@example.com\r\n" +
		"Subject: =?Big5?B?" + base64.StdEncoding.EncodeToString(big5Subj) + "?=\r\n" +
		"Content-Type: text/plain; charset=big5\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString(big5Body) + "\r\n"
	gotBig5, err := mail.ParseEML([]byte(big5EML))
	if err != nil {
		t.Fatal(err)
	}
	if gotBig5.Subject != "獎賞計劃通知" {
		t.Fatalf("big5 subject = %q", gotBig5.Subject)
	}
	if !strings.Contains(gotBig5.BodyText, "請驗證您的電郵地址") {
		t.Fatalf("big5 body = %q", gotBig5.BodyText)
	}
}

func TestDomainOf(t *testing.T) {
	if mail.DomainOf("a@University.EDU") != "university.edu" {
		t.Fatal(mail.DomainOf("a@University.EDU"))
	}
	if mail.OrgDomain("emails.bank-example.co.uk") != "bank-example.co.uk" {
		t.Fatalf("orgDomain co.uk = %q", mail.OrgDomain("emails.bank-example.co.uk"))
	}
	if mail.OrgDomain("rewards-example.com.hk") != "rewards-example.com.hk" {
		t.Fatalf("orgDomain com.hk = %q", mail.OrgDomain("rewards-example.com.hk"))
	}
	if !mail.SameOrgDomain("bounce.emails.bank-example.co.uk", "emails.bank-example.co.uk") {
		t.Fatal("expected SameOrgDomain for co.uk subdomains")
	}
}

func TestAuthSignalsTrustOnlyTopmostAuthenticationResults(t *testing.T) {
	const forged = "spf=pass; dkim=pass header.d=example.com; dmarc=pass"
	for _, tc := range []struct {
		name    string
		headers string
		failed  bool
	}{
		{"lower header cannot override failures", "Authentication-Results: mx.example.com; spf=fail; dkim=fail; dmarc=fail\r\n" +
			"Authentication-Results: other.example; " + forged + "\r\n", true},
		{"lower header cannot fill missing results", "Authentication-Results: mx.example.com; none\r\n" +
			"Authentication-Results: other.example; " + forged + "\r\n", false},
		{"unverified ARC is ignored", "ARC-Authentication-Results: i=1; other.example; " + forged + "\r\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := "From: sender@example.com\r\n" + tc.headers + "\r\nHello\r\n"
			got, err := mail.ParseEMLWithOptions([]byte(raw), mail.ParseOptions{IncludeAuth: true})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.failed {
				if got.Auth != nil {
					t.Fatalf("unexpected auth: %+v", got.Auth)
				}
				return
			}
			auth := got.Auth
			if auth == nil || auth.DKIM != "fail" || auth.SPF != "fail" || auth.DMARC != "fail" ||
				auth.DKIMFromAligned || len(auth.DKIMPassDomains) != 0 {
				t.Fatalf("unexpected auth: %+v", auth)
			}
		})
	}
}

func TestBodyModesAndAuthSignals(t *testing.T) {
	eml := "From: Rewards Club <communications@rewards-example.com.hk>\r\n" +
		"To: user@forward-example.org\r\n" +
		"Return-Path: <cfbounces+ndrdrop@forward-example.org>\r\n" +
		"Authentication-Results: mx.example.com; dkim=pass header.i=@forward-example.org; dkim=pass header.i=@cloudflare-email.net; dkim=pass header.i=@rewards-example.com.hk; spf=pass; dmarc=pass\r\n" +
		"Feedback-ID: forward-example.org:1:1:Cloudflare\r\n" +
		"Subject: Verify your email\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=\"b1\"\r\n\r\n" +
		"--b1\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\n" +
		"Short stub text.\r\n" +
		"--b1\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n" +
		"<html><head><style>.x{color:red}</style></head><body>" +
		"<div style=\"display:none\">Hidden preheader noise</div>" +
		"<h1>Welcome to Example Rewards Club</h1>" +
		"<p>Please click below to confirm your email preferences.</p>" +
		"<a href=\"https://u12345.ct.sendgrid.net/ls/click?upn=abc\">Confirm Email</a>" +
		"<img width=\"1\" height=\"1\" alt=\"tracker\" src=\"https://pixel.example/1.gif\"/>" +
		"</body></html>\r\n" +
		"--b1--\r\n"

	// 1. rendered mode prefers rendered HTML over short plain stub, strips style/hidden/tracker, extracts auth signals.
	gotRendered, err := mail.ParseEMLWithOptions([]byte(eml), mail.ParseOptions{BodyMode: "rendered", MaxChars: 4000, IncludeAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotRendered.BodyText, "Welcome to Example Rewards Club") || !strings.Contains(gotRendered.BodyText, "Confirm Email") {
		t.Fatalf("rendered body = %q", gotRendered.BodyText)
	}
	if strings.Contains(gotRendered.BodyText, "Hidden preheader") || strings.Contains(gotRendered.BodyText, "color:red") || strings.Contains(gotRendered.BodyText, "tracker") {
		t.Fatalf("rendered body leaked hidden/style/tracker: %q", gotRendered.BodyText)
	}
	if gotRendered.Auth == nil {
		t.Fatal("expected non-nil Auth")
	}
	if !gotRendered.Auth.DKIMFromAligned || gotRendered.Auth.SPF != "pass" || gotRendered.Auth.DMARC != "pass" {
		t.Fatalf("unexpected auth: %+v", gotRendered.Auth)
	}
	if !strings.Contains(gotRendered.Auth.ForwardedVia, "Cloudflare") {
		t.Fatalf("forwarded_via = %q", gotRendered.Auth.ForwardedVia)
	}
	if !strings.Contains(gotRendered.Auth.SendingService, "SendGrid") {
		t.Fatalf("sending_service = %q", gotRendered.Auth.SendingService)
	}

	// 2. text mode uses the text/plain part.
	gotText, err := mail.ParseEMLWithOptions([]byte(eml), mail.ParseOptions{BodyMode: "text", MaxChars: 4000, IncludeAuth: false})
	if err != nil {
		t.Fatal(err)
	}
	if gotText.BodyText != "Short stub text." || gotText.Auth != nil {
		t.Fatalf("text mode = %q auth=%+v", gotText.BodyText, gotText.Auth)
	}

	// 3. raw_html mode preserves raw HTML tags.
	gotRaw, err := mail.ParseEMLWithOptions([]byte(eml), mail.ParseOptions{BodyMode: "raw_html", MaxChars: 4000, IncludeAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotRaw.BodyText, "<h1>Welcome to Example Rewards Club</h1>") {
		t.Fatalf("raw_html body = %q", gotRaw.BodyText)
	}

	// 4. Spoofed phishing email: Reply-To mismatch + unaligned DKIM + suspicious link domain.
	phish := "From: Bank Security <alert@bank-example.com.hk>\r\n" +
		"Reply-To: verify-desk@evil-phish.example\r\n" +
		"Return-Path: <bounce@compromised-host.example>\r\n" +
		"Authentication-Results: mx.example.com; spf=fail; dkim=fail; dmarc=fail\r\n" +
		"Subject: Urgent account suspension\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n" +
		"<p>Verify now: <a href=\"http://bank-login-check.evil.example/auth\">Login</a></p>\r\n"
	gotPhish, err := mail.ParseEMLWithOptions([]byte(phish), mail.ParseOptions{BodyMode: "rendered", MaxChars: 4000, IncludeAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotPhish.Auth == nil || gotPhish.Auth.DKIMFromAligned || !gotPhish.Auth.ReplyToMismatch || gotPhish.Auth.HasAlignedLink {
		t.Fatalf("unexpected phish auth: %+v", gotPhish.Auth)
	}
	if gotPhish.Auth.DMARC != "fail" || gotPhish.Auth.SPF != "fail" {
		t.Fatalf("expected spf/dmarc fail: %+v", gotPhish.Auth)
	}
}
