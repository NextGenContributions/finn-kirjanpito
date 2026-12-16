package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func pageTranscript(t *testing.T, body string) []agent.TranscriptTurn {
	t.Helper()
	const prefix = `data-chat-turns="`
	_, tail, ok := strings.Cut(body, prefix)
	if !ok {
		t.Fatal("missing transcript data")
	}
	encoded, _, ok := strings.Cut(tail, `"`)
	if !ok {
		t.Fatal("unterminated transcript data")
	}
	var turns []agent.TranscriptTurn
	if err := json.Unmarshal([]byte(html.UnescapeString(encoded)), &turns); err != nil {
		t.Fatal(err)
	}
	return turns
}

func TestAssistantPageLanguagesAndTranscriptEscaping(t *testing.T) {
	srv, database := newTestServer(t)
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(context.Background(), database, "assistant-page@example.test", "Test User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}

	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "Test conversation")
	if err != nil {
		t.Fatal(err)
	}
	if _, addMessageErr := srv.agentStore.AddMessage(context.Background(), userID, agent.Message{
		Conversation: conversation.ID, Role: "assistant", Content: `Hello **world** <img src=x onerror=alert(1)>`,
	}); addMessageErr != nil {
		t.Fatal(addMessageErr)
	}
	for _, lang := range []struct {
		cookie, title, action string
	}{
		{"en", "Bookkeeping Assistant", "New conversation"},
		{"fi", "Kirjanpitoavustaja", "Uusi keskustelu"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/assistant/"+conversation.ID, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		req.AddCookie(&http.Cookie{Name: "lang", Value: lang.cookie})
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		body := res.Body.String()
		if res.Code != http.StatusOK || !strings.Contains(body, lang.title) || !strings.Contains(body, lang.action) {
			t.Fatalf("language %s page: status=%d body=%s", lang.cookie, res.Code, body)
		}
		turns := pageTranscript(t, body)
		if len(turns) != 1 || !strings.Contains(turns[0].ContentHTML, "<strong>world</strong>") ||
			!strings.Contains(turns[0].ContentHTML, "&lt;img src=x onerror=alert(1)&gt;") {
			t.Fatalf("transcript wasn't formatted safely: %s", body)
		}
		if strings.Contains(body, `<img src=x`) {
			t.Fatalf("raw HTML rendered: %s", body)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/assistant", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Test conversation") {
		t.Fatalf("assistant index: %d %s", res.Code, res.Body.String())
	}
	if session.CSRFToken == "" {
		t.Fatal("expected session CSRF token")
	}
	otherID, err := auth.CreateUser(context.Background(), database, "assistant-other@example.test", "Other User", "a sufficiently long password", "member")
	if err != nil {
		t.Fatal(err)
	}
	otherToken, _, err := auth.CreateSession(context.Background(), database, otherID)
	if err != nil {
		t.Fatal(err)
	}
	otherReq := httptest.NewRequest(http.MethodGet, "/assistant/"+conversation.ID, nil)
	otherReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: otherToken})
	otherRes := httptest.NewRecorder()
	srv.Handler().ServeHTTP(otherRes, otherReq)
	if otherRes.Code != http.StatusNotFound {
		t.Fatalf("cross-user conversation: %d %s", otherRes.Code, otherRes.Body.String())
	}
}

func TestAssistantPageSSRRendersGroupedToolsConfirmationsAndErrors(t *testing.T) {
	srv, database := newTestServer(t)
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(context.Background(), database, "assistant-ssr@example.test", "Test User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "Grouped turn")
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"period":"2026-Q1"}`)
	_, err = srv.agentStore.AddMessage(context.Background(), userID, agent.Message{
		Conversation: conversation.ID, Role: "assistant", TurnStatus: "error", ErrorCode: "provider_error",
		ErrorMessage: "The provider stopped unexpectedly.", TurnParts: []agent.TurnPart{
			{Type: "tool_call", Iteration: 0, CallID: "failed-call", Name: "docs_search", Args: json.RawMessage(`{"query":"VAT"}`),
				ArgsSummary: `"VAT"`, Status: "failed", IsError: true, Summary: "Provider unavailable"},
			{Type: "text", Iteration: 1, Text: "| Period | Status |\n|---|---|\n| Q1 | Ready |"},
		}, ToolCalls: []agent.ToolCallRecord{
			{ID: "failed-call", Name: "docs_search", Args: json.RawMessage(`{"query":"VAT"}`), Status: "failed"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = srv.agentStore.AddMessage(context.Background(), userID, agent.Message{
		Conversation: conversation.ID, Role: "user", Content: "File the VAT return",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = srv.agentStore.AddMessage(context.Background(), userID, agent.Message{
		Conversation: conversation.ID, Role: "assistant", TurnStatus: "awaiting_confirmation",
		TurnParts: []agent.TurnPart{{Type: "tool_call", Iteration: 0, CallID: "confirm-call",
			Name: "vat_period_mark_filed", Args: args, ArgsSummary: "2026-Q1",
			Status: "awaiting_confirmation", Summary: "File VAT return"}},
		ToolCalls: []agent.ToolCallRecord{{ID: "confirm-call", Name: "vat_period_mark_filed", Args: args,
			Status: "awaiting_confirmation"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = srv.agentStore.AddMessage(context.Background(), userID, agent.Message{
		Conversation: conversation.ID, Role: "tool", ToolCallID: "confirm-call", ToolName: "vat_period_mark_filed",
		ToolArgs: args, ToolStatus: "awaiting_confirmation",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = srv.agentStore.CreateConfirmation(context.Background(), agent.PendingConfirmation{
		UserID: userID, ConversationID: conversation.ID, ToolCallID: "confirm-call",
		ToolName: "vat_period_mark_filed", Args: args, Summary: "File VAT return",
	}, time.Minute); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/assistant/"+conversation.ID, nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("assistant page: %d %s", rec.Code, body)
	}
	turns := pageTranscript(t, body)
	if len(turns) != 3 || len(turns[0].Tools) != 1 || turns[0].Tools[0].Summary != "Provider unavailable" ||
		turns[0].ErrorMessage != "The provider stopped unexpectedly." ||
		!strings.Contains(turns[0].ContentHTML, `class="md-table-wrap"`) ||
		len(turns[2].Confirmations) != 1 || turns[2].Confirmations[0].Token == "" {
		t.Fatalf("SSR transcript data: %+v", turns)
	}
}

func TestAssistantPageHydratesLastFailedTurnWithOriginalIdentities(t *testing.T) {
	srv, database := newTestServer(t)
	ctx := context.Background()
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(ctx, database, "failed-page@example.test", "Test User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.CreateSession(ctx, database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(ctx, userID, "Failed")
	if err != nil {
		t.Fatal(err)
	}
	user, err := srv.agentStore.AddMessage(ctx, userID, agent.Message{
		Conversation: conversation.ID, Role: "user", Content: `Try "again" <script>alert(1)</script>`,
	})
	if err != nil {
		t.Fatal(err)
	}
	failed, err := srv.agentStore.AddMessage(ctx, userID, agent.Message{
		Conversation: conversation.ID, Role: "assistant", TurnStatus: "error", ErrorCode: "provider_error",
		ErrorMessage: "Failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/assistant/"+conversation.ID, nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	turns := pageTranscript(t, rec.Body.String())
	if rec.Code != http.StatusOK || len(turns) != 2 || turns[0].MessageID != user.ID ||
		turns[0].Content != user.Content || turns[1].MessageID != failed.ID ||
		turns[1].Status != "error" || turns[1].ErrorCode != "provider_error" ||
		strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
		t.Fatalf("failed transcript: status=%d turns=%+v", rec.Code, turns)
	}
}

func TestAssistantIndexShowsDisabledEmptyState(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "assistant-disabled@example.test", "Test User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/assistant", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Assistant is turned off") ||
		strings.Contains(res.Body.String(), `data-assistant-page`) {
		t.Fatalf("disabled assistant state: %d %s", res.Code, res.Body.String())
	}
}

func TestAssistantStreamOrderAndSSEHeaders(t *testing.T) {
	fakeLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected LLM request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"there.\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer fakeLLM.Close()
	srv, database := newTestServer(t)
	_, err := database.Exec(`INSERT OR IGNORE INTO company
		(id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Test Oy', '1234567-8', 0, 'monthly', 1, '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, settingsErr := database.Exec(`UPDATE agent_settings SET enabled = 1, provider_preset = 'custom',
		base_url = ?, api_style = 'chat_completions', model = 'fake'`, fakeLLM.URL); settingsErr != nil {
		t.Fatal(settingsErr)
	}
	srv.assistant.Settings.HTTP = fakeLLM.Client()
	userID, err := auth.CreateUser(context.Background(), database, "assistant-stream@example.test", "Test User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/assistant/"+conversation.ID+"/message",
		strings.NewReader(`{"message":"Hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	body := res.Body.String()
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" ||
		res.Header().Get("X-Accel-Buffering") != "no" || !strings.Contains(res.Header().Get("Cache-Control"), "no-cache") {
		t.Fatalf("SSE response headers/status: %d %v %s", res.Code, res.Header(), body)
	}
	var events []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "event: ") {
			events = append(events, strings.TrimPrefix(line, "event: "))
		}
	}
	want := []string{"turn_start", "text_delta", "text_delta", "message_done", "title_updated", "done"}
	if len(events) != len(want) {
		t.Fatalf("event order %v; body=%s", events, body)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event order %v, want %v", events, want)
		}
	}
}

func TestAssistantCSRFAndLibraryUploadDelete(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "assistant-files@example.test", "Test User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, csrf, contentType string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		req.Header.Set("Content-Type", contentType)
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	if res := request(http.MethodPost, "/assistant", "", "application/x-www-form-urlencoded", nil); res.Code != http.StatusForbidden {
		t.Fatalf("POST assistant without CSRF: %d", res.Code)
	}
	res := request(http.MethodPost, "/assistant", session.CSRFToken, "application/x-www-form-urlencoded", nil)
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/assistant" {
		t.Fatalf("draft redirect: %d %s", res.Code, res.Body.String())
	}
	res = request(http.MethodPost, "/assistant/api/conversations", session.CSRFToken, "application/json", []byte(`{"title":"Test conversation"}`))
	if res.Code != http.StatusCreated {
		t.Fatalf("explicit API conversation create: %d %s", res.Code, res.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if unmarshalErr := json.Unmarshal(res.Body.Bytes(), &created); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	conversationID := created.ID
	if _, addMessageErr := srv.agentStore.AddMessage(context.Background(), userID, agent.Message{
		Conversation: conversationID, Role: "user", Content: "Test conversation",
	}); addMessageErr != nil {
		t.Fatal(addMessageErr)
	}
	conversation, err := srv.agentStore.ListConversations(context.Background(), userID)
	if err != nil || len(conversation) != 1 {
		t.Fatalf("list conversation: %v %v", conversation, err)
	}

	var body strings.Builder
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "memo.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("private library note"))
	_ = writer.Close()
	res = request(http.MethodPost, "/assistant/"+conversation[0].ID+"/attachments", session.CSRFToken, writer.FormDataContentType(), []byte(body.String()))
	if res.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", res.Code, res.Body.String())
	}
	var attachment struct {
		ID string `json:"id"`
	}
	if unmarshalErr := json.Unmarshal(res.Body.Bytes(), &attachment); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	res = request(http.MethodGet, "/assistant/library", "", "", nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "memo.txt") {
		t.Fatalf("library list: %d %s", res.Code, res.Body.String())
	}
	res = request(http.MethodDelete, "/assistant/library/"+attachment.ID, "", "", nil)
	if res.Code != http.StatusForbidden {
		t.Fatalf("library delete without CSRF: %d", res.Code)
	}
	res = request(http.MethodDelete, "/assistant/library/"+attachment.ID, session.CSRFToken, "", nil)
	if res.Code != http.StatusNoContent {
		t.Fatalf("library delete: %d %s", res.Code, res.Body.String())
	}
}
