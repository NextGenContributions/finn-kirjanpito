package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestAssistantConfirmationAPI(t *testing.T) {
	srv, database := newTestServer(t)
	ctx := context.Background()
	user, err := auth.CreateUser(ctx, database, "confirmation@example.test", "Test", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	sessionToken, session, err := auth.CreateSession(ctx, database, user)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(ctx, user, "")
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"period":"2026-Q1"}`)
	_, err = srv.agentStore.AddMessage(ctx, user, agent.Message{Conversation: conversation.ID, Role: "assistant", ToolCalls: []agent.ToolCallRecord{
		{ID: "call", Name: "vat_period_mark_filed", Args: args, Status: "awaiting_confirmation"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = srv.agentStore.AddMessage(ctx, user, agent.Message{Conversation: conversation.ID, Role: "tool", ToolCallID: "call", ToolName: "vat_period_mark_filed", ToolArgs: args, ToolStatus: "awaiting_confirmation"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = srv.agentStore.CreateConfirmation(ctx, agent.PendingConfirmation{UserID: user, ConversationID: conversation.ID,
		ToolCallID: "call", ToolName: "vat_period_mark_filed", Args: args, Summary: "File VAT"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	path := "/assistant/api/conversations/" + conversation.ID
	request := func(method, url, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", session.CSRFToken)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessionToken})
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	res := request("GET", path, "")
	var data struct {
		Pending []agent.PendingConfirmation `json:"pending_confirmations"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil || res.Code != http.StatusOK || len(data.Pending) != 1 || data.Pending[0].Token == "" {
		t.Fatalf("pending: %d %s %v", res.Code, res.Body.String(), err)
	}
	body, _ := json.Marshal(map[string]string{"token": data.Pending[0].Token})
	res = request("POST", path+"/cancel-confirm", string(body))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"cancelled":true`) {
		t.Fatalf("cancel: %d %s", res.Code, res.Body.String())
	}
	for _, action := range []string{"cancel-confirm", "confirm"} {
		res = request("POST", path+"/"+action, string(body))
		if res.Code != http.StatusBadRequest {
			t.Errorf("replay %s: %d %s", action, res.Code, res.Body.String())
		}
	}
	res = request("GET", path, "")
	if !strings.Contains(res.Body.String(), `"pending_confirmations":[]`) || !strings.Contains(res.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("cancelled history: %d %s", res.Code, res.Body.String())
	}
}

func TestAssistantRateLimitPerUserAcrossRoutes(t *testing.T) {
	srv, database := newTestServer(t)
	ctx := context.Background()
	type credential struct{ token, csrf, conversation string }
	var users []credential
	for _, email := range []string{"limit1@example.test", "limit2@example.test"} {
		id, err := auth.CreateUser(ctx, database, email, "Test", "a sufficiently long password", "admin")
		if err != nil {
			t.Fatal(err)
		}
		token, session, err := auth.CreateSession(ctx, database, id)
		if err != nil {
			t.Fatal(err)
		}
		conversation, err := srv.agentStore.CreateConversation(ctx, id, "")
		if err != nil {
			t.Fatal(err)
		}
		users = append(users, credential{token, session.CSRFToken, conversation.ID})
	}
	request := func(user credential, canonical bool) *httptest.ResponseRecorder {
		path := "/assistant/" + user.conversation + "/message"
		if canonical {
			path = "/assistant/api/conversations/" + user.conversation + "/messages"
		}
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"content":"Hello"}`))
		req.Header.Set("X-CSRF-Token", user.csrf)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: user.token})
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	for i := 0; i < 20; i++ {
		if res := request(users[0], i%2 == 0); res.Code != http.StatusOK {
			t.Fatalf("message %d: %d %s", i, res.Code, res.Body.String())
		}
	}
	if res := request(users[0], true); res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), "rate_limit") {
		t.Fatalf("rate limit: %d %s", res.Code, res.Body.String())
	}
	if res := request(users[1], true); res.Code != http.StatusOK {
		t.Fatalf("other user limited: %d %s", res.Code, res.Body.String())
	}
}

func TestAssistantRateLimitWindow(t *testing.T) {
	l := newAssistantRateLimiter()
	now := time.Now()
	for i := 0; i < 20; i++ {
		if !l.allow(1, now) {
			t.Fatal("limited too early")
		}
	}
	if l.allow(1, now.Add(5*time.Minute-time.Nanosecond)) || !l.allow(1, now.Add(5*time.Minute)) {
		t.Fatal("incorrect sliding window boundary")
	}
}
