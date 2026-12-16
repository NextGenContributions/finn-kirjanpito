// Package auth implements user management, bcrypt password hashing, sessions, CSRF tokens, and login rate limiting.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// BcryptCost is the required bcrypt cost factor for user passwords.
	BcryptCost = 12
	// MinPasswordLength is the minimum accepted password length.
	MinPasswordLength = 12
	// SessionTTL is the sliding idle session lifetime (30 days).
	SessionTTL = 30 * 24 * time.Hour
	// SessionCookieName is the HTTP cookie name holding the raw session token.
	SessionCookieName = "fk_session"
)

var (
	// ErrWeakPassword indicates a password shorter than MinPasswordLength.
	ErrWeakPassword = errors.New("password must be at least 12 characters")
	// ErrInvalidCredentials indicates an unknown email or wrong password.
	ErrInvalidCredentials = errors.New("invalid email or password")
	// ErrSessionNotFound indicates a missing or expired session.
	ErrSessionNotFound = errors.New("session not found or expired")
	// ErrUserNotFound indicates no user matched the requested email.
	ErrUserNotFound = errors.New("user not found")
	// ErrInvalidInput indicates malformed user creation arguments.
	ErrInvalidInput = errors.New("invalid user input")
)

// User represents an authenticated user record.
type User struct {
	ID        int64
	Email     string
	Name      string
	Role      string
	CreatedAt string
	Theme     string
}

// Session represents an active user session with its bound CSRF token.
type Session struct {
	TokenHash  string
	UserID     int64
	CSRFToken  string
	ExpiresAt  time.Time
	LastSeenAt time.Time
	User       User
}

// HashPassword hashes a plaintext password with bcrypt cost 12 after length validation.
func HashPassword(password string) (string, error) {
	if len(password) < MinPasswordLength {
		return "", ErrWeakPassword
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

// NormalizeEmail trims spaces and lowercases an email address.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// CreateUser validates fields, hashes the password with bcrypt cost 12, and inserts a user row.
func CreateUser(ctx context.Context, db *sql.DB, email, name, password, role string) (int64, error) {
	email = NormalizeEmail(email)
	name = strings.TrimSpace(name)
	if email == "" || !strings.Contains(email, "@") || name == "" {
		return 0, ErrInvalidInput
	}
	if role != "admin" && role != "member" {
		return 0, ErrInvalidInput
	}

	hash, err := HashPassword(password)
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := db.ExecContext(
		ctx,
		`INSERT INTO users (email, name, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)`,
		email, name, hash, role, now,
	)
	if err != nil {
		return 0, fmt.Errorf("insert user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("user last insert id: %w", err)
	}
	return id, nil
}

// ResetPassword updates the password hash for the user matching email and revokes their active sessions.
func ResetPassword(ctx context.Context, db *sql.DB, email, newPassword string) error {
	email = NormalizeEmail(email)
	if email == "" {
		return ErrInvalidInput
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reset password: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var userID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, email).Scan(&userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("lookup user: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, userID); err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reset password: %w", err)
	}
	return nil
}

// Authenticate verifies email and password and returns the matching User on success.
func Authenticate(ctx context.Context, db *sql.DB, email, password string) (User, error) {
	email = NormalizeEmail(email)
	if email == "" || password == "" {
		return User{}, ErrInvalidCredentials
	}

	var u User
	var hash string
	err := db.QueryRowContext(
		ctx,
		`SELECT id, email, name, password_hash, role, created_at, theme FROM users WHERE email = ?`,
		email,
	).Scan(&u.ID, &u.Email, &u.Name, &hash, &u.Role, &u.CreatedAt, &u.Theme)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, ErrInvalidCredentials
		}
		return User{}, fmt.Errorf("query user: %w", err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return User{}, ErrInvalidCredentials
	}
	return u, nil
}

// CreateSession generates a cryptographically random 32-byte session token and CSRF token,
// persists the SHA-256 hashed session token, and returns the raw cookie token and Session.
func CreateSession(ctx context.Context, db *sql.DB, userID int64) (string, Session, error) {
	rawToken, err := randomToken32()
	if err != nil {
		return "", Session{}, err
	}
	csrfToken, err := randomToken32()
	if err != nil {
		return "", Session{}, err
	}

	tokenHash := hashToken(rawToken)
	now := time.Now().UTC()
	expiresAt := now.Add(SessionTTL)

	_, err = db.ExecContext(
		ctx,
		`INSERT INTO sessions (token_hash, user_id, csrf_token, expires_at, last_seen_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		tokenHash,
		userID,
		csrfToken,
		expiresAt.Format(time.RFC3339),
		now.Format(time.RFC3339),
		now.Format(time.RFC3339),
	)
	if err != nil {
		return "", Session{}, fmt.Errorf("insert session: %w", err)
	}

	return rawToken, Session{
		TokenHash:  tokenHash,
		UserID:     userID,
		CSRFToken:  csrfToken,
		ExpiresAt:  expiresAt,
		LastSeenAt: now,
	}, nil
}

// LookupSession validates rawToken, rejects expired sessions, and slides the 30-day idle expiry.
func LookupSession(ctx context.Context, db *sql.DB, rawToken string) (Session, error) {
	return lookupSessionAt(ctx, db, rawToken, time.Now().UTC())
}

func lookupSessionAt(ctx context.Context, db *sql.DB, rawToken string, now time.Time) (Session, error) {
	if strings.TrimSpace(rawToken) == "" {
		return Session{}, ErrSessionNotFound
	}
	tokenHash := hashToken(rawToken)

	var s Session
	var expStr, lastSeenStr string
	err := db.QueryRowContext(
		ctx,
		`SELECT s.token_hash, s.user_id, s.csrf_token, s.expires_at, s.last_seen_at,
		        u.id, u.email, u.name, u.role, u.created_at, u.theme
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ?`,
		tokenHash,
	).Scan(
		&s.TokenHash, &s.UserID, &s.CSRFToken, &expStr, &lastSeenStr,
		&s.User.ID, &s.User.Email, &s.User.Name, &s.User.Role, &s.User.CreatedAt, &s.User.Theme,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Session{}, ErrSessionNotFound
		}
		return Session{}, fmt.Errorf("lookup session: %w", err)
	}

	exp, err := time.Parse(time.RFC3339, expStr)
	if err != nil || !now.Before(exp) {
		_, _ = db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
		return Session{}, ErrSessionNotFound
	}

	newExp := now.Add(SessionTTL)
	if _, err := db.ExecContext(
		ctx,
		`UPDATE sessions SET expires_at = ?, last_seen_at = ? WHERE token_hash = ?`,
		newExp.Format(time.RFC3339),
		now.Format(time.RFC3339),
		tokenHash,
	); err != nil {
		return Session{}, fmt.Errorf("slide session expiry: %w", err)
	}

	s.ExpiresAt = newExp
	s.LastSeenAt = now
	return s, nil
}

// DeleteSession deletes the session matching rawToken.
func DeleteSession(ctx context.Context, db *sql.DB, rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	_, err := db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(rawToken))
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// UserCount returns the total number of registered users.
func UserCount(ctx context.Context, db *sql.DB) (int, error) {
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return count, nil
}

// ListUsers returns all users ordered by ID ascending.
func ListUsers(ctx context.Context, db *sql.DB) ([]User, error) {
	rows, err := db.QueryContext(
		ctx,
		`SELECT id, email, name, role, created_at FROM users ORDER BY id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		var u User
		if scanErr := rows.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan user: %w", scanErr)
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate users: %w", err)
	}
	return out, nil
}

// ChangeOwnPassword verifies currentPassword for userID, validates and hashes newPassword,
// updates the user's password hash, and revokes any other active sessions for that user.
func ChangeOwnPassword(ctx context.Context, db *sql.DB, userID int64, currentPassword, newPassword, keepTokenHash string) error {
	if currentPassword == "" {
		return ErrInvalidCredentials
	}
	var currentHash string
	if err := db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&currentHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("lookup user for password change: %w", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(currentHash), []byte(currentPassword)); err != nil {
		return ErrInvalidCredentials
	}

	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin change password: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, newHash, userID); err != nil {
		return fmt.Errorf("update password hash: %w", err)
	}
	if keepTokenHash != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, keepTokenHash); err != nil {
			return fmt.Errorf("revoke other sessions: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit change password: %w", err)
	}
	return nil
}

// VerifyCSRF performs a constant-time comparison of the session CSRF token and submitted token.
func VerifyCSRF(expected, provided string) bool {
	if expected == "" || provided == "" {
		return false
	}
	if len(expected) != len(provided) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

func randomToken32() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
