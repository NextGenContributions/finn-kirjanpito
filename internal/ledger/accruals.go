package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	PrepaidExpense = "prepaid_expense"
	DeferredIncome = "deferred_income"
	LateExpense    = "late_expense"
	LateIncome     = "late_income"
)

var (
	ErrInvalidAccrual  = errors.New("invalid accrual schedule")
	ErrAccrualNotFound = errors.New("accrual schedule not found")
	ErrAccrualSource   = errors.New("source line already has an accrual schedule")
	ErrAccrualPending  = errors.New("cancel the pending accrual schedule before correcting its source")
	ErrAccrualComplete = errors.New("accrual schedule has no unposted amount to cancel")
)

type AccrualInput struct {
	SourceKind  string   `json:"source_kind"`
	SourceLine  int64    `json:"source_line_id"`
	Template    string   `json:"template"`
	AmountCents int64    `json:"amount_cents"`
	StartDate   string   `json:"start_date"`
	EndDate     string   `json:"end_date,omitempty"`
	Months      int      `json:"months,omitempty"`
	PeriodEnds  []string `json:"period_ends,omitempty"`
}

type AccrualSchedule struct {
	ID              int64           `json:"id"`
	SourceKind      string          `json:"source_kind"`
	SourceLine      int64           `json:"source_line_id"`
	SourceEntry     int64           `json:"source_entry_id"`
	SourceDate      string          `json:"source_date"`
	ResultCode      string          `json:"result_account_code"`
	ClearingCode    string          `json:"clearing_account_code"`
	ResultAccount   int64           `json:"result_account_id"`
	ClearingAccount int64           `json:"clearing_account_id"`
	Template        string          `json:"template"`
	AmountCents     int64           `json:"amount_cents"`
	StartDate       string          `json:"start_date"`
	EndDate         string          `json:"end_date"`
	InitialEntry    int64           `json:"initial_entry_id"`
	CancelEntry     *int64          `json:"cancel_entry_id,omitempty"`
	CancelDate      string          `json:"cancel_date,omitempty"`
	CancelReason    string          `json:"cancel_reason,omitempty"`
	Periods         []AccrualPeriod `json:"periods"`
}

type AccrualPeriod struct {
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	Cents     int64  `json:"amount_cents"`
	EntryID   *int64 `json:"journal_entry_id,omitempty"`
}

func (s AccrualSchedule) HasPending() bool {
	if s.CancelEntry == nil {
		for _, p := range s.Periods {
			if p.EntryID == nil && p.Cents > 0 {
				return true
			}
		}
	}
	return false
}

type AccrualRun struct {
	Posted  []AccrualPeriod `json:"posted"`
	Skipped []*LockError    `json:"skipped"`
}

type accrualSource struct {
	entry, account, cents int64
	date                  string
}

func readAccrualSource(ctx context.Context, tx *sql.Tx, in AccrualInput) (accrualSource, error) {
	var lookup string
	switch in.SourceKind {
	case SourceManual:
		lookup = `SELECT j.id, j.date, p.account_id,
			CASE a.type WHEN 'income' THEN p.credit_cents ELSE p.debit_cents END
			FROM postings p JOIN journal_entries j ON j.id=p.entry_id JOIN accounts a ON a.id=p.account_id
			WHERE p.id=? AND j.source_type='manual' AND j.reversed_by IS NULL
			AND NOT EXISTS (SELECT 1 FROM asset_disposals d WHERE d.proceeds_posting_id=p.id)`
	case SourcePurchaseInvoice:
		lookup = `SELECT j.id, j.date, l.account_id, l.net_cents+l.nonrecoverable_vat_cents
			FROM purchase_invoice_lines l JOIN purchase_invoices i ON i.id=l.invoice_id
			JOIN journal_entries j ON j.id=i.journal_entry_id WHERE l.id=? AND i.status!='reversed' AND j.reversed_by IS NULL`
	case SourceSalesInvoice:
		lookup = `SELECT j.id, j.date, COALESCE(l.account_id, (SELECT a.id FROM accounts a WHERE a.code=CASE i.vat_treatment
			WHEN 'eu_b2b' THEN '4010' WHEN 'exempt' THEN '4020' ELSE '4000' END)), l.net_cents
			FROM sales_invoice_lines l JOIN sales_invoices i ON i.id=l.invoice_id
			JOIN journal_entries j ON j.id=i.journal_entry_id WHERE l.id=? AND i.status IN ('sent','paid') AND j.reversed_by IS NULL
			AND NOT EXISTS (SELECT 1 FROM sales_credit_note_lines c WHERE c.invoice_line_id=l.id)`
	default:
		return accrualSource{}, ErrInvalidAccrual
	}
	var s accrualSource
	err := tx.QueryRowContext(ctx, lookup, in.SourceLine).Scan(&s.entry, &s.date, &s.account, &s.cents)
	if errors.Is(err, sql.ErrNoRows) || err == nil && s.cents <= 0 {
		return s, fmt.Errorf("%w: choose a booked, uncorrected expense debit or income credit", ErrInvalidAccrual)
	}
	if err != nil {
		return s, fmt.Errorf("read accrual source: %w", err)
	}
	return s, nil
}

// Date-only arithmetic avoids time.Duration overflow on long coverage ranges.
func accrualDate(raw string) (time.Time, error) {
	t, err := time.Parse(time.DateOnly, raw)
	if err != nil || t.Year() < 1900 || t.Year() > 2300 {
		return time.Time{}, fmt.Errorf("%w: choose a date from 1900 through 2300", ErrInvalidAccrual)
	}
	return t, nil
}

func planAccrual(in AccrualInput, cents int64) ([]AccrualPeriod, error) {
	start, err := accrualDate(in.StartDate)
	if err != nil {
		return nil, err
	}
	choices := 0
	for _, set := range []bool{in.Months != 0, in.EndDate != "", len(in.PeriodEnds) != 0} {
		if set {
			choices++
		}
	}
	if choices != 1 || in.Months < 0 || in.Months > 600 || len(in.PeriodEnds) > 600 {
		return nil, fmt.Errorf("%w: choose months, coverage end, or custom period ends (up to 600 periods)", ErrInvalidAccrual)
	}
	ends := in.PeriodEnds
	firstMonth := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	switch {
	case in.Months > 0:
		for i := 1; i <= in.Months; i++ {
			ends = append(ends, firstMonth.AddDate(0, i, -1).Format(time.DateOnly))
		}
	case in.EndDate != "":
		end, dateErr := accrualDate(in.EndDate)
		if dateErr != nil {
			return nil, dateErr
		}
		for i := 1; i <= 600; i++ {
			last := firstMonth.AddDate(0, i, -1)
			if !last.Before(end) {
				ends = append(ends, in.EndDate)
				break
			}
			ends = append(ends, last.Format(time.DateOnly))
		}
		if ends[len(ends)-1] != in.EndDate {
			return nil, fmt.Errorf("%w: coverage exceeds 600 months", ErrInvalidAccrual)
		}
	}
	last, err := accrualDate(ends[len(ends)-1])
	if err != nil {
		return nil, err
	}
	total := (last.Unix()-start.Unix())/86400 + 1
	if total <= 0 {
		return nil, fmt.Errorf("%w: coverage ends before it starts", ErrInvalidAccrual)
	}
	if in.Months > 0 {
		total = int64(in.Months)
	}
	periods := make([]AccrualPeriod, 0, len(ends))
	next := start
	var previous int64
	for i, raw := range ends {
		end, dateErr := accrualDate(raw)
		if dateErr != nil || end.Before(next) || end.After(last) {
			return nil, fmt.Errorf("%w: period ends must be ordered and on or after their start", ErrInvalidAccrual)
		}
		part := (end.Unix()-start.Unix())/86400 + 1
		if in.Months > 0 {
			part = int64(i + 1)
		}
		allocated := cents/total*part + (cents%total*part+total/2)/total
		periods = append(periods, AccrualPeriod{StartDate: next.Format(time.DateOnly), EndDate: raw, Cents: allocated - previous})
		previous = allocated
		next = end.AddDate(0, 0, 1)
	}
	return periods, nil
}

func CreateAccrual(ctx context.Context, db *sql.DB, in AccrualInput, actor *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if roleErr := RequireAdmin(ctx, tx, actor); roleErr != nil {
		return 0, roleErr
	}
	source, err := readAccrualSource(ctx, tx, in)
	if err != nil {
		return 0, err
	}
	amount := in.AmountCents
	if amount == 0 {
		amount = source.cents
	}
	if amount <= 0 || amount > source.cents {
		return 0, fmt.Errorf("%w: amount exceeds the booked line amount or is negative", ErrInvalidAccrual)
	}
	periods, err := planAccrual(in, amount)
	if err != nil {
		return 0, err
	}
	s := AccrualSchedule{Template: in.Template, ResultAccount: source.account, AmountCents: amount,
		StartDate: in.StartDate, EndDate: periods[len(periods)-1].EndDate, SourceEntry: source.entry}
	clearing, err := validateAccrualAccounts(ctx, tx, s, source.date, periods[0].EndDate)
	if err != nil {
		return 0, err
	}
	s.ClearingAccount = clearing
	var exists bool
	if scanErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accrual_schedules WHERE source_kind=? AND source_line_id=?)`,
		in.SourceKind, in.SourceLine).Scan(&exists); scanErr != nil {
		return 0, scanErr
	}
	if exists {
		return 0, ErrAccrualSource
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO accrual_schedules
		(source_kind,source_line_id,source_entry_id,result_account_id,clearing_account_id,template,amount_cents,start_date,end_date)
		VALUES (?,?,?,?,?,?,?,?,?)`, in.SourceKind, in.SourceLine, s.SourceEntry, s.ResultAccount, s.ClearingAccount,
		s.Template, s.AmountCents, s.StartDate, s.EndDate)
	if err != nil {
		return 0, fmt.Errorf("create accrual schedule: %w", err)
	}
	s.ID, err = res.LastInsertId()
	if err != nil {
		return 0, err
	}
	entry, err := postAccrual(ctx, tx, s, source.date, amount, "source reclassification", true, actor)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accrual_schedules SET initial_entry_id=? WHERE id=?`, entry, s.ID); err != nil {
		return 0, err
	}
	for _, p := range periods {
		if _, err := tx.ExecContext(ctx, `INSERT INTO accrual_periods (schedule_id,start_date,end_date,amount_cents) VALUES (?,?,?,?)`,
			s.ID, p.StartDate, p.EndDate, p.Cents); err != nil {
			return 0, err
		}
	}
	if err := WriteAudit(ctx, tx, actor, "accrual_created", "accrual_schedules", &s.ID,
		fmt.Sprintf("%s %s–%s; source entry %d line %d, %d cents", s.Template, s.StartDate, s.EndDate, source.entry, in.SourceLine, amount)); err != nil {
		return 0, err
	}
	return s.ID, tx.Commit()
}

func validateAccrualAccounts(ctx context.Context, q Querier, s AccrualSchedule, sourceDate, firstEnd string) (int64, error) {
	account, err := GetAccountByID(ctx, q, s.ResultAccount)
	if err != nil {
		return 0, err
	}
	expense := s.Template == PrepaidExpense || s.Template == LateExpense
	late := s.Template == LateExpense || s.Template == LateIncome
	if !expense && s.Template != DeferredIncome && s.Template != LateIncome {
		return 0, fmt.Errorf("%w: choose a supported template", ErrInvalidAccrual)
	}
	if account.Archived || account.IsVATAccount || account.JournalControl() ||
		(expense && account.Role != RoleExpense) || (!expense && account.Role != RoleSales && account.Role != RoleRevenue) {
		return 0, fmt.Errorf("%w: template is incompatible with %s", ErrAccountRole, account.Code)
	}
	if mappingErr := account.checkLineAccount(); mappingErr != nil {
		return 0, mappingErr
	}
	if late && s.EndDate >= sourceDate || !late && firstEnd < sourceDate {
		return 0, fmt.Errorf("%w: late coverage must end before the source; prepaid/deferred periods must end on or after it", ErrInvalidAccrual)
	}
	code, role := "1980", RoleAsset
	if s.Template == LateExpense || s.Template == DeferredIncome {
		code, role = "2980", RoleLiability
	}
	clearing, err := GetAccountByCode(ctx, q, code)
	if err != nil {
		return 0, err
	}
	if clearing.Archived || clearing.IsVATAccount || clearing.JournalControl() || clearing.Role != role {
		return 0, fmt.Errorf("%w: configure accrual account %s with role %s", ErrAccountRole, code, role)
	}
	if mappingErr := clearing.checkLineAccount(); mappingErr != nil {
		return 0, mappingErr
	}
	return clearing.ID, nil
}

func postAccrual(ctx context.Context, tx *sql.Tx, s AccrualSchedule, date string, amount int64, what string, initial bool, actor *int64) (int64, error) {
	debit, credit := s.ClearingAccount, s.ResultAccount
	clearingDebit := s.Template == PrepaidExpense || s.Template == LateExpense
	if clearingDebit != initial {
		debit, credit = credit, debit
	}
	return PostEntry(ctx, tx, EntryInput{
		Date: date, Description: fmt.Sprintf("Accrual #%d: %s", s.ID, what), SourceType: SourceAccrual,
		SourceID: &s.ID, CreatedBy: actor, SupportReference: fmt.Sprintf("Source journal entry %d", s.SourceEntry),
		Lines: []PostingInput{{AccountID: debit, DebitCents: amount}, {AccountID: credit, CreditCents: amount}},
	})
}

// ListAccruals loads complete schedules that touch a reporting range, including
// future reversals. An empty range and a zero ID selects the register.
func ListAccruals(ctx context.Context, q Querier, id int64, from, to string) ([]AccrualSchedule, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.id,s.source_kind,s.source_line_id,s.source_entry_id,j.date,
		a.code,b.code,s.result_account_id,s.clearing_account_id,s.template,s.amount_cents,s.start_date,s.end_date,
		s.initial_entry_id,s.cancel_entry_id,COALESCE(c.date,''),s.cancel_reason,
		p.start_date,p.end_date,p.amount_cents,p.journal_entry_id
		FROM accrual_schedules s JOIN journal_entries j ON j.id=s.source_entry_id
		JOIN accounts a ON a.id=s.result_account_id JOIN accounts b ON b.id=s.clearing_account_id
		LEFT JOIN journal_entries c ON c.id=s.cancel_entry_id JOIN accrual_periods p ON p.schedule_id=s.id
		WHERE (?=0 OR s.id=?) AND (?='' OR (MIN(s.start_date,j.date)<=? AND MAX(s.end_date,j.date,COALESCE(c.date,''))>=?))
		ORDER BY s.id,p.end_date`, id, id, from, to, from)
	if err != nil {
		return nil, fmt.Errorf("list accruals: %w", err)
	}
	defer rows.Close()
	out := []AccrualSchedule{}
	for rows.Next() {
		var s AccrualSchedule
		var p AccrualPeriod
		if err := rows.Scan(&s.ID, &s.SourceKind, &s.SourceLine, &s.SourceEntry, &s.SourceDate, &s.ResultCode, &s.ClearingCode,
			&s.ResultAccount, &s.ClearingAccount, &s.Template, &s.AmountCents, &s.StartDate, &s.EndDate, &s.InitialEntry,
			&s.CancelEntry, &s.CancelDate, &s.CancelReason, &p.StartDate, &p.EndDate, &p.Cents, &p.EntryID); err != nil {
			return nil, fmt.Errorf("read accrual period: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].ID != s.ID {
			out = append(out, s)
		}
		out[len(out)-1].Periods = append(out[len(out)-1].Periods, p)
	}
	return out, rows.Err()
}

func getAccrual(ctx context.Context, q Querier, id int64) (AccrualSchedule, error) {
	if id <= 0 {
		return AccrualSchedule{}, ErrAccrualNotFound
	}
	out, err := ListAccruals(ctx, q, id, "", "")
	if err != nil {
		return AccrualSchedule{}, err
	}
	if len(out) == 0 {
		return AccrualSchedule{}, ErrAccrualNotFound
	}
	return out[0], nil
}

func RunAccrual(ctx context.Context, db *sql.DB, id int64, through string, actor *int64) (AccrualRun, error) {
	out := AccrualRun{Posted: []AccrualPeriod{}, Skipped: []*LockError{}}
	if _, err := accrualDate(through); err != nil {
		return out, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if roleErr := RequireAdmin(ctx, tx, actor); roleErr != nil {
		return out, roleErr
	}
	s, err := getAccrual(ctx, tx, id)
	if err != nil {
		return out, err
	}
	if s.CancelEntry != nil {
		return out, nil
	}
	for _, p := range s.Periods {
		if p.EndDate > through || p.EntryID != nil || p.Cents == 0 {
			continue
		}
		entry, postErr := postAccrual(ctx, tx, s, p.EndDate, p.Cents, "period recognition", false, actor)
		if locked, ok := AsLockError(postErr); ok {
			out.Skipped = append(out.Skipped, locked)
			continue
		}
		if postErr != nil {
			return AccrualRun{}, postErr
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accrual_periods SET journal_entry_id=? WHERE schedule_id=? AND end_date=?`,
			entry, id, p.EndDate); err != nil {
			return AccrualRun{}, err
		}
		p.EntryID = &entry
		out.Posted = append(out.Posted, p)
	}
	if len(out.Posted) > 0 {
		if err := WriteAudit(ctx, tx, actor, "accrual_run", "accrual_schedules", &id,
			fmt.Sprintf("Through %s: posted %d, locked %d", through, len(out.Posted), len(out.Skipped))); err != nil {
			return AccrualRun{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return AccrualRun{}, err
	}
	return out, nil
}

func CancelAccrual(ctx context.Context, db *sql.DB, id int64, date, reason string, actor *int64) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, ErrReasonRequired
	}
	if len(reason) > 1000 {
		return 0, fmt.Errorf("%w: cancellation reason is limited to 1000 bytes", ErrInvalidAccrual)
	}
	if _, err := accrualDate(date); err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if roleErr := RequireAdmin(ctx, tx, actor); roleErr != nil {
		return 0, roleErr
	}
	s, err := getAccrual(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if s.CancelEntry != nil {
		return *s.CancelEntry, nil
	}
	remaining := s.AmountCents
	earliest := s.SourceDate
	for _, p := range s.Periods {
		if p.EntryID != nil {
			remaining -= p.Cents
			earliest = max(earliest, p.EndDate)
		}
	}
	if remaining == 0 {
		return 0, ErrAccrualComplete
	}
	if date < earliest {
		return 0, fmt.Errorf("%w: cancellation cannot predate the source or a posted period", ErrInvalidAccrual)
	}
	entry, err := postAccrual(ctx, tx, s, date, remaining, "cancel unposted amount", false, actor)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accrual_schedules SET cancel_entry_id=?,cancel_reason=? WHERE id=?`, entry, reason, id); err != nil {
		return 0, err
	}
	if err := WriteAudit(ctx, tx, actor, "accrual_cancelled", "accrual_schedules", &id,
		fmt.Sprintf("%d cents, entry %d: %s", remaining, entry, reason)); err != nil {
		return 0, err
	}
	return entry, tx.Commit()
}

// CheckAccrualSourceCorrection keeps a source correction from stranding pending accruals.
// For a credit note, pass the invoice's selected line; for a journal reversal, pass zero.
func CheckAccrualSourceCorrection(ctx context.Context, q Querier, entry, line int64) error {
	var pending bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accrual_schedules s JOIN accrual_periods p ON p.schedule_id=s.id
		WHERE s.source_entry_id=? AND (?=0 OR s.source_line_id=?) AND s.cancel_entry_id IS NULL
		AND p.journal_entry_id IS NULL AND p.amount_cents>0)`, entry, line, line).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return ErrAccrualPending
	}
	return nil
}
