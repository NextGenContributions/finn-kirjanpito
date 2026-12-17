package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

type pageTemplates struct {
	pages map[string]*template.Template
}

type navLink struct{ ID, Path, Label string }

type navGroup struct {
	Label string
	Links []navLink
}

var navigation = []navGroup{
	{"nav.group_books", []navLink{
		{"dashboard", "/", "nav.dashboard"},
		{"sales", "/sales", "nav.sales"},
		{"purchases", "/purchases", "nav.purchases"},
		{"journal", "/journal", "nav.journal"},
		{"bank", "/bank", "nav.bank"},
	}},
	{"nav.group_tax", []navLink{
		{"vat", "/vat", "nav.vat"},
		{"deadlines", "/deadlines", "nav.deadlines"},
		{"yearend", "/year-end", "nav.yearend"},
	}},
	{"nav.group_records", []navLink{
		{"contacts", "/contacts", "nav.contacts"},
		{"accounts", "/accounts", "nav.accounts"},
		{"reports", "/reports/trial-balance", "nav.reports"},
	}},
	{"nav.group_tools", []navLink{
		{"assistant", "/assistant", "nav.assistant_short"},
		{"help", "/help", "nav.help"},
		{"settings", "/settings", "nav.settings"},
	}},
}

func sidebarSection(active string) string {
	switch active {
	case "products":
		return "sales"
	case "assets", "accruals":
		return "yearend"
	default:
		return active
	}
}

func loadTemplates() (*pageTemplates, error) {
	funcs := template.FuncMap{
		"T":              i18n.T,
		"navGroups":      func() []navGroup { return navigation },
		"sidebarSection": sidebarSection,
		"TArgs": func(lang, key string, args []any) string {
			return i18n.T(lang, key, args...)
		},
		"dict": func(kv ...any) map[string]any {
			m := make(map[string]any, len(kv)/2)
			for i := 0; i+1 < len(kv); i += 2 {
				if k, ok := kv[i].(string); ok {
					m[k] = kv[i+1]
				}
			}
			return m
		},
		"ShortHash": func(h string) string {
			if len(h) > 12 {
				return h[:12]
			}
			return h
		},
		"FormatEUR":     money.FormatEUR,
		"FormatAmount":  money.FormatAmount,
		"FormatQty":     invoicing.FormatQtyMilli,
		"FormatVATRate": formatVATRate,
		"RateValidOn":   rateValidOn,
		"FormatPct":     formatPctBP,
		"VATCodeKey":    vatCodeKey,
		"PrintNoteKey":  printNoteKey,
		"DerefInt64": func(p *int64) int64 {
			if p == nil {
				return 0
			}
			return *p
		},
		"int64": func(v int) int64 { return int64(v) },
		"EqInt64Ptr": func(p *int64, v int64) bool {
			return p != nil && *p == v
		},
		"otherLang": func(lang string) string {
			if i18n.Normalize(lang) == i18n.LangFI {
				return i18n.LangEN
			}
			return i18n.LangFI
		},
	}

	layoutBytes, err := fs.ReadFile(embeddedFS, "templates/layout.html")
	if err != nil {
		return nil, err
	}

	pageNames := []string{
		"login.html",
		"setup.html",
		"dashboard.html",
		"accounts.html",
		"account_edit.html",
		"products.html",
		"opening.html",
		"contacts.html",
		"sales_list.html",
		"sales_form.html",
		"sales_detail.html",
		"sales_print.html",
		"credit_note_detail.html",
		"purchases_list.html",
		"purchases_form.html",
		"purchases_import.html",
		"purchases_detail.html",
		"journal_list.html",
		"journal_new.html",
		"journal_detail.html",
		"vat_list.html",
		"vat_detail.html",
		"eu_sales_list.html",
		"eu_sales_detail.html",
		"bank_list.html",
		"bank_preview.html",
		"bank_allocate.html",
		"report_trial_balance.html",
		"report_income_statement.html",
		"report_balance_sheet.html",
		"report_monthly_pl.html",
		"yearend.html",
		"assets.html",
		"accruals.html",
		"yearend_pack_print.html",
		"balance_specification.html",
		"income_tax.html",
		"year_archives.html",
		"deadlines.html",
		"help_index.html",
		"help_article.html",
		"settings.html",
		"assistant.html",
		"settings_assistant.html",
		"settings_tokens.html",
		"settings_locks.html",
		"settings_retention.html",
		"settings_backup.html",
		"settings_audit.html",
	}

	partialBytes, err := fs.ReadFile(embeddedFS, "templates/partials.html")
	if err != nil {
		return nil, err
	}

	pages := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		pageBytes, err := fs.ReadFile(embeddedFS, "templates/"+name)
		if err != nil {
			return nil, fmt.Errorf("read template %s: %w", name, err)
		}
		tmpl, err := template.New("layout.html").Funcs(funcs).Parse(string(layoutBytes))
		if err != nil {
			return nil, fmt.Errorf("parse layout for %s: %w", name, err)
		}
		if _, err := tmpl.Parse(string(partialBytes)); err != nil {
			return nil, fmt.Errorf("parse partials for %s: %w", name, err)
		}
		if _, err := tmpl.ParseFS(embeddedFS, "templates/defaults_fields.html", "templates/sales_lines.html"); err != nil {
			return nil, fmt.Errorf("parse default fields for %s: %w", name, err)
		}
		if _, err := tmpl.Parse(string(pageBytes)); err != nil {
			return nil, fmt.Errorf("parse template %s: %w", name, err)
		}
		pages[name] = tmpl
	}

	return &pageTemplates{pages: pages}, nil
}

type baseView struct {
	Lang             string
	Theme            string
	DefaultVATBP     int
	PageContext      agent.PageContext
	PageContextJSON  string
	ChatI18nJSON     string
	TitleKey         string
	Version          string
	CSRFToken        string
	Authenticated    bool
	IsAdmin          bool
	AssistantEnabled bool
	IsPrint          bool
	UserName         string
	UserRole         string
	ActiveNav        string
	CurrentPath      string
	ErrorMsg         string
}

func (v baseView) IsCurrentPage(path string) bool {
	current, _, _ := strings.Cut(v.CurrentPath, "?")
	return current == path
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	tmpl, ok := s.templates.pages[name]
	if !ok {
		slog.Error("unknown template", "template", name)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	templateName := "layout.html"
	fragment := r.Header.Get("X-FK-Fragment") == "main"
	if fragment {
		templateName = "main-fragment"
	}
	if err := tmpl.ExecuteTemplate(&buf, templateName, data); err != nil {
		slog.Error("render template failed", "template", name, "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if fragment {
		page := pageContextForRequest(r, i18n.DetectLang(r), "")
		if carrier, ok := data.(interface {
			fragmentPageContext() agent.PageContext
		}); ok {
			page = carrier.fragmentPageContext()
		}
		contextJSON, err := json.Marshal(page)
		if err != nil {
			slog.Error("encode fragment page context", "error", err)
			http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-FK-Page-Context", base64.RawURLEncoding.EncodeToString(contextJSON))
		w.Header().Set("X-FK-Page-Resource", page.Resource)
	}
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func pageContextForRequest(r *http.Request, lang, title string) agent.PageContext {
	path := r.URL.Path
	resource := "dashboard"
	switch {
	case strings.HasPrefix(path, "/sales"), strings.HasPrefix(path, "/credit-notes"):
		resource = "sales"
	case strings.HasPrefix(path, "/purchases"):
		resource = "purchases"
	case strings.HasPrefix(path, "/journal"):
		resource = "journal"
	case strings.HasPrefix(path, "/vat"):
		resource = "vat"
	case strings.HasPrefix(path, "/bank"):
		resource = "bank"
	case strings.HasPrefix(path, "/accounts"):
		resource = "accounts"
	case strings.HasPrefix(path, "/products"):
		resource = "products"
	case strings.HasPrefix(path, "/contacts"):
		resource = "contacts"
	case strings.HasPrefix(path, "/reports"):
		resource = "reports"
	case strings.HasPrefix(path, "/year-end"):
		resource = "yearend"
	case strings.HasPrefix(path, "/deadlines"):
		resource = "deadlines"
	case strings.HasPrefix(path, "/help"), path == "/glossary":
		resource = "help"
	case strings.HasPrefix(path, "/settings"):
		resource = "settings"
	case strings.HasPrefix(path, "/assistant"):
		resource = "assistant"
	}
	if title == "" {
		titleKey := map[string]string{
			"dashboard": "dashboard.title", "sales": "sales.title", "purchases": "purchases.title",
			"journal": "journal.title", "vat": "vat.title", "bank": "bank.title",
			"accounts": "accounts.title", "products": "products.title", "contacts": "contacts.title", "yearend": "yearend.title",
			"deadlines": "deadlines.title", "help": "help.title", "settings": "settings.title",
			"assistant": "assistant.title",
		}[resource]
		if strings.HasPrefix(path, "/reports/income-statement") {
			titleKey = "reports.is_title"
		} else if strings.HasPrefix(path, "/reports/balance-sheet") {
			titleKey = "reports.bs_title"
		} else if strings.HasPrefix(path, "/reports/monthly-pl") {
			titleKey = "reports.monthly_title"
		} else if strings.HasPrefix(path, "/reports") {
			titleKey = "reports.tb_title"
		}
		if titleKey != "" {
			title = i18n.T(lang, titleKey)
		} else {
			title = path
		}
	}
	page := agent.PageContext{
		Route: r.URL.RequestURI(), Title: title, Resource: resource,
		Summary: title + " (" + path + ")",
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i := 1; i < len(parts); i++ {
		if resource == "vat" || resource == "yearend" {
			break
		}
		if id, err := strconv.ParseInt(parts[i], 10, 64); err == nil && id > 0 {
			page.EntityID = &id
			break
		}
	}
	switch {
	case resource == "vat" && len(parts) > 1:
		page.Period = parts[1]
	case resource == "yearend" && len(parts) > 1 && len(parts[1]) == 4:
		page.Period = parts[1]
	}
	if utf8.RuneCountInString(page.Summary) > 300 {
		page.Summary = string([]rune(page.Summary)[:300])
	}
	return page
}

func setPageContextSummary(view *baseView, summary string) {
	if view == nil {
		return
	}
	if utf8.RuneCountInString(summary) > 300 {
		summary = string([]rune(summary)[:300])
	}
	view.PageContext.Summary = summary
	encoded, err := json.Marshal(view.PageContext)
	if err != nil {
		slog.Error("encode page context summary", "error", err)
		return
	}
	view.PageContextJSON = string(encoded)
}

var chatI18nKeys = []string{
	"assistant.working", "assistant.tool_used_one", "assistant.tool_used_many",
	"assistant.tool_running_suffix", "assistant.tool_failed_suffix", "assistant.tool_args_label",
	"assistant.tool_result_label", "assistant.tool_cancelled", "assistant.turn_aborted",
	"assistant.turn_max_iterations", "assistant.stream_stalled", "assistant.stream_interrupted",
	"assistant.stream_timeout", "assistant.copy", "assistant.copied", "assistant.jump_latest",
	"assistant.shortcut_hint", "assistant.resize_hint", "assistant.empty_subtitle",
	"assistant.prompt_example_1", "assistant.prompt_example_2", "assistant.prompt_example_3",
	"assistant.loading", "assistant.remove_attachment", "assistant.dismiss", "assistant.welcome",
	"assistant.no_conversations", "assistant.library_empty",
	"assistant.retry", "assistant.confirm", "assistant.confirmation_pending", "assistant.open_result",
}

func chatI18nJSON(lang string) string {
	translations := make(map[string]string, len(chatI18nKeys))
	for _, key := range chatI18nKeys {
		translations[key] = i18n.T(lang, key)
	}
	encoded, err := json.Marshal(translations)
	if err != nil {
		slog.Error("encode chat translations", "error", err)
		return "{}"
	}
	return string(encoded)
}

func (v baseView) fragmentPageContext() agent.PageContext {
	return v.PageContext
}
