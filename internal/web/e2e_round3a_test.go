package web

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestRound3aEndToEndBankReportsAndYearEnd(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := newNoRedirectClient(t)

	// 1. Setup company.
	resp, err := client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	csrf := extractCSRFFromHTML(t, readBody(t, resp))

	resp, err = client.PostForm(ts.URL+"/setup", url.Values{
		"csrf_token":             {csrf},
		"admin_name":             {"Aino Virtanen"},
		"admin_email":            {"aino@esimerkki.fi"},
		"admin_password":         {"correct-horse-battery-staple"},
		"admin_password_confirm": {"correct-horse-battery-staple"},
		"company_name":           {"Esimerkki Oy"},
		"business_id":            {"2345678-0"},
		"vat_registered":         {"1"},
		"vat_number":             {"FI23456780"},
		"address":                {"Esimerkkikatu 1, 00100 Helsinki"},
		"vat_period":             {"quarterly"},
		"fy_start_month":         {"1"},
		"bank_name":              {"OP Yritystili"},
	})
	if err != nil {
		t.Fatalf("POST /setup: %v", err)
	}
	_ = readBody(t, resp)

	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	csrf = extractCSRFFromHTML(t, readBody(t, resp))

	// 2. Create & finalise a sales invoice for €1,255.00. Above the simplified
	// invoice threshold the buyer address is required, so use a saved contact.
	resp, err = client.PostForm(ts.URL+"/contacts", url.Values{
		"csrf_token": {csrf},
		"type":       {"customer"},
		"name":       {"Asiakas Oy"},
		"address":    {"Mannerheimintie 1, 00100 Helsinki"},
	})
	if err != nil {
		t.Fatalf("POST /contacts: %v", err)
	}
	_ = readBody(t, resp)
	var customerID int64
	if scanErr := sqlDB.QueryRow(`SELECT id FROM contacts WHERE name = 'Asiakas Oy'`).Scan(&customerID); scanErr != nil {
		t.Fatalf("select customer: %v", scanErr)
	}
	resp, err = client.PostForm(ts.URL+"/sales", url.Values{
		"csrf_token":       {csrf},
		"contact_id":       {strconv.FormatInt(customerID, 10)},
		"customer_name":    {"Asiakas Oy"},
		"date":             {"2026-04-10"},
		"due_date":         {"2026-04-24"},
		"vat_treatment":    {"domestic"},
		"line_description": {"Consulting"},
		"line_qty":         {"1"},
		"line_unit_price":  {"1000.00"},
		"line_vat_rate_bp": {"2550"},
	})
	if err != nil {
		t.Fatalf("POST /sales: %v", err)
	}
	_ = readBody(t, resp)
	salesLoc := resp.Header.Get("Location")

	resp, err = client.PostForm(ts.URL+salesLoc+"/finalise", url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST finalise: %v", err)
	}
	_ = readBody(t, resp)

	var salesID int64
	if scanErr := sqlDB.QueryRow(`SELECT id FROM sales_invoices WHERE number = '2026-0001'`).Scan(&salesID); scanErr != nil {
		t.Fatalf("select salesID: %v", scanErr)
	}

	// 3. Bank CSV preview (with 1 unparsable row + 3 valid rows) -> import with closing balance.
	csvBody := "date;amount;description;reference\n" +
		"2026-04-25;1255,00;Asiakas Oy;2026-0001\n" +
		"2026-04-26;3000,00;Owner contribution;\n" +
		"2026-04-27;-15,00;Bank noise;\n" +
		"bad-date;not-money;;\n"

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	for k, v := range map[string]string{"csrf_token": csrf, "iban": "FI2112345600000785", "period_start": "2026-04-01",
		"period_end": "2026-04-30", "statement_opening": "15.00", "statement_closing": "4255.00"} {
		_ = mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("csv_file", "statement.csv")
	_, _ = fw.Write([]byte(csvBody))
	_ = mw.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/bank/preview", &mpBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("POST /bank/preview: %v", err)
	}
	previewHTML := readBody(t, resp)
	assertCleanHTML(t, "/bank/preview", previewHTML)
	if resp.StatusCode != http.StatusOK || !strings.Contains(previewHTML, "Rejected") || !strings.Contains(previewHTML, "Asiakas Oy") {
		t.Fatalf("unexpected /bank/preview status=%d", resp.StatusCode)
	}

	resp, err = client.PostForm(ts.URL+"/bank/import", url.Values{
		"csrf_token":        {csrf},
		"source":            {bankHiddenField(t, previewHTML, "source")},
		"statement_options": {bankHiddenField(t, previewHTML, "statement_options")},
		"preview_digest":    {bankHiddenField(t, previewHTML, "preview_digest")},
	})
	if err != nil {
		t.Fatalf("POST /bank/import: %v", err)
	}

	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /bank/import status=%d, want 303", resp.StatusCode)
	}

	// GET /bank shows mismatch warning before reconciling and shows match suggestion.
	resp, err = client.Get(ts.URL + "/bank")
	if err != nil {
		t.Fatalf("GET /bank: %v", err)
	}
	bankHTML := readBody(t, resp)
	assertCleanHTML(t, "/bank", bankHTML)
	if !strings.Contains(bankHTML, "Bank balance mismatch") || !strings.Contains(bankHTML, "2026-0001") {
		t.Fatalf("expected mismatch warning and 2026-0001 suggestion on /bank")
	}

	var salesTxnID, ownerTxnID, ignoreTxnID int64
	_ = sqlDB.QueryRow(`SELECT id FROM bank_transactions WHERE amount_cents = 125500`).Scan(&salesTxnID)
	_ = sqlDB.QueryRow(`SELECT id FROM bank_transactions WHERE amount_cents = 300000`).Scan(&ownerTxnID)
	_ = sqlDB.QueryRow(`SELECT id FROM bank_transactions WHERE amount_cents = -1500`).Scan(&ignoreTxnID)

	// Match to invoice.
	resp, err = client.PostForm(ts.URL+fmt.Sprintf("/bank/%d/match-invoice", salesTxnID), url.Values{
		"csrf_token": {csrf},
		"kind":       {"sales_invoice"},
		"invoice_id": {strconv.FormatInt(salesID, 10)},
	})
	if err != nil {
		t.Fatalf("POST match-invoice: %v", err)
	}
	_ = readBody(t, resp)

	// Create entry for owner money -> 2080.
	acc2080, _ := ledger.GetAccountByCode(context.Background(), sqlDB, "2080")
	resp, err = client.PostForm(ts.URL+fmt.Sprintf("/bank/%d/create-entry", ownerTxnID), url.Values{
		"csrf_token":  {csrf},
		"account_id":  {strconv.FormatInt(acc2080.ID, 10)},
		"description": {"Owner capital"},
	})
	if err != nil {
		t.Fatalf("POST create-entry: %v", err)
	}
	_ = readBody(t, resp)

	// A bank entry is corrected by the payment undo, not by the generic reversal.
	var ownerEntryID int64
	if scanErr := sqlDB.QueryRow(`SELECT journal_entry_id FROM bank_transactions WHERE id = ?`, ownerTxnID).Scan(&ownerEntryID); scanErr != nil {
		t.Fatalf("owner entry: %v", scanErr)
	}
	resp, err = client.PostForm(ts.URL+fmt.Sprintf("/journal/%d/reverse", ownerEntryID), url.Values{
		"csrf_token":   {csrf},
		"reverse_date": {"2026-12-31"},
		"reason":       {"generic"},
	})
	if err != nil {
		t.Fatalf("POST generic reverse of bank entry: %v", err)
	}
	managedHTML := readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(managedHTML, "Use Undo payment") || !strings.Contains(managedHTML, fmt.Sprintf(`/journal/%d/undo-payment`, ownerEntryID)) {
		t.Fatalf("generic reversal of bank entry status = %d, want 422 with undo-payment workflow", resp.StatusCode)
	}

	// Ignore without reason returns 422; with reason succeeds.
	resp, err = client.PostForm(ts.URL+fmt.Sprintf("/bank/%d/ignore", ignoreTxnID), url.Values{
		"csrf_token": {csrf},
		"reason":     {"   "},
	})
	if err != nil {
		t.Fatalf("POST ignore blank: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("blank ignore status = %d, want 422", resp.StatusCode)
	}
	resp, err = client.PostForm(ts.URL+fmt.Sprintf("/bank/%d/ignore", ignoreTxnID), url.Values{
		"csrf_token": {csrf},
		"reason":     {"Duplicate auth reversal"},
	})
	if err != nil {
		t.Fatalf("POST ignore valid: %v", err)
	}
	_ = readBody(t, resp)

	// 4. Reports HTML + CSV endpoints.
	reportPages := []string{
		"/reports/trial-balance",
		"/reports/income-statement?year=2026",
		"/reports/balance-sheet?as_of=2026-12-31",
		"/reports/monthly-pl?year=2026",
	}
	for _, p := range reportPages {
		resp, err = client.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		html := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", p, resp.StatusCode)
		}
		assertCleanHTML(t, p, html)
	}
	for _, cp := range []string{
		"/reports/trial-balance?format=csv",
		"/reports/income-statement?year=2026&format=csv",
		"/reports/balance-sheet?as_of=2026-12-31&format=csv",
		"/reports/monthly-pl?year=2026&format=csv",
	} {
		resp, err = client.Get(ts.URL + cp)
		if err != nil {
			t.Fatalf("GET %s: %v", cp, err)
		}
		_ = readBody(t, resp)
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/csv") {
			t.Fatalf("GET %s status=%d ct=%q", cp, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}

	// 5. Year-end flow: asset -> depreciate -> notes -> closing -> pack -> lock.
	resp, err = client.Get(ts.URL + "/year-end/2026")
	if err != nil {
		t.Fatalf("GET /year-end/2026: %v", err)
	}
	yeHTML := readBody(t, resp)
	assertCleanHTML(t, "/year-end/2026", yeHTML)

	acc1250, _ := ledger.GetAccountByCode(context.Background(), sqlDB, "1250")
	acc8000, _ := ledger.GetAccountByCode(context.Background(), sqlDB, "8000")
	resp, err = client.PostForm(ts.URL+"/year-end/2026/assets", url.Values{
		"csrf_token":              {csrf},
		"name":                    {"Server Rack"},
		"acquired_date":           {"2026-01-15"},
		"cost":                    {"1200.00"},
		"salvage":                 {"0.00"},
		"useful_life_years":       {"4"},
		"account_id":              {strconv.FormatInt(acc1250.ID, 10)},
		"depreciation_account_id": {strconv.FormatInt(acc8000.ID, 10)},
	})
	if err != nil {
		t.Fatalf("POST /year-end/2026/assets: %v", err)
	}
	_ = readBody(t, resp)

	// Post depreciation twice (idempotent).
	for i := 0; i < 2; i++ {
		resp, err = client.PostForm(ts.URL+"/year-end/2026/depreciate", url.Values{"csrf_token": {csrf}})
		if err != nil {
			t.Fatalf("POST depreciate #%d: %v", i, err)
		}
		_ = readBody(t, resp)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("POST depreciate #%d status=%d", i, resp.StatusCode)
		}
	}

	resp, err = client.PostForm(ts.URL+"/year-end/2026/notes", url.Values{
		"csrf_token":            {csrf},
		"accounting_principles": {"PMA micro provisions"},
		"employee_avg":          {"1"},
		"related_party_notes":   {"None"},
		"commitments":           {"None"},
		"auditor_note":          {"Audit exemption applies"},
	})
	if err != nil {
		t.Fatalf("POST notes: %v", err)
	}
	_ = readBody(t, resp)

	resp, err = client.PostForm(ts.URL+"/year-end/2026/close", url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST close: %v", err)
	}
	_ = readBody(t, resp)

	// Check printable statements pack content.
	resp, err = client.Get(ts.URL + "/year-end/2026/pack")
	if err != nil {
		t.Fatalf("GET /year-end/2026/pack: %v", err)
	}
	packHTML := readBody(t, resp)
	assertCleanHTML(t, "/year-end/2026/pack", packHTML)
	if !strings.Contains(packHTML, "ytj.fi") || !strings.Contains(packHTML, "not tax advice") || !strings.Contains(packHTML, "2027-04-30") || !strings.Contains(packHTML, "2027-08-31") {
		t.Fatalf("statements pack missing mandatory 6B/PRH/ytj.fi/disclaimer content")
	}

	// The year has not ended yet: the seal is refused naming the failing gate.
	resp, err = client.PostForm(ts.URL+"/year-end/2026/lock", url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST lock: %v", err)
	}
	prematureHTML := readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(prematureHTML, "Financial year has ended") {
		t.Fatalf("premature seal status = %d, want 422 naming the year-ended gate", resp.StatusCode)
	}
	var sealed int
	if err = sqlDB.QueryRow(`SELECT COUNT(*) FROM fiscal_year_seals WHERE year = 2026 AND reopened_at IS NULL`).Scan(&sealed); err != nil || sealed != 0 {
		t.Fatalf("premature seal persisted: %d %v", sealed, err)
	}
	resp, err = client.PostForm(ts.URL+"/year-end/2026/reopen", url.Values{"csrf_token": {csrf}, "reason": {"  "}})
	if err != nil {
		t.Fatalf("POST reopen without reason: %v", err)
	}
	reopenHTML := readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(reopenHTML, "Please give a reason") {
		t.Fatalf("reopen without reason status = %d, want 422", resp.StatusCode)
	}

	acc1910, _ := ledger.GetAccountByCode(context.Background(), sqlDB, "1910")
	acc6100, _ := ledger.GetAccountByCode(context.Background(), sqlDB, "6100")
	resp, err = client.PostForm(ts.URL+"/journal", url.Values{
		"csrf_token":      {csrf},
		"date":            {"2026-06-15"},
		"description":     {"Locked period test"},
		"line_account_id": {strconv.FormatInt(acc1910.ID, 10), strconv.FormatInt(acc6100.ID, 10)},
		"line_debit":      {"", "50.00"},
		"line_credit":     {"50.00", ""},
	})
	if err != nil {
		t.Fatalf("POST locked journal: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("closed year journal status = %d, want 422", resp.StatusCode)
	}

	// 6. Switch to Finnish and check all Round 3a routes render cleanly.
	resp, err = client.PostForm(ts.URL+"/lang", url.Values{
		"csrf_token": {csrf},
		"lang":       {"fi"},
		"next":       {"/"},
	})
	if err != nil {
		t.Fatalf("POST /lang fi: %v", err)
	}
	_ = readBody(t, resp)

	for _, p := range []string{"/bank", "/reports/trial-balance", "/reports/income-statement", "/reports/balance-sheet", "/reports/monthly-pl", "/year-end/2026", "/year-end/2026/pack"} {
		resp, err = client.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s fi: %v", p, err)
		}
		html := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s fi status=%d", p, resp.StatusCode)
		}
		assertCleanHTML(t, p+" (fi)", html)
	}
}

func bankHiddenField(t *testing.T, body, name string) string {
	t.Helper()
	m := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`).FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("bank preview is missing field %s", name)
	}
	return html.UnescapeString(m[1])
}
