package bank

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"path"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
)

const MaxStatementSize = 5 << 20

var (
	ErrStatementSize        = errors.New("statement exceeds 5 MB limit")
	ErrTITOUnsupported      = errors.New("TITO statements are not yet supported; export CSV instead")
	ErrCAMTUnsupported      = errors.New("camt.053 XML statements are not yet supported; export CSV instead")
	ErrStatementMetadata    = errors.New("provide a valid IBAN, statement dates and opening and closing balances")
	ErrDuplicateStatement   = errors.New("this statement file was already imported, including removed batches")
	ErrStatementOverlap     = errors.New("statement period overlaps an active import for this IBAN")
	ErrStatementReplacement = errors.New("only fully covered batches without linked journal entries can be replaced")
	ErrStatementStale       = errors.New("the statement or import context changed; preview again")
	ErrBatchPosted          = errors.New("undo linked payments and journal entries before removing the batch")
	ErrStatementNotFound    = errors.New("bank statement not found")
	ErrStatementReason      = errors.New("provide a reason of 1–500 characters")
	ErrStatementProfile     = errors.New("CSV profile not found for this IBAN or invalid name")
	ErrStatementTotals      = errors.New("statement balance or movements exceed the supported amount")
)

type StatementInput struct {
	Filename    string     `json:"filename"`
	IBAN        string     `json:"iban"`
	PeriodStart string     `json:"period_start"`
	PeriodEnd   string     `json:"period_end"`
	Opening     *int64     `json:"statement_opening_cents"`
	Closing     *int64     `json:"statement_closing_cents"`
	ProfileName string     `json:"profile_name"`
	SaveProfile string     `json:"save_profile"`
	Format      *CSVFormat `json:"csv_format"`
}

type SkippedRow struct {
	Line  int    `json:"line"`
	Error string `json:"error"`
}

type StatementPreview struct {
	Input                 StatementInput
	Parsed                ParseResult
	SHA256                string
	Digest                string
	Skipped               []SkippedRow
	DuplicateID           int64
	OverlapIDs            []int64
	CanReplace            bool
	MovementCents         int64
	SourceDifferenceCents int64
}

func sourceHash(raw []byte) string {
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func checkStatementType(filename string, raw []byte) error {
	prefix := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	switch strings.ToLower(path.Ext(filename)) {
	case ".tito":
		return ErrTITOUnsupported
	case ".xml", ".camt":
		return ErrCAMTUnsupported
	}
	switch {
	case bytes.HasPrefix(prefix, []byte("<")):
		return ErrCAMTUnsupported
	case bytes.HasPrefix(prefix, []byte("T00")), bytes.HasPrefix(prefix, []byte("T01")),
		bytes.HasPrefix(prefix, []byte("T10")), bytes.HasPrefix(prefix, []byte("T11")):
		return ErrTITOUnsupported
	default:
		return nil
	}
}

func PreviewStatement(ctx context.Context, q ledger.Querier, raw []byte, in StatementInput) (StatementPreview, error) {
	p := StatementPreview{Input: in}
	if len(raw) > MaxStatementSize {
		return p, ErrStatementSize
	}
	p.Input.Filename = path.Base(strings.TrimSpace(strings.ReplaceAll(in.Filename, `\`, "/")))
	if p.Input.Filename == "." {
		p.Input.Filename = "statement.csv"
	}
	if err := checkStatementType(p.Input.Filename, raw); err != nil {
		return p, err
	}
	iban, err := payment.NormalizeIBAN(in.IBAN)
	if err != nil || !validPeriod(in.PeriodStart, in.PeriodEnd) || in.Opening == nil || in.Closing == nil ||
		p.Input.Filename == "/" || strings.ContainsAny(p.Input.Filename, "\x00\r\n") {
		return p, ErrStatementMetadata
	}
	p.Input.IBAN = iban
	p.Input.ProfileName, p.Input.SaveProfile = strings.TrimSpace(in.ProfileName), strings.TrimSpace(in.SaveProfile)
	if len(p.Input.ProfileName) > 100 || len(p.Input.SaveProfile) > 100 {
		return p, ErrStatementProfile
	}
	format := in.Format
	if format == nil && p.Input.ProfileName != "" {
		format, err = loadCSVProfile(ctx, q, iban, p.Input.ProfileName)
		if err != nil {
			return p, err
		}
	}
	p.Parsed, err = parseCSV(raw, format)
	if err != nil {
		return p, err
	}
	var movement big.Int
	p.Parsed.ValidRows = p.Parsed.ValidRows[:0]
	p.Parsed.ErrorCount = 0
	for i := range p.Parsed.Rows {
		row := &p.Parsed.Rows[i]
		if row.Error == "" && (row.Date < in.PeriodStart || row.Date > in.PeriodEnd) {
			row.Error = "date is outside the statement period"
		}
		if row.Error != "" {
			p.Skipped = append(p.Skipped, SkippedRow{row.RowNum, row.Error})
			p.Parsed.ErrorCount++
			continue
		}
		p.Parsed.ValidRows = append(p.Parsed.ValidRows, *row)
		movement.Add(&movement, big.NewInt(row.AmountCents))
	}
	difference := new(big.Int).Add(&movement, big.NewInt(*in.Opening))
	difference.Sub(difference, big.NewInt(*in.Closing))
	if !movement.IsInt64() || !difference.IsInt64() {
		return p, ErrStatementTotals
	}
	p.MovementCents, p.SourceDifferenceCents = movement.Int64(), difference.Int64()
	p.SHA256 = sourceHash(raw)
	err = q.QueryRowContext(ctx, `SELECT id FROM bank_imports WHERE sha256 = ?`, p.SHA256).Scan(&p.DuplicateID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p, fmt.Errorf("check statement hash: %w", err)
	}
	p.OverlapIDs, p.CanReplace, err = findOverlaps(ctx, q, p.Input)
	if err != nil {
		return p, err
	}
	var company string
	if scanErr := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT business_id FROM company WHERE id = 1), '')`).Scan(&company); scanErr != nil {
		return p, fmt.Errorf("load statement company: %w", scanErr)
	}
	canonical := p.Input
	canonical.Format = &p.Parsed.Format
	digest, err := json.Marshal(struct {
		Version  int
		Company  string
		Hash     string
		Input    StatementInput
		Overlaps []int64
	}{1, company, p.SHA256, canonical, p.OverlapIDs})
	if err != nil {
		return p, fmt.Errorf("encode statement digest: %w", err)
	}
	p.Digest = sourceHash(digest)
	return p, nil
}

func validPeriod(start, end string) bool {
	s, se := time.Parse(time.DateOnly, start)
	e, ee := time.Parse(time.DateOnly, end)
	return se == nil && ee == nil && s.Format(time.DateOnly) == start && e.Format(time.DateOnly) == end && !s.After(e)
}

func loadCSVProfile(ctx context.Context, q ledger.Querier, iban, name string) (*CSVFormat, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT format FROM bank_csv_profiles WHERE iban = ? AND name = ?`, iban, name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrStatementProfile
	}
	if err != nil {
		return nil, fmt.Errorf("load bank CSV profile: %w", err)
	}
	var format CSVFormat
	if err := json.Unmarshal([]byte(raw), &format); err != nil {
		return nil, fmt.Errorf("decode bank CSV profile: %w", err)
	}
	return &format, nil
}

type ProfileName struct {
	IBAN string `json:"iban"`
	Name string `json:"name"`
}

func ListCSVProfiles(ctx context.Context, q ledger.Querier) ([]ProfileName, error) {
	rows, err := q.QueryContext(ctx, `SELECT iban, name FROM bank_csv_profiles ORDER BY iban, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var profiles []ProfileName
	for rows.Next() {
		var profile ProfileName
		if err := rows.Scan(&profile.IBAN, &profile.Name); err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	return profiles, rows.Err()
}

func findOverlaps(ctx context.Context, q ledger.Querier, in StatementInput) ([]int64, bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT i.id, i.period_start, i.period_end,
		EXISTS(SELECT 1 FROM bank_transactions t WHERE t.import_id = i.id AND t.journal_entry_id IS NOT NULL)
		FROM bank_imports i WHERE i.iban = ? AND i.deleted_at IS NULL
			AND i.period_start <= ? AND i.period_end >= ? ORDER BY i.id`, in.IBAN, in.PeriodEnd, in.PeriodStart)
	if err != nil {
		return nil, false, fmt.Errorf("check statement overlap: %w", err)
	}
	defer rows.Close()
	var ids []int64
	canReplace := true
	for rows.Next() {
		var id int64
		var start, end string
		var posted bool
		if err := rows.Scan(&id, &start, &end, &posted); err != nil {
			return nil, false, err
		}
		ids = append(ids, id)
		canReplace = canReplace && !posted && in.PeriodStart <= start && in.PeriodEnd >= end
	}
	return ids, canReplace && len(ids) != 0, rows.Err()
}

// CommitStatement recomputes the preview in the write transaction, then
// registers the original and its rows together.
func CommitStatement(ctx context.Context, db *sql.DB, store *files.Store, raw []byte, in StatementInput, digest string, replace bool, userID *int64) (BankImport, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return BankImport{}, err
	}
	defer tx.Rollback()
	p, err := PreviewStatement(ctx, tx, raw, in)
	if err != nil {
		return BankImport{}, err
	}
	switch {
	case p.DuplicateID != 0:
		return BankImport{}, ErrDuplicateStatement
	case len(p.OverlapIDs) > 0 && !replace:
		return BankImport{}, ErrStatementOverlap
	case len(p.OverlapIDs) > 0 && !p.CanReplace:
		return BankImport{}, ErrStatementReplacement
	case len(p.Parsed.ValidRows) == 0:
		return BankImport{}, ErrNoValidRows
	case digest != p.Digest || (replace && len(p.OverlapIDs) == 0):
		return BankImport{}, ErrStatementStale
	case store == nil:
		return BankImport{}, errors.New("bank statement file store is unavailable")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, id := range p.OverlapIDs {
		if deleteErr := deleteBatch(ctx, tx, id, now, "Replaced by statement SHA-256 "+p.SHA256, userID); deleteErr != nil {
			return BankImport{}, deleteErr
		}
	}
	format, err := json.Marshal(p.Parsed.Format)
	if err != nil {
		return BankImport{}, err
	}
	skipped := p.Skipped
	if skipped == nil {
		skipped = []SkippedRow{}
	}
	skippedJSON, err := json.Marshal(skipped)
	if err != nil {
		return BankImport{}, err
	}
	year, err := time.Parse(time.DateOnly, p.Input.PeriodEnd)
	if err != nil {
		return BankImport{}, err
	}
	var imp BankImport
	_, err = store.SaveStatement(bytes.NewReader(raw), p.Input.Filename, year.Year(), MaxStatementSize, func(meta files.Meta) error {
		res, insertErr := tx.ExecContext(ctx, `INSERT INTO bank_imports
			(filename,row_count,statement_closing_cents,imported_by,imported_at,file_path,sha256,size_bytes,
			 iban,period_start,period_end,opening_cents,movement_cents,source_difference_cents,csv_format,skipped_rows)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, meta.Filename, len(p.Parsed.ValidRows), p.Input.Closing,
			userID, now, meta.RelPath, meta.SHA256, meta.Size, p.Input.IBAN, p.Input.PeriodStart, p.Input.PeriodEnd,
			p.Input.Opening, p.MovementCents, p.SourceDifferenceCents, string(format), string(skippedJSON))
		if insertErr != nil {
			return fmt.Errorf("register source statement: %w", insertErr)
		}
		id, idErr := res.LastInsertId()
		if idErr != nil {
			return idErr
		}
		for _, row := range p.Parsed.ValidRows {
			if _, rowErr := tx.ExecContext(ctx, `INSERT INTO bank_transactions
				(import_id,date,amount_cents,description,reference,imported_at,source_line,counterparty,message,archived_reference)
				VALUES (?,?,?,?,?,?,?,?,?,?)`, id, row.Date, row.AmountCents, row.Description, row.Reference, now,
				row.RowNum, row.Counterparty, row.Message, row.ArchivedReference); rowErr != nil {
				return fmt.Errorf("insert statement line %d: %w", row.RowNum, rowErr)
			}
		}
		if name := p.Input.SaveProfile; name != "" {
			if _, profileErr := tx.ExecContext(ctx, `INSERT INTO bank_csv_profiles (iban,name,format,saved_by,saved_at) VALUES (?,?,?,?,?)
				ON CONFLICT (iban,name) DO UPDATE SET format=excluded.format,saved_by=excluded.saved_by,saved_at=excluded.saved_at`,
				p.Input.IBAN, name, string(format), userID, now); profileErr != nil {
				return fmt.Errorf("save CSV profile: %w", profileErr)
			}
		}
		if auditErr := ledger.WriteAudit(ctx, tx, userID, "bank_csv_imported", "bank_imports", &id,
			fmt.Sprintf("%s SHA-256 %s (%d rows, %d skipped)", meta.Filename, meta.SHA256, len(p.Parsed.ValidRows), len(p.Skipped))); auditErr != nil {
			return auditErr
		}
		var readErr error
		imp, readErr = GetImport(ctx, tx, id)
		return readErr
	})
	if err != nil {
		return BankImport{}, err
	}
	if err := tx.Commit(); err != nil {
		return BankImport{}, fmt.Errorf("commit bank statement: %w", err)
	}
	return imp, nil
}

func DeleteBatch(ctx context.Context, db *sql.DB, id int64, reason string, userID *int64) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > 500 {
		return ErrStatementReason
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteBatch(ctx, tx, id, time.Now().UTC().Format(time.RFC3339), reason, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteBatch(ctx context.Context, tx *sql.Tx, id int64, now, reason string, userID *int64) error {
	if err := ledger.RequireAdmin(ctx, tx, userID); err != nil {
		return err
	}
	var posted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM bank_transactions
		WHERE import_id = ? AND journal_entry_id IS NOT NULL)`, id).Scan(&posted); err != nil {
		return err
	}
	if posted {
		return ErrBatchPosted
	}
	res, err := tx.ExecContext(ctx, `UPDATE bank_imports SET deleted_at=?, deleted_by=?, deletion_reason=? WHERE id=? AND deleted_at IS NULL`, now, userID, reason, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrStatementNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bank_transactions SET deleted_at=? WHERE import_id=?`, now, id); err != nil {
		return err
	}
	return ledger.WriteAudit(ctx, tx, userID, "bank_batch_deleted", "bank_imports", &id, reason)
}
