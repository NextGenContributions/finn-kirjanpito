package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files/pdftest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func importPDF(lines ...string) string {
	return base64.StdEncoding.EncodeToString(pdftest.TextPDF(pdftest.Options{Compress: true}, lines...))
}

func TestPurchaseImportTools(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err = database.Exec(`INSERT INTO company (id, name, business_id, vat_number, address, vat_registered, vat_period, fy_start_month, created_at) VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', 'Testikatu 1', 1, 'quarterly', 1, '2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	userID, err := auth.CreateUser(ctx, database, "import@example.com", "Test", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, DataDir: dir, FileStore: files.NewStore(dir), Scope: "write", User: auth.User{ID: userID, Role: "admin"},
		Actor: ledger.AuditActor{Source: "mcp"}, Confirmed: true}
	r := NewRegistry()
	call := func(name, args string) ToolResult {
		t.Helper()
		return r.Execute(ctx, cc, name, json.RawMessage(args))
	}
	ok := func(name, args string) map[string]any {
		t.Helper()
		res := call(name, args)
		if res.IsError || res.ConfirmRequired != nil {
			t.Fatalf("%s: %+v", name, res)
		}
		return res.Data.(map[string]any)
	}
	lines := []string{"Esimerkki Tarvike Oy", "Y-tunnus 2345678-0", "Laskun numero\t2026-117", "Laskun päivämäärä\t15.01.2026",
		"Eräpäivä\t29.01.2026", "Veroton yhteensä\t100,00 €", "ALV 25,5 %\t25,50 €", "Maksettava yhteensä\t125,50 €"}
	upload := fmt.Sprintf(`{"filename":"invoice.pdf","content_base64":%q}`, importPDF(lines...))
	extracted := ok("purchase_import_extract", upload)
	draftID := extracted["draft_id"].(int64)
	direct := invoicing.ExtractInvoiceFields(files.ExtractPDFText(pdftest.TextPDF(pdftest.Options{Compress: true}, lines...)),
		invoicing.ImportOwnCompany{Name: "Test Oy", BusinessID: "1234567-1"})
	for _, f := range extracted["fields"].([]map[string]any) {
		want := direct.Fields[f["field"].(string)]
		if f["value"] != want.Value || f["confidence"] != want.Confidence || f["snippet"] != want.Snippet || f["source"] != "" {
			t.Fatalf("tool and extractor disagree on %v: %+v vs %+v", f["field"], f, want)
		}
	}
	if extracted["posted"] != false || extracted["review_status"] != "pending" {
		t.Fatalf("extract: %+v", extracted)
	}
	if res := call("purchase_import_extract", upload); res.ErrorCode != "duplicate_evidence" {
		t.Fatalf("re-upload: %+v", res)
	}
	if again := ok("purchase_import_extract", fmt.Sprintf(`{"draft_id":%d}`, draftID)); again["revision"] != extracted["revision"] {
		t.Fatalf("re-read: %+v", again)
	}

	commit := func(rev any, extra string) string {
		return fmt.Sprintf(`{"draft_id":%d,"revision":%d%s}`, draftID, rev, extra)
	}
	cc.Confirmed = false
	if res := call("purchase_import_commit", commit(extracted["revision"], "")); res.ConfirmRequired == nil {
		t.Fatalf("commit must ask the user: %+v", res)
	}
	cc.Confirmed, cc.Actor.Source = true, "agent"
	reviewed := ok("purchase_import_commit", commit(extracted["revision"], `,"values":{"invoice_number":"2026-117B"}`))
	if reviewed["ai_assisted"] != true || reviewed["posted"] != false {
		t.Fatalf("ai-assisted review: %+v", reviewed)
	}
	for _, f := range reviewed["fields"].([]map[string]any) {
		want := "extracted"
		if f["field"] == "invoice_number" {
			want = "ai_assisted"
		} else if f["value"] == "" {
			want = "manual"
		}
		if f["source"] != want {
			t.Fatalf("provenance %v: %+v", f["field"], f)
		}
	}
	var posted int
	if err := database.QueryRow(`SELECT COUNT(*) FROM purchase_invoices`).Scan(&posted); err != nil || posted != 0 {
		t.Fatalf("no auto-post: %d %v", posted, err)
	}

	docs := ok("purchase_documents_list", fmt.Sprintf(`{"draft_id":%d}`, draftID))["documents"].([]map[string]any)
	verified := ok("purchase_document_verify", fmt.Sprintf(`{"draft_id":%d,"voucher_id":%d}`, draftID, docs[0]["voucher_id"]))
	purchase := func(price int) string {
		return fmt.Sprintf(`{"draft_id":%d,"revision":%d,"supplier_name":"Esimerkki Tarvike Oy","invoice_ref":"2026-117B","date":"2026-01-15","due_date":"2026-01-29","vat_treatment":"domestic","lines":[{"description":"Tarvikkeet","account_code":"5000","unit_price_cents":%d,"vat_rate_bp":2550}]}`, draftID, verified["revision"], price)
	}
	if res := call("purchase_invoice_create", purchase(9000)); res.ErrorCode != "import_mismatch" {
		t.Fatalf("mismatch: %+v", res)
	}
	id := ok("purchase_invoice_create", purchase(10000))["id"].(int64)
	detail := ok("purchase_invoice_get", fmt.Sprintf(`{"invoice_id":%d}`, id))
	if imp, _ := detail["import"].(map[string]any); imp == nil || imp["posted"] != true || len(imp["edits"].([]map[string]any)) != 1 {
		t.Fatalf("purchase provenance: %+v", detail["import"])
	}

	// A low-confidence proposal must be confirmed or corrected.
	cc.Actor.Source = "mcp"
	low := ok("purchase_import_extract", fmt.Sprintf(`{"filename":"low.pdf","content_base64":%q}`, importPDF("Invoice", "Cloudy Ltd", "Invoice no: X-1", "Date: 03/04/2026", "Total EUR 10.00", "Paid with card EUR")))
	lowCommit := fmt.Sprintf(`{"draft_id":%d,"revision":%d}`, low["draft_id"], low["revision"])
	if res := call("purchase_import_commit", lowCommit); res.ErrorCode != "import_review_required" {
		t.Fatalf("low confidence: %+v", res)
	}
	scanned := ok("purchase_import_extract", fmt.Sprintf(`{"filename":"scan.pdf","content_base64":%q}`, base64.StdEncoding.EncodeToString(pdftest.ScannedPDF())))
	if scanned["text_status"] != "no_text" || scanned["text_hint"] == nil {
		t.Fatalf("scanned: %+v", scanned)
	}
	for _, f := range scanned["fields"].([]map[string]any) {
		if f["value"] != "" {
			t.Fatalf("scanned proposed %+v", f)
		}
	}
}
