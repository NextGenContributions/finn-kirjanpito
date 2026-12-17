package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestOpeningBalancesViaWeb: a receivables mismatch is refused, the
// corrected draft posts once, a repeat is a no-op and the opening entry
// cannot be reversed from the journal.
func TestOpeningBalancesViaWeb(t *testing.T) {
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
		"csrf_token": {csrf}, "admin_name": {"Aino Virtanen"}, "admin_email": {"aino@esimerkki.fi"},
		"admin_password": {"correct-horse-battery-staple"}, "admin_password_confirm": {"correct-horse-battery-staple"},
		"company_name": {"Siirto Oy"}, "business_id": {"2345678-0"}, "address": {"Esimerkkikatu 1, 00100 Helsinki"},
		"fy_start_month": {"1"}, "bank_name": {"OP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, resp)
	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	csrf = extractCSRFFromHTML(t, readBody(t, resp))
	post := func(path string, form url.Values) (int, string) {
		t.Helper()
		form.Set("csrf_token", csrf)
		resp, err = client.PostForm(ts.URL+path, form)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return resp.StatusCode, readBody(t, resp)
	}
	get := func(path string) string {
		t.Helper()
		resp, err = client.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, resp.StatusCode)
		}
		assertCleanHTML(t, path, body)
		return body
	}
	digest := func(body string) string {
		t.Helper()
		const marker = `name="digest" value="`
		i := strings.Index(body, marker)
		if i < 0 {
			t.Fatal("no post form with a digest in the preview")
		}
		return body[i+len(marker) : i+len(marker)+64]
	}

	page := get("/opening")
	if !strings.Contains(page, "data-opening-guide") || !strings.Contains(page, `name="bal_1700"`) {
		t.Fatal("opening page lacks the guide or the balance form")
	}
	draft := url.Values{
		"cutover_date": {"2026-01-01"}, "source_note": {"Previous system balance sheet 31.12.2025"},
		"bal_1910": {"500.00"}, "bal_1700": {"1000.00"}, "bal_2010": {"2500"}, "bal_2080": {"-1000"},
		"receivables": {"customer;invoice_number;date;due_date;amount\nAsiakas Oy;OLD-1;2025-12-01;2025-12-31;800.00\n"},
	}
	if code, _ := post("/opening/draft", draft); code != http.StatusSeeOther {
		t.Fatalf("save draft: %d", code)
	}
	page = get("/opening")
	if !strings.Contains(page, `data-code="receivables_mismatch"`) || strings.Contains(page, `action="/opening/post"`) {
		t.Fatal("mismatch preview shows no error or offers posting")
	}
	if code, _ := post("/opening/post", url.Values{"digest": {strings.Repeat("0", 64)}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("post mismatched opening: %d", code)
	}

	draft.Set("receivables", draft.Get("receivables")+"Toinen Oy;OLD-2;2025-12-10;;200.00\n")
	if code, _ := post("/opening/draft", draft); code != http.StatusSeeOther {
		t.Fatalf("save corrected draft: %d", code)
	}
	d := digest(get("/opening"))
	if code, _ := post("/opening/post", url.Values{"digest": {d}}); code != http.StatusSeeOther {
		t.Fatalf("post opening: %d", code)
	}
	if code, _ := post("/opening/post", url.Values{"digest": {d}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("repeat post without a draft: %d", code)
	}
	var entryID int64
	var items int
	if err := sqlDB.QueryRow(`SELECT journal_entry_id, (SELECT COUNT(*) FROM sales_invoices WHERE opening_id = o.id) FROM opening_balances o WHERE status = 'posted'`).Scan(&entryID, &items); err != nil || items != 2 {
		t.Fatalf("posted opening: entry %d items %d %v", entryID, items, err)
	}
	page = get("/opening")
	if !strings.Contains(page, "OLD-2") || !strings.Contains(page, "data-opening-active") {
		t.Fatal("posted opening and its items not shown")
	}
	get(fmt.Sprintf("/journal/%d", entryID))
	if code, _ := post(fmt.Sprintf("/journal/%d/reverse", entryID), url.Values{"reverse_date": {"2026-01-02"}, "reason": {"try"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("generic reverse of the opening entry: %d", code)
	}
	get("/help/opening-balances")
	get("/accounts")
}

// TestOpeningFormPriorYearColumns: the prior-year column of a balance-sheet
// account is the prior year-end balance sheet, of a P&L account the
// prior-year income statement.
func TestOpeningFormPriorYearColumns(t *testing.T) {
	form := url.Values{"cutover_date": {"2026-07-01"}, "bal_1910": {"100,00"}, "cmp_1910": {"80,00"}, "cmp_2090": {"80,00"}, "cmp_4000": {"200,00"}}
	r := httptest.NewRequest(http.MethodPost, "/opening", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	in, f, problems := openingInputFromRequest(r, "fi", []string{"1910", "2090", "4000"}, map[string]bool{"1910": true, "2090": true})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if fmt.Sprint(in.ComparativeBalances) != "[{1910 8000} {2090 8000}]" || fmt.Sprint(in.Comparatives) != "[{4000 20000}]" {
		t.Fatalf("comparative balances %v, comparatives %v", in.ComparativeBalances, in.Comparatives)
	}
	if back := openingFormFrom(in, "fi"); back.Comparative["1910"] != "80,00" || back.Comparative["4000"] != "200,00" || f.Comparative["2090"] != "80,00" {
		t.Fatalf("form round trip: %+v", back.Comparative)
	}
}
