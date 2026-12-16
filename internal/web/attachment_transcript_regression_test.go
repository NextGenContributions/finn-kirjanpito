package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestDeletedLibraryAttachmentRemainsInTranscript(t *testing.T) {
	srv, database := newTestServer(t)
	ctx := context.Background()
	userID, err := auth.CreateUser(ctx, database, "transcript@example.test", "Transcript", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.CreateSession(ctx, database, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.Exec(`UPDATE agent_settings SET enabled = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err = database.Exec(`INSERT INTO company
		(id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Test', '1234567-8', 0, 'monthly', 1, '2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(ctx, userID, "History")
	if err != nil {
		t.Fatal(err)
	}
	item, err := srv.agentAttachments.Save(ctx, userID, conversation.ID, nil, strings.NewReader("hello"), "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, err = srv.agentStore.AddUserMessageWithAttachments(ctx, userID, agent.Message{
		Conversation: conversation.ID, Role: "user", Content: "Read this",
	}, []string{item.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err = srv.agentAttachments.DeleteFromLibrary(ctx, userID, item.ID); err != nil {
		t.Fatal(err)
	}
	request := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	path := "/assistant/api/attachments/" + item.ID
	page := request("/assistant/" + conversation.ID)
	turns := pageTranscript(t, page.Body.String())
	if page.Code != http.StatusOK || len(turns) != 1 || len(turns[0].Attachments) != 1 ||
		turns[0].Attachments[0].ID != item.ID || turns[0].Attachments[0].Filename != "notes.txt" {
		t.Fatalf("transcript missing attachment: %d %+v", page.Code, turns)
	}
	download := request(path)
	if download.Code != http.StatusOK || download.Body.String() != "hello" {
		t.Fatalf("download = %d %q", download.Code, download.Body.String())
	}
	script, err := embeddedFS.ReadFile("static/chat-core.js")
	if err != nil || !strings.Contains(string(script), "turn.attachments") ||
		!strings.Contains(string(script), "/assistant/api/attachments/") {
		t.Fatal("transcript projection must render attachment links")
	}
}
