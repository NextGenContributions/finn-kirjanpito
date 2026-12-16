package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestAssistantAPIIsolationAndUploadLimits(t *testing.T) {
	srv, database := newTestServer(t)
	type credentials struct{ token, csrf string }
	var users []credentials
	for _, name := range []string{"one", "two"} {
		id, err := auth.CreateUser(context.Background(), database, name+"@example.test", name, "a sufficiently long password", "admin")
		if err != nil {
			t.Fatal(err)
		}

		token, session, err := auth.CreateSession(context.Background(), database, id)
		if err != nil {
			t.Fatal(err)
		}
		users = append(users, credentials{token, session.CSRFToken})
	}
	request := func(user credentials, method, path, contentType string, body []byte, csrf bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: user.token})
		req.Header.Set("Content-Type", contentType)
		if csrf {
			req.Header.Set("X-CSRF-Token", user.csrf)
		}
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	if empty := request(users[0], "POST", "/assistant/api/conversations", "application/json", []byte(`{"title":"  "}`), true); empty.Code != http.StatusBadRequest {
		t.Fatalf("empty create: %d %s", empty.Code, empty.Body.String())
	}
	res := request(users[0], "POST", "/assistant/api/conversations", "application/json", []byte(`{"title":"private"}`), true)
	if res.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Code, res.Body.String())
	}
	var conversation struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &conversation); err != nil {
		t.Fatal(err)
	}
	path := "/assistant/api/conversations/" + conversation.ID
	for _, method := range []string{"GET", "DELETE", "PATCH"} {
		res = request(users[1], method, path, "application/json", []byte(`{"title":"stolen"}`), true)
		if res.Code != http.StatusNotFound {
			t.Errorf("cross-user %s: %d", method, res.Code)
		}
	}
	if res = request(users[0], "DELETE", path, "", nil, false); res.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: %d", res.Code)
	}
	upload := func(filename, data string) *httptest.ResponseRecorder {
		t.Helper()
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		f, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if err = mw.Close(); err != nil {
			t.Fatal(err)
		}
		return request(users[0], "POST", "/assistant/api/attachments", mw.FormDataContentType(), b.Bytes(), true)
	}
	if res = upload("notes.txt", strings.Repeat("x", (1<<20)+1)); res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload: %d %s", res.Code, res.Body.String())
	}
	if res = upload("notes.pdf", "not a pdf"); res.Code != http.StatusBadRequest {
		t.Fatalf("invalid type: %d", res.Code)
	}
	res = upload("notes.txt", "private text")
	if res.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", res.Code, res.Body.String())
	}
	var attachment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &attachment); err != nil {
		t.Fatal(err)
	}
	attachmentPath := "/assistant/api/attachments/" + attachment.ID
	if res = request(users[1], "GET", attachmentPath, "", nil, false); res.Code != http.StatusNotFound {
		t.Fatalf("cross-user attachment: %d", res.Code)
	}
	if res = request(users[0], "GET", attachmentPath, "", nil, false); res.Code != http.StatusOK || res.Body.String() != "private text" {
		t.Fatalf("owner download: %d %s", res.Code, res.Body.String())
	}
}

func TestCanonicalMessageSendLazilyCreatesOneConversation(t *testing.T) {
	fakeLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello from the assistant.\"},\"finish_reason\":\"stop\"}]}\n\n")
	}))
	defer fakeLLM.Close()
	srv, database := newTestServer(t)
	if _, err := database.Exec(`INSERT INTO company
		(id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Canonical Oy', '1234567-8', 0, 'monthly', 1, '2026-01-01')`); err != nil {
		t.Fatal(err)
	}

	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1, provider_preset = 'custom',
		base_url = ?, api_style = 'chat_completions', model = 'fake'`, fakeLLM.URL); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Settings.HTTP = fakeLLM.Client()
	userID, err := auth.CreateUser(context.Background(), database, "canonical-chat@example.test", "Test User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/assistant/api/messages",
		strings.NewReader(`{"message":"Review Q1 VAT"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	body := res.Body.String()
	if res.Code != http.StatusOK {
		t.Fatalf("canonical send: %d %s", res.Code, body)
	}
	var events []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "event: ") {
			events = append(events, strings.TrimPrefix(line, "event: "))
		}
	}
	want := []string{"conversation_created", "turn_start", "text_delta", "message_done", "title_updated", "done"}
	if !reflect.DeepEqual(events, want) {
		var errorMessage string
		_ = database.QueryRow(`SELECT error_message FROM agent_messages WHERE role='assistant' ORDER BY id DESC LIMIT 1`).Scan(&errorMessage)
		t.Fatalf("SSE events %v, want %v; error=%s body=%s", events, want, errorMessage, body)
	}
	var conversations int
	if err := database.QueryRow(`SELECT COUNT(*) FROM agent_conversations WHERE user_id = ?`, userID).Scan(&conversations); err != nil || conversations != 1 {
		t.Fatalf("lazy conversation count %d: %v", conversations, err)
	}
	var messages int
	if err := database.QueryRow(`SELECT COUNT(*) FROM agent_messages m JOIN agent_conversations c ON c.id=m.conversation_id WHERE c.user_id=?`, userID).Scan(&messages); err != nil || messages != 2 {
		t.Fatalf("persisted message count %d: %v", messages, err)
	}
}
