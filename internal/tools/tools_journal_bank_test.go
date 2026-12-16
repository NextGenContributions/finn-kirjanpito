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

func TestJournalBankTools(t *testing.T) {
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
	userID, err := auth.CreateUser(ctx, database, "journal@example.com", "Test", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, DataDir: dir, FileStore: files.NewStore(dir), Scope: "write", User: auth.User{ID: userID, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp", ConversationID: "journal-bank-test"}, Confirmed: true}
	r := NewRegistry()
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
			if auditErr := database.QueryRow(`SELECT actor_source, conversation_id FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, audit).Scan(&source, &conversation); auditErr != nil || source != "mcp" || conversation != "journal-bank-test" {
				t.Fatalf("%s audit: %q %q %v", name, source, conversation, auditErr)
			}
		}
		return result.Data.(map[string]any)
	}
	names := []string{"journal_entries_list", "journal_entry_get", "journal_entry_create", "journal_entry_reverse", "journal_entry_attach_voucher", "journal_vat_classify", "bank_status_get", "bank_import_preview", "bank_import_commit", "bank_transactions_list", "bank_transaction_match_invoice", "bank_transaction_create_entry", "bank_transaction_ignore", "payment_undo"}
	// Five Appendix A.1 agent-only tools are deferred until Phase 6.
	if len(r.List(cc)) != 71 {
		t.Fatalf("registered tools: %d", len(r.List(cc)))
	}
	for _, name := range names {
		if result := call(name, `{"unknown":true}`); result.ErrorCode != "invalid_arguments" {
			t.Fatalf("%s invalid input: %+v", name, result)
		}
		if r.tools[name].Mode != ModeRead {
			cc.Scope = "read"
			if result := call(name, `{}`); result.ErrorCode != "insufficient_scope" {
				t.Fatalf("%s scope: %+v", name, result)
			}
			cc.Scope = "write"
		}
	}
	journalDirty := []string{"journal", "accounts", "reports", "dashboard", "vat"}
	input := `{"support_reference":"Archive #1","date":"2026-01-01","description":"Capital","lines":[{"account_code":"1910","debit_cents":10000,"credit_cents":0},{"account_code":"2080","debit_cents":0,"credit_cents":10000}]}`
	if result := call("journal_entry_create", strings.Replace(input, `"credit_cents":10000`, `"credit_cents":9999`, 1)); result.ErrorCode != "unbalanced_entry" {
		t.Fatalf("unbalanced: %+v", result)
	}
	if result := call("journal_entry_create", `{"support_reference":"Archive #1","date":"2026-01-01","description":"x","lines":[{"account_code":"1910","debit_cents":1,"credit_cents":0}]}`); !result.IsError {
		t.Fatalf("too few lines: %+v", result)
	}
	entryID := ok("journal_entry_create", input, "journal_entry_created", journalDirty)["id"].(int64)
	arg := fmt.Sprintf(`{"entry_id":%d}`, entryID)
	if result := call("journal_entry_get", `{"entry_id":99999}`); !result.IsError {
		t.Fatalf("missing entry: %+v", result)
	}
	detail := ok("journal_entry_get", arg, "", nil)
	if len(detail["postings"].([]map[string]any)) != 2 || detail["explanation_en"] == "" || detail["explanation_fi"] == "" {
		t.Fatalf("detail: %+v", detail)
	}
	if len(ok("journal_entries_list", `{"account_code":"1910","period":"2026-01","limit":1}`, "", nil)["entries"].([]map[string]any)) != 1 {
		t.Fatal("entry not listed")
	}
	if result := call("journal_entries_list", `{"limit":201}`); !result.IsError {
		t.Fatalf("invalid limit: %+v", result)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4\nreceipt"))
	if result := call("journal_entry_attach_voucher", fmt.Sprintf(`{"entry_id":%d,"filename":"x.pdf","content_base64":"!!!"}`, entryID)); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("bad voucher: %+v", result)
	}
	v := ok("journal_entry_attach_voucher", fmt.Sprintf(`{"entry_id":%d,"filename":"receipt.pdf","content_base64":"%s"}`, entryID, encoded), "journal_voucher_attached", []string{"journal"})
	detail = ok("journal_entry_get", arg, "", nil)
	if detail["vouchers"].([]map[string]any)[0]["voucher_id"] != v["voucher_id"] {
		t.Fatalf("missing voucher: %+v", detail)
	}
	attachmentDir := filepath.Join(dir, "agent_files", fmt.Sprint(userID), "2026")
	if mkdirErr := os.MkdirAll(attachmentDir, 0o750); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	if writeErr := os.WriteFile(filepath.Join(attachmentDir, "receipt.pdf"), []byte("%PDF-1.4\nchat"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	if _, execErr := database.Exec(`INSERT INTO agent_attachments (id,user_id,filename,mime,sha256,size,path,created_at) VALUES ('owned-journal',?,'chat.pdf','application/pdf','hash',13,?,'2026-01-01')`, userID, fmt.Sprintf("%d/2026/receipt.pdf", userID)); execErr != nil {
		t.Fatal(execErr)
	}
	ok("journal_entry_attach_voucher", fmt.Sprintf(`{"entry_id":%d,"attachment_id":"owned-journal"}`, entryID), "journal_voucher_attached", []string{"journal"})
	cc.User.ID++
	if result := call("journal_entry_attach_voucher", fmt.Sprintf(`{"entry_id":%d,"attachment_id":"owned-journal"}`, entryID)); !result.IsError {
		t.Fatalf("unowned attachment: %+v", result)
	}
	cc.User.ID--
	if _, execErr := database.Exec(`UPDATE agent_attachments SET path = ? WHERE id = 'owned-journal'`, fmt.Sprintf("%d/../../receipt.pdf", userID)); execErr != nil {
		t.Fatal(execErr)
	}
	if result := call("journal_entry_attach_voucher", fmt.Sprintf(`{"entry_id":%d,"attachment_id":"owned-journal"}`, entryID)); result.ErrorCode != "invalid_attachment" {
		t.Fatalf("attachment traversal: %+v", result)
	}
	reverse := fmt.Sprintf(`{"entry_id":%d,"reverse_date":"2026-01-02","reason":"correction"}`, entryID)
	cc.Confirmed = false
	if result := call("journal_entry_reverse", reverse); result.ConfirmRequired == nil {
		t.Fatalf("missing confirmation: %+v", result)
	}
	cc.Confirmed = true
	ok("journal_entry_reverse", reverse, "journal_entry_reversed", journalDirty)
	if result := call("journal_entry_reverse", reverse); result.ErrorCode != "already_reversed" {
		t.Fatalf("repeat reverse: %+v", result)
	}
	openID := ok("journal_entry_create", input, "journal_entry_created", journalDirty)["id"].(int64)
	if lockErr := ledger.LockPeriod(ctx, database, "2026-02", ledger.LockManual, "", "test", &userID); lockErr != nil {
		t.Fatal(lockErr)
	}
	if result := call("journal_entry_create", strings.Replace(input, "2026-01-01", "2026-02-01", 1)); result.ErrorCode != "period_locked" {
		t.Fatalf("locked entry: %+v", result)
	}
	if result := call("journal_entry_reverse", fmt.Sprintf(`{"entry_id":%d,"reverse_date":"2026-02-01"}`, openID)); result.ErrorCode != "period_locked" {
		t.Fatalf("locked reversal date: %+v", result)
	}
	if lockErr := ledger.LockPeriod(ctx, database, "2026-01", ledger.LockManual, "", "test", &userID); lockErr != nil {
		t.Fatal(lockErr)
	}
	if result := call("journal_entry_reverse", fmt.Sprintf(`{"entry_id":%d,"reverse_date":"2026-03-01"}`, openID)); result.ErrorCode != "period_locked" {
		t.Fatalf("locked original entry: %+v", result)
	}
	if unlockErr := ledger.UnlockPeriod(ctx, database, "2026-01", &userID, "test"); unlockErr != nil {
		t.Fatal(unlockErr)
	}
	if result := call("bank_status_get", `{"unexpected":1}`); !result.IsError {
		t.Fatalf("invalid status: %+v", result)
	}
	ok("bank_status_get", `{}`, "", nil)
	csv := "date,amount,description,reference\n2026-01-10,125.50,Customer,ref\n2026-01-11,-10.00,Fee,\n2026-01-12,-1.00,Ignore,\ninvalid,0,bad,\n"
	csvArg, err := json.Marshal(map[string]any{"csv_content": csv, "filename": "statement.csv", "statement_closing_cents": 0})
	if err != nil {
		t.Fatal(err)
	}
	previewArg, _ := json.Marshal(map[string]any{"csv_content": csv})
	p := ok("bank_import_preview", string(previewArg), "", nil)
	if p["valid_rows"] != 3 || p["error_rows"] != 1 {
		t.Fatalf("preview: %+v", p)
	}
	if result := call("bank_import_preview", `{"csv_content":"bad header"}`); !result.IsError {
		t.Fatalf("bad CSV: %+v", result)
	}
	if result := call("bank_import_commit", `{"csv_content":"date,amount,description\nbad,0,x"}`); !result.IsError {
		t.Fatalf("no valid rows: %+v", result)
	}
	imp := ok("bank_import_commit", string(csvArg), "bank_csv_imported", []string{"bank", "dashboard", "yearend"})
	if imp["imported_count"] != 3 {
		t.Fatalf("import: %+v", imp)
	}
	if got := ok("bank_import_preview", string(previewArg), "", nil)["duplicate_warnings"]; got != 3 {
		t.Fatalf("duplicate warnings: %v", got)
	}
	duplicateCSV := csv + "2026-01-13,2.00,New,\n"
	skipArg, _ := json.Marshal(map[string]any{"csv_content": duplicateCSV, "skip_duplicates": true})
	imp = ok("bank_import_commit", string(skipArg), "bank_csv_imported", []string{"bank", "dashboard", "yearend"})
	if imp["imported_count"] != 1 || imp["skipped_duplicates"] != 3 {
		t.Fatalf("skip duplicates: %+v", imp)
	}
	salesInput := `{"customer_name":"Customer","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2550}]}`
	invoiceID := ok("sales_invoice_create_draft", salesInput, "sales_draft_created", []string{"sales", "dashboard"})["id"].(int64)
	ok("sales_invoice_finalise", fmt.Sprintf(`{"invoice_id":%d}`, invoiceID), "sales_invoice_finalised", []string{"sales", "journal", "vat", "dashboard", "deadlines"})
	txns := ok("bank_transactions_list", `{"filter":"unmatched"}`, "", nil)["transactions"].([]map[string]any)
	ids := map[string]int64{}
	for _, txn := range txns {
		ids[txn["description"].(string)] = txn["id"].(int64)
		if txn["description"] == "Customer" && len(txn["suggestions"].([]map[string]any)) != 1 {
			t.Fatalf("missing suggestion: %+v", txn)
		}
	}
	if result := call("bank_transactions_list", `{"filter":"invalid"}`); !result.IsError {
		t.Fatalf("invalid filter: %+v", result)
	}
	match := fmt.Sprintf(`{"txn_id":%d,"kind":"sales_invoice","invoice_id":%d}`, ids["Customer"], invoiceID)
	if result := call("bank_transaction_match_invoice", fmt.Sprintf(`{"txn_id":%d,"kind":"purchase_invoice","invoice_id":%d}`, ids["Customer"], invoiceID)); !result.IsError {
		t.Fatalf("invalid match: %+v", result)
	}
	ok("bank_transaction_match_invoice", match, "bank_txn_matched", []string{"bank", "sales", "purchases", "journal", "dashboard"})
	if result := call("bank_transaction_create_entry", fmt.Sprintf(`{"txn_id":%d,"account_code":"1910"}`, ids["Fee"])); !result.IsError {
		t.Fatalf("bank account as target: %+v", result)
	}
	ok("bank_transaction_create_entry", fmt.Sprintf(`{"txn_id":%d,"account_code":"6300"}`, ids["Fee"]), "bank_txn_entry_created", []string{"bank", "journal", "accounts", "dashboard"})
	if result := call("bank_transaction_ignore", fmt.Sprintf(`{"txn_id":%d,"reason":"  "}`, ids["Ignore"])); !result.IsError {
		t.Fatalf("empty reason: %+v", result)
	}
	ok("bank_transaction_ignore", fmt.Sprintf(`{"txn_id":%d,"reason":"duplicate"}`, ids["Ignore"]), "bank_txn_ignored", []string{"bank", "dashboard"})
	if n := len(ok("bank_transactions_list", `{"filter":"ignored"}`, "", nil)["transactions"].([]map[string]any)); n != 1 {
		t.Fatalf("ignored: %d", n)
	}
	if n := len(ok("bank_transactions_list", `{"filter":"matched"}`, "", nil)["transactions"].([]map[string]any)); n != 2 {
		t.Fatalf("matched: %d", n)
	}
	var payEntry int64
	if scanErr := database.QueryRow(`SELECT journal_entry_id FROM bank_transactions WHERE id = ?`, ids["Customer"]).Scan(&payEntry); scanErr != nil {
		t.Fatal(scanErr)
	}
	if result := call("journal_entry_reverse", fmt.Sprintf(`{"entry_id":%d,"reverse_date":"2026-01-31"}`, payEntry)); result.ErrorCode != "managed_source_entry" || !strings.Contains(result.ErrorHint, "payment_undo") {
		t.Fatalf("generic payment reversal: %+v", result)
	}
	if detail := ok("journal_entry_get", fmt.Sprintf(`{"entry_id":%d}`, payEntry), "", nil)["entry"].(map[string]any); detail["correction_workflow"] != ledger.WorkflowPaymentUndo || detail["reversible"] != false {
		t.Fatalf("payment entry detail: %+v", detail)
	}
	undo := ok("payment_undo", fmt.Sprintf(`{"entry_id":%d,"reason":"wrong customer"}`, payEntry), "sales_payment_undone", []string{"bank", "sales", "purchases", "journal", "accounts", "reports", "dashboard"})
	if undo["reversal_entry_id"] == nil || undo["date"] != "2026-01-10" {
		t.Fatalf("payment undo: %+v", undo)
	}
	if n := len(ok("bank_transactions_list", `{"filter":"matched"}`, "", nil)["transactions"].([]map[string]any)); n != 1 {
		t.Fatalf("matched after undo: %d", n)
	}
}
