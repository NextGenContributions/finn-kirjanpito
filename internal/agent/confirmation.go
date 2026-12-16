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
	var toolID sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT id FROM agent_messages WHERE conversation_id = ? AND role = 'tool'
		AND tool_call_id = ? AND tool_name = ? AND tool_status = 'awaiting_confirmation' ORDER BY id DESC LIMIT 1`,
		pending.ConversationID, pending.ToolCallID, pending.ToolName).Scan(&toolID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("find pending tool message: %w", err)
	}

	rows, err := tx.QueryContext(ctx, `SELECT id, tool_calls_json, turn_parts_json, turn_status
		FROM agent_messages WHERE conversation_id = ? AND role = 'assistant' ORDER BY id DESC`,
		pending.ConversationID)
	if err != nil {
		return fmt.Errorf("find pending assistant turn: %w", err)
	}
	defer rows.Close()
	var assistantID int64
	var calls []ToolCallRecord
	var parts []TurnPart
	var turnStatus string
	found := false
	for rows.Next() {
		var id int64
		var callsJSON, partsJSON, currentStatus string
		if scanErr := rows.Scan(&id, &callsJSON, &partsJSON, &currentStatus); scanErr != nil {
			return fmt.Errorf("scan pending assistant turn: %w", scanErr)
		}
		var candidateCalls []ToolCallRecord
		var candidateParts []TurnPart
		if decodeErr := json.Unmarshal([]byte(callsJSON), &candidateCalls); decodeErr != nil {
			return fmt.Errorf("decode pending assistant calls: %w", decodeErr)
		}
		if decodeErr := json.Unmarshal([]byte(partsJSON), &candidateParts); decodeErr != nil {
			return fmt.Errorf("decode pending assistant turn parts: %w", decodeErr)
		}
		callFound, partFound := false, false
		for i := range candidateCalls {
			if candidateCalls[i].ID == pending.ToolCallID && candidateCalls[i].Name == pending.ToolName &&
				candidateCalls[i].Status == "awaiting_confirmation" {
				candidateCalls[i].Status, candidateCalls[i].Result = status, raw
				callFound = true
			}
		}
		for i := range candidateParts {
			if candidateParts[i].Type == "tool_call" && candidateParts[i].CallID == pending.ToolCallID &&
				candidateParts[i].Name == pending.ToolName && candidateParts[i].Status == "awaiting_confirmation" {
				candidateParts[i].Status = status
				candidateParts[i].Result = raw
				candidateParts[i].Summary = result.Summary
				candidateParts[i].Link = result.Link
				candidateParts[i].IsError = result.IsError
				partFound = true
				if !callFound {
					candidateCalls = append(candidateCalls, ToolCallRecord{
						ID: candidateParts[i].CallID, Name: candidateParts[i].Name, Args: candidateParts[i].Args,
						Result: candidateParts[i].Result, Status: candidateParts[i].Status,
					})
					callFound = true
				}
			}
		}
		found = callFound || partFound
		if found {
			assistantID, calls, parts, turnStatus = id, candidateCalls, candidateParts, currentStatus
			break
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("iterate pending assistant turns: %w", rowsErr)
	}
	if closeErr := rows.Close(); closeErr != nil {
		return fmt.Errorf("close pending assistant turns: %w", closeErr)
	}
	if !found {
		return ErrInvalidConfirm
	}
	encodedCalls, err := json.Marshal(calls)
	if err != nil {
		return err
	}
	encodedParts, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	if turnStatus == "awaiting_confirmation" {
		turnStatus = "streaming"
	}
	if status == "cancelled" {
		turnStatus = "completed"
	}
	if _, err = tx.ExecContext(ctx, `UPDATE agent_messages SET tool_calls_json = ?, turn_parts_json = ?,
		turn_status = ? WHERE id = ?`, string(encodedCalls), string(encodedParts), turnStatus, assistantID); err != nil {
		return fmt.Errorf("update confirmed assistant turn: %w", err)
	}
	if toolID.Valid {
		if _, err = tx.ExecContext(ctx, `UPDATE agent_messages SET tool_status = ?, tool_result_json = ?,
			tool_is_error = ?, tool_summary = ?, tool_link = ? WHERE id = ?`,
			status, string(raw), result.IsError, result.Summary, result.Link, toolID.Int64); err != nil {
			return err
		}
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
		(conversation_id, role, content, tool_calls_json, page_context_json, created_at, is_internal)
		VALUES (?, 'user', ?, '[]', '{}', ?, 1)`, conversationID, notice, s.timestamp()); err != nil {
		return err
	}
	return tx.Commit()
}
