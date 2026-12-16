package agent

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxImageAttachment = 5 << 20
	maxPDFIfAttachment = 10 << 20
	maxTextAttachment  = 1 << 20
)

var (
	ErrAttachmentNotFound = errors.New("attachment not found")
	ErrAttachmentType     = errors.New("unsupported attachment type")
	ErrAttachmentTooLarge = errors.New("attachment exceeds size limit")
)

type Attachment struct {
	ID             string `json:"id"`
	UserID         int64  `json:"-"`
	ConversationID string `json:"conversation_id,omitempty"`
	MessageID      *int64 `json:"message_id,omitempty"`
	Filename       string `json:"filename"`
	MIME           string `json:"mime"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
	Path           string `json:"-"`
	CreatedAt      string `json:"created_at"`
	DeletedAt      string `json:"deleted_at,omitempty"`
}

// AttachmentStore manages assistant uploads under DATA_DIR/agent_files.
type AttachmentStore struct {
	DB      *sql.DB
	dataDir string
	now     func() time.Time
}

func NewAttachmentStore(dataDir string, db *sql.DB) *AttachmentStore {
	return &AttachmentStore{
		DB: db, dataDir: dataDir,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// Save validates and stores an attachment, optionally associating it with a conversation/message.
func (s *AttachmentStore) Save(ctx context.Context, userID int64, conversationID string, messageID *int64, reader io.Reader, filename string) (Attachment, error) {
	if s == nil || s.DB == nil || userID <= 0 || reader == nil {
		return Attachment{}, ErrInvalidInput
	}
	filename = filepath.Base(strings.TrimSpace(filename))
	if filename == "" || filename == "." || filename == string(filepath.Separator) {
		return Attachment{}, ErrAttachmentType
	}
	ext := strings.ToLower(filepath.Ext(filename))
	limit, expected, isText := attachmentType(ext)
	if limit == 0 {
		return Attachment{}, ErrAttachmentType
	}
	data, readErr := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if readErr != nil {
		return Attachment{}, fmt.Errorf("read attachment: %w", readErr)
	}
	if len(data) == 0 {
		return Attachment{}, ErrAttachmentType
	}
	if len(data) > limit {
		return Attachment{}, ErrAttachmentTooLarge
	}
	mimeType := detectAttachmentMIME(data, ext)
	if (isText && (mimeType != "text/plain" || !utf8.Valid(data))) || (!isText && mimeType != expected) {
		return Attachment{}, ErrAttachmentType
	}
	mimeType = expected
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	now := s.timestamp()
	relPath := filepath.ToSlash(filepath.Join(strconv.FormatInt(userID, 10), now[:4], digest+ext))
	fullPath := filepath.Join(s.dataDir, "agent_files", filepath.FromSlash(relPath))
	if mkdirErr := os.MkdirAll(filepath.Dir(fullPath), 0o700); mkdirErr != nil {
		return Attachment{}, fmt.Errorf("create attachment directory: %w", mkdirErr)
	}
	if writeErr := writeAttachment(fullPath, data); writeErr != nil {
		return Attachment{}, writeErr
	}

	tx, txErr := s.DB.BeginTx(ctx, nil)
	if txErr != nil {
		return Attachment{}, fmt.Errorf("begin attachment insert: %w", txErr)
	}
	defer func() { _ = tx.Rollback() }()
	if conversationID != "" {
		var owner int64
		if queryErr := tx.QueryRowContext(ctx, `SELECT user_id FROM agent_conversations WHERE id = ?`, conversationID).Scan(&owner); queryErr != nil {
			if errors.Is(queryErr, sql.ErrNoRows) {
				return Attachment{}, ErrAttachmentNotFound
			}
			return Attachment{}, fmt.Errorf("check attachment conversation: %w", queryErr)
		}
		if owner != userID {
			return Attachment{}, ErrAttachmentNotFound
		}
	}
	if messageID != nil {
		var owner string
		if queryErr := tx.QueryRowContext(ctx, `SELECT c.id FROM agent_messages m
			JOIN agent_conversations c ON c.id = m.conversation_id WHERE m.id = ? AND c.user_id = ?`,
			*messageID, userID).Scan(&owner); queryErr != nil {
			if errors.Is(queryErr, sql.ErrNoRows) {
				return Attachment{}, ErrAttachmentNotFound
			}
			return Attachment{}, fmt.Errorf("check attachment message: %w", queryErr)
		}
		if conversationID != "" && owner != conversationID {
			return Attachment{}, ErrInvalidInput
		}
		if conversationID == "" {
			conversationID = owner
		}
	}
	id, idErr := newAttachmentID()
	if idErr != nil {
		return Attachment{}, idErr
	}
	var msg any
	if messageID != nil {
		msg = *messageID
	}
	if _, insertErr := tx.ExecContext(ctx, `INSERT INTO agent_attachments
		(id, user_id, conversation_id, message_id, filename, mime, sha256, size, path, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, userID, nullableString(conversationID), msg, filename, mimeType, digest, len(data), relPath, now); insertErr != nil {
		return Attachment{}, fmt.Errorf("insert attachment: %w", insertErr)
	}
	if messageID != nil {
		if _, insertErr := tx.ExecContext(ctx, `INSERT INTO agent_message_attachments (message_id, attachment_id)
			VALUES (?, ?)`, *messageID, id); insertErr != nil {
			return Attachment{}, fmt.Errorf("reference attachment message: %w", insertErr)
		}
	}
	if commitErr := tx.Commit(); commitErr != nil {
		return Attachment{}, fmt.Errorf("commit attachment: %w", commitErr)
	}
	return Attachment{
		ID: id, UserID: userID, ConversationID: conversationID, MessageID: messageID,
		Filename: filename, MIME: mimeType, SHA256: digest, Size: int64(len(data)),
		Path: relPath, CreatedAt: now,
	}, nil
}

// ListLibrary returns undeleted attachments belonging to the user, newest first.
func (s *AttachmentStore) ListLibrary(ctx context.Context, userID int64) ([]Attachment, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id, COALESCE(conversation_id, ''), message_id,
		filename, mime, sha256, size, path, created_at, COALESCE(deleted_at, '')
		FROM agent_attachments WHERE user_id = ? AND deleted_at IS NULL ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list attachment library: %w", err)
	}
	defer rows.Close()
	var result []Attachment
	for rows.Next() {
		var a Attachment
		var messageID sql.NullInt64
		if err := rows.Scan(&a.ID, &a.UserID, &a.ConversationID, &messageID, &a.Filename, &a.MIME,
			&a.SHA256, &a.Size, &a.Path, &a.CreatedAt, &a.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan attachment: %w", err)
		}
		if messageID.Valid {
			a.MessageID = &messageID.Int64
		}
		result = append(result, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate attachment library: %w", err)
	}
	return result, nil
}

// DeleteFromLibrary hides an attachment; message-referenced files remain available to that message.
func (s *AttachmentStore) DeleteFromLibrary(ctx context.Context, userID int64, id string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin attachment deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var path string
	var referenced bool
	err = tx.QueryRowContext(ctx, `SELECT path, EXISTS (
		SELECT 1 FROM agent_message_attachments WHERE attachment_id = agent_attachments.id
	) OR message_id IS NOT NULL FROM agent_attachments
		WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, id, userID).Scan(&path, &referenced)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAttachmentNotFound
	}
	if err != nil {
		return fmt.Errorf("load attachment for deletion: %w", err)
	}
	if referenced {
		_, err = tx.ExecContext(ctx, `UPDATE agent_attachments SET deleted_at = ?
			WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, s.timestamp(), id, userID)
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM agent_attachments
			WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, id, userID)
	}
	if err != nil {
		return fmt.Errorf("delete attachment: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit attachment deletion: %w", err)
	}
	if !referenced {
		if err := s.removeIfUnreferenced(ctx, path); err != nil {
			return fmt.Errorf("remove attachment file: %w", err)
		}
	}
	return nil
}

// OpenAttachment opens a user-owned attachment, including a library-deleted one still tied to a message.
func (s *AttachmentStore) OpenAttachment(ctx context.Context, userID int64, id string) (Attachment, *os.File, error) {
	var a Attachment
	var messageID sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT id, user_id, COALESCE(conversation_id, ''), message_id,
		filename, mime, sha256, size, path, created_at, COALESCE(deleted_at, '')
		FROM agent_attachments WHERE id = ? AND user_id = ?
		AND (deleted_at IS NULL OR message_id IS NOT NULL OR EXISTS (
			SELECT 1 FROM agent_message_attachments WHERE attachment_id = agent_attachments.id
		))`, id, userID).Scan(
		&a.ID, &a.UserID, &a.ConversationID, &messageID, &a.Filename, &a.MIME, &a.SHA256,
		&a.Size, &a.Path, &a.CreatedAt, &a.DeletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, nil, ErrAttachmentNotFound
	}
	if err != nil {
		return Attachment{}, nil, fmt.Errorf("load attachment: %w", err)
	}
	if messageID.Valid {
		a.MessageID = &messageID.Int64
	}
	prefix := strconv.FormatInt(userID, 10) + "/"
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(a.Path)))
	if !strings.HasPrefix(clean, prefix) || strings.Contains(clean, "../") {
		return Attachment{}, nil, errors.New("invalid attachment path")
	}
	root, err := os.OpenRoot(filepath.Join(s.dataDir, "agent_files", strconv.FormatInt(userID, 10)))
	if err != nil {
		return Attachment{}, nil, fmt.Errorf("open attachment root: %w", err)
	}
	f, err := root.Open(strings.TrimPrefix(clean, prefix))
	closeErr := root.Close()
	if err != nil {
		return Attachment{}, nil, fmt.Errorf("open attachment file: %w", err)
	}
	if closeErr != nil {
		_ = f.Close()
		return Attachment{}, nil, fmt.Errorf("close attachment root: %w", closeErr)
	}
	return a, f, nil
}

func (s *AttachmentStore) removeIfUnreferenced(ctx context.Context, path string) error {
	var count int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_attachments WHERE path = ?`, path).Scan(&count); err != nil {
		return fmt.Errorf("count attachment references: %w", err)
	}
	if count != 0 {
		return nil
	}
	err := os.Remove(filepath.Join(s.dataDir, "agent_files", filepath.FromSlash(path)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove attachment file: %w", err)
	}
	return nil
}

func (s *AttachmentStore) timestamp() string {
	if s.now != nil {
		return s.now().UTC().Format(timestampLayout)
	}
	return time.Now().UTC().Format(timestampLayout)
}

func attachmentType(ext string) (int, string, bool) {
	switch ext {
	case ".jpg", ".jpeg":
		return maxImageAttachment, "image/jpeg", false
	case ".png":
		return maxImageAttachment, "image/png", false
	case ".webp":
		return maxImageAttachment, "image/webp", false
	case ".pdf":
		return maxPDFIfAttachment, "application/pdf", false
	case ".txt":
		return maxTextAttachment, "text/plain", true
	case ".csv":
		return maxTextAttachment, "text/csv", true
	case ".md":
		return maxTextAttachment, "text/markdown", true
	default:
		return 0, "", false
	}
}

func detectAttachmentMIME(data []byte, ext string) string {
	if ext == ".webp" && len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	detected := http.DetectContentType(data[:min(len(data), 512)])
	mediaType, _, err := mime.ParseMediaType(detected)
	if err != nil {
		return detected
	}
	return mediaType
}

func writeAttachment(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".attachment-*")
	if err != nil {
		return fmt.Errorf("create attachment file: %w", err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set attachment permissions: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write attachment: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync attachment: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close attachment: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("finalize attachment: %w", err)
	}
	return nil
}

func newAttachmentID() (string, error) {
	id, err := randomID()
	if err != nil {
		return "", fmt.Errorf("generate attachment ID: %w", err)
	}
	return id, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
