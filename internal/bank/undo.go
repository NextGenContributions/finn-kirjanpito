package bank

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// ErrNotPaymentEntry indicates UndoPayment was given an entry that is not a payment or bank entry.
var ErrNotPaymentEntry = errors.New("journal entry is not a payment or bank entry")

// UndoPayment is the source-aware correction for payment entries: it reverses
// a sales or purchase payment or payment allocation (reopening its invoices)
// or a direct bank entry, and returns the bank amount to the unmatched queue,
// in one transaction.
// date defaults to the original payment date. It returns the reversal entry.
func UndoPayment(ctx context.Context, db *sql.DB, entryID int64, date string, userID *int64, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, ledger.ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin payment undo: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var sourceType string
	if scanErr := tx.QueryRowContext(ctx, `SELECT source_type FROM journal_entries WHERE id = ?`, entryID).Scan(&sourceType); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return 0, ledger.ErrEntryNotFound
		}
		return 0, fmt.Errorf("load payment entry: %w", scanErr)
	}
	var revID int64
	switch sourceType {
	case ledger.SourcePaymentAllocation:
		a, findErr := invoicing.AllocationByEntry(ctx, tx, entryID)
		if findErr != nil {
			return 0, findErr
		}
		if a, err = undoAllocationInTx(ctx, tx, a.ID, date, userID, reason); err != nil {
			return 0, err
		}
		if err = tx.Commit(); err != nil {
			return 0, fmt.Errorf("commit payment undo: %w", err)
		}
		return *a.ReversalEntryID, nil
	case ledger.SourceSalesPayment, ledger.SourcePurchasePayment:
		revID, err = invoicing.UndoInvoicePaymentTx(ctx, tx, entryID, date, userID, reason)
	case ledger.SourceBankEntry:
		revID, err = tax.ReverseManagedEntry(ctx, tx, entryID, date, userID, reason, ledger.SourceBankEntry)
	case ledger.SourceVATSettlement:
		return 0, fmt.Errorf("%w: reverse a VAT settlement on its VAT return page (tool vat_settlement, action reverse)", ErrNotPaymentEntry)
	default:
		return 0, ErrNotPaymentEntry
	}
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE bank_transactions SET matched_type = '', matched_id = NULL, journal_entry_id = NULL WHERE journal_entry_id = ?`,
		entryID)
	if err != nil {
		return 0, fmt.Errorf("unmatch bank transaction: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if err := ledger.WriteAudit(ctx, tx, userID, "bank_txn_unmatched", "journal_entries", &entryID, fmt.Sprintf("entry %d reversed by %d — %s", entryID, revID, reason)); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit payment undo: %w", err)
	}
	return revID, nil
}
