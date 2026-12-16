// Package vat computes Finnish VAT returns, period schedules, MyTax summaries, and period filing locks.
package vat

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Period represents a monthly, quarterly, or annual Finnish VAT reporting period.
type Period struct {
	Code      string   `json:"code"`       // e.g. "2026-03", "2026-Q1", "2026"
	Kind      string   `json:"kind"`       // "monthly", "quarterly", "annual"
	StartDate string   `json:"start_date"` // YYYY-MM-DD
	EndDate   string   `json:"end_date"`   // YYYY-MM-DD
	DueDate   string   `json:"due_date"`   // YYYY-MM-DD
	Months    []string `json:"months"`     // covered YYYY-MM periods for period_locks
}

// ListPeriodsForYears returns all VAT periods for the given years (ordered newest first).
func ListPeriodsForYears(kind string, years []int) ([]Period, error) {
	if kind != "monthly" && kind != "quarterly" && kind != "annual" {
		return nil, fmt.Errorf("unsupported vat period kind %q", kind)
	}
	var out []Period
	for _, y := range years {
		switch kind {
		case "monthly":
			for m := 12; m >= 1; m-- {
				p, err := BuildMonthlyPeriod(y, time.Month(m))
				if err != nil {
					return nil, err
				}
				out = append(out, p)
			}
		case "quarterly":
			for q := 4; q >= 1; q-- {
				p, err := BuildQuarterlyPeriod(y, q)
				if err != nil {
					return nil, err
				}
				out = append(out, p)
			}
		case "annual":
			p, err := BuildAnnualPeriod(y)
			if err != nil {
				return nil, err
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// FilterPeriodsSince drops periods that ended before the given date (the company's
// VAT liability / bookkeeping start, "AlvAlkaa"). Empty since returns periods unchanged.
func FilterPeriodsSince(periods []Period, since string) []Period {
	since = strings.TrimSpace(since)
	if since == "" {
		return periods
	}
	out := make([]Period, 0, len(periods))
	for _, period := range periods {
		if period.EndDate >= since {
			out = append(out, period)
		}
	}
	return out
}

// ParsePeriod parses a period code ("YYYY-MM", "YYYY-Q1".."YYYY-Q4", or "YYYY").
func ParsePeriod(code string) (Period, error) {
	code = strings.TrimSpace(code)
	if len(code) == 4 {
		y, err := strconv.Atoi(code)
		if err != nil || y < 1990 || y > 2200 {
			return Period{}, fmt.Errorf("invalid annual period %q", code)
		}
		return BuildAnnualPeriod(y)
	}
	if len(code) == 7 && code[4] == '-' && (code[5] == 'Q' || code[5] == 'q') {
		y, err := strconv.Atoi(code[:4])
		q, errQ := strconv.Atoi(code[6:])
		if err != nil || errQ != nil || q < 1 || q > 4 {
			return Period{}, fmt.Errorf("invalid quarterly period %q", code)
		}
		return BuildQuarterlyPeriod(y, q)
	}
	if len(code) == 7 && code[4] == '-' {
		t, err := time.Parse("2006-01", code)
		if err != nil {
			return Period{}, fmt.Errorf("invalid monthly period %q", code)
		}
		return BuildMonthlyPeriod(t.Year(), t.Month())
	}
	return Period{}, fmt.Errorf("unrecognized period %q", code)
}

// BuildMonthlyPeriod constructs a monthly VAT period.
func BuildMonthlyPeriod(year int, month time.Month) (Period, error) {
	start := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, -1)
	due, err := tax.VATPeriodDueDate("monthly", end)
	if err != nil {
		return Period{}, err
	}
	code := start.Format("2006-01")
	return Period{
		Code:      code,
		Kind:      "monthly",
		StartDate: start.Format("2006-01-02"),
		EndDate:   end.Format("2006-01-02"),
		DueDate:   due.Format("2006-01-02"),
		Months:    []string{code},
	}, nil
}

// BuildQuarterlyPeriod constructs a quarterly VAT period (q = 1..4).
func BuildQuarterlyPeriod(year, q int) (Period, error) {
	if q < 1 || q > 4 {
		return Period{}, fmt.Errorf("quarter %d out of range", q)
	}
	startMonth := time.Month((q-1)*3 + 1)
	start := time.Date(year, startMonth, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 3, -1)
	due, err := tax.VATPeriodDueDate("quarterly", end)
	if err != nil {
		return Period{}, err
	}
	months := []string{
		start.Format("2006-01"),
		start.AddDate(0, 1, 0).Format("2006-01"),
		start.AddDate(0, 2, 0).Format("2006-01"),
	}
	return Period{
		Code:      fmt.Sprintf("%04d-Q%d", year, q),
		Kind:      "quarterly",
		StartDate: start.Format("2006-01-02"),
		EndDate:   end.Format("2006-01-02"),
		DueDate:   due.Format("2006-01-02"),
		Months:    months,
	}, nil
}

// BuildAnnualPeriod constructs a calendar-year annual VAT period.
func BuildAnnualPeriod(year int) (Period, error) {
	start := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC)
	due, err := tax.VATPeriodDueDate("annual", end)
	if err != nil {
		return Period{}, err
	}
	months := make([]string, 0, 12)
	for m := 1; m <= 12; m++ {
		months = append(months, fmt.Sprintf("%04d-%02d", year, m))
	}
	return Period{
		Code:      fmt.Sprintf("%04d", year),
		Kind:      "annual",
		StartDate: start.Format("2006-01-02"),
		EndDate:   end.Format("2006-01-02"),
		DueDate:   due.Format("2006-01-02"),
		Months:    months,
	}, nil
}

// PeriodForDate returns the VAT period containing d for the configured kind.
func PeriodForDate(kind string, d time.Time) (Period, error) {
	switch kind {
	case "monthly":
		return BuildMonthlyPeriod(d.Year(), d.Month())
	case "quarterly":
		q := (int(d.Month())-1)/3 + 1
		return BuildQuarterlyPeriod(d.Year(), q)
	case "annual":
		return BuildAnnualPeriod(d.Year())
	default:
		return Period{}, fmt.Errorf("unsupported vat period kind %q", kind)
	}
}
