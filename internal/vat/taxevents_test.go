package vat

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var afterQ2 = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

func mustAccount(t *testing.T, q ledger.Querier, code string) int64 {
	t.Helper()
	a, err := ledger.GetAccountByCode(context.Background(), q, code)
	if err != nil {
		t.Fatalf("account %s: %v", code, err)
	}
	return a.ID
}

func mustReturn(t *testing.T, q ledger.Querier, code string) ReturnSummary {
	t.Helper()
	ctx := context.Background()
	p, err := ParsePeriod(ctx, q, code)
	if err != nil {
		t.Fatalf("ParsePeriod %s: %v", code, err)
	}
	s, err := ComputeReturn(ctx, q, p, afterQ2)
	if err != nil {
		t.Fatalf("ComputeReturn %s: %v", code, err)
	}
	return s
}

// seedQ2 books the same documents as the pre-P0.3 Q2 scenario plus one credited invoice.
func seedQ2(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	ctx := context.Background()
	issue := func(date string, lines ...invoicing.SalesLineInput) int64 {
		id, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{ContactID: &testCustomerID, CustomerName: "Asiakas Oy", Date: date, DueDate: "2026-06-30", Lines: lines}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := invoicing.FinaliseSalesInvoice(ctx, sqlDB, id, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	issue("2026-04-10",
		invoicing.SalesLineInput{Description: "Dev", QtyMilli: 1000, UnitPriceCents: 1000_00, VATRateBP: 2550},
		invoicing.SalesLineInput{Description: "Book", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 1350})
	credited := issue("2026-04-20", invoicing.SalesLineInput{Description: "Magazine", QtyMilli: 1000, UnitPriceCents: 50_00, VATRateBP: 1000})
	if _, err := invoicing.CreditSalesInvoice(ctx, sqlDB, credited, "2026-05-05", nil, "Cancelled"); err != nil {
		t.Fatal(err)
	}
	exp := mustAccount(t, sqlDB, "6100")
	for _, in := range []invoicing.PurchaseInvoiceInput{
		{SupplierName: "Suomi Kauppa", Date: "2026-04-15", DueDate: "2026-04-29",
			Lines: []invoicing.PurchaseLineInput{{Description: "Desk", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 200_00, VATRateBP: 2550}}},
		{SupplierName: "AWS", Date: "2026-06-01", DueDate: "2026-06-15", VATTreatment: "non_eu_services",
			Lines: []invoicing.PurchaseLineInput{{Description: "Hosting", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}}},
	} {
		if _, err := invoicingtest.PostPurchase(t, sqlDB, in); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReturnReadsSignedTaxEvents(t *testing.T) {
	sqlDB := setupVATDB(t, "monthly")
	seedQ2(t, sqlDB)

	// The credited April invoice stays in April; its credit is a negative event in May.
	apr := mustReturn(t, sqlDB, "2026-04")
	if apr.SalesNet1000Cents != 50_00 || apr.SalesVAT1000Cents != 5_00 || apr.SalesVAT2550Cents != 255_00 ||
		apr.SalesVAT1350Cents != 13_50 || apr.PurchasesDomesticVATCents != 51_00 || apr.LegacyDocuments != 0 || apr.EventDocuments != 3 {
		t.Fatalf("April = %+v", apr)
	}
	if apr.HasLedgerVariance {
		t.Fatalf("April ledger variance %d", apr.LedgerVarianceCents)
	}
	may := mustReturn(t, sqlDB, "2026-05")
	if may.SalesNet1000Cents != -50_00 || may.SalesVAT1000Cents != -5_00 || may.NetPayableCents != -5_00 || may.IsNil || may.HasLedgerVariance {
		t.Fatalf("May = %+v", may)
	}
	jun := mustReturn(t, sqlDB, "2026-06")
	if jun.PurchasesNonEUServicesNetCents != 100_00 || jun.PurchasesNonEUServicesVATCents != 25_50 ||
		jun.PurchasesReverseChargeDeductibleCents != 25_50 || jun.NetPayableCents != 0 || jun.HasLedgerVariance {
		t.Fatalf("June = %+v", jun)
	}
}

func TestPurchaseTaxPointAndRecoveryOnReturn(t *testing.T) {
	db := setupVATDB(t, "monthly")
	exp := mustAccount(t, db, "6100")
	half := 5000
	id, err := invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Supplier", Date: "2026-01-02", VATDate: "2025-12-31", DueDate: "2026-01-16",
		VATTreatment: "out_of_scope", DeductiblePctBP: &half,
		Lines: []invoicing.PurchaseLineInput{
			{Description: "Outside VAT", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 30_00},
			{Description: "Insurance", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 20_00, VATCode: "exempt", ExemptGrounds: "insurance"},
			{Description: "EU goods", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 100_00, VATCode: "eu_goods", VATRateBP: 1400},
			{Description: "EU services", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 200_00, VATCode: "eu_services", VATRateBP: 2550},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if jan := mustReturn(t, db, "2026-01"); !jan.IsNil {
		t.Fatalf("counted purchase by book date: %+v", jan)
	}
	if _, err = invoicing.ReversePurchaseInvoice(t.Context(), db, id, "2026-01-15", nil, "Correction"); err != nil {
		t.Fatal(err)
	}
	for period, sign := range map[string]int64{"2025-12": 1, "2026-01": -1} {
		s := mustReturn(t, db, period)
		if s.PurchasesOutOfScopeNetCents != sign*30_00 || s.PurchasesExemptNetCents != sign*20_00 ||
			s.PurchasesEUGoodsVATCents != sign*14_00 || s.PurchasesEUServicesVATCents != sign*51_00 ||
			s.TotalOutputVATCents != sign*65_00 || s.TotalInputVATCents != sign*32_50 ||
			s.PurchasesNonDeductibleVATCents != sign*32_50 || s.NetPayableCents != sign*32_50 || s.HasLedgerVariance {
			t.Fatalf("%s: %+v", period, s)
		}
	}
}

func TestLegacyDocumentsWithoutEventsKeepTotals(t *testing.T) {
	events := setupVATDB(t, "quarterly")
	seedQ2(t, events)
	legacy := setupVATDB(t, "quarterly")
	seedQ2(t, legacy)
	// Strip the P0.3 facts so the rows look like documents booked before migration 0013.
	for _, stmt := range []string{
		`DROP TRIGGER tax_events_no_delete`,
		`DROP TRIGGER sales_invoices_issued_immutable`,
		`DROP TRIGGER sales_invoice_lines_issued_no_update`,
		`DELETE FROM tax_events`,
		`UPDATE sales_invoices SET vat_scenario = '', vat_date = ''`,
		`UPDATE sales_invoice_lines SET vat_code = ''`,
		`UPDATE purchase_invoices SET vat_scenario = '', vat_date = ''`,
		`UPDATE purchase_invoice_lines SET vat_code = '', deductible_vat_cents = 0, nonrecoverable_vat_cents = 0`,
	} {
		if _, err := legacy.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	ev, old := mustReturn(t, events, "2026-Q2"), mustReturn(t, legacy, "2026-Q2")
	if old.EventDocuments != 0 || old.LegacyDocuments != 3 || ev.LegacyDocuments != 0 {
		t.Fatalf("paths not exercised: events=%d/%d legacy=%d/%d", ev.EventDocuments, ev.LegacyDocuments, old.EventDocuments, old.LegacyDocuments)
	}
	// Pre-P0.3 figures for this data: output 268.50 + 25.50, input 51.00 + 25.50, payable 217.50.
	for name, s := range map[string]ReturnSummary{"events": ev, "legacy": old} {
		if s.SalesVAT2550Cents != 255_00 || s.SalesVAT1350Cents != 13_50 || s.SalesVAT1000Cents != 0 ||
			s.TotalOutputVATCents != 294_00 || s.TotalInputVATCents != 76_50 || s.NetPayableCents != 217_50 ||
			s.PurchasesReverseChargeNetCents != 100_00 || s.TotalSalesNetCents != 1100_00 || s.HasLedgerVariance {
			t.Errorf("%s Q2 = %+v", name, s)
		}
	}
}

func TestManualVATPostingsMustBeClassified(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	ctx := context.Background()
	in := ledger.EntryInput{SupportReference: "Taxi receipt #1", Date: "2025-05-10", Description: "Taxi receipt", SourceType: "manual", Lines: []ledger.PostingInput{
		{AccountID: mustAccount(t, sqlDB, "6100"), DebitCents: 100_00},
		{AccountID: mustAccount(t, sqlDB, "1918"), DebitCents: 25_50},
		{AccountID: mustAccount(t, sqlDB, "1910"), CreditCents: 125_50},
	}}
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	entryID, err := tax.PostManualEntry(ctx, tx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	q2 := mustReturn(t, sqlDB, "2025-Q2")
	if !q2.HasUnclassifiedVAT || len(q2.UnclassifiedVATPostings) != 1 || q2.CanMarkFiled || q2.TotalInputVATCents != 0 || q2.IsNil {
		t.Fatalf("unclassified Q2 = %+v", q2)
	}
	if err = MarkPeriodFiled(ctx, sqlDB, q2.Period, nil); !errors.Is(err, ErrUnclassifiedVAT) {
		t.Fatalf("filing with unclassified VAT: %v", err)
	}

	postingID := q2.UnclassifiedVATPostings[0].PostingID
	classify := func(v ledger.PostingVAT) error {
		classifyTx, beginErr := sqlDB.BeginTx(ctx, nil)
		if beginErr != nil {
			t.Fatal(beginErr)
		}
		defer func() { _ = classifyTx.Rollback() }()
		if classifyErr := tax.ClassifyVATPosting(ctx, classifyTx, postingID, v, nil); classifyErr != nil {
			return classifyErr
		}
		return classifyTx.Commit()
	}
	if err = classify(ledger.PostingVAT{Class: ledger.VATClassInputDeductible, RateBP: 2400, BaseCents: 100_00}); !errors.Is(err, tax.ErrUnsupportedVATRate) {
		t.Fatalf("24 %% in 2025 accepted: %v", err)
	}
	if err = classify(ledger.PostingVAT{Class: "generic_input"}); !errors.Is(err, ledger.ErrVATClassification) {
		t.Fatalf("unknown class accepted: %v", err)
	}
	if err = classify(ledger.PostingVAT{Class: ledger.VATClassInputDeductible, RateBP: 2550, BaseCents: 100_00}); err != nil {
		t.Fatalf("classify: %v", err)
	}
	q2 = mustReturn(t, sqlDB, "2025-Q2")
	if q2.HasUnclassifiedVAT || !q2.CanMarkFiled || q2.ManualInputVATCents != 25_50 || q2.TotalInputVATCents != 25_50 || q2.HasLedgerVariance {
		t.Fatalf("classified Q2 = %+v", q2)
	}
	events, err := ledger.ListTaxEventsByEntry(ctx, sqlDB, entryID)
	if err != nil || len(events) != 1 || events[0].DeductibleCents != 25_50 || events[0].TaxDate != "2025-05-10" {
		t.Fatalf("manual events = %+v, %v", events, err)
	}
	if err = classify(ledger.PostingVAT{Class: ledger.VATClassNonDeductible}); err == nil {
		t.Fatal("posting classified twice")
	}
	if err = MarkPeriodFiled(ctx, sqlDB, q2.Period, nil); err != nil {
		t.Fatalf("filing after classification: %v", err)
	}
}
