package tax

import (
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
