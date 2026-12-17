package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// TestIssuanceSnapshotDeliveryAndCreditNotesFlow covers the P0.4 web flow:
// blocked issue, frozen copy unaffected by later edits, delivery recorded
// separately from issue, partial and full credit notes and their refusals.
func TestIssuanceSnapshotDeliveryAndCreditNotesFlow(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := newNoRedirectClient(t)

	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return resp, readBody(t, resp)
	}
	post := func(path string, form url.Values) (*http.Response, string) {
		t.Helper()
		resp, err := client.PostForm(ts.URL+path, form)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return resp, readBody(t, resp)
	}

	_, setupHTML := get("/setup")
	csrf := extractCSRFFromHTML(t, setupHTML)
	company := url.Values{
		"company_name": {"Esimerkki Oy"}, "business_id": {"2345678-0"}, "vat_registered": {"1"},
		"vat_number": {"FI23456780"}, "vat_period": {"monthly"}, "fy_start_month": {"1"},
		"bank_name": {"OP"}, "iban": {"FI2112345600000785"}, "address": {"Esimerkkikatu 1, 00100 Helsinki"},
		"company_email": {"laskutus@esimerkki.fi"},
	}
	setup := url.Values{"csrf_token": {csrf}, "admin_name": {"Aino Admin"}, "admin_email": {"aino@esimerkki.fi"},
		"admin_password": {"correct-horse-battery-staple"}, "admin_password_confirm": {"correct-horse-battery-staple"}}
	for k, v := range company {
		setup[k] = v
	}
	if resp, _ := post("/setup", setup); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup status=%d", resp.StatusCode)
	}
	_, dash := get("/")
	csrf = extractCSRFFromHTML(t, dash)

	company.Set("csrf_token", csrf)
	company.Set("bic", "okoyfihh")
	company.Set("einvoice_address", "003723456780")
	company.Set("einvoice_operator", "EInvoice Operator A")
	company.Set("default_payment_terms_days", "13")
	company.Set("payment_reference_base", "0042")
	company.Set("iban", "FI2012345600000785")
	if resp, _ := post("/settings/company", company); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid IBAN update status=%d", resp.StatusCode)
	}
	company.Set("iban", "fi21 1234 5600 0007 85")
	company.Set("bic", "1KOYFIHH")
	if resp, _ := post("/settings/company", company); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid BIC update status=%d", resp.StatusCode)
	}
	company.Set("bic", "okoyfihh")
	if resp, body := post("/settings/company", company); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("payment settings status=%d: %s", resp.StatusCode, body)
	}

	createInvoice := func(form url.Values) string {
		t.Helper()
		form.Set("csrf_token", csrf)
		resp, _ := post("/sales", form)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("create invoice status=%d", resp.StatusCode)
		}
		return resp.Header.Get("Location")
	}

	// A buyer without an address above the simplified-invoice limit blocks issue
	// with a field error, and no number is consumed.
	nameOnly := createInvoice(url.Values{
		"customer_name": {"Nimetön Asiakas"}, "date": {"2026-02-10"},
		"vat_treatment": {"domestic"}, "line_description": {"Consulting"}, "line_qty": {"1"},
		"line_unit_price": {"1000.00"}, "line_vat_rate_bp": {"2550"},
	})
	var due string
	if err := sqlDB.QueryRow(`SELECT due_date FROM sales_invoices WHERE customer_name = 'Nimetön Asiakas'`).Scan(&due); err != nil || due != "2026-02-23" {
		t.Fatalf("company payment terms: due = %q, %v", due, err)
	}
	resp, body := post(nameOnly+"/finalise", url.Values{"csrf_token": {csrf}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Buyer address") {
		t.Fatalf("name-only finalise status=%d, want 422 naming the buyer address", resp.StatusCode)
	}
	assertCleanHTML(t, nameOnly+"/finalise", body)
	var numbered int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM sales_invoices WHERE number IS NOT NULL`).Scan(&numbered); err != nil || numbered != 0 {
		t.Fatalf("blocked issue consumed a number: %d %v", numbered, err)
	}

	if resp, _ = post("/contacts", url.Values{"csrf_token": {csrf}, "type": {"customer"}, "name": {"Asiakas Oy"},
		"business_id": {"1234567-1"}, "email": {"ap@asiakas.fi"}, "address": {"Mannerheimintie 1, 00100 Helsinki"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create contact status=%d", resp.StatusCode)
	}
	var customerID int64
	if err := sqlDB.QueryRow(`SELECT id FROM contacts WHERE name = 'Asiakas Oy'`).Scan(&customerID); err != nil {
		t.Fatal(err)
	}
	salesLoc := createInvoice(url.Values{
		"contact_id": {strconv.FormatInt(customerID, 10)}, "customer_name": {"Asiakas Oy"},
		"date": {"2026-02-10"}, "payment_terms_days": {"12"}, "supply_date": {"2026-02-05"}, "vat_treatment": {"domestic"},
		"line_description": {"Widget", "Book"}, "line_qty": {"4", "1"},
		"line_unit_price": {"100.00", "50.00"}, "line_vat_rate_bp": {"2550", "1000"},
	})
	if resp, body = post(salesLoc+"/finalise", url.Values{"csrf_token": {csrf}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("finalise status=%d body=%s", resp.StatusCode, body)
	}

	fetchDocument := func() (string, http.Header) {
		t.Helper()
		docResp, doc := get(salesLoc + "/document")
		if docResp.StatusCode != http.StatusOK {
			t.Fatalf("document status=%d", docResp.StatusCode)
		}
		return doc, docResp.Header
	}
	doc, hdr := fetchDocument()
	sum := sha256.Sum256([]byte(doc))
	if hdr.Get("X-Content-SHA256") != hex.EncodeToString(sum[:]) {
		t.Fatalf("document hash header %q does not match body", hdr.Get("X-Content-SHA256"))
	}
	if csp := hdr.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("issued document CSP = %q", csp)
	}
	var invoiceRef, invoiceRF string
	if err := sqlDB.QueryRow(`SELECT reference, rf_reference FROM sales_payment_references WHERE invoice_id IS NOT NULL`).Scan(&invoiceRef, &invoiceRF); err != nil ||
		!strings.HasPrefix(invoiceRef, "0042") || !strings.HasPrefix(invoiceRF, "RF") {
		t.Fatalf("issued references = %q, %q, %v", invoiceRef, invoiceRF, err)
	}
	for _, want := range []string{"2026-0001", "Esimerkki Oy", "2345678-0", "FI23456780", "Asiakas Oy", "Mannerheimintie 1", "2026-02-05",
		invoiceRef, invoiceRF, "2026-02-22", "12 days net", "Late interest from 2026-02-23", "FI2112345600000785", "OKOYFIHH",
		"003723456780", "EInvoice Operator A", "Virtual barcode"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("issued document missing %q", want)
		}
	}
	_, printHTML := get(salesLoc + "/print")
	assertCleanHTML(t, salesLoc+"/print", printHTML)
	if !strings.Contains(printHTML, hex.EncodeToString(sum[:])) || !strings.Contains(printHTML, invoiceRF) || !strings.Contains(printHTML, "OKOYFIHH") {
		t.Fatal("print page does not show the frozen payment details and copy hash")
	}

	// Edit the buyer and the seller after issue: the issued copy stays identical.
	if resp, _ = post("/contacts/"+strconv.FormatInt(customerID, 10), url.Values{"csrf_token": {csrf}, "type": {"customer"},
		"name": {"Uusi Nimi Oy"}, "business_id": {"1234567-1"}, "address": {"Uusikatu 9, 33100 Tampere"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("update contact status=%d", resp.StatusCode)
	}
	company.Set("csrf_token", csrf)
	company.Set("company_name", "Muutettu Oy")
	company.Set("address", "Toinenkatu 2, 20100 Turku")
	company.Set("iban", "FI7944052020036082")
	company.Set("bic", "NDEAFIHH")
	company.Set("einvoice_address", "003700000000")
	company.Set("einvoice_operator", "EInvoice Operator B")
	company.Set("payment_reference_base", "123")
	company.Set("default_payment_terms_days", "30")
	company.Set("late_interest_margin_bp", "800")
	if resp, _ = post("/settings/company", company); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("update company status=%d", resp.StatusCode)
	}
	docAfter, hdrAfter := fetchDocument()
	if docAfter != doc || hdrAfter.Get("X-Content-SHA256") != hdr.Get("X-Content-SHA256") {
		t.Fatal("issued copy changed after editing the buyer and the seller")
	}
	if _, printAfter := get(salesLoc + "/print"); !strings.Contains(printAfter, "OKOYFIHH") || strings.Contains(printAfter, "NDEAFIHH") {
		t.Fatal("print changed after editing company payment details")
	}
	_, printAfter := get(salesLoc + "/print")
	if strings.Contains(printAfter, "Uusi Nimi Oy") || strings.Contains(printAfter, "Muutettu Oy") || !strings.Contains(printAfter, "Asiakas Oy") {
		t.Fatal("print rendered current contact/company data instead of the frozen snapshot")
	}

	// Issued is not delivered until a delivery is recorded.
	_, detail := get(salesLoc)
	assertCleanHTML(t, salesLoc, detail)
	if !strings.Contains(detail, "Not delivered") || !strings.Contains(detail, "Issued copy") {
		t.Fatal("detail page should show the issued copy and that it is not delivered")
	}
	if resp, _ = post(salesLoc+"/deliveries", url.Values{"csrf_token": {csrf}, "delivered_on": {"2026-02-11"},
		"method": {"email"}, "recipient": {"ap@asiakas.fi"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("record delivery status=%d", resp.StatusCode)
	}
	if _, detail = get(salesLoc); !strings.Contains(detail, "ap@asiakas.fi") {
		t.Fatal("delivery not listed on the detail page")
	}

	var widgetLine, bookLine int64
	if err := sqlDB.QueryRow(`SELECT id FROM sales_invoice_lines WHERE description = 'Widget'`).Scan(&widgetLine); err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.QueryRow(`SELECT id FROM sales_invoice_lines WHERE description = 'Book'`).Scan(&bookLine); err != nil {
		t.Fatal(err)
	}
	lineIDs := []string{strconv.FormatInt(widgetLine, 10), strconv.FormatInt(bookLine, 10)}
	credit := func(form url.Values) (*http.Response, string) {
		t.Helper()
		form.Set("csrf_token", csrf)
		return post(salesLoc+"/credit", form)
	}

	// Missing reason and over-credit are refused with specific messages.
	resp, body = credit(url.Values{"credit_date": {"2026-03-02"}, "scope": {"full"}, "purpose": {"commercial"}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Give the reason for the credit") {
		t.Fatalf("credit without reason status=%d", resp.StatusCode)
	}
	resp, body = credit(url.Values{"credit_date": {"2026-03-02"}, "scope": {"partial"}, "purpose": {"commercial"}, "reason": {"Returned"},
		"credit_line_id": lineIDs, "credit_line_qty": {"5", ""}, "credit_line_amount": {"", ""}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "larger than what remains") {
		t.Fatalf("over-credit status=%d", resp.StatusCode)
	}

	// Partial credit: one returned widget, in March (a later open period).
	resp, _ = credit(url.Values{"credit_date": {"2026-03-02"}, "scope": {"partial"}, "purpose": {"commercial"}, "reason": {"One widget returned"},
		"credit_line_id": lineIDs, "credit_line_qty": {"1", ""}, "credit_line_amount": {"", ""}, "expected_remaining_gross_cents": {"55700"}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/credit-notes/") {
		t.Fatalf("partial credit status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	notePath := resp.Header.Get("Location")
	_, noteHTML := get(notePath)
	assertCleanHTML(t, notePath, noteHTML)
	if !strings.Contains(noteHTML, "2026-C0001") || !strings.Contains(noteHTML, "2026-0001") || !strings.Contains(noteHTML, "One widget returned") {
		t.Fatal("credit note detail missing number, original reference or reason")
	}
	_, notePrint := get(notePath + "/print")
	assertCleanHTML(t, notePath+"/print", notePrint)
	var creditRef, creditRF string
	if err := sqlDB.QueryRow(`SELECT reference, rf_reference FROM sales_payment_references WHERE credit_note_id IS NOT NULL`).Scan(&creditRef, &creditRF); err != nil ||
		!strings.HasPrefix(creditRef, "123") || creditRef == invoiceRef || creditRF == invoiceRF {
		t.Fatalf("credit references = %q, %q, %v", creditRef, creditRF, err)
	}
	for _, want := range []string{"CREDIT NOTE", "2026-C0001", "2026-0001", "-125,50 €", "Asiakas Oy", creditRef, creditRF, "do not pay"} {
		if !strings.Contains(notePrint, want) {
			t.Fatalf("credit note print missing %q", want)
		}
	}
	for _, unwanted := range []string{"FI7944052020036082", "Virtual barcode", "Late interest from"} {
		if strings.Contains(notePrint, unwanted) {
			t.Fatalf("credit note prints a payment instruction: %q", unwanted)
		}
	}
	if resp, _ = get(notePath + "/document"); resp.StatusCode != http.StatusOK || resp.Header.Get("X-Content-SHA256") == "" {
		t.Fatalf("credit note document status=%d", resp.StatusCode)
	}

	// Resubmitting the same form (stale remaining amount) does not double-credit.
	resp, body = credit(url.Values{"credit_date": {"2026-03-02"}, "scope": {"partial"}, "purpose": {"commercial"}, "reason": {"One widget returned"},
		"credit_line_id": lineIDs, "credit_line_qty": {"1", ""}, "credit_line_amount": {"", ""}, "expected_remaining_gross_cents": {"55700"}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "credited meanwhile") {
		t.Fatalf("stale resubmit status=%d", resp.StatusCode)
	}

	_, list := get("/sales?status=partially_credited")
	assertCleanHTML(t, "/sales", list)
	if !strings.Contains(list, "2026-0001") || !strings.Contains(list, "2026-C0001") || !strings.Contains(list, "Partially credited") {
		t.Fatal("sales list should show the partially credited invoice and the credit note")
	}
	if _, csvBody := get("/sales/csv"); !strings.Contains(csvBody, "partial") || !strings.Contains(csvBody, "431.50") {
		t.Fatalf("sales CSV missing credit status/outstanding: %s", csvBody)
	}
	if _, csvBody := get("/credit-notes/csv"); !strings.Contains(csvBody, "2026-C0001") || !strings.Contains(csvBody, "One widget returned") {
		t.Fatalf("credit note CSV missing note: %s", csvBody)
	}

	// Full credit of the remainder closes the invoice; nothing is left afterwards.
	if resp, _ = credit(url.Values{"credit_date": {"2026-03-03"}, "scope": {"full"}, "purpose": {"commercial"}, "reason": {"Order cancelled"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("full credit status=%d", resp.StatusCode)
	}
	var status, creditStatus string
	if err := sqlDB.QueryRow(`SELECT status, credit_status FROM sales_invoices WHERE number = '2026-0001'`).Scan(&status, &creditStatus); err != nil {
		t.Fatal(err)
	}
	if status != "credited" || creditStatus != "full" {
		t.Fatalf("after full credit status=%s credit_status=%s", status, creditStatus)
	}
	var notes int
	var remaining int64
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM sales_credit_notes`).Scan(&notes); err != nil || notes != 2 {
		t.Fatalf("credit notes=%d err=%v", notes, err)
	}
	if err := sqlDB.QueryRow(`SELECT COALESCE(SUM(l.gross_cents),0) + (SELECT SUM(gross_cents) FROM sales_credit_note_lines) FROM sales_invoice_lines l JOIN sales_invoices s ON s.id = l.invoice_id WHERE s.number = '2026-0001'`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("credited lines do not sum to the original: remaining=%d err=%v", remaining, err)
	}
	resp, _ = credit(url.Values{"credit_date": {"2026-03-04"}, "scope": {"full"}, "purpose": {"commercial"}, "reason": {"Again"}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("credit of a fully credited invoice status=%d, want 422", resp.StatusCode)
	}
	if docFinal, _ := fetchDocument(); docFinal != doc {
		t.Fatal("crediting changed the original issued copy")
	}
}
