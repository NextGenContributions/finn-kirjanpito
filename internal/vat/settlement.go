package vat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// DefaultSettlementAccount is the bank account VAT is paid from and refunded to.
const DefaultSettlementAccount = "1910"

var (
	// ErrNothingOutstanding refuses a settlement when the active revision is settled.
	ErrNothingOutstanding = errors.New("nothing is outstanding for this VAT return")
	// ErrSettlementKind refuses a payment while a refund is due and vice versa.
	ErrSettlementKind = errors.New("record a payment while VAT is payable and a refund while VAT is refundable")
	// ErrOverSettlement refuses an amount above the outstanding balance.
	ErrOverSettlement = errors.New("amount exceeds the outstanding balance of this VAT return")
	// ErrSettlementAccount refuses an account that is not an active bank account.
	ErrSettlementAccount = errors.New("settle VAT against an active bank account")
	// ErrSettlementBankTxn refuses a bank row that is matched, has the wrong direction, amount or date.
	ErrSettlementBankTxn = errors.New("the bank transaction must be unmatched and have the same direction, amount and date")
	// ErrReturnReopened refuses filing steps while the return is reopened for correction.
	ErrReturnReopened  = errors.New("VAT return is reopened for correction; confirm it or its correction revision first")
	ErrTransferPending = errors.New("this return predates automatic VAT transfers; review the controls, reopen and confirm before settling")
	// ErrSettlementNotFound refuses an unknown settlement.
	ErrSettlementNotFound = errors.New("VAT settlement not found")
	// ErrSettlementReversed refuses reversing a settlement twice.
	ErrSettlementReversed = errors.New("VAT settlement is already reversed")
)

// SettlementInput records a VAT payment to Vero or a refund from Vero.
type SettlementInput struct {
	Period string
	// Revision optionally guards against acting on a revision that is no
	// longer active (stored revision number; 1 = R0).
	Revision int
	// Kind is payment or refund; empty derives it from the outstanding sign.
	Kind string
	// Date and AmountCents default to the bank transaction, when given.
	Date          string
	AmountCents   int64
	BankReference string
	// AccountCode defaults to 1910.
	AccountCode string
	// BankTransactionID matches an imported, unmatched bank row instead of
	// leaving the bank side for later reconciliation.
	BankTransactionID *int64
	Note              string
	UserID            *int64
}

// BankCandidate is an unmatched bank row that could settle a period.
type BankCandidate struct {
	ID          int64  `json:"id"`
	Date        string `json:"date"`
	AmountCents int64  `json:"amount_cents"`
	Description string `json:"description"`
	Reference   string `json:"reference"`
}

// SettlementCandidates lists unmatched bank rows in the direction of the
// period's outstanding balance, after the period's end, newest first.
func SettlementCandidates(ctx context.Context, q ledger.Querier, f Filing, periodEnd string) ([]BankCandidate, error) {
	if f.OutstandingCents == 0 {
		return nil, nil
	}
	sign := "<"
	if f.OutstandingCents < 0 {
		sign = ">"
	}
	rows, err := q.QueryContext(ctx, `SELECT id, date, amount_cents, description, reference FROM bank_transactions
		WHERE deleted_at IS NULL AND matched_type = '' AND journal_entry_id IS NULL AND amount_cents `+sign+` 0 AND date > ? AND abs(amount_cents) <= ?
		ORDER BY date DESC, id DESC LIMIT 50`, periodEnd, f.OutstandingAbsCents())
	if err != nil {
		return nil, fmt.Errorf("list VAT settlement bank candidates: %w", err)
	}
	defer rows.Close()
	var out []BankCandidate
	for rows.Next() {
		var c BankCandidate
		if err := rows.Scan(&c.ID, &c.Date, &c.AmountCents, &c.Description, &c.Reference); err != nil {
			return nil, fmt.Errorf("scan VAT settlement bank candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func settlementAccount(ctx context.Context, tx *sql.Tx, code string) (ledger.Account, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		code = DefaultSettlementAccount
	}
	acc, err := ledger.GetAccountByCode(ctx, tx, code)
	if errors.Is(err, ledger.ErrAccountNotFound) {
		return ledger.Account{}, fmt.Errorf("%w: %s", ErrSettlementAccount, code)
	}
	if err != nil {
		return ledger.Account{}, err
	}
	if !acc.IsBank || acc.IsVATAccount || acc.Archived || acc.Type != "asset" {
		return ledger.Account{}, fmt.Errorf("%w: %s", ErrSettlementAccount, code)
	}
	return acc, nil
}

// applyBankTxn validates and defaults the settlement from a bank row.
func applyBankTxn(ctx context.Context, tx *sql.Tx, in *SettlementInput, kind string, acc ledger.Account) error {
	if acc.Code != DefaultSettlementAccount {
		return fmt.Errorf("%w: imported bank rows are on account %s", ErrSettlementBankTxn, DefaultSettlementAccount)
	}
	var date, matched, ref string
	var amount int64
	err := tx.QueryRowContext(ctx, `SELECT date, amount_cents, matched_type, reference FROM bank_transactions WHERE id = ? AND deleted_at IS NULL`,
		*in.BankTransactionID).Scan(&date, &amount, &matched, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: #%d not found", ErrSettlementBankTxn, *in.BankTransactionID)
	}
	if err != nil {
		return fmt.Errorf("load bank transaction: %w", err)
	}
	abs := amount
	if abs < 0 {
		abs = -abs
	}
	if in.Date == "" {
		in.Date = date
	}
	if in.AmountCents == 0 {
		in.AmountCents = abs
	}
	if in.BankReference == "" {
		in.BankReference = ref
	}
	wantNegative := kind == SettlementPayment
	if matched != "" || amount == 0 || (amount < 0) != wantNegative || abs != in.AmountCents || date != in.Date {
		return fmt.Errorf("%w: #%d", ErrSettlementBankTxn, *in.BankTransactionID)
	}
	return nil
}

// RecordSettlement records a VAT payment or refund against the active
// revision and posts it between 2960 and the bank account (payment: debit
// 2960, credit bank; refund: debit bank, credit 2960), optionally matching an
// imported bank row. Partial amounts are allowed up to the outstanding
// balance. The posting date must be open: a locked month refuses it.
func RecordSettlement(ctx context.Context, db *sql.DB, in SettlementInput) (*Settlement, Filing, error) {
	in.Kind, in.Date = strings.TrimSpace(in.Kind), strings.TrimSpace(in.Date)
	in.BankReference, in.Note = strings.TrimSpace(in.BankReference), strings.TrimSpace(in.Note)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, Filing{}, fmt.Errorf("begin record VAT settlement: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	s, err := filingTx(ctx, tx, in.Period)
	if err != nil {
		return nil, Filing{}, err
	}
	f := s.Filing
	active := f.Active()
	switch {
	case s.HistoryConflict:
		return nil, Filing{}, ErrFilingConflict
	case !s.IsFiled:
		return nil, Filing{}, ErrReturnReopened
	case in.Revision != 0 && in.Revision != active.Revision:
		return nil, Filing{}, ErrStaleRevision
	case f.TransferPending:
		return nil, Filing{}, ErrTransferPending
	case f.OutstandingCents == 0:
		return nil, Filing{}, ErrNothingOutstanding
	case in.Kind != "" && in.Kind != f.SettlementKind():
		return nil, Filing{}, ErrSettlementKind
	}
	kind := f.SettlementKind()
	acc, err := settlementAccount(ctx, tx, in.AccountCode)
	if err != nil {
		return nil, Filing{}, err
	}
	if in.BankTransactionID != nil {
		if bankErr := applyBankTxn(ctx, tx, &in, kind, acc); bankErr != nil {
			return nil, Filing{}, bankErr
		}
	}
	if in.AmountCents <= 0 {
		return nil, Filing{}, fmt.Errorf("%w: amount must be positive", ErrOverSettlement)
	}
	if in.AmountCents > f.OutstandingAbsCents() {
		return nil, Filing{}, fmt.Errorf("%w: %s € > %s €", ErrOverSettlement,
			money.FormatAmount(in.AmountCents, "en"), money.FormatAmount(f.OutstandingAbsCents(), "en"))
	}
	if !validDate(in.Date) || in.Date <= s.Period.EndDate || in.Date > todayDate() {
		return nil, Filing{}, fmt.Errorf("%w: settlement date %q must be after %s and not in the future", ErrInvalidFilingDate, in.Date, s.Period.EndDate)
	}
	vatAcc, err := ledger.RequirePostingAccount(ctx, tx, "2960")
	if err != nil {
		return nil, Filing{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `INSERT INTO vat_settlements (period, snapshot_id, kind, date, amount_cents, bank_reference,
		account_id, bank_transaction_id, note, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Period.Code, active.SnapshotID, kind, in.Date, in.AmountCents, in.BankReference, acc.ID, in.BankTransactionID,
		in.Note, in.UserID, now)
	if err != nil {
		return nil, Filing{}, fmt.Errorf("insert VAT settlement: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, Filing{}, fmt.Errorf("VAT settlement id: %w", err)
	}
	desc := fmt.Sprintf("VAT %s %s %s", kind, s.Period.Code, active.Label)
	lines := []ledger.PostingInput{
		{AccountID: vatAcc.ID, DebitCents: in.AmountCents, Description: desc},
		{AccountID: acc.ID, CreditCents: in.AmountCents, Description: desc},
	}
	if kind == SettlementRefund {
		lines = []ledger.PostingInput{
			{AccountID: acc.ID, DebitCents: in.AmountCents, Description: desc},
			{AccountID: vatAcc.ID, CreditCents: in.AmountCents, Description: desc},
		}
	}
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date: in.Date, Description: desc, Memo: in.Note, SupportReference: in.BankReference,
		SourceType: ledger.SourceVATSettlement, SourceID: &id, CreatedBy: in.UserID, Lines: lines,
	})
	if err != nil {
		return nil, Filing{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vat_settlements SET journal_entry_id = ? WHERE id = ?`, entryID, id); err != nil {
		return nil, Filing{}, fmt.Errorf("link VAT settlement entry: %w", err)
	}
	if in.BankTransactionID != nil {
		res, err := tx.ExecContext(ctx, `UPDATE bank_transactions SET matched_type = 'journal_entry', matched_id = ?, journal_entry_id = ?
			WHERE id = ? AND matched_type = '' AND journal_entry_id IS NULL`, entryID, entryID, *in.BankTransactionID)
		if err != nil {
			return nil, Filing{}, fmt.Errorf("match bank transaction: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, Filing{}, ErrSettlementBankTxn
		}
		if err := ledger.WriteAudit(ctx, tx, in.UserID, "bank_txn_matched", "bank_transactions", in.BankTransactionID,
			fmt.Sprintf("vat_settlement #%d -> entry #%d", id, entryID)); err != nil {
			return nil, Filing{}, err
		}
	}
	detail := fmt.Sprintf("%s %s %s %s € on %s from %s; bank reference %q; entry %d", s.Period.Code, active.Label, kind,
		money.FormatAmount(in.AmountCents, "en"), in.Date, acc.Code, in.BankReference, entryID)
	if err := ledger.WriteAudit(ctx, tx, in.UserID, "vat_settlement_recorded", "vat_settlements", &id, detail); err != nil {
		return nil, Filing{}, err
	}
	return commitSettlement(ctx, tx, s.Period.Code, id)
}

func commitSettlement(ctx context.Context, tx *sql.Tx, code string, id int64) (*Settlement, Filing, error) {
	after, err := filingTx(ctx, tx, code)
	if err != nil {
		return nil, Filing{}, err
	}
	for i := range after.Filing.Settlements {
		if after.Filing.Settlements[i].ID == id {
			if err := tx.Commit(); err != nil {
				return nil, Filing{}, fmt.Errorf("commit VAT settlement: %w", err)
			}
			return &after.Filing.Settlements[i], after.Filing, nil
		}
	}
	return nil, Filing{}, ErrSettlementNotFound
}

// ReverseSettlement reverses a recorded settlement with a reason: it posts
// the reversal entry (date defaults to the original), returns a matched bank
// row to the unmatched queue and restores the outstanding balance. Locked
// months refuse it like any posting.
func ReverseSettlement(ctx context.Context, db *sql.DB, period string, id int64, date, reason string, userID *int64) (*Settlement, Filing, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, Filing{}, ledger.ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, Filing{}, fmt.Errorf("begin reverse VAT settlement: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	s, err := filingTx(ctx, tx, period)
	if err != nil {
		return nil, Filing{}, err
	}
	var st *Settlement
	for i := range s.Filing.Settlements {
		if s.Filing.Settlements[i].ID == id {
			st = &s.Filing.Settlements[i]
		}
	}
	switch {
	case st == nil:
		return nil, Filing{}, ErrSettlementNotFound
	case st.Reversed:
		return nil, Filing{}, ErrSettlementReversed
	}
	date = strings.TrimSpace(date)
	if date == "" {
		date = st.Date
	}
	if !validDate(date) || date < st.Date || date > todayDate() {
		return nil, Filing{}, fmt.Errorf("%w: reversal date %q must be between %s and today", ErrInvalidFilingDate, date, st.Date)
	}
	revID, err := tax.ReverseManagedEntry(ctx, tx, st.EntryID, date, userID, reason, ledger.SourceVATSettlement)
	if err != nil {
		return nil, Filing{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err = tx.ExecContext(ctx, `UPDATE vat_settlements SET reversed_at = ?, reversed_by = ?, reversal_entry_id = ?, reversal_reason = ?
		WHERE id = ? AND reversed_at IS NULL`, now, userID, revID, reason, id); err != nil {
		return nil, Filing{}, fmt.Errorf("mark VAT settlement reversed: %w", err)
	}
	res, err := tx.ExecContext(ctx, `UPDATE bank_transactions SET matched_type = '', matched_id = NULL, journal_entry_id = NULL
		WHERE journal_entry_id = ?`, st.EntryID)
	if err != nil {
		return nil, Filing{}, fmt.Errorf("unmatch bank transaction: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if err := ledger.WriteAudit(ctx, tx, userID, "bank_txn_unmatched", "journal_entries", &st.EntryID,
			fmt.Sprintf("entry %d reversed by %d — %s", st.EntryID, revID, reason)); err != nil {
			return nil, Filing{}, err
		}
	}
	detail := fmt.Sprintf("%s %s %s %s € reversed by entry %d — %s", s.Period.Code, st.Label, st.Kind,
		money.FormatAmount(st.AmountCents, "en"), revID, reason)
	if err := ledger.WriteAudit(ctx, tx, userID, "vat_settlement_reversed", "vat_settlements", &id, detail); err != nil {
		return nil, Filing{}, err
	}
	return commitSettlement(ctx, tx, s.Period.Code, id)
}
