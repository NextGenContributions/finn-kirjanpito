package web

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

func TestRedesignedNavigation(t *testing.T) {
	pages, err := loadTemplates()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		view baseView
		want []string
		hide []string
	}{
		{
			name: "English admin on filtered sales",
			view: baseView{Lang: "en", Authenticated: true, IsAdmin: true, ActiveNav: "sales", CurrentPath: "/sales?status=sent"},
			want: []string{`href="/sales" class="nav-link is-active" aria-current="page"`, `name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover"`, `data-nav-toggle aria-expanded="false" aria-controls="primary-nav"`, `data-nav-drawer`, `href="/assistant"`, `href="/products"`, `href="#main-content"`},
		},
		{
			name: "Finnish member with assistant disabled",
			view: baseView{Lang: "fi", Authenticated: true, ActiveNav: "sales", CurrentPath: "/sales/new"},
			want: []string{`href="/sales" class="nav-link is-active" aria-current="location"`, `>Kirjanpito</p>`, `>Verot ja tilinpäätös</p>`, `action="/logout"`},
			hide: []string{`href="/assistant"`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			html := renderUI(t, pages, "sales_list.html", "layout.html", salesListView{baseView: tc.view}, tc.want...)
			for _, unwanted := range tc.hide {
				if strings.Contains(html, unwanted) {
					t.Errorf("rendered unexpected %q", unwanted)
				}
			}
			if strings.Count(html, `id="primary-nav"`) != 1 {
				t.Error("desktop and mobile should share one primary navigation")
			}
		})
	}
}

func TestMobileLayoutRenderCSP(t *testing.T) {
	pages, err := loadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	externalScript := regexp.MustCompile(`(?i)<script\s+src="/static/[^"]+\.js"(?:\s+defer)?\s*>\s*</script>`)
	inline := regexp.MustCompile(`(?i)\s(?:style|on[a-z]+)\s*=|<(?:style|script)\b`)
	for _, authenticated := range []bool{false, true} {
		view := salesListView{baseView: baseView{Lang: "en", Authenticated: authenticated, AssistantEnabled: true}}
		html := renderUI(t, pages, "sales_list.html", "layout.html", view,
			`name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover"`)
		if authenticated && (!strings.Contains(html, `data-nav-toggle aria-expanded="false"`) || !strings.Contains(html, `data-nav-drawer`)) {
			t.Error("authenticated mobile navigation hooks are missing")
		}
		if match := inline.FindString(externalScript.ReplaceAllString(html, "")); match != "" {
			t.Errorf("rendered inline style or script: %s", match)
		}
	}
}

func TestRedesignedDashboardVATAndSettingsFragments(t *testing.T) {
	pages, err := loadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	base := baseView{Lang: "en", IsAdmin: true}
	dashboard := renderUI(t, pages, "dashboard.html", "main-fragment", dashboardView{
		baseView:     base,
		OverdueCount: 2,
		VATOverdue:   1,
		VATAttention: []attentionItem{
			{TextKey: "dashboard.att_vat_unfiled", Arg1: "2026-01", Arg2: "2026-03-12", Href: "/vat/2026-01", IsError: true},
			{TextKey: "dashboard.att_vat_unfiled", Arg1: "2026-02", Arg2: "2026-04-12", Href: "/vat/2026-02"},
		},
	}, `<details class="attention-group">`, `VAT periods to review: 2`, `1 overdue`, `href="/vat/2026-01"`, `href="/vat/2026-02"`)
	if strings.Index(dashboard, `class="attention-group"`) > strings.Index(dashboard, `class="checklist"`) {
		t.Error("attention should come before the checklist")
	}

	renderUI(t, pages, "vat_list.html", "main-fragment", vatListView{
		baseView:      base,
		VATRegistered: true,
		VATPeriodKey:  "setup.vat_period_monthly",
		Summaries:     []vat.ReturnSummary{{Status: vat.StatusReady}},
		Totals:        []vat.StatusTotal{{Status: vat.StatusReady, Count: 1, NetPayableCents: 500}},
	}, `href="/help/vat-basics"`, `id="vat-status-totals"`, `data-status="ready" data-count="1" data-cents="500"`, `class="table-wrap ledger-table" tabindex="0"`)

	settings := renderUI(t, pages, "settings.html", "main-fragment", settingsView{baseView: base, IsAdmin: true},
		`href="/settings#company"`, `id="company"`, `href="/settings#users"`, `id="users"`, `href="/settings/backup"`)
	for _, href := range []string{`href="/settings/assistant"`, `href="/settings/tokens"`} {
		if strings.Count(settings, href) != 1 {
			t.Errorf("settings should contain exactly one %s", href)
		}
	}
}

func renderUI(t *testing.T, pages *pageTemplates, page, name string, data any, want ...string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := pages.pages[page].ExecuteTemplate(&buf, name, data); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, snippet := range want {
		if !strings.Contains(html, snippet) {
			t.Errorf("%s missing %q", page, snippet)
		}
	}
	return html
}
