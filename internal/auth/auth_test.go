package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
)

func TestCreateUserAndAuthenticate(t *testing.T) {
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer sqlDB.Close()

	ctx := context.Background()

	// Reject short password (< 12 chars).
	if _, weakErr := CreateUser(ctx, sqlDB, "founder@example.fi", "Aino", "shortpass11", "admin"); !errors.Is(weakErr, ErrWeakPassword) {
		t.Fatalf("expected ErrWeakPassword, got %v", weakErr)
	}

	id, err := CreateUser(ctx, sqlDB, "Founder@Example.FI", "Aino Virtanen", "correct-horse-battery", "admin")
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	if id <= 0 {
		t.Fatalf("expected positive user id, got %d", id)
	}

	// Verify bcrypt cost 12.
	var hash string
	if scanErr := sqlDB.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, id).Scan(&hash); scanErr != nil {
		t.Fatalf("select hash: %v", scanErr)
	}
	cost, err := bcrypt.Cost([]byte(hash))
	if err != nil || cost != BcryptCost {
		t.Fatalf("bcrypt cost = %d (err=%v), want %d", cost, err, BcryptCost)
	}

	// Authenticate case-insensitively on email.
	u, err := Authenticate(ctx, sqlDB, "founder@example.fi", "correct-horse-battery")
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	if u.ID != id || u.Name != "Aino Virtanen" || u.Role != "admin" {
		t.Fatalf("unexpected user: %+v", u)
	}

	// Wrong password fails.
	if _, err := Authenticate(ctx, sqlDB, "founder@example.fi", "wrong-password-123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestSessionLifecycleAndExpiry(t *testing.T) {
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer sqlDB.Close()

	ctx := context.Background()
	userID, err := CreateUser(ctx, sqlDB, "aino@example.fi", "Aino", "super-secret-password", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	raw, sess, err := CreateSession(ctx, sqlDB, userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if raw == "" || sess.CSRFToken == "" {
		t.Fatal("expected non-empty raw token and CSRF token")
	}

	// Lookup valid session.
	got, err := LookupSession(ctx, sqlDB, raw)
	if err != nil {
		t.Fatalf("LookupSession: %v", err)
	}
	if got.User.ID != userID || got.CSRFToken != sess.CSRFToken {
		t.Fatalf("unexpected looked-up session: %+v", got)
	}

	// Expired session is rejected and purged.
	future := time.Now().UTC().Add(SessionTTL + time.Minute)
	if _, expErr := lookupSessionAt(ctx, sqlDB, raw, future); !errors.Is(expErr, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound after TTL, got %v", expErr)
	}

	// Re-create and test DeleteSession.
	raw2, _, err := CreateSession(ctx, sqlDB, userID)
	if err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}
	if err := DeleteSession(ctx, sqlDB, raw2); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := LookupSession(ctx, sqlDB, raw2); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound after delete, got %v", err)
	}
}

func TestVerifyCSRF(t *testing.T) {
	if !VerifyCSRF("token-abc-123", "token-abc-123") {
		t.Fatal("expected matching CSRF tokens to verify")
	}
	if VerifyCSRF("token-abc-123", "token-abc-124") {
		t.Fatal("expected mismatched CSRF tokens to fail")
	}
	if VerifyCSRF("", "") {
		t.Fatal("expected empty CSRF tokens to fail")
	}
	if VerifyCSRF("short", "longer-token") {
		t.Fatal("expected different-length CSRF tokens to fail")
	}
}

func TestRateLimiter(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	rl := NewRateLimiterWithClock(5, 15*time.Minute, func() time.Time { return now })

	ip := "192.0.2.10"
	email := "founder@oy.fi"

	for i := 0; i < 5; i++ {
		if !rl.Allow(ip, email) {
			t.Fatalf("attempt %d unexpectedly blocked", i+1)
		}
		rl.RecordFailure(ip, email)
	}

	if rl.Allow(ip, email) {
		t.Fatal("expected 6th attempt to be blocked after 5 failures")
	}

	// Different email/IP is unaffected.
	if !rl.Allow(ip, "other@oy.fi") {
		t.Fatal("expected other email to remain allowed")
	}

	// Advance past 15-minute window -> allowed again.
	now = now.Add(15*time.Minute + time.Second)
	if !rl.Allow(ip, email) {
		t.Fatal("expected rate limit to reset after window elapses")
	}
}

func TestResetPassword(t *testing.T) {
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer sqlDB.Close()

	ctx := context.Background()
	uid, err := CreateUser(ctx, sqlDB, "admin@oy.fi", "Admin", "old-password-1234", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	raw, _, err := CreateSession(ctx, sqlDB, uid)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := ResetPassword(ctx, sqlDB, "admin@oy.fi", "new-password-5678"); err != nil {
		t.Fatalf("ResetPassword: %v", err)
	}

	// Old session should be revoked.
	if _, err := LookupSession(ctx, sqlDB, raw); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected session revocation on password reset, got %v", err)
	}
	// New password authenticates.
	if _, err := Authenticate(ctx, sqlDB, "admin@oy.fi", "new-password-5678"); err != nil {
		t.Fatalf("Authenticate with new password failed: %v", err)
	}
}
