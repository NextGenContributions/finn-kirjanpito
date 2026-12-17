// Package files handles authenticated, content-sniffed receipt/voucher storage under DATA_DIR/files.
package files

import (
	"context"
	"crypto/rand"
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
	ErrDuplicate   = errors.New("this file is already registered; use a different file or give a reason for sharing it across entries")
	ErrIntegrity   = errors.New("supporting file missing or changed; check the original and restore from backup")
)

// Upload is an original file, before content checks.
type Upload struct {
	Filename string
	Reader   io.Reader
	// ExpectedSHA256 is supplied when copying an already registered chat attachment.
	ExpectedSHA256       string
	SharedDocumentReason string
}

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
	return s.saveFile(r, origFilename, year, maxBytes, false, false, nil)
}

// SaveStatement stores a CSV already validated by the bank importer. The
// caller registers its metadata in a transaction before the file is published.
func (s *Store) SaveStatement(r io.Reader, filename string, year int, maxBytes int64, register func(Meta) error) (Meta, error) {
	return s.saveFile(r, filename, year, maxBytes, true, false, register)
}

func (s *Store) saveFile(r io.Reader, origFilename string, year int, maxBytes int64, statement, uniquePath bool, register func(Meta) error) (Meta, error) {
	if maxBytes <= 0 || maxBytes > MaxFileSize {
		maxBytes = MaxFileSize
	}
	baseName := filepath.Base(strings.TrimSpace(origFilename))
	if baseName == "" || baseName == "." || baseName == string(filepath.Separator) {
		return Meta{}, ErrUnsupportedType
	}
	ext := strings.ToLower(filepath.Ext(baseName))
	if !statement && ext != ".pdf" && ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
		return Meta{}, ErrUnsupportedType
	}

	if year < 1970 || year > 2200 {
		year = time.Now().UTC().Year()
	}
	yearDir := fmt.Sprintf("%04d", year)
	root, err := os.OpenRoot(filepath.Dir(s.rootDir))
	if err != nil {
		return Meta{}, err
	}
	defer root.Close()
	destDir := filepath.Join("files", yearDir)
	if mkdirErr := root.MkdirAll(destDir, 0o750); mkdirErr != nil {
		return Meta{}, fmt.Errorf("create files dir: %w", mkdirErr)
	}

	tmpPath := filepath.Join(destDir, "upload-"+rand.Text())
	tmp, err := root.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Meta{}, fmt.Errorf("create temp file: %w", err)
	}
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = root.Remove(tmpPath)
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
	if statement {
		ext, mimeType = ".csv", "text/csv"
	} else if !mimeMatchesExt(mimeType, ext) {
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
	if uniquePath {
		// Rolling back one voucher must never delete another voucher's original.
		finalName = sumHex + "-" + rand.Text() + ext
	}
	finalPath := filepath.Join(destDir, finalName)
	meta := Meta{
		Filename: baseName,
		MIME:     mimeType,
		SHA256:   sumHex,
		Size:     totalSize,
		RelPath:  filepath.ToSlash(filepath.Join(yearDir, finalName)),
	}
	if register != nil {
		if err := register(meta); err != nil {
			return Meta{}, err
		}
	}
	if renameErr := root.Rename(tmpPath, finalPath); renameErr != nil {
		return Meta{}, fmt.Errorf("finalize file: %w", renameErr)
	}
	cleanup = false
	return meta, nil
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
	if _, err := s.ResolvePath(relPath); err != nil {
		return nil, err
	}
	f, err := os.OpenInRoot(filepath.Dir(s.rootDir), filepath.Join("files", relPath))
	if err != nil {
		return nil, fmt.Errorf("open stored file: %w", err)
	}
	return f, nil
}

// Check re-reads the original, not just its metadata, at review and posting.
func (s *Store) Check(v Voucher) error {
	if !mimeMatchesExt(v.MIME, strings.ToLower(filepath.Ext(v.Filename))) {
		return ErrIntegrity
	}
	f, err := s.OpenVerified(v.Path, v.SHA256, v.Size)
	if err != nil {
		return err
	}
	return f.Close()
}

// OpenVerified checks size and hash before returning an original for download.
func (s *Store) OpenVerified(path, hash string, size int64) (*os.File, error) {
	if s == nil || size <= 0 || size > MaxFileSize {
		return nil, ErrIntegrity
	}
	f, err := s.Open(path)
	if err != nil {
		return nil, ErrIntegrity
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxFileSize+1))
	if err != nil || n != size || hex.EncodeToString(h.Sum(nil)) != hash {
		_ = f.Close()
		return nil, ErrIntegrity
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, ErrIntegrity
	}
	return f, nil
}

// DiscardUncommitted removes only a newly registered file before its transaction rolls back.
func (s *Store) DiscardUncommitted(v Voucher) error {
	root, err := os.OpenRoot(filepath.Dir(s.rootDir))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(filepath.Join("files", v.Path))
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
	return SaveVoucherUpload(ctx, db, store, journalEntryID, userID, Upload{Filename: filename, Reader: r}, year)
}

func SaveVoucherUpload(ctx context.Context, db *sql.DB, store *Store, journalEntryID, userID *int64, upload Upload, year int) (Voucher, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Voucher{}, err
	}
	defer tx.Rollback()
	v, err := SaveVoucherTx(ctx, tx, store, journalEntryID, userID, upload, year)
	if err != nil {
		return Voucher{}, err
	}
	if err := tx.Commit(); err != nil {
		return Voucher{}, errors.Join(err, store.DiscardUncommitted(v))
	}
	return v, nil
}

// SaveVoucherTx checks active uses of the hash before publishing a new original.
func SaveVoucherTx(ctx context.Context, tx *sql.Tx, store *Store, journalEntryID, userID *int64, upload Upload, year int) (Voucher, error) {
	if store == nil || upload.Reader == nil {
		return Voucher{}, ErrEmptyFile
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var id int64
	reason := strings.TrimSpace(upload.SharedDocumentReason)
	meta, err := store.saveFile(upload.Reader, upload.Filename, year, MaxFileSize, false, true, func(meta Meta) error {
		if upload.ExpectedSHA256 != "" && meta.SHA256 != upload.ExpectedSHA256 {
			return ErrIntegrity
		}
		var duplicate, sameEntry bool
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) > 0, COALESCE(MAX(v.journal_entry_id = ?1), 0)
			FROM vouchers v LEFT JOIN purchase_documents p ON p.voucher_id = v.id
			WHERE v.sha256 = ?2 AND p.removed_at IS NULL`, journalEntryID, meta.SHA256).Scan(&duplicate, &sameEntry); err != nil {
			return err
		}
		if sameEntry || (duplicate && reason == "") {
			return ErrDuplicate
		}
		res, err := tx.ExecContext(
			ctx,
			`INSERT INTO vouchers (journal_entry_id, filename, mime, sha256, size, path, uploaded_by, uploaded_at, shared_document_reason)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			journalEntryID, meta.Filename, meta.MIME, meta.SHA256, meta.Size, meta.RelPath, userID, now, reason,
		)
		if err != nil {
			return fmt.Errorf("insert voucher: %w", err)
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return Voucher{}, err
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
