package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

var (
	boxRowRe  = regexp.MustCompile(`<tr data-field="(\d{3})" data-code="[a-z_]+" data-cents="(-?\d+)">`)
	digestRe  = regexp.MustCompile(`name="input_digest" value="([0-9a-f]{64})"`)
	vatFields = func(html string) map[string]int64 {
		out := map[string]int64{}
		for _, m := range boxRowRe.FindAllStringSubmatch(html, -1) {
			c, _ := strconv.ParseInt(m[2], 10, 64)
			out[m[1]] = c
		}
		return out
	}
)

func TestVATReturnPageMatchesToolAndConfirms(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := newNoRedirectClient(t)
	ctx := context.Background()

	get := func(path string) (int, string) {
		t.Helper()
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, resp)
		if strings.HasSuffix(path, "/csv") {
			return resp.StatusCode, body
		}
		assertCleanHTML(t, path, body)
		return resp.StatusCode, body
	}
	_, html := get("/setup")
	resp, err := client.PostForm(ts.URL+"/setup", url.Values{
		"csrf_token": {extractCSRFFromHTML(t, html)}, "admin_name": {"Aino Admin"}, "admin_email": {"aino@esimerkki.fi"},
		"admin_password": {"correct-horse-battery-staple"}, "admin_password_confirm": {"correct-horse-battery-staple"},
		"company_name": {"Esimerkki Oy"}, "business_id": {"2345678-0"}, "vat_registered": {"1"}, "vat_number": {"FI23456780"},
		"address": {"Esimerkkikatu 1, 00100 Helsinki"}, "vat_period": {"quarterly"}, "fy_start_month": {"1"}, "book_start_date": {"2026-01-01"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, resp)

	customer, err := invoicing.CreateContact(ctx, sqlDB, invoicing.ContactInput{Type: "customer", Name: "Asiakas Oy", Address: "Asiakaskatu 2, 00200 Helsinki"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sale, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{ContactID: &customer, CustomerName: "Asiakas Oy", Date: "2026-01-10", DueDate: "2026-01-24",
		Lines: []invoicing.SalesLineInput{{Description: "Dev", QtyMilli: 1000, UnitPriceCents: 1000_00, VATRateBP: 2550}, {Description: "Book", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 1350}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = invoicing.FinaliseSalesInvoice(ctx, sqlDB, sale, nil); err != nil {
		t.Fatal(err)
	}
	expense, err := ledger.GetAccountByCode(ctx, sqlDB, "6100")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = invoicingtest.PostPurchase(t, sqlDB, invoicing.PurchaseInvoiceInput{SupplierName: "EU SaaS", Date: "2026-02-01", DueDate: "2026-02-15", VATTreatment: "eu_services",
		Lines: []invoicing.PurchaseLineInput{{Description: "Hosting", AccountID: expense.ID, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}}}); err != nil {
		t.Fatal(err)
	}

	_, page := get("/vat/2026-Q1")
	web := vatFields(page)
	want := map[string]int64{"301": 255_00, "302": 13_50, "303": 0, "305": 0, "306": 25_50, "307": 25_50, "308": 268_50,
		"309": 0, "311": 0, "312": 0, "313": 0, "314": 100_00}
	if !reflect.DeepEqual(web, want) {
		t.Fatalf("web fields = %v, want %v", web, want)
	}
	var userID int64
	if err = sqlDB.QueryRow(`SELECT id FROM users LIMIT 1`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	result := tools.NewRegistry().Execute(ctx, tools.CallContext{DB: sqlDB, Scope: "read", Lang: "en", User: auth.User{ID: userID, Role: "admin"}},
		"vat_return_get", json.RawMessage(`{"period":"2026-Q1"}`))
	summary, _ := result.Data.(map[string]any)["summary"].(map[string]any)
	if result.IsError || !reflect.DeepEqual(summary["mytax_boxes"], web) {
		t.Fatalf("tool fields = %v, web %v", summary["mytax_boxes"], web)
	}
	m := digestRe.FindStringSubmatch(page)
	if m == nil || summary["input_digest"] != m[1] || summary["status"] != "ready" {
		t.Fatalf("digest page %v tool %v status %v", m, summary["input_digest"], summary["status"])
	}
	for _, wantHTML := range []string{i18n.T("en", "vatbox.eu_services_purchase_tax_hint"), `href="/deadlines"`, `id="vat-reconciliation"`, i18n.T("en", "vat.ledger_ok")} {
		if !strings.Contains(page, wantHTML) {
			t.Errorf("VAT page missing %q", wantHTML)
		}
	}
	if _, list := get("/vat"); !strings.Contains(list, `id="vat-status-totals"`) || !strings.Contains(list, `data-status="ready"`) {
		t.Fatalf("VAT list lacks status totals")
	}
	if _, csv := get("/vat/2026-Q1/csv"); !strings.Contains(csv, ",box,306,eu_services_purchase_tax,") || !strings.Contains(csv, ",box,308,tax_payable,") {
		t.Fatalf("CSV lacks return fields:\n%s", csv)
	}

	confirm := func(digest string) (int, string) {
		t.Helper()
		form := url.Values{"csrf_token": {extractCSRFFromHTML(t, page)}}
		if digest != "" {
			form.Set("input_digest", digest)
		}
		res, postErr := client.PostForm(ts.URL+"/vat/2026-Q1/file", form)
		if postErr != nil {
			t.Fatal(postErr)
		}
		return res.StatusCode, readBody(t, res)
	}
	for _, digest := range []string{"", strings.Repeat("0", 64)} {
		if status, body := confirm(digest); status != http.StatusConflict || !strings.Contains(body, i18n.T("en", "vat.err_stale")) {
			t.Fatalf("missing/stale review confirm = %d", status)
		}
	}
	var writes int
	if err = sqlDB.QueryRow(`SELECT (SELECT COUNT(*) FROM vat_return_snapshots) +
		(SELECT COUNT(*) FROM period_lock_reasons WHERE reason='vat_filing')`).Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("rejected confirmation wrote snapshots or locks: %d, %v", writes, err)
	}
	if status, _ := confirm(m[1]); status != http.StatusSeeOther {
		t.Fatalf("confirm = %d", status)
	}
	_, page = get("/vat/2026-Q1")
	if !strings.Contains(page, `data-snapshot-revision="1"`) || !strings.Contains(page, `data-status="confirmed"`) ||
		!strings.Contains(page, `data-confirmed-cents="26850"`) || !reflect.DeepEqual(vatFields(page), web) {
		t.Fatalf("confirmed page lacks snapshot")
	}
	// The dashboard now points at the oldest ended return that is not confirmed.
	if _, dash := get("/"); !strings.Contains(dash, `data-vat-state="unconfirmed"`) || !strings.Contains(dash, `href="/vat/2026-Q2"`) {
		t.Fatalf("dashboard VAT state missing")
	}
	if _, nilPage := get("/vat/2026-Q2"); !strings.Contains(nilPage, `data-field="056"`) || len(vatFields(nilPage)) != 0 || !digestRe.MatchString(nilPage) {
		t.Fatal("nil return must show only 056 and allow confirmation")
	}
}
