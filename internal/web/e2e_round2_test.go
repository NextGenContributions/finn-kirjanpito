package web

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func assertCleanHTML(t *testing.T, path, html string) {
	t.Helper()
	if strings.Contains(html, "MISSING:") {
		t.Fatalf("%s contains MISSING: i18n key", path)
	}
	if strings.Contains(html, "style=") {
		t.Fatalf("%s contains forbidden inline style=", path)
	}
}

func TestRound2EndToEndFlow(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := newNoRedirectClient(t)

	// 1. Setup company (VAT-registered, quarterly).
	resp, err := client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	setupHTML := readBody(t, resp)
	assertCleanHTML(t, "/setup", setupHTML)
	csrf := extractCSRFFromHTML(t, setupHTML)

	resp, err = client.PostForm(ts.URL+"/setup", url.Values{
		"csrf_token":             {csrf},
		"admin_name":             {"Matti Meikäläinen"},
		"admin_email":            {"matti@esimerkki.fi"},
		"admin_password":         {"correct-horse-battery-staple"},
		"admin_password_confirm": {"correct-horse-battery-staple"},
		"company_name":           {"Esimerkki Oy"},
		"business_id":            {"2345678-0"},
		"vat_registered":         {"1"},
		"vat_number":             {"FI23456780"},
		"address":                {"Esimerkkikatu 1, 00100 Helsinki"},
		"vat_period":             {"quarterly"},
		"fy_start_month":         {"1"},
		"bank_name":              {"Nordea Yritystili"},
	})
	if err != nil {
		t.Fatalf("POST /setup: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /setup status = %d, want 303", resp.StatusCode)
	}

	// Grab session CSRF from dashboard.
	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	dashHTML := readBody(t, resp)
	assertCleanHTML(t, "/", dashHTML)
	csrf = extractCSRFFromHTML(t, dashHTML)

	// 2. Add customer contact.
	resp, err = client.Get(ts.URL + "/contacts")
	if err != nil {
		t.Fatalf("GET /contacts: %v", err)
	}
	assertCleanHTML(t, "/contacts", readBody(t, resp))

	resp, err = client.PostForm(ts.URL+"/contacts", url.Values{
		"csrf_token":  {csrf},
		"type":        {"customer"},
		"name":        {"Asiakas Oy"},
		"business_id": {"3456789-0"},
		"vat_number":  {"FI34567890"},
		"email":       {"billing@asiakas.fi"},
		"address":     {"Mannerheimintie 1, 00100 Helsinki"},
	})
	if err != nil {
		t.Fatalf("POST /contacts: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /contacts status = %d, want 303", resp.StatusCode)
	}

	var customerID int64
	if scanErr := sqlDB.QueryRow(`SELECT id FROM contacts WHERE name = 'Asiakas Oy'`).Scan(&customerID); scanErr != nil {
		t.Fatalf("select customer: %v", scanErr)
	}

	// 3. Create + finalise sales invoice (2026-04-15, €1,000.00 net + 25.5% VAT = €1,255.00 gross).
	resp, err = client.Get(ts.URL + "/sales/new")
	if err != nil {
		t.Fatalf("GET /sales/new: %v", err)
	}
	assertCleanHTML(t, "/sales/new", readBody(t, resp))

	resp, err = client.PostForm(ts.URL+"/sales", url.Values{
		"csrf_token":       {csrf},
		"contact_id":       {strconv.FormatInt(customerID, 10)},
		"customer_name":    {"Asiakas Oy"},
		"date":             {"2026-04-15"},
		"due_date":         {"2026-04-29"},
		"vat_treatment":    {"domestic"},
		"line_description": {"Software architecture"},
		"line_qty":         {"1"},
		"line_unit_price":  {"1000.00"},
		"line_vat_rate_bp": {"2550"},
	})
	if err != nil {
		t.Fatalf("POST /sales: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /sales status = %d, want 303", resp.StatusCode)
	}
	salesLoc := resp.Header.Get("Location") // /sales/1

	resp, err = client.PostForm(ts.URL+salesLoc+"/finalise", url.Values{
		"csrf_token": {csrf},
	})
	if err != nil {
		t.Fatalf("POST finalise: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST finalise status = %d, want 303", resp.StatusCode)
	}

	// Printable invoice renders statutory fields cleanly.
	resp, err = client.Get(ts.URL + salesLoc + "/print")
	if err != nil {
		t.Fatalf("GET print: %v", err)
	}
	printHTML := readBody(t, resp)
	assertCleanHTML(t, salesLoc+"/print", printHTML)
	if !strings.Contains(printHTML, "2026-0001") || !strings.Contains(printHTML, "Esimerkki Oy") || !strings.Contains(printHTML, "1 255,00 €") {
		t.Fatalf("printable invoice missing expected content")
	}

	// 4. Ledger entry exists and balances.
	var jeID int64
	if scanErr := sqlDB.QueryRow(`SELECT journal_entry_id FROM sales_invoices WHERE number = '2026-0001'`).Scan(&jeID); scanErr != nil {
		t.Fatalf("select sales journal entry id: %v", scanErr)
	}
	resp, err = client.Get(ts.URL + fmt.Sprintf("/journal/%d", jeID))
	if err != nil {
		t.Fatalf("GET /journal/%d: %v", jeID, err)
	}
	jeHTML := readBody(t, resp)
	assertCleanHTML(t, "/journal/{id}", jeHTML)
	if !strings.Contains(jeHTML, "1700") || !strings.Contains(jeHTML, "4000") || !strings.Contains(jeHTML, "2960") {
		t.Fatalf("journal detail missing expected account codes")
	}

	// Unbalanced manual journal entry is refused with 422.
	acc1910, _ := ledger.GetAccountByCode(context.Background(), sqlDB, "1910")
	acc6100, _ := ledger.GetAccountByCode(context.Background(), sqlDB, "6100")
	resp, err = client.PostForm(ts.URL+"/journal", url.Values{
		"csrf_token":      {csrf},
		"date":            {"2026-04-16"},
		"description":     {"Bad manual entry"},
		"line_account_id": {strconv.FormatInt(acc1910.ID, 10), strconv.FormatInt(acc6100.ID, 10)},
		"line_debit":      {"100.00", ""},
		"line_credit":     {"", "90.00"},
	})
	if err != nil {
		t.Fatalf("POST unbalanced /journal: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unbalanced /journal status = %d, want 422", resp.StatusCode)
	}

	// 5. Purchase invoice (reverse charge) with PNG receipt upload -> authenticated /files/{id}.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("csrf_token", csrf)
	_ = mw.WriteField("supplier_name", "AWS EMEA")
	_ = mw.WriteField("invoice_ref", "AWS-123")
	_ = mw.WriteField("date", "2026-04-20")
	_ = mw.WriteField("due_date", "2026-05-04")
	_ = mw.WriteField("vat_treatment", "non_eu_services")
	_ = mw.WriteField("line_description", "Cloud compute")
	_ = mw.WriteField("line_account_id", strconv.FormatInt(acc6100.ID, 10))
	_ = mw.WriteField("line_qty", "1")
	_ = mw.WriteField("line_unit_price", "100.00")
	_ = mw.WriteField("line_vat_rate_bp", "2550")
	fw, _ := mw.CreateFormFile("receipt", "aws-receipt.png")
	_, _ = fw.Write(append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte("X"), 32)...))
	_ = mw.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/purchases", &mpBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("POST /purchases multipart: %v", err)
	}
	if body := readBody(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="verify"`) {
		t.Fatalf("missing staged receipt: %d", resp.StatusCode)
	}
	var draftID, docID int64
	if err = sqlDB.QueryRow(`SELECT draft_id,voucher_id FROM purchase_documents`).Scan(&draftID, &docID); err != nil {
		t.Fatal(err)
	}
	resp, err = client.Get(fmt.Sprintf("%s/files/%d", ts.URL, docID))
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, resp); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "\x89PNG") {
		t.Fatalf("cannot inspect original before verification: %d", resp.StatusCode)
	}
	form := url.Values{"csrf_token": {csrf}, "draft_id": {fmt.Sprint(draftID)}, "verify": {fmt.Sprint(docID)},
		"supplier_name": {"AWS EMEA"}, "invoice_ref": {"AWS-123"}, "date": {"2026-04-20"}, "due_date": {"2026-05-04"}, "vat_treatment": {"non_eu_services"},
		"line_description": {"Cloud compute"}, "line_account_id": {fmt.Sprint(acc6100.ID)}, "line_qty": {"1"}, "line_unit_price": {"100.00"}, "line_vat_rate_bp": {"2550"}}
	resp, err = client.PostForm(ts.URL+"/purchases", form)
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="revision" value="3"`) {
		t.Fatalf("missing verified receipt: %d", resp.StatusCode)
	}
	form.Del("verify")
	form.Set("revision", "3")
	resp, err = client.PostForm(ts.URL+"/purchases", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /purchases status = %d, want 303", resp.StatusCode)
	}

	var voucherID int64
	if scanErr := sqlDB.QueryRow(`SELECT voucher_id FROM purchase_invoices WHERE supplier_name = 'AWS EMEA'`).Scan(&voucherID); scanErr != nil {
		t.Fatalf("select voucher_id: %v", scanErr)
	}
	fileURL := fmt.Sprintf("%s/files/%d", ts.URL, voucherID)
	resp, err = client.Get(fileURL)
	if err != nil {
		t.Fatalf("GET /files/%d: %v", voucherID, err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("authenticated GET /files status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	// Unauthenticated request to /files/{id} redirects to /login.
	unauthClient := newNoRedirectClient(t)
	resp, err = unauthClient.Get(fileURL)
	if err != nil {
		t.Fatalf("unauth GET /files: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("unauth GET /files status = %d, want 303", resp.StatusCode)
	}

	// 6. VAT report for 2026-Q2 shows sales VAT (255.00 €) and reverse charge (25.50 € output & input).
	resp, err = client.Get(ts.URL + "/vat/2026-Q2")
	if err != nil {
		t.Fatalf("GET /vat/2026-Q2: %v", err)
	}
	vatHTML := readBody(t, resp)
	assertCleanHTML(t, "/vat/2026-Q2", vatHTML)
	if !strings.Contains(vatHTML, "255.00 €") || !strings.Contains(vatHTML, "25.50 €") {
		t.Fatalf("VAT report missing expected VAT amounts")
	}

	// 7. Mark sales invoice paid -> Dr 1910 / Cr 1700, then verify trial balance balances.
	resp, err = client.PostForm(ts.URL+salesLoc+"/pay", url.Values{
		"csrf_token": {csrf},
		"pay_date":   {"2026-04-25"},
	})
	if err != nil {
		t.Fatalf("POST pay: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST pay status = %d, want 303", resp.StatusCode)
	}

	tb, err := ledger.TrialBalance(context.Background(), sqlDB, "", "")
	if err != nil {
		t.Fatalf("TrialBalance: %v", err)
	}
	if !tb.Balanced || tb.TotalDebitCents == 0 || tb.TotalDebitCents != tb.TotalCreditCents {
		t.Fatalf("trial balance should balance and be non-zero: %+v", tb)
	}

	// 8. Check Finnish rendering & CSV exports + accounts page.
	resp, err = client.PostForm(ts.URL+"/lang", url.Values{
		"csrf_token": {csrf},
		"lang":       {"fi"},
		"next":       {"/"},
	})
	if err != nil {
		t.Fatalf("POST /lang fi: %v", err)
	}
	_ = readBody(t, resp)

	for _, p := range []string{"/", "/accounts", "/contacts", "/sales", "/purchases", "/journal", "/vat", "/vat/2026-Q2"} {
		resp, err = client.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", p, resp.StatusCode)
		}
		assertCleanHTML(t, p, body)
	}

	// Dashboard shows Finnish formatted cash balance (1 255,00 €).
	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / fi: %v", err)
	}
	fiDash := readBody(t, resp)
	if !strings.Contains(fiDash, "1 255,00 €") {
		t.Fatalf("expected Finnish formatted cash 1 255,00 € on dashboard")
	}

	// CSV endpoints return 200 text/csv.
	for _, csvPath := range []string{"/sales/csv", "/purchases/csv", "/journal/csv", "/vat/2026-Q2/csv"} {
		resp, err = client.Get(ts.URL + csvPath)
		if err != nil {
			t.Fatalf("GET %s: %v", csvPath, err)
		}
		_ = readBody(t, resp)
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/csv") {
			t.Fatalf("CSV %s status=%d ct=%q", csvPath, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
}
