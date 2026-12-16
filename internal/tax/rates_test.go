package tax

import (
	"errors"
	"testing"
	"time"
)

func TestCurrentRates2026(t *testing.T) {
	rt := CurrentRates(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	if rt.AsOf != "2026-06-15" {
		t.Fatalf("AsOf = %q, want 2026-06-15", rt.AsOf)
	}
	if rt.VATStandardBP != 2550 || rt.VATReducedFoodBP != 1350 || rt.VATReducedMediaBP != 1000 || rt.VATZeroBP != 0 {
		t.Fatalf("unexpected 2026 VAT rates: %+v", rt)
	}
	if rt.CorpTaxRateBP != 2000 {
		t.Fatalf("CorpTaxRateBP = %d, want 2000", rt.CorpTaxRateBP)
	}
	if rt.VATRegistrationTurnover != 20_000_00 || rt.VATAnnualTurnoverLimit != 30_000_00 || rt.VATQuarterlyTurnoverLimit != 100_000_00 {
		t.Fatalf("unexpected VAT thresholds: %+v", rt)
	}
	if rt.AuditBalanceSheetLimit != 100_000_00 || rt.AuditTurnoverLimit != 200_000_00 || rt.AuditMaxEmployees != 3 {
		t.Fatalf("unexpected audit thresholds: %+v", rt)
	}
	if rt.MicroBalanceSheetLimit != 450_000_00 || rt.MicroTurnoverLimit != 900_000_00 || rt.MicroMaxEmployees != 10 {
		t.Fatalf("unexpected micro thresholds: %+v", rt)
	}
	if len(rt.Rates) != 4 {
		t.Fatalf("len(Rates) = %d, want 4", len(rt.Rates))
	}
}

func TestIsValidVATRateBP(t *testing.T) {
	d2026 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, bp := range []int{2550, 1350, 1000, 0} {
		if !IsValidVATRateBP(bp, d2026) {
			t.Errorf("expected %d bp to be valid in 2026", bp)
		}
	}
	if IsValidVATRateBP(1400, d2026) {
		t.Errorf("did not expect 1400 bp to be valid in 2026")
	}
	d2025 := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	if !IsValidVATRateBP(1400, d2025) {
		t.Errorf("expected 1400 bp to be valid in 2025")
	}
}

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestVATRateBoundaries(t *testing.T) {
	cases := []struct {
		family RateFamily
		date   string
		want   int
	}{
		{RateStandard, "2024-08-31", 2400},
		{RateStandard, "2024-09-01", 2550},
		{RateMiddle, "2025-12-31", 1400},
		{RateMiddle, "2026-01-01", 1350},
		{RateReduced, "2024-08-31", 1000},
		{RateReduced, "2026-01-01", 1000},
	}
	for _, c := range cases {
		got, err := VATRateFor(c.family, day(c.date))
		if err != nil || got != c.want {
			t.Errorf("VATRateFor(%s, %s) = %d, %v; want %d", c.family, c.date, got, err, c.want)
		}
	}
	if _, err := VATRateFor(RateStandard, day("2012-12-31")); !errors.Is(err, ErrTaxDateOutOfRange) {
		t.Errorf("pre-history date err = %v, want ErrTaxDateOutOfRange", err)
	}
}

func TestFamilyForBPByTaxDate(t *testing.T) {
	ok := []struct {
		bp   int
		date string
		want RateFamily
	}{
		{2400, "2024-08-31", RateStandard},
		{2550, "2024-09-01", RateStandard},
		{1400, "2025-12-31", RateMiddle},
		{1350, "2026-01-01", RateMiddle},
		{1000, "2025-06-01", RateReduced},
		{0, "2025-06-01", RateZero},
	}
	for _, c := range ok {
		got, err := FamilyForBP(c.bp, day(c.date))
		if err != nil || got != c.want {
			t.Errorf("FamilyForBP(%d, %s) = %q, %v; want %q", c.bp, c.date, got, err, c.want)
		}
	}
	bad := []struct {
		bp   int
		date string
	}{
		{2550, "2024-08-31"},
		{2400, "2024-09-01"},
		{1350, "2025-12-31"},
		{1400, "2026-01-01"},
		{2200, "2025-06-01"},
		{-1, "2025-06-01"},
	}
	for _, c := range bad {
		if _, err := FamilyForBP(c.bp, day(c.date)); !errors.Is(err, ErrUnsupportedVATRate) {
			t.Errorf("FamilyForBP(%d, %s) err = %v, want ErrUnsupportedVATRate", c.bp, c.date, err)
		}
	}
}
