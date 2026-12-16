package tax

import (
	"testing"
	"time"
)

func dateUTC(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func TestEasterComputusAndHolidays(t *testing.T) {
	cases := []struct {
		year int
		want string
	}{
		{2026, "2026-04-05"},
		{2027, "2027-03-28"},
		{2028, "2028-04-16"},
	}
	for _, tc := range cases {
		got := EasterSunday(tc.year).Format("2006-01-02")
		if got != tc.want {
			t.Errorf("EasterSunday(%d) = %s, want %s", tc.year, got, tc.want)
		}
	}

	h2026 := FinnishHolidays(2026)
	expected2026 := []string{
		"2026-01-01", // New Year
		"2026-01-06", // Epiphany
		"2026-04-03", // Good Friday
		"2026-04-06", // Easter Monday
		"2026-05-01", // May Day
		"2026-05-14", // Ascension Day
		"2026-06-19", // Midsummer Eve
		"2026-06-20", // Midsummer Day
		"2026-10-31", // All Saints
		"2026-12-06", // Independence Day
		"2026-12-25", // Christmas
		"2026-12-26", // Boxing Day
	}
	for _, d := range expected2026 {
		if _, ok := h2026[d]; !ok {
			t.Errorf("missing expected 2026 Finnish holiday %s", d)
		}
	}
}

func TestVATPeriodDueDate(t *testing.T) {
	tests := []struct {
		name      string
		kind      string
		periodEnd time.Time
		wantDate  string
	}{
		{"Oct 2026 Saturday shifts to Monday", "monthly", dateUTC(2026, time.October, 31), "2026-12-14"},
		{"Dec 2026 on Friday", "monthly", dateUTC(2026, time.December, 31), "2027-02-12"},
		{"Q1 2026", "quarterly", dateUTC(2026, time.March, 31), "2026-05-12"},
		{"Q3 2026", "quarterly", dateUTC(2026, time.September, 30), "2026-11-12"},
		{"Annual 2024 non-leap", "annual", dateUTC(2024, time.December, 31), "2025-02-28"},
		{"Annual 2025 Saturday shifts to March 2", "annual", dateUTC(2025, time.December, 31), "2026-03-02"},
		{"Annual 2027 leap year Feb 29", "annual", dateUTC(2027, time.December, 31), "2028-02-29"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := VATPeriodDueDate(tc.kind, tc.periodEnd)
			if err != nil {
				t.Fatalf("VATPeriodDueDate: %v", err)
			}
			if got.Format("2006-01-02") != tc.wantDate {
				t.Fatalf("got %s, want %s", got.Format("2006-01-02"), tc.wantDate)
			}
		})
	}
}

func TestCalendarDateValidation(t *testing.T) {
	for _, cal := range []Calendar{
		{BookStartDate: "2025-02-29"},
		{VATEndDate: "2025-02-29"},
		{BookStartDate: "2025-03-01", VATEndDate: "2025-02-28"},
		{VATStartDate: "2025-03-01", VATEndDate: "2025-02-28"},
	} {
		if err := cal.ValidateDates(); err == nil {
			t.Errorf("accepted invalid calendar: %+v", cal)
		}
	}
}

func TestCorporateAndEUDeadlines(t *testing.T) {
	// 2027 FY ending 2027-12-31: 4 months -> 2028-04-30 (Sunday), 2028-05-01 (Vappu holiday) -> 2028-05-02 (Tuesday).
	got6B := Form6BDueDate(dateUTC(2027, time.December, 31))
	if got6B.Format("2006-01-02") != "2028-05-02" {
		t.Fatalf("Form6BDueDate(2027-12-31) = %s, want 2028-05-02", got6B.Format("2006-01-02"))
	}

	// Non-calendar FY ending 2026-03-31 -> 6B 2026-07-31, PRH 2026-11-30.
	_, fyEnd := FinancialYearBounds(2025, 4)
	if fyEnd.Format("2006-01-02") != "2026-03-31" {
		t.Fatalf("fyEnd = %s, want 2026-03-31", fyEnd.Format("2006-01-02"))
	}
	if d := Form6BDueDate(fyEnd).Format("2006-01-02"); d != "2026-07-31" {
		t.Fatalf("non-calendar 6B = %s, want 2026-07-31", d)
	}
	if d := PRHDueDate(fyEnd).Format("2006-01-02"); d != "2026-11-30" {
		t.Fatalf("non-calendar PRH = %s, want 2026-11-30", d)
	}

	// Calendar FY ending 2026-12-31 -> PRH 2027-08-31.
	if d := PRHDueDate(dateUTC(2026, time.December, 31)).Format("2006-01-02"); d != "2027-08-31" {
		t.Fatalf("PRHDueDate(2026-12-31) = %s, want 2027-08-31", d)
	}

	// EU sales list: May 2026 -> Jun 20 is Saturday -> Jun 22 Monday.
	if d := EUSalesListDueDate(dateUTC(2026, time.May, 1)).Format("2006-01-02"); d != "2026-06-22" {
		t.Fatalf("EUSalesListDueDate(2026-05) = %s, want 2026-06-22", d)
	}
}

func TestGenerateDeadlinesVariants(t *testing.T) {
	now := dateUTC(2026, time.December, 15)

	t.Run("monthly VAT + EU sales + 6B/PRH", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATRegistered: true, VATPeriod: "monthly", FYStartMonth: 1}, now, []string{"2026-05", "2026-05"})
		if err != nil {
			t.Fatalf("GenerateDeadlines monthly: %v", err)
		}
		// 24 VAT months + 2*6B + 2*PRH + 1 EU sales = 29
		if len(got) != 29 {
			t.Fatalf("len(got) = %d, want 29", len(got))
		}
		counts := map[string]int{}
		for _, d := range got {
			counts[d.Kind]++
		}
		if counts["vat"] != 24 || counts["6b"] != 2 || counts["prh"] != 2 || counts["eu_sales"] != 1 {
			t.Fatalf("unexpected kind counts: %+v", counts)
		}
	})

	t.Run("quarterly VAT", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATRegistered: true, VATPeriod: "quarterly", FYStartMonth: 1}, now, nil)
		if err != nil {
			t.Fatalf("GenerateDeadlines quarterly: %v", err)
		}
		// 8 VAT quarters + 2*6B + 2*PRH = 12
		if len(got) != 12 {
			t.Fatalf("len(got) = %d, want 12", len(got))
		}
		var foundQ1 bool
		for _, d := range got {
			if d.Kind == "vat" && d.Period == "2026-Q1" && d.DueDate == "2026-05-12" {
				foundQ1 = true
			}
		}
		if !foundQ1 {
			t.Fatalf("missing 2026-Q1 due 2026-05-12")
		}
	})

	t.Run("annual VAT", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATRegistered: true, VATPeriod: "annual", FYStartMonth: 1}, now, nil)
		if err != nil {
			t.Fatalf("GenerateDeadlines annual: %v", err)
		}
		// 2 VAT annual + 2*6B + 2*PRH = 6
		if len(got) != 6 {
			t.Fatalf("len(got) = %d, want 6", len(got))
		}
		var found2025, found2026 bool
		for _, d := range got {
			if d.Kind == "vat" && d.Period == "2025" && d.DueDate == "2026-03-02" {
				found2025 = true
			}
			if d.Kind == "vat" && d.Period == "2026" && d.DueDate == "2027-03-01" {
				found2026 = true
			}
		}
		if !found2025 || !found2026 {
			t.Fatalf("unexpected annual VAT periods: %+v", got)
		}
	})

	t.Run("not VAT-registered skips VAT periods", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATPeriod: "monthly", FYStartMonth: 4}, dateUTC(2026, time.May, 10), nil)
		if err != nil {
			t.Fatalf("GenerateDeadlines non-VAT: %v", err)
		}
		// 0 VAT + 2*6B + 2*PRH = 4
		if len(got) != 4 {
			t.Fatalf("len(got) = %d, want 4", len(got))
		}
		for _, d := range got {
			if d.Kind == "vat" {
				t.Fatalf("unexpected VAT deadline for non-VAT company: %+v", d)
			}
		}
		// Nominal FY 2025 (start Apr 2025, end 2026-03-31): 6B 2026-07-31, PRH 2026-11-30
		var got6B, gotPRH string
		for _, d := range got {
			if d.Period == "2025" && d.Kind == "6b" {
				got6B = d.DueDate
			}
			if d.Period == "2025" && d.Kind == "prh" {
				gotPRH = d.DueDate
			}
		}
		if got6B != "2026-07-31" || gotPRH != "2026-11-30" {
			t.Fatalf("FY 2025 non-calendar deadlines got 6B=%s PRH=%s, want 2026-07-31 / 2026-11-30", got6B, gotPRH)
		}
	})
}

func TestGenerateDeadlinesRespectsVATStartDate(t *testing.T) {
	now := dateUTC(2026, time.December, 16)
	const start = "2026-08-15"

	t.Run("monthly clips periods that ended before the start", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATRegistered: true, VATPeriod: "monthly", FYStartMonth: 1, VATStartDate: start, BookStartDate: "2025-01-01"}, now, nil)
		if err != nil {
			t.Fatalf("GenerateDeadlines: %v", err)
		}
		var periods []string
		prior := map[string]bool{}
		for _, d := range got {
			if d.Kind == "vat" {
				periods = append(periods, d.Period)
			}
			if d.Period == "2025" {
				prior[d.Kind] = true
			}
		}
		if !prior["6b"] || !prior["prh"] {
			t.Fatalf("VAT registration removed earlier obligations: %v", prior)
		}
		if len(periods) != 5 {
			t.Fatalf("VAT periods = %v, want 2026-08..2026-12", periods)
		}
		for _, p := range periods {
			if p < "2026-08" {
				t.Fatalf("period %s ended before the VAT start date", p)
			}
		}
	})

	t.Run("quarterly keeps the quarter that contains the start", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATRegistered: true, VATPeriod: "quarterly", FYStartMonth: 1, VATStartDate: start}, now, nil)
		if err != nil {
			t.Fatalf("GenerateDeadlines: %v", err)
		}
		var periods []string
		for _, d := range got {
			if d.Kind == "vat" {
				periods = append(periods, d.Period)
			}
		}
		if len(periods) != 2 || periods[0] != "2026-Q3" || periods[1] != "2026-Q4" {
			t.Fatalf("quarterly VAT periods = %v, want [2026-Q3 2026-Q4]", periods)
		}
	})

	t.Run("annual only current year", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATRegistered: true, VATPeriod: "annual", FYStartMonth: 1, VATStartDate: start}, now, nil)
		if err != nil {
			t.Fatalf("GenerateDeadlines: %v", err)
		}
		var periods []string
		for _, d := range got {
			if d.Kind == "vat" {
				periods = append(periods, d.Period)
			}
		}
		if len(periods) != 1 || periods[0] != "2026" {
			t.Fatalf("annual VAT periods = %v, want [2026]", periods)
		}
	})

	t.Run("empty start keeps the two-year window", func(t *testing.T) {
		got, err := GenerateDeadlines(Calendar{VATRegistered: true, VATPeriod: "monthly", FYStartMonth: 1}, now, nil)
		if err != nil {
			t.Fatalf("GenerateDeadlines: %v", err)
		}
		count := 0
		for _, d := range got {
			if d.Kind == "vat" {
				count++
			}
		}
		if count != 24 {
			t.Fatalf("monthly VAT periods without start = %d, want 24", count)
		}
	})
}
