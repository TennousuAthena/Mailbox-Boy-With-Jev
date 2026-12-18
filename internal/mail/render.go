package mail

import (
	"strings"

	xhtml "golang.org/x/net/html"
)

// RenderHTMLToText converts an HTML email document into clean, readable
// rendered text using a real HTML DOM parser. It drops scripts, styles, head,
// hidden preheader/tracker nodes, and preserves block breaks, list items,
// table cells, and meaningful alt text. It also returns deduplicated clickable
// link hostnames extracted strictly from <a href="http(s)://..."> elements.
func RenderHTMLToText(rawHTML string) (rendered string, linkDomains []string) {
	doc, err := xhtml.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return HTMLToText(rawHTML), extractPlainURLDomains(rawHTML)
	}

	var (
		b       strings.Builder
		rawURLs []string
	)
	var walk func(n *xhtml.Node)
	walk = func(n *xhtml.Node) {
		switch n.Type {
		case xhtml.TextNode:
			txt := reAnySpace.ReplaceAllString(n.Data, " ")
			if txt != "" {
				b.WriteString(txt)
			}
			return
		case xhtml.ElementNode:
			tag := strings.ToLower(n.Data)
			if isSkippedTag(tag) || isHiddenNode(n) {
				return
			}
			if tag == "a" {
				if href := attrVal(n, "href"); href != "" {
					rawURLs = append(rawURLs, href)
				}
			}
			if tag == "img" {
				if alt := strings.TrimSpace(attrVal(n, "alt")); alt != "" && !isLikelyTrackingImg(n) {
					b.WriteString(" ")
					b.WriteString(alt)
					b.WriteString(" ")
				}
				return
			}
			if tag == "br" {
				b.WriteString("\n")
				return
			}
			if tag == "hr" {
				b.WriteString("\n---\n")
				return
			}
			if tag == "li" {
				b.WriteString("\n- ")
			} else if isBlockTag(tag) {
				b.WriteString("\n")
			} else if tag == "td" || tag == "th" {
				b.WriteString(" ")
			}

			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}

			if isBlockTag(tag) || tag == "li" || tag == "tr" {
				b.WriteString("\n")
			} else if tag == "td" || tag == "th" {
				b.WriteString(" ")
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	rendered = normalizeRenderedText(b.String())
	return rendered, dedupeLinkDomains(rawURLs, 12)
}

// ExtractHTMLLinkDomains extracts clickable <a href> hostnames from HTML without
// rendering the full text.
func ExtractHTMLLinkDomains(rawHTML string) []string {
	_, domains := RenderHTMLToText(rawHTML)
	return domains
}

func isSkippedTag(tag string) bool {
	switch tag {
	case "script", "style", "head", "title", "noscript", "svg", "template", "iframe", "object":
		return true
	default:
		return false
	}
}

func isBlockTag(tag string) bool {
	switch tag {
	case "p", "div", "section", "article", "header", "footer", "main", "aside", "nav",
		"h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "pre", "ul", "ol", "table", "tr":
		return true
	default:
		return false
	}
}

func attrVal(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func isHiddenNode(n *xhtml.Node) bool {
	if strings.EqualFold(strings.TrimSpace(attrVal(n, "aria-hidden")), "true") {
		return true
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, "hidden") {
			return true
		}
	}
	style := strings.ToLower(strings.ReplaceAll(attrVal(n, "style"), " ", ""))
	if style == "" {
		return false
	}
	if strings.Contains(style, "display:none") ||
		strings.Contains(style, "visibility:hidden") ||
		strings.Contains(style, "opacity:0;") || strings.HasSuffix(style, "opacity:0") ||
		strings.Contains(style, "max-height:0px") || strings.Contains(style, "max-height:0;") ||
		strings.Contains(style, "font-size:0px") || strings.Contains(style, "font-size:0;") ||
		strings.Contains(style, "mso-hide:all") {
		return true
	}
	return false
}

func isLikelyTrackingImg(n *xhtml.Node) bool {
	w := strings.TrimSpace(attrVal(n, "width"))
	h := strings.TrimSpace(attrVal(n, "height"))
	return (w == "1" || w == "0") && (h == "1" || h == "0")
}

func normalizeRenderedText(s string) string {
	// Replace non-breaking and zero-width spaces common in marketing email preheaders.
	s = strings.NewReplacer(
		"\u00a0", " ",
		"\u200b", "",
		"\u200c", "",
		"\u200d", "",
		"\ufeff", "",
		"\u034f", "", // combining grapheme joiner used as invisible preheader padding
	).Replace(s)

	rawLines := strings.Split(s, "\n")
	out := make([]string, 0, len(rawLines))
	blankRun := 0
	for _, line := range rawLines {
		line = strings.TrimSpace(reSpaces.ReplaceAllString(line, " "))
		if line == "" {
			blankRun++
			if blankRun <= 1 && len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
