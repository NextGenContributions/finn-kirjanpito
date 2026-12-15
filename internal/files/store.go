// Package files handles authenticated, content-sniffed receipt/voucher storage under DATA_DIR/files.
package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaxFileSize is the hard 10 MB limit for uploaded receipts/vouchers.
const MaxFileSize int64 = 10 << 20

var (
	// ErrFileTooLarge indicates an upload exceeding MaxFileSize.
	ErrFileTooLarge = errors.New("file exceeds 10 MB limit")
	// ErrEmptyFile indicates a zero-byte upload.
	ErrEmptyFile = errors.New("file is empty")
	// ErrUnsupportedType indicates an extension or sniffed MIME type outside pdf/jpg/jpeg/png.
	ErrUnsupportedType = errors.New("unsupported file type; allowed: pdf, jpg, jpeg, png")
	// ErrInvalidPath indicates a path traversal or invalid relative path.
	ErrInvalidPath = errors.New("invalid file path")
)

// Meta describes a stored file on disk.
type Meta struct {
	Filename string
	MIME     string
	SHA256   string
	Size     int64
	RelPath  string
}

// Voucher represents a row in the vouchers table.
type Voucher struct {
	ID             int64
	JournalEntryID *int64
	Filename       string
	MIME           string
	SHA256         string
	Size           int64
	Path           string
	UploadedBy     *int64
	UploadedAt     string
}

// Store manages content-addressed file storage inside DATA_DIR/files.
type Store struct {
	rootDir string
}

// NewStore returns a Store rooted at filepath.Join(dataDir, "files").
func NewStore(dataDir string) *Store {
	return &Store{rootDir: filepath.Join(dataDir, "files")}
}

// Save validates, sniffs MIME type, hashes via SHA-256, and atomically writes the upload
// to DATA_DIR/files/<year>/<sha256>.<ext>.
func (s *Store) Save(r io.Reader, origFilename string, year int, maxBytes int64) (Meta, error) {
	if maxBytes <= 0 || maxBytes > MaxFileSize {
		maxBytes = MaxFileSize
	}
	baseName := filepath.Base(strings.TrimSpace(origFilename))
	if baseName == "" || baseName == "." || baseName == string(filepath.Separator) {
		return Meta{}, ErrUnsupportedType
	}
	ext := strings.ToLower(filepath.Ext(baseName))
	if ext != ".pdf" && ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
		return Meta{}, ErrUnsupportedType
	}

	if year < 1970 || year > 2200 {
		year = time.Now().UTC().Year()
	}
	yearDir := fmt.Sprintf("%04d", year)
	destDir := filepath.Join(s.rootDir, yearDir)
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return Meta{}, fmt.Errorf("create files dir: %w", err)
	}

	tmp, err := os.CreateTemp(destDir, "upload-*")
	if err != nil {
		return Meta{}, fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	// Sniff first 512 bytes from the stream and read up to maxBytes+1 to detect oversize uploads.
	limited := io.LimitReader(r, maxBytes+1)
	head := make([]byte, 512)
	nHead, err := io.ReadFull(limited, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return Meta{}, fmt.Errorf("read upload header: %w", err)
	}
	if nHead == 0 {
		return Meta{}, ErrEmptyFile
	}
	head = head[:nHead]

	mimeType := http.DetectContentType(head)
	if !mimeMatchesExt(mimeType, ext) {
		return Meta{}, ErrUnsupportedType
	}

	hasher := sha256.New()
	if _, writeErr := hasher.Write(head); writeErr != nil {
		return Meta{}, fmt.Errorf("hash header: %w", writeErr)
	}
	if _, writeErr := tmp.Write(head); writeErr != nil {
		return Meta{}, fmt.Errorf("write header: %w", writeErr)
	}

	nRest, err := io.Copy(io.MultiWriter(tmp, hasher), limited)
	if err != nil {
		return Meta{}, fmt.Errorf("write upload body: %w", err)
	}
	totalSize := int64(nHead) + nRest
	if totalSize > maxBytes {
		return Meta{}, ErrFileTooLarge
	}

	if syncErr := tmp.Sync(); syncErr != nil {
		return Meta{}, fmt.Errorf("sync upload: %w", syncErr)
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return Meta{}, fmt.Errorf("close upload: %w", closeErr)
	}

	sumHex := hex.EncodeToString(hasher.Sum(nil))
	finalName := sumHex + ext
	finalPath := filepath.Join(destDir, finalName)
	if renameErr := os.Rename(tmpPath, finalPath); renameErr != nil {
		return Meta{}, fmt.Errorf("finalize file: %w", renameErr)
	}
	cleanup = false

	return Meta{
		Filename: baseName,
		MIME:     mimeType,
		SHA256:   sumHex,
		Size:     totalSize,
		RelPath:  filepath.ToSlash(filepath.Join(yearDir, finalName)),
	}, nil
}

// ResolvePath converts a stored relative path into an absolute filesystem path after
// verifying it stays strictly inside DATA_DIR/files.
func (s *Store) ResolvePath(relPath string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(strings.TrimSpace(relPath)))
	if cleaned == "." || cleaned == "" || filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", ErrInvalidPath
	}
	rootAbs, err := filepath.Abs(s.rootDir)
	if err != nil {
		return "", fmt.Errorf("resolve root: %w", err)
	}
	targetAbs, err := filepath.Abs(filepath.Join(rootAbs, cleaned))
	if err != nil {
		return "", ErrInvalidPath
	}
	if targetAbs != rootAbs && !strings.HasPrefix(targetAbs, rootAbs+string(filepath.Separator)) {
		return "", ErrInvalidPath
	}
	return targetAbs, nil
}

// Open opens a previously stored file by its relative path.
func (s *Store) Open(relPath string) (*os.File, error) {
	absPath, err := s.ResolvePath(relPath)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("open stored file: %w", err)
	}
	return f, nil
}

// SaveVoucher saves the uploaded file to disk and inserts a row into the vouchers table.
func SaveVoucher(
	ctx context.Context,
	db *sql.DB,
	store *Store,
	journalEntryID *int64,
	userID *int64,
	r io.Reader,
	filename string,
	year int,
) (Voucher, error) {
	meta, err := store.Save(r, filename, year, MaxFileSize)
	if err != nil {
		return Voucher{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := db.ExecContext(
		ctx,
		`INSERT INTO vouchers (journal_entry_id, filename, mime, sha256, size, path, uploaded_by, uploaded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		journalEntryID, meta.Filename, meta.MIME, meta.SHA256, meta.Size, meta.RelPath, userID, now,
	)
	if err != nil {
		return Voucher{}, fmt.Errorf("insert voucher: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Voucher{}, fmt.Errorf("voucher last insert id: %w", err)
	}
	return Voucher{
		ID:             id,
		JournalEntryID: journalEntryID,
		Filename:       meta.Filename,
		MIME:           meta.MIME,
		SHA256:         meta.SHA256,
		Size:           meta.Size,
		Path:           meta.RelPath,
		UploadedBy:     userID,
		UploadedAt:     now,
	}, nil
}

// GetVoucher loads a voucher record by ID.
func GetVoucher(ctx context.Context, db *sql.DB, id int64) (Voucher, error) {
	var v Voucher
	var entryID sql.NullInt64
	var uploadedBy sql.NullInt64
	err := db.QueryRowContext(
		ctx,
		`SELECT id, journal_entry_id, filename, mime, sha256, size, path, uploaded_by, uploaded_at
		 FROM vouchers WHERE id = ?`,
		id,
	).Scan(&v.ID, &entryID, &v.Filename, &v.MIME, &v.SHA256, &v.Size, &v.Path, &uploadedBy, &v.UploadedAt)
	if err != nil {
		return Voucher{}, err
	}
	if entryID.Valid {
		v.JournalEntryID = &entryID.Int64
	}
	if uploadedBy.Valid {
		v.UploadedBy = &uploadedBy.Int64
	}
	return v, nil
}

// ListVouchersByEntry returns all vouchers attached to a journal entry.
func ListVouchersByEntry(ctx context.Context, db *sql.DB, entryID int64) ([]Voucher, error) {
	rows, err := db.QueryContext(
		ctx,
		`SELECT id, journal_entry_id, filename, mime, sha256, size, path, uploaded_by, uploaded_at
		 FROM vouchers WHERE journal_entry_id = ? ORDER BY id ASC`,
		entryID,
	)
	if err != nil {
		return nil, fmt.Errorf("query vouchers: %w", err)
	}
	defer rows.Close()

	var out []Voucher
	for rows.Next() {
		var v Voucher
		var jeID sql.NullInt64
		var upBy sql.NullInt64
		if scanErr := rows.Scan(&v.ID, &jeID, &v.Filename, &v.MIME, &v.SHA256, &v.Size, &v.Path, &upBy, &v.UploadedAt); scanErr != nil {
			return nil, fmt.Errorf("scan voucher: %w", scanErr)
		}
		if jeID.Valid {
			v.JournalEntryID = &jeID.Int64
		}
		if upBy.Valid {
			v.UploadedBy = &upBy.Int64
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate vouchers: %w", err)
	}
	return out, nil
}

func mimeMatchesExt(mimeType, ext string) bool {
	switch ext {
	case ".pdf":
		return mimeType == "application/pdf"
	case ".jpg", ".jpeg":
		return mimeType == "image/jpeg"
	case ".png":
		return mimeType == "image/png"
	default:
		return false
	}
}
