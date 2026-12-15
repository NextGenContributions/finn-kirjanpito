package web

import (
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
		`<a href="https://www.vero.fi/en/" target="_blank" rel="noopener">Vero</a>`,
		"<ul>",
		"<li>First item</li>",
		"<ol>",
		"<li>Step one</li>",
		"<pre><code>Dr 1910  125.50",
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

func TestHelpArticlesSlugParityAndBodies(t *testing.T) {
	expected := []string{
		"deadlines-and-penalties",
		"double-entry",
		"getting-started",
		"glossary",
		"invoicing-rules",
		"receipts-and-retention",
		"reverse-charge",
		"start-here-for-founders",
		"vat-basics",
		"year-end",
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
			if !strings.Contains(rendered, "<h1>") || !strings.Contains(rendered, `target="_blank" rel="noopener"`) {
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
