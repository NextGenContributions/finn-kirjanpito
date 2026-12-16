package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxConversationTitle = 120
	maxConversationList  = 100
	previewRunes         = 200
	timestampLayout      = "2006-01-02T15:04:05.000000000Z"
)

var (
	ErrNotFound       = errors.New("agent record not found")
	ErrInvalidInput   = errors.New("invalid agent input")
	ErrInvalidConfirm = errors.New("confirmation is invalid, expired, consumed, or does not match")
)

// Store persists assistant conversations, messages, and confirmations.
type Store struct {
	DB  *sql.DB
	now func() time.Time
}

func NewStore(db *sql.DB) *Store {
	return &Store{DB: db, now: func() time.Time { return time.Now().UTC() }}
}

type Conversation struct {
	ID                 string `json:"id"`
	UserID             int64  `json:"-"`
	Title              string `json:"title"`
	Summary            string `json:"summary,omitempty"`
	LastMessagePreview string `json:"last_message_preview"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
	LastMessageAt      string `json:"last_message_at,omitempty"`
}

type ToolCallRecord struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Args   json.RawMessage `json:"args"`
	Result json.RawMessage `json:"result,omitempty"`
	Status string          `json:"status"`
}

type Message struct {
	ID           int64             `json:"id"`
	Conversation string            `json:"conversation_id"`
	Role         string            `json:"role"`
	Content      string            `json:"content"`
	ContentParts []json.RawMessage `json:"content_parts"`
	ToolCalls    []ToolCallRecord  `json:"tool_calls,omitempty"`
	ToolCallID   string            `json:"tool_call_id,omitempty"`
	ToolName     string            `json:"tool_name,omitempty"`
	ToolArgs     json.RawMessage   `json:"tool_args,omitempty"`
	ToolResult   json.RawMessage   `json:"tool_result,omitempty"`
	ToolStatus   string            `json:"tool_status,omitempty"`
	ToolIsError  bool              `json:"tool_is_error,omitempty"`
	ToolSummary  string            `json:"tool_summary,omitempty"`
	ToolLink     string            `json:"tool_link,omitempty"`
	PageContext  json.RawMessage   `json:"page_context,omitempty"`
	CreatedAt    string            `json:"created_at"`
}

// CreateConversation makes a conversation owned by userID. Empty titles use "New conversation".
func (s *Store) CreateConversation(ctx context.Context, userID int64, title string) (Conversation, error) {
	if s == nil || s.DB == nil {
		return Conversation{}, errors.New("agent database is unavailable")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "New conversation"
	}
	if userID <= 0 || !utf8.ValidString(title) || utf8.RuneCountInString(title) > maxConversationTitle {
		return Conversation{}, ErrInvalidInput
	}
	id, err := randomID()
	if err != nil {
		return Conversation{}, fmt.Errorf("generate conversation ID: %w", err)
	}
	now := s.timestamp()
	_, err = s.DB.ExecContext(ctx, `INSERT INTO agent_conversations
		(id, user_id, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, id, userID, title, now, now)
	if err != nil {
		return Conversation{}, fmt.Errorf("create conversation: %w", err)
	}
	return Conversation{ID: id, UserID: userID, Title: title, CreatedAt: now, UpdatedAt: now}, nil
}

// ListConversations lists up to 100 conversations, newest activity first.
func (s *Store) ListConversations(ctx context.Context, userID int64) ([]Conversation, error) {
	if userID <= 0 {
		return nil, ErrInvalidInput
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id, title, summary, last_message_preview,
		created_at, updated_at, COALESCE(last_message_at, '')
		FROM agent_conversations WHERE user_id = ? ORDER BY updated_at DESC, id DESC LIMIT ?`, userID, maxConversationList)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()
	var result []Conversation
	for rows.Next() {
		var c Conversation
		if err := rows.Scan(&c.ID, &c.UserID, &c.Title, &c.Summary, &c.LastMessagePreview,
			&c.CreatedAt, &c.UpdatedAt, &c.LastMessageAt); err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		result = append(result, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate conversations: %w", err)
	}
	return result, nil
}

// GetConversation returns a conversation only to its owner.
func (s *Store) GetConversation(ctx context.Context, userID int64, id string) (Conversation, error) {
	var c Conversation
	err := s.DB.QueryRowContext(ctx, `SELECT id, user_id, title, summary, last_message_preview,
		created_at, updated_at, COALESCE(last_message_at, '')
		FROM agent_conversations WHERE id = ? AND user_id = ?`, id, userID).
		Scan(&c.ID, &c.UserID, &c.Title, &c.Summary, &c.LastMessagePreview,
			&c.CreatedAt, &c.UpdatedAt, &c.LastMessageAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, fmt.Errorf("load conversation: %w", err)
	}
	return c, nil
}

// RenameConversation changes a conversation title only when owned by userID.
func (s *Store) RenameConversation(ctx context.Context, userID int64, id, title string) error {
	title = strings.TrimSpace(title)
	if userID <= 0 || id == "" || title == "" || !utf8.ValidString(title) || utf8.RuneCountInString(title) > maxConversationTitle {
		return ErrInvalidInput
	}
	result, err := s.DB.ExecContext(ctx, `UPDATE agent_conversations SET title = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`, title, s.timestamp(), id, userID)
	if err != nil {
		return fmt.Errorf("rename conversation: %w", err)
	}
	return affectedOrNotFound(result)
}

// DeleteConversation removes a conversation only when owned by userID.
func (s *Store) DeleteConversation(ctx context.Context, userID int64, id string) error {
	if userID <= 0 || id == "" {
		return ErrInvalidInput
	}
	result, err := s.DB.ExecContext(ctx, `DELETE FROM agent_conversations WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	return affectedOrNotFound(result)
}

// AddMessage persists a message and updates the conversation's activity preview atomically.
func (s *Store) AddMessage(ctx context.Context, userID int64, message Message) (Message, error) {
	return s.addMessage(ctx, userID, message, nil)
}

// AddUserMessageWithAttachments links uploads and persists the message atomically.
func (s *Store) AddUserMessageWithAttachments(ctx context.Context, userID int64, message Message, ids []string) (Message, error) {
	if message.Role != "user" || len(ids) > 5 {
		return Message{}, ErrInvalidInput
	}
	return s.addMessage(ctx, userID, message, ids)
}

func (s *Store) addMessage(ctx context.Context, userID int64, message Message, ids []string) (Message, error) {
	if userID <= 0 || message.Conversation == "" {
		return Message{}, ErrInvalidInput
	}
	if message.Role != "user" && message.Role != "assistant" && message.Role != "tool" {
		return Message{}, ErrInvalidInput
	}
	toolCalls, callsErr := json.Marshal(message.ToolCalls)
	if callsErr != nil {
		return Message{}, fmt.Errorf("tool calls: %w", callsErr)
	}
	if message.ToolCalls == nil {
		toolCalls = []byte("[]")
	}
	toolArgs, argsErr := marshalRawObject(message.ToolArgs)
	if argsErr != nil {
		return Message{}, fmt.Errorf("tool args: %w", argsErr)
	}
	toolResult, resultErr := marshalRawObject(message.ToolResult)
	if resultErr != nil {
		return Message{}, fmt.Errorf("tool result: %w", resultErr)
	}
	pageContext, pageErr := marshalRawObject(message.PageContext)
	if pageErr != nil {
		return Message{}, fmt.Errorf("page context: %w", pageErr)
	}
	for _, call := range message.ToolCalls {
		if call.ID == "" || call.Name == "" || !validToolStatus(call.Status) ||
			!json.Valid(call.Args) || len(call.Args) == 0 || len(call.Result) > 0 && !json.Valid(call.Result) {
			return Message{}, ErrInvalidInput
		}
	}
	if message.ToolStatus != "" && !validToolStatus(message.ToolStatus) {
		return Message{}, ErrInvalidInput
	}
	now := s.timestamp()
	preview := truncateRunes(strings.TrimSpace(message.Content), previewRunes)
	tx, txErr := s.DB.BeginTx(ctx, nil)
	if txErr != nil {
		return Message{}, fmt.Errorf("begin message insert: %w", txErr)
	}
	defer func() { _ = tx.Rollback() }()
	var owned int
	if ownerErr := tx.QueryRowContext(ctx, `SELECT 1 FROM agent_conversations WHERE id = ? AND user_id = ?`,
		message.Conversation, userID).Scan(&owned); ownerErr != nil {
		if errors.Is(ownerErr, sql.ErrNoRows) {
			return Message{}, ErrNotFound
		}
		return Message{}, fmt.Errorf("check conversation owner: %w", ownerErr)
	}
	seen := make(map[string]bool, len(ids))
	var total int64
	for _, id := range ids {
		if id == "" || seen[id] {
			return Message{}, ErrInvalidInput
		}
		seen[id] = true
		var filename, mimeType string
		var size int64
		err := tx.QueryRowContext(ctx, `SELECT filename, mime, size FROM agent_attachments
			WHERE id = ? AND user_id = ? AND deleted_at IS NULL`,
			id, userID).Scan(&filename, &mimeType, &size)
		if errors.Is(err, sql.ErrNoRows) {
			return Message{}, ErrAttachmentNotFound
		}
		if err != nil {
			return Message{}, fmt.Errorf("load message attachment: %w", err)
		}
		total += size
		if total > 20<<20 {
			return Message{}, ErrAttachmentTooLarge
		}
		part, err := json.Marshal(map[string]string{"attachment_id": id, "filename": filename, "mime": mimeType})
		if err != nil {
			return Message{}, err
		}
		message.ContentParts = append(message.ContentParts, part)
	}
	contentParts, partsErr := marshalRawArray(message.ContentParts)
	if partsErr != nil {
		return Message{}, fmt.Errorf("content parts: %w", partsErr)
	}
	insertResult, insertErr := tx.ExecContext(ctx, `INSERT INTO agent_messages
		(conversation_id, role, content, tool_calls_json, tool_call_id, tool_name, tool_is_error,
		 tool_summary, tool_link, page_context_json, created_at, content_parts_json, tool_args_json,
		 tool_result_json, tool_status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		message.Conversation, message.Role, message.Content, string(toolCalls), message.ToolCallID,
		message.ToolName, message.ToolIsError, message.ToolSummary, message.ToolLink, string(pageContext),
		now, string(contentParts), string(toolArgs), string(toolResult), message.ToolStatus)
	if insertErr != nil {
		return Message{}, fmt.Errorf("insert message: %w", insertErr)
	}
	message.ID, insertErr = insertResult.LastInsertId()
	if insertErr != nil {
		return Message{}, fmt.Errorf("message ID: %w", insertErr)
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_message_attachments (message_id, attachment_id)
			VALUES (?, ?)`, message.ID, id); err != nil {
			return Message{}, fmt.Errorf("reference message attachment: %w", err)
		}
		// Retain the first message reference when an attachment is reused.
		if _, err := tx.ExecContext(ctx, `UPDATE agent_attachments SET message_id = COALESCE(message_id, ?),
			conversation_id = COALESCE(conversation_id, ?) WHERE id = ? AND user_id = ?`,
			message.ID, message.Conversation, id, userID); err != nil {
			return Message{}, fmt.Errorf("link message attachment: %w", err)
		}
	}
	if _, updateErr := tx.ExecContext(ctx, `UPDATE agent_conversations SET updated_at = ?, last_message_at = ?,
		last_message_preview = ? WHERE id = ?`, now, now, preview, message.Conversation); updateErr != nil {
		return Message{}, fmt.Errorf("update conversation activity: %w", updateErr)
	}
	if commitErr := tx.Commit(); commitErr != nil {
		return Message{}, fmt.Errorf("commit message: %w", commitErr)
	}
	message.CreatedAt = now
	return message, nil
}

// ListMessages returns messages in insertion order, scoped through conversation ownership.
func (s *Store) ListMessages(ctx context.Context, userID int64, conversationID string) ([]Message, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT m.id, m.conversation_id, m.role, m.content,
		m.content_parts_json, m.tool_calls_json, m.tool_call_id, m.tool_name, m.tool_args_json,
		m.tool_result_json, m.tool_status, m.tool_is_error, m.tool_summary, m.tool_link,
		m.page_context_json, m.created_at
		FROM agent_messages m JOIN agent_conversations c ON c.id = m.conversation_id
		WHERE c.id = ? AND c.user_id = ? ORDER BY m.id ASC`, conversationID, userID)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()
	var messages []Message
	for rows.Next() {
		var m Message
		var parts, calls, args, result, page string
		if err := rows.Scan(&m.ID, &m.Conversation, &m.Role, &m.Content, &parts, &calls,
			&m.ToolCallID, &m.ToolName, &args, &result, &m.ToolStatus, &m.ToolIsError,
			&m.ToolSummary, &m.ToolLink, &page, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		if err := json.Unmarshal([]byte(parts), &m.ContentParts); err != nil {
			return nil, fmt.Errorf("decode message content parts: %w", err)
		}
		if err := json.Unmarshal([]byte(calls), &m.ToolCalls); err != nil {
			return nil, fmt.Errorf("decode message tool calls: %w", err)
		}
		m.ToolArgs, m.ToolResult, m.PageContext = json.RawMessage(args), json.RawMessage(result), json.RawMessage(page)
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate messages: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close messages: %w", err)
	}
	if len(messages) == 0 {
		var exists int
		err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM agent_conversations WHERE id = ? AND user_id = ?`,
			conversationID, userID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("check conversation: %w", err)
		}
	}
	return messages, nil
}

type PendingConfirmation struct {
	Token          string          `json:"token"`
	UserID         int64           `json:"-"`
	ConversationID string          `json:"conversation_id"`
	ToolCallID     string          `json:"tool_call_id"`
	ToolName       string          `json:"tool_name"`
	Args           json.RawMessage `json:"args"`
	Summary        string          `json:"summary"`
	Details        json.RawMessage `json:"details"`
	ExpiresAt      string          `json:"expires_at"`
}

// CreateConfirmation stores only a hash of the bearer token and binds it to exact tool args.
func (s *Store) CreateConfirmation(ctx context.Context, pending PendingConfirmation, ttl time.Duration) (string, error) {
	if pending.UserID <= 0 || pending.ConversationID == "" || pending.ToolCallID == "" || pending.ToolName == "" ||
		len(pending.Args) == 0 || !json.Valid(pending.Args) || ttl <= 0 || ttl > 24*time.Hour {
		return "", ErrInvalidInput
	}
	details, detailsErr := marshalRawObject(pending.Details)
	if detailsErr != nil {
		return "", fmt.Errorf("confirmation details: %w", detailsErr)
	}
	tokenBytes := make([]byte, 32)
	if _, randomErr := rand.Read(tokenBytes); randomErr != nil {
		return "", fmt.Errorf("generate confirmation token: %w", randomErr)
	}
	token := hex.EncodeToString(tokenBytes)
	tokenHash := hashHex(token)
	expiry := s.now().Add(ttl).UTC().Format(timestampLayout)
	now := s.timestamp()
	tx, txErr := s.DB.BeginTx(ctx, nil)
	if txErr != nil {
		return "", fmt.Errorf("begin confirmation creation: %w", txErr)
	}
	defer func() { _ = tx.Rollback() }()
	var owner int64
	if ownerErr := tx.QueryRowContext(ctx, `SELECT user_id FROM agent_conversations WHERE id = ?`,
		pending.ConversationID).Scan(&owner); ownerErr != nil {
		if errors.Is(ownerErr, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("check confirmation conversation: %w", ownerErr)
	}
	if owner != pending.UserID {
		return "", ErrNotFound
	}
	if _, insertErr := tx.ExecContext(ctx, `INSERT INTO agent_pending_confirmations
		(token, user_id, conversation_id, tool_call_id, tool_name, args_json, summary, details_json,
		 expires_at, created_at, args_sha256)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tokenHash, pending.UserID, pending.ConversationID, pending.ToolCallID, pending.ToolName,
		string(pending.Args), pending.Summary, string(details), expiry, now, hashHex(string(pending.Args))); insertErr != nil {
		return "", fmt.Errorf("insert confirmation: %w", insertErr)
	}
	if commitErr := tx.Commit(); commitErr != nil {
		return "", fmt.Errorf("commit confirmation: %w", commitErr)
	}
	return token, nil
}

// IssuePendingConfirmationTokens rotates active tokens before returning them to
// the owning conversation page. Only the token hash is persisted.
func (s *Store) IssuePendingConfirmationTokens(ctx context.Context, userID int64, conversationID string) ([]PendingConfirmation, error) {
	if s == nil || s.DB == nil || userID <= 0 || conversationID == "" {
		return nil, ErrInvalidInput
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pending confirmations read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT token, tool_call_id, tool_name, args_json, summary, details_json, expires_at
		FROM agent_pending_confirmations WHERE user_id = ? AND conversation_id = ?
		AND consumed_at IS NULL AND expires_at > ? ORDER BY created_at`, userID, conversationID, s.timestamp())
	if err != nil {
		return nil, fmt.Errorf("list pending confirmations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type pendingToken struct {
		oldHash string
		pending PendingConfirmation
	}
	var records []pendingToken
	for rows.Next() {
		var record pendingToken
		var args, details string
		if err := rows.Scan(&record.oldHash, &record.pending.ToolCallID, &record.pending.ToolName,
			&args, &record.pending.Summary, &details, &record.pending.ExpiresAt); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan pending confirmation: %w", err)
		}
		record.pending.UserID = userID
		record.pending.ConversationID = conversationID
		record.pending.Args = json.RawMessage(args)
		record.pending.Details = json.RawMessage(details)
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate pending confirmations: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close pending confirmations: %w", err)
	}
	result := make([]PendingConfirmation, 0, len(records))
	now := s.timestamp()
	for _, record := range records {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return nil, fmt.Errorf("generate pending confirmation token: %w", err)
		}
		token := hex.EncodeToString(raw)
		newHash := hashHex(token)
		res, err := tx.ExecContext(ctx, `UPDATE agent_pending_confirmations SET token = ?
			WHERE token = ? AND user_id = ? AND conversation_id = ? AND consumed_at IS NULL AND expires_at > ?`,
			newHash, record.oldHash, userID, conversationID, now)
		if err != nil {
			return nil, fmt.Errorf("rotate pending confirmation token: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("check pending confirmation token rotation: %w", err)
		}
		if n == 1 {
			record.pending.Token = token
			result = append(result, record.pending)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pending confirmation tokens: %w", err)
	}
	return result, nil
}

// ConsumeConfirmation atomically validates ownership, expiry, token, and exact args, then consumes once.
func (s *Store) ConsumeConfirmation(ctx context.Context, token string, userID int64, conversationID, toolName string, args json.RawMessage) (PendingConfirmation, error) {
	if token == "" || userID <= 0 || conversationID == "" || toolName == "" || !json.Valid(args) {
		return PendingConfirmation{}, ErrInvalidInput
	}
	now := s.timestamp()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return PendingConfirmation{}, fmt.Errorf("begin confirmation consume: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var pending PendingConfirmation
	var argsRaw, detailsRaw, consumed sql.NullString
	var storedArgsHash string
	tokenHash := hashHex(token)
	err = tx.QueryRowContext(ctx, `SELECT user_id, conversation_id, tool_call_id, tool_name, args_json,
		summary, details_json, expires_at, consumed_at, args_sha256
		FROM agent_pending_confirmations WHERE token = ?`, tokenHash).Scan(
		&pending.UserID, &pending.ConversationID, &pending.ToolCallID, &pending.ToolName, &argsRaw,
		&pending.Summary, &detailsRaw, &pending.ExpiresAt, &consumed, &storedArgsHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PendingConfirmation{}, ErrInvalidConfirm
		}
		return PendingConfirmation{}, fmt.Errorf("load confirmation: %w", err)
	}
	if pending.UserID != userID || pending.ConversationID != conversationID || pending.ToolName != toolName ||
		consumed.Valid || storedArgsHash == "" || storedArgsHash != hashHex(string(args)) ||
		storedArgsHash != hashHex(argsRaw.String) {
		return PendingConfirmation{}, ErrInvalidConfirm
	}
	expires, err := time.Parse(time.RFC3339Nano, pending.ExpiresAt)
	if err != nil {
		return PendingConfirmation{}, fmt.Errorf("parse confirmation expiry: %w", err)
	}
	if !expires.After(s.now()) {
		return PendingConfirmation{}, ErrInvalidConfirm
	}
	result, err := tx.ExecContext(ctx, `UPDATE agent_pending_confirmations SET consumed_at = ?
		WHERE token = ? AND user_id = ? AND conversation_id = ? AND tool_name = ?
		AND args_sha256 = ? AND consumed_at IS NULL AND expires_at > ?`,
		now, tokenHash, userID, conversationID, toolName, storedArgsHash, now)
	if err != nil {
		return PendingConfirmation{}, fmt.Errorf("consume confirmation: %w", err)
	}
	if err := affectedOrNotFound(result); err != nil {
		return PendingConfirmation{}, ErrInvalidConfirm
	}
	if err := tx.Commit(); err != nil {
		return PendingConfirmation{}, fmt.Errorf("commit confirmation consume: %w", err)
	}
	pending.Args = json.RawMessage(argsRaw.String)
	pending.Details = json.RawMessage(detailsRaw.String)
	pending.Token = token
	return pending, nil
}

func (s *Store) timestamp() string {
	if s != nil && s.now != nil {
		return s.now().UTC().Format(timestampLayout)
	}
	return time.Now().UTC().Format(timestampLayout)
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	raw := hex.EncodeToString(b[:])
	return raw[:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:], nil
}

func hashHex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func marshalRawArray(parts []json.RawMessage) ([]byte, error) {
	if parts == nil {
		return []byte("[]"), nil
	}
	for _, part := range parts {
		if len(part) == 0 || !json.Valid(part) {
			return nil, ErrInvalidInput
		}
	}
	return json.Marshal(parts)
}

func marshalRawObject(raw json.RawMessage) ([]byte, error) {
	if len(raw) == 0 {
		return []byte("{}"), nil
	}
	if !json.Valid(raw) {
		return nil, ErrInvalidInput
	}
	return raw, nil
}

func validToolStatus(status string) bool {
	switch status {
	case "pending", "running", "succeeded", "failed", "awaiting_confirmation", "cancelled":
		return true
	default:
		return false
	}
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return value
}

func affectedOrNotFound(result sql.Result) error {
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
