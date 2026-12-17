package tax

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// Calendar uses inclusive ISO dates. Empty dates leave that boundary open.
type Calendar struct {
	VATRegistered bool
	VATPeriod     string
	FYStartMonth  int
	BookStartDate string
	VATStartDate  string
	VATEndDate    string
	filedMonths   map[string]string
	history       map[string]historicalPeriod
}

type historicalPeriod struct {
	period             Period
	calcStart, calcEnd string
}

func (c Calendar) ValidateDates() error {
	for _, date := range []string{c.BookStartDate, c.VATStartDate, c.VATEndDate} {
		if date != "" {
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				return fmt.Errorf("invalid calendar date: %w", err)
			}
		}
	}
	if c.VATEndDate != "" && c.VATEndDate < max(c.BookStartDate, c.VATStartDate) {
		return fmt.Errorf("VAT end date precedes bookkeeping or VAT start")
	}
	return nil
}

func (c Calendar) VATLiable(date string) bool {
	return (c.VATRegistered || c.VATEndDate != "") && date >= c.VATStartDate && (c.VATEndDate == "" || date <= c.VATEndDate)
}

// ReturnBounds clips the calculation, not the statutory period, due date or locks.
func (c Calendar) ReturnBounds(p Period) (start, end string) {
	// A replacement uses the liability interval of the frozen return, not current settings.
	if h, ok := c.history[p.Code]; ok && h.calcStart != "" {
		return h.calcStart, h.calcEnd
	}
	return c.scheduleBounds(p)
}

func (c Calendar) scheduleBounds(p Period) (start, end string) {
	start = max(p.StartDate, c.BookStartDate, c.VATStartDate)
	end = p.EndDate
	if c.VATEndDate != "" {
		end = min(end, c.VATEndDate)
	}
	return start, end
}

func LoadCalendar(ctx context.Context, q ledger.Querier) (Calendar, error) {
	var c Calendar
	err := q.QueryRowContext(ctx, `SELECT vat_registered, vat_period, fy_start_month,
		book_start_date, vat_start_date, vat_end_date FROM company WHERE id = 1`).
		Scan(&c.VATRegistered, &c.VATPeriod, &c.FYStartMonth, &c.BookStartDate, &c.VATStartDate, &c.VATEndDate)
	if err != nil {
		return Calendar{}, fmt.Errorf("load calendar: %w", err)
	}
	if dateErr := c.ValidateDates(); dateErr != nil {
		return Calendar{}, dateErr
	}
	rows, err := q.QueryContext(ctx, `SELECT s.period, s.period_kind, s.period_start, s.due_date, s.calc_start, s.calc_end
		FROM vat_return_snapshots s
		WHERE s.revision = (SELECT MAX(revision) FROM vat_return_snapshots WHERE period=s.period)
		UNION ALL
		SELECT d.period, '', '', d.due_date, '', '' FROM deadlines d WHERE d.kind='vat'
		AND (d.status='done' OR EXISTS (
			SELECT 1 FROM period_lock_reasons l WHERE l.reason='vat_filing' AND l.ref=d.period))
		AND NOT EXISTS (SELECT 1 FROM vat_return_snapshots s WHERE s.period=d.period)
		ORDER BY 1`)
	if err != nil {
		return Calendar{}, fmt.Errorf("load VAT history: %w", err)
	}
	defer rows.Close()
	c.filedMonths = make(map[string]string)
	c.history = make(map[string]historicalPeriod)
	for rows.Next() {
		var code, kind, start, due, calcStart, calcEnd string
		if err := rows.Scan(&code, &kind, &start, &due, &calcStart, &calcEnd); err != nil {
			return Calendar{}, err
		}
		p, err := decodePeriod(code)
		if err != nil {
			return Calendar{}, err
		}
		if kind != "" && (p.Kind != kind || p.StartDate != start) {
			return Calendar{}, fmt.Errorf("inconsistent VAT period history for %q", code)
		}
		p.DueDate = due
		c.history[p.Code] = historicalPeriod{p, calcStart, calcEnd}
		for _, month := range p.Months {
			c.filedMonths[month] = p.Code
		}
	}
	return c, rows.Err()
}

// Period represents a monthly, quarterly, or annual Finnish VAT reporting period.
type Period struct {
	Code      string   `json:"code"`       // e.g. "2026-03", "2026-Q1", "2026"
	Kind      string   `json:"kind"`       // "monthly", "quarterly", "annual"
	StartDate string   `json:"start_date"` // YYYY-MM-DD
	EndDate   string   `json:"end_date"`   // YYYY-MM-DD
	DueDate   string   `json:"due_date"`   // YYYY-MM-DD
	Months    []string `json:"months"`     // covered YYYY-MM periods for period_locks
}

// Periods returns reportable periods newest first within each requested year.
func (c Calendar) Periods(years []int, today time.Time) ([]Period, error) {
	var out []Period
	seen := make(map[int]bool)
	for _, y := range years {
		if seen[y] {
			continue
		}
		seen[y] = true
		prefix := fmt.Sprintf("%04d-", y)
		var periods []Period
		for m := time.December; m >= time.January; {
			p, err := PeriodForDate(c.VATPeriod, time.Date(y, m, 1, 0, 0, 0, 0, time.UTC))
			if err != nil {
				return nil, err
			}
			if _, historical := c.history[p.Code]; !historical && c.scheduled(p, today) {
				periods = append(periods, p)
			}
			m -= time.Month(len(p.Months))
		}
		for _, h := range c.history {
			if strings.HasPrefix(h.period.StartDate, prefix) {
				periods = append(periods, h.period)
			}
		}
		sort.Slice(periods, func(i, j int) bool {
			if periods[i].EndDate != periods[j].EndDate {
				return periods[i].EndDate > periods[j].EndDate
			}
			return periods[i].Code < periods[j].Code
		})
		out = append(out, periods...)
	}
	return out, nil
}

func (c Calendar) scheduled(p Period, today time.Time) bool {
	start, end := c.scheduleBounds(p)
	if (!c.VATRegistered && c.VATEndDate == "") || p.Kind != c.VATPeriod || start > end || start > today.Format(time.DateOnly) {
		return false
	}
	// Do not generate replacement reminders for months already covered under
	// another frequency. Partial overlaps still need attention, not a silent skip.
	for _, m := range p.Months {
		if code := c.filedMonths[m]; code == "" || code == p.Code {
			return true
		}
	}
	return false
}

func (c Calendar) ParsePeriod(code string, today time.Time) (Period, error) {
	p, err := decodePeriod(code)
	if err != nil {
		return Period{}, err
	}
	if h, ok := c.history[p.Code]; ok {
		return h.period, nil
	}
	if !c.scheduled(p, today) {
		return Period{}, fmt.Errorf("VAT period %q is outside the company schedule", code)
	}
	return p, nil
}

func (c Calendar) OverlapsFiling(p Period) bool {
	for _, m := range p.Months {
		if code := c.filedMonths[m]; code != "" && code != p.Code {
			return true
		}
	}
	return false
}

func decodePeriod(code string) (Period, error) {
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
		if err != nil || y < 1990 || y > 2200 || errQ != nil || q < 1 || q > 4 {
			return Period{}, fmt.Errorf("invalid quarterly period %q", code)
		}
		return BuildQuarterlyPeriod(y, q)
	}
	if len(code) == 7 && code[4] == '-' {
		t, err := time.Parse("2006-01", code)
		if err != nil || t.Year() < 1990 || t.Year() > 2200 {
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
	due, err := VATPeriodDueDate("monthly", end)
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
	due, err := VATPeriodDueDate("quarterly", end)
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
	due, err := VATPeriodDueDate("annual", end)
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
