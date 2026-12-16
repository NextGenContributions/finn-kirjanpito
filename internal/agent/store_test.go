package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
)

func openAgentTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, user := range []struct {
		id   int
		role string
	}{
		{1, "admin"},
		{2, "member"},
	} {
		if _, err := database.Exec(`INSERT INTO users (id,email,name,password_hash,role,created_at)
			VALUES (?, ?, ?, 'x', ?, '2026-01-01')`, user.id, fmt.Sprintf("u%d@example.test", user.id), fmt.Sprintf("U%d", user.id), user.role); err != nil {
			t.Fatal(err)
		}
	}
	return database, dir
}

func TestConversationCRUDIsolationAndMessageOrdering(t *testing.T) {
	database, _ := openAgentTestDB(t)
	ctx := context.Background()
	store := NewStore(database)
	own, createErr := store.CreateConversation(ctx, 1, "  Receipts  ")
	if createErr != nil {
		t.Fatal(createErr)
	}
	other, otherErr := store.CreateConversation(ctx, 2, "Other user")
	if otherErr != nil {
		t.Fatal(otherErr)
	}
	if empty, err := store.ListMessages(ctx, 2, other.ID); err != nil || len(empty) != 0 {
		t.Fatalf("empty conversation messages = %+v, %v", empty, err)
	}
	if err := store.RenameConversation(ctx, 2, own.ID, "stolen"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user rename error = %v", err)
	}
	list, listErr := store.ListConversations(ctx, 1)
	if listErr != nil || len(list) != 1 || list[0].ID != own.ID || list[0].Title != "Receipts" {
		t.Fatalf("user 1 conversations = %+v, %v", list, listErr)
	}
	first, firstErr := store.AddMessage(ctx, 1, Message{
		Conversation: own.ID, Role: "user", Content: "First",
		ContentParts: []json.RawMessage{json.RawMessage(`{"type":"text","text":"First"}`)},
	})
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	second, secondErr := store.AddMessage(ctx, 1, Message{
		Conversation: own.ID, Role: "assistant", Content: "Second",
		ToolCalls: []ToolCallRecord{{ID: "call_1", Name: "read", Args: json.RawMessage(`{"id":2}`), Result: json.RawMessage(`{"ok":true}`), Status: "succeeded"}},
	})
	if secondErr != nil {
		t.Fatal(secondErr)
	}
	messages, messagesErr := store.ListMessages(ctx, 1, own.ID)
	if messagesErr != nil || len(messages) != 2 || messages[0].ID != first.ID || messages[1].ID != second.ID {
		t.Fatalf("ordered messages = %+v, %v", messages, messagesErr)
	}
	if got := messages[1].ToolCalls; len(got) != 1 || got[0].Name != "read" || string(got[0].Args) != `{"id":2}` || string(got[0].Result) != `{"ok":true}` {
		t.Fatalf("tool call record = %+v", got)
	}
	list, listErr = store.ListConversations(ctx, 1)
	if listErr != nil || len(list) != 1 || list[0].LastMessagePreview != "Second" || list[0].LastMessageAt == "" {
		t.Fatalf("conversation preview = %+v, %v", list, listErr)
	}
	if _, err := store.ListMessages(ctx, 2, own.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user message list error = %v", err)
	}
	if _, err := store.AddMessage(ctx, 2, Message{Conversation: own.ID, Role: "user"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user message insert error = %v", err)
	}
	if err := store.DeleteConversation(ctx, 1, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user delete error = %v", err)
	}
	if err := store.RenameConversation(ctx, 1, own.ID, "Renamed"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteConversation(ctx, 1, own.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListMessages(ctx, 1, own.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted conversation still visible: %v", err)
	}
}

func TestIssuePendingConfirmationTokensRotatesAndBindsToken(t *testing.T) {
	database, _ := openAgentTestDB(t)
	ctx := context.Background()
	store := NewStore(database)
	conversation, err := store.CreateConversation(ctx, 1, "Confirm")
	if err != nil {
		t.Fatal(err)
	}
	oldToken, err := store.CreateConfirmation(ctx, PendingConfirmation{
		UserID: 1, ConversationID: conversation.ID, ToolCallID: "call_1", ToolName: "vat_period_mark_filed",
		Args: json.RawMessage(`{"period":"2026-Q1"}`), Summary: "File VAT return",
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := store.IssuePendingConfirmationTokens(ctx, 1, conversation.ID)
	if err != nil || len(pending) != 1 {
		t.Fatalf("issued confirmations = %+v, %v", pending, err)
	}
	if pending[0].Token == "" || pending[0].Token == oldToken || pending[0].Summary != "File VAT return" {
		t.Fatalf("unexpected issued confirmation: %+v", pending[0])
	}
	if _, oldTokenErr := store.ConsumeConfirmation(ctx, oldToken, 1, conversation.ID, "vat_period_mark_filed", json.RawMessage(`{"period":"2026-Q1"}`)); !errors.Is(oldTokenErr, ErrInvalidConfirm) {
		t.Fatalf("old token still valid: %v", oldTokenErr)
	}
	consumed, err := store.ConsumeConfirmation(ctx, pending[0].Token, 1, conversation.ID, "vat_period_mark_filed", json.RawMessage(`{"period":"2026-Q1"}`))
	if err != nil || consumed.ToolCallID != "call_1" {
		t.Fatalf("consume issued token: %+v, %v", consumed, err)
	}
}

func TestAttachmentLibraryDeleteSemantics(t *testing.T) {
	database, dir := openAgentTestDB(t)
	ctx := context.Background()
	store := NewStore(database)
	conversation, createErr := store.CreateConversation(ctx, 1, "Upload")
	if createErr != nil {
		t.Fatal(createErr)
	}
	message, messageErr := store.AddMessage(ctx, 1, Message{Conversation: conversation.ID, Role: "user", Content: "See file"})
	if messageErr != nil {
		t.Fatal(messageErr)
	}
	attachments := NewAttachmentStore(dir, database)
	referenced, saveErr := attachments.Save(ctx, 1, conversation.ID, &message.ID,
		strings.NewReader("%PDF-1.4\nfixture"), "receipt.pdf")
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	if err := attachments.DeleteFromLibrary(ctx, 1, referenced.ID); err != nil {
		t.Fatal(err)
	}
	if library, err := attachments.ListLibrary(ctx, 1); err != nil || len(library) != 0 {
		t.Fatalf("deleted attachment remains in library: %+v, %v", library, err)
	}
	fileMeta, file, openErr := attachments.OpenAttachment(ctx, 1, referenced.ID)
	if openErr != nil {
		t.Fatal(openErr)
	}
	if fileMeta.DeletedAt == "" {
		t.Fatal("message-referenced deletion was not soft")
	}
	_ = file.Close()
	if _, err := os.Stat(filepath.Join(dir, "agent_files", filepath.FromSlash(referenced.Path))); err != nil {
		t.Fatalf("referenced file was removed: %v", err)
	}
	unreferenced, saveErr := attachments.Save(ctx, 1, "", nil,
		strings.NewReader("%PDF-1.4\nunreferenced"), "extra.pdf")
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	if err := attachments.DeleteFromLibrary(ctx, 1, unreferenced.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agent_files", filepath.FromSlash(unreferenced.Path))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreferenced file not removed: %v", err)
	}
	if _, _, err := attachments.OpenAttachment(ctx, 2, referenced.ID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("cross-user attachment open error = %v", err)
	}
}

func TestConfirmationSingleUseExpiryAndArgsBinding(t *testing.T) {
	database, _ := openAgentTestDB(t)
	ctx := context.Background()
	store := NewStore(database)
	conversation, createErr := store.CreateConversation(ctx, 1, "Confirm")
	if createErr != nil {
		t.Fatal(createErr)
	}
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	args := json.RawMessage(`{"amount":100}`)
	token, tokenErr := store.CreateConfirmation(ctx, PendingConfirmation{
		UserID: 1, ConversationID: conversation.ID, ToolCallID: "call_1",
		ToolName: "purchase_create", Args: args, Summary: "Create purchase",
	}, time.Minute)
	if tokenErr != nil {
		t.Fatal(tokenErr)
	}
	var persistedToken, argsHash string
	if err := database.QueryRow(`SELECT token, args_sha256 FROM agent_pending_confirmations`).Scan(&persistedToken, &argsHash); err != nil {
		t.Fatal(err)
	}
	if persistedToken == token || argsHash == "" {
		t.Fatal("confirmation bearer token or args binding was not safely persisted")
	}
	if _, err := store.ConsumeConfirmation(ctx, token, 1, conversation.ID, "purchase_create", json.RawMessage(`{"amount":101}`)); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("args mismatch error = %v", err)
	}
	if _, err := store.ConsumeConfirmation(ctx, token, 2, conversation.ID, "purchase_create", args); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("cross-user consume error = %v", err)
	}
	consumed, consumeErr := store.ConsumeConfirmation(ctx, token, 1, conversation.ID, "purchase_create", args)
	if consumeErr != nil || consumed.ToolCallID != "call_1" || string(consumed.Args) != string(args) {
		t.Fatalf("valid confirmation = %+v, %v", consumed, consumeErr)
	}
	if _, err := store.ConsumeConfirmation(ctx, token, 1, conversation.ID, "purchase_create", args); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("second consume error = %v", err)
	}
	expiring, expiringErr := store.CreateConfirmation(ctx, PendingConfirmation{
		UserID: 1, ConversationID: conversation.ID, ToolCallID: "call_2",
		ToolName: "purchase_create", Args: args,
	}, time.Second)
	if expiringErr != nil {
		t.Fatal(expiringErr)
	}
	now = now.Add(2 * time.Second)
	if _, err := store.ConsumeConfirmation(ctx, expiring, 1, conversation.ID, "purchase_create", args); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("expired confirmation error = %v", err)
	}
}
