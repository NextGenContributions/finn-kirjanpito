package reports

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// RetentionItem holds KPL 2:10 statutory retention deadlines for one financial year.
type RetentionItem struct {
	Year                    int
	FYStartDate             string
	FYEndDate               string
	VouchersDeletableAfter  string // YYYY-MM-DD (31 Dec of fyEnd.Year() + 6)
	VouchersDeletableYear   int
	StatementsDeletableDate string // YYYY-MM-DD (fyEnd + 10 years; 31 Dec YYYY+10 for calendar FY)
	StatementsDeletableYear int
}

// ComputeRetentionDates computes the KPL 2:10 retention deadlines for a financial year.
// Under Finnish Accounting Act (KPL 2:10):
//   - Vouchers (tositteet) must be kept at least 6 years from 31 Dec of the year in which the FY ended.
//   - Financial statements and ledgers must be kept at least 10 years from the end of the FY.
func ComputeRetentionDates(fyYear, fyStartMonth int) RetentionItem {
	start, end := tax.FinancialYearBounds(fyYear, fyStartMonth)
	voucherYear := end.Year() + 6
	voucherEnd := time.Date(voucherYear, time.December, 31, 0, 0, 0, 0, time.UTC)
	stmtEnd := end.AddDate(10, 0, 0)
	// Keep 31 Dec YEAR+10 aligned with end of calendar year for calendar FYs, or exact 10 years for non-calendar FYs.
	stmtYear := stmtEnd.Year()
	return RetentionItem{
		Year:                    fyYear,
		FYStartDate:             start.Format("2006-01-02"),
		FYEndDate:               end.Format("2006-01-02"),
		VouchersDeletableAfter:  voucherEnd.Format("2006-01-02"),
		VouchersDeletableYear:   voucherYear,
		StatementsDeletableDate: stmtEnd.Format("2006-01-02"),
		StatementsDeletableYear: stmtYear,
	}
}

// ListRetentionSchedule returns KPL 2:10 retention dates for every financial year present in the ledger
// (always including the current and previous financial year), ordered newest first.
func ListRetentionSchedule(ctx context.Context, db *sql.DB, now time.Time) ([]RetentionItem, error) {
	comp, err := invoicing.LoadCompanyProfile(ctx, db)
	if err != nil {
		return nil, err
	}
	fyStartMonth := comp.FYStartMonth
	if fyStartMonth < 1 || fyStartMonth > 12 {
		fyStartMonth = 1
	}

	curFY := tax.CurrentFinancialYear(now, fyStartMonth)
	yearsSet := map[int]struct{}{
		curFY:     {},
		curFY - 1: {},
	}

	ymQueries := []string{
		`SELECT DISTINCT substr(date, 1, 7) FROM journal_entries`,
		`SELECT DISTINCT substr(date, 1, 7) FROM sales_invoices`,
		`SELECT DISTINCT substr(date, 1, 7) FROM sales_credit_notes`,
		`SELECT DISTINCT substr(date, 1, 7) FROM purchase_invoices`,
	}
	for _, q := range ymQueries {
		if qErr := collectRetentionYearsFromQuery(ctx, db, q, fyStartMonth, yearsSet); qErr != nil {
			return nil, qErr
		}
	}
	if qErr := collectRetentionNoteYears(ctx, db, yearsSet); qErr != nil {
		return nil, qErr
	}

	years := make([]int, 0, len(yearsSet))
	for y := range yearsSet {
		years = append(years, y)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(years)))

	out := make([]RetentionItem, 0, len(years))
	for _, y := range years {
		out = append(out, ComputeRetentionDates(y, fyStartMonth))
	}
	return out, nil
}

func collectRetentionYearsFromQuery(ctx context.Context, db *sql.DB, query string, fyStartMonth int, yearsSet map[int]struct{}) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("query retention years: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var ym string
		if scanErr := rows.Scan(&ym); scanErr != nil {
			return fmt.Errorf("scan retention year-month: %w", scanErr)
		}
		if t, parseErr := time.Parse("2006-01", ym); parseErr == nil {
			fy := tax.CurrentFinancialYear(t, fyStartMonth)
			if fy >= 1990 && fy <= 2200 {
				yearsSet[fy] = struct{}{}
			}
		}
	}
	if rowErr := rows.Err(); rowErr != nil {
		return fmt.Errorf("iterate retention years: %w", rowErr)
	}
	return nil
}

func collectRetentionNoteYears(ctx context.Context, db *sql.DB, yearsSet map[int]struct{}) error {
	rows, err := db.QueryContext(ctx, `SELECT year FROM year_end_notes`)
	if err != nil {
		return fmt.Errorf("query year_end_notes years: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var y int
		if scanErr := rows.Scan(&y); scanErr != nil {
			return fmt.Errorf("scan note year: %w", scanErr)
		}
		if y >= 1990 && y <= 2200 {
			yearsSet[y] = struct{}{}
		}
	}
	if rowErr := rows.Err(); rowErr != nil {
		return fmt.Errorf("iterate note years: %w", rowErr)
	}
	return nil
}
