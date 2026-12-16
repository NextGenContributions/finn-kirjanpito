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
var ErrVATDeadlineMustBeFiledFromReturn = errors.New("VAT deadlines must be filed from the VAT return")

// Deadline represents a persisted compliance deadline row in the deadlines table.
type Deadline struct {
	ID      int64
	Kind    string // "vat", "6b", "prh", "eu_sales"
	Period  string // e.g. "2026-03", "2026-Q1", "2026", "2026-05"
	DueDate string // YYYY-MM-DD
	Status  string // "open" or "done"
	DoneAt  string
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

// parseOptionalDate parses a YYYY-MM-DD setting; empty or invalid input means "not set".
func parseOptionalDate(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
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

// GenerateDeadlines computes all statutory Finnish compliance deadlines for the current and previous
// calendar/financial years based on company settings and EU B2B sales months.
func GenerateDeadlines(vatRegistered bool, vatPeriod string, fyStartMonth int, vatStartDate string, now time.Time, euSalesMonths []string) ([]Deadline, error) {
	if fyStartMonth < 1 || fyStartMonth > 12 {
		fyStartMonth = 1
	}
	if vatPeriod == "" {
		vatPeriod = "monthly"
	}
	// VAT liability / bookkeeping start date (Kitsas "AlvAlkaa"): periods that ended
	// before the company existed are neither returns nor deadlines. Empty keeps the
	// historic two-year window for installs that never set it.
	vatStart, hasVATStart := parseOptionalDate(vatStartDate)

	var out []Deadline
	if vatRegistered {
		calYears := []int{now.Year() - 1, now.Year()}
		for _, y := range calYears {
			switch vatPeriod {
			case "monthly":
				for m := 1; m <= 12; m++ {
					start := time.Date(y, time.Month(m), 1, 0, 0, 0, 0, time.UTC)
					end := start.AddDate(0, 1, -1)
					if hasVATStart && end.Before(vatStart) {
						continue
					}
					due, err := VATPeriodDueDate("monthly", end)
					if err != nil {
						return nil, err
					}
					out = append(out, Deadline{
						Kind:    "vat",
						Period:  start.Format("2006-01"),
						DueDate: due.Format("2006-01-02"),
						Status:  "open",
					})
				}
			case "quarterly":
				for q := 1; q <= 4; q++ {
					start := time.Date(y, time.Month((q-1)*3+1), 1, 0, 0, 0, 0, time.UTC)
					end := start.AddDate(0, 3, -1)
					if hasVATStart && end.Before(vatStart) {
						continue
					}
					due, err := VATPeriodDueDate("quarterly", end)
					if err != nil {
						return nil, err
					}
					out = append(out, Deadline{
						Kind:    "vat",
						Period:  fmt.Sprintf("%04d-Q%d", y, q),
						DueDate: due.Format("2006-01-02"),
						Status:  "open",
					})
				}
			case "annual":
				end := time.Date(y, time.December, 31, 0, 0, 0, 0, time.UTC)
				if hasVATStart && end.Before(vatStart) {
					continue
				}
				due, err := VATPeriodDueDate("annual", end)
				if err != nil {
					return nil, err
				}
				out = append(out, Deadline{
					Kind:    "vat",
					Period:  fmt.Sprintf("%04d", y),
					DueDate: due.Format("2006-01-02"),
					Status:  "open",
				})
			default:
				return nil, fmt.Errorf("unsupported vat period kind %q", vatPeriod)
			}
		}
	}

	curFY := CurrentFinancialYear(now, fyStartMonth)
	for _, fy := range []int{curFY - 1, curFY} {
		_, fyEnd := FinancialYearBounds(fy, fyStartMonth)
		if hasVATStart && fyEnd.Before(vatStart) {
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

// SyncDeadlines generates deadlines from the current company settings and finalised EU B2B invoices,
// upserts them into the deadlines table while preserving existing done/open status, prunes stale
// generated rows, and returns the sorted list from the database.
func SyncDeadlines(ctx context.Context, db *sql.DB, now time.Time) ([]Deadline, error) {
	generated, err := generateCurrentDeadlines(ctx, db, now)
	if err != nil || generated == nil {
		return nil, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin sync deadlines: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	keep := make(map[string]struct{}, len(generated))
	for _, d := range generated {
		keep[d.Kind+"|"+d.Period] = struct{}{}
		if _, execErr := tx.ExecContext(
			ctx,
			`INSERT INTO deadlines (kind, period, due_date, status)
			 VALUES (?, ?, ?, 'open')
			 ON CONFLICT(kind, period) DO UPDATE SET due_date = excluded.due_date`,
			d.Kind, d.Period, d.DueDate,
		); execErr != nil {
			return nil, fmt.Errorf("upsert deadline %s/%s: %w", d.Kind, d.Period, execErr)
		}
	}

	if err := pruneStaleDeadlines(ctx, tx, keep); err != nil {
		return nil, err
	}

	if commitErr := tx.Commit(); commitErr != nil {
		return nil, fmt.Errorf("commit sync deadlines: %w", commitErr)
	}

	return ListDeadlines(ctx, db)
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
		}
	}
	return generated, nil
}

func generateCurrentDeadlines(ctx context.Context, db *sql.DB, now time.Time) ([]Deadline, error) {
	var vatRegInt, fyStartMonth int
	var vatPeriod, vatStartDate string
	err := db.QueryRowContext(
		ctx,
		`SELECT vat_registered, vat_period, fy_start_month, COALESCE(vat_start_date, '') FROM company WHERE id = 1`,
	).Scan(&vatRegInt, &vatPeriod, &fyStartMonth, &vatStartDate)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("load company for deadlines: %w", err)
	}

	euMonths, err := loadEUSalesMonths(ctx, db)
	if err != nil {
		return nil, err
	}

	return GenerateDeadlines(vatRegInt == 1, vatPeriod, fyStartMonth, vatStartDate, now, euMonths)
}

func loadEUSalesMonths(ctx context.Context, db *sql.DB) ([]string, error) {
	euRows, err := db.QueryContext(
		ctx,
		`SELECT DISTINCT substr(date, 1, 7)
		 FROM sales_invoices
		 WHERE vat_treatment = 'eu_b2b' AND status IN ('sent', 'paid')
		 ORDER BY 1`,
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

func pruneStaleDeadlines(ctx context.Context, tx *sql.Tx, keep map[string]struct{}) error {
	existingRows, err := tx.QueryContext(ctx, `SELECT id, kind, period FROM deadlines`)
	if err != nil {
		return fmt.Errorf("list existing deadlines: %w", err)
	}
	var staleIDs []int64
	func() {
		defer existingRows.Close()
		for existingRows.Next() {
			var id int64
			var kind, period string
			if scanErr := existingRows.Scan(&id, &kind, &period); scanErr != nil {
				err = fmt.Errorf("scan existing deadline: %w", scanErr)
				return
			}
			if _, ok := keep[kind+"|"+period]; !ok {
				staleIDs = append(staleIDs, id)
			}
		}
		if rowErr := existingRows.Err(); rowErr != nil {
			err = fmt.Errorf("iterate existing deadlines: %w", rowErr)
		}
	}()
	if err != nil {
		return err
	}

	for _, id := range staleIDs {
		if _, delErr := tx.ExecContext(ctx, `DELETE FROM deadlines WHERE id = ?`, id); delErr != nil {
			return fmt.Errorf("delete stale deadline %d: %w", id, delErr)
		}
	}
	return nil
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
