package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
)

func TestAPITokenLifecycle(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	id, err := auth.CreateUser(ctx, database, "token@example.com", "Token", "secure password long enough", "member")
	if err != nil {
		t.Fatal(err)
	}
	other, err := auth.CreateUser(ctx, database, "other@example.com", "Other", "secure password long enough", "member")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := auth.CreateAPIToken(ctx, database, id, "reader", "read", 30)
	if err != nil {
		t.Fatal(err)
	}
	var hash, prefix string
	if err = database.QueryRow(`SELECT token_hash,token_prefix FROM api_tokens WHERE user_id=?`, id).Scan(&hash, &prefix); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	if hash != hex.EncodeToString(sum[:]) || strings.Contains(hash, raw) || !strings.HasPrefix(raw, "fk_"+prefix+"_") {
		t.Fatal("incorrect token storage")
	}
	token, err := auth.VerifyAPIToken(ctx, database, raw)
	if err != nil || token.UserID != id || token.Scope != "read" {
		t.Fatalf("verify: %+v %v", token, err)
	}
	var used string
	if err = database.QueryRow(`SELECT last_used_at FROM api_tokens WHERE id=?`, token.ID).Scan(&used); err != nil || used == "" {
		t.Fatalf("last used: %q %v", used, err)
	}
	if _, err = auth.VerifyAPIToken(ctx, database, raw+"x"); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("malformed: %v", err)
	}
	if err = auth.RevokeAPIToken(ctx, database, auth.User{ID: other, Role: "member"}, token.ID); err == nil {
		t.Fatal("member revoked another user's token")
	}
	if err = auth.RevokeAPIToken(ctx, database, auth.User{ID: other, Role: "admin"}, token.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = auth.VerifyAPIToken(ctx, database, raw); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("revoked: %v", err)
	}
	expired, err := auth.CreateAPIToken(ctx, database, id, "expired", "write", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.Exec(`UPDATE api_tokens SET expires_at='2000-01-01T00:00:00Z' WHERE name='expired'`); err != nil {
		t.Fatal(err)
	}
	if _, err = auth.VerifyAPIToken(ctx, database, expired); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("expired: %v", err)
	}
}
