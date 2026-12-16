package mcp

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	dbpkg "github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

func TestConfirmationTokensBoundExpiringAndSingleUse(t *testing.T) {
	h := &Handler{confirmations: make(map[[32]byte]confirmation)}
	args := []byte(`{"period":"2026-Q1"}`)
	token, err := h.issueConfirmation(1, "session", "vat_period_mark_filed", args)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		tokenID       int64
		session, name string
		args          []byte
	}{
		{2, "session", "vat_period_mark_filed", args},
		{1, "other", "vat_period_mark_filed", args},
		{1, "session", "yearend_lock_year", args},
		{1, "session", "vat_period_mark_filed", []byte(`{"period":"2026-Q2"}`)},
	} {
		if h.consumeConfirmation(token, test.tokenID, test.session, test.name, test.args) {
			t.Fatal("mismatched token accepted")
		}
	}
	if !h.consumeConfirmation(token, 1, "session", "vat_period_mark_filed", args) ||
		h.consumeConfirmation(token, 1, "session", "vat_period_mark_filed", args) ||
		h.consumeConfirmation("missing", 1, "session", "vat_period_mark_filed", args) {
		t.Fatal("token was not single use")
	}
	token, err = h.issueConfirmation(1, "session", "vat_period_mark_filed", args)
	if err != nil {
		t.Fatal(err)
	}
	key := sha256.Sum256([]byte(token))
	pending := h.confirmations[key]
	pending.expires = time.Now().Add(-time.Second)
	h.confirmations[key] = pending
	if h.consumeConfirmation(token, 1, "session", "vat_period_mark_filed", args) {
		t.Fatal("expired token accepted")
	}
}

func testHandler(t *testing.T) *Handler {
	t.Helper()
	registry := tools.NewRegistry()
	if err := registry.Register(tools.Tool{
		Name:        "test_no_args",
		Description: "Test zero-argument call",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Exposure:    tools.ExposureBoth,
		Handler: func(_ context.Context, _ tools.CallContext, args json.RawMessage) tools.ToolResult {
			return tools.ToolResult{Data: map[string]any{"arguments": json.RawMessage(args)}}
		},
	}); err != nil {
		t.Fatal(err)
	}
	return &Handler{
		registry:      registry,
		sessions:      map[string]session{"test-session": {tokenID: 1, last: time.Now()}},
		buckets:       make(map[int64]bucket),
		confirmations: make(map[[32]byte]confirmation),
	}
}

func rpcRequest(method, params, id string) []byte {
	return []byte(`{"jsonrpc":"2.0","id":` + id + `,"method":"` + method + `","params":` + params + `}`)
}

func TestNullArgumentsNormalizeToEmptyObject(t *testing.T) {
	h := testHandler(t)
	req := request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "tools/call"}
	recorder := httptest.NewRecorder()
	h.call(context.Background(), recorder, req, tools.CallContext{Scope: "write"}, "test-session", "test_no_args", json.RawMessage("null"))
	var got struct {
		Result struct {
			StructuredContent map[string]json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if string(got.Result.StructuredContent["arguments"]) != `{}` {
		t.Fatalf("arguments = %s, want {} (response %s)", got.Result.StructuredContent["arguments"], recorder.Body.String())
	}
}

func TestToolsListRejectsUnknownCursor(t *testing.T) {
	h := testHandler(t)
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Mcp-Session-Id", "test-session")
	r.Header.Set("MCP-Protocol-Version", "2024-11-05")
	recorder := httptest.NewRecorder()
	h.serveRPCRequest(recorder, r, auth.APIToken{ID: 1, Scope: "read"}, rpcRequest("tools/list", `{"cursor":"unknown"}`, "1"))
	var got struct {
		Error rpcError `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Error.Code != -32602 {
		t.Fatalf("error code = %d, want -32602 (%s)", got.Error.Code, recorder.Body.String())
	}
}

func TestJSONRPCBatchReturnsResponsesAndOmitsNotifications(t *testing.T) {
	h := testHandler(t)
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Mcp-Session-Id", "test-session")
	r.Header.Set("MCP-Protocol-Version", "2024-11-05")
	body := []byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"}]`)
	recorder := httptest.NewRecorder()
	h.serveRPC(recorder, r, auth.APIToken{ID: 1}, body)
	var got []response
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || len(got) != 1 || string(got[0].ID) != "1" || got[0].Error != nil {
		t.Fatalf("batch response = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestSessionDoesNotPersistNegotiatedVersion(t *testing.T) {
	h := testHandler(t)
	initialize := httptest.NewRecorder()
	h.serveRPCRequest(initialize, httptest.NewRequest(http.MethodPost, "/mcp", nil), auth.APIToken{ID: 1},
		rpcRequest("initialize", `{"protocolVersion":"2024-11-05"}`, "1"))
	sessionID := initialize.Header().Get("Mcp-Session-Id")
	if initialize.Code != http.StatusOK || sessionID == "" || !strings.Contains(initialize.Body.String(), `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("initialize did not negotiate 2024-11-05: %d %s", initialize.Code, initialize.Body.String())
	}
	matching := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	matching.Header.Set("Mcp-Session-Id", sessionID)
	matching.Header.Set("MCP-Protocol-Version", "2024-11-05")
	matchingResponse := httptest.NewRecorder()
	h.serveRPCRequest(matchingResponse, matching, auth.APIToken{ID: 1}, rpcRequest("ping", `{}`, "2"))
	if matchingResponse.Code != http.StatusOK {
		t.Fatalf("matching negotiated version status = %d: %s", matchingResponse.Code, matchingResponse.Body.String())
	}
	mismatched := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	mismatched.Header.Set("Mcp-Session-Id", sessionID)
	mismatched.Header.Set("MCP-Protocol-Version", latestVersion)
	mismatchedResponse := httptest.NewRecorder()
	h.serveRPCRequest(mismatchedResponse, mismatched, auth.APIToken{ID: 1}, rpcRequest("ping", `{}`, "3"))
	if mismatchedResponse.Code != http.StatusOK {
		t.Fatalf("supported protocol version rejected for existing session: %d %s", mismatchedResponse.Code, mismatchedResponse.Body.String())
	}
}

func TestInvalidAuthBehindProxyDoesNotBlockValidToken(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	if err = dbpkg.Migrate(database); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(context.Background(), database, "mcp-test@example.com", "MCP Test", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	rawToken, err := auth.CreateAPIToken(context.Background(), database, userID, "proxy test", "read", 0)
	if err != nil {
		t.Fatal(err)
	}
	h := New(database, tools.NewRegistry(), nil, nil, "", "test", nil, nil)
	post := func(token, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
		req.RemoteAddr = "127.0.0.1:8080"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, req)
		return recorder
	}
	for i := 0; i < 10; i++ {
		if got := post("invalid-token", `{}`); got.Code != http.StatusUnauthorized {
			t.Fatalf("invalid token %d status = %d", i+1, got.Code)
		}
	}
	got := post(rawToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	if got.Code != http.StatusOK {
		t.Fatalf("valid token was blocked after proxy auth failures: %d %s", got.Code, got.Body.String())
	}
}

func TestSessionVersionOnDeleteAndBatchInitialize(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	database.SetMaxOpenConns(1)
	if err = dbpkg.Migrate(database); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(context.Background(), database, "mcp-delete@example.com", "MCP Test", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	rawToken, err := auth.CreateAPIToken(context.Background(), database, userID, "delete test", "read", 0)
	if err != nil {
		t.Fatal(err)
	}
	h := New(database, tools.NewRegistry(), nil, nil, "", "test", nil, nil)
	send := func(method, body, sessionID, version string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+rawToken)
		req.Header.Set("Content-Type", "application/json")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		if version != "" {
			req.Header.Set("MCP-Protocol-Version", version)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`
	w := send(http.MethodPost, "["+init+"]", "", "")
	sessionID := w.Header().Get("Mcp-Session-Id")
	if w.Code != http.StatusOK || sessionID == "" || !strings.Contains(w.Body.String(), `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("batch initialize: status %d, session %q, body %s", w.Code, sessionID, w.Body.String())
	}
	var responses []response
	if err := json.Unmarshal(w.Body.Bytes(), &responses); err != nil || len(responses) != 1 || string(responses[0].ID) != "1" {
		t.Fatalf("batch initialize response: %s (%v)", w.Body.String(), err)
	}
	w = send(http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, sessionID, latestVersion)
	if w.Code != http.StatusOK {
		t.Fatalf("supported version did not work for existing session: %d %s", w.Code, w.Body.String())
	}
	w = send(http.MethodDelete, "", sessionID, "unsupported")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsupported DELETE version: got %d, want 400", w.Code)
	}
	w = send(http.MethodDelete, "", sessionID, "2024-11-05")
	if w.Code != http.StatusNoContent {
		t.Fatalf("DELETE matching version: %d %s", w.Code, w.Body.String())
	}
	w = send(http.MethodPost, `{"jsonrpc":"2.0","id":3,"method":"ping"}`, sessionID, "2024-11-05")
	if w.Code != http.StatusNotFound {
		t.Fatalf("deleted session status: %d, want 404", w.Code)
	}

	w = send(http.MethodPost, "["+init+","+init+"]", "", "")
	if w.Code != http.StatusBadRequest || w.Header().Get("Mcp-Session-Id") != "" || len(h.sessions) != 0 {
		t.Fatalf("multiple initializations: status %d, header %q, sessions %d", w.Code, w.Header().Get("Mcp-Session-Id"), len(h.sessions))
	}
	w = send(http.MethodPost, "["+init+`,{"jsonrpc":"2.0","id":4,"method":"ping"}]`, "", "")
	if w.Code != http.StatusBadRequest || w.Header().Get("Mcp-Session-Id") != "" || len(h.sessions) != 0 {
		t.Fatalf("failed mixed batch: status %d, header %q, sessions %d", w.Code, w.Header().Get("Mcp-Session-Id"), len(h.sessions))
	}
	w = send(http.MethodPost, "["+init+"]", "", "")
	sessionID = w.Header().Get("Mcp-Session-Id")
	if sessionID == "" {
		t.Fatal("second batch initialize did not return a session")
	}
	w = send(http.MethodPost, `[`+init+`,{"jsonrpc":"2.0","id":4,"method":"ping"},42]`, sessionID, "2024-11-05")
	newSessionID := w.Header().Get("Mcp-Session-Id")
	if w.Code != http.StatusOK || newSessionID == "" || newSessionID == sessionID {
		t.Fatalf("mixed batch initialize: status %d, old session %q, new session %q, body %s", w.Code, sessionID, newSessionID, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &responses); err != nil || len(responses) != 3 || responses[2].Error == nil || responses[2].Error.Code != -32600 {
		t.Fatalf("mixed batch responses: %s (%v)", w.Body.String(), err)
	}
	if send(http.MethodDelete, "", sessionID, "").Code != http.StatusNoContent ||
		send(http.MethodDelete, "", newSessionID, "2024-11-05").Code != http.StatusNoContent {
		t.Fatal("DELETE without a version should remain supported")
	}
}
