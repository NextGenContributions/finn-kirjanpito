package web

import (
	"html"
	"html/template"
	"strings"
)

// RenderMarkdown converts a small, safe subset of Markdown into HTML.
// Supported blocks: headings (#..####), unordered lists (- / *), ordered lists (1.),
// fenced code blocks (```), and paragraphs.
// Supported inline elements: `code`, **bold**, and [text](url) links (opening in a new tab with rel="noopener").
// All raw HTML is escaped and unsafe URL schemes are rejected.
func RenderMarkdown(src string) template.HTML {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	lines := strings.Split(src, "\n")

	var out strings.Builder
	var para []string
	var listKind string // "", "ul", "ol"
	var inCode bool
	var codeBuf []string

	flushPara := func() {
		if len(para) == 0 {
			return
		}
		out.WriteString("<p>")
		out.WriteString(renderInline(strings.Join(para, " ")))
		out.WriteString("</p>\n")
		para = nil
	}

	closeList := func() {
		if listKind == "" {
			return
		}
		out.WriteString("</")
		out.WriteString(listKind)
		out.WriteString(">\n")
		listKind = ""
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)

		if inCode {
			if strings.HasPrefix(trimmed, "```") {
				out.WriteString("<pre><code>")
				out.WriteString(html.EscapeString(strings.Join(codeBuf, "\n")))
				out.WriteString("</code></pre>\n")
				codeBuf = nil
				inCode = false
			} else {
				codeBuf = append(codeBuf, rawLine)
			}
			continue
		}

		if strings.HasPrefix(trimmed, "```") {
			flushPara()
			closeList()
			inCode = true
			codeBuf = nil
			continue
		}

		if trimmed == "" {
			flushPara()
			closeList()
			continue
		}

		if level, headingText, ok := parseHeading(trimmed); ok {
			flushPara()
			closeList()
			tag := headingTag(level)
			out.WriteString("<")
			out.WriteString(tag)
			out.WriteString(">")
			out.WriteString(renderInline(headingText))
			out.WriteString("</")
			out.WriteString(tag)
			out.WriteString(">\n")
			continue
		}

		if itemText, ok := parseUnorderedItem(trimmed); ok {
			flushPara()
			if listKind != "ul" {
				closeList()
				out.WriteString("<ul>\n")
				listKind = "ul"
			}
			out.WriteString("<li>")
			out.WriteString(renderInline(itemText))
			out.WriteString("</li>\n")
			continue
		}

		if itemText, ok := parseOrderedItem(trimmed); ok {
			flushPara()
			if listKind != "ol" {
				closeList()
				out.WriteString("<ol>\n")
				listKind = "ol"
			}
			out.WriteString("<li>")
			out.WriteString(renderInline(itemText))
			out.WriteString("</li>\n")
			continue
		}

		closeList()
		para = append(para, trimmed)
	}

	if inCode {
		out.WriteString("<pre><code>")
		out.WriteString(html.EscapeString(strings.Join(codeBuf, "\n")))
		out.WriteString("</code></pre>\n")
	}
	flushPara()
	closeList()

	//nolint:gosec // All raw text and URLs are escaped/validated in renderInline and code blocks.
	return template.HTML(out.String())
}

func parseHeading(line string) (int, string, bool) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level < 1 || level > 4 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	text := strings.TrimSpace(line[level+1:])
	if text == "" {
		return 0, "", false
	}
	return level, text, true
}

func headingTag(level int) string {
	switch level {
	case 1:
		return "h1"
	case 2:
		return "h2"
	case 3:
		return "h3"
	default:
		return "h4"
	}
}

func parseUnorderedItem(line string) (string, bool) {
	if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
		return strings.TrimSpace(line[2:]), true
	}
	return "", false
}

func parseOrderedItem(line string) (string, bool) {
	dot := strings.IndexByte(line, '.')
	if dot <= 0 || dot+1 >= len(line) || line[dot+1] != ' ' {
		return "", false
	}
	for i := 0; i < dot; i++ {
		if line[i] < '0' || line[i] > '9' {
			return "", false
		}
	}
	return strings.TrimSpace(line[dot+2:]), true
}

func renderInline(s string) string {
	var out strings.Builder
	i := 0
	for i < len(s) {
		switch {
		case s[i] == '`':
			end := strings.IndexByte(s[i+1:], '`')
			if end >= 0 {
				out.WriteString("<code>")
				out.WriteString(html.EscapeString(s[i+1 : i+1+end]))
				out.WriteString("</code>")
				i += end + 2
				continue
			}
		case s[i] == '[':
			if label, href, nextIdx, ok := parseMarkdownLink(s, i); ok {
				if isSafeLinkURL(href) {
					out.WriteString(`<a href="`)
					out.WriteString(html.EscapeString(href))
					out.WriteString(`" target="_blank" rel="noopener">`)
					out.WriteString(renderInlineNoLinks(label))
					out.WriteString("</a>")
				} else {
					out.WriteString(html.EscapeString(label))
				}
				i = nextIdx
				continue
			}
		case strings.HasPrefix(s[i:], "**"):
			end := strings.Index(s[i+2:], "**")
			if end > 0 {
				out.WriteString("<strong>")
				out.WriteString(renderInline(s[i+2 : i+2+end]))
				out.WriteString("</strong>")
				i += end + 4
				continue
			}
		}
		out.WriteString(html.EscapeString(s[i : i+1]))
		i++
	}
	return out.String()
}

func renderInlineNoLinks(s string) string {
	var out strings.Builder
	i := 0
	for i < len(s) {
		if s[i] == '`' {
			if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
				out.WriteString("<code>")
				out.WriteString(html.EscapeString(s[i+1 : i+1+end]))
				out.WriteString("</code>")
				i += end + 2
				continue
			}
		}
		if strings.HasPrefix(s[i:], "**") {
			if end := strings.Index(s[i+2:], "**"); end > 0 {
				out.WriteString("<strong>")
				out.WriteString(html.EscapeString(s[i+2 : i+2+end]))
				out.WriteString("</strong>")
				i += end + 4
				continue
			}
		}
		out.WriteString(html.EscapeString(s[i : i+1]))
		i++
	}
	return out.String()
}

func parseMarkdownLink(s string, start int) (label, href string, nextIdx int, ok bool) {
	closeBracket := strings.IndexByte(s[start+1:], ']')
	if closeBracket < 0 {
		return "", "", 0, false
	}
	mid := start + 1 + closeBracket
	if mid+1 >= len(s) || s[mid+1] != '(' {
		return "", "", 0, false
	}
	closeParen := strings.IndexByte(s[mid+2:], ')')
	if closeParen < 0 {
		return "", "", 0, false
	}
	label = s[start+1 : mid]
	href = strings.TrimSpace(s[mid+2 : mid+2+closeParen])
	return label, href, mid + 2 + closeParen + 1, true
}

func isSafeLinkURL(href string) bool {
	return strings.HasPrefix(href, "https://") ||
		strings.HasPrefix(href, "http://") ||
		(strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "//"))
}
