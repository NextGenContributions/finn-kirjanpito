package web

import (
	"encoding/json"
	"io/fs"
	"sort"
	"strings"
	"testing"
)

func TestRenderMarkdown(t *testing.T) {
	src := "# Heading 1\n\n## Subheading\n\nParagraph with **bold** text, `inline_code`, and [Vero](https://www.vero.fi/en/).\n\n- First item\n- Second **bold** item\n\n1. Step one\n2. Step two\n\n```\nDr 1910  125.50\nCr 4000  100.00\n```\n\nUnsafe <script>alert(1)</script> and [bad](javascript:alert(1)).\n"
	got := string(RenderMarkdown(src))
	checks := []string{
		"<h1>Heading 1</h1>",
		"<h2>Subheading</h2>",
		"<strong>bold</strong>",
		"<code>inline_code</code>",
		`<a href="https://www.vero.fi/en/" target="_blank" rel="noopener noreferrer">Vero</a>`,
		"<ul>",
		"<li>First item</li>",
		"<ol>",
		"<li>Step one</li>",
		`<div class="md-code-wrap"><pre><code>Dr 1910  125.50`,
		"&lt;script&gt;alert(1)&lt;/script&gt;",
	}
	for _, want := range checks {
		if !strings.Contains(got, want) {
			t.Errorf("RenderMarkdown output missing %q\nGot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<script>") || strings.Contains(got, "javascript:") {
		t.Fatalf("RenderMarkdown emitted unsafe HTML or javascript URL:\n%s", got)
	}
}

func TestChatI18nJSONContainsFinnishChatCopy(t *testing.T) {
	var translations map[string]string
	if err := json.Unmarshal([]byte(chatI18nJSON("fi")), &translations); err != nil {
		t.Fatal(err)
	}
	if translations["assistant.working"] != "Avustaja työskentelee…" ||
		translations["assistant.prompt_example_3"] != "Miten kirjaan käännetyn verovelvollisuuden SaaS-laskun?" ||
		len(translations) != len(chatI18nKeys) {
		t.Fatalf("unexpected Finnish chat translations: %+v", translations)
	}
}

func TestHelpArticlesSlugParityAndBodies(t *testing.T) {
	expected := []string{
		"deadlines-and-penalties", "double-entry", "getting-started", "glossary", "income-tax",
		"invoice-import", "invoicing-rules", "opening-balances", "payment-references", "receipts-and-retention", "reverse-charge", "start-here-for-founders",
		"vat-basics", "year-archive", "year-end",
	}
	readSlugs := func(lang string) []string {
		entries, err := fs.ReadDir(embeddedFS, "help/"+lang)
		if err != nil {
			t.Fatalf("read help/%s: %v", lang, err)
		}
		var slugs []string
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			slug := strings.TrimSuffix(e.Name(), ".md")
			slugs = append(slugs, slug)
			raw, readErr := fs.ReadFile(embeddedFS, "help/"+lang+"/"+e.Name())
			if readErr != nil {
				t.Fatalf("read %s/%s: %v", lang, e.Name(), readErr)
			}
			body := strings.TrimSpace(string(raw))
			if body == "" {
				t.Errorf("%s/%s has empty body", lang, e.Name())
			}
			words := len(strings.Fields(body))
			if words < 250 || words > 600 {
				t.Errorf("%s/%s word count = %d, want 250..600", lang, e.Name(), words)
			}
			rendered := string(RenderMarkdown(body))
			if !strings.Contains(rendered, "<h1>") || !strings.Contains(rendered, `target="_blank" rel="noopener noreferrer"`) {
				t.Errorf("%s/%s rendered markdown missing heading or authority links", lang, e.Name())
			}
		}
		sort.Strings(slugs)
		return slugs
	}

	enSlugs := readSlugs("en")
	fiSlugs := readSlugs("fi")
	if len(enSlugs) != len(expected) {
		t.Fatalf("en slugs = %v, want %v", enSlugs, expected)
	}
	for i := range expected {
		if enSlugs[i] != expected[i] {
			t.Errorf("en[%d] = %q, want %q", i, enSlugs[i], expected[i])
		}
		if i >= len(fiSlugs) || fiSlugs[i] != enSlugs[i] {
			t.Errorf("fi slugs %v do not match en slugs %v", fiSlugs, enSlugs)
			break
		}
	}
}

func TestRenderChatMarkdownTablesListsAndCode(t *testing.T) {
	src := "# Summary\n\n| Name | Center | Amount |\n|:---|:---:|---:|\n| `a|b` | Finnish äiti | 12 |\n| short | value |\n\n- Parent\n  1. Nested one\n  2. Nested two\n    - Third level\n\n```json\n{\"message\":\"ääkköset <tag>\"}\n```\n\nFirst line\nsecond line"
	got := string(RenderChatMarkdown(src))
	for _, want := range []string{
		"<h3>Summary</h3>",
		`<div class="md-table-wrap"><table class="md-table">`,
		`<th class="md-align-left">Name</th>`,
		`<th class="md-align-center">Center</th>`,
		`<th class="md-align-right">Amount</th>`,
		"<code>a|b</code>",
		`<td class="md-align-right"></td>`,
		"<ul>",
		"<ol>",
		"ääkköset &lt;tag&gt;",
		`<div class="md-code-wrap" data-code-lang="json">`,
		"First line<br>\nsecond line",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderChatMarkdown missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, `style=`) || strings.Contains(got, "<h1>") {
		t.Fatalf("chat renderer emitted forbidden attribute or page-level heading:\n%s", got)
	}
}

func TestRenderMarkdownHostileInputAndSafeLinks(t *testing.T) {
	src := `<script>alert(1)</script> <img src=x onerror=alert(1)> <svg onload=alert(1)>` +
		"\n\n[x](javascript:alert(1)) [x](data:text/html,<script>alert(1)</script>) " +
		"[x](vbscript:msgbox(1)) [x](//evil.test/phish) [x](https://a.test\" onmouseover=\"alert(1))" +
		" [local](/sales/42) [secure](https://example.test/a_(b))"
	got := string(RenderMarkdown(src))
	for _, forbidden := range []string{"<script>", "<img ", "<svg ", "javascript:", "data:", "vbscript:", ` onmouseover="`, "style="} {
		if strings.Contains(strings.ToLower(got), forbidden) {
			t.Errorf("hostile markdown emitted %q:\n%s", forbidden, got)
		}
	}

	if strings.Contains(got, `<a href="/sales/42" target=`) ||
		!strings.Contains(got, `<a href="/sales/42">local</a>`) ||
		!strings.Contains(got, `rel="noopener noreferrer">secure</a>`) {
		t.Fatalf("safe links rendered incorrectly:\n%s", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") || !strings.Contains(got, "&lt;img") {
		t.Fatalf("raw HTML was not escaped:\n%s", got)
	}
}

func TestRenderMarkdownInlineAndBlockGrammar(t *testing.T) {
	src := "***bold italic*** **strong** __also strong__ *italic* _also italic_ ~~removed~~\n\n" +
		"`<code>&` and vat_rate_bp, 2026_01\n\n> Quoted **text**\n>\n> - Quoted item\n\n---\n\nHard break  \nnext line"
	got := string(RenderChatMarkdown(src))
	for _, want := range []string{
		"<strong><em>bold italic</em></strong>",
		"<strong>strong</strong>",
		"<strong>also strong</strong>",
		"<em>italic</em>",
		"<em>also italic</em>",
		"<del>removed</del>",
		"<code>&lt;code&gt;&amp;</code>",
		"vat_rate_bp, 2026_01",
		"<blockquote>",
		"<li>Quoted item</li>",
		"<hr>",
		"Hard break<br>\nnext line",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markdown output missing %q:\n%s", want, got)
		}
	}
}
