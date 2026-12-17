package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

func TestAppendixARegistry(t *testing.T) {
	names := strings.Fields(`context_get company_get company_update accounts_list account_create account_archive account_update_settings
	product_list product_create product_update
	contacts_list contact_get contact_create contact_update sales_invoices_list sales_invoice_get
	sales_invoice_create_draft sales_invoice_update_draft sales_invoice_finalise sales_invoice_mark_paid
	sales_invoice_credit sales_credit_notes_list sales_credit_note_get sales_document_record_delivery purchase_invoices_list purchase_invoice_get purchase_invoice_create
	purchase_invoice_attach_voucher purchase_invoice_mark_paid purchase_invoice_reverse journal_entries_list
	purchase_draft_create purchase_documents_list purchase_document_verify purchase_document_remove purchase_draft_archive purchase_import_extract purchase_import_commit
	journal_entry_get journal_entry_create journal_entry_reverse journal_entry_attach_voucher journal_vat_classify bank_status_get
	bank_import_preview bank_import_commit bank_transactions_list bank_transaction_match_invoice
	bank_transaction_create_entry bank_transaction_ignore payment_undo bank_transaction_allocations_get open_items_get vat_periods_list vat_return_get vat_return_export_csv
	vat_return_confirm vat_period_mark_filed report_trial_balance report_income_statement report_balance_sheet report_monthly_pl reports_books_export
	yearend_status_get yearend_assets_list yearend_asset_create yearend_asset_update yearend_asset_delete
	yearend_post_depreciation yearend_post_closing yearend_notes_get yearend_notes_save yearend_lock_year
	yearend_statements_pack_get balance_specification_get deadlines_list deadline_set_status period_locks_list docs_search docs_read
	glossary_get audit_log_list memory_read memory_update web_search web_scrape page_context_refresh
	vat_return_submit vat_return_correct vat_settlement
	eu_sales_list_get eu_sales_list_confirm eu_sales_list_correct eu_sales_list_submit
	yearend_readiness_get yearend_attest yearend_adoption_record yearend_filing_record
	asset_list asset_create asset_update asset_post_depreciation asset_dispose accrual_create accrual_cancel accrual_run
	income_tax_get income_tax_preview income_tax_adjustments income_tax_post
	opening_balance_get opening_balance_preview opening_balance_create opening_items_import`)
	r := NewRegistry()
	if len(r.tools) != len(names) {
		t.Fatalf("registered tools: expected %d, registered %d", len(names), len(r.tools))
	}
	for _, name := range names {
		if _, ok := r.tools[name]; !ok {
			t.Errorf("missing tool %s", name)
		}
	}
}

func TestServiceTools(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, execErr := database.Exec(`INSERT INTO company (id, name, business_id, vat_number, address, vat_registered, vat_period, fy_start_month, created_at) VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', 'Testikatu 1, 00100 Helsinki', 1, 'monthly', 1, '2026-01-01')`); execErr != nil {
		t.Fatal(execErr)
	}
	id, err := auth.CreateUser(ctx, database, "service@example.com", "Service", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, Scope: "write", User: auth.User{ID: id, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp", ConversationID: "service-test"}, Confirmed: true}
	r := NewRegistry()
	call := func(name, args string) ToolResult {
		t.Helper()
		return r.Execute(ctx, cc, name, json.RawMessage(args))
	}
	ok := func(name, args, action string, dirty []string) map[string]any {
		t.Helper()
		result := call(name, args)
		if result.IsError || result.ConfirmRequired != nil || !reflect.DeepEqual(result.DirtyKeys, dirty) {
			t.Fatalf("%s: %+v", name, result)
		}
		if action != "" {
			var source, conversation string
			if err := database.QueryRow(`SELECT actor_source, conversation_id FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, action).Scan(&source, &conversation); err != nil || source != "mcp" || conversation != "service-test" {
				t.Fatalf("%s audit: %q %q %v", name, source, conversation, err)
			}
		}
		data, isMap := result.Data.(map[string]any)
		if !isMap {
			t.Fatalf("%s data: %+v", name, result.Data)
		}
		return data
	}
	hasJSONField := func(value any, field string) {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil || !strings.Contains(string(encoded), `"`+field+`":`) {
			t.Fatalf("missing JSON field %s: %s (%v)", field, encoded, err)
		}
	}
	names := strings.Fields(`context_get company_update contact_create contact_update report_trial_balance report_income_statement report_balance_sheet report_monthly_pl vat_return_get deadlines_list deadline_set_status yearend_status_get yearend_assets_list yearend_asset_create yearend_asset_update yearend_asset_delete yearend_post_depreciation yearend_post_closing yearend_notes_get yearend_notes_save yearend_lock_year yearend_statements_pack_get yearend_readiness_get yearend_attest yearend_adoption_record yearend_filing_record`)
	for _, name := range names {
		if got := call(name, `{"unknown":true}`); got.ErrorCode != "invalid_arguments" {
			t.Fatalf("%s validation: %+v", name, got)
		}
		if r.tools[name].Mode != ModeRead {
			cc.Scope = "read"
			if got := call(name, `{}`); got.ErrorCode != "insufficient_scope" {
				t.Fatalf("%s scope: %+v", name, got)
			}
			cc.Scope = "write"
		}
	}
	cc.Scope = "read"
	firstContext := ok("context_get", `{}`, "", nil)
	if firstContext["attention"].(map[string]any)["unfiled_vat"].(int) == 0 {
		t.Fatal("context did not compute unsynced VAT deadlines")
	}
	var persisted int
	if err := database.QueryRow(`SELECT COUNT(*) FROM deadlines`).Scan(&persisted); err != nil || persisted != 0 {
		t.Fatalf("read-only context persisted deadlines: %d %v", persisted, err)
	}
	if result := call("deadlines_list", `{"sync":true}`); result.IsError {
		t.Fatalf("read-scope deadlines preview: %+v", result)
	}
	if err := database.QueryRow(`SELECT COUNT(*) FROM deadlines`).Scan(&persisted); err != nil || persisted != 0 {
		t.Fatalf("read-scope deadlines persisted rows: %d %v", persisted, err)
	}
	cc.Scope, cc.Confirmed = "write", false
	lockArgs := `{"year":2026,"pack_digest":"` + strings.Repeat("0", 64) + `","preparer":"P","signatories":"S","board_approved_on":"2027-02-01"}`
	for name, args := range map[string]string{"yearend_post_depreciation": `{"year":2026}`, "yearend_post_closing": `{"year":2026}`, "yearend_lock_year": lockArgs, "yearend_attest": `{"year":2026,"gate":"bank","reason":"r"}`} {
		if got := call(name, args); got.ConfirmRequired == nil {
			t.Fatalf("%s confirmation: %+v", name, got)
		}
	}
	cc.Confirmed = true
	cc.User.Role = "member"
	if got := call("company_update", `{"name":"Test","business_id":"123"}`); got.ErrorCode != "admin_required" {
		t.Fatalf("company admin: %+v", got)
	}
	cc.User.Role, cc.Confirmed = "admin", false
	ok("company_update", `{"name":"Edited Oy","business_id":"1234567-1","vat_period":"monthly"}`, "company_updated", []string{"settings", "dashboard", "deadlines", "vat"})
	update := `{"name":"Updated Oy","business_id":"1234567-1","vat_period":"quarterly"}`
	if got := call("company_update", update); got.ConfirmRequired == nil {
		t.Fatalf("company confirmation: %+v", got)
	}
	cc.Confirmed = true
	ok("company_update", update, "company_updated", []string{"settings", "dashboard", "deadlines", "vat"})
	contact := ok("contact_create", `{"type":"customer","name":"Example"}`, "contact_created", []string{"contacts"})
	ok("contact_update", fmt.Sprintf(`{"contact_id":%d,"type":"supplier","name":"Updated"}`, contact["id"].(int64)), "contact_updated", []string{"contacts"})
	invoice := ok("sales_invoice_create_draft", `{"customer_name":"Customer","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2550}]}`, "sales_draft_created", []string{"sales", "dashboard"})
	var auditCount int
	if err := database.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND entity = 'sales_invoices'`, invoice["id"]).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("draft audit rows = %d, err=%v; want exactly one", auditCount, err)
	}
	for _, invalid := range []string{
		`{"customer_name":"Customer","date":"2026-1-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2550}]}`,
		`{"customer_name":"Customer","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":0,"vat_rate_bp":2550}]}`,
		`{"customer_name":"Customer","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Work","unit_price_cents":10000,"vat_rate_bp":2500}]}`,
	} {
		if got := call("sales_invoice_create_draft", invalid); got.ErrorCode != "invalid_arguments" {
			t.Fatalf("invoice schema accepted invalid fields: %+v", got)
		}
	}
	ok("sales_invoice_finalise", fmt.Sprintf(`{"invoice_id":%d}`, invoice["id"].(int64)), "sales_invoice_finalised", []string{"sales", "journal", "vat", "dashboard", "deadlines"})
	contextData := ok("context_get", `{}`, "", nil)
	for _, key := range []string{"user", "company", "today", "fy_start", "fy_end", "rates", "kpis", "attention"} {
		if contextData[key] == nil {
			t.Fatalf("missing context %s", key)
		}
	}
	for _, report := range []struct{ name, field string }{
		{"report_trial_balance", "total_debit_cents"}, {"report_income_statement", "net_profit_cents"},
		{"report_balance_sheet", "total_assets_cents"}, {"report_monthly_pl", "total_net_cents"},
	} {
		value := ok(report.name, `{}`, "", nil)["report"]
		if value == nil {
			t.Fatalf("missing %s report", report.name)
		}
		hasJSONField(value, report.field)
		if ok(report.name, `{"format":"csv"}`, "", nil)["csv_content"] == "" {
			t.Fatalf("missing %s CSV", report.name)
		}
	}
	vatData := ok("vat_return_get", `{"period":"2026-Q1"}`, "", nil)["summary"].(map[string]any)
	if vatData["net_payable_cents"] == nil || vatData["net_payable_eur"] == nil || vatData["mytax_boxes"] == nil {
		t.Fatalf("VAT data: %+v", vatData)
	}
	if vatData["sales_vat_2550_cents"] != int64(2550) || vatData["mytax_boxes"].(map[string]int64)["301"] != 2550 ||
		vatData["box_rule_version"] != vat.BoxRuleVersion || vatData["status"] != vat.StatusReady {
		t.Fatalf("VAT sales amount: %+v", vatData)
	}
	if got := call("vat_return_get", `{"period":"2026-Q5"}`); got.ErrorCode != "invalid_arguments" {
		t.Fatalf("invalid VAT period: %+v", got)
	}
	deadlines := ok("deadlines_list", `{}`, "", nil)["deadlines"].([]map[string]any)
	var nonVAT, vatID int64
	for _, d := range deadlines {
		if d["kind"] == "vat" {
			vatID = d["id"].(int64)
		} else {
			nonVAT = d["id"].(int64)
		}
	}
	if nonVAT == 0 || vatID == 0 {
		t.Fatalf("deadlines: %+v", deadlines)
	}
	if got := call("deadline_set_status", fmt.Sprintf(`{"deadline_id":%d,"done":true}`, vatID)); got.ErrorCode != "vat_deadline_via_return" {
		t.Fatalf("VAT deadline: %+v", got)
	}
	if got := call("deadline_set_status", fmt.Sprintf(`{"deadline_id":%d,"done":true}`, nonVAT)); got.ErrorCode != "statutory_filing_via_year_end" {
		t.Fatalf("6B/PRH deadline marked done without filing evidence: %+v", got)
	}
	// A pre-P0.9 manual done mark carries no evidence and can still be undone.
	if _, execErr := database.Exec(`UPDATE deadlines SET status = 'done', done_at = '2026-01-01' WHERE id = ?`, nonVAT); execErr != nil {
		t.Fatal(execErr)
	}
	ok("deadline_set_status", fmt.Sprintf(`{"deadline_id":%d,"done":false}`, nonVAT), "deadline_reopened", []string{"deadlines", "dashboard"})
	ok("yearend_status_get", `{"year":2026}`, "", nil)
	ok("yearend_assets_list", `{"year":2026}`, "", nil)
	assetArgs := `"name":"Laptop","acquired_date":"2026-01-01","cost_cents":240000,"useful_life_years":4,"account_code":"1250"`
	if got := call("yearend_asset_create", `{"name":"Laptop","acquired_date":"2026-01-01","cost_cents":1,"useful_life_years":1}`); got.ErrorCode != "invalid_arguments" {
		t.Fatalf("asset without account: %+v", got)
	}
	asset := ok("yearend_asset_create", `{`+assetArgs+`}`, "asset_created", []string{"yearend"})
	hasJSONField(asset["asset"], "cost_cents")
	assetID := asset["id"].(int64)
	ok("yearend_asset_update", fmt.Sprintf(`{"asset_id":%d,%s}`, assetID, assetArgs), "asset_updated", []string{"yearend"})
	tmp := ok("yearend_asset_create", `{`+assetArgs+`}`, "asset_created", []string{"yearend"})
	deleteArgs := fmt.Sprintf(`{"asset_id":%d}`, tmp["id"].(int64))
	cc.Confirmed = false
	if got := call("yearend_asset_delete", deleteArgs); got.ConfirmRequired == nil {
		t.Fatalf("delete confirmation: %+v", got)
	}
	cc.Confirmed = true
	ok("yearend_asset_delete", deleteArgs, "asset_deleted", []string{"yearend"})
	account := ok("account_create", `{"code":"9999","name_fi":"Testitili","name_en":"Test account","type":"expense"}`, "account_created", []string{"accounts"})
	if account["account"] == nil {
		t.Fatalf("account_create return shape: %+v", account)
	}
	ok("yearend_notes_get", `{"year":2026}`, "", nil)
	ok("yearend_notes_save", `{"year":2026,"employee_avg":1}`, "yearend_notes_saved", []string{"yearend"})
	ok("yearend_post_depreciation", `{"year":2026}`, "yearend_depreciation_posted", []string{"yearend", "journal", "reports", "dashboard"})
	if got := call("yearend_asset_delete", fmt.Sprintf(`{"asset_id":%d}`, assetID)); got.ErrorCode != "asset_has_depreciations" {
		t.Fatalf("depreciated asset delete: %+v", got)
	}
	ok("yearend_post_closing", `{"year":2026}`, "yearend_closing_posted", []string{"yearend", "journal", "reports", "dashboard"})
	pack := ok("yearend_statements_pack_get", `{"year":2026}`, "", nil)
	hasJSONField(pack["company"], "business_id")
	hasJSONField(pack["status"], "fy_start_date")
	hasJSONField(pack["notes"], "employee_avg")
	for _, key := range []string{"company", "status", "income_statement", "balance_sheet", "trial_balance", "notes", "assets", "print_url", "disclaimer"} {
		if pack[key] == nil {
			t.Fatalf("missing pack %s", key)
		}
	}
	if pack["filed"] != false || pack["sealed"] != false || len(pack["review_digest"].(string)) != 64 {
		t.Fatalf("pack filing state: %+v", pack)
	}
	var filed int
	if err := database.QueryRow(`SELECT COUNT(*) FROM deadlines WHERE kind IN ('6b', 'prh') AND status = 'done'`).Scan(&filed); err != nil || filed != 0 {
		t.Fatalf("reading the pack marked a statutory filing done: %d %v", filed, err)
	}
	readiness := ok("yearend_readiness_get", `{"year":2026}`, "", nil)["readiness"].(reports.Readiness)
	if readiness.Ready {
		t.Fatalf("unfinished year reported ready: %+v", readiness)
	}
	lockArgs = `{"year":2026,"pack_digest":"` + pack["review_digest"].(string) + `","preparer":"P","signatories":"S","board_approved_on":"2026-12-31"}`
	if got := call("yearend_lock_year", lockArgs); got.ErrorCode != "year_not_ready" || !strings.Contains(got.Summary, "year_ended") {
		t.Fatalf("premature tool seal: %+v", got)
	}
	if got := call("yearend_attest", `{"year":2026,"gate":"bank","reason":"looks fine"}`); got.ErrorCode != "gate_not_attestable" {
		t.Fatalf("passing gate attested via tool: %+v", got)
	}
	if got := call("yearend_filing_record", `{"year":2026,"kind":"6b","stage":"submitted","channel":"omavero","date":"2026-12-01","reference":"X"}`); !got.IsError {
		t.Fatalf("filing recorded for an unsealed year: %+v", got)
	}
	if _, execErr := database.Exec(`CREATE TRIGGER reject_deadlines BEFORE INSERT ON deadlines BEGIN SELECT RAISE(ABORT, 'sync failed'); END`); execErr != nil {
		t.Fatal(execErr)
	}
	cc.Actor.Source = "agent"
	cc.PageContext = json.RawMessage(`{"route":"/help","title":"Help","resource":"help","summary":"Help summary"}`)
	pageContext := call("page_context_refresh", `{}`)
	pageData, validShape := pageContext.Data.(map[string]any)
	if !validShape || pageData["page_context"] == nil || pageData["entity_data"] == nil || pageData["page"] != nil || pageData["current"] != nil {
		t.Fatalf("page_context_refresh return shape: %+v", pageContext)
	}
	cc.Actor.Source = "mcp"
	failedSync := call("company_update", `{"name":"Saved despite sync error","business_id":"1234567-1"}`)
	if !failedSync.IsError || !strings.Contains(failedSync.Summary, "company updated") || !reflect.DeepEqual(failedSync.DirtyKeys, []string{"settings", "dashboard", "deadlines", "vat"}) {
		t.Fatalf("company partial failure: %+v", failedSync)
	}
}
