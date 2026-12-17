package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestAccountingAdministrationRequiresAdminOnWebAndMCP(t *testing.T) {
	s, db, _, _ := booksTestServer(t)
	user := archiveSession(t, s, "accounting-member@example.test", "member")
	form := url.Values{
		"gate": {"bank"}, "reason": {"Reviewed the documents"}, "replace": {"1"},
		"stage_step": {"submitted"}, "date": {"2026-04-15"}, "reference": {"Filing-1"},
	}
	for _, path := range []string{
		"/opening/post", "/opening/skip", "/year-end/2025/close", "/year-end/2025/lock",
		"/year-end/2025/attest", "/year-end/2025/adoption", "/year-end/2025/filings/6b", "/year-end/2025/filings/prh",
		"/bank/statements/1/delete", "/accounts/1/edit",
	} {
		if w := archivePost(s, user, path, form); w.Code != http.StatusForbidden {
			t.Errorf("%s: HTTP %d, want 403", path, w.Code)
		}
	}
	var id int64
	if err := db.QueryRow(`SELECT id FROM users WHERE email = 'accounting-member@example.test'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateAPIToken(t.Context(), db, id, "accounting member", "write", 0)
	if err != nil {
		t.Fatal(err)
	}
	call := accountingMCPClient(t, s, token)
	for _, tc := range []struct{ name, args string }{
		{"opening_balance_create", `{"action":"replace","use_draft":true,"reason":"Corrected balances"}`},
		{"opening_balance_create", `{"action":"skip","cutover_date":"2025-01-01","attestation":"New company"}`},
		{"yearend_post_closing", `{"year":2025}`},
		{"yearend_lock_year", `{"year":2025,"pack_digest":"` + strings.Repeat("0", 64) + `","preparer":"Member","signatories":"Member","board_approved_on":"2026-03-01"}`},
		{"yearend_attest", `{"year":2025,"gate":"bank","reason":"Reviewed"}`},
		{"yearend_attest", `{"year":2025,"gate":"bank","reason":"Incorrect","action":"withdraw"}`},
		{"yearend_adoption_record", `{"year":2025,"adopted_on":"2026-04-14"}`},
		{"yearend_filing_record", `{"year":2025,"kind":"6b","stage":"submitted","channel":"omavero","date":"2026-04-15","reference":"Filing-1"}`},
		{"yearend_filing_record", `{"year":2025,"kind":"prh","stage":"submitted","channel":"ytj","date":"2026-04-15","reference":"Filing-2"}`},
		{"account_update_settings", `{"account_id":1,"pma_group":"receivables","role":"asset"}`},
	} {
		if data, failure := call(tc.name, tc.args); data != nil || failure["error_code"] != "admin_required" {
			t.Errorf("%s: expected admin_required, got %v", tc.name, failure)
		}
	}
}

func accountingMCPClient(t *testing.T, s *Server, token string) func(string, string) (json.RawMessage, map[string]string) {
	t.Helper()
	session := ""
	request := func(payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		if session != "" {
			r.Header.Set("Mcp-Session-Id", session)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	init := request(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`)
	session = init.Header().Get("Mcp-Session-Id")
	if init.Code != http.StatusOK || session == "" {
		t.Fatalf("initialize MCP: %d %s", init.Code, init.Body)
	}
	return func(name, args string) (json.RawMessage, map[string]string) {
		t.Helper()
		w := request(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`)
		var reply struct {
			Result struct {
				Data    json.RawMessage `json:"structuredContent"`
				IsError bool            `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != http.StatusOK || len(reply.Result.Content) != 1 {
			t.Fatalf("MCP %s: %d %.500s (%v)", name, w.Code, w.Body, err)
		}
		if !reply.Result.IsError {
			return reply.Result.Data, nil
		}
		var failure map[string]string
		if err := json.Unmarshal([]byte(reply.Result.Content[0].Text), &failure); err != nil {
			t.Fatal(err)
		}
		return nil, failure
	}
}
