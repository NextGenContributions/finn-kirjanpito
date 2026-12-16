package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestInvoiceTools(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, execErr := database.Exec(`INSERT INTO company (id, name, business_id, vat_registered, vat_period, fy_start_month, created_at) VALUES (1, 'Test Oy', '1234567-8', 1, 'quarterly', 1, '2026-01-01')`); execErr != nil {
		t.Fatal(execErr)
	}
	ctx := context.Background()
	userID, err := auth.CreateUser(ctx, database, "invoice@example.com", "Test", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, DataDir: dir, FileStore: files.NewStore(dir), Scope: "write", User: auth.User{ID: userID, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp", ConversationID: "invoice-test"}, Confirmed: true}
	r := NewRegistry()
	// Five Appendix A.1 agent-only tools are deferred until Phase 6.
	if n := len(r.List(cc)); n != 63 {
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
	salesInput := `"customer_name":"Customer","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2550}]`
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
	creditArg := fmt.Sprintf(`{"invoice_id":%d,"credit_date":"2026-01-25"}`, creditID)
	cc.Confirmed = false
	if result := call("sales_invoice_credit", creditArg); result.ConfirmRequired == nil {
		t.Fatalf("credit confirmation: %+v", result)
	}
	cc.Confirmed = true
	ok("sales_invoice_credit", creditArg, "sales_invoice_credited", []string{"sales", "journal", "vat", "dashboard"})
	if result := call("sales_invoice_credit", creditArg); result.ErrorCode != "invalid_status_transition" {
		t.Fatalf("second credit: %+v", result)
	}
	pid := ok("purchase_invoice_create", "{"+purchaseInput+"}", "purchase_invoice_created", []string{"purchases", "journal", "vat", "dashboard"})["id"].(int64)
	pidArg := fmt.Sprintf(`{"invoice_id":%d}`, pid)
	if len(ok("purchase_invoices_list", `{"status":"missing_receipt"}`, "", nil)["invoices"].([]map[string]any)) != 1 {
		t.Fatal("missing receipt not listed")
	}
	if result := call("purchase_invoice_attach_voucher", fmt.Sprintf(`{"invoice_id":%d,"filename":"x.pdf","content_base64":"!!!"}`, pid)); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("invalid base64: %+v", result)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4\nreceipt"))
	voucher := ok("purchase_invoice_attach_voucher", fmt.Sprintf(`{"invoice_id":%d,"filename":"receipt.pdf","content_base64":"%s"}`, pid, encoded), "purchase_voucher_attached", []string{"purchases", "journal", "dashboard", "yearend"})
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
	rid := ok("purchase_invoice_create", "{"+purchaseInput+"}", "purchase_invoice_created", []string{"purchases", "journal", "vat", "dashboard"})["id"].(int64)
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
	if result := call("purchase_invoice_create", "{"+locked+"}"); result.ErrorCode != "period_locked" {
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
	euResult := ok("sales_invoice_finalise", fmt.Sprintf(`{"invoice_id":%d}`, euID), "sales_invoice_finalised", []string{"sales", "journal", "vat", "dashboard", "deadlines"})
	if euResult["number"] != "2026-0003" {
		t.Fatalf("number after failed finalisation: %+v", euResult)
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
	if _, err := database.Exec(`INSERT INTO agent_attachments (id,user_id,filename,mime,sha256,size,path,created_at) VALUES ('owned',?,'chat.pdf','application/pdf','hash',13,?,'2026-01-01')`, userID, fmt.Sprintf("%d/2026/receipt.pdf", userID)); err != nil {
		t.Fatal(err)
	}
	ok("purchase_invoice_attach_voucher", fmt.Sprintf(`{"invoice_id":%d,"attachment_id":"owned"}`, pid), "purchase_voucher_attached", []string{"purchases", "journal", "dashboard", "yearend"})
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
