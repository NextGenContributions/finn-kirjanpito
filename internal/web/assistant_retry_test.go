package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestRetryReplacesFailedTurnAfterReload(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "provider error", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Done\"},\"finish_reason\":\"stop\"}]}\n\n")
	}))
	defer provider.Close()
	srv, database := newTestServer(t)
	if _, err := database.Exec(`INSERT INTO company (id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Test', '1234567-8', 0, 'monthly', 1, '2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1, provider_preset = 'custom',
		base_url = ?, api_style = 'chat_completions', model = 'fake'`, provider.URL); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Settings.HTTP = provider.Client()
	userID, err := auth.CreateUser(context.Background(), database, "retry@example.test", "Test", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "Retry")
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", session.CSRFToken)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	body := fmt.Sprintf(`{"conversation_id":%q,"message":"Retry this"}`, conversation.ID)
	first := request(http.MethodPost, "/assistant/api/messages", body)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "event: turn_error") {
		t.Fatalf("first request: %d %s", first.Code, first.Body.String())
	}
	messages, err := srv.agentStore.ListMessages(context.Background(), userID, conversation.ID)
	if err != nil || len(messages) != 2 || messages[1].TurnStatus != "error" {
		t.Fatalf("failed messages: %+v %v", messages, err)
	}
	userMessageID, failedID := messages[0].ID, messages[1].ID
	page := request(http.MethodGet, "/assistant/"+conversation.ID, "")
	turns := pageTranscript(t, page.Body.String())
	var failedTurn *agent.TranscriptTurn
	for _, frame := range strings.Split(first.Body.String(), "\n\n") {
		if !strings.HasPrefix(frame, "event: turn_error\n") {
			continue
		}
		var event agent.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(frame, "event: turn_error\ndata: ")), &event); err != nil {
			t.Fatal(err)
		}
		failedTurn = event.Turn
	}
	if page.Code != http.StatusOK || len(turns) != 2 || turns[0].MessageID != userMessageID ||
		failedTurn == nil || !reflect.DeepEqual(turns[1], *failedTurn) {
		t.Fatalf("failed live and reloaded turns differ: live=%+v page=%+v", failedTurn, turns)
	}
	fail.Store(false)
	body = fmt.Sprintf(`{"conversation_id":%q,"message":"Retry this","retry_user_message_id":%d,"retry_assistant_message_id":%d}`, conversation.ID, userMessageID, failedID)
	retry := request(http.MethodPost, "/assistant/api/messages", body)
	if retry.Code != http.StatusOK || !strings.Contains(retry.Body.String(), "event: message_done") {
		t.Fatalf("retry: %d %s", retry.Code, retry.Body.String())
	}
	reload := request(http.MethodGet, "/assistant/api/conversations/"+conversation.ID, "")
	var data struct {
		Messages []agent.Message `json:"messages"`
	}
	if err := json.Unmarshal(reload.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if reload.Code != http.StatusOK || len(data.Messages) != 2 || data.Messages[0].ID != userMessageID ||
		data.Messages[1].TurnStatus != "completed" || data.Messages[1].Content != "Done" {
		t.Fatalf("reload: %d %+v", reload.Code, data.Messages)
	}
}
