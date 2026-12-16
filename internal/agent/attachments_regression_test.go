package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLibraryReuseSurvivesFirstConversationDeletion(t *testing.T) {
	database, dir := openAgentTestDB(t)
	ctx := context.Background()
	store := NewStore(database)
	files := NewAttachmentStore(dir, database)
	first, err := store.CreateConversation(ctx, 1, "First")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreateConversation(ctx, 1, "Second")
	if err != nil {
		t.Fatal(err)
	}
	item, err := files.Save(ctx, 1, first.ID, nil, strings.NewReader("a,b\n1,2\n"), "data.csv")
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range []string{first.ID, second.ID} {
		if _, err := store.AddUserMessageWithAttachments(ctx, 1, Message{Conversation: conversation, Role: "user", Content: "Read"}, []string{item.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteConversation(ctx, 1, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := files.DeleteFromLibrary(ctx, 1, item.ID); err != nil {
		t.Fatal(err)
	}
	if items, err := files.ListLibrary(ctx, 1); err != nil || len(items) != 0 {
		t.Fatalf("library = %+v, %v", items, err)
	}
	if _, file, err := files.OpenAttachment(ctx, 1, item.ID); err != nil {
		t.Fatal(err)
	} else {
		_ = file.Close()
	}
	if _, _, err := files.OpenAttachment(ctx, 2, item.ID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("cross-user access: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agent_files", filepath.FromSlash(item.Path))); err != nil {
		t.Fatal(err)
	}
}

func TestTextAttachmentMIME(t *testing.T) {
	database, dir := openAgentTestDB(t)
	files := NewAttachmentStore(dir, database)
	for _, tc := range []struct{ name, mime string }{
		{"notes.txt", "text/plain"}, {"data.csv", "text/csv"}, {"readme.md", "text/markdown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item, err := files.Save(context.Background(), 1, "", nil, strings.NewReader("hello, world\n"), tc.name)
			if err != nil || item.MIME != tc.mime {
				t.Fatalf("saved MIME = %q, err = %v", item.MIME, err)
			}

			_, file, err := files.OpenAttachment(context.Background(), 1, item.ID)
			if err != nil {
				t.Fatal(err)
			}
			_ = file.Close()
			if _, err := files.Save(context.Background(), 1, "", nil, strings.NewReader("%PDF-1.4\n"), tc.name); !errors.Is(err, ErrAttachmentType) {
				t.Fatalf("binary masquerading as text: %v", err)
			}
		})
	}
}

func TestAttachmentMigrationBackfillsReferencesAndMIME(t *testing.T) {
	database, dir := openAgentTestDB(t)
	ctx := context.Background()
	store := NewStore(database)
	files := NewAttachmentStore(dir, database)
	first, err := store.CreateConversation(ctx, 1, "First")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreateConversation(ctx, 1, "Second")
	if err != nil {
		t.Fatal(err)
	}
	item, err := files.Save(ctx, 1, first.ID, nil, strings.NewReader("a,b\n"), "data.csv")
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range []string{first.ID, second.ID} {
		if _, addErr := store.AddUserMessageWithAttachments(ctx, 1, Message{Conversation: conversation, Role: "user", Content: "Read"}, []string{item.ID}); addErr != nil {
			t.Fatal(addErr)
		}
	}
	if _, execErr := database.Exec(`DROP TABLE agent_message_attachments`); execErr != nil {
		t.Fatal(execErr)
	}
	if _, execErr := database.Exec(`UPDATE agent_attachments SET mime='text/plain' WHERE id=?`, item.ID); execErr != nil {
		t.Fatal(execErr)
	}
	migration, err := os.ReadFile("../db/migrations/0009_agent_message_attachments.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(string(migration)); err != nil {
		t.Fatal(err)
	}
	var count int
	var mime string
	if err := database.QueryRow(`SELECT COUNT(*) FROM agent_message_attachments WHERE attachment_id=?`, item.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("backfilled references = %d, %v", count, err)
	}
	if err := database.QueryRow(`SELECT mime FROM agent_attachments WHERE id=?`, item.ID).Scan(&mime); err != nil || mime != "text/csv" {
		t.Fatalf("backfilled MIME = %q, %v", mime, err)
	}
}
