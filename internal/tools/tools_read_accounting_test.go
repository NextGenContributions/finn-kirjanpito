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
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

func TestCompanyCalendarAndQuarterlyReturn(t *testing.T) {
	ctx := t.Context()
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, seedErr := database.Exec(`INSERT INTO company (id,name,business_id,vat_number,address,vat_registered,vat_period,fy_start_month,created_at)
			VALUES (1,'Existing Oy','1234567-1','FI12345671','Testikatu 1, 00100 Helsinki',1,'quarterly',1,'2024-01-01')`); seedErr != nil {
		t.Fatal(seedErr)
	}
	user, err := auth.CreateUser(ctx, database, "admin@example.test", "Admin", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, Scope: "write", User: auth.User{ID: user, Role: "admin"}}
	r := NewRegistry()
	call := func(name, args string) ToolResult {
		return r.Execute(ctx, cc, name, json.RawMessage(args))
	}
	expense, err := ledger.GetAccountByCode(ctx, database, "6100")
	if err != nil {
		t.Fatal(err)
	}
	// Post before correcting the calendar so both invoice and ledger filters matter.
	for _, date := range []string{"2025-08-14", "2025-08-15", "2025-09-16"} {
		id, err := invoicing.CreateSalesDraft(ctx, database, invoicing.SalesInvoiceInput{
			CustomerName: "Buyer", Date: date, DueDate: date,
			Lines: []invoicing.SalesLineInput{{Description: "Sale", QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := invoicing.FinaliseSalesInvoice(ctx, database, id, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := invoicingtest.PostPurchase(t, database, invoicing.PurchaseInvoiceInput{
			SupplierName: "Seller", Date: date, DueDate: date,
			Lines: []invoicing.PurchaseLineInput{{Description: "Purchase", AccountID: expense.ID, QtyMilli: 1000, UnitPriceCents: 2000, VATRateBP: 2550}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	const update = `{"name":"Existing Oy","business_id":"1234567-8","book_start_date":"2024-01-01","vat_start_date":"2025-08-15","vat_end_date":"2025-09-15"}`
	if got := call("company_update", update); got.ConfirmRequired == nil || len(got.ConfirmRequired.Details) != 3 {
		t.Fatalf("missing date changes: %+v", got)
	}
	cc.Confirmed = true
	if got := call("company_update", update); got.IsError {
		t.Fatalf("update: %+v", got)
	}
	company := call("company_get", `{}`).Data.(map[string]any)
	if company["vat_start_date"] != "2025-08-15" || company["vat_end_date"] != "2025-09-15" || company["book_start_date"] != "2024-01-01" {
		t.Fatalf("dates: %+v", company)
	}
	periods := call("vat_periods_list", `{"years":[2025]}`).Data.(map[string]any)["periods"].([]map[string]any)
	status, statusErr := reports.GetYearEndStatus(ctx, database, 2025)
	if statusErr != nil || len(periods) != 1 || periods[0]["code"] != "2025-Q3" || status.UnfiledVATCount != len(periods) {
		t.Fatalf("periods=%+v unfiled=%d err=%v", periods, status.UnfiledVATCount, statusErr)
	}
	sum := call("vat_return_get", `{"period":"2025-Q3"}`).Data.(map[string]any)["summary"].(map[string]any)
	if sum["total_sales_net_cents"] != int64(10000) || sum["total_purchases_net_cents"] != int64(2000) || sum["net_payable_cents"] != int64(2040) || sum["has_ledger_variance"] != false {
		t.Fatalf("unclipped return: %+v", sum)
	}
}

func TestAccountingReadToolsAndVATFiling(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	_, err = database.Exec(`INSERT INTO company (id, name, business_id, vat_number, address, vat_registered, vat_period, fy_start_month, created_at) VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', 'Testikatu 1, 00100 Helsinki', 1, 'quarterly', 1, '2026-01-01')`)
	if err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(context.Background(), database, "accounting@example.com", "Accountant", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, Scope: "read", User: auth.User{ID: userID, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp", TokenName: "Accounting", ConversationID: "test"}}
	r := NewRegistry()
	call := func(name, args string) ToolResult {
		t.Helper()
		return r.Execute(context.Background(), cc, name, json.RawMessage(args))
	}
	for _, tc := range []struct{ name, args, key string }{
		{"company_get", `{}`, "business_id"},
		{"period_locks_list", `{}`, "locks"},
		{"audit_log_list", `{}`, "entries"},
		{"vat_periods_list", `{"years":[2026]}`, "periods"},
		{"vat_return_export_csv", `{"period":"2026-Q1"}`, "csv_content"},
		{"report_trial_balance", `{}`, "report"},
		{"report_income_statement", `{}`, "report"},
		{"report_balance_sheet", `{}`, "report"},
		{"report_monthly_pl", `{"fy_year":2026}`, "report"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := call(tc.name, tc.args)
			if result.IsError {
				t.Fatalf("call: %+v", result)
			}
			data, ok := result.Data.(map[string]any)
			if !ok || data[tc.key] == nil {
				t.Fatalf("missing %s: %+v", tc.key, result)
			}
			if invalid := call(tc.name, `{"unknown":true}`); invalid.ErrorCode != "invalid_arguments" {
				t.Fatalf("unknown field: %+v", invalid)
			}
		})
	}
	csv := call("report_monthly_pl", `{"fy_year":2026,"format":"csv"}`)
	if csv.IsError || !strings.Contains(csv.Data.(map[string]any)["csv_content"].(string), "2026") {
		t.Fatalf("CSV report: %+v", csv)
	}
	if result := call("report_balance_sheet", `{"as_of_date":"2026-02-30"}`); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("invalid date: %+v", result)
	}
	if result := call("vat_return_export_csv", `{"period":"2026-Q5"}`); result.ErrorCode != "invalid_arguments" {
		t.Fatalf("invalid period: %+v", result)
	}
	cc.User.Role = "member"
	if result := call("audit_log_list", `{}`); result.ErrorCode != "admin_required" {
		t.Fatalf("audit access: %+v", result)
	}
	cc.User.Role = "admin"
	if result := call("vat_period_mark_filed", `{"period":"2026-Q1"}`); result.ErrorCode != "insufficient_scope" {
		t.Fatalf("write scope: %+v", result)
	}
	cc.Scope = "write"
	review := call("vat_return_get", `{"period":"2026-Q1"}`).Data.(map[string]any)["summary"].(map[string]any)
	if review["no_activity_056"] != true || len(review["mytax_boxes"].(map[string]int64)) != 0 {
		t.Fatalf("nil return must report only 056: %+v", review)
	}
	args := fmt.Sprintf(`{"period":"2026-Q1","input_digest":%q}`, review["input_digest"])
	if result := call("vat_return_confirm", args); result.ConfirmRequired == nil {
		t.Fatalf("confirmation: %+v", result)
	}
	locks, err := ledger.ListPeriodLocks(context.Background(), database)
	if err != nil || len(locks) != 0 {
		t.Fatalf("unconfirmed locks: %+v %v", locks, err)
	}
	cc.Confirmed = true
	for _, tool := range []string{"vat_return_confirm", "vat_period_mark_filed"} {
		for _, invalid := range []string{`{"period":"2026-Q1"}`, `{"period":"2026-Q1","input_digest":""}`} {
			if got := call(tool, invalid); got.ErrorCode != "invalid_arguments" {
				t.Fatalf("%s accepted missing review: %+v", tool, got)
			}
		}
	}
	if got := call("vat_return_confirm", fmt.Sprintf(`{"period":"2026-Q1","input_digest":%q}`, strings.Repeat("0", 64))); got.ErrorCode != "vat_return_stale" {
		t.Fatalf("stale review: %+v", got)
	}
	result := call("vat_return_confirm", args)
	if result.IsError || !reflect.DeepEqual(result.DirtyKeys, []string{"vat", "deadlines", "dashboard", "settings", "yearend", "journal", "reports"}) {
		t.Fatalf("file: %+v", result)
	}
	locks, err = ledger.ListPeriodLocks(context.Background(), database)
	if err != nil || len(locks) != 3 {
		t.Fatalf("filed locks: %+v %v", locks, err)
	}
	var source, conversation string
	if err := database.QueryRow(`SELECT actor_source, conversation_id FROM audit_log WHERE action = 'vat_period_filed'`).Scan(&source, &conversation); err != nil || source != "mcp" || conversation != "test" {
		t.Fatalf("audit: %s %s %v", source, conversation, err)
	}
	if repeat := call("vat_period_mark_filed", args); repeat.IsError {
		t.Fatalf("MCP re-confirmation: %+v", repeat)
	}
	export := call("vat_return_export_csv", `{"period":"2026-Q1","revision":1}`)
	if export.IsError {
		t.Fatalf("revision export: %+v", export)
	}
	revisionCSV := export.Data.(map[string]any)["csv_content"].(string)
	if !strings.Contains(revisionCSV, "not_a_submission_file") || !strings.Contains(revisionCSV, "R0,field,056,no_activity") || strings.Contains(revisionCSV, "R0,field,308") {
		t.Fatalf("nil revision summary: %s", revisionCSV)
	}
	local := call("vat_return_get", `{"period":"2026-Q1"}`).Data.(map[string]any)["summary"].(map[string]any)
	if local["stage"] != "confirmed" || local["is_filed"] != false || local["next_step"] != "submit" {
		t.Fatalf("local confirmation or export implied submission: %+v", local)
	}
	if got := call("vat_return_submit", `{"period":"2026-Q1","revision":1,"action":"submit","date":"2026-04-20","channel":"paper","vero_reference":"VERO-1"}`); got.IsError {
		t.Fatalf("paper filing: %+v", got)
	}
	if repeat := call("vat_return_confirm", args); repeat.IsError || repeat.Data.(map[string]any)["stage"] != "submitted" {
		t.Fatalf("repeat confirmation lost the external stage: %+v", repeat)
	}
}
