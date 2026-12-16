package agent

import (
	"context"
	"errors"
	"testing"
)

func TestFirstMessageIsInsertedUnderTurnClaim(t *testing.T) {
	database, _ := openAgentTestDB(t)
	store := NewStore(database)
	ctx := context.Background()
	if _, err := database.Exec(`CREATE TRIGGER require_turn_claim BEFORE INSERT ON agent_messages
		WHEN NOT EXISTS (SELECT 1 FROM agent_turn_leases WHERE conversation_id = NEW.conversation_id)
		BEGIN SELECT RAISE(ABORT, 'missing claim'); END`); err != nil {
		t.Fatal(err)
	}
	conversation, message, token, err := store.CreateConversationWithClaim(ctx, 1, "First",
		Message{Role: "user", Content: "Hello"}, nil)
	if err != nil || message.ID == 0 || token == "" {
		t.Fatalf("claimed creation: %+v %+v %q %v", conversation, message, token, err)
	}
	if _, err := store.ClaimTurn(ctx, 1, conversation.ID); !errors.Is(err, ErrTurnBusy) {
		t.Fatalf("second claim = %v", err)
	}
	if err := store.ReleaseTurn(ctx, conversation.ID, token); err != nil {
		t.Fatal(err)
	}
}
