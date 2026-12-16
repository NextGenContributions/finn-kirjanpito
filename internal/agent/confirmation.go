package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

// FinishConfirmation updates both representations of a completed tool call.
func (s *Store) FinishConfirmation(ctx context.Context, pending PendingConfirmation, status string, raw json.RawMessage, result tools.ToolResult) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := finishConfirmation(ctx, tx, pending, status, raw, result); err != nil {
		return err
	}
	return tx.Commit()
}

func finishConfirmation(ctx context.Context, tx *sql.Tx, pending PendingConfirmation, status string, raw json.RawMessage, result tools.ToolResult) error {
	var toolID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM agent_messages WHERE conversation_id = ? AND role = 'tool'
		AND tool_call_id = ? AND tool_name = ? AND tool_status = 'awaiting_confirmation' ORDER BY id DESC LIMIT 1`,
		pending.ConversationID, pending.ToolCallID, pending.ToolName).Scan(&toolID)
	if err != nil {
		return fmt.Errorf("find pending tool message: %w", err)
	}
	var assistantID int64
	var callsJSON string
	err = tx.QueryRowContext(ctx, `SELECT id, tool_calls_json FROM agent_messages
		WHERE conversation_id = ? AND role = 'assistant' AND id < ? ORDER BY id DESC LIMIT 1`,
		pending.ConversationID, toolID).Scan(&assistantID, &callsJSON)
	if err != nil {
		return err
	}
	var calls []ToolCallRecord
	if err = json.Unmarshal([]byte(callsJSON), &calls); err != nil {
		return err
	}
	found := false
	for i := range calls {
		if calls[i].ID == pending.ToolCallID && calls[i].Name == pending.ToolName && calls[i].Status == "awaiting_confirmation" {
			calls[i].Status, calls[i].Result = status, raw
			found = true
		}
	}
	if !found {
		return ErrInvalidConfirm
	}
	encoded, err := json.Marshal(calls)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_messages SET tool_calls_json = ? WHERE id = ?`, string(encoded), assistantID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_messages SET tool_status = ?, tool_result_json = ?,
		tool_is_error = ?, tool_summary = ?, tool_link = ? WHERE id = ?`,
		status, string(raw), result.IsError, result.Summary, result.Link, toolID); err != nil {
		return err
	}
	return nil
}

// CancelConfirmation consumes a user-bound token and records the cancelled call.
func (s *Store) CancelConfirmation(ctx context.Context, userID int64, conversationID, token string) error {
	if token == "" || userID <= 0 || conversationID == "" {
		return ErrInvalidConfirm
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var pending PendingConfirmation
	var args, argsHash, expires string
	var consumed sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT tool_call_id, tool_name, args_json, args_sha256, expires_at, consumed_at
		FROM agent_pending_confirmations WHERE token = ? AND user_id = ? AND conversation_id = ?`,
		hashHex(token), userID, conversationID).Scan(&pending.ToolCallID, &pending.ToolName, &args, &argsHash, &expires, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidConfirm
	}
	if err != nil {
		return err
	}
	expiry, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil {
		return err
	}
	if consumed.Valid || !expiry.After(s.now()) || argsHash == "" || argsHash != hashHex(args) || !json.Valid([]byte(args)) {
		return ErrInvalidConfirm
	}
	updated, err := tx.ExecContext(ctx, `UPDATE agent_pending_confirmations SET consumed_at = ?
		WHERE token = ? AND user_id = ? AND conversation_id = ? AND consumed_at IS NULL AND expires_at > ?`,
		s.timestamp(), hashHex(token), userID, conversationID, s.timestamp())
	if err != nil {
		return err
	}
	if err = affectedOrNotFound(updated); err != nil {
		return ErrInvalidConfirm
	}
	pending.ConversationID = conversationID
	result := tools.ToolResult{Summary: "Cancelled by user"}
	raw := json.RawMessage(`{"status":"cancelled"}`)
	if err = finishConfirmation(ctx, tx, pending, "cancelled", raw, result); err != nil {
		return err
	}
	notice := fmt.Sprintf("[User cancelled %s]", pending.ToolName)
	if _, err = tx.ExecContext(ctx, `INSERT INTO agent_messages
		(conversation_id, role, content, tool_calls_json, page_context_json, created_at)
		VALUES (?, 'user', ?, '[]', '{}', ?)`, conversationID, notice, s.timestamp()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_conversations SET updated_at = ?, last_message_at = ?, last_message_preview = ? WHERE id = ? AND user_id = ?`,
		s.timestamp(), s.timestamp(), truncateRunes(notice, previewRunes), conversationID, userID); err != nil {
		return err
	}
	return tx.Commit()
}
