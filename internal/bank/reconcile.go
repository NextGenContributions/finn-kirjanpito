package bank

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

var (
	// ErrNoValidRows indicates a CSV import contained zero valid rows.
	ErrNoValidRows = errors.New("no valid bank rows to import")
	// ErrTxnNotFound indicates no bank transaction matched the requested ID.
	ErrTxnNotFound = errors.New("bank transaction not found")
	// ErrTxnAlreadyMatched indicates the bank transaction has already been reconciled or ignored.
	ErrTxnAlreadyMatched = errors.New("bank transaction is already reconciled")
	// ErrMatchMismatch indicates invoice status, direction, or amount does not match the bank transaction.
	ErrMatchMismatch = errors.New("invoice amount, status, or direction does not match bank transaction")
	// ErrMatchReference indicates the verified reference is for another document.
	ErrMatchReference = errors.New("bank reference belongs to a different issued document")
	// ErrInvalidMatchKind indicates an unsupported match kind.
	ErrInvalidMatchKind = errors.New("invalid match kind")
	// ErrInvalidAccountChoice indicates an invalid account selection for creating an entry.
	ErrInvalidAccountChoice = errors.New("invalid target account")
	// ErrIgnoreReasonRequired indicates ignoring a transaction requires a non-empty reason.
	ErrIgnoreReasonRequired = errors.New("ignore reason is required")
)

// BankTransaction represents a row in bank_transactions.
type BankTransaction struct {
	ID                int64
	ImportID          *int64
	Date              string
	AmountCents       int64
	Description       string
	Reference         string
	Counterparty      string
	Message           string
	ArchivedReference string
	SourceLine        *int64
	MatchedType       string
	MatchedID         *int64
	JournalEntryID    *int64
	ImportedAt        string
	// AllocatedCents is the part (without sign) applied by active payment allocations.
	AllocatedCents int64
}

// MatchSuggestion is a rule-based candidate invoice for reconciling a bank transaction.
type MatchSuggestion struct {
	Kind        string // "sales_invoice" or "purchase_invoice"
	ID          int64
	Label       string
	Date        string
	AmountCents int64
	Score       int
	// Partial marks a verified-reference candidate whose outstanding differs
	// from the unapplied bank amount; it needs an allocation, not a match.
	Partial bool
}

// TransactionView pairs a BankTransaction with its rule-based match suggestions.
type TransactionView struct {
	BankTransaction
	Suggestions []MatchSuggestion
}

// ReconcileStatus compares ledger account 1910 balance against the latest imported statement closing balance.
type ReconcileStatus struct {
	Ledger1910Cents       int64
	HasLatestImport       bool
	LatestImport          *BankImport
	StatementClosingCents *int64
	Mismatch              bool
	DiffCents             int64
}

// ListTransactions returns bank transactions filtered by "unmatched", "matched", or "all",
// attaching rule-based invoice suggestions for unmatched rows.
func ListTransactions(ctx context.Context, q ledger.Querier, filter string) ([]TransactionView, error) {
	where := ""
	switch filter {
	case "unmatched":
		where = "AND matched_type = ''"
	case "matched":
		where = "AND matched_type != ''"
	case "matched_only":
		where = "AND matched_type NOT IN ('', 'ignored')"
	case "ignored":
		where = "AND matched_type = 'ignored'"
	}

	query := fmt.Sprintf(`
		SELECT id, import_id, date, amount_cents, description, reference, matched_type, matched_id, journal_entry_id, imported_at,
			counterparty, message, archived_reference, source_line, `+allocatedSQL+`
		FROM bank_transactions
		WHERE deleted_at IS NULL %s
		ORDER BY date DESC, id DESC
		LIMIT 500
	`, where)

	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list bank transactions: %w", err)
	}
	defer rows.Close()

	var txns []BankTransaction
	for rows.Next() {
		var t BankTransaction
		var impID, mID, jeID, sourceLine sql.NullInt64
		if scanErr := rows.Scan(
			&t.ID, &impID, &t.Date, &t.AmountCents, &t.Description, &t.Reference,
			&t.MatchedType, &mID, &jeID, &t.ImportedAt, &t.Counterparty, &t.Message, &t.ArchivedReference, &sourceLine, &t.AllocatedCents,
		); scanErr != nil {
			return nil, fmt.Errorf("scan bank transaction: %w", scanErr)
		}
		t.ImportID = nullInt64Ptr(impID)
		t.MatchedID = nullInt64Ptr(mID)
		t.JournalEntryID = nullInt64Ptr(jeID)
		t.SourceLine = nullInt64Ptr(sourceLine)
		txns = append(txns, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bank transactions: %w", err)
	}

	out := make([]TransactionView, 0, len(txns))
	for _, t := range txns {
		tv := TransactionView{BankTransaction: t}
		if t.MatchedType == "" {
			sugs, sugErr := SuggestMatches(ctx, q, t)
			if sugErr != nil {
				return nil, sugErr
			}
			tv.Suggestions = sugs
		}
		out = append(out, tv)
	}
	return out, nil
}

// SuggestMatches ranks open invoices for the unapplied bank amount. A known
// incoming reference identifies the only candidate, as a partial allocation
// when amounts differ; otherwise only exact outstanding amounts are proposed
// and equal candidates stay ambiguous for the user to choose.
func SuggestMatches(ctx context.Context, q ledger.Querier, txn BankTransaction) ([]MatchSuggestion, error) {
	if txn.MatchedType != "" || txn.AmountCents == 0 || txn.RemainingCents() <= 0 {
		return nil, nil
	}
	remaining := txn.RemainingCents()

	descLower := strings.ToLower(txn.Description)
	refLower := strings.ToLower(txn.Reference)
	var out []MatchSuggestion

	if txn.AmountCents > 0 {
		id, claimed, err := invoicing.FindSalesPaymentReference(ctx, q, txn.Reference)
		if err != nil {
			return nil, err
		}
		if claimed {
			if id == 0 {
				return nil, nil
			}
			inv, loadErr := invoicing.GetSalesInvoice(ctx, q, id)
			if loadErr != nil {
				return nil, loadErr
			}
			outstanding := inv.OutstandingGrossCents()
			if inv.Status != "sent" || outstanding <= 0 {
				return nil, nil
			}
			return []MatchSuggestion{{
				Kind: "sales_invoice", ID: id, Date: inv.Date, AmountCents: min(outstanding, remaining), Score: 100,
				Label:   fmt.Sprintf("%s — %s (%s)", inv.Number, inv.CustomerName, inv.Date),
				Partial: outstanding != remaining || txn.AllocatedCents > 0,
			}}, nil
		}
		rows, err := q.QueryContext(
			ctx,
			`SELECT id, number, customer_name, date, outstanding FROM (
			   SELECT s.id, COALESCE(s.number, NULLIF(s.opening_ref, ''), '') AS number, s.customer_name, s.date,
			          s.total_gross_cents + COALESCE((SELECT SUM(c.total_gross_cents) FROM sales_credit_notes c WHERE c.invoice_id = s.id), 0)
			          - COALESCE((SELECT SUM(p.amount_cents) FROM payments p WHERE p.kind = 'sales' AND p.invoice_id = s.id AND p.reversal_entry_id IS NULL), 0) AS outstanding
			   FROM sales_invoices s WHERE s.status = 'sent')
			 WHERE outstanding = ?
			 ORDER BY date ASC, id ASC`,
			remaining,
		)
		if err != nil {
			return nil, fmt.Errorf("suggest sales matches: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var id, gross int64
			var number, customer, date string
			if scanErr := rows.Scan(&id, &number, &customer, &date, &gross); scanErr != nil {
				return nil, fmt.Errorf("scan sales match: %w", scanErr)
			}
			score := scoreMatch(descLower, refLower, number, customer)
			out = append(out, MatchSuggestion{
				Kind:        "sales_invoice",
				ID:          id,
				Label:       fmt.Sprintf("%s — %s (%s)", number, customer, date),
				Date:        date,
				AmountCents: gross,
				Score:       score,
				Partial:     txn.AllocatedCents > 0,
			})
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate sales matches: %w", err)
		}
	} else {
		rows, err := q.QueryContext(
			ctx,
			`SELECT id, supplier_name, invoice_ref, date, outstanding FROM (
			   SELECT p.id, p.supplier_name, p.invoice_ref, p.date, p.total_gross_cents - `+invoicing.PurchasePaidSQL+` AS outstanding
			   FROM purchase_invoices p WHERE p.status = 'unpaid')
			 WHERE outstanding = ?
			 ORDER BY date ASC, id ASC`,
			remaining,
		)
		if err != nil {
			return nil, fmt.Errorf("suggest purchase matches: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var id, gross int64
			var supplier, ref, date string
			if scanErr := rows.Scan(&id, &supplier, &ref, &date, &gross); scanErr != nil {
				return nil, fmt.Errorf("scan purchase match: %w", scanErr)
			}
			score := scoreMatch(descLower, refLower, ref, supplier)
			label := fmt.Sprintf("%s (%s)", supplier, date)
			if ref != "" {
				label = fmt.Sprintf("%s — %s (%s)", ref, supplier, date)
			}
			out = append(out, MatchSuggestion{
				Kind:        "purchase_invoice",
				ID:          id,
				Label:       label,
				Date:        date,
				AmountCents: gross,
				Score:       score,
				Partial:     txn.AllocatedCents > 0,
			})
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate purchase matches: %w", err)
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Date < out[j].Date
	})
	return out, nil
}

// MatchToInvoice reconciles an unmatched bank transaction with an open sales or purchase invoice
// by marking the invoice paid via invoicing and linking the payment & journal entry to the bank row.
func MatchToInvoice(ctx context.Context, db *sql.DB, txnID int64, kind string, invoiceID int64, userID *int64) (int64, error) {
	if kind != "sales_invoice" && kind != "purchase_invoice" {
		return 0, ErrInvalidMatchKind
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin match invoice: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	txn, err := getTxnInTx(ctx, tx, txnID)
	if err != nil {
		return 0, err
	}
	if txn.MatchedType != "" {
		return 0, ErrTxnAlreadyMatched
	}
	if txn.AllocatedCents > 0 {
		return 0, ErrTxnAllocated
	}

	var entryID int64
	switch kind {
	case "sales_invoice":
		if txn.AmountCents <= 0 {
			return 0, ErrMatchMismatch
		}
		id, claimed, refErr := invoicing.FindSalesPaymentReference(ctx, tx, txn.Reference)
		if refErr != nil {
			return 0, refErr
		}
		if claimed && id != invoiceID {
			return 0, ErrMatchReference
		}
		inv, invErr := invoicing.GetSalesInvoice(ctx, tx, invoiceID)
		if invErr != nil {
			return 0, invErr
		}
		if inv.Status != "sent" || inv.OutstandingGrossCents() != txn.AmountCents {
			return 0, ErrMatchMismatch
		}
		entryID, err = invoicing.MarkSalesInvoicePaidTx(ctx, tx, invoiceID, txn.Date, &txnID, userID)
		if err != nil {
			return 0, err
		}
	case "purchase_invoice":
		if txn.AmountCents >= 0 {
			return 0, ErrMatchMismatch
		}
		inv, invErr := invoicing.GetPurchaseInvoice(ctx, tx, invoiceID)
		if invErr != nil {
			return 0, invErr
		}
		if inv.Status != "unpaid" || inv.OutstandingCents() != -txn.AmountCents {
			return 0, ErrMatchMismatch
		}
		entryID, err = invoicing.MarkPurchasePaidTx(ctx, tx, invoiceID, txn.Date, &txnID, userID)
		if err != nil {
			return 0, err
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE bank_transactions SET matched_type = ?, matched_id = ?, journal_entry_id = ? WHERE id = ?`,
		kind, invoiceID, entryID, txnID,
	); err != nil {
		return 0, fmt.Errorf("update bank_transaction match: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "bank_txn_matched", "bank_transactions", &txnID, fmt.Sprintf("%s #%d", kind, invoiceID)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit match invoice: %w", err)
	}
	return entryID, nil
}

// CreateEntryForTxn posts a direct journal entry between bank account 1910 and accountID
// (e.g. expense, tax liability, or owner equity 2080) and marks the bank transaction matched.
func CreateEntryForTxn(ctx context.Context, db *sql.DB, txnID, accountID int64, description string, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create entry for bank txn: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	txn, err := getTxnInTx(ctx, tx, txnID)
	if err != nil {
		return 0, err
	}
	if txn.MatchedType != "" {
		return 0, ErrTxnAlreadyMatched
	}
	if txn.AllocatedCents > 0 {
		return classifyRemainder(ctx, tx, txn, accountID, description, userID)
	}

	acc1910, err := ledger.GetAccountByCode(ctx, tx, "1910")
	if err != nil {
		return 0, err
	}
	target, err := ledger.GetAccountByID(ctx, tx, accountID)
	if err != nil {
		return 0, err
	}
	if target.ID == acc1910.ID || target.Archived || target.JournalControl() || target.IsVATAccount {
		return 0, ErrInvalidAccountChoice
	}

	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = txn.Description
	}
	if desc == "" {
		return 0, ledger.ErrInvalidDescription
	}

	var lines []ledger.PostingInput
	if txn.AmountCents > 0 {
		lines = []ledger.PostingInput{
			{AccountID: acc1910.ID, DebitCents: txn.AmountCents, Description: desc},
			{AccountID: target.ID, CreditCents: txn.AmountCents, Description: desc},
		}
	} else {
		amt := -txn.AmountCents
		lines = []ledger.PostingInput{
			{AccountID: target.ID, DebitCents: amt, Description: desc},
			{AccountID: acc1910.ID, CreditCents: amt, Description: desc},
		}
	}

	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        txn.Date,
		Description: desc,
		Memo:        txn.Reference,
		SourceType:  "bank_entry",
		SourceID:    &txnID,
		CreatedBy:   userID,
		Lines:       lines,
	})
	if err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE bank_transactions SET matched_type = 'journal_entry', matched_id = ?, journal_entry_id = ? WHERE id = ?`,
		entryID, entryID, txnID,
	); err != nil {
		return 0, fmt.Errorf("link bank_transaction journal entry: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "bank_txn_entry_created", "bank_transactions", &txnID, fmt.Sprintf("%s -> entry #%d", target.Code, entryID)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit create entry for bank txn: %w", err)
	}
	return entryID, nil
}

// IgnoreTxn marks an unmatched bank transaction as matched_type='ignored' without creating a ledger entry.
// A non-empty reason is required and stored in the row's description.
func IgnoreTxn(ctx context.Context, db *sql.DB, txnID int64, reason string, userID *int64) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ErrIgnoreReasonRequired
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ignore bank txn: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	txn, err := getTxnInTx(ctx, tx, txnID)
	if err != nil {
		return err
	}
	if txn.MatchedType != "" {
		return ErrTxnAlreadyMatched
	}
	if txn.AllocatedCents > 0 {
		return ErrTxnAllocated
	}

	updatedDesc := fmt.Sprintf("%s [Ignored: %s]", txn.Description, reason)
	if strings.TrimSpace(txn.Description) == "" {
		updatedDesc = reason
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE bank_transactions
		 SET matched_type = 'ignored', matched_id = NULL, journal_entry_id = NULL, description = ?
		 WHERE id = ?`,
		updatedDesc, txnID,
	); err != nil {
		return fmt.Errorf("ignore bank transaction: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "bank_txn_ignored", "bank_transactions", &txnID, reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit ignore bank txn: %w", err)
	}
	return nil
}

// classifyRemainder posts the unapplied remainder of a partly allocated row
// as an "other" residual allocation, so it is undone the same way.
func classifyRemainder(ctx context.Context, tx *sql.Tx, txn BankTransaction, accountID int64, description string, userID *int64) (int64, error) {
	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = "unapplied bank remainder"
	}
	a, _, err := allocateInTx(ctx, tx, txn.ID, AllocationRequest{Residuals: []invoicing.AllocationResidual{{
		Kind: "other", AmountCents: -txn.RemainingCents(), AccountID: accountID, Reason: desc,
	}}}, userID)
	if err != nil {
		if errors.Is(err, ledger.ErrAccountRole) {
			return 0, ErrInvalidAccountChoice
		}
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit bank remainder entry: %w", err)
	}
	return a.JournalEntryID, nil
}

// CountUnmatchedTransactions returns the number of bank rows needing reconciliation.
func CountUnmatchedTransactions(ctx context.Context, q ledger.Querier) (int, error) {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM bank_transactions WHERE deleted_at IS NULL AND matched_type = ''`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count unmatched bank transactions: %w", err)
	}
	return count, nil
}

// GetReconcileStatus computes account 1910 ledger balance and compares it with the latest
// bank_imports statement closing balance.
func GetReconcileStatus(ctx context.Context, q ledger.Querier) (ReconcileStatus, error) {
	var status ReconcileStatus
	if err := q.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.debit_cents - p.credit_cents), 0)
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 WHERE a.code = '1910'`,
	).Scan(&status.Ledger1910Cents); err != nil {
		return ReconcileStatus{}, fmt.Errorf("query 1910 balance: %w", err)
	}

	imp, err := readImport(q.QueryRowContext(ctx, importSelect+` WHERE i.deleted_at IS NULL ORDER BY i.id DESC LIMIT 1`))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return status, nil
		}
		return ReconcileStatus{}, fmt.Errorf("query latest bank import: %w", err)
	}
	status.HasLatestImport = true
	status.LatestImport = &imp
	status.StatementClosingCents = imp.StatementClosingCents
	if imp.StatementClosingCents != nil {
		status.DiffCents = imp.LedgerDifferenceCents
		status.Mismatch = imp.HasDifference()
	}
	return status, nil
}

func getTxnInTx(ctx context.Context, q ledger.Querier, id int64) (BankTransaction, error) {
	var t BankTransaction
	var impID, mID, jeID sql.NullInt64
	err := q.QueryRowContext(
		ctx,
		`SELECT id, import_id, date, amount_cents, description, reference, matched_type, matched_id, journal_entry_id, imported_at,
			counterparty, message, archived_reference, `+allocatedSQL+`
		 FROM bank_transactions WHERE id = ? AND deleted_at IS NULL`,
		id,
	).Scan(
		&t.ID, &impID, &t.Date, &t.AmountCents, &t.Description, &t.Reference,
		&t.MatchedType, &mID, &jeID, &t.ImportedAt, &t.Counterparty, &t.Message, &t.ArchivedReference, &t.AllocatedCents,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return BankTransaction{}, ErrTxnNotFound
		}
		return BankTransaction{}, fmt.Errorf("get bank transaction %d: %w", id, err)
	}
	t.ImportID = nullInt64Ptr(impID)
	t.MatchedID = nullInt64Ptr(mID)
	t.JournalEntryID = nullInt64Ptr(jeID)
	return t, nil
}

func scoreMatch(descLower, refLower, docRef, party string) int {
	score := 1
	docRefLower := strings.ToLower(strings.TrimSpace(docRef))
	if docRefLower != "" {
		if refLower != "" && (refLower == docRefLower || strings.Contains(refLower, docRefLower)) {
			score += 20
		}
		if strings.Contains(descLower, docRefLower) {
			score += 10
		}
	}
	partyLower := strings.ToLower(strings.TrimSpace(party))
	if partyLower != "" && strings.Contains(descLower, partyLower) {
		score += 5
	}
	return score
}

func nullInt64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
