package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestMCPRoundTripAndTokenUI(t *testing.T) {
	srv, database := newTestServer(t)
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
		VALUES (1,'Test Oy','1234567-8',1,'quarterly',1,'2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(context.Background(), database, "mcp@example.com", "MCP", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, sess, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := ts.Client()
	create := func(scope string) string {
		t.Helper()
		form := url.Values{"name": {"test " + scope}, "scope": {scope}, "expires_in_days": {"0"}, "csrf_token": {sess.CSRFToken}}
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/settings/tokens", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		resp, requestErr := client.Do(req)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if resp.StatusCode != 201 {
			t.Fatalf("create token: %d %s", resp.StatusCode, body)
		}
		start := strings.Index(string(body), "<code>fk_")
		if start < 0 {
			t.Fatal("missing one-time token")
		}
		value := string(body)[start+len("<code>"):]
		return strings.SplitN(value, "</code>", 2)[0]
	}
	writeToken := create("write")
	readToken := create("read")
	filingToken := create("write")
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/settings/tokens", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	page, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	pageBody, err := io.ReadAll(page.Body)
	_ = page.Body.Close()
	if err != nil || strings.Contains(string(pageBody), writeToken) || strings.Contains(string(pageBody), readToken) {
		t.Fatal("token must only be displayed once")
	}
	request := func(method, token, session, body string) (int, http.Header, string) {
		t.Helper()
		req, requestErr := http.NewRequest(method, ts.URL+"/mcp", strings.NewReader(body))
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		resp, requestErr := client.Do(req)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		data, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		return resp.StatusCode, resp.Header, string(data)
	}
	if status, _, _ := request("POST", "", "", `{}`); status != 401 {
		t.Fatalf("cookie authenticated: %d", status)
	}
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	status, headers, body := request("POST", writeToken, "", init)
	session := headers.Get("Mcp-Session-Id")
	if status != 200 || session == "" || !strings.Contains(body, `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("initialize %d %s", status, body)
	}
	if notificationStatus, _, _ := request("POST", writeToken, session, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); notificationStatus != 202 {
		t.Fatalf("notification %d", notificationStatus)
	}
	if status, _, body = request("POST", writeToken, session, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); status != 200 || !strings.Contains(body, `"contact_create"`) || !strings.Contains(body, `"confirmation_token"`) ||
		!strings.Contains(body, `"eu_sales_list_get"`) || !strings.Contains(body, `"eu_sales_list_correct"`) || !strings.Contains(body, `"eu_sales_list_submit"`) {
		t.Fatalf("list %d %s", status, body)
	}
	call := func(token, sid, name, args string) string {
		t.Helper()
		payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
		callStatus, _, callBody := request("POST", token, sid, payload)
		if callStatus != 200 {
			t.Fatalf("%s HTTP %d: %s", name, callStatus, callBody)
		}
		return callBody
	}
	if body = call(writeToken, session, "contacts_list", `{}`); !strings.Contains(body, `"isError":false`) {
		t.Fatal(body)
	}
	productToken := create("write")
	productStatus, productHeaders, productBody := request("POST", productToken, "", init)
	productSession := productHeaders.Get("Mcp-Session-Id")
	if productStatus != 200 || productSession == "" {
		t.Fatalf("initialize product session: %d %s", productStatus, productBody)
	}
	productCall := func(name, args string) string {
		t.Helper()
		return call(productToken, productSession, name, args)
	}
	var saleAccount, controlAccount int64
	if scanErr := database.QueryRow(`SELECT (SELECT id FROM accounts WHERE code='4000'), (SELECT id FROM accounts WHERE code='1700')`).
		Scan(&saleAccount, &controlAccount); scanErr != nil {
		t.Fatal(scanErr)
	}
	if body = productCall("product_create", fmt.Sprintf(`{"name":"Bad product","sale_account_id":%d,"unit_price_cents":100}`, controlAccount)); !strings.Contains(body, "invalid_account_role") {
		t.Fatalf("MCP accepted a subledger control account for sales: %s", body)
	}
	if body = productCall("product_create", fmt.Sprintf(`{"name":"MCP product","sale_account_id":%d,"unit":"h","unit_price_cents":100}`, saleAccount)); !strings.Contains(body, `"isError":false`) {
		t.Fatalf("MCP product create: %s", body)
	}
	var productID int64
	if scanErr := database.QueryRow(`SELECT id FROM products WHERE name='MCP product'`).Scan(&productID); scanErr != nil {
		t.Fatal(scanErr)
	}
	if body = productCall("product_list", `{}`); !strings.Contains(body, `"MCP product"`) {
		t.Fatalf("MCP product listing: %s", body)
	}
	if body = productCall("sales_invoice_create_draft", fmt.Sprintf(`{"customer_name":"Product buyer","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"product_id":%d}]}`, productID)); !strings.Contains(body, `"isError":false`) {
		t.Fatalf("MCP apply product: %s", body)
	}
	var lineAccount int64
	var description, unit string
	if scanErr := database.QueryRow(`SELECT l.account_id,l.description,l.unit FROM sales_invoice_lines l JOIN sales_invoices i ON i.id=l.invoice_id WHERE i.customer_name='Product buyer'`).
		Scan(&lineAccount, &description, &unit); scanErr != nil || lineAccount != saleAccount || description != "MCP product" || unit != "h" {
		t.Fatalf("copied MCP line: %d %q %q, %v", lineAccount, description, unit, scanErr)
	}
	if body = productCall("product_update", fmt.Sprintf(`{"product_id":%d,"name":"MCP product","sale_account_id":%d,"unit_price_cents":100,"active":false}`, productID, saleAccount)); !strings.Contains(body, `"isError":false`) {
		t.Fatalf("MCP archive product: %s", body)
	}
	if body = productCall("product_list", `{}`); strings.Contains(body, `"MCP product"`) || !strings.Contains(body, `"isError":false`) {
		t.Fatalf("MCP listed archived product by default: %s", body)
	}
	if body = call(writeToken, session, "eu_sales_list_get", `{"period":"2026-01","worksheet":true}`); !strings.Contains(body, `"isError":false`) ||
		!strings.Contains(body, `"vat_return_period":"2026-Q1"`) || !strings.Contains(body, `"eu-sales-list-manual-entry-worksheet-2026-01.csv"`) {
		t.Fatalf("MCP EU list did not use the monthly engine/worksheet: %s", body)
	}
	if body = call(writeToken, session, "contact_create", `{"type":"customer","name":"MCP customer"}`); !strings.Contains(body, `"isError":false`) {
		t.Fatal(body)
	}
	var source string
	var tokenID int64
	if err = database.QueryRow(`SELECT actor_source,token_id FROM audit_log WHERE action='contact_created'`).Scan(&source, &tokenID); err != nil || source != "mcp" {
		t.Fatalf("audit %q %d %v", source, tokenID, err)
	}
	if body = call(writeToken, session, "vat_return_confirm", `{"period":"2026-Q1"}`); !strings.Contains(body, "invalid_arguments") {
		t.Fatalf("missing VAT review: %s", body)
	}
	var review struct {
		Result struct {
			Data struct {
				Summary struct {
					Digest string `json:"input_digest"`
				} `json:"summary"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	body = call(writeToken, session, "vat_return_get", `{"period":"2026-Q1"}`)
	if err = json.Unmarshal([]byte(body), &review); err != nil || review.Result.Data.Summary.Digest == "" {
		t.Fatalf("VAT review: %s", body)
	}
	vatArgs := fmt.Sprintf(`{"period":"2026-Q1","input_digest":%q}`, review.Result.Data.Summary.Digest)
	if body = call(writeToken, session, "vat_return_confirm", vatArgs); !strings.Contains(body, "confirmation_required") || !strings.Contains(body, "2026-03") {
		t.Fatal(body)
	}
	vatChallenge := body
	if body = call(writeToken, session, "yearend_asset_delete", `{"asset_id":999999,"confirm":true}`); !strings.Contains(body, "confirmation_required") {
		t.Fatalf("boolean bypassed confirmation: %s", body)
	}
	if body = call(writeToken, session, "journal_entry_create", `{}`); !strings.Contains(body, "invalid_arguments") {
		t.Fatal(body)
	}
	body = call(writeToken, session, "journal_entry_create", `{"support_reference":"Archive #1","date":"2026-01-01","description":"MCP test","lines":[{"account_code":"1910","debit_cents":100,"credit_cents":0},{"account_code":"2010","debit_cents":0,"credit_cents":100}]}`)
	var created struct {
		Result struct {
			IsError    bool `json:"isError"`
			Structured struct {
				ID int64 `json:"id"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err = json.Unmarshal([]byte(body), &created); err != nil || created.Result.IsError || created.Result.Structured.ID == 0 {
		t.Fatalf("journal creation: %s %v", body, err)
	}
	reverseArgs := fmt.Sprintf(`{"entry_id":%d,"reverse_date":"2026-01-02"}`, created.Result.Structured.ID)
	if body = call(writeToken, session, "journal_entry_reverse", reverseArgs); !strings.Contains(body, "confirmation_required") {
		t.Fatalf("reverse confirmation: %s", body)
	}
	var challenge struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	var token struct {
		ConfirmationToken string `json:"confirmation_token"`
	}
	if err = json.Unmarshal([]byte(body), &challenge); err != nil || len(challenge.Result.Content) != 1 {
		t.Fatalf("challenge: %s", body)
	}
	if err = json.Unmarshal([]byte(challenge.Result.Content[0].Text), &token); err != nil || token.ConfirmationToken == "" {
		t.Fatalf("challenge token: %s", body)
	}
	wrongArgs := fmt.Sprintf(`{"entry_id":%d,"reverse_date":"2026-01-03","confirmation_token":%q}`, created.Result.Structured.ID, token.ConfirmationToken)
	if body = call(writeToken, session, "journal_entry_reverse", wrongArgs); !strings.Contains(body, "invalid_confirmation") {
		t.Fatalf("mismatched confirmation: %s", body)
	}
	reverseArgs = fmt.Sprintf(`{"entry_id":%d,"reverse_date":"2026-01-02","confirmation_token":%q}`, created.Result.Structured.ID, token.ConfirmationToken)
	if body = call(writeToken, session, "journal_entry_reverse", reverseArgs); !strings.Contains(body, `"isError":false`) {
		t.Fatalf("confirmed reverse: %s", body)
	}
	if body = call(writeToken, session, "journal_entry_reverse", reverseArgs); !strings.Contains(body, "invalid_confirmation") {
		t.Fatalf("replayed confirmation: %s", body)
	}
	if err = json.Unmarshal([]byte(vatChallenge), &challenge); err != nil || len(challenge.Result.Content) != 1 {
		t.Fatalf("VAT challenge: %s", vatChallenge)
	}
	if err = json.Unmarshal([]byte(challenge.Result.Content[0].Text), &token); err != nil || token.ConfirmationToken == "" {
		t.Fatalf("VAT confirmation token: %s", vatChallenge)
	}
	vatArgs = fmt.Sprintf(`{"period":"2026-Q1","input_digest":%q,"confirmation_token":%q}`, review.Result.Data.Summary.Digest, token.ConfirmationToken)
	if body = call(writeToken, session, "vat_return_confirm", vatArgs); !strings.Contains(body, `"status":"confirmed"`) || !strings.Contains(body, `"snapshot_id":`) {
		t.Fatalf("VAT confirmation: %s", body)
	}
	if !strings.Contains(body, "nothing was sent to Vero") {
		t.Fatalf("VAT confirmation must say it is local: %s", body)
	}
	// A separate token has its own rate bucket for the filing round trip.
	_, filingHeaders, _ := request("POST", filingToken, "", init)
	filingSession := filingHeaders.Get("Mcp-Session-Id")
	submitArgs := `{"period":"2026-Q1","revision":1,"action":"submit","channel":"omavero","date":"` + time.Now().UTC().Format(time.DateOnly) + `","vero_reference":"MCP-REF"}`
	if body = call(filingToken, filingSession, "vat_return_submit", submitArgs); !strings.Contains(body, "confirmation_required") || !strings.Contains(body, "nothing is sent to Vero") {
		t.Fatalf("VAT submission confirmation: %s", body)
	}
	if err = json.Unmarshal([]byte(body), &challenge); err != nil || len(challenge.Result.Content) != 1 {
		t.Fatalf("VAT submission challenge: %s", body)
	}
	if err = json.Unmarshal([]byte(challenge.Result.Content[0].Text), &token); err != nil || token.ConfirmationToken == "" {
		t.Fatalf("VAT submission token: %s", body)
	}
	submitArgs = strings.TrimSuffix(submitArgs, "}") + fmt.Sprintf(`,"confirmation_token":%q}`, token.ConfirmationToken)
	if body = call(filingToken, filingSession, "vat_return_submit", submitArgs); !strings.Contains(body, `"isError":false`) || !strings.Contains(body, `"stage":"submitted"`) {
		t.Fatalf("confirmed VAT submission: %s", body)
	}
	for tool, args := range map[string]string{
		"vat_return_correct": `{"period":"2026-Q1","action":"reopen","reason":"Review correction"}`,
		"vat_settlement":     `{"period":"2026-Q1","revision":1,"action":"record","amount_cents":100,"date":"2026-04-12"}`,
	} {
		if body = call(filingToken, filingSession, tool, args); !strings.Contains(body, "confirmation_required") || !strings.Contains(body, "confirmation_token") {
			t.Fatalf("%s missing confirmation token: %s", tool, body)
		}
	}
	if status, _, body = request("POST", writeToken, session, `{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"finn://docs/maintenance-compliance.md"}}`); status != 200 || !strings.Contains(body, "Finnish compliance") {
		t.Fatalf("resource %d %s", status, body)
	}
	status, h, _ := request("POST", readToken, "", init)
	if status != 200 {
		t.Fatal(status)
	}
	readSession := h.Get("Mcp-Session-Id")
	if _, _, body = request("POST", readToken, readSession, `{"jsonrpc":"2.0","id":5,"method":"tools/list"}`); strings.Contains(body, `"contact_create"`) {
		t.Fatal("read token can see writes")
	}
	if body = call(readToken, readSession, "contact_create", `{}`); !strings.Contains(body, "insufficient_scope") {
		t.Fatal(body)
	}
	if status, _, _ := request("POST", readToken, session, `{"jsonrpc":"2.0","id":6,"method":"ping"}`); status != 404 {
		t.Fatalf("cross-token session %d", status)
	}
	if status, _, _ := request("DELETE", writeToken, session, ""); status != 204 {
		t.Fatalf("delete %d", status)
	}
	if status, _, _ := request("POST", writeToken, session, `{"jsonrpc":"2.0","id":7,"method":"ping"}`); status != 404 {
		t.Fatalf("deleted session %d", status)
	}
	if err = auth.RevokeAPIToken(context.Background(), database, auth.User{ID: userID, Role: "admin"}, tokenID); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := request("POST", writeToken, "", init); status != 401 {
		t.Fatalf("revoked %d", status)
	}
	if _, _, body = request("POST", readToken, readSession, "{"); !json.Valid([]byte(body)) || !strings.Contains(body, "-32700") {
		t.Fatalf("parse error: %s", body)
	}
	if _, err = database.Exec(`DROP TABLE contacts`); err != nil {
		t.Fatal(err)
	}
	if body = call(readToken, readSession, "contacts_list", `{}`); !strings.Contains(body, "-32603") {
		t.Fatalf("database error: %s", body)
	}
}

func TestMCPLimitsAndMethods(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "limits@example.com", "Limits", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := auth.CreateAPIToken(context.Background(), database, userID, "limits", "read", 0)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	send := func(method, token, body, contentType string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", contentType)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp
	}
	resp := send("GET", "", "", "")
	if resp.StatusCode != 405 || resp.Header.Get("Allow") != "POST, DELETE" {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	resp = send("POST", raw, `{}`, "text/plain")
	if resp.StatusCode != 415 {
		t.Fatalf("content type: %d", resp.StatusCode)
	}
	large := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"padding":"` + strings.Repeat("x", 1<<20) + `"}}`
	if resp = send("POST", raw, large, "application/json"); resp.StatusCode != 413 {
		t.Fatalf("1MiB cap: %d", resp.StatusCode)
	}
	if resp = send("POST", raw, strings.Repeat(" ", 16<<20+1), "application/json"); resp.StatusCode != 413 {
		t.Fatalf("16MiB cap: %d", resp.StatusCode)
	}
	limited := false
	for i := 0; i < 25; i++ {
		resp = send("POST", raw, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, "application/json")
		if resp.StatusCode == 429 {
			limited = resp.Header.Get("Retry-After") != ""
			break
		}
	}
	if !limited {
		t.Fatal("token rate limit not enforced")
	}
	for i := 0; i < 10; i++ {
		resp = send("POST", "invalid", "{}", "application/json")
		if resp.StatusCode != 401 {
			t.Fatalf("failed auth %d: %d", i, resp.StatusCode)
		}
	}
	resp = send("POST", "invalid", "{}", "application/json")
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("failed auth limit: %d", resp.StatusCode)
	}
}
