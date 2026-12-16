package vat

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func setupVATDB(t *testing.T, periodKind string) *sql.DB {
	t.Helper()
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	_, err = sqlDB.Exec(
		`INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, created_at, onboarded_at)
		 VALUES (1, 'Test Oy', '1234567-8', 'FI12345678', 1, ?, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		periodKind,
	)
	if err != nil {
		t.Fatalf("insert company: %v", err)
	}
	return sqlDB
}

func TestVATComputeReverseChargeNilAndLocking(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	ctx := context.Background()

	// Q1 2026: nil period initially.
	q1, err := ParsePeriod("2026-Q1")
	if err != nil {
		t.Fatalf("ParsePeriod 2026-Q1: %v", err)
	}
	if q1.StartDate != "2026-01-01" || q1.EndDate != "2026-03-31" || q1.DueDate != "2026-05-12" {
		t.Fatalf("unexpected Q1 bounds: %+v", q1)
	}
	nilSum, err := ComputeReturn(ctx, sqlDB, q1, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ComputeReturn nil: %v", err)
	}
	if !nilSum.IsNil || nilSum.NetPayableCents != 0 {
		t.Fatalf("expected nil Q1 return, got %+v", nilSum)
	}

	// Q2 2026: domestic sales 1000 € (25.5%), domestic sales 100 € (13.5%), EU B2B 500 € (0%),
	// domestic purchase 200 € (25.5%), reverse charge SaaS 100 € (25.5% self-assessed).
	s1, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{
		CustomerName: "Kotimainen Oy",
		Date:         "2026-04-10",
		DueDate:      "2026-04-24",
		VATTreatment: "domestic",
		Lines: []invoicing.SalesLineInput{
			{Description: "Dev", QtyMilli: 1000, UnitPriceCents: 1000_00, VATRateBP: 2550},
			{Description: "Book", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 1350},
		},
	}, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft domestic: %v", err)
	}
	if _, finErr := invoicing.FinaliseSalesInvoice(ctx, sqlDB, s1, nil); finErr != nil {
		t.Fatalf("FinaliseSalesInvoice s1: %v", finErr)
	}

	euCustomerID, err := invoicing.CreateContact(ctx, sqlDB, invoicing.ContactInput{
		Type:      "customer",
		Name:      "Berlin GmbH",
		VATNumber: "DE123456789",
	}, nil)
	if err != nil {
		t.Fatalf("CreateContact EU: %v", err)
	}
	s2, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{
		ContactID:    &euCustomerID,
		CustomerName: "Berlin GmbH",
		Date:         "2026-05-05",
		DueDate:      "2026-05-19",
		VATTreatment: "eu_b2b",
		Lines: []invoicing.SalesLineInput{
			{Description: "EU Service", QtyMilli: 1000, UnitPriceCents: 500_00, VATRateBP: 0},
		},
	}, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft EU: %v", err)
	}
	if _, finErr := invoicing.FinaliseSalesInvoice(ctx, sqlDB, s2, nil); finErr != nil {
		t.Fatalf("FinaliseSalesInvoice s2: %v", finErr)
	}

	acc6100, _ := ledger.GetAccountByCode(ctx, sqlDB, "6100")
	if _, pErr := invoicing.CreatePurchaseInvoice(ctx, sqlDB, invoicing.PurchaseInvoiceInput{
		SupplierName: "Suomi Kauppa",
		Date:         "2026-04-15",
		DueDate:      "2026-04-29",
		VATTreatment: "domestic",
		Lines: []invoicing.PurchaseLineInput{
			{Description: "Desk", AccountID: acc6100.ID, QtyMilli: 1000, UnitPriceCents: 200_00, VATRateBP: 2550},
		},
	}, nil); pErr != nil {
		t.Fatalf("CreatePurchaseInvoice domestic: %v", pErr)
	}

	rcID, rcErr := invoicing.CreatePurchaseInvoice(ctx, sqlDB, invoicing.PurchaseInvoiceInput{
		SupplierName: "AWS",
		Date:         "2026-06-01",
		DueDate:      "2026-06-15",
		VATTreatment: "reverse_charge",
		Lines: []invoicing.PurchaseLineInput{
			{Description: "Hosting", AccountID: acc6100.ID, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550},
		},
	}, nil)
	if rcErr != nil {
		t.Fatalf("CreatePurchaseInvoice reverse_charge: %v", rcErr)
	}
	rcInvoice, err := invoicing.GetPurchaseInvoice(ctx, sqlDB, rcID)
	if err != nil {
		t.Fatalf("GetPurchaseInvoice reverse charge: %v", err)
	}
	rcEntry, err := ledger.GetEntry(ctx, sqlDB, *rcInvoice.JournalEntryID)
	if err != nil {
		t.Fatalf("GetEntry reverse charge: %v", err)
	}
	gotLegs := map[string][2]int64{}
	for _, p := range rcEntry.Postings {
		gotLegs[p.AccountCode] = [2]int64{p.DebitCents, p.CreditCents}
	}
	if gotLegs["1918"] != [2]int64{2550, 0} || gotLegs["2960"] != [2]int64{0, 2550} ||
		gotLegs["2800"] != [2]int64{0, 10000} || gotLegs["6100"] != [2]int64{10000, 0} {
		t.Fatalf("unexpected reverse-charge posting legs: %+v", gotLegs)
	}

	q2, _ := ParsePeriod("2026-Q2")
	sum, err := ComputeReturn(ctx, sqlDB, q2, time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ComputeReturn Q2: %v", err)
	}

	// Sales VAT = 255.00 + 13.50 = 268.50 (26850)
	// Reverse charge output & input = 25.50 (2550)
	// Total output = 26850 + 2550 = 29400
	// Domestic input = 51.00 (5100), total input = 5100 + 2550 = 7650
	// Net payable = 29400 - 7650 = 21750 (217.50 €)
	if sum.SalesVAT2550Cents != 255_00 || sum.SalesVAT1350Cents != 13_50 || sum.SalesNetEUB2BCents != 500_00 {
		t.Fatalf("unexpected sales breakdown: %+v", sum)
	}
	if sum.PurchasesReverseChargeNetCents != 100_00 || sum.PurchasesReverseChargeVATCents != 25_50 {
		t.Fatalf("unexpected reverse charge breakdown: %+v", sum)
	}
	if sum.TotalOutputVATCents != 294_00 || sum.TotalInputVATCents != 76_50 || sum.NetPayableCents != 217_50 {
		t.Fatalf("unexpected VAT totals: %+v", sum)
	}
	if sum.HasLedgerVariance || sum.IsNil {
		t.Fatalf("expected zero ledger variance and non-nil, got variance=%d isNil=%v", sum.LedgerVarianceCents, sum.IsNil)
	}

	// CSV export contains period and totals.
	csvBytes, err := ExportCSV(sum, "en")
	if err != nil {
		t.Fatalf("ExportCSV: %v", err)
	}
	if !strings.Contains(string(csvBytes), "2026-Q2") || !strings.Contains(string(csvBytes), "217.50") {
		t.Fatalf("unexpected CSV output: %s", string(csvBytes))
	}

	// Mark Q2 filed -> locks 2026-04, 2026-05, 2026-06.
	if err := MarkPeriodFiled(ctx, sqlDB, q2, nil); err != nil {
		t.Fatalf("MarkPeriodFiled: %v", err)
	}
	sumAfter, _ := ComputeReturn(ctx, sqlDB, q2, time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	if !sumAfter.IsFiled {
		t.Fatalf("expected Q2 to be marked filed")
	}

	// Posting into 2026-05 must now fail with ErrPeriodLocked.
	acc1910, _ := ledger.GetAccountByCode(ctx, sqlDB, "1910")
	_, postErr := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		Date:        "2026-05-20",
		Description: "Late post",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910.ID, DebitCents: 1000},
			{AccountID: acc6100.ID, CreditCents: 1000},
		},
	})
	if !errors.Is(postErr, ledger.ErrPeriodLocked) {
		t.Fatalf("post into filed VAT period err = %v, want ErrPeriodLocked", postErr)
	}
}

func TestYearEndMonthLockDoesNotMarkVATFiledAndToggleIsRejected(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	ctx := context.Background()
	period, err := ParsePeriod("2026-Q1")
	if err != nil {
		t.Fatal(err)
	}
	if err = ledger.LockPeriod(ctx, sqlDB, "2026-01", "yearend", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = sqlDB.Exec(
		`INSERT INTO deadlines (kind, period, due_date, status) VALUES ('vat', ?, ?, 'open')`,
		period.Code, period.DueDate,
	); err != nil {
		t.Fatal(err)
	}
	summary, err := ComputeReturn(ctx, sqlDB, period, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if summary.IsFiled {
		t.Fatal("a year-end lock must not mark the VAT return as filed")
	}

	var deadlineID int64
	if err := sqlDB.QueryRow(`SELECT id FROM deadlines WHERE kind = 'vat' AND period = ?`, period.Code).Scan(&deadlineID); err != nil {
		t.Fatal(err)
	}
	if _, err := tax.ToggleDeadline(ctx, sqlDB, deadlineID, nil); !errors.Is(err, tax.ErrVATDeadlineMustBeFiledFromReturn) {
		t.Fatalf("VAT deadline toggle error = %v, want ErrVATDeadlineMustBeFiledFromReturn", err)
	}
	var status string
	if err := sqlDB.QueryRow(`SELECT status FROM deadlines WHERE id = ?`, deadlineID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("VAT deadline status = %q after rejected toggle, want open", status)
	}
}

func TestFilterPeriodsSince(t *testing.T) {
	periods, err := ListPeriodsForYears("monthly", []int{2026, 2025})
	if err != nil {
		t.Fatalf("ListPeriodsForYears: %v", err)
	}
	if got := FilterPeriodsSince(periods, ""); len(got) != len(periods) {
		t.Fatalf("empty start filtered %d of %d periods", len(periods)-len(got), len(periods))
	}
	got := FilterPeriodsSince(periods, "2026-08-15")
	if len(got) != 5 {
		t.Fatalf("FilterPeriodsSince = %d periods, want 5: %+v", len(got), got)
	}
	for _, p := range got {
		if p.EndDate < "2026-08-15" {
			t.Fatalf("period %s ends before the start date", p.Code)
		}
	}
}
