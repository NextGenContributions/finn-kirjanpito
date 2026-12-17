package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files/pdftest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

var importWebLines = []string{
	"Esimerkki Tarvike Oy", "Y-tunnus 2345678-0", "Laskun numero\t2026-117", "Laskun päivämäärä\t15.01.2026",
	"Eräpäivä\t29.01.2026", "Asiakas", "Import Oy", "Veroton yhteensä\t100,00 €", "ALV 25,5 %\t25,50 €",
	"Maksettava yhteensä\t125,50 €", "IBAN\tFI21 1234 5600 0007 85",
}

func importTestServer(t *testing.T) (*Server, archiveUser, int64) {
	t.Helper()
	s, db := newTestServer(t)
	execBooksFixture(t, db, `INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, created_at, onboarded_at)
		VALUES (1, 'Import Oy', '1234567-1', 'FI12345671', 1, 'quarterly', 1, '2026-01-01', '2026-01-01')`)
	u := archiveSession(t, s, "import@example.com", "admin")
	var id int64
	if err := db.QueryRow(`SELECT id FROM users WHERE email='import@example.com'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return s, u, id
}

func importUpload(t *testing.T, s *Server, u archiveUser, name string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf_token", u.csrf)
	part, err := mw.CreateFormFile("invoice", name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	return archiveRequest(s, u, http.MethodPost, "/purchases/import", mw.FormDataContentType(), &body)
}

func TestPurchaseImportWebFlow(t *testing.T) {
	s, u, userID := importTestServer(t)
	if w := archiveRequest(s, u, http.MethodGet, "/purchases", "", nil); !strings.Contains(w.Body.String(), `href="/purchases/import"`) {
		t.Fatalf("list lacks import action: %d", w.Code)
	}
	if w := archiveRequest(s, u, http.MethodGet, "/purchases/import", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `name="invoice"`) {
		t.Fatalf("upload form: %d", w.Code)
	}
	pdf := pdftest.TextPDF(pdftest.Options{Compress: true}, importWebLines...)
	w := importUpload(t, s, u, "invoice.pdf", pdf)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/purchase-imports/") {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	reviewPath := w.Header().Get("Location")
	var draftID int64
	if _, err := fmt.Sscanf(reviewPath, "/purchase-imports/%d", &draftID); err != nil {
		t.Fatal(err)
	}
	page := archiveRequest(s, u, http.MethodGet, reviewPath, "", nil).Body.String()
	assertCleanHTML(t, reviewPath, page)
	for _, want := range []string{"Maksettava yhteensä 125,50 €", `value="125.50"`, `value="2026-01-29"`, `name="field_supplier_name" value="Esimerkki Tarvike Oy"`, "p1:l"} {
		if !strings.Contains(page, want) {
			t.Fatalf("review page lacks %q", want)
		}
	}
	var posted int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM purchase_invoices`).Scan(&posted); err != nil || posted != 0 {
		t.Fatalf("import posted: %d %v", posted, err)
	}

	// Web and tool agree: the same file read through MCP on another book proposes the same fields.
	webImport, err := invoicing.GetPurchaseImport(t.Context(), s.db, draftID, userID)
	if err != nil {
		t.Fatal(err)
	}
	other, _, otherID := importTestServer(t)
	cc := tools.CallContext{DB: other.db, FileStore: other.fileStore, Scope: "write", User: auth.User{ID: otherID, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp"}, Confirmed: true}
	res := tools.NewRegistry().Execute(t.Context(), cc, "purchase_import_extract",
		json.RawMessage(fmt.Sprintf(`{"filename":"invoice.pdf","content_base64":%q}`, base64.StdEncoding.EncodeToString(pdf))))
	if res.IsError {
		t.Fatalf("tool extract: %+v", res)
	}
	for _, f := range res.Data.(map[string]any)["fields"].([]map[string]any) {
		web := webImport.Field(f["field"].(string))
		if f["value"] != web.ExtractedValue || f["confidence"] != web.Confidence || f["snippet"] != web.Snippet || f["location"] != web.Location {
			t.Fatalf("web and tool disagree on %v: %+v vs %+v", f["field"], f, web)
		}
	}

	// Re-uploading the same file is refused and points to the existing draft.
	if dup := importUpload(t, s, u, "again.pdf", pdf); dup.Code != http.StatusUnprocessableEntity || !strings.Contains(dup.Body.String(), fmt.Sprintf("/purchases/new?draft_id=%d", draftID)) {
		t.Fatalf("duplicate file: %d", w.Code)
	}

	form := url.Values{"csrf_token": {u.csrf}, "revision": {fmt.Sprint(webImport.Revision)}}
	for _, f := range webImport.Fields {
		form.Set("field_"+f.Field, f.Current())
	}
	form.Set("field_supplier_name", "")
	if bad := archivePost(s, u, reviewPath, form); bad.Code != http.StatusUnprocessableEntity || !strings.Contains(bad.Body.String(), "is-flagged") {
		t.Fatalf("missing supplier accepted: %d", w.Code)
	}
	form.Set("field_supplier_name", "Esimerkki Tarvike Oy")
	w = archivePost(s, u, reviewPath, form)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != fmt.Sprintf("/purchases/new?draft_id=%d", draftID) {
		t.Fatalf("save review: %d %s", w.Code, w.Body.String())
	}
	draftPage := archiveRequest(s, u, http.MethodGet, w.Header().Get("Location"), "", nil).Body.String()
	for _, want := range []string{`name="supplier_name" value="Esimerkki Tarvike Oy"`, `name="invoice_ref" value="2026-117"`, `name="receipt_total" value="125.50"`, `name="line_unit_price" value="100.00"`, "/purchase-imports/"} {
		if !strings.Contains(draftPage, want) {
			t.Fatalf("draft not prefilled: %q", want)
		}
	}

	d, err := invoicing.GetPurchaseDraft(t.Context(), s.db, draftID, userID)
	if err != nil {
		t.Fatal(err)
	}
	expense, err := ledger.GetAccountByCode(t.Context(), s.db, "5000")
	if err != nil {
		t.Fatal(err)
	}
	post := url.Values{"csrf_token": {u.csrf}, "draft_id": {fmt.Sprint(draftID)}, "verify": {fmt.Sprint(d.Documents[0].ID)},
		"supplier_name": {"Esimerkki Tarvike Oy"}, "invoice_ref": {"2026-117"}, "date": {"2026-01-15"}, "due_date": {"2026-01-29"}, "vat_treatment": {"domestic"},
		"line_description": {"Tarvikkeet"}, "line_account_id": {fmt.Sprint(expense.ID)}, "line_qty": {"1"}, "line_unit_price": {"90.00"}, "line_vat_rate_bp": {"2550"}}
	if verified := archivePost(s, u, "/purchases", post); verified.Code != http.StatusOK {
		t.Fatalf("verify: %d", verified.Code)
	}
	post.Del("verify")
	post.Set("action", "post")
	post.Set("revision", fmt.Sprint(d.Revision+1))
	if mismatch := archivePost(s, u, "/purchases", post); mismatch.Code != http.StatusUnprocessableEntity || !strings.Contains(mismatch.Body.String(), "reviewed invoice import") {
		t.Fatalf("mismatched total posted: %d", mismatch.Code)
	}
	post.Set("line_unit_price", "100.00")
	w = archivePost(s, u, "/purchases", post)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("post: %d %s", w.Code, w.Body.String())
	}
	detail := archiveRequest(s, u, http.MethodGet, w.Header().Get("Location"), "", nil).Body.String()
	if !strings.Contains(detail, "Imported invoice fields") || !strings.Contains(detail, "FI2112345600000785") {
		t.Fatal("purchase detail lacks provenance")
	}

	// Scanned original: visible fallback and no numbers.
	w = importUpload(t, s, u, "scan.pdf", pdftest.ScannedPDF())
	if w.Code != http.StatusSeeOther {
		t.Fatalf("scanned upload: %d", w.Code)
	}
	scan := archiveRequest(s, u, http.MethodGet, w.Header().Get("Location"), "", nil).Body.String()
	if !strings.Contains(scan, "No text layer found") || !strings.Contains(scan, `name="field_gross_total" value=""`) {
		t.Fatal("scanned review page")
	}
}
