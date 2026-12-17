package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestTaxFactTools(t *testing.T) {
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
	userID, err := auth.CreateUser(ctx, database, "tax@example.com", "Test", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, DataDir: dir, FileStore: files.NewStore(dir), Scope: "write", User: auth.User{ID: userID, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp", ConversationID: "tax-test"}, Confirmed: true}
	r := NewRegistry()
	call := func(name, args string) ToolResult {
		t.Helper()
		return r.Execute(ctx, cc, name, json.RawMessage(args))
	}
	wantCode := func(name, args, code string) {
		t.Helper()
		if result := call(name, args); result.ErrorCode != code {
			t.Fatalf("%s %s: got %+v, want %q", name, args, result, code)
		}
	}

	wantCode("sales_invoice_create_draft", `{"customer_name":"X","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"construction_reverse_charge","lines":[{"description":"Build","unit_price_cents":10000,"vat_rate_bp":2550}]}`, "unsupported_vat_treatment")
	wantCode("sales_invoice_create_draft", `{"customer_name":"X","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"domestic","lines":[{"description":"Trip","unit_price_cents":10000,"vat_rate_bp":2550,"vat_code":"travel_agency"}]}`, "unsupported_vat_treatment")
	wantCode("sales_invoice_create_draft", `{"customer_name":"X","date":"2024-08-31","due_date":"2024-09-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2550}]}`, "vat_rate_not_valid_on_tax_date")
	wantCode("sales_invoice_create_draft", `{"customer_name":"X","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"domestic","price_basis":"gross","expected_total_gross_cents":10000,"lines":[{"description":"Work","unit_price_cents":12550,"vat_rate_bp":2550}]}`, "gross_net_mismatch")
	wantCode("purchase_invoice_create", `{"supplier_name":"Y","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"import_goods","lines":[{"description":"Goods","account_code":"6100","unit_price_cents":10000,"vat_rate_bp":2550}]}`, "unsupported_vat_treatment")
	wantCode("purchase_invoice_create", `{"supplier_name":"Y","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"domestic","lines":[{"description":"Misuse","account_code":"2960","unit_price_cents":10000,"vat_rate_bp":2550}]}`, "invalid_account_role")
	if _, err = database.Exec(`UPDATE accounts SET archived = 1 WHERE code = '7000'`); err != nil {
		t.Fatal(err)
	}
	wantCode("purchase_invoice_create", `{"supplier_name":"Y","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"domestic","lines":[{"description":"Archived","account_code":"7000","unit_price_cents":10000,"vat_rate_bp":2550}]}`, "archived_account")
	wantCode("purchase_invoice_create", `{"supplier_name":"Y","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"exempt","lines":[{"description":"Fee","account_code":"6100","unit_price_cents":10000,"vat_rate_bp":0}]}`, "exempt_grounds_required")
	post := func(args string) ToolResult {
		e := invoicingtest.VerifiedDraft(t, database, cc.FileStore, userID)
		return call("purchase_invoice_create", fmt.Sprintf(`{"draft_id":%d,"revision":%d,%s`, e.DraftID, e.Revision, args[1:]))
	}
	mixed := post(`{"supplier_name":"Y","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"out_of_scope","exempt_grounds":"financial","lines":[{"description":"Outside VAT","account_code":"6100","unit_price_cents":500,"vat_rate_bp":0},{"description":"Fee","account_code":"6100","unit_price_cents":10000,"vat_rate_bp":0,"vat_code":"exempt"},{"description":"Insurance","account_code":"6100","unit_price_cents":2000,"vat_rate_bp":0,"vat_code":"exempt","exempt_grounds":"insurance"}]}`)
	if mixed.IsError {
		t.Fatalf("purchase classifications: %+v", mixed)
	}
	detail := call("purchase_invoice_get", `{"invoice_id":`+itoa(mixed.Data.(map[string]any)["id"].(int64))+`}`)
	if detail.IsError {
		t.Fatal(detail)
	}
	mixedLines := detail.Data.(map[string]any)["lines"].([]map[string]any)
	if mixedLines[0]["vat_code"] != "out_of_scope" || mixedLines[1]["exempt_grounds"] != "financial" || mixedLines[2]["exempt_grounds"] != "insurance" {
		t.Fatalf("purchase grounds: %+v", mixedLines)
	}

	created := post(`{"supplier_name":"Y","date":"2026-01-10","due_date":"2026-01-25","vat_treatment":"domestic","price_basis":"gross","deductible_pct_bp":5000,"expected_total_gross_cents":12550,"expected_total_vat_cents":2550,"lines":[{"description":"Car","account_code":"6100","unit_price_cents":12550,"vat_rate_bp":2550}]}`)
	if created.IsError {
		t.Fatalf("purchase_invoice_create: %+v", created)
	}
	data := created.Data.(map[string]any)
	got := call("purchase_invoice_get", `{"invoice_id":`+itoa(data["id"].(int64))+`}`)
	if got.IsError {
		t.Fatalf("purchase_invoice_get: %+v", got)
	}
	lines := got.Data.(map[string]any)["lines"].([]map[string]any)
	if lines[0]["deductible_vat_cents"] != int64(1275) || lines[0]["nonrecoverable_vat_cents"] != int64(1275) || lines[0]["cost_cents"] != int64(11275) {
		t.Fatalf("partial recovery line: %+v", lines[0])
	}
	if events, ok := data["tax_events"].([]map[string]any); !ok || len(events) != 1 || events[0]["deductible_cents"] != int64(1275) {
		t.Fatalf("tax events: %+v", data["tax_events"])
	}

	wantCode("journal_entry_create", `{"support_reference":"Archive #1","date":"2026-02-03","description":"Manual VAT","lines":[{"account_code":"6100","debit_cents":10000,"credit_cents":0},{"account_code":"1918","debit_cents":2550,"credit_cents":0},{"account_code":"1910","debit_cents":0,"credit_cents":12550}]}`, "invalid_vat_classification")
	account := func(code string) int64 {
		t.Helper()
		a, loadErr := ledger.GetAccountByCode(ctx, database, code)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		return a.ID
	}
	entryID, err := ledger.CreateEntry(ctx, database, ledger.EntryInput{
		SupportReference: "Archive #1", Date: "2026-02-03", Description: "Legacy manual VAT",
		Lines: []ledger.PostingInput{{AccountID: account("6100"), DebitCents: 10000},
			{AccountID: account("1918"), DebitCents: 2550}, {AccountID: account("1910"), CreditCents: 12550}},
	})
	if err != nil {
		t.Fatal(err)
	}
	postings, err := ledger.ListEntryVATPostings(ctx, database, entryID)
	if err != nil || len(postings) != 1 || postings[0].Classification != "" {
		t.Fatalf("legacy VAT posting: %+v, %v", postings, err)
	}
	vatReturn := call("vat_return_get", `{"period":"2026-Q1"}`)
	if summary, _ := vatReturn.Data.(map[string]any)["summary"].(map[string]any); vatReturn.IsError || summary["can_mark_filed"] != false || summary["has_unclassified_vat"] != true {
		t.Fatalf("vat_return_get with unclassified VAT: %+v", vatReturn)
	}
	posting := postings[0].PostingID
	wantCode("journal_vat_classify", `{"posting_id":`+itoa(posting)+`,"vat_class":"input_deductible","vat_rate_bp":2400,"vat_base_cents":10000}`, "vat_rate_not_valid_on_tax_date")
	if result := call("journal_vat_classify", `{"posting_id":`+itoa(posting)+`,"vat_class":"input_deductible","vat_rate_bp":2550,"vat_base_cents":10000}`); result.IsError {
		t.Fatalf("journal_vat_classify: %+v", result)
	}
	wantCode("journal_vat_classify", `{"posting_id":`+itoa(posting)+`,"vat_class":"settlement"}`, "invalid_vat_classification")
	wantCode("journal_entry_create", `{"support_reference":"Archive #1","date":"2026-02-03","description":"Bad class","lines":[{"account_code":"6100","debit_cents":100,"credit_cents":0,"vat_class":"input_deductible","vat_rate_bp":2550},{"account_code":"1910","debit_cents":0,"credit_cents":100}]}`, "invalid_vat_classification")
	wantCode("journal_entry_create", `{"support_reference":"Archive #1","date":"2026-02-03","description":"Missing rate","lines":[{"account_code":"6100","debit_cents":100,"credit_cents":0},{"account_code":"2960","debit_cents":0,"credit_cents":100,"vat_class":"reverse_charge_eu_goods"}]}`, "invalid_vat_classification")
	if _, err = database.Exec(`UPDATE company SET vat_end_date = '2026-02-28'`); err != nil {
		t.Fatal(err)
	}
	wantCode("purchase_invoice_create", `{"supplier_name":"Y","date":"2026-03-01","due_date":"2026-03-20","vat_treatment":"eu_services","lines":[{"description":"Service","account_code":"6100","unit_price_cents":10000,"vat_rate_bp":2550}]}`, "invalid_vat_date")
	wantCode("journal_entry_create", `{"support_reference":"Archive #1","date":"2026-03-01","description":"Late VAT","lines":[{"account_code":"1918","debit_cents":100,"credit_cents":0,"vat_class":"input_deductible","vat_rate_bp":2550},{"account_code":"1910","debit_cents":0,"credit_cents":100}]}`, "invalid_vat_date")
	wantCode("journal_entry_reverse", `{"entry_id":`+itoa(postings[0].EntryID)+`,"reverse_date":"2026-03-01"}`, "invalid_vat_date")
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
