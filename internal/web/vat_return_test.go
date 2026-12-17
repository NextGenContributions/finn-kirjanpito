package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	htmlpkg "html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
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

func TestHistoricalVATReturnSurvivesCompanyVATChanges(t *testing.T) {
	for _, mode := range []string{"monthly", "deregistered"} {
		t.Run(mode, func(t *testing.T) {
			s, db, _, _ := booksTestServer(t)
			session := archiveSession(t, s, "vat-history@example.com", "admin")
			ctx, now := t.Context(), time.Now().UTC()
			year := now.Year() - 1
			code := fmt.Sprintf("%d-Q4", year)
			path := "/vat/" + code
			admin, err := auth.LookupSession(ctx, db, session.cookie)
			if err != nil {
				t.Fatal(err)
			}
			execBooksFixture(t, db, `UPDATE company SET vat_period='quarterly'`)
			account := func(code string) int64 {
				t.Helper()
				a, accountErr := ledger.GetAccountByCode(ctx, db, code)
				if accountErr != nil {
					t.Fatal(accountErr)
				}
				return a.ID
			}
			bank, sales, vatControl := account("1910"), account("4000"), account("2960")
			postSale := func(day int) {
				t.Helper()
				tx, beginErr := db.BeginTx(ctx, nil)
				if beginErr != nil {
					t.Fatal(beginErr)
				}
				defer tx.Rollback()
				_, postErr := tax.PostManualEntry(ctx, tx, ledger.EntryInput{Date: fmt.Sprintf("%d-12-%02d", year, day),
					Description: "Cash sale", SourceType: ledger.SourceManual, SupportReference: "Original receipt", Lines: []ledger.PostingInput{
						{AccountID: bank, DebitCents: 12_550},
						{AccountID: sales, CreditCents: 10_000},
						{AccountID: vatControl, CreditCents: 2550, VAT: &ledger.PostingVAT{
							Class: ledger.VATClassOutputDomestic, RateBP: 2550, BaseCents: 10_000}},
					}})
				if postErr != nil {
					t.Fatal(postErr)
				}
				if commitErr := tx.Commit(); commitErr != nil {
					t.Fatal(commitErr)
				}
			}
			postSale(10)
			p, err := vat.ParsePeriod(ctx, db, code)
			if err != nil {
				t.Fatal(err)
			}
			r, err := vat.ComputeReturn(ctx, db, p, now)
			if err != nil {
				t.Fatal(err)
			}
			if _, confirmErr := vat.ConfirmReturn(ctx, db, p, &admin.User.ID, r.InputDigest); confirmErr != nil {
				t.Fatal(confirmErr)
			}
			if mode == "deregistered" {
				execBooksFixture(t, db, `UPDATE company SET vat_registered=0, vat_end_date=?`, p.EndDate)
			} else {
				execBooksFixture(t, db, `UPDATE company SET vat_period='monthly'`)
			}
			list := archiveRequest(s, session, http.MethodGet, "/vat", "", nil)
			if list.Code != http.StatusOK || strings.Count(list.Body.String(), `href="`+path+`">`+code+`</a>`) != 1 {
				t.Fatalf("GET /vat: %d; want one row for %s", list.Code, code)
			}
			detail := archiveRequest(s, session, http.MethodGet, path, "", nil)
			if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), code) {
				t.Fatalf("GET %s: %d", path, detail.Code)
			}
			if _, f, settleErr := vat.RecordSettlement(ctx, db, vat.SettlementInput{
				Period: code, Date: fmt.Sprintf("%d-01-01", year+1), AmountCents: 2550, UserID: &admin.User.ID,
			}); settleErr != nil || f.OutstandingCents != 0 {
				t.Fatalf("historical settlement outstanding = %d (%v)", f.OutstandingCents, settleErr)
			}
			if reopenErr := vat.ReopenFiledPeriod(ctx, db, code, &admin.User.ID, "Missing receipt"); reopenErr != nil {
				t.Fatal(reopenErr)
			}
			postSale(11)
			p, err = vat.ParsePeriod(ctx, db, code)
			if err != nil {
				t.Fatal(err)
			}
			r, err = vat.ComputeReturn(ctx, db, p, now)
			if err != nil {
				t.Fatal(err)
			}
			if replacement, correctErr := vat.CorrectReturn(ctx, db, p, &admin.User.ID, "Book the missing receipt", r.InputDigest); correctErr != nil ||
				replacement.Revision != 2 || replacement.NetPayableCents != 5100 {
				t.Fatalf("R1 = %+v (%v)", replacement, correctErr)
			}
		})
	}
}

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
	if err = sqlDB.QueryRow(`SELECT id FROM users WHERE role='admin'`).Scan(&userID); err != nil {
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

	// Confirming is local: the page says so and asks for submission evidence.
	for _, wantHTML := range []string{`data-stage="confirmed"`, `data-next-step="submit"`, `id="vat-submit-form"`, `data-settlement-state="unpaid"`,
		i18n.T("en", "vat.status_confirmed"), htmlpkg.EscapeString(i18n.T("en", "vat.lifecycle_guide")), `href="/vat/2026-Q1/revisions/1/summary"`} {
		if !strings.Contains(page, wantHTML) {
			t.Errorf("confirmed page missing %q", wantHTML)
		}
	}
	postMultipart := func(path string, fields map[string]string, receipt string) (int, string) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("csrf_token", extractCSRFFromHTML(t, page))
		for k, v := range fields {
			_ = mw.WriteField(k, v)
		}
		if receipt != "" {
			fw, _ := mw.CreateFormFile("receipt", "receipt.pdf")
			_, _ = fw.Write([]byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n" + receipt))
		}
		_ = mw.Close()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		res, postErr := client.Do(req)
		if postErr != nil {
			t.Fatal(postErr)
		}
		return res.StatusCode, readBody(t, res)
	}
	submit := map[string]string{"revision": "1", "channel": "omavero", "submitted_on": "2026-04-30", "submitted_time": "12:30"}
	if status, body := postMultipart("/vat/2026-Q1/submit", submit, ""); status != http.StatusUnprocessableEntity ||
		!strings.Contains(body, htmlpkg.EscapeString(i18n.T("en", "vat.err_evidence_required"))) {
		t.Fatalf("submission without evidence = %d", status)
	}
	submit["vero_reference"] = "VERO-Q1"
	if status, _ := postMultipart("/vat/2026-Q1/submit", submit, ""); status != http.StatusSeeOther {
		t.Fatalf("web submission = %d", status)
	}

	// The tools read and write the same lifecycle with the same rules.
	writer := tools.CallContext{DB: sqlDB, Scope: "write", Lang: "en", User: auth.User{ID: userID, Role: "admin"}, Confirmed: true}
	call := func(cc tools.CallContext, name, args string) tools.ToolResult {
		t.Helper()
		return tools.NewRegistry().Execute(ctx, cc, name, json.RawMessage(args))
	}
	toolFiling := func() vat.Filing {
		t.Helper()
		res := call(writer, "vat_return_get", `{"period":"2026-Q1"}`)
		f, ok := res.Data.(map[string]any)["summary"].(map[string]any)["filing"].(vat.Filing)
		if res.IsError || !ok {
			t.Fatalf("vat_return_get filing = %+v", res)
		}
		return f
	}
	if f := toolFiling(); f.Stage != vat.StageSubmitted || f.Active().Submission.VeroReference != "VERO-Q1" || f.OutstandingCents != 268_50 ||
		f.Active().Submission.SubmittedAt != "2026-04-30T12:30:00+03:00" || f.Active().TransferEntryID == 0 ||
		!strings.Contains(page, `data-transfer-entry="`+strconv.FormatInt(f.Active().TransferEntryID, 10)+`"`) {
		t.Fatalf("tool sees %+v", f)
	}
	unconfirmed := writer
	unconfirmed.Confirmed = false
	if res := call(unconfirmed, "vat_settlement", `{"period":"2026-Q1","revision":1,"action":"record","date":"2026-04-30","amount_cents":10000}`); res.ConfirmRequired == nil {
		t.Fatalf("settlement without confirmation = %+v", res)
	}
	for args, code := range map[string]string{
		`{"period":"2026-Q1","revision":1,"action":"submit","channel":"paper","date":"2026-04-30","vero_reference":"OTHER"}`: "vat_evidence_immutable",
		`{"period":"2026-Q1","revision":1,"action":"accept","date":"2026-04-30"}`:                                            "vat_evidence_required",
	} {
		if res := call(writer, "vat_return_submit", args); res.ErrorCode != code {
			t.Errorf("vat_return_submit %s = %s %s", args, res.ErrorCode, res.Summary)
		}
	}
	if res := call(writer, "vat_return_correct", `{"period":"2026-Q1","action":"confirm","reason":"x","input_digest":"`+m[1]+`"}`); res.ErrorCode != "vat_reopen_required" {
		t.Errorf("correction of locked return = %s", res.ErrorCode)
	}
	if res := call(writer, "vat_settlement", `{"period":"2026-Q1","revision":1,"action":"record","date":"2026-04-30","amount_cents":26851}`); res.ErrorCode != "vat_settlement_amount" {
		t.Errorf("over-settlement = %s", res.ErrorCode)
	}
	if res := call(writer, "vat_settlement", `{"period":"2026-Q1","revision":1,"action":"record","date":"2026-04-30","amount_cents":10000,"bank_reference":"RF11"}`); res.IsError {
		t.Fatalf("tool settlement = %+v", res)
	}
	if res := call(writer, "vat_return_submit", `{"period":"2026-Q1","revision":1,"action":"accept","date":"2026-05-02","vero_reference":"ACK-1"}`); res.IsError {
		t.Fatalf("tool acceptance = %+v", res)
	}
	_, page = get("/vat/2026-Q1")
	for _, wantHTML := range []string{`data-stage="accepted"`, `data-outstanding-cents="16850"`, `data-settlement-state="partially_paid"`, "ACK-1", "RF11"} {
		if !strings.Contains(page, wantHTML) {
			t.Errorf("page after tool writes missing %q", wantHTML)
		}
	}
	resp, err = client.PostForm(ts.URL+"/vat/2026-Q1/settlements", url.Values{"csrf_token": {extractCSRFFromHTML(t, page)}, "revision": {"1"},
		"kind": {"payment"}, "date": {"2026-05-03"}, "amount": {"168.50"}, "account_code": {"1910"}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("web settlement = %v %v", resp, err)
	}
	_ = readBody(t, resp)
	if f := toolFiling(); f.OutstandingCents != 0 || f.SettlementState != vat.SettleSettled || len(f.Settlements) != 2 || f.Stage != vat.StageAccepted {
		t.Fatalf("tool after web settlement = %+v", f)
	}
	var nonzero int
	if err = sqlDB.QueryRow(`SELECT COUNT(*) FROM (
		SELECT a.code FROM postings p JOIN accounts a ON p.account_id=a.id
		WHERE a.code IN ('1918','2960') GROUP BY a.code HAVING SUM(p.debit_cents-p.credit_cents) != 0
	)`).Scan(&nonzero); err != nil || nonzero != 0 {
		t.Fatalf("VAT controls not cleared after settlement: %d, %v", nonzero, err)
	}
	if _, list := get("/vat"); !strings.Contains(list, `data-stage="accepted" data-settlement-state="settled"`) {
		t.Fatal("VAT list lacks accepted/settled state")
	}
	if status, summaryCSV := get("/vat/2026-Q1/revisions/1/summary"); status != http.StatusOK || !strings.Contains(summaryCSV, "not_a_submission_file") ||
		!strings.Contains(summaryCSV, "VERO-Q1") {
		t.Fatalf("revision summary = %d %s", status, summaryCSV)
	}
	if _, deadlines := get("/deadlines"); !strings.Contains(deadlines, `data-filing-stage="accepted"`) {
		t.Fatal("deadline does not show the accepted stage")
	}
	var audits int
	if err = sqlDB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action IN ('vat_period_filed', 'vat_return_submitted', 'vat_return_accepted', 'vat_settlement_recorded')`).Scan(&audits); err != nil || audits != 5 {
		t.Fatalf("transition audits = %d, %v", audits, err)
	}

	// Replace a settled return. Only the new purchase's deductible VAT
	// transfers to 2960; the original payments now leave a refund due.
	if res := call(writer, "vat_return_correct", `{"period":"2026-Q1","action":"reopen","reason":"Missed purchase"}`); res.IsError {
		t.Fatalf("tool reopen = %+v", res)
	}
	if _, err = invoicingtest.PostPurchase(t, sqlDB, invoicing.PurchaseInvoiceInput{SupplierName: "Shop", Date: "2026-02-12", DueDate: "2026-02-15",
		Lines: []invoicing.PurchaseLineInput{{Description: "Supplies", AccountID: expense.ID, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}}}); err != nil {
		t.Fatal(err)
	}
	_, page = get("/vat/2026-Q1")
	review := digestRe.FindStringSubmatch(page)
	if review == nil || !strings.Contains(page, `data-delta-field="308" data-delta-cents="-2550"`) || strings.Contains(page, `id="vat-submit-form"`) {
		t.Fatal("missing correction preview or reopened revision can be submitted")
	}
	resp, err = client.PostForm(ts.URL+"/vat/2026-Q1/correct", url.Values{"csrf_token": {extractCSRFFromHTML(t, page)},
		"reason": {"Missed purchase"}, "input_digest": {review[1]}})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("web correction = %v %v", resp, err)
	}
	_ = readBody(t, resp)
	f := toolFiling()
	if f.ActiveLabel != "R1" || f.Active().Correction.DeltaPayableCents != -25_50 || f.OutstandingCents != -25_50 || f.SettlementState != vat.SettleRefundDue {
		t.Fatalf("tool after correction = %+v", f)
	}
	if _, old := get("/vat/2026-Q1?revision=1"); !strings.Contains(old, "VERO-Q1") || !strings.Contains(old, `data-confirmed-cents="26850"`) ||
		strings.Contains(old, `id="vat-submit-form"`) {
		t.Fatal("original evidence or frozen figures missing, or superseded version editable")
	}
	if res := call(writer, "vat_settlement", `{"period":"2026-Q1","revision":1,"action":"record","date":"2026-05-10","amount_cents":2550}`); res.ErrorCode != "vat_revision_stale" {
		t.Fatalf("payment on superseded revision = %+v", res)
	}
	if status, _ := postMultipart("/vat/2026-Q1/submit", map[string]string{
		"revision": "2", "channel": "file_upload", "submitted_on": "2026-05-10",
	}, "replacement receipt"); status != http.StatusSeeOther {
		t.Fatalf("receipt-only submission = %d", status)
	}
	receipt := toolFiling().Active().Submission.Receipt
	if receipt == nil || len(receipt.SHA256) != 64 || receipt.Size == 0 {
		t.Fatalf("missing receipt metadata: %+v", receipt)
	}
	resp, err = client.Get(ts.URL + receipt.Link)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(readBody(t, resp), "replacement receipt") {
		t.Fatalf("receipt download: %v %v", resp, err)
	}
}
