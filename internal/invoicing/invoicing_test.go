package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func setupCompanyDB(t *testing.T, vatRegistered bool) *sql.DB {
	t.Helper()
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	vr := 0
	if vatRegistered {
		vr = 1
	}
	_, err = sqlDB.Exec(
		`INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, address, created_at, onboarded_at)
		 VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', ?, 'quarterly', 1, 'Testikatu 1, 00100 Helsinki', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		vr,
	)
	if err != nil {
		t.Fatalf("insert company: %v", err)
	}
	return sqlDB
}

func TestCompanyProfileConditionalUpdate(t *testing.T) {
	database := setupCompanyDB(t, true)
	ctx := context.Background()
	original, err := LoadCompanyProfile(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	concurrent := original
	concurrent.VATPeriod = "annual"
	if updateErr := UpdateCompanyProfile(ctx, database, concurrent, nil); updateErr != nil {
		t.Fatal(updateErr)
	}
	stale := original
	stale.Name = "Stale edit"
	if updateErr := UpdateCompanyProfileIfUnchanged(ctx, database, stale, original, nil); !errors.Is(updateErr, ErrCompanyChanged) {
		t.Fatalf("stale update: %v", updateErr)
	}
	current, err := LoadCompanyProfile(ctx, database)
	if err != nil || current.VATPeriod != "annual" || current.Name != original.Name {
		t.Fatalf("company was overwritten: %+v %v", current, err)
	}
	stale.VATPeriod = current.VATPeriod
	if updateErr := UpdateCompanyProfileIfUnchanged(ctx, database, stale, current, nil); updateErr != nil {
		t.Fatalf("fresh update: %v", updateErr)
	}
}

func TestCalcLineRounding(t *testing.T) {
	// 1.000 * 100.00 € at 25.5% -> net 10000, vat 2550, gross 12550
	net, vat, gross, err := CalcLine(1000, 100_00, 2550)
	if err != nil {
		t.Fatal(err)
	}
	if net != 10000 || vat != 2550 || gross != 12550 {
		t.Fatalf("25.5%% got (%d, %d, %d)", net, vat, gross)
	}
	// 1.000 * 10.00 € at 25.5% -> 2.55 €
	// 1.000 * 1.00 € (100 cents) at 25.5% -> 25.5 cents -> rounds half-up to 26 cents!
	net, vat, gross, err = CalcLine(1000, 1_00, 2550)
	if err != nil {
		t.Fatal(err)
	}
	if net != 100 || vat != 26 || gross != 126 {
		t.Fatalf("25.5%% half-up got (%d, %d, %d), want (100, 26, 126)", net, vat, gross)
	}
	// 1.500 * 33.33 € at 13.5% -> net = round(1500*3333/1000)=round(4999.5)=5000; vat = round(5000*1350/10000)=675
	net, vat, gross, err = CalcLine(1500, 33_33, 1350)
	if err != nil {
		t.Fatal(err)
	}
	if net != 5000 || vat != 675 || gross != 5675 {
		t.Fatalf("13.5%% got (%d, %d, %d), want (5000, 675, 5675)", net, vat, gross)
	}
	// 10% and 0%
	net, vat, gross, err = CalcLine(2000, 15_00, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if net != 3000 || vat != 300 || gross != 3300 {
		t.Fatalf("10%% got (%d, %d, %d)", net, vat, gross)
	}
	net, vat, gross, err = CalcLine(2000, 15_00, 0)
	if err != nil {
		t.Fatal(err)
	}
	if net != 3000 || vat != 0 || gross != 3000 {
		t.Fatalf("0%% got (%d, %d, %d)", net, vat, gross)
	}

	if _, _, _, err := CalcLine(1<<63-1, 2000, 2550); !errors.Is(err, ErrAmountOverflow) {
		t.Fatalf("overflowing line error = %v, want ErrAmountOverflow", err)
	}
}

func TestSalesInvoiceLifecycleNumberingAndTreatments(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()

	custID, err := CreateContact(ctx, sqlDB, ContactInput{
		Type:       "customer",
		Name:       "Asiakas Oy",
		BusinessID: "2345678-0",
		VATNumber:  "FI23456780",
		Address:    "Asiakaskatu 2, 00200 Helsinki",
	}, nil)
	if err != nil {
		t.Fatalf("CreateContact: %v", err)
	}
	euCustID, err := CreateContact(ctx, sqlDB, ContactInput{
		Type:      "customer",
		Name:      "EU Client GmbH",
		VATNumber: "DE123456789",
		Address:   "Hauptstrasse 1, 10115 Berlin",
	}, nil)
	if err != nil {
		t.Fatalf("CreateContact EU: %v", err)
	}

	// Create draft and edit it.
	draftID, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
		ContactID:    &custID,
		Date:         "2026-03-15",
		DueDate:      "2026-03-29",
		VATTreatment: "domestic",
		Lines: []SalesLineInput{
			{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 1000_00, VATRateBP: 2550},
		},
	}, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft: %v", err)
	}
	if updErr := UpdateSalesDraft(ctx, sqlDB, draftID, SalesInvoiceInput{
		ContactID:    &custID,
		Date:         "2026-03-15",
		DueDate:      "2026-03-29",
		VATTreatment: "domestic",
		Lines: []SalesLineInput{
			{Description: "Consulting updated", QtyMilli: 2000, UnitPriceCents: 500_00, VATRateBP: 2550},
		},
	}, nil); updErr != nil {
		t.Fatalf("UpdateSalesDraft: %v", updErr)
	}

	num1, err := FinaliseSalesInvoice(ctx, sqlDB, draftID, nil)
	if err != nil {
		t.Fatalf("FinaliseSalesInvoice #1: %v", err)
	}
	if num1 != "2026-0001" {
		t.Fatalf("num1 = %q, want 2026-0001", num1)
	}

	// Cannot edit finalised invoice as draft.
	if updFinalErr := UpdateSalesDraft(ctx, sqlDB, draftID, SalesInvoiceInput{
		ContactID: &custID, Date: "2026-03-15", DueDate: "2026-03-29",
		Lines: []SalesLineInput{{Description: "Hack", QtyMilli: 1000, UnitPriceCents: 100, VATRateBP: 2550}},
	}, nil); !errors.Is(updFinalErr, ErrInvalidStatusTransition) {
		t.Fatalf("edit finalised err = %v, want ErrInvalidStatusTransition", updFinalErr)
	}

	inv, err := GetSalesInvoice(ctx, sqlDB, draftID)
	if err != nil {
		t.Fatalf("GetSalesInvoice: %v", err)
	}
	if inv.JournalEntryID == nil || inv.TotalNetCents != 1000_00 || inv.TotalVATCents != 255_00 || inv.TotalGrossCents != 1255_00 {
		t.Fatalf("unexpected finalised sales invoice: %+v", inv)
	}

	// Verify ledger postings: Dr 1700 1255.00, Cr 4000 1000.00, Cr 2960 255.00.
	je, err := ledger.GetEntry(ctx, sqlDB, *inv.JournalEntryID)
	if err != nil {
		t.Fatalf("GetEntry: %v", err)
	}
	if je.TotalCents != 1255_00 || len(je.Postings) != 3 {
		t.Fatalf("unexpected sales postings: %+v", je.Postings)
	}

	// Second 2026 invoice gets 2026-0002; 2027 invoice rolls over to 2027-0001.
	id2, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
		ContactID:    &euCustID,
		CustomerName: "EU Client GmbH",
		Date:         "2026-04-10",
		DueDate:      "2026-04-24",
		VATTreatment: "eu_services",
		Lines:        []SalesLineInput{{Description: "SaaS EU", QtyMilli: 1000, UnitPriceCents: 400_00, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft EU: %v", err)
	}
	num2, err := FinaliseSalesInvoice(ctx, sqlDB, id2, nil)
	if err != nil || num2 != "2026-0002" {
		t.Fatalf("Finalise EU got %q err=%v, want 2026-0002", num2, err)
	}
	invEU, _ := GetSalesInvoice(ctx, sqlDB, id2)
	if invEU.TotalVATCents != 0 {
		t.Fatalf("EU B2B should have 0 VAT, got %d", invEU.TotalVATCents)
	}
	jeEU, _ := ledger.GetEntry(ctx, sqlDB, *invEU.JournalEntryID)
	found4010 := false
	for _, p := range jeEU.Postings {
		if p.AccountCode == "4010" && p.CreditCents == 400_00 {
			found4010 = true
		}
	}
	if !found4010 {
		t.Fatalf("expected Cr 4010 on EU B2B invoice, got %+v", jeEU.Postings)
	}

	id2027, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
		CustomerName:  "Exempt Client",
		Date:          "2027-01-05",
		DueDate:       "2027-01-19",
		VATTreatment:  "exempt",
		ExemptGrounds: "health_care",
		Lines:         []SalesLineInput{{Description: "Exempt service", QtyMilli: 1000, UnitPriceCents: 200_00, VATRateBP: 0}},
	}, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft 2027: %v", err)
	}
	num2027, err := FinaliseSalesInvoice(ctx, sqlDB, id2027, nil)
	if err != nil || num2027 != "2027-0001" {
		t.Fatalf("2027 invoice number = %q err=%v, want 2027-0001", num2027, err)
	}

	// Mark #1 paid and credit #2.
	if _, err := MarkSalesInvoicePaid(ctx, sqlDB, draftID, "2026-03-20", nil); err != nil {
		t.Fatalf("MarkSalesInvoicePaid: %v", err)
	}
	if _, err := CreditSalesInvoice(ctx, sqlDB, id2, "2026-04-12", nil, "Cancelled"); err != nil {
		t.Fatalf("CreditSalesInvoice: %v", err)
	}
	inv1After, _ := GetSalesInvoice(ctx, sqlDB, draftID)
	inv2After, _ := GetSalesInvoice(ctx, sqlDB, id2)
	if inv1After.Status != "paid" || inv2After.Status != "credited" {
		t.Fatalf("unexpected statuses: inv1=%s inv2=%s", inv1After.Status, inv2After.Status)
	}
}

func TestSalesVATRoundsEachLineAndRequiresEUCustomerVATNumber(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupCompanyDB(t, true)

	_, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
		CustomerName: "Unverified EU customer",
		Date:         "2026-03-10",
		DueDate:      "2026-03-24",
		VATTreatment: "eu_services",
		Lines:        []SalesLineInput{{Description: "Service", QtyMilli: 1000, UnitPriceCents: 1000, VATRateBP: 0}},
	}, nil)
	if !errors.Is(err, ErrEUCustomerVATNumberRequired) {
		t.Fatalf("EU B2B without VAT number error = %v, want ErrEUCustomerVATNumberRequired", err)
	}

	customerID, err := CreateContact(ctx, sqlDB, ContactInput{
		Type:      "customer",
		Name:      "EU Customer",
		VATNumber: "DE123456789",
	}, nil)
	if err != nil {
		t.Fatalf("CreateContact: %v", err)
	}
	lines := []SalesLineInput{
		{Description: "Line 1", QtyMilli: 1000, UnitPriceCents: 33, VATRateBP: 2550},
		{Description: "Line 2", QtyMilli: 1000, UnitPriceCents: 33, VATRateBP: 2550},
		{Description: "Line 3", QtyMilli: 1000, UnitPriceCents: 33, VATRateBP: 2550},
	}
	id, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
		ContactID:    &customerID,
		Date:         "2026-03-10",
		DueDate:      "2026-03-24",
		VATTreatment: "domestic",
		Lines:        lines,
	}, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft: %v", err)
	}
	invoice, err := GetSalesInvoice(ctx, sqlDB, id)
	if err != nil {
		t.Fatalf("GetSalesInvoice: %v", err)
	}
	if invoice.TotalNetCents != 99 || invoice.TotalVATCents != 24 || invoice.TotalGrossCents != 123 {
		t.Fatalf("per-line rounded totals = net %d VAT %d gross %d, want 99/24/123",
			invoice.TotalNetCents, invoice.TotalVATCents, invoice.TotalGrossCents)
	}
}

func TestPurchaseInvoicesDomesticReverseChargeAndNonVAT(t *testing.T) {
	ctx := context.Background()

	t.Run("VAT-registered reverse charge posts 4 legs", func(t *testing.T) {
		sqlDB := setupCompanyDB(t, true)
		acc6100, err := ledger.GetAccountByCode(ctx, sqlDB, "6100")
		if err != nil {
			t.Fatalf("get 6100: %v", err)
		}

		pid, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
			SupplierName: "AWS EMEA SARL",
			InvoiceRef:   "AWS-2026-01",
			Date:         "2026-05-10",
			DueDate:      "2026-05-24",
			VATTreatment: "eu_services",
			Lines: []PurchaseLineInput{
				{Description: "Cloud hosting", AccountID: acc6100.ID, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550},
			},
		}, nil)
		if err != nil {
			t.Fatalf("CreatePurchaseInvoice reverse_charge: %v", err)
		}
		p, err := GetPurchaseInvoice(ctx, sqlDB, pid)
		if err != nil {
			t.Fatalf("GetPurchaseInvoice: %v", err)
		}
		if p.TotalNetCents != 100_00 || p.TotalVATCents != 25_50 || p.TotalGrossCents != 100_00 {
			t.Fatalf("unexpected reverse charge totals: %+v", p.PurchaseInvoice)
		}
		je, err := ledger.GetEntry(ctx, sqlDB, *p.JournalEntryID)
		if err != nil {
			t.Fatalf("GetEntry: %v", err)
		}
		if len(je.Postings) != 4 || je.TotalCents != 125_50 {
			t.Fatalf("expected 4 postings totaling 12550, got %+v", je.Postings)
		}

		// Mark paid posts Dr 2800 100_00 / Cr 1910 100_00.
		payJEID, err := MarkPurchasePaid(ctx, sqlDB, pid, "2026-05-15", nil)
		if err != nil {
			t.Fatalf("MarkPurchasePaid: %v", err)
		}
		payJE, _ := ledger.GetEntry(ctx, sqlDB, payJEID)
		if payJE.TotalCents != 100_00 {
			t.Fatalf("payment total = %d, want 10000", payJE.TotalCents)
		}
	})

	t.Run("non-VAT-registered company cannot silently omit reverse charge", func(t *testing.T) {
		sqlDB := setupCompanyDB(t, false)
		acc6100, _ := ledger.GetAccountByCode(ctx, sqlDB, "6100")

		_, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
			SupplierName: "GitHub",
			Date:         "2026-05-10",
			DueDate:      "2026-05-24",
			VATTreatment: "non_eu_services",
			Lines: []PurchaseLineInput{
				{Description: "Copilot", AccountID: acc6100.ID, QtyMilli: 1000, UnitPriceCents: 50_00, VATRateBP: 2550},
			},
		}, nil)
		if !errors.Is(err, ErrInvalidVATDate) {
			t.Fatalf("unregistered reverse charge: %v", err)
		}
	})
}

func TestCompanyCalendarOptimisticUpdate(t *testing.T) {
	ctx := t.Context()
	database := setupCompanyDB(t, true)
	for _, column := range []string{"book_start_date", "vat_start_date", "vat_end_date"} {
		before, err := LoadCompanyProfile(ctx, database)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(`UPDATE company SET ` + column + `='2025-08-15'`); err != nil {
			t.Fatal(err)
		}
		edit := before
		edit.Address = "New address"
		if err := UpdateCompanyProfileIfUnchanged(ctx, database, edit, before, nil); !errors.Is(err, ErrCompanyChanged) {
			t.Fatalf("stale %s: %v", column, err)
		}
	}
}

func TestInvoiceVATLiabilityAtTaxPoint(t *testing.T) {
	ctx := t.Context()
	database := setupCompanyDB(t, true)
	if _, err := database.Exec(`UPDATE company SET vat_start_date='2025-08-15', vat_end_date='2025-09-15'`); err != nil {
		t.Fatal(err)
	}
	expense, err := ledger.GetAccountByCode(ctx, database, "6100")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		date   string
		liable bool
	}{{"2025-08-14", false}, {"2025-08-15", true}, {"2025-09-15", true}, {"2025-09-16", false}} {
		id, err := CreateSalesDraft(ctx, database, SalesInvoiceInput{
			CustomerName: "Client", Date: tc.date, DueDate: "2025-10-01",
			Lines: []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, issueErr := FinaliseSalesInvoice(ctx, database, id, nil); issueErr != nil {
			t.Fatal(issueErr)
		}
		sale, err := GetSalesInvoice(ctx, database, id)
		if err != nil {
			t.Fatal(err)
		}
		var want int64
		if tc.liable {
			want = 2550
		}
		if sale.TotalVATCents != want || int64(sale.Lines[0].VATRateBP) != want || (sale.VATScopeReason == "") != tc.liable {
			t.Fatalf("sale on %s: %+v", tc.date, sale)
		}
		pid, err := CreatePurchaseInvoice(ctx, database, PurchaseInvoiceInput{
			SupplierName: "Supplier", Date: tc.date, DueDate: "2025-10-01", VATTreatment: "non_eu_services",
			Lines: []PurchaseLineInput{{Description: "SaaS", AccountID: expense.ID, QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}},
		}, nil)
		if !tc.liable {
			if !errors.Is(err, ErrInvalidVATDate) {
				t.Fatalf("reverse charge outside liability on %s: %v", tc.date, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		purchase, err := GetPurchaseInvoice(ctx, database, pid)
		if err != nil || purchase.TotalVATCents != want {
			t.Fatalf("purchase on %s: %+v %v", tc.date, purchase, err)
		}
	}
}

func TestSalesDraftRequiresReviewWhenLiabilityChanges(t *testing.T) {
	ctx := t.Context()
	database := setupCompanyDB(t, true)
	id, err := CreateSalesDraft(ctx, database, SalesInvoiceInput{
		CustomerName: "Client", Date: "2025-08-14", DueDate: "2025-09-01",
		Lines: []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE company SET vat_start_date='2025-08-15'`); err != nil {
		t.Fatal(err)
	}
	if _, err := FinaliseSalesInvoice(ctx, database, id, nil); !errors.Is(err, ErrCompanyChanged) {
		t.Fatalf("stale draft issued: %v", err)
	}
}

func TestCompanyProfileVATStartDateRoundTrip(t *testing.T) {
	database := setupCompanyDB(t, true)
	ctx := context.Background()
	profile, err := LoadCompanyProfile(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if profile.VATStartDate != "" {
		t.Fatalf("default VAT start date = %q, want empty", profile.VATStartDate)
	}
	profile.VATStartDate = "2026-08-15"
	profile.VATPeriod = "monthly"
	if updateErr := UpdateCompanyProfile(ctx, database, profile, nil); updateErr != nil {
		t.Fatal(updateErr)
	}
	reloaded, err := LoadCompanyProfile(ctx, database)
	if err != nil || reloaded.VATStartDate != "2026-08-15" {
		t.Fatalf("VAT start date not persisted: %+v %v", reloaded, err)
	}
	profile.VATStartDate = "not-a-date"
	if updateErr := UpdateCompanyProfile(ctx, database, profile, nil); updateErr == nil {
		t.Fatal("invalid VAT start date accepted")
	}
}
