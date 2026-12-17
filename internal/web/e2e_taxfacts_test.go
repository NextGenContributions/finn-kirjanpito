package web

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func TestTaxFactFormsRefuseUnsafeInput(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := newNoRedirectClient(t)

	resp, err := client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatal(err)
	}
	csrf := extractCSRFFromHTML(t, readBody(t, resp))
	resp, err = client.PostForm(ts.URL+"/setup", url.Values{
		"csrf_token": {csrf}, "admin_name": {"Aino Admin"}, "admin_email": {"aino@esimerkki.fi"},
		"admin_password": {"correct-horse-battery-staple"}, "admin_password_confirm": {"correct-horse-battery-staple"},
		"company_name": {"Esimerkki Oy"}, "business_id": {"2345678-0"}, "vat_registered": {"1"},
		"vat_number": {"FI23456780"}, "address": {"Esimerkkikatu 1, 00100 Helsinki"}, "vat_period": {"quarterly"}, "fy_start_month": {"1"}, "bank_name": {"OP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, resp)

	for path, wants := range map[string][]string{
		"/sales/new":     {`name="vat_date"`, `name="price_basis"`, `name="line_vat_code"`, `data-from="2024-09-01"`},
		"/purchases/new": {`name="vat_date"`, `name="deductible_pct"`, `name="receipt_total"`, `name="line_vat_code"`, `name="exempt_grounds"`, `name="line_exempt_grounds"`, `value="out_of_scope"`},
		"/journal/new":   {`name="line_vat_class"`, `name="line_vat_rate_bp"`},
	} {
		resp, err = client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		html := readBody(t, resp)
		assertCleanHTML(t, path, html)
		for _, want := range wants {
			if !strings.Contains(html, want) {
				t.Errorf("%s missing %s", path, want)
			}
		}
		csrf = extractCSRFFromHTML(t, html)
	}

	post := func(path string, form url.Values, status int, want string) string {
		t.Helper()
		form.Set("csrf_token", csrf)
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for k, vs := range form {
			for _, v := range vs {
				_ = mw.WriteField(k, v)
			}
		}
		_ = mw.Close()
		req, reqErr := http.NewRequest(http.MethodPost, ts.URL+path, &buf)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		res, doErr := client.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		body := readBody(t, res)
		if res.StatusCode != status || (want != "" && !strings.Contains(body, want)) {
			t.Fatalf("POST %s status=%d, want %d containing %q: %s", path, res.StatusCode, status, want, body)
		}
		return res.Header.Get("Location")
	}
	sale := url.Values{
		"customer_name": {"Rakennus Oy"}, "date": {"2026-02-10"}, "due_date": {"2026-02-24"},
		"vat_treatment":    {"construction_reverse_charge"},
		"line_description": {"Renovation"}, "line_qty": {"1"}, "line_unit_price": {"1000.00"}, "line_vat_rate_bp": {"2550"},
	}
	post("/sales", sale, http.StatusUnprocessableEntity, "not supported")
	sale.Set("vat_treatment", "domestic")
	sale.Set("receipt_total", "1000.00")
	post("/sales", sale, http.StatusUnprocessableEntity, i18n.T("en", "vat.err_gross_mismatch"))
	sale.Del("receipt_total")
	sale.Set("date", "2024-08-31")
	post("/sales", sale, http.StatusUnprocessableEntity, "")
	var n int
	if err = sqlDB.QueryRow(`SELECT COUNT(*) FROM sales_invoices`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused sales saved: %d %v", n, err)
	}

	vatAcc, err := ledger.GetAccountByCode(t.Context(), sqlDB, "2960")
	if err != nil {
		t.Fatal(err)
	}
	expense, err := ledger.GetAccountByCode(t.Context(), sqlDB, "6100")
	if err != nil {
		t.Fatal(err)
	}
	purchase := url.Values{
		"supplier_name": {"Toimittaja Oy"}, "date": {"2026-02-10"}, "due_date": {"2026-02-24"}, "vat_treatment": {"domestic"},
		"line_description": {"Misuse"}, "line_account_id": {strconv.FormatInt(vatAcc.ID, 10)},
		"line_qty": {"1"}, "line_unit_price": {"100.00"}, "line_vat_rate_bp": {"2550"},
	}
	post("/purchases", purchase, http.StatusUnprocessableEntity, "That account cannot be used here")
	archived, err := ledger.GetAccountByCode(t.Context(), sqlDB, "7000")
	if err != nil {
		t.Fatal(err)
	}
	if err = ledger.ArchiveAccount(t.Context(), sqlDB, archived.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	purchase.Set("line_account_id", strconv.FormatInt(archived.ID, 10))
	post("/purchases", purchase, http.StatusUnprocessableEntity, i18n.T("en", "accounts.err_archived_use"))
	purchase.Set("line_account_id", strconv.FormatInt(expense.ID, 10))
	purchase.Set("vat_treatment", "margin_scheme")
	post("/purchases", purchase, http.StatusUnprocessableEntity, "not supported")
	purchase.Set("vat_treatment", "eu_goods")
	purchase.Del("line_vat_rate_bp")
	post("/purchases", purchase, http.StatusUnprocessableEntity, i18n.T("en", "vat.err_rc_rate"))
	purchase.Set("line_vat_rate_bp", "2550")
	purchase.Set("vat_treatment", "domestic")
	purchase.Set("price_basis", "gross")
	purchase.Set("line_unit_price", "125.50")
	purchase.Set("receipt_total", "125.00")
	post("/purchases", purchase, http.StatusUnprocessableEntity, "")
	purchase.Set("receipt_total", "125.50")
	purchase.Set("deductible_pct", "50")
	post("/purchases", purchase, http.StatusUnprocessableEntity, i18n.T("en", "purchases.required"))
	support := func() {
		e := invoicingtest.VerifiedDraft(t, sqlDB, srv.fileStore, 1)
		purchase.Set("draft_id", strconv.FormatInt(e.DraftID, 10))
		purchase.Set("revision", strconv.FormatInt(e.Revision, 10))
	}
	support()
	post("/purchases", purchase, http.StatusSeeOther, "")
	var net, vat, deductible, nonrec int64
	if err = sqlDB.QueryRow(`SELECT net_cents, vat_cents, deductible_vat_cents, nonrecoverable_vat_cents FROM purchase_invoice_lines`).Scan(&net, &vat, &deductible, &nonrec); err != nil ||
		net != 100_00 || vat != 25_50 || deductible != 12_75 || nonrec != 12_75 {
		t.Fatalf("web gross purchase = %d/%d/%d/%d %v", net, vat, deductible, nonrec, err)
	}
	purchase.Set("vat_treatment", "exempt")
	purchase.Set("line_vat_rate_bp", "0")
	post("/purchases", purchase, http.StatusUnprocessableEntity, i18n.T("en", "vat.err_exempt_grounds"))
	purchase.Set("exempt_grounds", "health_care")
	purchase.Set("line_exempt_grounds", "insurance")
	support()
	purchaseURL := post("/purchases", purchase, http.StatusSeeOther, "")
	resp, err = client.Get(ts.URL + purchaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if html := readBody(t, resp); !strings.Contains(html, i18n.T("en", "exempt.insurance")) {
		t.Fatal("exemption grounds absent from purchase detail")
	}
	purchase.Set("vat_treatment", "out_of_scope")
	purchase.Del("exempt_grounds")
	purchase.Del("line_exempt_grounds")
	support()
	post("/purchases", purchase, http.StatusSeeOther, "")
	if _, err = sqlDB.Exec(`UPDATE company SET vat_end_date = '2026-02-28'`); err != nil {
		t.Fatal(err)
	}
	purchase.Set("date", "2026-03-01")
	purchase.Set("due_date", "2026-03-15")
	purchase.Set("line_vat_code", "non_eu_services")
	purchase.Set("line_vat_rate_bp", "2550")
	post("/purchases", purchase, http.StatusUnprocessableEntity, i18n.T("en", "vat.err_vat_date"))

	bank, err := ledger.GetAccountByCode(t.Context(), sqlDB, "1910")
	if err != nil {
		t.Fatal(err)
	}
	input, err := ledger.GetAccountByCode(t.Context(), sqlDB, "1918")
	if err != nil {
		t.Fatal(err)
	}
	post("/journal", url.Values{
		"support_reference": {"Taxi receipt #1"},
		"date":              {"2026-02-12"}, "description": {"Taxi"},
		"line_account_id": {strconv.FormatInt(expense.ID, 10), strconv.FormatInt(input.ID, 10), strconv.FormatInt(bank.ID, 10)},
		"line_debit":      {"20.00", "5.10", ""}, "line_credit": {"", "", "25.10"},
		"line_vat_class": {"", "", ""}, "line_vat_rate_bp": {"", "", ""}, "line_vat_base": {"", "", ""},
	}, http.StatusUnprocessableEntity, i18n.T("en", "vat.err_classification"))
	// Older books can still contain unclassified VAT postings that need review.
	entryID, err := ledger.CreateEntry(t.Context(), sqlDB, ledger.EntryInput{
		SupportReference: "Taxi receipt #1", Date: "2026-02-12", Description: "Legacy taxi",
		Lines: []ledger.PostingInput{{AccountID: expense.ID, DebitCents: 2000},
			{AccountID: input.ID, DebitCents: 510}, {AccountID: bank.ID, CreditCents: 2510}},
	})
	if err != nil {
		t.Fatal(err)
	}
	loc := "/journal/" + strconv.FormatInt(entryID, 10)
	resp, err = client.Get(ts.URL + "/vat/2026-Q1")
	if err != nil {
		t.Fatal(err)
	}
	if html := readBody(t, resp); !strings.Contains(html, i18n.T("en", "vat.unclassified_title")) {
		t.Fatalf("VAT page does not surface the unclassified posting")
	}
	var postingID int64
	if err = sqlDB.QueryRow(`SELECT p.id FROM postings p JOIN accounts a ON a.id = p.account_id WHERE a.code = '1918' AND p.debit_cents = 510`).Scan(&postingID); err != nil {
		t.Fatal(err)
	}
	classify := url.Values{"posting_id": {strconv.FormatInt(postingID, 10)}, "vat_class": {"input_deductible"}, "vat_rate_bp": {"2400"}, "vat_base": {"20.00"}}
	post(loc+"/vat-classify", classify, http.StatusUnprocessableEntity, "")
	classify.Set("vat_rate_bp", "2550")
	post(loc+"/vat-classify", classify, http.StatusSeeOther, "")
	resp, err = client.Get(ts.URL + "/vat/2026-Q1")
	if err != nil {
		t.Fatal(err)
	}
	if html := readBody(t, resp); strings.Contains(html, i18n.T("en", "vat.unclassified_title")) {
		t.Fatalf("classified posting still listed as unclassified")
	}
}

func TestTaxFactDynamicI18nKeys(t *testing.T) {
	var keys []string
	add := func(prefix string, values ...string) {
		for _, v := range values {
			keys = append(keys, prefix+v)
		}
	}
	add("vattreat.sales.", tax.SalesTreatments()...)
	add("vattreat.purchases.", tax.PurchaseTreatments()...)
	add("vattreat.", tax.UnsupportedTreatments()...)
	add("vatform.treatment_hint_", "sales", "purchases")
	add("exempt.", tax.PurchaseExemptGrounds()...)
	add("vatclass.", ledger.VATClasses()...)
	for _, purchase := range []bool{false, true} {
		for _, code := range tax.LineCodes(purchase) {
			keys = append(keys, vatCodeKey(tax.VATCode(code)))
			if note := printNoteKey(code); note != "" && !purchase {
				keys = append(keys, note)
			}
		}
	}
	keys = append(keys, vatCodeKey(tax.CodeNotVATLiable), vatCodeKey(""))
	for _, lang := range []string{"en", "fi"} {
		for _, k := range keys {
			if !i18n.HasKey(lang, k) {
				t.Errorf("%s missing i18n key %s", lang, k)
			}
		}
	}
}
