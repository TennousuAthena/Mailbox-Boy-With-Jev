package mail

import (
	"net/mail"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"mailboxboy/internal/typesafe"
)

var (
	reSPFResult   = regexp.MustCompile(`(?i)\bspf=([a-z0-9_-]+)`)
	reDMARCResult = regexp.MustCompile(`(?i)\bdmarc=([a-z0-9_-]+)`)
	reDKIMChunk   = regexp.MustCompile(`(?i)\bdkim=([a-z0-9_-]+)([^;]*)`)
	reHeaderDom   = regexp.MustCompile(`(?i)\bheader\.[di]=@?([a-z0-9.-]+\.[a-z]{2,})`)
	rePlainURL    = regexp.MustCompile(`https?://[^\s<>"'()\[\]{}]+`)
	reSRSDomain   = regexp.MustCompile(`(?i)(?:^|[+=])srs[01]?=.*@([a-z0-9.-]+\.[a-z]{2,})`)
)

var multiPartSuffixes = map[string]struct{}{
	"co.uk": {}, "ac.uk": {}, "org.uk": {}, "gov.uk": {},
	"com.hk": {}, "edu.hk": {}, "org.hk": {}, "gov.hk": {}, "net.hk": {},
	"com.cn": {}, "edu.cn": {}, "org.cn": {}, "net.cn": {}, "gov.cn": {},
	"com.sg": {}, "edu.sg": {}, "org.sg": {}, "gov.sg": {},
	"com.au": {}, "edu.au": {}, "org.au": {}, "gov.au": {},
	"co.jp": {}, "ac.jp": {}, "or.jp": {}, "go.jp": {}, "ne.jp": {},
	"com.tw": {}, "edu.tw": {}, "org.tw": {}, "gov.tw": {},
	"co.kr": {}, "ac.kr": {}, "or.kr": {},
	"com.br": {}, "com.my": {}, "edu.my": {},
}

// OrgDomain returns a best-effort organizational (registrable) domain for
// alignment comparisons (e.g. "emails.example-bank.co.uk" -> "example-bank.co.uk").
func OrgDomain(host string) string {
	host = strings.ToLower(strings.TrimSpace(strings.Trim(host, ".@")))
	if host == "" {
		return ""
	}
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return host
	}
	last2 := parts[len(parts)-2] + "." + parts[len(parts)-1]
	if _, ok := multiPartSuffixes[last2]; ok && len(parts) >= 3 {
		return parts[len(parts)-3] + "." + last2
	}
	return last2
}

// SameOrgDomain reports whether two domains share the same organizational domain.
func SameOrgDomain(a, b string) bool {
	oa, ob := OrgDomain(a), OrgDomain(b)
	return oa != "" && oa == ob
}

func extractAuthSignals(header mail.Header, fromAddr string, linkDomains []string) *typesafe.EmailAuthState {
	fromDomain := DomainOf(fromAddr)
	authHeaders := append([]string{}, header["Authentication-Results"]...)
	authHeaders = append(authHeaders, header["Arc-Authentication-Results"]...)

	var (
		spf             string
		dmarc           string
		dkimOverall     string
		dkimPassSet     = map[string]struct{}{}
		dkimPassDomains []string
		dkimAligned     bool
	)

	for _, raw := range authHeaders {
		if spf == "" {
			if m := reSPFResult.FindStringSubmatch(raw); len(m) > 1 {
				spf = strings.ToLower(m[1])
			}
		}
		if dmarc == "" {
			if m := reDMARCResult.FindStringSubmatch(raw); len(m) > 1 {
				dmarc = strings.ToLower(m[1])
			}
		}
		for _, cm := range reDKIMChunk.FindAllStringSubmatch(raw, -1) {
			status := strings.ToLower(cm[1])
			if dkimOverall == "" || (dkimOverall != "pass" && status == "pass") {
				dkimOverall = status
			}
			if status == "pass" {
				for _, dm := range reHeaderDom.FindAllStringSubmatch(cm[2], -1) {
					dom := strings.ToLower(strings.Trim(dm[1], "."))
					if dom == "" {
						continue
					}
					if _, exists := dkimPassSet[dom]; !exists {
						dkimPassSet[dom] = struct{}{}
						dkimPassDomains = append(dkimPassDomains, dom)
					}
					if SameOrgDomain(dom, fromDomain) {
						dkimAligned = true
					}
				}
			}
		}
	}
	sort.Strings(dkimPassDomains)

	returnPathRaw := header.Get("Return-Path")
	_, returnPathAddr := parseAddress(returnPathRaw)
	returnPathDomain := DomainOf(returnPathAddr)

	replyToRaw := header.Get("Reply-To")
	_, replyToAddr := parseAddress(replyToRaw)
	replyToDomain := DomainOf(replyToAddr)
	replyToMismatch := replyToDomain != "" && fromDomain != "" && !SameOrgDomain(replyToDomain, fromDomain)

	forwardedVia := detectForwarding(header, returnPathRaw, returnPathDomain, dkimPassDomains)
	sendingService := detectSendingService(header, returnPathDomain, dkimPassDomains, linkDomains)

	hasAlignedLink := false
	for _, ld := range linkDomains {
		if SameOrgDomain(ld, fromDomain) {
			hasAlignedLink = true
			break
		}
	}

	// Omit auth object completely when the email has no headers or links at all
	// (e.g., minimal synthetic .eml fixtures without transport headers).
	if spf == "" && dkimOverall == "" && dmarc == "" &&
		len(dkimPassDomains) == 0 && returnPathDomain == "" && replyToDomain == "" &&
		sendingService == "" && forwardedVia == "" && len(linkDomains) == 0 {
		return nil
	}

	return &typesafe.EmailAuthState{
		SPF:              spf,
		DKIM:             dkimOverall,
		DMARC:            dmarc,
		DKIMPassDomains:  dkimPassDomains,
		DKIMFromAligned:  dkimAligned,
		ReturnPathDomain: returnPathDomain,
		ReplyToDomain:    replyToDomain,
		ReplyToMismatch:  replyToMismatch,
		SendingService:   sendingService,
		ForwardedVia:     forwardedVia,
		LinkDomains:      linkDomains,
		HasAlignedLink:   hasAlignedLink,
	}
}

func detectForwarding(header mail.Header, returnPathRaw, returnPathDomain string, dkimPassDomains []string) string {
	feedback := strings.ToLower(header.Get("Feedback-Id"))
	rpLower := strings.ToLower(returnPathRaw)
	if strings.Contains(rpLower, "cfbounces") || strings.Contains(feedback, ":cloudflare") || containsDomainSuffix(dkimPassDomains, "cloudflare-email.net") {
		if returnPathDomain != "" {
			return "Cloudflare Email Routing (" + returnPathDomain + ")"
		}
		return "Cloudflare Email Routing"
	}
	if m := reSRSDomain.FindStringSubmatch(returnPathRaw); len(m) > 1 {
		return "SRS forwarding (" + strings.ToLower(m[1]) + ")"
	}
	if fwd := strings.TrimSpace(header.Get("X-Forwarded-For")); fwd != "" {
		return "forwarded (" + fwd + ")"
	}
	if rf := strings.TrimSpace(header.Get("Resent-From")); rf != "" {
		_, addr := parseAddress(rf)
		if dom := DomainOf(addr); dom != "" {
			return "resent (" + dom + ")"
		}
	}
	return ""
}

func detectSendingService(header mail.Header, returnPathDomain string, dkimPassDomains, linkDomains []string) string {
	var corpusParts []string
	corpusParts = append(corpusParts, returnPathDomain)
	corpusParts = append(corpusParts, dkimPassDomains...)
	corpusParts = append(corpusParts, linkDomains...)
	for _, k := range []string{"Feedback-Id", "X-Mailer", "List-Id", "List-Unsubscribe", "Sender"} {
		if v := header.Get(k); v != "" {
			corpusParts = append(corpusParts, v)
		}
	}
	corpus := strings.ToLower(strings.Join(corpusParts, " "))

	var services []string
	add := func(name string) {
		for _, s := range services {
			if s == name {
				return
			}
		}
		services = append(services, name)
	}

	if header.Get("X-Sg-Eid") != "" || strings.Contains(corpus, "sendgrid.net") || strings.Contains(corpus, "sendgrid.info") {
		add("SendGrid")
	}
	if header.Get("X-Sfmc-Stack") != "" || strings.Contains(corpus, "salesforce.com") || strings.Contains(corpus, "exacttarget.com") || strings.Contains(corpus, "sfmktgcld") {
		add("Salesforce Marketing Cloud")
	}
	if header.Get("X-Ses-Outgoing") != "" || strings.Contains(corpus, "amazonses.com") {
		add("Amazon SES")
	}
	if header.Get("X-Mailgun-Sid") != "" || strings.Contains(corpus, "mailgun.org") || strings.Contains(corpus, "mailgun.net") {
		add("Mailgun")
	}
	if header.Get("X-Mc-User") != "" || strings.Contains(corpus, "mcsv.net") || strings.Contains(corpus, "mandrillapp.com") || strings.Contains(corpus, "mailchimp") {
		add("Mailchimp")
	}
	if header.Get("X-Pm-Message-Id") != "" || strings.Contains(corpus, "mtasv.net") || strings.Contains(corpus, "postmarkapp.com") {
		add("Postmark")
	}
	if strings.Contains(corpus, "sparkpostmail.com") {
		add("SparkPost")
	}
	if strings.Contains(corpus, "technolutions.net") {
		add("Technolutions Slate")
	}
	if strings.Contains(corpus, "listserv.") {
		add("Listserv")
	}
	if strings.Contains(corpus, "onmicrosoft.com") || strings.Contains(corpus, "protection.outlook.com") {
		add("Microsoft 365")
	}
	if strings.Contains(corpus, "qcloudmail.com") {
		add("Tencent Cloud Mail")
	}
	if strings.Contains(corpus, "aliyundm.com") {
		add("Alibaba Cloud DirectMail")
	}
	if len(services) == 0 {
		if xm := strings.TrimSpace(header.Get("X-Mailer")); xm != "" {
			return Truncate(xm, 64)
		}
	}
	return strings.Join(services, ", ")
}

func containsDomainSuffix(domains []string, suffix string) bool {
	for _, d := range domains {
		if d == suffix || strings.HasSuffix(d, "."+suffix) {
			return true
		}
	}
	return false
}

func extractPlainURLDomains(text string) []string {
	matches := rePlainURL.FindAllString(text, 64)
	return dedupeLinkDomains(matches, 12)
}

func dedupeLinkDomains(rawURLs []string, max int) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, max)
	for _, raw := range rawURLs {
		raw = strings.TrimRight(strings.TrimSpace(raw), ".,;:!?)>\"'")
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "" || !strings.Contains(host, ".") {
			continue
		}
		if _, ok := seen[host]; ok {
			continue
		}
		seen[host] = struct{}{}
		out = append(out, host)
		if len(out) >= max {
			break
		}
	}
	sort.Strings(out)
	return out
}
