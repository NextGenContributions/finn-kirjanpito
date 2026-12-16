package web

import (
	"html"
	"html/template"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	markdownLanguage = regexp.MustCompile(`^[a-zA-Z0-9_+-]{1,24}$`)
	tableDelimiter   = regexp.MustCompile(`^:?-{3,}:?$`)
)

// RenderMarkdown renders the safe CommonMark-ish subset used by help articles.
func RenderMarkdown(src string) template.HTML {
	return safeMarkdownHTML(renderMarkdownBlocks(src, false, 0))
}

// RenderChatMarkdown renders chat markdown with line breaks and compact headings.
func RenderChatMarkdown(src string) template.HTML {
	return safeMarkdownHTML(renderMarkdownBlocks(src, true, 0))
}

func safeMarkdownHTML(rendered string) template.HTML {
	//nolint:gosec // The renderer escapes text and allowlists every generated tag and attribute.
	return template.HTML(rendered)
}

func renderMarkdownBlocks(src string, chat bool, depth int) string {
	src = strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(src, "\n")
	var out strings.Builder
	var paragraph []string
	flushParagraph := func() {
		if len(paragraph) == 0 {
			return
		}
		out.WriteString("<p>")
		out.WriteString(renderParagraph(paragraph, chat))
		out.WriteString("</p>\n")
		paragraph = nil
	}

	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			flushParagraph()
			i++
			continue
		}

		if fence, language, ok := parseFence(trimmed); ok {
			flushParagraph()
			i++
			var code []string
			for i < len(lines) && !isFenceEnd(strings.TrimSpace(lines[i]), fence) {
				code = append(code, lines[i])
				i++
			}
			if i < len(lines) {
				i++
			}
			out.WriteString(`<div class="md-code-wrap"`)
			if language != "" {
				out.WriteString(` data-code-lang="`)
				out.WriteString(html.EscapeString(language))
				out.WriteByte('"')
			}
			out.WriteString("><pre><code>")
			out.WriteString(html.EscapeString(strings.Join(code, "\n")))
			out.WriteString("</code></pre></div>\n")
			continue
		}

		if level, text, ok := parseHeading(trimmed); ok {
			flushParagraph()
			if chat {
				level += 2
				if level > 6 {
					level = 6
				}
			}
			tag := "h" + string(rune('0'+level))
			out.WriteByte('<')
			out.WriteString(tag)
			out.WriteByte('>')
			out.WriteString(renderInline(text))
			out.WriteString("</")
			out.WriteString(tag)
			out.WriteString(">\n")
			i++
			continue
		}

		if isHorizontalRule(trimmed) {
			flushParagraph()
			out.WriteString("<hr>\n")
			i++
			continue
		}

		if depth < 3 && isBlockquote(line) {
			flushParagraph()
			var quoted []string
			for i < len(lines) && isBlockquote(lines[i]) {
				q := strings.TrimSpace(lines[i])
				q = strings.TrimPrefix(q, ">")
				quoted = append(quoted, strings.TrimPrefix(q, " "))
				i++
			}
			out.WriteString("<blockquote>\n")
			out.WriteString(renderMarkdownBlocks(strings.Join(quoted, "\n"), chat, depth+1))
			out.WriteString("</blockquote>\n")
			continue
		}

		if indent, kind, _, ok := parseListMarker(line); ok {
			flushParagraph()
			listHTML, next := renderList(lines, i, indent, kind, chat, depth)
			out.WriteString(listHTML)
			i = next
			continue
		}

		if i+1 < len(lines) && strings.Contains(line, "|") {
			if aligns, ok := parseTableDelimiter(lines[i+1]); ok {
				flushParagraph()
				tableHTML, next := renderTable(lines, i, aligns)
				out.WriteString(tableHTML)
				i = next
				continue
			}
		}

		paragraph = append(paragraph, line)
		i++
	}
	flushParagraph()
	return out.String()
}

func renderParagraph(lines []string, chat bool) string {
	var out strings.Builder
	for i, line := range lines {
		if i > 0 {
			previous := lines[i-1]
			hardBreak := strings.HasSuffix(previous, `\`) || strings.HasSuffix(previous, "  ")
			if hardBreak || chat {
				out.WriteString("<br>\n")
			} else {
				out.WriteByte(' ')
			}
		}
		if i < len(lines)-1 {
			if strings.HasSuffix(line, `\`) {
				line = strings.TrimSuffix(line, `\`)
			} else if strings.HasSuffix(line, "  ") {
				line = strings.TrimRight(line, " ")
			}
		}
		out.WriteString(renderInline(strings.TrimSpace(line)))
	}
	return out.String()
}

func parseHeading(line string) (int, string, bool) {
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	if i == 0 || i > 6 || (i < len(line) && line[i] != ' ' && line[i] != '\t') {
		return 0, "", false
	}
	text := strings.TrimSpace(line[i:])
	text = regexp.MustCompile(`\s+#+\s*$`).ReplaceAllString(text, "")
	return i, text, true
}

func parseFence(line string) (string, string, bool) {
	if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return "", "", false
	}
	i := 0
	for i < len(line) && line[i] == line[0] {
		i++
	}
	if i < 3 {
		return "", "", false
	}
	info := strings.TrimSpace(line[i:])
	if strings.ContainsRune(info, ' ') {
		info = strings.Fields(info)[0]
	}
	if !markdownLanguage.MatchString(info) {
		info = ""
	}
	return line[:i], info, true
}

func isFenceEnd(line, fence string) bool {
	if len(line) < len(fence) || !strings.HasPrefix(line, fence[:1]) {
		return false
	}
	for i := 0; i < len(fence); i++ {
		if line[i] != fence[0] {
			return false
		}
	}
	return strings.TrimSpace(line[len(fence):]) == ""
}

func isHorizontalRule(line string) bool {
	if len(line) < 3 {
		return false
	}
	char := byte(0)
	count := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' || line[i] == '\t' {
			continue
		}
		if char == 0 {
			char = line[i]
		}
		if line[i] != char || (char != '-' && char != '*' && char != '_') {
			return false
		}
		count++
	}
	return count >= 3
}

func isBlockquote(line string) bool {
	trimmed := strings.TrimLeft(line, " ")
	return len(trimmed) > 0 && trimmed[0] == '>' && len(line)-len(trimmed) <= 3
}

func parseListMarker(line string) (int, string, string, bool) {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	if indent > 6 || indent == len(line) {
		return 0, "", "", false
	}
	rest := line[indent:]
	if len(rest) >= 2 && (rest[0] == '-' || rest[0] == '*' || rest[0] == '+') && (rest[1] == ' ' || rest[1] == '\t') {
		return indent, "ul", strings.TrimSpace(rest[2:]), true
	}
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(rest) || (rest[i] != '.' && rest[i] != ')') || (rest[i+1] != ' ' && rest[i+1] != '\t') {
		return 0, "", "", false
	}
	return indent, "ol", strings.TrimSpace(rest[i+2:]), true
}

func renderList(lines []string, start, indent int, kind string, chat bool, depth int) (string, int) {
	var out strings.Builder
	out.WriteByte('<')
	out.WriteString(kind)
	out.WriteString(">\n")
	i := start
	for i < len(lines) {
		markerIndent, markerKind, text, ok := parseListMarker(lines[i])
		if !ok || markerIndent != indent || markerKind != kind {
			break
		}
		out.WriteString("<li>")
		out.WriteString(renderInline(text))
		i++
		for i < len(lines) {
			if strings.TrimSpace(lines[i]) == "" {
				next := i + 1
				for next < len(lines) && strings.TrimSpace(lines[next]) == "" {
					next++
				}
				if next < len(lines) {
					nextIndent, nextKind, _, nextIsList := parseListMarker(lines[next])
					if nextIsList && nextIndent == indent && nextKind == kind {
						i = next
						break
					}
					if nextIsList && nextIndent > indent {
						i = next
						continue
					}
				}
				i = next
				break
			}
			nextIndent, nextKind, _, nextIsList := parseListMarker(lines[i])
			if nextIsList {
				if nextIndent > indent {
					if depth < 2 {
						nestedHTML, next := renderList(lines, i, nextIndent, nextKind, chat, depth+1)
						out.WriteString(nestedHTML)
						i = next
					} else {
						_, _, nestedText, _ := parseListMarker(lines[i])
						out.WriteString("<br>")
						out.WriteString(renderInline(nestedText))
						i++
					}
					continue
				}
				break
			}
			leading := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
			if leading > indent {
				out.WriteString("<br>")
				out.WriteString(renderInline(strings.TrimSpace(lines[i])))
				i++
				continue
			}
			break
		}
		out.WriteString("</li>\n")
		if i >= len(lines) {
			break
		}
		nextIndent, nextKind, _, nextIsList := parseListMarker(lines[i])
		if !nextIsList || nextIndent != indent || nextKind != kind {
			break
		}
	}
	out.WriteString("</")
	out.WriteString(kind)
	out.WriteString(">\n")
	return out.String(), i
}

func parseTableDelimiter(line string) ([]string, bool) {
	cells := splitTableCells(line)
	if len(cells) == 0 {
		return nil, false
	}
	aligns := make([]string, len(cells))
	for i, cell := range cells {
		cell = strings.TrimSpace(cell)
		if !tableDelimiter.MatchString(cell) {
			return nil, false
		}
		switch {
		case strings.HasPrefix(cell, ":") && strings.HasSuffix(cell, ":"):
			aligns[i] = "md-align-center"
		case strings.HasSuffix(cell, ":"):
			aligns[i] = "md-align-right"
		default:
			aligns[i] = "md-align-left"
		}
	}
	return aligns, true
}

func splitTableCells(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, `\|`) {
		line = line[:len(line)-1]
	}
	var cells []string
	start := 0
	codeTicks := 0
	for i := 0; i < len(line); {
		switch line[i] {
		case '\\':
			if i+1 < len(line) {
				i += 2
				continue
			}
		case '`':
			j := i
			for j < len(line) && line[j] == '`' {
				j++
			}
			count := j - i
			switch codeTicks {
			case 0:
				codeTicks = count
			case count:
				codeTicks = 0
			}
			i = j
			continue
		case '|':
			if codeTicks == 0 {
				cells = append(cells, strings.TrimSpace(line[start:i]))
				start = i + 1
			}
		}
		i++
	}
	cells = append(cells, strings.TrimSpace(line[start:]))
	return cells
}

func renderTable(lines []string, start int, aligns []string) (string, int) {
	header := splitTableCells(lines[start])
	var out strings.Builder
	out.WriteString(`<div class="md-table-wrap"><table class="md-table"><thead><tr>`)
	for col, align := range aligns {
		cell := ""
		if col < len(header) {
			cell = header[col]
		}
		out.WriteString(`<th class="`)
		out.WriteString(align)
		out.WriteString(`">`)
		out.WriteString(renderInline(cell))
		out.WriteString("</th>")
	}
	out.WriteString("</tr></thead><tbody>\n")
	i := start + 2
	for i < len(lines) && strings.TrimSpace(lines[i]) != "" && strings.Contains(lines[i], "|") {
		cells := splitTableCells(lines[i])
		out.WriteString("<tr>")
		for col, align := range aligns {
			cell := ""
			if col < len(cells) {
				cell = cells[col]
			}
			out.WriteString(`<td class="`)
			out.WriteString(align)
			out.WriteString(`">`)
			out.WriteString(renderInline(cell))
			out.WriteString("</td>")
		}
		out.WriteString("</tr>\n")
		i++
	}
	out.WriteString("</tbody></table></div>\n")
	return out.String(), i
}

func renderInline(source string) string {
	var out strings.Builder
	for i := 0; i < len(source); {
		if source[i] == '\\' && i+1 < len(source) && strings.ContainsRune("*_`[]|\\", rune(source[i+1])) {
			out.WriteString(html.EscapeString(source[i+1 : i+2]))
			i += 2
			continue
		}
		if source[i] == '`' {
			ticks := countRun(source, i, '`')
			if end := findCodeEnd(source, i+ticks, ticks); end >= 0 {
				out.WriteString("<code>")
				code := strings.ReplaceAll(source[i+ticks:end], "\n", " ")
				if len(code) >= 2 && strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") && strings.TrimSpace(code) != "" {
					code = code[1 : len(code)-1]
				}
				out.WriteString(html.EscapeString(code))
				out.WriteString("</code>")
				i = end + ticks
				continue
			}
		}
		if source[i] == '[' {
			if label, href, end, ok := parseMarkdownLink(source, i); ok {
				if safeURL, external, valid := safeMarkdownURL(href); valid {
					out.WriteString(`<a href="`)
					out.WriteString(html.EscapeString(safeURL))
					out.WriteByte('"')
					if external {
						out.WriteString(` target="_blank" rel="noopener noreferrer"`)
					}
					out.WriteByte('>')
					out.WriteString(renderInline(label))
					out.WriteString("</a>")
				} else {
					out.WriteString(html.EscapeString(label))
				}
				i = end
				continue
			}
		}
		if strings.HasPrefix(source[i:], "***") {
			if canOpenDelimiter(source, i, 3, false) {
				if end := findDelimiter(source, i+3, "***", false); end > i+3 {
					out.WriteString("<strong><em>")
					out.WriteString(renderInline(source[i+3 : end]))
					out.WriteString("</em></strong>")
					i = end + 3
					continue
				}
			}
		}
		if strings.HasPrefix(source[i:], "~~") {
			if canOpenDelimiter(source, i, 2, false) {
				if end := findDelimiter(source, i+2, "~~", false); end > i+2 {
					out.WriteString("<del>")
					out.WriteString(renderInline(source[i+2 : end]))
					out.WriteString("</del>")
					i = end + 2
					continue
				}
			}
		}
		if strings.HasPrefix(source[i:], "**") || strings.HasPrefix(source[i:], "__") {
			delimiter := source[i : i+2]
			underscore := delimiter == "__"
			if canOpenDelimiter(source, i, 2, underscore) {
				if end := findDelimiter(source, i+2, delimiter, underscore); end > i+2 {
					out.WriteString("<strong>")
					out.WriteString(renderInline(source[i+2 : end]))
					out.WriteString("</strong>")
					i = end + 2
					continue
				}
			}
		}
		if source[i] == '*' || source[i] == '_' {
			delimiter := source[i : i+1]
			underscore := delimiter == "_"
			if canOpenDelimiter(source, i, 1, underscore) {
				if end := findDelimiter(source, i+1, delimiter, underscore); end > i+1 {
					out.WriteString("<em>")
					out.WriteString(renderInline(source[i+1 : end]))
					out.WriteString("</em>")
					i = end + 1
					continue
				}
			}
		}
		r, size := nextRune(source[i:])
		out.WriteString(html.EscapeString(string(r)))
		i += size
	}
	return out.String()
}

func nextRune(source string) (rune, int) {
	return utf8.DecodeRuneInString(source)
}

func countRun(source string, start int, char byte) int {
	i := start
	for i < len(source) && source[i] == char {
		i++
	}
	return i - start
}

func findCodeEnd(source string, start, ticks int) int {
	for i := start; i < len(source); {
		if source[i] == '`' {
			n := countRun(source, i, '`')
			if n == ticks {
				return i
			}
			i += n
			continue
		}
		i++
	}
	return -1
}

func findDelimiter(source string, start int, delimiter string, underscore bool) int {
	for i := start; i+len(delimiter) <= len(source); {
		if strings.HasPrefix(source[i:], delimiter) {
			inside, hasInside := runeBefore(source, i)
			after, hasAfter := runeAfter(source, i+len(delimiter))
			if hasInside && !unicode.IsSpace(inside) && (!underscore || !hasAfter || !isWordRune(after)) {
				return i
			}
			i += len(delimiter)
			continue
		}
		_, size := nextRune(source[i:])
		i += size
	}
	return -1
}

func canOpenDelimiter(source string, start, size int, underscore bool) bool {
	next, hasNext := runeAfter(source, start+size)
	if !hasNext || unicode.IsSpace(next) {
		return false
	}
	if !underscore {
		return true
	}
	before, hasBefore := runeBefore(source, start)
	return !hasBefore || !isWordRune(before)
}

func runeBefore(source string, index int) (rune, bool) {
	if index <= 0 {
		return 0, false
	}
	runes := []rune(source[:index])
	return runes[len(runes)-1], true
}

func runeAfter(source string, index int) (rune, bool) {
	if index >= len(source) {
		return 0, false
	}
	r, _ := nextRune(source[index:])
	return r, true
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func parseMarkdownLink(source string, start int) (label, href string, end int, ok bool) {
	closeBracket := strings.IndexByte(source[start+1:], ']')
	if closeBracket < 0 {
		return "", "", 0, false
	}
	closeLabel := start + 1 + closeBracket
	if closeLabel+1 >= len(source) || source[closeLabel+1] != '(' {
		return "", "", 0, false
	}
	urlStart := closeLabel + 2
	depth := 1
	for i := urlStart; i < len(source); i++ {
		switch source[i] {
		case '(':
			depth++
			if depth > 2 {
				return "", "", 0, false
			}
		case ')':
			depth--
			if depth == 0 {
				return source[start+1 : closeLabel], strings.TrimSpace(source[urlStart:i]), i + 1, true
			}
		}
	}
	return "", "", 0, false
}

func safeMarkdownURL(raw string) (string, bool, bool) {
	raw = strings.TrimSpace(raw)
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", false, false
		}
	}
	if strings.HasPrefix(raw, "//") {
		return "", false, false
	}
	if strings.HasPrefix(raw, "/") {
		if strings.Contains(raw, `\`) {
			return "", false, false
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
			return "", false, false
		}
		return raw, false, true
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" ||
		(!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		return "", false, false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	return u.String(), true, true
}
