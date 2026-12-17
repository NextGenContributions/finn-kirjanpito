package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

func TestP16SchedulesAgreeAcrossWebAndMCP(t *testing.T) {
	ctx := t.Context()
	s, db := newTestServer(t)
	execBooksFixture(t, db, `INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
		VALUES (1,'Schedule Oy','1234567-8',0,'monthly',1,'2025-01-01')`)
	user, err := auth.CreateUser(ctx, db, "schedules@example.com", "Admin", "a long test password", "admin")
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
	token, err := auth.CreateAPIToken(ctx, db, user, "schedule admin", "write", 0)
	if err != nil {
		t.Fatal(err)
	}
	memberToken, err := auth.CreateAPIToken(ctx, db, member, "schedule member", "write", 0)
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
	request := func(key, sessionID, payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		if sessionID != "" {
			r.Header.Set("Mcp-Session-Id", sessionID)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	mcpSession := func(key string) string {
		t.Helper()
		w := request(key, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`)
		if w.Code != 200 || w.Header().Get("Mcp-Session-Id") == "" {
			t.Fatalf("MCP initialize: %d %s", w.Code, w.Body)
		}
		return w.Header().Get("Mcp-Session-Id")
	}
	adminMCP, memberMCP := mcpSession(token), mcpSession(memberToken)
	call := func(key, sessionID, name, args string) (json.RawMessage, map[string]string) {
		t.Helper()
		w := request(key, sessionID, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args))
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
	confirm := func(name, args string) json.RawMessage {
		t.Helper()
		_, challenge := call(token, adminMCP, name, args)
		if challenge["error_code"] != "confirmation_required" || challenge["confirmation_token"] == "" {
			t.Fatalf("MCP confirmation %s: %v", name, challenge)
		}
		args = strings.TrimSuffix(args, "}") + fmt.Sprintf(`,"confirmation_token":%q}`, challenge["confirmation_token"])
		data, failure := call(token, adminMCP, name, args)
		if failure != nil {
			t.Fatalf("MCP %s: %v", name, failure)
		}
		return data
	}
	account := func(code string) int64 {
		t.Helper()
		a, err := ledger.GetAccountByCode(ctx, db, code)
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	postSource := func(date, code string, cents int64) (int64, int64) {
		t.Helper()
		debit, bank := account(code), account("1910")
		entry, err := ledger.CreateEntry(ctx, db, ledger.EntryInput{Date: date, Description: "Source", SupportReference: "Evidence",
			CreatedBy: &user, Lines: []ledger.PostingInput{{AccountID: debit, DebitCents: cents}, {AccountID: bank, CreditCents: cents}}})
		if err != nil {
			t.Fatal(err)
		}
		var posting int64
		if err := db.QueryRow(`SELECT id FROM postings WHERE entry_id=? AND account_id=?`, entry, debit).Scan(&posting); err != nil {
			t.Fatal(err)
		}
		return entry, posting
	}
	entry, line := postSource("2025-12-10", "6100", 10001)
	sourcePath := fmt.Sprintf("/accruals?source_kind=manual&source_line_id=%d", line)
	w := getBooks(s, cookie, fmt.Sprintf("/journal/%d", entry))
	if w.Code != 200 || !strings.Contains(w.Body.String(), strings.ReplaceAll(sourcePath, "&", "&amp;")) {
		t.Fatalf("journal omitted accrual action: %d", w.Code)
	}
	w = getBooks(s, cookie, sourcePath)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `action="/accruals/create"`) {
		t.Fatalf("source form: %d %s", w.Code, w.Body)
	}
	makeSchedule := url.Values{"source_kind": {"manual"}, "source_line_id": {strconv.FormatInt(line, 10)},
		"template": {"prepaid_expense"}, "start_date": {"2025-12-15"}, "months": {"2"}}
	if w = webPost("/accruals/create", makeSchedule, true); w.Code != http.StatusForbidden {
		t.Fatalf("member created a web accrual: %d", w.Code)
	}
	if _, got := call(memberToken, memberMCP, "accrual_create", fmt.Sprintf(`{"source_kind":"manual","source_line_id":%d,"template":"prepaid_expense","start_date":"2025-12-15","months":2}`, line)); got["error_code"] != "admin_required" {
		t.Fatalf("MCP differs from web role enforcement: %v", got)
	}
	if w = webPost("/accruals/create", makeSchedule, false); w.Code != http.StatusSeeOther {
		t.Fatalf("admin web accrual creation: %d %s", w.Code, w.Body)
	}
	run := confirm("accrual_run", `{"schedule_id":1,"through_date":"2026-01-31"}`)
	var posted ledger.AccrualRun
	if err := json.Unmarshal(run, &posted); err != nil || len(posted.Posted) != 2 ||
		posted.Posted[0].Cents != 5001 || posted.Posted[0].EndDate != "2025-12-31" ||
		posted.Posted[1].Cents != 5000 || posted.Posted[1].EndDate != "2026-01-31" {
		t.Fatalf("cross-year equal monthly run: %s (%v)", run, err)
	}
	w = webPost("/accruals/run", url.Values{"schedule_id": {"1"}, "through_date": {"2026-01-31"}}, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Posted 0 periods") ||
		!strings.Contains(w.Body.String(), fmt.Sprintf("/journal/%d", *posted.Posted[1].EntryID)) {
		t.Fatalf("web run did not see MCP post: %d %s", w.Code, w.Body)
	}
	_, acquisition := postSource("2025-01-01", "1250", 25000)
	assetForm := url.Values{"year": {"2025"}, "name": {"Loan laptop"}, "category": {"IT"}, "method": {"straight_line"},
		"acquired_date": {"2025-01-01"}, "cost": {"250.00"}, "salvage": {"50.00"}, "useful_life_years": {"2"},
		"account_id": {strconv.FormatInt(account("1910"), 10)}, "acquisition_posting_id": {strconv.FormatInt(acquisition, 10)}}
	w = webPost("/assets/save", assetForm, false)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bank account accepted by web: %d", w.Code)
	}
	_, failure := call(token, adminMCP, "asset_create", `{"name":"Wrong account","acquired_date":"2025-01-01","cost_cents":25000,"useful_life_years":2,"account_code":"1910"}`)
	if failure["error_code"] != "invalid_account_role" {
		t.Fatalf("MCP differs from web account validation: %v", failure)
	}
	assetForm.Set("account_id", strconv.FormatInt(account("1250"), 10))
	if w = webPost("/assets/save", assetForm, false); w.Code != http.StatusSeeOther {
		t.Fatalf("asset create: %d %s", w.Code, w.Body)
	}
	data, failure := call(token, adminMCP, "asset_list", `{"year":2025}`)
	var listed struct {
		Assets []reports.AssetView `json:"assets"`
	}
	if err := json.Unmarshal(data, &listed); err != nil || failure != nil || len(listed.Assets) != 1 || listed.Assets[0].PlannedYearCents != 10000 {
		t.Fatalf("MCP preview: %s %v (%v)", data, failure, err)
	}
	w = getBooks(s, cookie, "/assets?year=2025&edit=1")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Loan laptop") || !strings.Contains(w.Body.String(), "Depreciation schedule") {
		t.Fatalf("web asset preview: %d %s", w.Code, w.Body)
	}
	assertCleanHTML(t, "/assets", w.Body.String())
	if w = webPost("/assets/post-depreciation", url.Values{"year": {"2025"}}, false); w.Code != http.StatusSeeOther {
		t.Fatalf("web depreciation: %d %s", w.Code, w.Body)
	}
	data = confirm("asset_post_depreciation", `{"year":2025}`)
	if !strings.Contains(string(data), `"posted_count":0`) {
		t.Fatalf("MCP duplicate depreciation: %s", data)
	}
	w = getBooks(s, cookie, "/reports/books-export?year=2025")
	if w.Code != 200 {
		t.Fatalf("books export: %d %s", w.Code, w.Body)
	}
	zip := readBooksZIP(t, w.Body.Bytes())
	if assetRows, accrualRows := readBooksCSV(t, zip["fixed_assets.csv"]), readBooksCSV(t, zip["accrual_schedules.csv"]); len(assetRows) != 1 ||
		assetRows[0]["name"] != "Loan laptop" || len(accrualRows) != 2 || accrualRows[1]["period_end"] != "2026-01-31" ||
		accrualRows[1]["period_cents"] != "5000" || accrualRows[1]["period_entry_id"] != strconv.FormatInt(*posted.Posted[1].EntryID, 10) {
		t.Fatalf("missing workpapers: assets=%v accruals=%v", assetRows, accrualRows)
	}
}
