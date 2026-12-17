package tools

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestInvoiceTools(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, execErr := database.Exec(`INSERT INTO company (id, name, business_id, vat_number, address, vat_registered, vat_period, fy_start_month, created_at) VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', 'Testikatu 1, 00100 Helsinki', 1, 'quarterly', 1, '2026-01-01')`); execErr != nil {
		t.Fatal(execErr)
	}
	ctx := context.Background()
	userID, err := auth.CreateUser(ctx, database, "invoice@example.com", "Test", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, DataDir: dir, FileStore: files.NewStore(dir), Scope: "write", User: auth.User{ID: userID, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp", ConversationID: "invoice-test"}, Confirmed: true}
	r := NewRegistry()
	if n := len(r.List(cc)); n != 106 {
		t.Fatalf("registered tools: %d", n)
	}
	call := func(name, args string) ToolResult {
		t.Helper()
		return r.Execute(ctx, cc, name, json.RawMessage(args))
	}
	ok := func(name, args, audit string, dirty []string) map[string]any {
		t.Helper()
		result := call(name, args)
		if result.IsError || result.ConfirmRequired != nil || !reflect.DeepEqual(result.DirtyKeys, dirty) {
			t.Fatalf("%s: %+v", name, result)
		}
		if audit != "" {
			var source, conversation string
			if err := database.QueryRow(`SELECT actor_source, conversation_id FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, audit).Scan(&source, &conversation); err != nil || source != "mcp" || conversation != "invoice-test" {
				t.Fatalf("%s audit: %q %q %v", name, source, conversation, err)
			}
		}
		return result.Data.(map[string]any)
	}
	names := []string{"sales_invoices_list", "sales_invoice_get", "sales_invoice_create_draft", "sales_invoice_update_draft", "sales_invoice_finalise", "sales_invoice_mark_paid", "sales_invoice_credit", "purchase_invoices_list", "purchase_invoice_get", "purchase_invoice_create", "purchase_invoice_attach_voucher", "purchase_invoice_mark_paid", "purchase_invoice_reverse"}
	for _, name := range names {
		if result := call(name, `{"unknown":true}`); result.ErrorCode != "invalid_arguments" {
			t.Fatalf("%s invalid input: %+v", name, result)
		}
	}
	for _, name := range names {
		tool := r.tools[name]
		if tool.Mode != ModeRead {
			cc.Scope = "read"
			if result := call(name, `{}`); result.ErrorCode != "insufficient_scope" {
				t.Fatalf("%s scope: %+v", name, result)
			}
			cc.Scope = "write"
		}
	}
	salesInput := `"customer_name":"Customer","date":"2026-01-01","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2550}]`
	purchaseInput := `"supplier_name":"Supplier","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Expense","account_code":"5000","unit_price_cents":10000,"vat_rate_bp":2550}]`
	if result := call("sales_invoice_create_draft", `{"customer_name":"X","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"eu_services","lines":[{"description":"Work","unit_price_cents":1,"vat_rate_bp":0}]}`); result.ErrorCode != "eu_vat_number_required" {
		t.Fatalf("EU VAT validation: %+v", result)
	}
	if result := call("purchase_invoice_create", `{"supplier_name":"X","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":1,"vat_rate_bp":0}]}`); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("missing account: %+v", result)
	}
	id := ok("sales_invoice_create_draft", "{"+salesInput+"}", "sales_draft_created", []string{"sales", "dashboard"})["id"].(int64)
	idArg := fmt.Sprintf(`{"invoice_id":%d}`, id)
	ok("sales_invoice_update_draft", fmt.Sprintf(`{"invoice_id":%d,%s}`, id, salesInput), "sales_draft_updated", []string{"sales"})
	detail := ok("sales_invoice_get", idArg, "", nil)
	if invoice := detail["invoice"].(map[string]any); invoice["due_date"] != "2026-01-15" || invoice["is_overdue"] != false {
		t.Fatalf("draft due date or overdue state: %+v", invoice)
	}
	if len(detail["lines"].([]map[string]any)) != 1 || len(detail["vat_breakdown"].([]map[string]any)) != 1 || detail["print_url"] != fmt.Sprintf("/sales/%d/print", id) {
		t.Fatalf("sales detail: %+v", detail)
	}
	if len(ok("sales_invoices_list", `{"status":"draft"}`, "", nil)["invoices"].([]map[string]any)) != 1 {
		t.Fatal("draft not listed")
	}
	final := ok("sales_invoice_finalise", idArg, "sales_invoice_finalised", []string{"sales", "journal", "vat", "dashboard", "deadlines"})
	if final["number"] != "2026-0001" || final["journal_entry_id"] == nil {
		t.Fatalf("finalised: %+v", final)
	}
	issued := ok("sales_invoice_get", idArg, "", nil)["invoice"].(map[string]any)
	if issued["payment_reference"] == "" || !strings.HasPrefix(issued["rf_reference"].(string), "RF") ||
		issued["is_overdue"] != (time.Now().UTC().Format(time.DateOnly) > "2026-01-15") {
		t.Fatalf("issued payment data: %+v", issued)
	}
	if result := call("sales_invoice_update_draft", fmt.Sprintf(`{"invoice_id":%d,%s}`, id, salesInput)); result.ErrorCode != "invalid_status_transition" {
		t.Fatalf("posted update: %+v", result)
	}
	if result := call("sales_invoice_finalise", idArg); result.ErrorCode != "invalid_status_transition" {
		t.Fatalf("second finalise: %+v", result)
	}
	ok("sales_invoice_mark_paid", fmt.Sprintf(`{"invoice_id":%d,"pay_date":"2026-01-20"}`, id), "sales_invoice_paid", []string{"sales", "journal", "bank", "dashboard"})
	if result := call("sales_invoice_mark_paid", fmt.Sprintf(`{"invoice_id":%d,"pay_date":"2026-01-20"}`, id)); result.ErrorCode != "invalid_status_transition" {
		t.Fatalf("second payment: %+v", result)
	}
	creditID := ok("sales_invoice_create_draft", "{"+salesInput+"}", "sales_draft_created", []string{"sales", "dashboard"})["id"].(int64)
	ok("sales_invoice_finalise", fmt.Sprintf(`{"invoice_id":%d}`, creditID), "sales_invoice_finalised", []string{"sales", "journal", "vat", "dashboard", "deadlines"})
	creditArg := fmt.Sprintf(`{"invoice_id":%d,"credit_date":"2026-01-25","reason":"Cancelled order"}`, creditID)
	cc.Confirmed = false
	if result := call("sales_invoice_credit", creditArg); result.ConfirmRequired == nil {
		t.Fatalf("credit confirmation: %+v", result)
	}
	cc.Confirmed = true
	ok("sales_invoice_credit", creditArg, "sales_invoice_credited", []string{"sales", "journal", "vat", "dashboard"})
	if result := call("sales_invoice_credit", creditArg); result.ErrorCode != "invalid_status_transition" {
		t.Fatalf("second credit: %+v", result)
	}
	if result := call("purchase_invoice_create", "{"+purchaseInput+"}"); result.ErrorCode != "evidence_required" {
		t.Fatalf("unsupported post: %+v", result)
	}
	draftID := ok("purchase_draft_create", `{}`, "purchase_draft_created", []string{"purchases"})["draft_id"].(int64)
	if result := call("purchase_invoice_attach_voucher", fmt.Sprintf(`{"draft_id":%d,"filename":"x.pdf","content_base64":"!!!"}`, draftID)); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("invalid base64: %+v", result)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4\nreceipt"))
	upload := fmt.Sprintf(`{"draft_id":%d,"filename":"receipt.pdf","content_base64":"%s"}`, draftID, encoded)
	staged := ok("purchase_invoice_attach_voucher", upload, "purchase_document_staged", []string{"purchases", "journal", "dashboard", "yearend"})
	if result := call("purchase_invoice_attach_voucher", upload); result.ErrorCode != "duplicate_evidence" {
		t.Fatal(result)
	}
	post := func(rev any) string {
		return fmt.Sprintf(`{"draft_id":%d,"revision":%d,%s}`, draftID, rev, purchaseInput)
	}
	if result := call("purchase_invoice_create", post(staged["revision"])); result.ErrorCode != "evidence_required" {
		t.Fatal(result)
	}
	voucher := ok("purchase_documents_list", fmt.Sprintf(`{"draft_id":%d}`, draftID), "", nil)["documents"].([]map[string]any)[0]
	verified := ok("purchase_document_verify", fmt.Sprintf(`{"draft_id":%d,"voucher_id":%d}`, draftID, voucher["voucher_id"]), "purchase_document_verified", []string{"purchases"})
	pid := ok("purchase_invoice_create", post(verified["revision"]), "purchase_invoice_created", []string{"purchases", "journal", "vat", "dashboard"})["id"].(int64)
	pidArg := fmt.Sprintf(`{"invoice_id":%d}`, pid)
	detail = ok("purchase_invoice_get", pidArg, "", nil)
	if len(detail["lines"].([]map[string]any)) != 1 || detail["voucher"].(map[string]any)["voucher_id"] != voucher["voucher_id"] {
		t.Fatalf("purchase detail: %+v", detail)
	}
	var linked int
	if err := database.QueryRow(`SELECT COUNT(*) FROM purchase_invoices p JOIN vouchers v ON p.voucher_id = v.id AND p.journal_entry_id = v.journal_entry_id WHERE p.id = ?`, pid).Scan(&linked); err != nil || linked != 1 {
		t.Fatalf("voucher journal link: %d %v", linked, err)
	}
	if len(ok("purchase_invoices_list", `{"status":"missing_receipt"}`, "", nil)["invoices"].([]map[string]any)) != 0 {
		t.Fatal("attached receipt listed as missing")
	}
	ok("purchase_invoice_mark_paid", fmt.Sprintf(`{"invoice_id":%d,"pay_date":"2026-01-20"}`, pid), "purchase_invoice_paid", []string{"purchases", "journal", "bank", "dashboard"})
	if result := call("purchase_invoice_mark_paid", fmt.Sprintf(`{"invoice_id":%d,"pay_date":"2026-01-20"}`, pid)); result.ErrorCode != "invalid_status_transition" {
		t.Fatalf("second purchase payment: %+v", result)
	}
	supported := func(input string) string {
		e := invoicingtest.VerifiedDraft(t, database, cc.FileStore, userID)
		return fmt.Sprintf(`{"draft_id":%d,"revision":%d,%s}`, e.DraftID, e.Revision, input)
	}
	rid := ok("purchase_invoice_create", supported(purchaseInput), "purchase_invoice_created", []string{"purchases", "journal", "vat", "dashboard"})["id"].(int64)
	reverseArg := fmt.Sprintf(`{"invoice_id":%d,"reverse_date":"2026-01-25"}`, rid)
	cc.Confirmed = false
	if result := call("purchase_invoice_reverse", reverseArg); result.ConfirmRequired == nil {
		t.Fatalf("reverse confirmation: %+v", result)
	}
	cc.Confirmed = true
	ok("purchase_invoice_reverse", reverseArg, "purchase_invoice_reversed", []string{"purchases", "journal", "vat", "dashboard"})
	if result := call("purchase_invoice_reverse", reverseArg); result.ErrorCode != "invalid_status_transition" {
		t.Fatalf("second reversal: %+v", result)
	}
	for _, name := range []string{"sales_invoice_get", "purchase_invoice_get"} {
		if result := call(name, `{"invoice_id":999999}`); !result.IsError {
			t.Fatalf("%s missing invoice: %+v", name, result)
		}
	}
	if err := ledger.LockPeriod(ctx, database, "2026-02", ledger.LockVATFiling, "2026-02", "", &userID); err != nil {
		t.Fatal(err)
	}
	locked := strings.ReplaceAll(purchaseInput, "2026-01", "2026-02")
	if result := call("purchase_invoice_create", supported(locked)); result.ErrorCode != "period_locked" {
		t.Fatalf("locked purchase: %+v", result)
	}
	lockedSales := strings.ReplaceAll(salesInput, "2026-01", "2026-02")
	lockedID := ok("sales_invoice_create_draft", "{"+lockedSales+"}", "sales_draft_created", []string{"sales", "dashboard"})["id"].(int64)
	if result := call("sales_invoice_finalise", fmt.Sprintf(`{"invoice_id":%d}`, lockedID)); result.ErrorCode != "period_locked" {
		t.Fatalf("locked finalisation: %+v", result)
	}
	contact := call("contact_create", `{"type":"customer","name":"EU Customer","vat_number":"DE123456789"}`)
	if contact.IsError {
		t.Fatalf("EU customer: %+v", contact)
	}
	contactID := contact.Data.(map[string]any)["id"].(int64)
	euInput := fmt.Sprintf(`{"contact_id":%d,"customer_name":"EU Customer","date":"2026-03-01","due_date":"2026-03-15","vat_treatment":"eu_services","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2550}]}`, contactID)
	euID := ok("sales_invoice_create_draft", euInput, "sales_draft_created", []string{"sales", "dashboard"})["id"].(int64)
	// A cross-border buyer without an address blocks issue with a field error and uses no number.
	if result := call("sales_invoice_finalise", fmt.Sprintf(`{"invoice_id":%d}`, euID)); result.ErrorCode != "issue_validation_failed" || !strings.Contains(result.ErrorHint, "buyer.address required") {
		t.Fatalf("EU buyer without address: %+v", result)
	}
	ok("contact_update", fmt.Sprintf(`{"contact_id":%d,"type":"customer","name":"EU Customer","vat_number":"DE123456789","address":"Hauptstrasse 1, 10115 Berlin"}`, contactID), "contact_updated", []string{"contacts"})
	euResult := ok("sales_invoice_finalise", fmt.Sprintf(`{"invoice_id":%d}`, euID), "sales_invoice_finalised", []string{"sales", "journal", "vat", "dashboard", "deadlines"})
	if euResult["number"] != "2026-0003" || euResult["delivered"] != false || euResult["issued_document"].(map[string]any)["intact"] != true {
		t.Fatalf("number after failed finalisation: %+v", euResult)
	}

	// Partial credits are numbered, bounded by the remaining amount and guarded against resubmission.
	euDetail := ok("sales_invoice_get", fmt.Sprintf(`{"invoice_id":%d}`, euID), "", nil)
	lineID := euDetail["creditable_lines"].([]map[string]any)[0]["invoice_line_id"].(int64)
	if euDetail["remaining_creditable_gross_cents"] != int64(100_00) || euDetail["invoice"].(map[string]any)["issued"] != true {
		t.Fatalf("creditable detail: %+v", euDetail)
	}
	partial := fmt.Sprintf(`{"invoice_id":%d,"credit_date":"2026-03-10","reason":"Discount","scope":"partial","expected_remaining_gross_cents":10000,"lines":[{"invoice_line_id":%d,"gross_cents":3000}]}`, euID, lineID)
	credited := ok("sales_invoice_credit", partial, "sales_invoice_credited", []string{"sales", "journal", "vat", "dashboard"})
	if credited["number"] != "2026-C0002" || credited["invoice"].(map[string]any)["display_status"] != "partially_credited" ||
		credited["invoice"].(map[string]any)["outstanding_gross_cents"] != int64(70_00) || len(credited["tax_events"].([]map[string]any)) != 1 {
		t.Fatalf("partial credit: %+v", credited)
	}
	if result := call("sales_invoice_credit", partial); result.ErrorCode != "credit_stale" {
		t.Fatalf("resubmitted partial credit: %+v", result)
	}
	over := fmt.Sprintf(`{"invoice_id":%d,"credit_date":"2026-03-10","reason":"Too much","scope":"partial","lines":[{"invoice_line_id":%d,"gross_cents":7001}]}`, euID, lineID)
	if result := call("sales_invoice_credit", over); result.ErrorCode != "credit_exceeds_remaining" {
		t.Fatalf("over-credit: %+v", result)
	}
	if result := call("sales_invoice_credit", fmt.Sprintf(`{"invoice_id":%d,"credit_date":"2026-03-10"}`, euID)); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("credit without reason: %+v", result)
	}
	if len(ok("sales_invoices_list", `{"status":"partially_credited"}`, "", nil)["invoices"].([]map[string]any)) != 1 {
		t.Fatal("partially credited invoice not listed")
	}
	notes := ok("sales_credit_notes_list", fmt.Sprintf(`{"invoice_id":%d}`, euID), "", nil)["credit_notes"].([]map[string]any)
	if len(notes) != 1 || notes[0]["total_gross_cents"] != int64(-30_00) {
		t.Fatalf("credit notes: %+v", notes)
	}
	noteID := notes[0]["id"].(int64)
	note := ok("sales_credit_note_get", fmt.Sprintf(`{"credit_note_id":%d}`, noteID), "", nil)
	if note["issued_document"].(map[string]any)["intact"] != true || len(note["lines"].([]map[string]any)) != 1 || len(note["deliveries"].([]map[string]any)) != 0 {
		t.Fatalf("credit note detail: %+v", note)
	}
	ok("sales_document_record_delivery", fmt.Sprintf(`{"credit_note_id":%d,"delivered_on":"2026-03-11","method":"email","recipient":"eu@example.com"}`, noteID), "document_delivered", []string{"sales"})
	if result := call("sales_document_record_delivery", fmt.Sprintf(`{"invoice_id":%d,"credit_note_id":%d,"delivered_on":"2026-03-11","method":"email"}`, euID, noteID)); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("ambiguous delivery: %+v", result)
	}
	var euDeadline int
	if err := database.QueryRow(`SELECT COUNT(*) FROM deadlines WHERE kind = 'eu_sales' AND period = '2026-03'`).Scan(&euDeadline); err != nil || euDeadline != 1 {
		t.Fatalf("EU sales deadline: %d %v", euDeadline, err)
	}

	attachmentDir := filepath.Join(dir, "agent_files", fmt.Sprint(userID), "2026")
	if err := os.MkdirAll(attachmentDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attachmentDir, "receipt.pdf"), []byte("%PDF-1.4\nchat"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO agent_attachments (id,user_id,filename,mime,sha256,size,path,created_at) VALUES ('owned',?,'chat.pdf','application/pdf',?,13,?,'2026-01-01')`, userID, fmt.Sprintf("%x", sha256.Sum256([]byte("%PDF-1.4\nchat"))), fmt.Sprintf("%d/2026/receipt.pdf", userID)); err != nil {
		t.Fatal(err)
	}
	if result := call("purchase_invoice_attach_voucher", fmt.Sprintf(`{"invoice_id":%d,"attachment_id":"owned"}`, pid)); result.ErrorCode != "invalid_status_transition" {
		t.Fatal(result)
	}
	ok("purchase_invoice_attach_voucher", `{"attachment_id":"owned"}`, "purchase_document_staged", []string{"purchases", "journal", "dashboard", "yearend"})
	if _, err := database.Exec(`UPDATE agent_attachments SET path = ? WHERE id = 'owned'`, fmt.Sprintf("%d/../../receipt.pdf", userID)); err != nil {
		t.Fatal(err)
	}
	if result := call("purchase_invoice_attach_voucher", fmt.Sprintf(`{"invoice_id":%d,"attachment_id":"owned"}`, pid)); result.ErrorCode != "invalid_attachment" {
		t.Fatalf("attachment traversal: %+v", result)
	}
	cc.User.ID++
	if result := call("purchase_invoice_attach_voucher", fmt.Sprintf(`{"invoice_id":%d,"attachment_id":"owned"}`, pid)); !result.IsError {
		t.Fatalf("unowned attachment: %+v", result)
	}
}
