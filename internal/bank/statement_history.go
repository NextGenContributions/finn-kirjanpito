package bank

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

type BankImport struct {
	ID                    int64        `json:"id"`
	Filename              string       `json:"filename"`
	RowCount              int          `json:"row_count"`
	StatementClosingCents *int64       `json:"statement_closing_cents"`
	ImportedBy            *int64       `json:"imported_by"`
	ImportedAt            string       `json:"imported_at"`
	FilePath              string       `json:"-"`
	SHA256                string       `json:"sha256,omitempty"`
	SizeBytes             int64        `json:"size_bytes,omitempty"`
	IBAN                  string       `json:"iban,omitempty"`
	PeriodStart           string       `json:"period_start,omitempty"`
	PeriodEnd             string       `json:"period_end,omitempty"`
	OpeningCents          *int64       `json:"statement_opening_cents"`
	MovementCents         *int64       `json:"movement_cents"`
	SourceDifferenceCents *int64       `json:"source_difference_cents"`
	LedgerCutoffCents     int64        `json:"ledger_cutoff_cents"`
	LedgerDifferenceCents int64        `json:"ledger_difference_cents"`
	Skipped               []SkippedRow `json:"skipped_rows"`
	DeletedAt             string       `json:"deleted_at,omitempty"`
	DeletedBy             *int64       `json:"deleted_by,omitempty"`
	DeletionReason        string       `json:"deletion_reason,omitempty"`
	ExplainedAt           string       `json:"explained_at,omitempty"`
	ExplainedBy           *int64       `json:"explained_by,omitempty"`
	ExplainerName         string       `json:"explainer_name,omitempty"`
	Explanation           string       `json:"explanation,omitempty"`
	ExplainedLedgerCents  *int64       `json:"explained_ledger_cents,omitempty"`
}

func (i BankImport) SourceMismatch() bool {
	return i.SourceDifferenceCents != nil && *i.SourceDifferenceCents != 0
}

func (i BankImport) HasDifference() bool {
	return i.LedgerDifferenceCents != 0 || i.SourceMismatch()
}

func (i BankImport) Explained() bool {
	return i.HasDifference() && i.ExplainedLedgerCents != nil && *i.ExplainedLedgerCents == i.LedgerCutoffCents
}

const importSelect = `SELECT i.id, i.filename, i.row_count, i.statement_closing_cents, i.imported_by, i.imported_at,
	COALESCE(i.file_path,''), COALESCE(i.sha256,''), COALESCE(i.size_bytes,0), i.iban, i.period_start, i.period_end,
	i.opening_cents, i.movement_cents, i.source_difference_cents, i.skipped_rows,
	COALESCE(i.deleted_at,''), i.deleted_by, COALESCE(i.deletion_reason,''),
	COALESCE(i.explained_at,''), i.explained_by, COALESCE((SELECT name FROM users WHERE id=i.explained_by),''),
	COALESCE(i.explanation,''), i.explained_ledger_cents,
	(SELECT COALESCE(SUM(p.debit_cents-p.credit_cents),0) FROM postings p
	 JOIN accounts a ON a.id=p.account_id JOIN journal_entries j ON j.id=p.entry_id
	 WHERE a.code='1910' AND (i.period_end='' OR j.date<=i.period_end))
	FROM bank_imports i`

func readImport(row interface{ Scan(...any) error }) (BankImport, error) {
	var i BankImport
	var skipped string
	if err := row.Scan(&i.ID, &i.Filename, &i.RowCount, &i.StatementClosingCents, &i.ImportedBy, &i.ImportedAt,
		&i.FilePath, &i.SHA256, &i.SizeBytes, &i.IBAN, &i.PeriodStart, &i.PeriodEnd, &i.OpeningCents,
		&i.MovementCents, &i.SourceDifferenceCents, &skipped, &i.DeletedAt, &i.DeletedBy, &i.DeletionReason,
		&i.ExplainedAt, &i.ExplainedBy, &i.ExplainerName, &i.Explanation, &i.ExplainedLedgerCents, &i.LedgerCutoffCents); err != nil {
		return i, err
	}
	if err := json.Unmarshal([]byte(skipped), &i.Skipped); err != nil {
		return i, fmt.Errorf("decode statement skip report: %w", err)
	}
	if i.StatementClosingCents != nil {
		diff := new(big.Int).Sub(big.NewInt(i.LedgerCutoffCents), big.NewInt(*i.StatementClosingCents))
		if !diff.IsInt64() {
			return i, ErrStatementTotals
		}
		i.LedgerDifferenceCents = diff.Int64()
	}
	return i, nil
}

func GetImport(ctx context.Context, q ledger.Querier, id int64) (BankImport, error) {
	i, err := readImport(q.QueryRowContext(ctx, importSelect+` WHERE i.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return i, ErrStatementNotFound
	}
	return i, err
}

// ListImports includes removed statements so their history and files remain accessible.
// A nonpositive limit returns all statements.
func ListImports(ctx context.Context, q ledger.Querier, limit int) ([]BankImport, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, importSelect+` ORDER BY i.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list bank imports: %w", err)
	}
	defer rows.Close()
	var out []BankImport
	for rows.Next() {
		i, err := readImport(rows)
		if err != nil {
			return nil, fmt.Errorf("read bank import: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func ExplainDifference(ctx context.Context, db *sql.DB, id, reviewedLedgerCents int64, reason string, userID *int64) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > 500 {
		return ErrStatementReason
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	i, err := GetImport(ctx, tx, id)
	if err != nil {
		return err
	}
	if i.DeletedAt != "" || i.FilePath == "" {
		return ErrStatementNotFound
	}
	if !i.HasDifference() || i.LedgerCutoffCents != reviewedLedgerCents {
		return ErrStatementStale
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bank_imports SET explanation=?, explained_by=?, explained_at=?,
		explained_ledger_cents=? WHERE id=?`, reason, userID, time.Now().UTC().Format(time.RFC3339), reviewedLedgerCents, id); err != nil {
		return err
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "bank_difference_explained", "bank_imports", &id,
		fmt.Sprintf("Cutoff ledger %d cents; ledger difference %d cents; %s", reviewedLedgerCents, i.LedgerDifferenceCents, reason)); err != nil {
		return err
	}
	return tx.Commit()
}
