package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Tax event roles. reverse_* are the buyer's self-assessed reverse-charge legs.
const (
	TaxRoleOutput        = "output"
	TaxRoleInput         = "input"
	TaxRoleReverseOutput = "reverse_output"
	TaxRoleReverseInput  = "reverse_input"
)

// Tax event source types.
const (
	TaxSourceSalesInvoice    = "sales_invoice"
	TaxSourcePurchaseInvoice = "purchase_invoice"
	TaxSourceJournalEntry    = "journal_entry"
)

// ErrInvalidTaxEvent indicates a malformed tax event.
var ErrInvalidTaxEvent = errors.New("invalid tax event")

// TaxEventInput is one signed tax fact written with its journal entry. Positive
// VAT increases tax payable for output roles and deductible tax for input roles.
type TaxEventInput struct {
	SourceType      string
	SourceID        int64
	LineID          int64
	Role            string
	Treatment       string
	Jurisdiction    string
	RateBP          int
	TaxDate         string
	BaseCents       int64
	VATCents        int64
	DeductibleCents int64
	// Adjusts links a signed correction (e.g. a credit note line) to the
	// original event it adjusts; stored as adjustment_of.
	Adjusts *int64
}

// TaxEvent is a stored tax_events row.
type TaxEvent struct {
	TaxEventInput
	ID             int64
	JournalEntryID int64
	AdjustmentOf   *int64
	CreatedAt      string
}

func isInputRole(role string) bool {
	return role == TaxRoleInput || role == TaxRoleReverseInput
}

func validateTaxEvent(e TaxEventInput) error {
	switch e.SourceType {
	case TaxSourceSalesInvoice, TaxSourcePurchaseInvoice, TaxSourceJournalEntry:
	default:
		return fmt.Errorf("%w: source type %q", ErrInvalidTaxEvent, e.SourceType)
	}
	switch e.Role {
	case TaxRoleOutput, TaxRoleInput, TaxRoleReverseOutput, TaxRoleReverseInput:
	default:
		return fmt.Errorf("%w: role %q", ErrInvalidTaxEvent, e.Role)
	}
	switch e.Jurisdiction {
	case "FI", "EU", "non_EU":
	default:
		return fmt.Errorf("%w: jurisdiction %q", ErrInvalidTaxEvent, e.Jurisdiction)
	}
	if strings.TrimSpace(e.Treatment) == "" || e.RateBP < 0 || e.SourceID <= 0 || e.LineID <= 0 {
		return ErrInvalidTaxEvent
	}
	if _, err := time.Parse(time.DateOnly, e.TaxDate); err != nil {
		return fmt.Errorf("%w: tax date", ErrInvalidTaxEvent)
	}
	if !isInputRole(e.Role) && e.DeductibleCents != 0 {
		return fmt.Errorf("%w: output roles have no deductible amount", ErrInvalidTaxEvent)
	}
	if e.DeductibleCents != 0 && (e.VATCents == 0 || (e.DeductibleCents > 0) != (e.VATCents > 0) || abs64(e.DeductibleCents) > abs64(e.VATCents)) {
		return fmt.Errorf("%w: deductible VAT exceeds assessed VAT", ErrInvalidTaxEvent)
	}
	return nil
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func insertTaxEvent(ctx context.Context, tx *sql.Tx, entryID int64, e TaxEventInput, adjustmentOf *int64) error {
	if err := validateTaxEvent(e); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO tax_events (source_type, source_id, line_id, journal_entry_id, role, treatment, jurisdiction,
			rate_bp, tax_date, base_cents, vat_cents, deductible_cents, adjustment_of, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.SourceType, e.SourceID, e.LineID, entryID, e.Role, e.Treatment, e.Jurisdiction,
		e.RateBP, e.TaxDate, e.BaseCents, e.VATCents, e.DeductibleCents, adjustmentOf,
		time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("insert tax event: %w", err)
	}
	return nil
}

// mirrorTaxEvents writes negated copies of the original entry's tax events, dated
// on the reversal and linked through adjustment_of. Rates and treatments are kept
// from the original facts, so a credit never re-prices at a later rate.
func mirrorTaxEvents(ctx context.Context, tx *sql.Tx, origEntryID, revEntryID int64, revDate string, postingMap map[int64]int64) error {
	events, err := ListTaxEventsByEntry(ctx, tx, origEntryID)
	if err != nil {
		return err
	}
	for _, ev := range events {
		in := ev.TaxEventInput
		in.Adjusts = nil
		in.TaxDate = revDate
		in.BaseCents, in.VATCents, in.DeductibleCents = -in.BaseCents, -in.VATCents, -in.DeductibleCents
		if in.SourceType == TaxSourceJournalEntry {
			newPosting, ok := postingMap[in.LineID]
			if !ok {
				return fmt.Errorf("%w: reversal posting for line %d", ErrInvalidTaxEvent, in.LineID)
			}
			in.SourceID, in.LineID = revEntryID, newPosting
		}
		origID := ev.ID
		if err := insertTaxEvent(ctx, tx, revEntryID, in, &origID); err != nil {
			return err
		}
	}
	return nil
}

const taxEventColumns = `id, source_type, source_id, line_id, journal_entry_id, role, treatment, jurisdiction,
	rate_bp, tax_date, base_cents, vat_cents, deductible_cents, adjustment_of, created_at`

func scanTaxEvents(rows *sql.Rows) ([]TaxEvent, error) {
	defer rows.Close()
	var out []TaxEvent
	for rows.Next() {
		var e TaxEvent
		var adj sql.NullInt64
		if err := rows.Scan(&e.ID, &e.SourceType, &e.SourceID, &e.LineID, &e.JournalEntryID, &e.Role, &e.Treatment,
			&e.Jurisdiction, &e.RateBP, &e.TaxDate, &e.BaseCents, &e.VATCents, &e.DeductibleCents, &adj, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan tax event: %w", err)
		}
		e.AdjustmentOf = nullIntPtr(adj)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tax events: %w", err)
	}
	return out, nil
}

// ListTaxEventsByEntry returns the tax events written with a journal entry.
func ListTaxEventsByEntry(ctx context.Context, q Querier, entryID int64) ([]TaxEvent, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+taxEventColumns+` FROM tax_events WHERE journal_entry_id = ? ORDER BY id`, entryID)
	if err != nil {
		return nil, fmt.Errorf("list tax events by entry: %w", err)
	}
	return scanTaxEvents(rows)
}

// ListTaxEvents returns all tax events of a source document, originals and adjustments.
func ListTaxEvents(ctx context.Context, q Querier, sourceType string, sourceID int64) ([]TaxEvent, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+taxEventColumns+` FROM tax_events WHERE source_type = ? AND source_id = ? ORDER BY id`, sourceType, sourceID)
	if err != nil {
		return nil, fmt.Errorf("list tax events: %w", err)
	}
	return scanTaxEvents(rows)
}
