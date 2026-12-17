package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

func TestPaymentAllocationWebAndToolAgree(t *testing.T) {
	srv, database := newTestServer(t)
	ctx := t.Context()
	if _, err := database.Exec(`
		INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, address, created_at, onboarded_at)
		VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', 1, 'quarterly', 1, 'Testikatu 1, 00100 Helsinki', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO contacts (id, type, name, address, created_at) VALUES (1, 'customer', 'Asiakas Oy', 'Asiakaskatu 2, 00200 Helsinki', '2026-01-01T00:00:00Z');`); err != nil {
		t.Fatal(err)
	}
	uid, err := auth.CreateUser(ctx, database, "alloc@example.com", "Admin", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, sess, err := auth.CreateSession(ctx, database, uid)
	if err != nil {
		t.Fatal(err)
	}
	perform := func(method, path string, form url.Values, status int, contains ...string) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		req.Header.Set("X-CSRF-Token", sess.CSRFToken)
		req.Header.Set("Accept-Language", "en")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		body := w.Body.String()
		assertCleanHTML(t, path, body)
		for _, want := range contains {
			if !strings.Contains(body, want) {
				t.Fatalf("%s %s: missing %q", method, path, want)
			}
		}
		return body
	}
	cc := tools.CallContext{DB: database, FileStore: srv.fileStore, User: auth.User{ID: uid, Role: "admin"}, Scope: "write",
		Confirmed: true, Actor: ledger.AuditActor{Source: "mcp"}}
	tool := func(name string, args any) tools.ToolResult {
		t.Helper()
		raw, marshalErr := json.Marshal(args)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return srv.tools.Execute(ctx, cc, name, raw)
	}
	okTool := func(name string, args any) map[string]any {
		t.Helper()
		res := tool(name, args)
		if res.IsError || res.ConfirmRequired != nil {
			t.Fatalf("%s: %+v", name, res)
		}
		return res.Data.(map[string]any)
	}

	cid := int64(1)
	sale := func(net int64) (int64, invoicing.SalesInvoiceDetail) {
		t.Helper()
		id, saleErr := invoicing.CreateSalesDraft(ctx, database, invoicing.SalesInvoiceInput{ContactID: &cid, CustomerName: "Asiakas Oy",
			Date: "2026-04-10", DueDate: "2026-04-24", VATTreatment: "domestic",
			Lines: []invoicing.SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: net, VATRateBP: 2550}}}, &uid)
		if saleErr != nil {
			t.Fatal(saleErr)
		}
		if _, saleErr = invoicing.FinaliseSalesInvoice(ctx, database, id, &uid); saleErr != nil {
			t.Fatal(saleErr)
		}
		inv, saleErr := invoicing.GetSalesInvoice(ctx, database, id)
		if saleErr != nil {
			t.Fatal(saleErr)
		}
		return id, inv
	}
	aID, a := sale(10000) // 125.50
	bID, b := sale(20000) // 251.00
	fee := int64(150)
	res, err := database.Exec(`INSERT INTO bank_transactions (date, amount_cents, description, imported_at) VALUES ('2026-04-20', ?, 'Asiakas Oy batch', '2026-04-30T00:00:00Z')`,
		5000+b.TotalGrossCents-fee)
	if err != nil {
		t.Fatal(err)
	}
	row, _ := res.LastInsertId()
	page := fmt.Sprintf("/bank/%d", row)

	perform(http.MethodGet, "/bank", nil, http.StatusOK, page, "Allocate")
	perform(http.MethodGet, page, nil, http.StatusOK, a.Number, b.Number, "Apply allocation", "Bank fee")

	// Web preview and tool preview of the same allocation post the same lines; neither writes.
	form := url.Values{"action": {"preview"}, fmt.Sprintf("amount_%d", aID): {"50.00"}}
	perform(http.MethodPost, page+"/allocate", form, http.StatusOK, "allocation-preview", "50.00")
	toolPreview := okTool("bank_transaction_match_invoice", map[string]any{"txn_id": row, "preview": true,
		"allocations": []map[string]any{{"invoice_id": aID, "amount_cents": 5000}}})
	if toolPreview["bank_amount_cents"].(int64) != 5000 || len(toolPreview["postings"].([]map[string]any)) != 2 {
		t.Fatalf("tool preview: %+v", toolPreview)
	}
	if inv, _ := invoicing.GetSalesInvoice(ctx, database, aID); inv.PaidCents != 0 {
		t.Fatalf("preview wrote a payment: %+v", inv)
	}

	// Over-allocation is refused on the web as by the tool.
	over := url.Values{"action": {"apply"}, fmt.Sprintf("amount_%d", aID): {money.FormatAmount(a.TotalGrossCents+1, "en")}}
	perform(http.MethodPost, page+"/allocate", over, http.StatusUnprocessableEntity, "exceeds")
	if r := tool("bank_transaction_match_invoice", map[string]any{"txn_id": row, "allocations": []map[string]any{{"invoice_id": aID, "amount_cents": a.TotalGrossCents + 1}}}); r.ErrorCode != "over_allocation" {
		t.Fatalf("tool over-allocation: %+v", r)
	}
	if r := tool("bank_transaction_match_invoice", map[string]any{"txn_id": row, "allocations": []map[string]any{{"invoice_id": aID, "amount_cents": 0}}}); r.ErrorCode != "invalid_arguments" {
		t.Fatalf("tool zero allocation: %+v", r)
	}

	// Web applies the partial payment; the tool reads the same state.
	form.Set("action", "apply")
	perform(http.MethodPost, page+"/allocate", form, http.StatusSeeOther)
	view := okTool("bank_transaction_allocations_get", map[string]any{"txn_id": row})
	txn := view["transaction"].(map[string]any)
	if txn["allocated_cents"].(int64) != 5000 || !txn["partially_allocated"].(bool) {
		t.Fatalf("tool view after web allocation: %+v", txn)
	}
	got := okTool("sales_invoice_get", map[string]any{"invoice_id": aID})
	invData := got["invoice"].(map[string]any)
	if invData["display_status"] != "partially_paid" || invData["outstanding_gross_cents"].(int64) != a.TotalGrossCents-5000 {
		t.Fatalf("tool invoice after web allocation: %+v", invData)
	}
	perform(http.MethodGet, fmt.Sprintf("/sales/%d", aID), nil, http.StatusOK, "Partially paid", money.FormatEUR(a.TotalGrossCents-5000, "en"), page)

	// The tool allocates the rest of the row to B, less a bank fee; the web shows it.
	alloc := okTool("bank_transaction_match_invoice", map[string]any{"txn_id": row,
		"allocations": []map[string]any{{"invoice_id": bID, "amount_cents": b.TotalGrossCents}},
		"residuals":   []map[string]any{{"kind": "bank_fee", "amount_cents": fee, "account_code": "6300"}}})
	allocB := alloc["allocation"].(invoicing.Allocation)
	perform(http.MethodGet, page, nil, http.StatusOK, "Bank fee (6300)", "Matched")
	perform(http.MethodGet, fmt.Sprintf("/sales/%d", bID), nil, http.StatusOK, "Paid")

	// Undo through the tool needs confirmation, then reopens A; the web shows the reason.
	firstAlloc := view["allocations"].([]invoicing.Allocation)[0]
	cc.Confirmed = false
	if r := tool("payment_undo", map[string]any{"allocation_id": firstAlloc.ID, "reason": "wrong customer"}); r.ConfirmRequired == nil {
		t.Fatalf("undo without confirmation: %+v", r)
	}
	cc.Confirmed = true
	okTool("payment_undo", map[string]any{"allocation_id": firstAlloc.ID, "reason": "wrong customer"})
	perform(http.MethodGet, fmt.Sprintf("/sales/%d", aID), nil, http.StatusOK, "Undone", "wrong customer", money.FormatEUR(a.TotalGrossCents, "en"))

	// Undo on the web requires a reason, then reopens B.
	undo := fmt.Sprintf("/payments/allocations/%d/undo", allocB.ID)
	perform(http.MethodPost, undo, url.Values{"return": {fmt.Sprintf("/sales/%d", bID)}}, http.StatusUnprocessableEntity, "reason")
	perform(http.MethodPost, undo, url.Values{"return": {fmt.Sprintf("/sales/%d", bID)}, "reason": {"batch misread"}}, http.StatusSeeOther)
	if r := okTool("sales_invoice_get", map[string]any{"invoice_id": bID})["invoice"].(map[string]any); r["status"] != "sent" {
		t.Fatalf("B after web undo: %+v", r)
	}
	items := okTool("open_items_get", map[string]any{"as_of": "2026-04-30"})
	if !items["reconciled"].(bool) {
		t.Fatalf("open items: %+v", items)
	}

	// Supplier side: a partial payment by hand on the web, visible to the tool.
	pid, err := invoicingtest.PostPurchase(t, database, invoicing.PurchaseInvoiceInput{SupplierName: "Cloud Oy", InvoiceRef: "CLD-1",
		Date: "2026-04-10", DueDate: "2026-04-24", VATTreatment: "domestic",
		Lines: []invoicing.PurchaseLineInput{{Description: "Hosting", AccountID: mustAccountID(t, srv, "6100"), QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}}})
	if err != nil {
		t.Fatal(err)
	}
	perform(http.MethodPost, fmt.Sprintf("/purchases/%d/pay", pid), url.Values{"pay_date": {"2026-04-21"}, "amount": {"20.00"}}, http.StatusSeeOther)
	perform(http.MethodGet, fmt.Sprintf("/purchases/%d", pid), nil, http.StatusOK, "Partially paid", "Recorded by hand")
	if p := okTool("purchase_invoice_get", map[string]any{"invoice_id": pid}); p["invoice"].(map[string]any)["outstanding_cents"].(int64) != 12550-2000 {
		t.Fatalf("purchase via tool: %+v", p["invoice"])
	}
}

func mustAccountID(t *testing.T, srv *Server, code string) int64 {
	t.Helper()
	a, err := ledger.GetAccountByCode(t.Context(), srv.db, code)
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}
