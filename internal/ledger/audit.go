// Package ledger implements the immutable double-entry general ledger, chart of accounts, period locks, and audit log.
package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Querier is satisfied by both *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// AuditEntry represents a row in audit_log.
type AuditEntry struct {
	ID             int64
	At             string
	UserID         *int64
	UserName       string
	UserEmail      string
	Action         string
	Entity         string
	EntityID       *int64
	Detail         string
	ActorSource    string
	TokenID        *int64
	TokenName      string
	ConversationID string
}

// AuditActor identifies the channel that initiated a write.
type AuditActor struct {
	Source         string
	TokenID        *int64
	TokenName      string
	ConversationID string
}

type auditActorKey struct{}

// WithAuditActor attaches actor metadata to a request context.
func WithAuditActor(ctx context.Context, actor AuditActor) context.Context {
	return context.WithValue(ctx, auditActorKey{}, actor)
}

// AuditActorFromContext returns the actor, defaulting to the web channel.
func AuditActorFromContext(ctx context.Context) AuditActor {
	actor, _ := ctx.Value(auditActorKey{}).(AuditActor)
	if actor.Source == "" {
		actor.Source = "web"
	}
	return actor
}

// WriteAudit appends an immutable audit trail entry.
func WriteAudit(ctx context.Context, q Querier, userID *int64, action, entity string, entityID *int64, detail string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	actor := AuditActorFromContext(ctx)
	if actor.Source == "mcp" && actor.TokenName != "" {
		detail = "MCP: " + actor.TokenName + " — " + detail
	}
	_, err := q.ExecContext(
		ctx,
		`INSERT INTO audit_log (at, user_id, action, entity, entity_id, detail, actor_source, token_id, conversation_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		now, userID, action, entity, entityID, detail, actor.Source, actor.TokenID, actor.ConversationID,
	)
	if err != nil {
		return fmt.Errorf("write audit log: %w", err)
	}
	return nil
}

// ListAuditLog returns the newest limit audit log entries.
func ListAuditLog(ctx context.Context, q Querier, limit int) ([]AuditEntry, error) {
	return ListAuditLogPage(ctx, q, limit, 0)
}

// CountAuditLog returns the total number of rows in audit_log.
func CountAuditLog(ctx context.Context, q Querier) (int, error) {
	var total int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`).Scan(&total); err != nil {
		return 0, fmt.Errorf("count audit log: %w", err)
	}
	return total, nil
}

// ListAuditLogPage returns a page of audit_log entries ordered newest first.
func ListAuditLogPage(ctx context.Context, q Querier, limit, offset int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := q.QueryContext(
		ctx,
		`SELECT a.id, a.at, a.user_id, COALESCE(u.name, ''), COALESCE(u.email, ''),
		        a.action, a.entity, a.entity_id, a.detail, a.actor_source, a.token_id, COALESCE(t.name, ''), a.conversation_id
		 FROM audit_log a
		 LEFT JOIN users u ON u.id = a.user_id
		 LEFT JOIN api_tokens t ON t.id = a.token_id
		 ORDER BY a.id DESC
		 LIMIT ? OFFSET ?`,
		limit, offset,
	)
	if err != nil {
		return nil, fmt.Errorf("query audit log: %w", err)
	}
	defer rows.Close()

	var out []AuditEntry
	for rows.Next() {
		var a AuditEntry
		var uid, eid, tokenID sql.NullInt64
		if scanErr := rows.Scan(&a.ID, &a.At, &uid, &a.UserName, &a.UserEmail, &a.Action, &a.Entity, &eid, &a.Detail, &a.ActorSource, &tokenID, &a.TokenName, &a.ConversationID); scanErr != nil {
			return nil, fmt.Errorf("scan audit log: %w", scanErr)
		}
		if uid.Valid {
			a.UserID = &uid.Int64
		}
		if eid.Valid {
			a.EntityID = &eid.Int64
		}
		if tokenID.Valid {
			a.TokenID = &tokenID.Int64
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit log: %w", err)
	}
	return out, nil
}
