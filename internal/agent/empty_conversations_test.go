package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAbandonedEmptyConversationsAreCleaned(t *testing.T) {
	database, _ := openAgentTestDB(t)
	store := NewStore(database)
	ctx := context.Background()
	stale, err := store.CreateConversation(ctx, 1, "Abandoned")
	if err != nil {
		t.Fatal(err)
	}
	if _, updateErr := database.Exec(`UPDATE agent_conversations SET updated_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-48*time.Hour).Format(timestampLayout), stale.ID); updateErr != nil {
		t.Fatal(updateErr)
	}
	recent, err := store.CreateConversation(ctx, 1, "Recent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetConversation(ctx, 1, stale.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("abandoned conversation remains: %v", err)
	}
	if _, err := store.GetConversation(ctx, 1, recent.ID); err != nil {
		t.Fatalf("recent API conversation removed: %v", err)
	}
	if _, updateErr := database.Exec(`UPDATE agent_conversations SET updated_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-48*time.Hour).Format(timestampLayout), recent.ID); updateErr != nil {
		t.Fatal(updateErr)
	}
	if _, err := store.ListConversations(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetConversation(ctx, 1, recent.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("list did not clean abandoned conversation: %v", err)
	}
}
