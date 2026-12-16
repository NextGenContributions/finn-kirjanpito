package invoicing

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

//go:embed document.html
var documentFS embed.FS

// documentCSS styles the standalone archived copy. The in-app print page uses
// the same class names from the application stylesheet.
const documentCSS = `:root{color-scheme:light}
body{margin:0;padding:24px;font:14px/1.45 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;color:#111827;background:#fff}
.print-sheet{max-width:860px;margin:0 auto}
.print-header{display:flex;justify-content:space-between;gap:24px;flex-wrap:wrap;border-bottom:2px solid #111827;padding-bottom:16px;margin-bottom:20px}
.page-title{margin:0 0 4px;font-size:22px}
.page-subtitle{margin:0;color:#4b5563}
.section-title{margin:0 0 6px;font-size:15px}
.stack-sm>*+*{margin-top:4px}
dl{margin:0}
.print-parties{display:grid;grid-template-columns:1fr 1fr;gap:24px;margin-bottom:24px}
.data-table{width:100%;border-collapse:collapse;margin-bottom:16px}
.data-table th,.data-table td{padding:6px 8px;border-bottom:1px solid #d5dce4;text-align:left;vertical-align:top}
.data-table th{font-size:12px;text-transform:uppercase;color:#4b5563;background:#f0f3f7}
.num{text-align:right;white-space:nowrap;font-variant-numeric:tabular-nums}
.totals-bar{display:flex;justify-content:flex-end;gap:20px;padding:12px 16px;background:#f0f3f7;margin-bottom:16px}
.totals-item{display:flex;flex-direction:column;align-items:flex-end}
.totals-label{font-size:12px;color:#4b5563}
.totals-val{font-weight:700}
.why-box{margin:0 0 12px;padding:8px 12px;background:#f0f3f7;font-size:13px}
.field-hint{font-size:12px;color:#4b5563}
.doc-banner{padding:8px 12px;border:2px solid #92400e;color:#92400e;font-weight:700}
@media print{body{padding:0}}`

var documentTemplate = template.Must(template.New("document.html").Funcs(template.FuncMap{
	"T": func(key string, args ...any) string { return i18n.T(DocumentLang, key, args...) },
	"EUR": func(cents int64) string {
		return money.FormatEUR(cents, DocumentLang)
	},
	"Qty": func(q int64) string { return FormatQtyMilli(q, DocumentLang) },
	"Rate": func(bp int) string {
		return strings.Replace(tax.FormatRatePct(bp), ".", ",", 1)
	},
}).ParseFS(documentFS, "document.html"))

type documentView struct {
	DocumentSnapshot
	CSS template.CSS
}

// RenderDocument renders a snapshot as a standalone HTML document. Output is
// deterministic for a given snapshot and RenderVersion.
func RenderDocument(s DocumentSnapshot) ([]byte, error) {
	var buf bytes.Buffer
	if err := documentTemplate.ExecuteTemplate(&buf, "document", documentView{DocumentSnapshot: s, CSS: template.CSS(documentCSS)}); err != nil {
		return nil, fmt.Errorf("render issued document: %w", err)
	}
	return buf.Bytes(), nil
}

// RenderDocumentBody renders only the document sheet for embedding in a page,
// e.g. a draft preview that has no stored copy.
func RenderDocumentBody(s DocumentSnapshot) (template.HTML, error) {
	var buf bytes.Buffer
	if err := documentTemplate.ExecuteTemplate(&buf, "sheet", s); err != nil {
		return "", fmt.Errorf("render document sheet: %w", err)
	}
	// The sheet comes from html/template, which escapes every snapshot value.
	return template.HTML(buf.String()), nil
}
