package reports

import "testing"

func TestComputeRetentionDates(t *testing.T) {
	// Calendar FY 2026: ends 2026-12-31 -> vouchers 2032-12-31, statements 2036-12-31.
	cal := ComputeRetentionDates(2026, 1)
	if cal.FYStartDate != "2026-01-01" || cal.FYEndDate != "2026-12-31" {
		t.Fatalf("unexpected calendar FY bounds: %+v", cal)
	}
	if cal.VouchersDeletableAfter != "2032-12-31" || cal.VouchersDeletableYear != 2032 {
		t.Fatalf("unexpected voucher retention: %+v", cal)
	}
	if cal.StatementsDeletableDate != "2036-12-31" || cal.StatementsDeletableYear != 2036 {
		t.Fatalf("unexpected statement retention: %+v", cal)
	}

	// Non-calendar FY 2025 starting Apr 2025 -> ends 2026-03-31 -> vouchers 2032-12-31, statements 2036-03-31.
	nonCal := ComputeRetentionDates(2025, 4)
	if nonCal.FYEndDate != "2026-03-31" {
		t.Fatalf("nonCal FYEndDate = %s, want 2026-03-31", nonCal.FYEndDate)
	}
	if nonCal.VouchersDeletableAfter != "2032-12-31" {
		t.Fatalf("nonCal VouchersDeletableAfter = %s, want 2032-12-31", nonCal.VouchersDeletableAfter)
	}
	if nonCal.StatementsDeletableDate != "2036-03-31" {
		t.Fatalf("nonCal StatementsDeletableDate = %s, want 2036-03-31", nonCal.StatementsDeletableDate)
	}
}
