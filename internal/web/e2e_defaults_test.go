package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestChartAndProductDefaultsForms(t *testing.T) {
	srv, db := newTestServer(t)
	ctx := t.Context()
	if _, err := db.Exec(`INSERT INTO company (id, name, business_id, vat_registered, vat_period, fy_start_month, created_at, onboarded_at)
		VALUES (1,'Test Oy','1234567-1',1,'monthly',1,'2024-01-01','2024-01-01')`); err != nil {
		t.Fatal(err)
	}
	uid, err := auth.CreateUser(ctx, db, "defaults@example.com", "Admin", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, sess, err := auth.CreateSession(ctx, db, uid)
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()
	perform := func(req *http.Request, status int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		req.Header.Set("X-CSRF-Token", sess.CSRFToken)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", req.Method, req.URL, res.Code, status, res.Body)
		}
		for _, want := range contains {
			if !strings.Contains(res.Body.String(), want) {
				t.Fatalf("%s: missing %q in response", req.URL, want)
			}
		}
		return res
	}
	get := func(path string, status int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		return perform(httptest.NewRequest(http.MethodGet, path, nil), status, contains...)
	}
	post := func(path string, form url.Values, status int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return perform(r, status, contains...)
	}
	account := func(code string) ledger.Account {
		t.Helper()
		a, loadErr := ledger.GetAccountByCode(ctx, db, code)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		return a
	}
	get("/accounts", http.StatusOK, "/accounts/validate-chart")
	sale := account("4000")
	editPath := fmt.Sprintf("/accounts/%d/edit", sale.ID)
	get(editPath, http.StatusOK, `name="default_description"`, `name="vat_rate_family"`)
	form := url.Values{"role": {"sales"}, "pma_group": {"cash"}, "default_description": {"Default design"},
		"vat_treatment": {"domestic"}, "vat_rate_family": {"middle"}}
	post(editPath, form, http.StatusUnprocessableEntity, "4000", "cash")
	form.Set("pma_group", "turnover")
	post(editPath, form, http.StatusSeeOther)
	var detail string
	if scanErr := db.QueryRow(`SELECT detail FROM audit_log WHERE action='account_settings_updated' AND entity_id=?`, sale.ID).Scan(&detail); scanErr != nil || !strings.Contains(detail, `"standard" -> "middle"`) || !strings.Contains(detail, `"" -> "Default design"`) {
		t.Fatalf("default edit audit: %q, %v", detail, scanErr)
	}
	product := url.Values{"name": {"Web design"}, "description": {"Design hours"}, "sale_account_id": {fmt.Sprint(sale.ID)},
		"purchase_account_id": {fmt.Sprint(account("6100").ID)}, "unit": {"h"}, "unit_price": {"25.00"}, "active": {"1"}}
	post("/products", product, http.StatusSeeOther)
	list, err := invoicing.ListProducts(ctx, db, false)
	if err != nil || len(list) != 1 {
		t.Fatalf("created product: %+v, %v", list, err)
	}
	get("/products", http.StatusOK, "Web design")
	get("/sales/new", http.StatusOK, `data-line-product`, "Web design", `data-default-description="Default design"`)
	get("/purchases/new", http.StatusOK, `data-line-product`, "Web design")
	get("/journal/new", http.StatusOK, `data-vat-class="output_domestic"`, `data-vat-class="input_deductible"`)
	post("/journal", url.Values{"description": {"Manual receivable"}, "date": {"2026-01-03"},
		"support_reference": {"Test voucher"}, "line_account_id": {fmt.Sprint(account("1700").ID), fmt.Sprint(sale.ID)},
		"line_debit": {"25.00", ""}, "line_credit": {"", "25.00"}}, http.StatusUnprocessableEntity, "control accounts")
	linePath := fmt.Sprintf("/products/%d/line-defaults?date=", list[0].ID)
	readLine := func(date string) invoicing.LineDefaults {
		t.Helper()
		res := get(linePath+date, http.StatusOK)
		var line invoicing.LineDefaults
		if decodeErr := json.Unmarshal(res.Body.Bytes(), &line); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		return line
	}
	l := readLine("2025-12-31")
	if l.AccountID != sale.ID || l.UnitPriceCents != 2500 || l.VATRateBP != 1400 || l.Description != "Design hours" {
		t.Fatalf("product preview: %+v", l)
	}
	if next := readLine("2026-01-01"); next.VATRateBP != 1350 {
		t.Fatalf("rate at next tax date: %+v", next)
	}
	line := url.Values{"customer_name": {"Buyer"}, "date": {"2025-12-31"}, "due_date": {"2026-01-15"},
		"line_description": {l.Description}, "line_unit": {l.Unit}, "line_unit_price": {"25.00"}, "line_qty": {"1"},
		"line_vat_rate_bp": {fmt.Sprint(l.VATRateBP)}, "line_vat_code": {l.VATCode}, "line_account_id": {fmt.Sprint(l.AccountID)}}
	draft := post("/sales", line, http.StatusSeeOther).Header().Get("Location")
	productEdit := fmt.Sprintf("/products/%d/edit", list[0].ID)
	get(productEdit, http.StatusOK, "Design hours")
	product.Del("active")
	post(productEdit, product, http.StatusSeeOther)
	get(linePath+"2025-12-31", http.StatusUnprocessableEntity)
	get(draft, http.StatusOK, "Design hours", `name="line_unit" value="h"`)
	line.Set("line_account_id", fmt.Sprint(account("1700").ID))
	post("/sales", line, http.StatusUnprocessableEntity, "control accounts")

	var data bytes.Buffer
	writer := multipart.NewWriter(&data)
	f, err := writer.CreateFormFile("chart", "custom.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprint(f, `[{"code":"4505","type":"income","role":"sales"},{"code":"1208","type":"asset","role":"fixed_asset","pma_group":"cash"}]`)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/accounts/validate-chart", &data)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	perform(req, http.StatusUnprocessableEntity, "4505", "1208")

	if _, err := db.Exec(`UPDATE accounts SET pma_group='unmapped' WHERE code='6200'`); err != nil {
		t.Fatal(err)
	}
	get("/reports/income-statement", http.StatusUnprocessableEntity, "6200", "unmapped")
}
