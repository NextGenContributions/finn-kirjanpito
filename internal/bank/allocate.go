package bank

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

var (
	// ErrTxnAllocated indicates a bank row already carries payment allocations,
	// so only further allocations (or their undo) apply to its remainder.
	ErrTxnAllocated = errors.New("bank transaction has payment allocations; allocate or undo on its allocation page")
	// ErrNotLinkable indicates a preposted payment cannot be linked to this bank row.
	ErrNotLinkable = errors.New("payment cannot be linked to this bank transaction")
)

// Direction is "sales" for money in and "purchase" for money out.
func (t BankTransaction) Direction() string {
	if t.AmountCents < 0 {
		return invoicing.DirectionPurchase
	}
	return invoicing.DirectionSales
}

// AbsAmountCents is the bank amount without sign.
func (t BankTransaction) AbsAmountCents() int64 {
	if t.AmountCents < 0 {
		return -t.AmountCents
	}
	return t.AmountCents
}

// RemainingCents is the unapplied part of the bank amount (without sign).
func (t BankTransaction) RemainingCents() int64 { return t.AbsAmountCents() - t.AllocatedCents }

// PartiallyAllocated reports whether part of the row is applied and part remains open.
func (t BankTransaction) PartiallyAllocated() bool {
	return t.MatchedType == "" && t.AllocatedCents > 0
}

// AllocationRequest lists the invoice amounts and residuals for one bank allocation.
type AllocationRequest struct {
	Invoices  []invoicing.AllocationInvoice
	Residuals []invoicing.AllocationResidual
	Memo      string
}

// TxnAllocations is a bank row with its allocation history and open invoices.
type TxnAllocations struct {
	Txn          BankTransaction
	Allocations  []invoicing.Allocation
	OpenInvoices []invoicing.OpenInvoice
	Suggestions  []MatchSuggestion
	Preposted    []PrepostedPayment
}

// PrepostedPayment is a payment already booked to the bank account without a
// bank row; linking it to the row avoids posting the bank leg twice.
type PrepostedPayment struct {
	EntryID      int64  `json:"entry_id"`
	AllocationID *int64 `json:"allocation_id,omitempty"`
	Date         string `json:"date"`
	AmountCents  int64  `json:"amount_cents"`
	Label        string `json:"label"`
}

const allocatedSQL = `COALESCE((SELECT SUM(a.bank_amount_cents) FROM payment_allocations a
	WHERE a.bank_txn_id = bank_transactions.id AND a.reversal_entry_id IS NULL), 0)`

// GetTxnAllocations loads a bank row, its allocations, the open invoices in
// its direction, ranked suggestions and linkable preposted payments.
func GetTxnAllocations(ctx context.Context, q ledger.Querier, txnID int64) (TxnAllocations, error) {
	txn, err := getTxnInTx(ctx, q, txnID)
	if err != nil {
		return TxnAllocations{}, err
	}
	var out TxnAllocations
	out.Txn = txn
	if out.Allocations, err = invoicing.ListAllocationsForBankTxn(ctx, q, txnID); err != nil {
		return TxnAllocations{}, err
	}
	if txn.AmountCents == 0 {
		return out, nil
	}
	if out.OpenInvoices, err = invoicing.ListOpenInvoices(ctx, q, txn.Direction()); err != nil {
		return TxnAllocations{}, err
	}
	if txn.MatchedType == "" {
		if out.Suggestions, err = SuggestMatches(ctx, q, txn); err != nil {
			return TxnAllocations{}, err
		}
		if out.Preposted, err = listPreposted(ctx, q, txn); err != nil {
			return TxnAllocations{}, err
		}
	}
	return out, nil
}

func checkAllocatable(ctx context.Context, q ledger.Querier, txn BankTransaction, req AllocationRequest) error {
	if txn.MatchedType != "" {
		return ErrTxnAlreadyMatched
	}
	if txn.AmountCents == 0 {
		return ErrMatchMismatch
	}
	if txn.Direction() != invoicing.DirectionSales || len(req.Invoices) == 0 {
		return nil
	}
	id, claimed, err := invoicing.FindSalesPaymentReference(ctx, q, txn.Reference)
	if err != nil || !claimed {
		return err
	}
	for _, inv := range req.Invoices {
		if inv.InvoiceID == id {
			return nil
		}
	}
	return ErrMatchReference
}

func allocateInTx(ctx context.Context, tx *sql.Tx, txnID int64, req AllocationRequest, userID *int64) (invoicing.Allocation, BankTransaction, error) {
	txn, err := getTxnInTx(ctx, tx, txnID)
	if err != nil {
		return invoicing.Allocation{}, BankTransaction{}, err
	}
	if err = checkAllocatable(ctx, tx, txn, req); err != nil {
		return invoicing.Allocation{}, BankTransaction{}, err
	}
	memo := strings.TrimSpace(req.Memo)
	if memo == "" {
		memo = strings.TrimSpace(txn.Reference)
	}
	if memo == "" {
		memo = strings.TrimSpace(txn.Description)
	}
	in := invoicing.AllocationInput{Direction: txn.Direction(), Date: txn.Date, BankTxnID: &txnID,
		Invoices: req.Invoices, Residuals: req.Residuals, Memo: memo}
	if amount := in.BankAmountCents(); amount > txn.RemainingCents() {
		return invoicing.Allocation{}, BankTransaction{}, fmt.Errorf("%w: the allocation uses %d cents of the bank row but only %d cents remain unapplied; classify the difference as a fee or residual",
			invoicing.ErrOverAllocation, amount, txn.RemainingCents())
	}
	a, err := invoicing.ApplyAllocationTx(ctx, tx, in, userID)
	if err != nil {
		return invoicing.Allocation{}, BankTransaction{}, err
	}
	if err = refreshTxnAllocation(ctx, tx, txnID); err != nil {
		return invoicing.Allocation{}, BankTransaction{}, err
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "bank_txn_allocated", "bank_transactions", &txnID,
		fmt.Sprintf("allocation %d: %d of %d cents (entry %d)", a.ID, a.BankAmountCents, txn.AbsAmountCents(), a.JournalEntryID)); err != nil {
		return invoicing.Allocation{}, BankTransaction{}, err
	}
	after, err := getTxnInTx(ctx, tx, txnID)
	if err != nil {
		return invoicing.Allocation{}, BankTransaction{}, err
	}
	return a, after, nil
}

// AllocateTxn applies all or part of a bank row to one or more open invoices
// of its direction in one entry, classifying any residual. An unapplied
// remainder stays open on the row for a later allocation.
func AllocateTxn(ctx context.Context, db *sql.DB, txnID int64, req AllocationRequest, userID *int64) (invoicing.Allocation, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return invoicing.Allocation{}, fmt.Errorf("begin bank allocation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	a, _, err := allocateInTx(ctx, tx, txnID, req, userID)
	if err != nil {
		return invoicing.Allocation{}, err
	}
	if err = tx.Commit(); err != nil {
		return invoicing.Allocation{}, fmt.Errorf("commit bank allocation: %w", err)
	}
	return a, nil
}

// AllocationPreview shows what AllocateTxn would post, without writing.
type AllocationPreview struct {
	BankAmountCents int64
	RemainingCents  int64
	Postings        []ledger.PostingDetail
	Invoices        []invoicing.OpenInvoice
}

// PreviewAllocation validates and posts the allocation in a transaction that
// is rolled back, returning the exact journal lines and resulting balances.
func PreviewAllocation(ctx context.Context, db *sql.DB, txnID int64, req AllocationRequest, userID *int64) (AllocationPreview, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return AllocationPreview{}, fmt.Errorf("begin allocation preview: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	a, after, err := allocateInTx(ctx, tx, txnID, req, userID)
	if err != nil {
		return AllocationPreview{}, err
	}
	entry, err := ledger.GetEntry(ctx, tx, a.JournalEntryID)
	if err != nil {
		return AllocationPreview{}, err
	}
	p := AllocationPreview{BankAmountCents: a.BankAmountCents, RemainingCents: after.RemainingCents(), Postings: entry.Postings}
	for _, l := range a.Lines {
		if l.InvoiceID == nil {
			continue
		}
		o, _, oErr := invoicing.GetOpenInvoice(ctx, tx, a.Direction, *l.InvoiceID)
		if oErr != nil {
			return AllocationPreview{}, oErr
		}
		p.Invoices = append(p.Invoices, o)
	}
	return p, nil
}

// UndoAllocation reverses an allocation with a reason through the payment
// undo workflow, reopening its invoices and returning its amount to the bank
// row's unapplied remainder. History is kept.
func UndoAllocation(ctx context.Context, db *sql.DB, allocationID int64, date string, userID *int64, reason string) (invoicing.Allocation, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return invoicing.Allocation{}, fmt.Errorf("begin allocation undo: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	a, err := undoAllocationInTx(ctx, tx, allocationID, date, userID, reason)
	if err != nil {
		return invoicing.Allocation{}, err
	}
	if err = tx.Commit(); err != nil {
		return invoicing.Allocation{}, fmt.Errorf("commit allocation undo: %w", err)
	}
	return a, nil
}

func undoAllocationInTx(ctx context.Context, tx *sql.Tx, allocationID int64, date string, userID *int64, reason string) (invoicing.Allocation, error) {
	a, err := invoicing.UndoAllocationTx(ctx, tx, allocationID, date, userID, reason)
	if err != nil {
		return invoicing.Allocation{}, err
	}
	if a.BankTxnID != nil {
		if err = refreshTxnAllocation(ctx, tx, *a.BankTxnID); err != nil {
			return invoicing.Allocation{}, err
		}
		if err = ledger.WriteAudit(ctx, tx, userID, "bank_txn_unallocated", "bank_transactions", a.BankTxnID,
			fmt.Sprintf("allocation %d entry %d reversed by %d — %s", a.ID, a.JournalEntryID, *a.ReversalEntryID, strings.TrimSpace(reason))); err != nil {
			return invoicing.Allocation{}, err
		}
	}
	return a, nil
}

// refreshTxnAllocation derives a bank row's match state from its active
// allocations: fully applied rows are matched; partly applied rows stay in
// the unmatched queue but carry their latest entry, so no other workflow
// (direct entry, ignore, VAT settlement, statement replacement) can post or
// drop the bank leg again.
func refreshTxnAllocation(ctx context.Context, tx *sql.Tx, txnID int64) error {
	var amount int64
	var matchedType string
	var ownEntry bool
	if err := tx.QueryRowContext(ctx, `SELECT abs(amount_cents), matched_type,
		EXISTS(SELECT 1 FROM payment_allocations a WHERE a.bank_txn_id = t.id AND a.journal_entry_id = t.journal_entry_id)
		FROM bank_transactions t WHERE id = ?`, txnID).Scan(&amount, &matchedType, &ownEntry); err != nil {
		return fmt.Errorf("load bank allocation state: %w", err)
	}
	// A fully allocated row is matched as 'journal_entry' to its latest allocation entry.
	if matchedType != "" && (matchedType != "journal_entry" || !ownEntry) {
		return ErrTxnAlreadyMatched
	}
	var count, sum int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(bank_amount_cents), 0) FROM payment_allocations
		WHERE bank_txn_id = ? AND reversal_entry_id IS NULL`, txnID).Scan(&count, &sum); err != nil {
		return fmt.Errorf("sum bank allocations: %w", err)
	}
	var lastEntry sql.NullInt64
	if count > 0 {
		if err := tx.QueryRowContext(ctx, `SELECT journal_entry_id FROM payment_allocations
			WHERE bank_txn_id = ? AND reversal_entry_id IS NULL ORDER BY id DESC LIMIT 1`, txnID).Scan(&lastEntry); err != nil {
			return fmt.Errorf("load latest bank allocation: %w", err)
		}
	}
	var err error
	switch {
	case count == 0:
		_, err = tx.ExecContext(ctx, `UPDATE bank_transactions SET matched_type = '', matched_id = NULL, journal_entry_id = NULL WHERE id = ?`, txnID)
	case sum > amount:
		return fmt.Errorf("%w: bank transaction %d is over-allocated", invoicing.ErrOverAllocation, txnID)
	case sum == amount:
		_, err = tx.ExecContext(ctx, `UPDATE bank_transactions SET matched_type = 'journal_entry', matched_id = ?, journal_entry_id = ? WHERE id = ?`, lastEntry, lastEntry, txnID)
	default:
		_, err = tx.ExecContext(ctx, `UPDATE bank_transactions SET matched_type = '', matched_id = ?, journal_entry_id = ? WHERE id = ?`, lastEntry, lastEntry, txnID)
	}
	if err != nil {
		return fmt.Errorf("update bank allocation state: %w", err)
	}
	return nil
}

func listPreposted(ctx context.Context, q ledger.Querier, txn BankTransaction) ([]PrepostedPayment, error) {
	manual, err := invoicing.ListUnlinkedManualAllocations(ctx, q, txn.Direction())
	if err != nil {
		return nil, err
	}
	var out []PrepostedPayment
	for _, a := range manual {
		if a.BankAmountCents > txn.RemainingCents() {
			continue
		}
		id := a.ID
		labels := make([]string, 0, len(a.Lines))
		for _, l := range a.Lines {
			if l.InvoiceID != nil {
				labels = append(labels, l.InvoiceLabel)
			}
		}
		out = append(out, PrepostedPayment{EntryID: a.JournalEntryID, AllocationID: &id, Date: a.Date, AmountCents: a.BankAmountCents,
			Label: strings.Join(labels, ", ")})
	}
	if txn.AllocatedCents > 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT p.journal_entry_id, p.date, p.amount_cents, j.description
		FROM payments p JOIN journal_entries j ON j.id = p.journal_entry_id
		WHERE p.kind = ? AND p.allocation_id IS NULL AND p.bank_txn_id IS NULL AND p.reversal_entry_id IS NULL
		  AND j.reversed_by IS NULL AND p.amount_cents = ?
		  AND NOT EXISTS (SELECT 1 FROM bank_transactions t WHERE t.journal_entry_id = p.journal_entry_id AND t.deleted_at IS NULL)
		ORDER BY p.date, p.id`, txn.Direction(), txn.AbsAmountCents())
	if err != nil {
		return nil, fmt.Errorf("list preposted payments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p PrepostedPayment
		if err := rows.Scan(&p.EntryID, &p.Date, &p.AmountCents, &p.Label); err != nil {
			return nil, fmt.Errorf("scan preposted payment: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LinkPrepostedPayment links a payment already booked to the bank account
// (a manual allocation, or a legacy full payment of the same amount) to this
// bank row without posting anything, so the bank leg exists once.
func LinkPrepostedPayment(ctx context.Context, db *sql.DB, txnID, entryID int64, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin payment link: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txn, err := getTxnInTx(ctx, tx, txnID)
	if err != nil {
		return err
	}
	if txn.MatchedType != "" {
		return ErrTxnAlreadyMatched
	}
	candidates, err := listPreposted(ctx, tx, txn)
	if err != nil {
		return err
	}
	var found *PrepostedPayment
	for i := range candidates {
		if candidates[i].EntryID == entryID {
			found = &candidates[i]
		}
	}
	if found == nil {
		return fmt.Errorf("%w: entry %d is not an unlinked payment of this direction within the unapplied %d cents", ErrNotLinkable, entryID, txn.RemainingCents())
	}
	if found.AllocationID != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE payment_allocations SET bank_txn_id = ? WHERE id = ? AND bank_txn_id IS NULL`, txnID, *found.AllocationID); err != nil {
			return fmt.Errorf("link allocation: %w", err)
		}
		if _, err = tx.ExecContext(ctx, `UPDATE payments SET bank_txn_id = ? WHERE allocation_id = ?`, txnID, *found.AllocationID); err != nil {
			return fmt.Errorf("link allocation payments: %w", err)
		}
		if err = refreshTxnAllocation(ctx, tx, txnID); err != nil {
			return err
		}
	} else {
		var kind string
		var invoiceID int64
		if err = tx.QueryRowContext(ctx, `SELECT kind, invoice_id FROM payments WHERE journal_entry_id = ? AND allocation_id IS NULL`, entryID).Scan(&kind, &invoiceID); err != nil {
			return fmt.Errorf("load preposted payment: %w", err)
		}
		if _, err = tx.ExecContext(ctx, `UPDATE payments SET bank_txn_id = ? WHERE journal_entry_id = ? AND allocation_id IS NULL`, txnID, entryID); err != nil {
			return fmt.Errorf("link payment: %w", err)
		}
		if _, err = tx.ExecContext(ctx, `UPDATE bank_transactions SET matched_type = ?, matched_id = ?, journal_entry_id = ? WHERE id = ?`,
			kind+"_invoice", invoiceID, entryID, txnID); err != nil {
			return fmt.Errorf("link bank transaction: %w", err)
		}
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "bank_txn_linked_payment", "bank_transactions", &txnID,
		fmt.Sprintf("preposted entry %d (%d cents) — no new posting", entryID, found.AmountCents)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit payment link: %w", err)
	}
	return nil
}
