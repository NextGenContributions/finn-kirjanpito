package reports

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

var (
	// ErrArchiveNotFound is returned for an unknown or already deleted archive.
	ErrArchiveNotFound = errors.New("archive not found or already deleted")
	// ErrArchiveDeleteReason requires a reason for deleting an archive.
	ErrArchiveDeleteReason = errors.New("give a reason for deleting the archive")
	// ErrArchiveAdminOnly restricts archive deletion to administrators.
	ErrArchiveAdminOnly = errors.New("only an administrator can delete an archive")
	// ErrArchiveChanged means the stored ZIP no longer matches its record.
	ErrArchiveChanged = errors.New("stored archive is missing or changed; verify it and restore it from a backup")
)

// YearArchiveRecord is a row of year_archives.
type YearArchiveRecord struct {
	ID              int64
	Year            int
	StartDate       string
	EndDate         string
	FormatVersion   int
	Filename        string
	Path            string
	SizeBytes       int64
	SHA256          string
	ArchiveChecksum string
	Counts          map[string]YearArchiveCount
	Warnings        []string
	CreatedBy       *int64
	CreatedByName   string
	CreatedAt       string
	DeletedAt       string
	DeletedByName   string
	DeleteReason    string
}

// Deleted reports whether the archive file was deleted.
func (r YearArchiveRecord) Deleted() bool { return r.DeletedAt != "" }

// ArchivesDir is DATA_DIR/archives, where year archives are stored.
func ArchivesDir(dataDir string) string { return filepath.Join(dataDir, "archives") }

// CreateYearArchive writes the archive of a financial year to
// DATA_DIR/archives/<year>/ and records it with an audit entry.
func CreateYearArchive(ctx context.Context, db *sql.DB, store *files.Store, dataDir string, year int, userID *int64, now time.Time) (YearArchiveRecord, error) {
	if year < 1990 || year > 2200 {
		return YearArchiveRecord{}, ErrArchiveYear
	}
	yearDir := filepath.Join(ArchivesDir(dataDir), strconv.Itoa(year))
	if err := os.MkdirAll(yearDir, 0o750); err != nil {
		return YearArchiveRecord{}, fmt.Errorf("create archive dir: %w", err)
	}
	tmp, err := os.CreateTemp(yearDir, ".archive-*")
	if err != nil {
		return YearArchiveRecord{}, fmt.Errorf("stage archive: %w", err)
	}
	tmpName := tmp.Name()
	published := false
	defer func() {
		_ = tmp.Close()
		if !published {
			_ = os.Remove(tmpName)
		}
	}()
	res, err := WriteYearArchive(ctx, db, store, tmp, year, now)
	if err != nil {
		return YearArchiveRecord{}, err
	}
	if err = tmp.Sync(); err != nil {
		return YearArchiveRecord{}, fmt.Errorf("sync archive: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return YearArchiveRecord{}, fmt.Errorf("close archive: %w", err)
	}
	filename := fmt.Sprintf("year-archive-%d-%s-%s.zip", year, now.UTC().Format("20060102T150405Z"), res.Manifest.ArchiveChecksum[:12])
	rel := strconv.Itoa(year) + "/" + filename
	final := filepath.Join(yearDir, filename)
	if _, statErr := os.Stat(final); statErr == nil {
		return YearArchiveRecord{}, fmt.Errorf("archive %s already exists; try again", filename)
	}
	counts, err := json.Marshal(res.Manifest.Counts)
	if err != nil {
		return YearArchiveRecord{}, err
	}
	warnings, err := json.Marshal(res.Manifest.Warnings)
	if err != nil {
		return YearArchiveRecord{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return YearArchiveRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()
	fy := res.Manifest.FinancialYear
	result, err := tx.ExecContext(ctx, `INSERT INTO year_archives
		(fy_year, start_date, end_date, format_version, filename, path, size_bytes, sha256, archive_checksum, counts_json, warnings_json, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		year, fy.StartDate, fy.EndDate, res.Manifest.FormatVersion, filename, rel, res.Size, res.SHA256, res.Manifest.ArchiveChecksum,
		string(counts), string(warnings), userID, now.UTC().Format(time.RFC3339))
	if err != nil {
		return YearArchiveRecord{}, fmt.Errorf("record archive: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return YearArchiveRecord{}, err
	}
	detail := fmt.Sprintf("FY %d (%s – %s): %s, %d bytes, sha256 %s, archive checksum %s, %d warning(s)",
		year, fy.StartDate, fy.EndDate, filename, res.Size, res.SHA256, res.Manifest.ArchiveChecksum, len(res.Manifest.Warnings))
	if err := ledger.WriteAudit(ctx, tx, userID, "year_archive_created", "year_archives", &id, detail); err != nil {
		return YearArchiveRecord{}, err
	}
	if err := os.Rename(tmpName, final); err != nil {
		return YearArchiveRecord{}, fmt.Errorf("publish archive: %w", err)
	}
	if err := tx.Commit(); err != nil {
		_ = os.Remove(final)
		return YearArchiveRecord{}, fmt.Errorf("commit archive record: %w", err)
	}
	published = true
	return GetYearArchive(ctx, db, id)
}

const yearArchiveSelect = `SELECT a.id, a.fy_year, a.start_date, a.end_date, a.format_version, a.filename, a.path, a.size_bytes, a.sha256,
	a.archive_checksum, a.counts_json, a.warnings_json, a.created_by, COALESCE(c.name, ''), a.created_at,
	COALESCE(a.deleted_at, ''), COALESCE(d.name, ''), a.delete_reason
	FROM year_archives a LEFT JOIN users c ON c.id = a.created_by LEFT JOIN users d ON d.id = a.deleted_by`

func scanYearArchive(scan func(...any) error) (YearArchiveRecord, error) {
	var r YearArchiveRecord
	var counts, warnings string
	var createdBy sql.NullInt64
	if err := scan(&r.ID, &r.Year, &r.StartDate, &r.EndDate, &r.FormatVersion, &r.Filename, &r.Path, &r.SizeBytes, &r.SHA256,
		&r.ArchiveChecksum, &counts, &warnings, &createdBy, &r.CreatedByName, &r.CreatedAt, &r.DeletedAt, &r.DeletedByName, &r.DeleteReason); err != nil {
		return r, err
	}
	if createdBy.Valid {
		r.CreatedBy = &createdBy.Int64
	}
	if err := json.Unmarshal([]byte(counts), &r.Counts); err != nil {
		return r, fmt.Errorf("decode archive counts: %w", err)
	}
	if err := json.Unmarshal([]byte(warnings), &r.Warnings); err != nil {
		return r, fmt.Errorf("decode archive warnings: %w", err)
	}
	return r, nil
}

// ListYearArchives lists archive records of a financial year (all years
// when year is 0), newest first, including deleted ones.
func ListYearArchives(ctx context.Context, q ledger.Querier, year int) ([]YearArchiveRecord, error) {
	rows, err := q.QueryContext(ctx, yearArchiveSelect+` WHERE ?1 = 0 OR a.fy_year = ?1 ORDER BY a.fy_year DESC, a.id DESC`, year)
	if err != nil {
		return nil, fmt.Errorf("list archives: %w", err)
	}
	defer rows.Close()
	var out []YearArchiveRecord
	for rows.Next() {
		r, err := scanYearArchive(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetYearArchive loads one archive record.
func GetYearArchive(ctx context.Context, q ledger.Querier, id int64) (YearArchiveRecord, error) {
	r, err := scanYearArchive(q.QueryRowContext(ctx, yearArchiveSelect+` WHERE a.id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrArchiveNotFound
	}
	return r, err
}

func openStoredArchive(dataDir string, r YearArchiveRecord) (*os.File, error) {
	if r.Deleted() {
		return nil, ErrArchiveNotFound
	}
	return os.OpenInRoot(ArchivesDir(dataDir), filepath.FromSlash(r.Path))
}

// OpenYearArchive opens a stored archive for download after checking that
// its bytes still match the recorded size and SHA-256.
func OpenYearArchive(dataDir string, r YearArchiveRecord) (*os.File, error) {
	f, err := openStoredArchive(dataDir, r)
	if errors.Is(err, ErrArchiveNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, ErrArchiveChanged
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil || n != r.SizeBytes || hex.EncodeToString(h.Sum(nil)) != r.SHA256 {
		_ = f.Close()
		return nil, ErrArchiveChanged
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// VerifyStoredYearArchive verifies a stored archive against its manifest
// and against the independently recorded checksum and file hash.
func VerifyStoredYearArchive(dataDir string, r YearArchiveRecord) (ArchiveReport, error) {
	f, err := openStoredArchive(dataDir, r)
	if errors.Is(err, ErrArchiveNotFound) {
		return ArchiveReport{}, err
	}
	if err != nil {
		var report ArchiveReport
		report.add(ArchiveProblemMissing, r.Filename, "stored archive file is missing")
		return report, nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ArchiveReport{}, err
	}
	report := VerifyYearArchive(f, info.Size())
	CompareArchiveRecord(&report, r)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ArchiveReport{}, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ArchiveReport{}, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != r.SHA256 {
		report.add(ArchiveProblemStoredBytes, r.Filename, "SHA-256 of the stored ZIP is %s, recorded %s", got, r.SHA256)
	}
	return report, nil
}

// CompareArchiveRecord adds a problem when a verified archive's checksum
// differs from the independently recorded one.
func CompareArchiveRecord(report *ArchiveReport, r YearArchiveRecord) {
	if report.ArchiveChecksum != r.ArchiveChecksum {
		report.add(ArchiveProblemStoredSum, archiveManifestName, "archive checksum %s differs from the recorded checksum %s",
			report.ArchiveChecksum, r.ArchiveChecksum)
	}
}

// FindYearArchiveByChecksum returns the record with the given archive checksum.
func FindYearArchiveByChecksum(ctx context.Context, q ledger.Querier, checksum string) (YearArchiveRecord, bool, error) {
	r, err := scanYearArchive(q.QueryRowContext(ctx, yearArchiveSelect+` WHERE a.archive_checksum = ? ORDER BY a.id DESC LIMIT 1`, checksum).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

// DeleteYearArchive removes a stored archive file. Only administrators may
// delete, a reason is required, and the record is kept with who, when and why.
func DeleteYearArchive(ctx context.Context, db *sql.DB, dataDir string, id int64, userID *int64, reason string, now time.Time) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ErrArchiveDeleteReason
	}
	if userID == nil {
		return ErrArchiveAdminOnly
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var role string
	if err = tx.QueryRowContext(ctx, `SELECT role FROM users WHERE id = ?`, *userID).Scan(&role); err != nil || role != "admin" {
		return ErrArchiveAdminOnly
	}
	r, err := GetYearArchive(ctx, tx, id)
	if err != nil {
		return err
	}
	if r.Deleted() {
		return ErrArchiveNotFound
	}
	if _, err = tx.ExecContext(ctx, `UPDATE year_archives SET deleted_at = ?, deleted_by = ?, delete_reason = ? WHERE id = ? AND deleted_at IS NULL`,
		now.UTC().Format(time.RFC3339), *userID, reason, id); err != nil {
		return fmt.Errorf("delete archive: %w", err)
	}
	detail := fmt.Sprintf("FY %d: %s, archive checksum %s. Reason: %s", r.Year, r.Filename, r.ArchiveChecksum, reason)
	retention := ComputeRetentionDates(r.Year, fyStartMonthFromBounds(r.StartDate))
	if today := now.UTC().Format(time.DateOnly); today <= retention.StatementsDeletableDate {
		detail += fmt.Sprintf(" (within the statutory retention period: statements until %s, vouchers until %s)",
			retention.StatementsDeletableDate, retention.VouchersDeletableAfter)
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "year_archive_deleted", "year_archives", &id, detail); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	root, err := os.OpenRoot(ArchivesDir(dataDir))
	if err == nil {
		err = root.Remove(filepath.FromSlash(r.Path))
		_ = root.Close()
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("archive record deleted but the file could not be removed: %w", err)
	}
	return nil
}

func fyStartMonthFromBounds(startDate string) int {
	t, err := time.Parse(time.DateOnly, startDate)
	if err != nil {
		return 1
	}
	return int(t.Month())
}
