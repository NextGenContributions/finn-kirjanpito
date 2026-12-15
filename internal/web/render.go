package web

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

type pageTemplates struct {
	pages map[string]*template.Template
}

func loadTemplates() (*pageTemplates, error) {
	funcs := template.FuncMap{
		"T":            i18n.T,
		"FormatEUR":    money.FormatEUR,
		"FormatAmount": money.FormatAmount,
		"FormatQty":    invoicing.FormatQtyMilli,
		"FormatVATRate": func(bp int, lang string) string {
			switch bp {
			case 2550:
				if lang == i18n.LangFI {
					return "25,5 %"
				}
				return "25.5 %"
			case 1350:
				if lang == i18n.LangFI {
					return "13,5 %"
				}
				return "13.5 %"
			case 1400:
				return "14 %"
			case 1000:
				return "10 %"
			default:
				return "0 %"
			}
		},
		"DerefInt64": func(p *int64) int64 {
			if p == nil {
				return 0
			}
			return *p
		},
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
		"contacts.html",
		"sales_list.html",
		"sales_form.html",
		"sales_detail.html",
		"sales_print.html",
		"purchases_list.html",
		"purchases_form.html",
		"purchases_detail.html",
		"journal_list.html",
		"journal_new.html",
		"journal_detail.html",
		"vat_list.html",
		"vat_detail.html",
		"bank_list.html",
		"bank_preview.html",
		"report_trial_balance.html",
		"report_income_statement.html",
		"report_balance_sheet.html",
		"report_monthly_pl.html",
		"yearend.html",
		"yearend_pack_print.html",
		"deadlines.html",
		"help_index.html",
		"help_article.html",
		"settings.html",
		"settings_locks.html",
		"settings_retention.html",
		"settings_backup.html",
		"settings_audit.html",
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
		if _, err := tmpl.Parse(string(pageBytes)); err != nil {
			return nil, fmt.Errorf("parse template %s: %w", name, err)
		}
		pages[name] = tmpl
	}

	return &pageTemplates{pages: pages}, nil
}

type baseView struct {
	Lang          string
	TitleKey      string
	Version       string
	CSRFToken     string
	Authenticated bool
	UserName      string
	UserRole      string
	ActiveNav     string
	CurrentPath   string
	ErrorMsg      string
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	tmpl, ok := s.templates.pages[name]
	if !ok {
		slog.Error("unknown template", "template", name)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		slog.Error("render template failed", "template", name, "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}
