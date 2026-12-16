package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// ErrInvalidToken covers malformed, expired and revoked credentials.
var ErrInvalidToken = errors.New("invalid API token")

// APIToken contains non-secret token metadata and its current owner.
type APIToken struct {
	ID, UserID                       int64
	Name, Prefix, Scope, CreatedAt   string
	LastUsedAt, ExpiresAt, RevokedAt sql.NullString
	User                             User
}

// CreateAPIToken stores only a hash and returns the credential exactly once.
func CreateAPIToken(ctx context.Context, db *sql.DB, userID int64, name, scope string, days int) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 200 || (scope != "read" && scope != "write") || (days != 0 && days != 30 && days != 90 && days != 365) {
		return "", ErrInvalidInput
	}
	var prefix [4]byte
	var secret [32]byte
	if _, err := rand.Read(prefix[:]); err != nil {
		return "", err
	}
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	p := hex.EncodeToString(prefix[:])
	raw := "fk_" + p + "_" + base64.RawURLEncoding.EncodeToString(secret[:])
	now := time.Now().UTC()
	var expires any
	if days != 0 {
		expires = now.AddDate(0, 0, days).Format(time.RFC3339)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `INSERT INTO api_tokens (user_id,name,token_prefix,token_hash,scope,expires_at,created_at) VALUES (?,?,?,?,?,?,?)`, userID, name, p, hashToken(raw), scope, expires, now.Format(time.RFC3339))
	if err != nil {
		return "", fmt.Errorf("create API token: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return "", err
	}
	if err = ledger.WriteAudit(ctx, tx, &userID, "api_token_created", "api_tokens", &id, name+" ("+scope+")"); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return raw, nil
}

// VerifyAPIToken verifies a credential against current database state.
func VerifyAPIToken(ctx context.Context, db *sql.DB, raw string) (APIToken, error) {
	parts := strings.SplitN(raw, "_", 3)
	if len(parts) != 3 || parts[0] != "fk" || len(parts[1]) != 8 || len(parts[2]) != 43 {
		return APIToken{}, ErrInvalidToken
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return APIToken{}, ErrInvalidToken
	}
	if b, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil || len(b) != 32 {
		return APIToken{}, ErrInvalidToken
	}
	var t APIToken
	err := db.QueryRowContext(ctx, `SELECT t.id,t.user_id,t.name,t.token_prefix,t.scope,t.created_at,t.last_used_at,t.expires_at,t.revoked_at,u.email,u.name,u.role,u.created_at,u.theme FROM api_tokens t JOIN users u ON u.id=t.user_id WHERE t.token_hash=?`, hashToken(raw)).Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &t.Scope, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.RevokedAt, &t.User.Email, &t.User.Name, &t.User.Role, &t.User.CreatedAt, &t.User.Theme)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, ErrInvalidToken
	}
	if err != nil {
		return APIToken{}, fmt.Errorf("verify API token: %w", err)
	}
	if t.RevokedAt.Valid {
		return APIToken{}, ErrInvalidToken
	}
	if t.ExpiresAt.Valid {
		expiry, parseErr := time.Parse(time.RFC3339, t.ExpiresAt.String)
		if parseErr != nil || !time.Now().UTC().Before(expiry) {
			return APIToken{}, ErrInvalidToken
		}
	}
	t.User.ID = t.UserID
	res, err := db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>?)`, time.Now().UTC().Format(time.RFC3339), t.ID, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return APIToken{}, fmt.Errorf("update token use: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return APIToken{}, err
	}
	if n != 1 {
		return APIToken{}, ErrInvalidToken
	}
	return t, nil
}

// ListAPITokens returns owned tokens, or all token metadata to administrators.
func ListAPITokens(ctx context.Context, db *sql.DB, user User) ([]APIToken, error) {
	rows, err := db.QueryContext(ctx, `SELECT t.id,t.user_id,t.name,t.token_prefix,t.scope,t.created_at,t.last_used_at,t.expires_at,t.revoked_at,u.name,u.email FROM api_tokens t JOIN users u ON u.id=t.user_id WHERE (?='admin' OR t.user_id=?) ORDER BY t.id DESC`, user.Role, user.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []APIToken
	for rows.Next() {
		var t APIToken
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &t.Scope, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.RevokedAt, &t.User.Name, &t.User.Email); err != nil {
			return nil, err
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// RevokeAPIToken revokes an owned token, or any token when actor is an administrator.
func RevokeAPIToken(ctx context.Context, db *sql.DB, actor User, id int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM api_tokens WHERE id=? AND revoked_at IS NULL AND (user_id=? OR ?='admin')`, id, actor.ID, actor.Role).Scan(&name)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	if err = ledger.WriteAudit(ctx, tx, &actor.ID, "api_token_revoked", "api_tokens", &id, name); err != nil {
		return err
	}
	return tx.Commit()
}

// RevokeOwnAPITokens revokes all active tokens belonging to the caller.
func RevokeOwnAPITokens(ctx context.Context, db *sql.DB, actor User) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id,name FROM api_tokens WHERE user_id=? AND revoked_at IS NULL`, actor.ID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type token struct {
		id   int64
		name string
	}
	var tokens []token
	for rows.Next() {
		var t token
		if err = rows.Scan(&t.id, &t.name); err != nil {
			_ = rows.Close()
			return err
		}
		tokens = append(tokens, t)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	for _, t := range tokens {
		if _, err = tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, time.Now().UTC().Format(time.RFC3339), t.id); err != nil {
			return err
		}
		if err = ledger.WriteAudit(ctx, tx, &actor.ID, "api_token_revoked", "api_tokens", &t.id, t.name); err != nil {
			return err
		}
	}
	return tx.Commit()
}
