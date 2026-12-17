package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
)

var (
	// ErrUnbalanced indicates total debits do not equal total credits (or totals are zero).
	ErrUnbalanced = errors.New("journal entry is unbalanced")
	// ErrTooFewLines indicates fewer than two posting lines.
	ErrTooFewLines = errors.New("journal entry requires at least two posting lines")
	// ErrInvalidPostingSide indicates a line has both debit and credit zero or both positive.
	ErrInvalidPostingSide = errors.New("each posting line must have strictly one positive side")
	// ErrAlreadyReversed indicates an entry already has a reversing entry.
	ErrAlreadyReversed = errors.New("journal entry has already been reversed")
	// ErrInvalidDate indicates a malformed YYYY-MM-DD date.
	ErrInvalidDate = errors.New("invalid date (expected YYYY-MM-DD)")
	// ErrInvalidDescription indicates an empty entry description.
	ErrInvalidDescription = errors.New("description is required")
	// ErrAmountOverflow indicates the debit or credit total exceeds int64 cents.
	ErrAmountOverflow = errors.New("journal entry total exceeds supported amount")
	// ErrEntryNotFound indicates no journal entry matched the requested ID.
	ErrEntryNotFound = errors.New("journal entry not found")
	// ErrArchivedAccount indicates a new posting to an archived account.
	ErrArchivedAccount = errors.New("account is archived and cannot receive new postings")
	ErrSupportRequired = errors.New("attach a voucher or give a reference to the retained supporting document")
)

// PostingInput represents one line in a new journal entry.
type PostingInput struct {
	AccountID   int64
	DebitCents  int64
	CreditCents int64
	Description string
	// VAT optionally classifies a manual posting on a VAT account.
	VAT *PostingVAT
}

// EntryInput holds parameters to post a balanced journal entry.
type EntryInput struct {
	SupportReference string
	SupportFile      *files.Upload
	Store            *files.Store
	Date             string
	Description      string
	Memo             string
	SourceType       string
	SourceID         *int64
	CreatedBy        *int64
	Reverses         *int64
	Lines            []PostingInput
	// TaxEvents are written with the entry in the same transaction.
	TaxEvents []TaxEventInput
}

// Entry represents a row in journal_entries.
type Entry struct {
	SupportReference string
	ID               int64
	Number           int64
	Date             string
	Period           string
	Description      string
	Memo             string
	SourceType       string
	SourceID         *int64
	CreatedBy        *int64
	CreatedAt        string
	ReversedBy       *int64
	Reverses         *int64
	Locked           bool
}

// PostingDetail represents a posting line joined with its account metadata.
type PostingDetail struct {
	ID          int64
	EntryID     int64
	AccountID   int64
	AccountCode string
	AccountFI   string
	AccountEN   string
	AccountType string
	DebitCents  int64
	CreditCents int64
	Description string
}

// AccountName returns the account name in the requested language.
func (p PostingDetail) AccountName(lang string) string {
	if lang == "fi" {
		return p.AccountFI
	}
	return p.AccountEN
}

// EntrySummary is used on the journal list page.
type EntrySummary struct {
	Entry
	TotalCents int64
	LineCount  int
	HasVoucher bool
}

// EntryDetail holds a full journal entry with postings and plain-language explanation.
type EntryDetail struct {
	Entry
	Postings     []PostingDetail
	TotalCents   int64
	PeriodLocked bool
	// Locks lists the reasons that currently lock the entry's month.
	Locks []ActiveLock
	// OwnerSource is the source type that governs corrections (following reversal links).
	OwnerSource   string
	OwnerSourceID *int64
	// Workflow is the managed correction workflow, or "" for the generic reversal.
	Workflow string
	// Reversible reports whether the generic reversal is available today.
	Reversible bool
	// ReverseBlock is the lock that refuses a generic reversal, if any.
	ReverseBlock *LockError
}

// EntryFilter narrows journal entry list queries.
type EntryFilter struct {
	Period    string
	AccountID int64
	Query     string
	FromDate  string
	ToDate    string
	Limit     int
}

// TrialBalanceRow represents one account row in a trial balance report.
type TrialBalanceRow struct {
	AccountID    int64  `json:"account_id"`
	Code         string `json:"code"`
	NameFI       string `json:"name_fi"`
	NameEN       string `json:"name_en"`
	Type         string `json:"type"`
	DebitCents   int64  `json:"debit_cents"`
	CreditCents  int64  `json:"credit_cents"`
	BalanceCents int64  `json:"balance_cents"`
}

// Name returns the account name in the requested language.
func (r TrialBalanceRow) Name(lang string) string {
	if lang == "fi" {
		return r.NameFI
	}
	return r.NameEN
}

// TrialBalanceReport holds all account rows and grand totals for a date range.
type TrialBalanceReport struct {
	FromDate         string
	ToDate           string
	Rows             []TrialBalanceRow
	TotalDebitCents  int64
	TotalCreditCents int64
	Balanced         bool
}

// CreateEntry opens a transaction, posts a validated balanced journal entry, and commits.
func CreateEntry(ctx context.Context, db *sql.DB, input EntryInput) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin entry tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	id, err := PostEntry(ctx, tx, input)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit entry tx: %w", err)
	}
	return id, nil
}

// PostEntry validates and inserts a balanced journal entry inside an active transaction.
// The shared lock check runs after the lines are known, so that a VAT-neutral
// adjustment can pass a filed VAT period before the financial year is sealed.
func PostEntry(ctx context.Context, tx *sql.Tx, input EntryInput) (int64, error) {
	desc := strings.TrimSpace(input.Description)
	if desc == "" {
		return 0, ErrInvalidDescription
	}
	date := strings.TrimSpace(input.Date)
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return 0, ErrInvalidDate
	}
	if len(input.Lines) < 2 {
		return 0, ErrTooFewLines
	}
	sourceType := strings.TrimSpace(input.SourceType)
	if sourceType == "" {
		sourceType = SourceManual
	}
	impact := Impact{VAT: isInvoiceSource(sourceType) || len(input.TaxEvents) > 0}
	if input.Reverses != nil {
		orig, err := getEntryRow(ctx, tx, *input.Reverses)
		if err != nil {
			return 0, err
		}
		owner, err := entryOwner(ctx, tx, orig)
		if err != nil {
			return 0, err
		}
		origImpact, err := entryImpact(ctx, tx, orig.ID, owner.SourceType)
		if err != nil {
			return 0, err
		}
		impact.VAT = impact.VAT || origImpact.VAT
	}

	var sumDebit, sumCredit int64
	accounts := make([]Account, len(input.Lines))
	for i, line := range input.Lines {
		if (line.DebitCents <= 0 && line.CreditCents <= 0) || (line.DebitCents > 0 && line.CreditCents > 0) || line.DebitCents < 0 || line.CreditCents < 0 {
			return 0, ErrInvalidPostingSide
		}
		acc, accErr := GetAccountByID(ctx, tx, line.AccountID)
		if accErr != nil {
			return 0, accErr
		}
		// A reversal must be able to mirror a posting on a since-archived account.
		if acc.Archived && input.Reverses == nil {
			return 0, fmt.Errorf("%w: %s", ErrArchivedAccount, acc.Code)
		}
		if sourceType == SourceManual && input.Reverses == nil && acc.JournalControl() {
			return 0, fmt.Errorf("%w: %s requires its source workflow", ErrAccountRole, acc.Code)
		}
		if (sourceType == SourceAccrual || sourceType == SourceDepreciation || sourceType == SourceAssetDisposal || sourceType == SourceIncomeTax) &&
			(acc.IsVATAccount || line.VAT != nil || len(input.TaxEvents) > 0) {
			return 0, fmt.Errorf("%w: %s must be VAT-neutral", ErrAccountRole, sourceType)
		}
		if line.VAT != nil {
			if _, vatErr := vatClassEvent(acc, line.DebitCents, line.CreditCents, *line.VAT); vatErr != nil {
				return 0, vatErr
			}
		}
		impact.VAT = impact.VAT || acc.IsVATAccount || line.VAT != nil
		impact.Result = impact.Result || acc.Type == "income" || acc.Type == "expense" || acc.Role == RoleResult
		accounts[i] = acc
		if line.DebitCents > math.MaxInt64-sumDebit || line.CreditCents > math.MaxInt64-sumCredit {
			return 0, ErrAmountOverflow
		}
		sumDebit += line.DebitCents
		sumCredit += line.CreditCents
	}
	if sumDebit == 0 || sumDebit != sumCredit {
		return 0, ErrUnbalanced
	}

	period, waived, err := checkPostingDate(ctx, tx, date, impact)
	if err != nil {
		return 0, err
	}
	// A different tax point must not bypass a filed period's lock.
	checkedDates := map[string]bool{date: true}
	for _, ev := range input.TaxEvents {
		if !checkedDates[ev.TaxDate] {
			if _, lockErr := CheckPostingDate(ctx, tx, ev.TaxDate, Impact{VAT: true}); lockErr != nil {
				return 0, lockErr
			}
			checkedDates[ev.TaxDate] = true
		}
	}

	ref := strings.TrimSpace(input.SupportReference)
	if sourceType == SourceManual && input.SupportFile == nil && ref == "" {
		return 0, ErrSupportRequired
	}
	if sourceType == SourcePurchaseInvoice {
		// Only the invoice workflow has an unposted header in this transaction.
		var supported bool
		if checkErr := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM purchase_invoices i
			LEFT JOIN purchase_documents p ON p.voucher_id=i.voucher_id
			WHERE i.id=? AND i.journal_entry_id IS NULL AND
			((p.verified_by=? AND p.removed_at IS NULL) OR (i.voucher_id IS NULL AND ?!=''))
		)`, input.SourceID, input.CreatedBy, ref).Scan(&supported); checkErr != nil {
			return 0, checkErr
		}
		if !supported {
			return 0, ErrSupportRequired
		}
	}
	num, err := nextSequence(ctx, tx, "journal_number", "SELECT COALESCE(MAX(number), 0) FROM journal_entries")
	if err != nil {
		return 0, fmt.Errorf("allocate journal number: %w", err)
	}

	now := time.Now().UTC().Format(time.RFC3339)

	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO journal_entries (
			number, date, period, description, memo, source_type, source_id,
			created_by, created_at, reversed_by, reverses, locked, support_reference
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, 0, ?)`,
		num, date, period, desc, strings.TrimSpace(input.Memo),
		sourceType, input.SourceID, input.CreatedBy, now, input.Reverses, ref,
	)
	if err != nil {
		return 0, fmt.Errorf("insert journal entry: %w", err)
	}
	entryID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("journal entry last insert id: %w", err)
	}

	for i, line := range input.Lines {
		res, err := tx.ExecContext(
			ctx,
			`INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents, description)
			 VALUES (?, ?, ?, ?, ?)`,
			entryID, line.AccountID, line.DebitCents, line.CreditCents, strings.TrimSpace(line.Description),
		)
		if err != nil {
			return 0, fmt.Errorf("insert posting: %w", err)
		}
		if line.VAT == nil {
			continue
		}
		postingID, err := res.LastInsertId()
		if err != nil {
			return 0, fmt.Errorf("posting last insert id: %w", err)
		}
		if err := writeVATClassification(ctx, tx, entryID, date, postingID, accounts[i], line.DebitCents, line.CreditCents, *line.VAT, input.CreatedBy); err != nil {
			return 0, err
		}
	}
	for _, ev := range input.TaxEvents {
		if err := insertTaxEvent(ctx, tx, entryID, ev, ev.Adjusts); err != nil {
			return 0, err
		}
	}

	auditAction := "entry_posted"
	if input.Reverses != nil {
		auditAction = "entry_reversed"
	}
	detail := fmt.Sprintf("#%d %s (%s)", num, desc, date)
	if ref != "" {
		detail += " support: " + ref
	}
	if input.SupportFile != nil {
		dateValue, _ := time.Parse(time.DateOnly, date)
		v, saveErr := files.SaveVoucherTx(ctx, tx, input.Store, &entryID, input.CreatedBy, *input.SupportFile, dateValue.Year())
		if saveErr != nil {
			return 0, saveErr
		}
		detail += fmt.Sprintf(" voucher #%d sha256=%s", v.ID, v.SHA256)
	}
	if err := WriteAudit(ctx, tx, input.CreatedBy, auditAction, "journal_entries", &entryID, detail); err != nil {
		return 0, err
	}
	if len(waived) > 0 {
		refs := make([]string, len(waived))
		for i, l := range waived {
			refs[i] = l.String()
		}
		adj := fmt.Sprintf("#%d %s (%s) — VAT-neutral adjustment in %s", num, desc, date, strings.Join(refs, ", "))
		if err := WriteAudit(ctx, tx, input.CreatedBy, "vat_neutral_adjustment", "journal_entries", &entryID, adj); err != nil {
			return 0, err
		}
	}
	return entryID, nil
}

// ReverseEntryDB creates a mirror reversing entry inside a new transaction.
func ReverseEntryDB(ctx context.Context, db *sql.DB, entryID int64, reverseDate string, userID *int64, reason string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin reverse entry tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	revID, err := ReverseEntry(ctx, tx, entryID, reverseDate, userID, reason)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit reverse entry tx: %w", err)
	}
	return revID, nil
}

// ReverseEntry is the generic reversal: it creates a mirror entry swapping
// debit and credit for entryID, marks original.reversed_by and audits it. It
// refuses entries owned by a source workflow (invoices, payments, bank entries,
// depreciation, closings, VAT transfers) so that their status rows stay
// consistent. The original date and reverseDate must both pass the lock check.
func ReverseEntry(ctx context.Context, tx *sql.Tx, entryID int64, reverseDate string, userID *int64, reason string) (int64, error) {
	return reverseEntry(ctx, tx, entryID, reverseDate, userID, reason, "")
}

// ReverseManagedEntry reverses an entry for the workflow that owns sourceType.
// Only that workflow calls it, after updating its own status rows in tx.
func ReverseManagedEntry(ctx context.Context, tx *sql.Tx, entryID int64, reverseDate string, userID *int64, reason, sourceType string) (int64, error) {
	if ManagedWorkflow(sourceType) == "" {
		return 0, fmt.Errorf("source %q has no managed reversal", sourceType)
	}
	return reverseEntry(ctx, tx, entryID, reverseDate, userID, reason, sourceType)
}

func reverseEntry(ctx context.Context, tx *sql.Tx, entryID int64, reverseDate string, userID *int64, reason, managedSource string) (int64, error) {
	orig, err := getEntryRow(ctx, tx, entryID)
	if err != nil {
		return 0, err
	}
	if orig.ReversedBy != nil {
		return 0, ErrAlreadyReversed
	}
	owner, err := entryOwner(ctx, tx, orig)
	if err != nil {
		return 0, err
	}
	switch workflow := ManagedWorkflow(owner.SourceType); {
	case managedSource == "" && workflow != "":
		return 0, &ManagedSourceError{EntryID: orig.ID, Number: orig.Number, SourceType: owner.SourceType, SourceID: owner.SourceID, Workflow: workflow}
	case managedSource != "" && owner.SourceType != managedSource:
		return 0, fmt.Errorf("entry #%d is not a %s entry", orig.Number, managedSource)
	}
	if linkErr := CheckAccrualSourceCorrection(ctx, tx, entryID, 0); linkErr != nil {
		return 0, linkErr
	}
	if linkErr := CheckAssetSourceCorrection(ctx, tx, entryID); linkErr != nil {
		return 0, linkErr
	}
	impact, err := entryImpact(ctx, tx, entryID, owner.SourceType)
	if err != nil {
		return 0, err
	}
	// The original's lock reasons still apply; its closing does not, because
	// the reversal is booked on reverseDate.
	if _, lockErr := CheckPostingDate(ctx, tx, orig.Date, Impact{VAT: impact.VAT}); lockErr != nil {
		return 0, lockErr
	}
	if reverseDate == "" {
		reverseDate = orig.Date
	}

	postings, err := listPostingsForEntry(ctx, tx, entryID)
	if err != nil {
		return 0, err
	}
	if len(postings) < 2 {
		return 0, ErrTooFewLines
	}

	lines := make([]PostingInput, len(postings))
	for i, p := range postings {
		lines[i] = PostingInput{
			AccountID:   p.AccountID,
			DebitCents:  p.CreditCents,
			CreditCents: p.DebitCents,
			Description: p.Description,
		}
	}

	desc := strings.TrimSpace(reason)
	if desc == "" {
		desc = fmt.Sprintf("Reversal of #%d: %s", orig.Number, orig.Description)
	}

	revID, err := PostEntry(ctx, tx, EntryInput{
		Date:        reverseDate,
		Description: desc,
		Memo:        fmt.Sprintf("Reverses entry #%d", orig.Number),
		SourceType:  SourceReversal,
		SourceID:    &entryID,
		CreatedBy:   userID,
		Reverses:    &entryID,
		Lines:       lines,
	})
	if err != nil {
		return 0, err
	}

	if _, updErr := tx.ExecContext(ctx, `UPDATE journal_entries SET reversed_by = ? WHERE id = ?`, revID, entryID); updErr != nil {
		return 0, fmt.Errorf("mark original entry reversed: %w", updErr)
	}

	revPostings, err := listPostingsForEntry(ctx, tx, revID)
	if err != nil {
		return 0, err
	}
	if len(revPostings) != len(postings) {
		return 0, fmt.Errorf("reversal posting count mismatch for entry %d", entryID)
	}
	postingMap := make(map[int64]int64, len(postings))
	for i := range postings {
		postingMap[postings[i].ID] = revPostings[i].ID
	}
	if err := copyVATClassifications(ctx, tx, orig, revID, postingMap, userID); err != nil {
		return 0, err
	}
	if err := mirrorTaxEvents(ctx, tx, entryID, revID, reverseDate, postingMap); err != nil {
		return 0, err
	}
	return revID, nil
}

// GetEntry loads a journal entry with postings and lock state.
func GetEntry(ctx context.Context, q Querier, id int64) (EntryDetail, error) {
	e, err := getEntryRow(ctx, q, id)
	if err != nil {
		return EntryDetail{}, err
	}
	postings, err := listPostingsForEntry(ctx, q, id)
	if err != nil {
		return EntryDetail{}, err
	}
	var total int64
	for _, p := range postings {
		total += p.DebitCents
	}
	locks, err := ActiveLocks(ctx, q, e.Period)
	if err != nil {
		return EntryDetail{}, err
	}
	owner, err := entryOwner(ctx, q, e)
	if err != nil {
		return EntryDetail{}, err
	}
	d := EntryDetail{
		Entry:         e,
		Postings:      postings,
		TotalCents:    total,
		PeriodLocked:  len(locks) > 0,
		Locks:         locks,
		OwnerSource:   owner.SourceType,
		OwnerSourceID: owner.SourceID,
		Workflow:      ManagedWorkflow(owner.SourceType),
	}
	if e.ReversedBy == nil && d.Workflow == "" {
		impact, impactErr := entryImpact(ctx, q, e.ID, owner.SourceType)
		if impactErr != nil {
			return EntryDetail{}, impactErr
		}
		_, lockErr := CheckPostingDate(ctx, q, e.Date, Impact{VAT: impact.VAT})
		if le, ok := AsLockError(lockErr); ok {
			d.ReverseBlock = le
		} else if lockErr != nil {
			return EntryDetail{}, lockErr
		}
		d.Reversible = lockErr == nil
	}
	return d, nil
}

func entryWhere(filter EntryFilter) (string, []any) {
	var conds []string
	var args []any

	if filter.FromDate != "" {
		conds = append(conds, "j.date >= ?")
		args = append(args, filter.FromDate)
	}
	if filter.ToDate != "" {
		conds = append(conds, "j.date <= ?")
		args = append(args, filter.ToDate)
	}
	if p := strings.TrimSpace(filter.Period); p != "" {
		conds = append(conds, "j.period = ?")
		args = append(args, p)
	}
	if filter.AccountID > 0 {
		conds = append(conds, "j.id IN (SELECT px.entry_id FROM postings px WHERE px.account_id = ?)")
		args = append(args, filter.AccountID)
	}
	if search := strings.TrimSpace(filter.Query); search != "" {
		like := "%" + search + "%"
		conds = append(conds, "(j.description LIKE ? OR j.memo LIKE ? OR CAST(j.number AS TEXT) LIKE ?)")
		args = append(args, like, like, like)
	}

	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// ListEntries returns journal entries ordered newest-first matching filter.
func ListEntries(ctx context.Context, q Querier, filter EntryFilter) ([]EntrySummary, error) {
	where, args := entryWhere(filter)
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	args = append(args, limit)

	query := fmt.Sprintf(`
		SELECT j.id, j.number, j.date, j.period, j.description, j.memo, j.source_type, j.source_id,
		       j.created_by, j.created_at, j.reversed_by, j.reverses, j.locked,
		       COALESCE(SUM(p.debit_cents), 0) AS total_cents,
		       COUNT(p.id) AS line_count,
		       (j.support_reference!='' OR EXISTS (SELECT 1 FROM vouchers v WHERE v.journal_entry_id = j.id)) AS has_voucher
		FROM journal_entries j
		LEFT JOIN postings p ON p.entry_id = j.id
		%s
		GROUP BY j.id
		ORDER BY j.date DESC, j.number DESC
		LIMIT ?
	`, where)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list journal entries: %w", err)
	}
	defer rows.Close()

	var out []EntrySummary
	for rows.Next() {
		var es EntrySummary
		var srcID, createdBy, revBy, revs sql.NullInt64
		var lockedInt, hasVoucherInt int
		if scanErr := rows.Scan(
			&es.ID, &es.Number, &es.Date, &es.Period, &es.Description, &es.Memo,
			&es.SourceType, &srcID, &createdBy, &es.CreatedAt, &revBy, &revs, &lockedInt,
			&es.TotalCents, &es.LineCount, &hasVoucherInt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan journal entry: %w", scanErr)
		}
		es.SourceID = nullIntPtr(srcID)
		es.CreatedBy = nullIntPtr(createdBy)
		es.ReversedBy = nullIntPtr(revBy)
		es.Reverses = nullIntPtr(revs)
		es.Locked = lockedInt == 1
		es.HasVoucher = hasVoucherInt == 1
		out = append(out, es)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate journal entries: %w", err)
	}
	return out, nil
}

// BookPosting is a journal line with its voucher and recorded VAT references.
type BookPosting struct {
	PostingDetail
	Number           int64
	Date             string
	Period           string
	EntryDescription string
	Memo             string
	SourceType       string
	SourceID         *int64
	Reverses         *int64
	ReversedBy       *int64
	SupportReference string
	VATAccount       bool
	VATClass         string
	VATRateBP        sql.NullInt64
	VATNote          string
	TaxEventIDs      string
	AttachmentIDs    string
}

// BalanceChangeCents returns the line's change in the account's natural balance.
func (p BookPosting) BalanceChangeCents() int64 {
	return naturalBalance(p.AccountType, p.DebitCents, p.CreditCents)
}

// WalkBookPostings streams all matching postings, including all legs of each
// matching entry. Limit is only for ListEntries. Account order groups lines by
// chart code; within each group (or in the journal) lines follow date, entry ID, posting ID.
func WalkBookPostings(ctx context.Context, q Querier, filter EntryFilter, byAccount bool, visit func(BookPosting) error) error {
	where, args := entryWhere(filter)
	order := "j.date, j.id, p.id"
	if byAccount {
		order = "a.code, " + order
	}
	rows, err := q.QueryContext(ctx, `
		WITH attachments AS (
			SELECT journal_entry_id, group_concat(id, ';' ORDER BY id) AS ids
			FROM vouchers WHERE journal_entry_id IS NOT NULL GROUP BY journal_entry_id
		)
		SELECT j.id, j.number, j.date, j.period, j.description, j.memo, j.source_type, j.source_id,
		       j.reverses, j.reversed_by, j.support_reference,
		       p.id, p.account_id, a.code, a.name_fi, a.name_en, a.type, p.debit_cents, p.credit_cents, p.description,
		       `+VATAccountsSQL+`, COALESCE(c.classification, ''), c.rate_bp, COALESCE(c.note, ''),
		       COALESCE((SELECT group_concat(t.id, ';' ORDER BY t.id) FROM tax_events t WHERE t.journal_entry_id = j.id), ''),
		       COALESCE(v.ids, '')
		FROM journal_entries j
		JOIN postings p ON p.entry_id = j.id
		LEFT JOIN accounts a ON a.id = p.account_id
		LEFT JOIN journal_vat_classifications c ON c.posting_id = p.id
		LEFT JOIN attachments v ON v.journal_entry_id = j.id
		`+where+` ORDER BY `+order, args...)
	if err != nil {
		return fmt.Errorf("query book postings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var line BookPosting
		var source, reverses, reversedBy sql.NullInt64
		if err := rows.Scan(
			&line.EntryID, &line.Number, &line.Date, &line.Period, &line.EntryDescription, &line.Memo,
			&line.SourceType, &source, &reverses, &reversedBy, &line.SupportReference,
			&line.ID, &line.AccountID, &line.AccountCode, &line.AccountFI, &line.AccountEN, &line.AccountType,
			&line.DebitCents, &line.CreditCents, &line.Description,
			&line.VATAccount, &line.VATClass, &line.VATRateBP, &line.VATNote, &line.TaxEventIDs, &line.AttachmentIDs,
		); err != nil {
			return fmt.Errorf("scan book posting: %w", err)
		}
		line.SourceID, line.Reverses, line.ReversedBy = nullIntPtr(source), nullIntPtr(reverses), nullIntPtr(reversedBy)
		if err := visit(line); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate book postings: %w", err)
	}
	return nil
}

// TrialBalance returns debit/credit totals and balances per account within [fromDate, toDate].
// Empty fromDate or toDate leaves that bound open.
func TrialBalance(ctx context.Context, q Querier, fromDate, toDate string) (TrialBalanceReport, error) {
	var joinConds []string
	var args []any
	if strings.TrimSpace(fromDate) != "" {
		joinConds = append(joinConds, "j.date >= ?")
		args = append(args, strings.TrimSpace(fromDate))
	}
	if strings.TrimSpace(toDate) != "" {
		joinConds = append(joinConds, "j.date <= ?")
		args = append(args, strings.TrimSpace(toDate))
	}
	dateFilter := ""
	if len(joinConds) > 0 {
		dateFilter = "AND " + strings.Join(joinConds, " AND ")
	}

	query := fmt.Sprintf(`
		SELECT a.id, a.code, a.name_fi, a.name_en, a.type,
		       COALESCE(SUM(p.debit_cents), 0) AS debit_cents,
		       COALESCE(SUM(p.credit_cents), 0) AS credit_cents
		FROM accounts a
		JOIN postings p ON p.account_id = a.id
		JOIN journal_entries j ON j.id = p.entry_id %s
		GROUP BY a.id
		HAVING debit_cents != 0 OR credit_cents != 0
		ORDER BY a.code ASC
	`, dateFilter)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return TrialBalanceReport{}, fmt.Errorf("query trial balance: %w", err)
	}
	defer rows.Close()

	report := TrialBalanceReport{
		FromDate: fromDate,
		ToDate:   toDate,
	}
	for rows.Next() {
		var r TrialBalanceRow
		if scanErr := rows.Scan(&r.AccountID, &r.Code, &r.NameFI, &r.NameEN, &r.Type, &r.DebitCents, &r.CreditCents); scanErr != nil {
			return TrialBalanceReport{}, fmt.Errorf("scan trial balance row: %w", scanErr)
		}
		r.BalanceCents = naturalBalance(r.Type, r.DebitCents, r.CreditCents)
		report.TotalDebitCents += r.DebitCents
		report.TotalCreditCents += r.CreditCents
		report.Rows = append(report.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return TrialBalanceReport{}, fmt.Errorf("iterate trial balance: %w", err)
	}
	report.Balanced = report.TotalDebitCents == report.TotalCreditCents
	return report, nil
}

func getEntryRow(ctx context.Context, q Querier, id int64) (Entry, error) {
	var e Entry
	var srcID, createdBy, revBy, revs sql.NullInt64
	var lockedInt int
	err := q.QueryRowContext(
		ctx,
		`SELECT id, number, date, period, description, memo, source_type, source_id,
		        created_by, created_at, reversed_by, reverses, locked, support_reference
		 FROM journal_entries WHERE id = ?`,
		id,
	).Scan(
		&e.ID, &e.Number, &e.Date, &e.Period, &e.Description, &e.Memo,
		&e.SourceType, &srcID, &createdBy, &e.CreatedAt, &revBy, &revs, &lockedInt, &e.SupportReference,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Entry{}, ErrEntryNotFound
		}
		return Entry{}, fmt.Errorf("get journal entry %d: %w", id, err)
	}
	e.SourceID = nullIntPtr(srcID)
	e.CreatedBy = nullIntPtr(createdBy)
	e.ReversedBy = nullIntPtr(revBy)
	e.Reverses = nullIntPtr(revs)
	e.Locked = lockedInt == 1
	return e, nil
}

func listPostingsForEntry(ctx context.Context, q Querier, entryID int64) ([]PostingDetail, error) {
	rows, err := q.QueryContext(
		ctx,
		`SELECT p.id, p.entry_id, p.account_id, a.code, a.name_fi, a.name_en, a.type,
		        p.debit_cents, p.credit_cents, p.description
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 WHERE p.entry_id = ?
		 ORDER BY p.id ASC`,
		entryID,
	)
	if err != nil {
		return nil, fmt.Errorf("query postings for entry %d: %w", entryID, err)
	}
	defer rows.Close()

	var out []PostingDetail
	for rows.Next() {
		var p PostingDetail
		if scanErr := rows.Scan(
			&p.ID, &p.EntryID, &p.AccountID, &p.AccountCode, &p.AccountFI, &p.AccountEN, &p.AccountType,
			&p.DebitCents, &p.CreditCents, &p.Description,
		); scanErr != nil {
			return nil, fmt.Errorf("scan posting: %w", scanErr)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate postings: %w", err)
	}
	return out, nil
}

func nextSequence(ctx context.Context, tx *sql.Tx, key, fallbackMaxQuery string) (int64, error) {
	var lastVal int64
	err := tx.QueryRowContext(ctx, `SELECT last_val FROM sequences WHERE key = ?`, key).Scan(&lastVal)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		if fallbackMaxQuery != "" {
			if scanErr := tx.QueryRowContext(ctx, fallbackMaxQuery).Scan(&lastVal); scanErr != nil {
				return 0, scanErr
			}
		}
		next := lastVal + 1
		if _, insErr := tx.ExecContext(ctx, `INSERT INTO sequences (key, last_val) VALUES (?, ?)`, key, next); insErr != nil {
			return 0, insErr
		}
		return next, nil
	}
	next := lastVal + 1
	if _, updErr := tx.ExecContext(ctx, `UPDATE sequences SET last_val = ? WHERE key = ?`, next, key); updErr != nil {
		return 0, updErr
	}
	return next, nil
}

func nullIntPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
