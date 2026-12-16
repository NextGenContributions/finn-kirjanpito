package tax

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// ErrVATDeadlineMustBeFiledFromReturn prevents closing a VAT deadline without locking its period.
var ErrVATDeadlineMustBeFiledFromReturn = errors.New("VAT periods must be confirmed locally from the VAT return")

// Filing stages of a done VAT deadline. A done VAT deadline means the return
// was confirmed locally; only recorded evidence makes it submitted or accepted.
const (
	FilingStageConfirmed  = "confirmed"
	FilingStageSubmitted  = "submitted"
	FilingStageAccepted   = "accepted"
	FilingStageLegacyMark = "legacy_mark"
)

// Deadline represents a persisted compliance deadline row in the deadlines table.
type Deadline struct {
	ID        int64
	Kind      string // "vat", "6b", "prh", "eu_sales"
	Period    string // e.g. "2026-03", "2026-Q1", "2026", "2026-05"
	PeriodEnd string // VAT period end for scheduled reminders
	DueDate   string // YYYY-MM-DD
	Status    string // "open" or "done"
	DoneAt    string
	// FilingStage is set on done VAT deadlines: confirmed (locally only),
	// submitted, accepted, or legacy_mark when no confirmed snapshot exists.
	FilingStage string
}

// VATPeriodDueDate computes the Finnish Tax Administration (Vero) due date for a VAT period.
//   - monthly:   12th of the 2nd month following the period month, shifted to next business day.
//   - quarterly: 12th of the 2nd month following the quarter's final month, shifted to next business day.
//   - annual:    last day of February of the following calendar year, shifted to next business day.
func VATPeriodDueDate(periodKind string, periodEnd time.Time) (time.Time, error) {
	switch periodKind {
	case "monthly", "quarterly":
		// First day of periodEnd's month + 2 months, then day 12.
		target := time.Date(periodEnd.Year(), periodEnd.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 2, 0)
		due := time.Date(target.Year(), target.Month(), 12, 0, 0, 0, 0, time.UTC)
		return NextBusinessDay(due), nil
	case "annual":
		nextYear := periodEnd.Year() + 1
		// Day 0 of March is the last day of February (handles leap years: 28 or 29).
		lastFeb := time.Date(nextYear, time.March, 0, 0, 0, 0, 0, time.UTC)
		return NextBusinessDay(lastFeb), nil
	default:
		return time.Time{}, fmt.Errorf("unsupported vat period kind %q", periodKind)
	}
}

// FinancialYearBounds returns the inclusive start and end dates of the financial year
// starting in fyStartMonth (1..12) for the given nominal FY start year.
func FinancialYearBounds(fyStartYear, fyStartMonth int) (start, end time.Time) {
	if fyStartMonth < 1 || fyStartMonth > 12 {
		fyStartMonth = 1
	}
	start = time.Date(fyStartYear, time.Month(fyStartMonth), 1, 0, 0, 0, 0, time.UTC)
	end = start.AddDate(1, 0, -1)
	return start, end
}

// Form6BDueDate returns the corporate tax return (6B) due date:
// within 4 months after the end of the financial year's last calendar month,
// shifted to the next business day if it falls on a weekend or Finnish holiday.
func Form6BDueDate(fyEnd time.Time) time.Time {
	return NextBusinessDay(addMonthsEndOfMonth(fyEnd, 4))
}

// PRHDueDate returns the Finnish Trade Register (PRH) financial statement filing due date:
// within 8 months after the end of the financial year's last calendar month,
// shifted to the next business day if it falls on a weekend or Finnish holiday.
func PRHDueDate(fyEnd time.Time) time.Time {
	return NextBusinessDay(addMonthsEndOfMonth(fyEnd, 8))
}

// EUSalesListDueDate returns the EU sales list (yhteenvetoilmoitus) due date for a calendar month:
// 20th of the following month, shifted to the next business day if weekend/holiday.
func EUSalesListDueDate(salesMonth time.Time) time.Time {
	nextMonth := time.Date(salesMonth.Year(), salesMonth.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
	due := time.Date(nextMonth.Year(), nextMonth.Month(), 20, 0, 0, 0, 0, time.UTC)
	return NextBusinessDay(due)
}

func addMonthsEndOfMonth(d time.Time, months int) time.Time {
	firstOfTargetMonth := time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, months, 0)
	// Day 0 of month+1 is the last day of target month.
	return time.Date(firstOfTargetMonth.Year(), firstOfTargetMonth.Month()+1, 0, 0, 0, 0, 0, time.UTC)
}

// CurrentFinancialYear returns the nominal FY start year containing now.
func CurrentFinancialYear(now time.Time, fyStartMonth int) int {
	if fyStartMonth < 1 || fyStartMonth > 12 {
		fyStartMonth = 1
	}
	fy := now.Year()
	if int(now.Month()) < fyStartMonth {
		fy--
	}
	return fy
}

// CalendarTurnover sums issued sales invoices by invoice date, less the credit
// notes dated in the year. Invoices credited by a legacy reversal (before
// credit notes existed) drop out entirely, as before.
func CalendarTurnover(ctx context.Context, q ledger.Querier, year int) (int64, error) {
	var cents int64
	start, end := fmt.Sprintf("%04d-01-01", year), fmt.Sprintf("%04d-01-01", year+1)
	err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0)
		FROM (
			SELECT s.journal_entry_id AS entry_id FROM sales_invoices s
			WHERE (s.status IN ('sent','paid')
			       OR EXISTS (SELECT 1 FROM sales_credit_notes c WHERE c.invoice_id = s.id AND c.legacy_reversal = 0))
			  AND s.date >= ? AND s.date < ?
			UNION ALL
			SELECT c.journal_entry_id FROM sales_credit_notes c
			WHERE c.legacy_reversal = 0 AND c.date >= ? AND c.date < ?
		) d
		JOIN journal_entries j ON j.id = d.entry_id AND j.source_type IN ('sales_invoice', 'sales_credit_note')
		JOIN postings p ON p.entry_id = j.id
		JOIN accounts a ON a.id = p.account_id AND a.pma_group = 'turnover' AND a.type = 'income'`,
		start, end, start, end).Scan(&cents)
	if err != nil {
		return 0, fmt.Errorf("query calendar turnover: %w", err)
	}
	return cents, nil
}

// GenerateDeadlines computes all statutory Finnish compliance deadlines for the current and previous
// calendar/financial years based on company settings and EU B2B sales months.
func GenerateDeadlines(cal Calendar, now time.Time, euSalesMonths []string) ([]Deadline, error) {
	periods, err := cal.Periods([]int{now.Year(), now.Year() - 1}, now)
	if err != nil {
		return nil, err
	}
	var out []Deadline
	for _, p := range periods {
		out = append(out, Deadline{Kind: "vat", Period: p.Code, PeriodEnd: p.EndDate, DueDate: p.DueDate, Status: "open"})
	}

	curFY := CurrentFinancialYear(now, cal.FYStartMonth)
	for _, fy := range []int{curFY - 1, curFY} {
		_, fyEnd := FinancialYearBounds(fy, cal.FYStartMonth)
		if fyEnd.Format(time.DateOnly) < cal.BookStartDate {
			continue
		}
		fyStr := fmt.Sprintf("%04d", fy)
		out = append(out,
			Deadline{
				Kind:    "6b",
				Period:  fyStr,
				DueDate: Form6BDueDate(fyEnd).Format("2006-01-02"),
				Status:  "open",
			},
			Deadline{
				Kind:    "prh",
				Period:  fyStr,
				DueDate: PRHDueDate(fyEnd).Format("2006-01-02"),
				Status:  "open",
			},
		)
	}

	seenEU := make(map[string]struct{}, len(euSalesMonths))
	for _, ym := range euSalesMonths {
		ym = strings.TrimSpace(ym)
		if ym == "" {
			continue
		}
		if _, dup := seenEU[ym]; dup {
			continue
		}
		mDate, err := time.Parse("2006-01", ym)
		if err != nil {
			continue
		}
		seenEU[ym] = struct{}{}
		out = append(out, Deadline{
			Kind:    "eu_sales",
			Period:  ym,
			DueDate: EUSalesListDueDate(mDate).Format("2006-01-02"),
			Status:  "open",
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].DueDate != out[j].DueDate {
			return out[i].DueDate < out[j].DueDate
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Period < out[j].Period
	})

	return out, nil
}

// SyncDeadlines returns only rolling reminders. ListDeadlines retains the complete history.
func SyncDeadlines(ctx context.Context, db *sql.DB, now time.Time) ([]Deadline, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin sync deadlines: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	generated, err := generateCurrentDeadlines(ctx, tx, now)
	if err != nil {
		return nil, err
	}
	for i := range generated {
		d := &generated[i]
		if execErr := tx.QueryRowContext(
			ctx,
			`INSERT INTO deadlines (kind, period, due_date, status)
			 VALUES (?, ?, ?, 'open')
			 ON CONFLICT(kind, period) DO UPDATE SET due_date =
			   CASE WHEN deadlines.status = 'done' THEN deadlines.due_date ELSE excluded.due_date END
			 RETURNING id, due_date, status, COALESCE(done_at, '')`,
			d.Kind, d.Period, d.DueDate,
		).Scan(&d.ID, &d.DueDate, &d.Status, &d.DoneAt); execErr != nil {
			return nil, fmt.Errorf("upsert deadline %s/%s: %w", d.Kind, d.Period, execErr)
		}
	}

	if err := annotateFilingStages(ctx, tx, generated); err != nil {
		return nil, err
	}
	if commitErr := tx.Commit(); commitErr != nil {
		return nil, fmt.Errorf("commit sync deadlines: %w", commitErr)
	}

	return generated, nil
}

// annotateFilingStages sets FilingStage on done VAT deadlines from the
// active revision and its recorded submission evidence.
func annotateFilingStages(ctx context.Context, q ledger.Querier, list []Deadline) error {
	rows, err := q.QueryContext(ctx, `SELECT s.period,
		CASE WHEN sub.accepted_on IS NOT NULL THEN 'accepted' WHEN sub.id IS NOT NULL THEN 'submitted' ELSE 'confirmed' END
		FROM vat_return_snapshots s
		LEFT JOIN vat_return_submissions sub ON sub.snapshot_id = s.id
		WHERE s.revision = (SELECT MAX(revision) FROM vat_return_snapshots x WHERE x.period = s.period)`)
	if err != nil {
		return fmt.Errorf("load VAT filing stages: %w", err)
	}
	defer rows.Close()
	stages := make(map[string]string)
	for rows.Next() {
		var period, stage string
		if err := rows.Scan(&period, &stage); err != nil {
			return fmt.Errorf("scan VAT filing stage: %w", err)
		}
		stages[period] = stage
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate VAT filing stages: %w", err)
	}
	for i := range list {
		d := &list[i]
		if d.Kind != "vat" || d.Status != "done" {
			continue
		}
		d.FilingStage = stages[d.Period]
		if d.FilingStage == "" {
			d.FilingStage = FilingStageLegacyMark
		}
	}
	return nil
}

// PreviewDeadlines computes the current schedule without modifying the persisted deadlines.
func PreviewDeadlines(ctx context.Context, db *sql.DB, now time.Time) ([]Deadline, error) {
	generated, err := generateCurrentDeadlines(ctx, db, now)
	if err != nil || generated == nil {
		return nil, err
	}
	existing, err := ListDeadlines(ctx, db)
	if err != nil {
		return nil, err
	}
	byPeriod := make(map[string]Deadline, len(existing))
	for _, d := range existing {
		byPeriod[d.Kind+"|"+d.Period] = d
	}
	for i := range generated {
		if d, ok := byPeriod[generated[i].Kind+"|"+generated[i].Period]; ok {
			generated[i].ID, generated[i].Status, generated[i].DoneAt = d.ID, d.Status, d.DoneAt
			if d.Status == "done" {
				generated[i].DueDate = d.DueDate
			}
		}
	}
	if err := annotateFilingStages(ctx, db, generated); err != nil {
		return nil, err
	}
	return generated, nil
}

func generateCurrentDeadlines(ctx context.Context, db ledger.Querier, now time.Time) ([]Deadline, error) {
	cal, err := LoadCalendar(ctx, db)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("load company for deadlines: %w", err)
	}

	euMonths, err := loadEUSalesMonths(ctx, db, cal)
	if err != nil {
		return nil, err
	}

	return GenerateDeadlines(cal, now, euMonths)
}

func loadEUSalesMonths(ctx context.Context, db ledger.Querier, cal Calendar) ([]string, error) {
	euRows, err := db.QueryContext(
		ctx,
		`SELECT DISTINCT substr(date, 1, 7) FROM (
		   SELECT s.date FROM sales_invoices s
		   WHERE s.vat_treatment = 'eu_b2b' AND s.vat_scope_reason = ''
		     AND (s.status IN ('sent', 'paid')
		          OR EXISTS (SELECT 1 FROM sales_credit_notes c WHERE c.invoice_id = s.id AND c.legacy_reversal = 0))
		   UNION ALL
		   SELECT c.date FROM sales_credit_notes c JOIN sales_invoices s ON s.id = c.invoice_id
		   WHERE s.vat_treatment = 'eu_b2b' AND s.vat_scope_reason = '' AND c.legacy_reversal = 0)
		 WHERE ? AND date >= ? AND (? = '' OR date <= ?)
		 ORDER BY 1`,
		cal.VATRegistered, max(cal.BookStartDate, cal.VATStartDate), cal.VATEndDate, cal.VATEndDate,
	)
	if err != nil {
		return nil, fmt.Errorf("query eu sales months: %w", err)
	}
	defer euRows.Close()

	var euMonths []string
	for euRows.Next() {
		var ym string
		if scanErr := euRows.Scan(&ym); scanErr != nil {
			return nil, fmt.Errorf("scan eu sales month: %w", scanErr)
		}
		euMonths = append(euMonths, ym)
	}
	if rowErr := euRows.Err(); rowErr != nil {
		return nil, fmt.Errorf("iterate eu sales months: %w", rowErr)
	}
	return euMonths, nil
}

// ListDeadlines returns all persisted deadlines ordered by due_date ascending.
func ListDeadlines(ctx context.Context, db *sql.DB) ([]Deadline, error) {
	rows, err := db.QueryContext(
		ctx,
		`SELECT id, kind, period, due_date, status, COALESCE(done_at, '')
		 FROM deadlines
		 ORDER BY due_date ASC, kind ASC, period ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("query deadlines: %w", err)
	}
	defer rows.Close()

	var out []Deadline
	for rows.Next() {
		var d Deadline
		if scanErr := rows.Scan(&d.ID, &d.Kind, &d.Period, &d.DueDate, &d.Status, &d.DoneAt); scanErr != nil {
			return nil, fmt.Errorf("scan deadline: %w", scanErr)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deadlines: %w", err)
	}
	if err := annotateFilingStages(ctx, db, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ToggleDeadline flips a deadline between 'open' and 'done' and writes an audit_log entry.
func ToggleDeadline(ctx context.Context, db *sql.DB, id int64, userID *int64) (Deadline, error) {
	return setDeadlineStatus(ctx, db, id, nil, userID)
}

// SetDeadlineStatus sets a non-VAT deadline to the requested status.
func SetDeadlineStatus(ctx context.Context, db *sql.DB, id int64, done bool, userID *int64) (Deadline, error) {
	return setDeadlineStatus(ctx, db, id, &done, userID)
}

func setDeadlineStatus(ctx context.Context, db *sql.DB, id int64, done *bool, userID *int64) (Deadline, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Deadline{}, fmt.Errorf("begin toggle deadline: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var d Deadline
	if err := tx.QueryRowContext(
		ctx,
		`SELECT id, kind, period, due_date, status, COALESCE(done_at, '') FROM deadlines WHERE id = ?`,
		id,
	).Scan(&d.ID, &d.Kind, &d.Period, &d.DueDate, &d.Status, &d.DoneAt); err != nil {
		return Deadline{}, err
	}
	if d.Kind == "vat" {
		return Deadline{}, ErrVATDeadlineMustBeFiledFromReturn
	}
	if done != nil && *done == (d.Status == "done") {
		if err := tx.Commit(); err != nil {
			return Deadline{}, fmt.Errorf("commit deadline status: %w", err)
		}
		return d, nil
	}

	now := time.Now().UTC().Format(time.RFC3339)
	action := "deadline_done"
	if d.Status == "open" {
		d.Status = "done"
		d.DoneAt = now
		if _, err := tx.ExecContext(ctx, `UPDATE deadlines SET status = 'done', done_at = ? WHERE id = ?`, now, id); err != nil {
			return Deadline{}, fmt.Errorf("mark deadline done: %w", err)
		}
	} else {
		action = "deadline_reopened"
		d.Status = "open"
		d.DoneAt = ""
		if _, err := tx.ExecContext(ctx, `UPDATE deadlines SET status = 'open', done_at = NULL WHERE id = ?`, id); err != nil {
			return Deadline{}, fmt.Errorf("reopen deadline: %w", err)
		}
	}

	if err := ledger.WriteAudit(ctx, tx, userID, action, "deadlines", &id, d.Kind+" "+d.Period); err != nil {
		return Deadline{}, fmt.Errorf("audit toggle deadline: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Deadline{}, fmt.Errorf("commit toggle deadline: %w", err)
	}
	return d, nil
}
