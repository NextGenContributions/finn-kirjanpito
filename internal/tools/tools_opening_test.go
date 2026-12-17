package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestOpeningTools(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err = database.Exec(`INSERT INTO company (id, name, business_id, vat_number, address, vat_registered, vat_period, fy_start_month, created_at) VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', 'Testikatu 1, 00100 Helsinki', 1, 'quarterly', 1, '2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	userID, err := auth.CreateUser(ctx, database, "opening@example.com", "Test", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, Scope: "write", User: auth.User{ID: userID, Role: "admin"}, Actor: ledger.AuditActor{Source: "mcp"}, Confirmed: true}
	r := NewRegistry()
	call := func(name, args string) ToolResult {
		t.Helper()
		return r.Execute(ctx, cc, name, json.RawMessage(args))
	}

	imported := call("opening_items_import", `{"kind":"receivables","csv":"customer;invoice_number;date;due_date;amount\nAsiakas Oy;OLD-1;1.12.2025;31.12.2025;300,00\n"}`)
	if imported.IsError {
		t.Fatalf("import: %+v", imported)
	}
	if bad := call("opening_items_import", `{"kind":"payables","csv":"supplier;reference;date;due_date;amount\nX;1;2025-12-01;;abc\n"}`); bad.ErrorCode != "invalid_csv" {
		t.Fatalf("bad csv: %+v", bad)
	}

	const base = `"cutover_date":"2026-01-01","source_note":"Balance sheet 31.12.2025","receivables":[{"customer":"Asiakas Oy","invoice_number":"OLD-1","date":"2025-12-01","amount_cents":30000}]`
	mismatch := `{` + base + `,"balances":[{"account_code":"1910","amount_cents":70000},{"account_code":"1700","amount_cents":40000},{"account_code":"2080","amount_cents":110000}]}`
	prev := call("opening_balance_preview", mismatch)
	var p ledger.OpeningPreview
	raw, _ := json.Marshal(prev.Data)
	if err := json.Unmarshal(raw, &p); err != nil || p.CanPost || len(p.Errors) != 1 || p.Errors[0].Code != "receivables_mismatch" {
		t.Fatalf("mismatch preview: %+v %v", p.Errors, err)
	}
	refused := call("opening_balance_create", `{"preview_digest":"`+p.Digest+`",`+mismatch[1:])
	if refused.ErrorCode != "opening_invalid" {
		t.Fatalf("mismatch create: %+v", refused)
	}
	unbalanced := `{` + base + `,"balances":[{"account_code":"1910","amount_cents":70000},{"account_code":"1700","amount_cents":30000},{"account_code":"2080","amount_cents":110000}]}`
	prev = call("opening_balance_preview", unbalanced)
	raw, _ = json.Marshal(prev.Data)
	_ = json.Unmarshal(raw, &p)
	if res := call("opening_balance_create", `{"preview_digest":"`+p.Digest+`",`+unbalanced[1:]); res.ErrorCode != "opening_invalid" {
		t.Fatalf("unbalanced create: %+v", res)
	}

	priorBS := `{` + base + `,"balances":[{"account_code":"1910","amount_cents":80000},{"account_code":"1700","amount_cents":30000},{"account_code":"2080","amount_cents":110000}],"comparative_balances":[{"account_code":"1910","amount_cents":90000}]}`
	prev = call("opening_balance_preview", priorBS)
	raw, _ = json.Marshal(prev.Data)
	p = ledger.OpeningPreview{}
	if err := json.Unmarshal(raw, &p); err != nil || p.CanPost || len(p.Errors) != 1 || p.Errors[0].Code != "comparative_balance_differs" {
		t.Fatalf("prior-year balance sheet preview: %+v %v", p.Errors, err)
	}

	good := `{` + base + `,"balances":[{"account_code":"1910","amount_cents":80000},{"account_code":"1700","amount_cents":30000},{"account_code":"2080","amount_cents":110000}]}`
	prev = call("opening_balance_preview", good)
	raw, _ = json.Marshal(prev.Data)
	_ = json.Unmarshal(raw, &p)
	if !p.CanPost {
		t.Fatalf("good preview: %+v", p.Errors)
	}
	if stale := call("opening_balance_create", `{"preview_digest":"`+mismatchDigest()+`",`+good[1:]); stale.ErrorCode != "opening_preview_stale" {
		t.Fatalf("stale digest: %+v", stale)
	}
	first := call("opening_balance_create", `{"preview_digest":"`+p.Digest+`",`+good[1:])
	if first.IsError {
		t.Fatalf("create: %+v", first)
	}
	second := call("opening_balance_create", `{"preview_digest":"`+p.Digest+`",`+good[1:])
	if second.IsError || second.Summary != "These opening balances were already posted; nothing was changed" {
		t.Fatalf("repeat create: %+v", second)
	}
	var invoices int
	if err := database.QueryRow(`SELECT COUNT(*) FROM sales_invoices WHERE opening_id IS NOT NULL`).Scan(&invoices); err != nil || invoices != 1 {
		t.Fatalf("opening invoices = %d, %v", invoices, err)
	}
	if res := call("opening_balance_create", `{"action":"skip","cutover_date":"2026-01-01","attestation":"x"}`); res.ErrorCode != "opening_already_posted" {
		t.Fatalf("skip after post: %+v", res)
	}
	if got := call("opening_balance_get", `{}`); got.IsError || got.Summary != "Opening balances posted at 2026-01-01" {
		t.Fatalf("get: %+v", got)
	}
}

func mismatchDigest() string {
	return "0000000000000000000000000000000000000000000000000000000000000000"
}
