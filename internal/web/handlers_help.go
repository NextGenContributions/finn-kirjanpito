package web

import (
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

type helpArticleMeta struct {
	Slug       string
	TitleKey   string
	SummaryKey string
}

var helpArticlesOrder = []helpArticleMeta{
	{Slug: "start-here-for-founders", TitleKey: "help.art_start_here_title", SummaryKey: "help.art_start_here_desc"},
	{Slug: "getting-started", TitleKey: "help.art_getting_started_title", SummaryKey: "help.art_getting_started_desc"},
	{Slug: "double-entry", TitleKey: "help.art_double_entry_title", SummaryKey: "help.art_double_entry_desc"},
	{Slug: "vat-basics", TitleKey: "help.art_vat_basics_title", SummaryKey: "help.art_vat_basics_desc"},
	{Slug: "reverse-charge", TitleKey: "help.art_reverse_charge_title", SummaryKey: "help.art_reverse_charge_desc"},
	{Slug: "invoicing-rules", TitleKey: "help.art_invoicing_rules_title", SummaryKey: "help.art_invoicing_rules_desc"},
	{Slug: "payment-references", TitleKey: "help.art_payment_references_title", SummaryKey: "help.art_payment_references_desc"},
	{Slug: "receipts-and-retention", TitleKey: "help.art_receipts_title", SummaryKey: "help.art_receipts_desc"},
	{Slug: "invoice-import", TitleKey: "help.art_invoice_import_title", SummaryKey: "help.art_invoice_import_desc"},
	{Slug: "year-archive", TitleKey: "help.art_year_archive_title", SummaryKey: "help.art_year_archive_desc"},
	{Slug: "opening-balances", TitleKey: "help.art_opening_title", SummaryKey: "help.art_opening_desc"},
	{Slug: "year-end", TitleKey: "help.art_year_end_title", SummaryKey: "help.art_year_end_desc"},
	{Slug: "income-tax", TitleKey: "help.art_income_tax_title", SummaryKey: "help.art_income_tax_desc"},
	{Slug: "deadlines-and-penalties", TitleKey: "help.art_deadlines_title", SummaryKey: "help.art_deadlines_desc"},
	{Slug: "glossary", TitleKey: "help.art_glossary_title", SummaryKey: "help.art_glossary_desc"},
}

type helpIndexView struct {
	baseView
	Articles []helpArticleMeta
}

type helpArticleView struct {
	baseView
	Article  helpArticleMeta
	BodyHTML template.HTML
	Articles []helpArticleMeta
}

func (s *Server) handleHelpIndex(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "help_index.html", helpIndexView{
		baseView: s.newBaseView(r, "help.title", "help"),
		Articles: helpArticlesOrder,
	})
}

func (s *Server) handleHelpArticle(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	s.serveHelpSlug(w, r, slug)
}

func (s *Server) handleGlossary(w http.ResponseWriter, r *http.Request) {
	s.serveHelpSlug(w, r, "glossary")
}

func (s *Server) serveHelpSlug(w http.ResponseWriter, r *http.Request, slug string) {
	meta, ok := findHelpMeta(slug)
	if !ok {
		http.NotFound(w, r)
		return
	}
	lang := i18n.Normalize(i18n.DetectLang(r))
	mdPath := path.Join("help", lang, slug+".md")
	raw, err := fs.ReadFile(embeddedFS, mdPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.render(w, r, http.StatusOK, "help_article.html", helpArticleView{
		baseView: s.newBaseView(r, meta.TitleKey, "help"),
		Article:  meta,
		BodyHTML: RenderMarkdown(string(raw)),
		Articles: helpArticlesOrder,
	})
}

func findHelpMeta(slug string) (helpArticleMeta, bool) {
	for _, a := range helpArticlesOrder {
		if a.Slug == slug {
			return a, true
		}
	}
	return helpArticleMeta{}, false
}
