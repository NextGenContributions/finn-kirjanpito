package tax

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// CheckPostingVAT validates a manual VAT classification against the rate table on
// the entry date. Rate-specific classes need a rate valid on that date; settlement
// notes carry no rate.
func CheckPostingVAT(date string, v ledger.PostingVAT) error {
	if !ledger.ValidVATClass(v.Class) {
		return fmt.Errorf("%w: %q", ledger.ErrVATClassification, v.Class)
	}
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return ledger.ErrInvalidDate
	}
	if v.Class == ledger.VATClassSettlement {
		if v.RateBP != 0 || v.BaseCents != 0 {
			return fmt.Errorf("%w: a settlement note has no rate or base", ledger.ErrVATClassification)
		}
		return nil
	}
	if v.RateBP == 0 {
		if ledger.VATClassNeedsRate(v.Class) {
			return fmt.Errorf("%w: %s needs the VAT rate", ledger.ErrVATClassification, v.Class)
		}
		return nil
	}
	if _, err := FamilyForBP(v.RateBP, d); err != nil {
		return err
	}
	return nil
}

// PostManualEntry validates manual VAT classifications by date and posts the entry inside tx.
func PostManualEntry(ctx context.Context, tx *sql.Tx, in ledger.EntryInput) (int64, error) {
	var needsLiability bool
	for _, l := range in.Lines {
		if l.VAT == nil {
			acc, err := ledger.GetAccountByID(ctx, tx, l.AccountID)
			if err != nil {
				return 0, err
			}
			// Outside the interval an unclassified VAT line would never
			// appear in a return for review.
			needsLiability = needsLiability || acc.IsVATAccount
			continue
		}
		if err := CheckPostingVAT(in.Date, *l.VAT); err != nil {
			return 0, err
		}
		needsLiability = needsLiability || l.VAT.Class != ledger.VATClassSettlement
	}
	if needsLiability {
		cal, err := LoadCalendar(ctx, tx)
		if err != nil {
			return 0, err
		}
		if err := cal.CheckTaxDate(in.Date, true); err != nil {
			return 0, err
		}
	}
	return ledger.PostEntry(ctx, tx, in)
}

// ClassifyVATPosting validates the classification on the posting's entry date and records it inside tx.
func ClassifyVATPosting(ctx context.Context, tx *sql.Tx, postingID int64, v ledger.PostingVAT, userID *int64) error {
	var date string
	err := tx.QueryRowContext(ctx, `SELECT j.date FROM postings p JOIN journal_entries j ON j.id = p.entry_id WHERE p.id = ?`, postingID).Scan(&date)
	if errors.Is(err, sql.ErrNoRows) {
		return ledger.ErrPostingNotFound
	}
	if err != nil {
		return fmt.Errorf("load posting date: %w", err)
	}
	if err := CheckPostingVAT(date, v); err != nil {
		return err
	}
	if v.Class != ledger.VATClassSettlement {
		cal, calErr := LoadCalendar(ctx, tx)
		if calErr != nil {
			return calErr
		}
		if dateErr := cal.CheckTaxDate(date, true); dateErr != nil {
			return dateErr
		}
	}
	return ledger.ClassifyVATPosting(ctx, tx, postingID, v, userID)
}

// ReverseEntry is the generic (manual) reversal used by the journal page and
// tool. It checks the adjustment date, not the rate: the ledger mirrors the
// original rates even when the adjustment is in a later rate period. Entries
// owned by a source workflow are refused by the ledger.
func ReverseEntry(ctx context.Context, tx *sql.Tx, entryID int64, date string, userID *int64, reason string) (int64, error) {
	if err := ledger.CheckGenericReversal(ctx, tx, entryID); err != nil {
		return 0, err
	}
	if err := checkReversalTaxDate(ctx, tx, entryID, date); err != nil {
		return 0, err
	}
	return ledger.ReverseEntry(ctx, tx, entryID, date, userID, reason)
}

// ReverseManagedEntry is ReverseEntry for the workflow that owns sourceType
// (credit note, purchase reversal, payment undo, depreciation reversal, closing reopen).
func ReverseManagedEntry(ctx context.Context, tx *sql.Tx, entryID int64, date string, userID *int64, reason, sourceType string) (int64, error) {
	if err := checkReversalTaxDate(ctx, tx, entryID, date); err != nil {
		return 0, err
	}
	return ledger.ReverseManagedEntry(ctx, tx, entryID, date, userID, reason, sourceType)
}

func checkReversalTaxDate(ctx context.Context, tx *sql.Tx, entryID int64, date string) error {
	events, err := ledger.ListTaxEventsByEntry(ctx, tx, entryID)
	if err != nil {
		return err
	}
	var needsLiability bool
	for _, ev := range events {
		switch VATCode(ev.Treatment) {
		case CodeNotVATLiable, CodeExempt, CodeOutOfScope:
		default:
			needsLiability = true
		}
	}
	if len(events) == 0 {
		// Unclassified manual VAT must remain visible in a return. Exclude
		// settlement notes and legacy invoices which have no tax events.
		postings, postErr := ledger.ListEntryVATPostings(ctx, tx, entryID)
		if postErr != nil {
			return postErr
		}
		for _, p := range postings {
			if !p.Managed && p.Classification == "" {
				needsLiability = true
			}
		}
	}
	if needsLiability || len(events) > 0 {
		if date == "" {
			if err := tx.QueryRowContext(ctx, `SELECT date FROM journal_entries WHERE id = ?`, entryID).Scan(&date); err != nil {
				return fmt.Errorf("load reversal date: %w", err)
			}
		}
		cal, calErr := LoadCalendar(ctx, tx)
		if calErr != nil {
			return calErr
		}
		if dateErr := cal.CheckTaxDate(date, needsLiability); dateErr != nil {
			return dateErr
		}
	}
	return nil
}
