package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func TestP17IncomeTaxWebAndToolAgree(t *testing.T) {
	ctx := t.Context()
	s, db := newTestServer(t)
	execBooksFixture(t, db, `INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
		VALUES (1,'Vero Oy','1234567-8',0,'monthly',1,'2025-01-01')`)
	user, err := auth.CreateUser(ctx, db, "tax@example.com", "Admin", "a long test password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, err := auth.CreateUser(ctx, db, "member@example.com", "Member", "a long test password", "member")
	if err != nil {
		t.Fatal(err)
	}
	cookie, session, err := auth.CreateSession(ctx, db, user)
	if err != nil {
		t.Fatal(err)
	}
	memberCookie, memberSession, err := auth.CreateSession(ctx, db, member)
	if err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateAPIToken(ctx, db, user, "tax admin", "write", 0)
	if err != nil {
		t.Fatal(err)
	}
	webPost := func(path string, form url.Values, asMember bool) *httptest.ResponseRecorder {
		value, csrf := cookie, session.CSRFToken
		if asMember {
			value, csrf = memberCookie, memberSession.CSRFToken
		}
		form.Set("csrf_token", csrf)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: value})
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	request := func(sessionID, payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		if sessionID != "" {
			r.Header.Set("Mcp-Session-Id", sessionID)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	initResp := request("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`)
	mcpID := initResp.Header().Get("Mcp-Session-Id")
	if initResp.Code != 200 || mcpID == "" {
		t.Fatalf("MCP initialize: %d %s", initResp.Code, initResp.Body)
	}
	call := func(name, args string) (json.RawMessage, map[string]string) {
		t.Helper()
		w := request(mcpID, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args))
		var envelope struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				Data json.RawMessage `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || w.Code != 200 || len(envelope.Result.Content) != 1 {
			t.Fatalf("MCP %s: %d %s (%v)", name, w.Code, w.Body, err)
		}
		if !envelope.Result.IsError {
			return envelope.Result.Data, nil
		}
		var failure map[string]string
		if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &failure); err != nil {
			t.Fatal(err)
		}
		return nil, failure
	}
	confirm := func(name, args string) (json.RawMessage, map[string]string) {
		t.Helper()
		_, challenge := call(name, args)
		if challenge["error_code"] != "confirmation_required" {
			return nil, challenge
		}
		return call(name, strings.TrimSuffix(args, "}")+fmt.Sprintf(`,"confirmation_token":%q}`, challenge["confirmation_token"]))
	}
	post := func(date, debit, credit string, cents int64) {
		t.Helper()
		d, err := ledger.GetAccountByCode(ctx, db, debit)
		if err != nil {
			t.Fatal(err)
		}
		c, err := ledger.GetAccountByCode(ctx, db, credit)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.CreateEntry(ctx, db, ledger.EntryInput{Date: date, Description: "Source", SupportReference: "Evidence", CreatedBy: &user,
			Lines: []ledger.PostingInput{{AccountID: d.ID, DebitCents: cents}, {AccountID: c.ID, CreditCents: cents}}}); err != nil {
			t.Fatal(err)
		}
	}
	post("2025-03-01", "1910", "9000", 500_000)
	post("2025-04-01", "6100", "1910", 10_000)
	post("2025-05-01", "1765", "1910", 40_000)

	if w := webPost("/year-end/2025/income-tax/adjustment-add", url.Values{"category": {"fines_penalties"}, "base": {"100,00"}, "note": {"Fine"}}, true); w.Code != http.StatusForbidden {
		t.Fatalf("member added an adjustment: %d", w.Code)
	}
	if w := webPost("/year-end/2025/income-tax/adjustment-add", url.Values{"category": {"fines_penalties"}, "base": {"100,00"}, "note": {"Fine"}}, false); w.Code != http.StatusSeeOther {
		t.Fatalf("web adjustment: %d %s", w.Code, w.Body)
	}
	if _, failure := confirm("income_tax_adjustments", `{"year":2025,"action":"add","category":"manual_add","base_cents":5}`); failure["error_code"] != "invalid_income_tax" {
		t.Fatalf("MCP accepted a manual adjustment without a note: %v", failure)
	}

	page := getBooks(s, cookie, "/year-end/2025/income-tax")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "EVL 16 § 5 kohta") || !strings.Contains(page.Body.String(), "data-income-tax-not-filed") {
		t.Fatalf("web page: %d %s", page.Code, page.Body)
	}
	assertCleanHTML(t, "/year-end/2025/income-tax", page.Body.String())
	match := regexp.MustCompile(`name="digest" value="([0-9a-f]{64})"`).FindStringSubmatch(page.Body.String())
	if match == nil {
		t.Fatal("web page has no record form")
	}
	data, failure := call("income_tax_preview", `{"year":2025}`)
	var preview struct {
		Digest string                  `json:"digest"`
		Calc   tax.CorporateTaxResult  `json:"calculation"`
		Lines  []reports.IncomeTaxLine `json:"planned_lines"`
		Filed  bool                    `json:"filed"`
	}
	if err := json.Unmarshal(data, &preview); err != nil || failure != nil || preview.Digest != match[1] || preview.Filed {
		t.Fatalf("MCP preview differs from web: %s %v (%v)", data, failure, err)
	}
	// (5 000 − 100) + 100 fine = 5 000 → 1 000 tax; 400 from prepayments, 600 payable.
	if preview.Calc.TaxCents != 100_000 || len(preview.Lines) != 3 || preview.Lines[2].CreditCents != 60_000 {
		t.Fatalf("preview figures: %+v %+v", preview.Calc, preview.Lines)
	}
	data, _ = call("income_tax_preview", `{"year":2025,"what_if_adjustments":[{"category":"representation_50","base_cents":1000}]}`)
	if strings.Contains(string(data), `"digest"`) || !strings.Contains(string(data), `"what_if":true`) {
		t.Fatalf("what-if returned a postable digest: %s", data)
	}

	data, failure = confirm("income_tax_post", fmt.Sprintf(`{"year":2025,"action":"post","digest":%q}`, preview.Digest))
	var posted struct {
		Record reports.IncomeTaxRecord `json:"record"`
		Filed  bool                    `json:"filed"`
	}
	if err := json.Unmarshal(data, &posted); err != nil || failure != nil || posted.Record.JournalEntryID == nil || posted.Filed {
		t.Fatalf("MCP post: %s %v (%v)", data, failure, err)
	}
	if w := webPost("/year-end/2025/income-tax/post", url.Values{"digest": {preview.Digest}}, false); w.Code != http.StatusSeeOther {
		t.Fatalf("web retry of the same review: %d %s", w.Code, w.Body)
	}
	var entries int
	if err := db.QueryRow(`SELECT COUNT(*) FROM journal_entries WHERE source_type='income_tax'`).Scan(&entries); err != nil || entries != 1 {
		t.Fatalf("tax entries = %d (%v)", entries, err)
	}
	data, _ = call("income_tax_get", `{"year":2025}`)
	if !strings.Contains(string(data), fmt.Sprintf(`"journal_entry_id":%d`, *posted.Record.JournalEntryID)) || !strings.Contains(string(data), `"recorded_stale":false`) {
		t.Fatalf("MCP get after post: %s", data)
	}
	page = getBooks(s, cookie, "/year-end/2025/income-tax")
	if !strings.Contains(page.Body.String(), fmt.Sprintf(`data-income-tax-recorded="%d"`, posted.Record.ID)) || strings.Contains(page.Body.String(), "data-income-tax-post") {
		t.Fatalf("web page after MCP post: %s", page.Body)
	}
	if w := getBooks(s, cookie, fmt.Sprintf("/journal/%d", *posted.Record.JournalEntryID)); w.Code != 200 || !strings.Contains(w.Body.String(), "/year-end/2025/income-tax") {
		t.Fatalf("journal entry does not link its workpaper: %d", w.Code)
	}

	csvResp := getBooks(s, cookie, "/year-end/2025/income-tax/export.csv")
	printResp := getBooks(s, cookie, "/year-end/2025/income-tax/print")
	if csvResp.Code != 200 || !strings.Contains(csvResp.Body.String(), "filed_6b,no") || printResp.Code != 200 || strings.Contains(printResp.Body.String(), "/income-tax/post") {
		t.Fatalf("export/print: %d %d", csvResp.Code, printResp.Code)
	}
	var filings int
	if err := db.QueryRow(`SELECT COUNT(*) FROM statutory_filing_events`).Scan(&filings); err != nil || filings != 0 {
		t.Fatalf("export or print recorded a filing: %d %v", filings, err)
	}
	w := getBooks(s, cookie, "/reports/books-export?year=2025")
	if w.Code != 200 {
		t.Fatalf("books export: %d", w.Code)
	}
	rows := readBooksCSV(t, readBooksZIP(t, w.Body.Bytes())["income_tax_workpapers.csv"])
	found := false
	for _, row := range rows {
		if row["line_type"] == "adjustment" && row["key"] == "fines_penalties" && row["amount_cents"] == "10000" && row["status"] == "recorded" {
			found = true
		}
	}
	if !found {
		t.Fatalf("books export lacks the workpaper: %v", rows)
	}
}
