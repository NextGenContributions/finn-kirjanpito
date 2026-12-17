package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// ErrPaymentNotFound indicates no open payment record belongs to the journal entry.
var ErrPaymentNotFound = errors.New("no open payment is recorded for this journal entry")

// UndoInvoicePaymentTx reverses a sales or purchase payment entry inside tx,
// links the reversal on the payment row and reopens the invoice (paid → sent
// or unpaid, derived from the payments still applied). It returns the reversal entry. Bank matches are cleared by the caller.
func UndoInvoicePaymentTx(ctx context.Context, tx *sql.Tx, entryID int64, date string, userID *int64, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, ledger.ErrReasonRequired
	}
	var sourceType string
	if err := tx.QueryRowContext(ctx, `SELECT source_type FROM journal_entries WHERE id = ?`, entryID).Scan(&sourceType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ledger.ErrEntryNotFound
		}
		return 0, fmt.Errorf("load payment entry: %w", err)
	}
	var paymentID, invoiceID int64
	var kind string
	err := tx.QueryRowContext(ctx,
		`SELECT id, kind, invoice_id FROM payments WHERE journal_entry_id = ? AND reversal_entry_id IS NULL`,
		entryID).Scan(&paymentID, &kind, &invoiceID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrPaymentNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("load payment: %w", err)
	}
	table, expected := "sales_invoices", ledger.SourceSalesPayment
	if kind == "purchase" {
		table, expected = "purchase_invoices", ledger.SourcePurchasePayment
	}
	if sourceType != expected {
		return 0, fmt.Errorf("%w: entry is not a %s payment", ErrInvalidStatusTransition, kind)
	}
	var status string
	if scanErr := tx.QueryRowContext(ctx, `SELECT status FROM `+table+` WHERE id = ?`, invoiceID).Scan(&status); scanErr != nil {
		return 0, fmt.Errorf("load paid invoice: %w", scanErr)
	}
	// A full payment may follow partial allocations; undoing one of those
	// first leaves the invoice open with this payment still applied.
	if status != "paid" && status != "sent" && status != "unpaid" {
		return 0, fmt.Errorf("%w: only paid or open invoices can have their payment undone", ErrInvalidStatusTransition)
	}
	revID, err := tax.ReverseManagedEntry(ctx, tx, entryID, date, userID, reason, sourceType)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE payments SET reversal_entry_id = ? WHERE id = ?`, revID, paymentID); err != nil {
		return 0, fmt.Errorf("link payment reversal: %w", err)
	}
	if _, err := RecomputeInvoiceStatus(ctx, tx, kind, invoiceID); err != nil {
		return 0, err
	}
	action := kind + "_payment_undone"
	if err := ledger.WriteAudit(ctx, tx, userID, action, table, &invoiceID, fmt.Sprintf("entry %d -> reversal %d — %s", entryID, revID, reason)); err != nil {
		return 0, err
	}
	return revID, nil
}
