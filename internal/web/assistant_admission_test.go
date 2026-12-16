package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestConcurrentMessageStartsAreRejected(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fakeLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Done\"},\"finish_reason\":\"stop\"}]}\n\n")
	}))
	defer fakeLLM.Close()
	srv, database := newTestServer(t)
	if _, err := database.Exec(`INSERT INTO company (id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Test', '1234567-8', 0, 'monthly', 1, '2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1, provider_preset = 'custom',
		base_url = ?, api_style = 'chat_completions', model = 'fake'`, fakeLLM.URL); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Settings.HTTP = fakeLLM.Client()
	userID, err := auth.CreateUser(context.Background(), database, "parallel@example.test", "Test", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "Parallel")
	if err != nil {
		t.Fatal(err)
	}
	request := func(message string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/assistant/api/messages",
			strings.NewReader(fmt.Sprintf(`{"conversation_id":%q,"message":%q}`, conversation.ID, message)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", session.CSRFToken)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- request("first") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("first request did not reach provider")
	}
	second := request("second")
	close(release)
	if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "already running") {
		t.Fatalf("concurrent request: %d %s", second.Code, second.Body.String())
	}
	if res := <-first; res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "event: message_done") {
		t.Fatalf("first request: %d %s", res.Code, res.Body.String())
	}
	messages, err := srv.agentStore.ListMessages(context.Background(), userID, conversation.ID)
	if err != nil || len(messages) != 2 || messages[0].Content != "first" {
		t.Fatalf("messages: %+v, %v", messages, err)
	}
}
