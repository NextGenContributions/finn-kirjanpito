package tax

import (
	"errors"
	"testing"
)

func TestCorpTaxRateBoundary(t *testing.T) {
	for year, want := range map[int]int{2014: 2000, 2026: 2000, 2027: 1800, 2040: 1800} {
		if bp, source, err := CorpTaxRateFor(year); err != nil || bp != want || source == "" {
			t.Fatalf("tax year %d: %d %q %v, want %d", year, bp, source, err, want)
		}
	}
	if _, _, err := CorpTaxRateFor(2013); !errors.Is(err, ErrCorpTaxYear) {
		t.Fatalf("2013 outside reviewed history: %v", err)
	}
	if LossLastTaxYear(2025) != 2035 || LossLastTaxYear(2026) != 2051 {
		t.Fatalf("loss periods: %d %d", LossLastTaxYear(2025), LossLastTaxYear(2026))
	}
}

func TestComputeCorporateTaxAdjustmentsAndLosses(t *testing.T) {
	// No adjustments and no losses: accounting result × rate.
	r, err := ComputeCorporateTax(CorporateTaxInput{TaxYear: 2026, PreTaxCents: 1_234_567})
	if err != nil || r.TaxableCents != 1_234_567 || r.TaxCents != 246_913 || r.EffectiveRateBP != 2000 {
		t.Fatalf("plain: %+v %v", r, err)
	}
	r, err = ComputeCorporateTax(CorporateTaxInput{TaxYear: 2027, PreTaxCents: 1_000_000,
		Adjustments:   []CorporateAdjustment{{AdjFines, 10_000}, {AdjRepresentation, 3}, {AdjExemptDividends, 50_000}, {AdjManualDeduct, 1}},
		Losses:        []LossLayer{{LossYear: 2025, AvailableCents: 100_000}, {LossYear: 2019, AvailableCents: 60_000}},
		AdvancesCents: 100_000, ExpensedCents: 20_000})
	// +10 000 fines, +2 (half of 3 rounded up), −50 000 dividends, −1 manual.
	if err != nil || r.AddBackCents != 10_002 || r.DeductionCents != 50_001 || r.TaxableBeforeLossCents != 960_001 {
		t.Fatalf("adjustments: %+v %v", r, err)
	}
	if r.LossUsedCents != 160_000 || len(r.LossUses) != 2 || r.LossUses[0].LossYear != 2019 || r.TaxableCents != 800_001 ||
		r.TaxCents != 144_000 || r.AdditionalExpenseCents != 124_000 || r.RemainingCents != 24_000 {
		t.Fatalf("losses and 18 %% tax: %+v", r)
	}
	r, err = ComputeCorporateTax(CorporateTaxInput{TaxYear: 2026, PreTaxCents: -5_000, Adjustments: []CorporateAdjustment{{AdjFines, 2_000}},
		Losses: []LossLayer{{LossYear: 2020, AvailableCents: 9_000}}, AdvancesCents: 1_000})
	if err != nil || r.LossCreatedCents != 3_000 || r.LossUsedCents != 0 || r.TaxCents != 0 || r.RemainingCents != -1_000 {
		t.Fatalf("loss year: %+v %v", r, err)
	}
	if _, err := ComputeCorporateTax(CorporateTaxInput{TaxYear: 2026, Adjustments: []CorporateAdjustment{{"unknown", 1}}}); !errors.Is(err, ErrCorporateAmount) {
		t.Fatalf("unknown category: %v", err)
	}
}
