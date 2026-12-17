package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var (
	// ErrAllocationInvalid indicates a malformed allocation (amounts, kinds, accounts or balance).
	ErrAllocationInvalid = errors.New("invalid payment allocation")
	// ErrOverAllocation indicates an allocation larger than an invoice's outstanding amount or the bank amount left.
	ErrOverAllocation = errors.New("allocation exceeds the outstanding amount")
	// ErrAllocationNotFound indicates no payment allocation has the requested ID.
	ErrAllocationNotFound = errors.New("payment allocation not found")
	// ErrAllocationUndone indicates the allocation was already undone.
	ErrAllocationUndone = errors.New("payment allocation is already undone")
)

// Allocation directions: sales settle receivables (1700), purchases payables (2800).
const (
	DirectionSales    = "sales"
	DirectionPurchase = "purchase"
)

// ResidualKinds classify a difference between the invoices settled and the
// cash moved. Each posts to an income or expense account chosen by the user.
var ResidualKinds = []string{"bank_fee", "interest", "rounding", "fx", "write_off", "other"}

func validResidualKind(k string) bool {
	for _, v := range ResidualKinds {
		if v == k {
			return true
		}
	}
	return false
}

// AllocationInvoice applies a positive amount to one open invoice.
type AllocationInvoice struct {
	InvoiceID   int64 `json:"invoice_id"`
	AmountCents int64 `json:"amount_cents"`
}

// AllocationResidual classifies part of the difference between the invoices
// settled and the cash moved. A positive amount settles invoices without cash
// (fee withheld by the bank, write-off, discount); a negative amount
// classifies cash beyond the invoices (interest, rounding, surplus).
type AllocationResidual struct {
	Kind        string `json:"kind"`
	AmountCents int64  `json:"amount_cents"`
	AccountID   int64  `json:"account_id"`
	Reason      string `json:"reason"`
}

// AllocationInput describes one settlement. The cash moved through the bank
// account is the invoice total minus the residuals and must not be negative.
type AllocationInput struct {
	Direction string
	Date      string
	BankTxnID *int64
	Invoices  []AllocationInvoice
	Residuals []AllocationResidual
	Memo      string
}

// BankAmountCents is the cash this allocation moves through the bank account.
func (in AllocationInput) BankAmountCents() int64 {
	var total int64
	for _, i := range in.Invoices {
		total += i.AmountCents
	}
	for _, r := range in.Residuals {
		total -= r.AmountCents
	}
	return total
}

// Allocation is a posted settlement, kept after undo for the audit trail.
type Allocation struct {
	ID              int64            `json:"id"`
	Direction       string           `json:"direction"`
	BankTxnID       *int64           `json:"bank_txn_id"`
	Date            string           `json:"date"`
	BankAmountCents int64            `json:"bank_amount_cents"`
	JournalEntryID  int64            `json:"journal_entry_id"`
	Memo            string           `json:"memo"`
	CreatedBy       *int64           `json:"created_by"`
	CreatedAt       string           `json:"created_at"`
	UndoneAt        string           `json:"undone_at,omitempty"`
	UndoneBy        *int64           `json:"undone_by,omitempty"`
	UndoReason      string           `json:"undo_reason,omitempty"`
	ReversalEntryID *int64           `json:"reversal_entry_id,omitempty"`
	Lines           []AllocationLine `json:"lines"`
}

// Active reports whether the allocation has not been undone.
func (a Allocation) Active() bool { return a.ReversalEntryID == nil }

// AllocationLine is one invoice or residual line of an allocation.
type AllocationLine struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	InvoiceID    *int64 `json:"invoice_id,omitempty"`
	InvoiceLabel string `json:"invoice_label,omitempty"`
	PaymentID    *int64 `json:"payment_id,omitempty"`
	AmountCents  int64  `json:"amount_cents"`
	ResidualKind string `json:"residual_kind,omitempty"`
	AccountID    *int64 `json:"account_id,omitempty"`
	AccountCode  string `json:"account_code,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// OpenInvoice is an invoice with an amount left to settle.
type OpenInvoice struct {
	Kind             string `json:"kind"`
	ID               int64  `json:"id"`
	Number           string `json:"number"`
	Party            string `json:"party"`
	Date             string `json:"date"`
	DueDate          string `json:"due_date"`
	Reference        string `json:"reference"`
	GrossCents       int64  `json:"gross_cents"`
	CreditedCents    int64  `json:"credited_cents"`
	PaidCents        int64  `json:"paid_cents"`
	OutstandingCents int64  `json:"outstanding_cents"`
	Opening          bool   `json:"opening"`
}

// Label names the invoice for lists and journal lines.
func (o OpenInvoice) Label() string {
	if o.Number != "" {
		return fmt.Sprintf("%s — %s (%s)", o.Number, o.Party, o.Date)
	}
	return fmt.Sprintf("%s (%s)", o.Party, o.Date)
}

// MatchKind returns the bank match kind of the invoice.
func (o OpenInvoice) MatchKind() string {
	if o.Kind == DirectionPurchase {
		return "purchase_invoice"
	}
	return "sales_invoice"
}

const openSalesSQL = `SELECT s.id, COALESCE(s.number, NULLIF(s.opening_ref, ''), ''), s.customer_name, s.date, s.due_date,
	COALESCE((SELECT r.reference FROM sales_payment_references r WHERE r.invoice_id = s.id), ''),
	s.total_gross_cents,
	COALESCE((SELECT -SUM(c.total_gross_cents) FROM sales_credit_notes c WHERE c.invoice_id = s.id), 0),
	COALESCE((SELECT SUM(p.amount_cents) FROM payments p WHERE p.kind = 'sales' AND p.invoice_id = s.id AND p.reversal_entry_id IS NULL), 0),
	s.opening_id IS NOT NULL
	FROM sales_invoices s WHERE s.status = 'sent'`

const openPurchasesSQL = `SELECT p.id, p.invoice_ref, p.supplier_name, p.date, p.due_date, p.invoice_ref, p.total_gross_cents, 0,
	` + PurchasePaidSQL + `, p.opening_id IS NOT NULL
	FROM purchase_invoices p WHERE p.status = 'unpaid'`

// ListOpenInvoices returns open sales ("sales") or purchase ("purchase")
// invoices with a positive outstanding amount, oldest first.
func ListOpenInvoices(ctx context.Context, q ledger.Querier, direction string) ([]OpenInvoice, error) {
	query := openSalesSQL
	switch direction {
	case DirectionSales:
	case DirectionPurchase:
		query = openPurchasesSQL
	default:
		return nil, fmt.Errorf("%w: direction %q", ErrAllocationInvalid, direction)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY 4 ASC, 1 ASC`)
	if err != nil {
		return nil, fmt.Errorf("list open invoices: %w", err)
	}
	defer rows.Close()
	var out []OpenInvoice
	for rows.Next() {
		o := OpenInvoice{Kind: direction}
		if err := rows.Scan(&o.ID, &o.Number, &o.Party, &o.Date, &o.DueDate, &o.Reference,
			&o.GrossCents, &o.CreditedCents, &o.PaidCents, &o.Opening); err != nil {
			return nil, fmt.Errorf("scan open invoice: %w", err)
		}
		o.OutstandingCents = o.GrossCents - o.CreditedCents - o.PaidCents
		if o.OutstandingCents > 0 {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

// GetOpenInvoice loads one invoice's settlement state, open or not.
func GetOpenInvoice(ctx context.Context, q ledger.Querier, direction string, id int64) (OpenInvoice, string, error) {
	query, notFound := strings.Replace(openSalesSQL, "WHERE s.status = 'sent'", "WHERE s.id = ?", 1), ErrSalesInvoiceNotFound
	statusSQL := `SELECT status, journal_entry_id IS NOT NULL FROM sales_invoices WHERE id = ?`
	if direction == DirectionPurchase {
		query, notFound = strings.Replace(openPurchasesSQL, "WHERE p.status = 'unpaid'", "WHERE p.id = ?", 1), ErrPurchaseInvoiceNotFound
		statusSQL = `SELECT status, journal_entry_id IS NOT NULL FROM purchase_invoices WHERE id = ?`
	} else if direction != DirectionSales {
		return OpenInvoice{}, "", fmt.Errorf("%w: direction %q", ErrAllocationInvalid, direction)
	}
	o := OpenInvoice{Kind: direction}
	err := q.QueryRowContext(ctx, query, id).Scan(&o.ID, &o.Number, &o.Party, &o.Date, &o.DueDate, &o.Reference,
		&o.GrossCents, &o.CreditedCents, &o.PaidCents, &o.Opening)
	if errors.Is(err, sql.ErrNoRows) {
		return OpenInvoice{}, "", notFound
	}
	if err != nil {
		return OpenInvoice{}, "", fmt.Errorf("load invoice %d: %w", id, err)
	}
	o.OutstandingCents = o.GrossCents - o.CreditedCents - o.PaidCents
	var status string
	var posted bool
	if err := q.QueryRowContext(ctx, statusSQL, id).Scan(&status, &posted); err != nil {
		return OpenInvoice{}, "", fmt.Errorf("load invoice status %d: %w", id, err)
	}
	if !posted && status != "draft" {
		status = "unposted"
	}
	return o, status, nil
}

// RecomputeInvoiceStatus derives an open/paid invoice's status from the
// payments still applied: paid when nothing is outstanding, otherwise open.
// Draft, credited and reversed invoices are left unchanged.
func RecomputeInvoiceStatus(ctx context.Context, tx *sql.Tx, kind string, id int64) (string, error) {
	o, status, err := GetOpenInvoice(ctx, tx, kind, id)
	if err != nil {
		return "", err
	}
	table, open := "sales_invoices", "sent"
	if kind == DirectionPurchase {
		table, open = "purchase_invoices", "unpaid"
	}
	if status != open && status != "paid" {
		return status, nil
	}
	next := open
	if o.OutstandingCents <= 0 && o.PaidCents > 0 {
		next = "paid"
	}
	if next != status {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET status = ? WHERE id = ?`, next, id); err != nil {
			return "", fmt.Errorf("update invoice status: %w", err)
		}
	}
	return next, nil
}

type plannedInvoice struct {
	OpenInvoice
	amount int64
}

type plannedResidual struct {
	AllocationResidual
	account ledger.Account
}

func validateAllocation(ctx context.Context, tx *sql.Tx, in AllocationInput) ([]plannedInvoice, []plannedResidual, error) {
	if in.Direction != DirectionSales && in.Direction != DirectionPurchase {
		return nil, nil, fmt.Errorf("%w: direction must be sales or purchase", ErrAllocationInvalid)
	}
	if _, err := time.Parse(time.DateOnly, strings.TrimSpace(in.Date)); err != nil {
		return nil, nil, ledger.ErrInvalidDate
	}
	if len(in.Invoices) == 0 && len(in.Residuals) == 0 {
		return nil, nil, fmt.Errorf("%w: allocate an amount to at least one invoice", ErrAllocationInvalid)
	}
	open, closed := "sent", "issued and unpaid"
	if in.Direction == DirectionPurchase {
		open, closed = "unpaid", "unpaid"
	}
	seen := map[int64]bool{}
	invoices := make([]plannedInvoice, 0, len(in.Invoices))
	var total int64
	for _, a := range in.Invoices {
		if a.AmountCents <= 0 {
			return nil, nil, fmt.Errorf("%w: the amount for invoice %d must be positive", ErrAllocationInvalid, a.InvoiceID)
		}
		if seen[a.InvoiceID] {
			return nil, nil, fmt.Errorf("%w: invoice %d is listed twice", ErrAllocationInvalid, a.InvoiceID)
		}
		seen[a.InvoiceID] = true
		o, status, err := GetOpenInvoice(ctx, tx, in.Direction, a.InvoiceID)
		if err != nil {
			return nil, nil, err
		}
		if status != open {
			return nil, nil, fmt.Errorf("%w: invoice %s is %s; only %s invoices take payments", ErrInvalidStatusTransition, o.Label(), status, closed)
		}
		if a.AmountCents > o.OutstandingCents {
			return nil, nil, fmt.Errorf("%w: %s on invoice %s exceeds its outstanding %s",
				ErrOverAllocation, money.FormatEUR(a.AmountCents, "en"), o.Label(), money.FormatEUR(o.OutstandingCents, "en"))
		}
		if a.AmountCents > math.MaxInt64/4-total {
			return nil, nil, ledger.ErrAmountOverflow
		}
		total += a.AmountCents
		invoices = append(invoices, plannedInvoice{OpenInvoice: o, amount: a.AmountCents})
	}
	residuals := make([]plannedResidual, 0, len(in.Residuals))
	for _, r := range in.Residuals {
		r.Kind, r.Reason = strings.TrimSpace(r.Kind), strings.TrimSpace(r.Reason)
		if !validResidualKind(r.Kind) {
			return nil, nil, fmt.Errorf("%w: residual kind must be one of %s", ErrAllocationInvalid, strings.Join(ResidualKinds, ", "))
		}
		if r.AmountCents == 0 || r.AmountCents > math.MaxInt64/4 || r.AmountCents < -math.MaxInt64/4 {
			return nil, nil, fmt.Errorf("%w: the %s amount must be non-zero", ErrAllocationInvalid, r.Kind)
		}
		if r.Kind == "write_off" {
			if r.AmountCents < 0 {
				return nil, nil, fmt.Errorf("%w: a write-off settles an invoice without cash and must be positive", ErrAllocationInvalid)
			}
			if r.Reason == "" {
				return nil, nil, fmt.Errorf("%w: a write-off needs a reason", ErrAllocationInvalid)
			}
			if len(invoices) == 0 {
				return nil, nil, fmt.Errorf("%w: a write-off must settle an invoice", ErrAllocationInvalid)
			}
		}
		acc, err := ledger.GetAccountByID(ctx, tx, r.AccountID)
		if err != nil {
			return nil, nil, err
		}
		// "other" classifies an unapplied bank remainder like a direct bank
		// entry (e.g. owner equity or a liability); the rest are P&L items.
		pl := acc.Type == "income" || acc.Type == "expense"
		if acc.Archived || acc.IsVATAccount || acc.IsBank || acc.JournalControl() || (!pl && r.Kind != "other") {
			return nil, nil, fmt.Errorf("%w: %s %s; classify a difference to an active income or expense account", ledger.ErrAccountRole, acc.Code, acc.NameEN)
		}
		residuals = append(residuals, plannedResidual{AllocationResidual: r, account: acc})
		total -= r.AmountCents
	}
	switch {
	case total < 0:
		return nil, nil, fmt.Errorf("%w: the residuals exceed the invoices settled; the cash moved cannot be negative", ErrAllocationInvalid)
	case total == 0 && in.BankTxnID != nil:
		return nil, nil, fmt.Errorf("%w: a bank allocation must move a positive amount", ErrAllocationInvalid)
	case total > 0 && len(invoices) == 0 && in.BankTxnID == nil:
		return nil, nil, fmt.Errorf("%w: classify cash without an invoice with a bank entry", ErrAllocationInvalid)
	case total == 0 && len(invoices) == 0:
		return nil, nil, fmt.Errorf("%w: nothing to settle", ErrAllocationInvalid)
	}
	return invoices, residuals, nil
}

// ApplyAllocationTx posts one settlement entry inside tx: the bank leg (cash
// moved), one AR/AP leg per invoice and one leg per residual, records the
// allocation and payments, and derives each invoice's status. The caller
// owns the bank transaction checks and linkage.
func ApplyAllocationTx(ctx context.Context, tx *sql.Tx, in AllocationInput, userID *int64) (Allocation, error) {
	invoices, residuals, err := validateAllocation(ctx, tx, in)
	if err != nil {
		return Allocation{}, err
	}
	date := strings.TrimSpace(in.Date)
	bankAmount := in.BankAmountCents()
	sales := in.Direction == DirectionSales
	controlCode := "1700"
	if !sales {
		controlCode = "2800"
	}
	control, err := ledger.RequirePostingAccount(ctx, tx, controlCode)
	if err != nil {
		return Allocation{}, err
	}
	bankAcc, err := ledger.RequirePostingAccount(ctx, tx, "1910")
	if err != nil {
		return Allocation{}, err
	}

	var allocID int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) + 1 FROM payment_allocations`).Scan(&allocID); err != nil {
		return Allocation{}, fmt.Errorf("allocate payment allocation id: %w", err)
	}
	labels := make([]string, 0, len(invoices))
	var lines []ledger.PostingInput
	// side returns a posting for amount on the side that increases the
	// bank-side total when positive (debit for sales, credit for purchases).
	side := func(accountID, amount int64, desc string, bankSide bool) ledger.PostingInput {
		debit := sales == bankSide
		if amount < 0 {
			amount, debit = -amount, !debit
		}
		if debit {
			return ledger.PostingInput{AccountID: accountID, DebitCents: amount, Description: desc}
		}
		return ledger.PostingInput{AccountID: accountID, CreditCents: amount, Description: desc}
	}
	if bankAmount > 0 {
		lines = append(lines, side(bankAcc.ID, bankAmount, strings.TrimSpace(in.Memo), true))
	}
	for _, inv := range invoices {
		label := inv.Number
		if label == "" {
			label = inv.Party
		}
		labels = append(labels, label)
		lines = append(lines, side(control.ID, inv.amount, label, false))
	}
	for _, r := range residuals {
		desc := r.Kind
		if r.Reason != "" {
			desc += ": " + r.Reason
		}
		lines = append(lines, side(r.account.ID, r.AmountCents, desc, true))
	}
	if len(lines) < 2 {
		return Allocation{}, fmt.Errorf("%w: nothing to post", ErrAllocationInvalid)
	}
	desc := "Payment received"
	if !sales {
		desc = "Payment to supplier"
	}
	if len(labels) > 0 {
		desc += " — " + strings.Join(labels, ", ")
	} else {
		desc += " — unapplied amount classified"
	}
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date: date, Description: desc, Memo: strings.TrimSpace(in.Memo),
		SourceType: ledger.SourcePaymentAllocation, SourceID: &allocID, CreatedBy: userID, Lines: lines,
	})
	if err != nil {
		return Allocation{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO payment_allocations (id, direction, bank_txn_id, date, bank_amount_cents, journal_entry_id, memo, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		allocID, in.Direction, in.BankTxnID, date, bankAmount, entryID, strings.TrimSpace(in.Memo), userID, now); err != nil {
		return Allocation{}, fmt.Errorf("insert payment allocation: %w", err)
	}
	var detail []string
	for _, inv := range invoices {
		res, insErr := tx.ExecContext(ctx,
			`INSERT INTO payments (kind, invoice_id, date, amount_cents, bank_txn_id, journal_entry_id, created_at, created_by, allocation_id)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.Direction, inv.ID, date, inv.amount, in.BankTxnID, entryID, now, userID, allocID)
		if insErr != nil {
			return Allocation{}, fmt.Errorf("insert payment: %w", insErr)
		}
		paymentID, idErr := res.LastInsertId()
		if idErr != nil {
			return Allocation{}, fmt.Errorf("payment id: %w", idErr)
		}
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO payment_allocation_lines (allocation_id, line_kind, invoice_id, payment_id, amount_cents) VALUES (?, 'invoice', ?, ?, ?)`,
			allocID, inv.ID, paymentID, inv.amount); err != nil {
			return Allocation{}, fmt.Errorf("insert allocation line: %w", err)
		}
		status, stErr := RecomputeInvoiceStatus(ctx, tx, in.Direction, inv.ID)
		if stErr != nil {
			return Allocation{}, stErr
		}
		table := "sales_invoices"
		if !sales {
			table = "purchase_invoices"
		}
		invID := inv.ID
		left := inv.OutstandingCents - inv.amount
		if err = ledger.WriteAudit(ctx, tx, userID, in.Direction+"_payment_applied", table, &invID,
			fmt.Sprintf("%s: %d cents by allocation %d (entry %d), outstanding %d, status %s", inv.Label(), inv.amount, allocID, entryID, left, status)); err != nil {
			return Allocation{}, err
		}
		detail = append(detail, fmt.Sprintf("%s %d", inv.Label(), inv.amount))
	}
	for _, r := range residuals {
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO payment_allocation_lines (allocation_id, line_kind, amount_cents, residual_kind, account_id, reason) VALUES (?, 'residual', ?, ?, ?, ?)`,
			allocID, r.AmountCents, r.Kind, r.account.ID, r.Reason); err != nil {
			return Allocation{}, fmt.Errorf("insert allocation residual: %w", err)
		}
		detail = append(detail, fmt.Sprintf("%s %d on %s", r.Kind, r.AmountCents, r.account.Code))
		if r.Kind == "write_off" {
			if err = ledger.WriteAudit(ctx, tx, userID, "invoice_written_off", "payment_allocations", &allocID,
				fmt.Sprintf("%d cents to %s — %s", r.AmountCents, r.account.Code, r.Reason)); err != nil {
				return Allocation{}, err
			}
		}
	}
	bankNote := "manual"
	if in.BankTxnID != nil {
		bankNote = fmt.Sprintf("bank transaction %d", *in.BankTxnID)
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "payment_allocated", "payment_allocations", &allocID,
		fmt.Sprintf("%s %s, bank %d cents, entry %d: %s", in.Direction, bankNote, bankAmount, entryID, strings.Join(detail, "; "))); err != nil {
		return Allocation{}, err
	}
	return GetAllocation(ctx, tx, allocID)
}

// UndoAllocationTx reverses an allocation's entry through the payment undo
// workflow, marks its payments undone and re-derives each invoice's status.
// The allocation row stays with the undo actor, time and reason. The caller
// refreshes any bank transaction linkage.
func UndoAllocationTx(ctx context.Context, tx *sql.Tx, id int64, date string, userID *int64, reason string) (Allocation, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Allocation{}, ledger.ErrReasonRequired
	}
	a, err := GetAllocation(ctx, tx, id)
	if err != nil {
		return Allocation{}, err
	}
	if !a.Active() {
		return Allocation{}, ErrAllocationUndone
	}
	if strings.TrimSpace(date) == "" {
		date = a.Date
	}
	revID, err := tax.ReverseManagedEntry(ctx, tx, a.JournalEntryID, date, userID, reason, ledger.SourcePaymentAllocation)
	if err != nil {
		return Allocation{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err = tx.ExecContext(ctx, `UPDATE payments SET reversal_entry_id = ? WHERE allocation_id = ? AND reversal_entry_id IS NULL`, revID, id); err != nil {
		return Allocation{}, fmt.Errorf("mark allocation payments undone: %w", err)
	}
	if _, err = tx.ExecContext(ctx,
		`UPDATE payment_allocations SET undone_at = ?, undone_by = ?, undo_reason = ?, reversal_entry_id = ? WHERE id = ?`,
		now, userID, reason, revID, id); err != nil {
		return Allocation{}, fmt.Errorf("mark allocation undone: %w", err)
	}
	table := "sales_invoices"
	if a.Direction == DirectionPurchase {
		table = "purchase_invoices"
	}
	for _, l := range a.Lines {
		if l.InvoiceID == nil {
			continue
		}
		status, stErr := RecomputeInvoiceStatus(ctx, tx, a.Direction, *l.InvoiceID)
		if stErr != nil {
			return Allocation{}, stErr
		}
		if err = ledger.WriteAudit(ctx, tx, userID, a.Direction+"_payment_undone", table, l.InvoiceID,
			fmt.Sprintf("allocation %d, %d cents, entry %d -> reversal %d, status %s — %s", id, l.AmountCents, a.JournalEntryID, revID, status, reason)); err != nil {
			return Allocation{}, err
		}
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "payment_allocation_undone", "payment_allocations", &id,
		fmt.Sprintf("entry %d -> reversal %d — %s", a.JournalEntryID, revID, reason)); err != nil {
		return Allocation{}, err
	}
	return GetAllocation(ctx, tx, id)
}

// RecordManualPayment applies a payment without a bank statement row, such as
// a partial payment recorded by hand. It can be linked to a bank row later.
func RecordManualPayment(ctx context.Context, db *sql.DB, in AllocationInput, userID *int64) (Allocation, error) {
	if in.BankTxnID != nil {
		return Allocation{}, fmt.Errorf("%w: use the bank allocation for bank rows", ErrAllocationInvalid)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Allocation{}, fmt.Errorf("begin manual payment: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	a, err := ApplyAllocationTx(ctx, tx, in, userID)
	if err != nil {
		return Allocation{}, err
	}
	if err = tx.Commit(); err != nil {
		return Allocation{}, fmt.Errorf("commit manual payment: %w", err)
	}
	return a, nil
}

const allocationColumns = `id, direction, bank_txn_id, date, bank_amount_cents, journal_entry_id, memo, created_by, created_at,
	COALESCE(undone_at, ''), undone_by, undo_reason, reversal_entry_id`

func scanAllocation(scan func(...any) error) (Allocation, error) {
	var a Allocation
	var bankTxn, createdBy, undoneBy, rev sql.NullInt64
	if err := scan(&a.ID, &a.Direction, &bankTxn, &a.Date, &a.BankAmountCents, &a.JournalEntryID, &a.Memo, &createdBy,
		&a.CreatedAt, &a.UndoneAt, &undoneBy, &a.UndoReason, &rev); err != nil {
		return Allocation{}, err
	}
	a.BankTxnID, a.CreatedBy, a.UndoneBy, a.ReversalEntryID = nullInt64Ptr(bankTxn), nullInt64Ptr(createdBy), nullInt64Ptr(undoneBy), nullInt64Ptr(rev)
	return a, nil
}

// GetAllocation loads an allocation with its lines.
func GetAllocation(ctx context.Context, q ledger.Querier, id int64) (Allocation, error) {
	a, err := scanAllocation(q.QueryRowContext(ctx, `SELECT `+allocationColumns+` FROM payment_allocations WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Allocation{}, ErrAllocationNotFound
	}
	if err != nil {
		return Allocation{}, fmt.Errorf("load payment allocation %d: %w", id, err)
	}
	if a.Lines, err = allocationLines(ctx, q, a); err != nil {
		return Allocation{}, err
	}
	return a, nil
}

// AllocationByEntry returns the allocation posted as journal entry entryID.
func AllocationByEntry(ctx context.Context, q ledger.Querier, entryID int64) (Allocation, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM payment_allocations WHERE journal_entry_id = ?`, entryID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Allocation{}, ErrAllocationNotFound
	}
	if err != nil {
		return Allocation{}, fmt.Errorf("find allocation by entry: %w", err)
	}
	return GetAllocation(ctx, q, id)
}

func allocationLines(ctx context.Context, q ledger.Querier, a Allocation) ([]AllocationLine, error) {
	table, label := "sales_invoices", "COALESCE(i.number, NULLIF(i.opening_ref, ''), i.customer_name)"
	if a.Direction == DirectionPurchase {
		table, label = "purchase_invoices", "COALESCE(NULLIF(i.invoice_ref, ''), i.supplier_name)"
	}
	rows, err := q.QueryContext(ctx, `SELECT l.id, l.line_kind, l.invoice_id, COALESCE(`+label+`, ''), l.payment_id, l.amount_cents,
		l.residual_kind, l.account_id, COALESCE(acc.code, ''), l.reason
		FROM payment_allocation_lines l
		LEFT JOIN `+table+` i ON i.id = l.invoice_id
		LEFT JOIN accounts acc ON acc.id = l.account_id
		WHERE l.allocation_id = ? ORDER BY l.id`, a.ID)
	if err != nil {
		return nil, fmt.Errorf("load allocation lines: %w", err)
	}
	defer rows.Close()
	var out []AllocationLine
	for rows.Next() {
		var l AllocationLine
		var inv, pay, acc sql.NullInt64
		if err := rows.Scan(&l.ID, &l.Kind, &inv, &l.InvoiceLabel, &pay, &l.AmountCents, &l.ResidualKind, &acc, &l.AccountCode, &l.Reason); err != nil {
			return nil, fmt.Errorf("scan allocation line: %w", err)
		}
		l.InvoiceID, l.PaymentID, l.AccountID = nullInt64Ptr(inv), nullInt64Ptr(pay), nullInt64Ptr(acc)
		out = append(out, l)
	}
	return out, rows.Err()
}

// ListAllocationsForBankTxn returns a bank row's allocations, oldest first, including undone ones.
func ListAllocationsForBankTxn(ctx context.Context, q ledger.Querier, txnID int64) ([]Allocation, error) {
	return listAllocations(ctx, q, `SELECT `+allocationColumns+` FROM payment_allocations WHERE bank_txn_id = ? ORDER BY id`, txnID)
}

// ListUnlinkedManualAllocations returns active manual allocations of a
// direction that are not yet linked to a bank row.
func ListUnlinkedManualAllocations(ctx context.Context, q ledger.Querier, direction string) ([]Allocation, error) {
	return listAllocations(ctx, q, `SELECT `+allocationColumns+` FROM payment_allocations
		WHERE bank_txn_id IS NULL AND reversal_entry_id IS NULL AND bank_amount_cents > 0 AND direction = ? ORDER BY date, id`, direction)
}

func listAllocations(ctx context.Context, q ledger.Querier, query string, args ...any) ([]Allocation, error) {
	out, err := scanAllocations(ctx, q, query, args...)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Lines, err = allocationLines(ctx, q, out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// scanAllocations reads the headers first so the rows are closed before lines are queried.
func scanAllocations(ctx context.Context, q ledger.Querier, query string, args ...any) ([]Allocation, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list payment allocations: %w", err)
	}
	defer rows.Close()
	var out []Allocation
	for rows.Next() {
		a, scanErr := scanAllocation(rows.Scan)
		if scanErr != nil {
			return nil, fmt.Errorf("scan payment allocation: %w", scanErr)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// InvoicePayment is a payment applied to an invoice, kept after undo.
type InvoicePayment struct {
	ID              int64  `json:"id"`
	Date            string `json:"date"`
	AmountCents     int64  `json:"amount_cents"`
	BankTxnID       *int64 `json:"bank_txn_id"`
	JournalEntryID  *int64 `json:"journal_entry_id"`
	AllocationID    *int64 `json:"allocation_id"`
	ReversalEntryID *int64 `json:"reversal_entry_id"`
	UndoReason      string `json:"undo_reason,omitempty"`
}

// Undone reports whether the payment was reversed.
func (p InvoicePayment) Undone() bool { return p.ReversalEntryID != nil }

// ListInvoicePayments returns the payments applied to an invoice, oldest first.
func ListInvoicePayments(ctx context.Context, q ledger.Querier, kind string, invoiceID int64) ([]InvoicePayment, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.id, p.date, p.amount_cents, p.bank_txn_id, p.journal_entry_id, p.allocation_id,
		p.reversal_entry_id, COALESCE(a.undo_reason, '')
		FROM payments p LEFT JOIN payment_allocations a ON a.id = p.allocation_id
		WHERE p.kind = ? AND p.invoice_id = ? ORDER BY p.date, p.id`, kind, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("list invoice payments: %w", err)
	}
	defer rows.Close()
	var out []InvoicePayment
	for rows.Next() {
		var p InvoicePayment
		var bank, entry, alloc, rev sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Date, &p.AmountCents, &bank, &entry, &alloc, &rev, &p.UndoReason); err != nil {
			return nil, fmt.Errorf("scan invoice payment: %w", err)
		}
		p.BankTxnID, p.JournalEntryID, p.AllocationID, p.ReversalEntryID = nullInt64Ptr(bank), nullInt64Ptr(entry), nullInt64Ptr(alloc), nullInt64Ptr(rev)
		out = append(out, p)
	}
	return out, rows.Err()
}
