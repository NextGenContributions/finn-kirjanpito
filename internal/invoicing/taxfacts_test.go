package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func accountID(t *testing.T, q ledger.Querier, code string) int64 {
	t.Helper()
	a, err := ledger.GetAccountByCode(context.Background(), q, code)
	if err != nil {
		t.Fatalf("account %s: %v", code, err)
	}
	return a.ID
}

func issueSale(t *testing.T, sqlDB *sql.DB, in SalesInvoiceInput) SalesInvoiceDetail {
	t.Helper()
	ctx := context.Background()
	if in.CustomerName == "" {
		in.CustomerName = "Asiakas Oy"
	}
	if in.DueDate == "" {
		in.DueDate = "2026-12-31"
	}
	if in.ContactID == nil {
		cid, cErr := CreateContact(ctx, sqlDB, ContactInput{Type: "customer", Name: in.CustomerName, Address: "Asiakaskatu 2, 00200 Helsinki"}, nil)
		if cErr != nil {
			t.Fatalf("CreateContact: %v", cErr)
		}
		in.ContactID = &cid
	}
	id, err := CreateSalesDraft(ctx, sqlDB, in, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft: %v", err)
	}
	if _, finErr := FinaliseSalesInvoice(ctx, sqlDB, id, nil); finErr != nil {
		t.Fatalf("FinaliseSalesInvoice: %v", finErr)
	}
	d, err := GetSalesInvoice(ctx, sqlDB, id)
	if err != nil {
		t.Fatalf("GetSalesInvoice: %v", err)
	}
	return d
}

func postingSums(t *testing.T, q ledger.Querier, entryID int64) map[string][2]int64 {
	t.Helper()
	je, err := ledger.GetEntry(context.Background(), q, entryID)
	if err != nil {
		t.Fatalf("GetEntry: %v", err)
	}
	out := map[string][2]int64{}
	for _, p := range je.Postings {
		s := out[p.AccountCode]
		s[0] += p.DebitCents
		s[1] += p.CreditCents
		out[p.AccountCode] = s
	}
	return out
}

func TestSalesRateBoundariesUseTaxDate(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	line := func(bp int) []SalesLineInput {
		return []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: bp}}
	}
	cases := []struct {
		date, vatDate string
		bp            int
		ok            bool
	}{
		{"2024-08-31", "", 2400, true},
		{"2024-08-31", "", 2550, false},
		{"2024-09-01", "", 2550, true},
		{"2024-09-01", "", 2400, false},
		{"2025-12-31", "", 1400, true},
		{"2025-12-31", "", 1350, false},
		{"2026-01-01", "", 1350, true},
		{"2026-01-01", "", 1400, false},
		// The tax point, not the issue date, selects the rate.
		{"2024-09-02", "2024-08-31", 2400, true},
		{"2024-09-02", "2024-08-31", 2550, false},
		{"2025-12-31", "2026-01-01", 1350, true},
	}
	for _, c := range cases {
		_, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
			CustomerName: "Client", Date: c.date, VATDate: c.vatDate, DueDate: "2026-12-31", Lines: line(c.bp),
		}, nil)
		if c.ok && err != nil {
			t.Errorf("%s/%s at %d bp refused: %v", c.date, c.vatDate, c.bp, err)
		}
		if !c.ok && !errors.Is(err, tax.ErrUnsupportedVATRate) {
			t.Errorf("%s/%s at %d bp err = %v, want ErrUnsupportedVATRate", c.date, c.vatDate, c.bp, err)
		}
	}
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2024-08-31", Lines: line(2400)})
	if d.TotalVATCents != 24_00 || d.Lines[0].VATCode != tax.CodeDomesticStandard {
		t.Fatalf("24 %% sale = %+v", d.SalesInvoice)
	}
}

func TestMixedRateInvoiceWritesSignedEventsPerLine(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	d := issueSale(t, sqlDB, SalesInvoiceInput{
		Date: "2026-02-10",
		Lines: []SalesLineInput{
			{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 1000_00, VATRateBP: 2550},
			{Description: "Food", QtyMilli: 2000, UnitPriceCents: 10_00, VATRateBP: 1350},
			{Description: "Book", QtyMilli: 1000, UnitPriceCents: 30_00, VATRateBP: 1000},
		},
	})
	wantCodes := []tax.VATCode{tax.CodeDomesticStandard, tax.CodeDomesticMiddle, tax.CodeDomesticReduced}
	for i, l := range d.Lines {
		if l.VATCode != wantCodes[i] {
			t.Errorf("line %d code = %s, want %s", i, l.VATCode, wantCodes[i])
		}
	}
	if d.TotalNetCents != 1050_00 || d.TotalVATCents != 255_00+2_70+3_00 || d.VATDate != "2026-02-10" {
		t.Fatalf("totals = %+v", d.SalesInvoice)
	}
	events, err := ledger.ListTaxEvents(ctx, sqlDB, ledger.TaxSourceSalesInvoice, d.ID)
	if err != nil || len(events) != 3 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	var vatSum int64
	for i, ev := range events {
		l := d.Lines[i]
		if ev.Role != ledger.TaxRoleOutput || ev.LineID != l.ID || ev.RateBP != l.VATRateBP || ev.BaseCents != l.NetCents ||
			ev.VATCents != l.VATCents || ev.TaxDate != "2026-02-10" || ev.Treatment != string(l.VATCode) || ev.Jurisdiction != "FI" {
			t.Errorf("event %d = %+v for line %+v", i, ev, l)
		}
		vatSum += ev.VATCents
	}
	if sums := postingSums(t, sqlDB, *d.JournalEntryID); sums["2960"][1] != vatSum {
		t.Fatalf("2960 credit %d != event VAT %d", sums["2960"][1], vatSum)
	}
}

func TestTaxEventFailureRollsBackPosting(t *testing.T) {
	db := setupCompanyDB(t, true)
	ctx := t.Context()
	if _, err := db.Exec(`CREATE TRIGGER refuse_tax_event BEFORE INSERT ON tax_events
		BEGIN SELECT RAISE(ABORT, 'event unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	id, err := CreateSalesDraft(ctx, db, SalesInvoiceInput{
		CustomerName: "Client", Date: "2025-09-01", DueDate: "2025-09-30",
		Lines: []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = FinaliseSalesInvoice(ctx, db, id, nil); err == nil {
		t.Fatal("issued sale despite failed event insert")
	}
	d, err := GetSalesInvoice(ctx, db, id)
	if err != nil || d.Status != "draft" || d.Number != "" || d.JournalEntryID != nil {
		t.Fatalf("sale not rolled back: %+v, %v", d, err)
	}
	_, err = CreatePurchaseInvoice(ctx, db, PurchaseInvoiceInput{
		SupplierName: "Supplier", Date: "2025-09-01", DueDate: "2025-09-30",
		Lines: []PurchaseLineInput{{Description: "Work", AccountID: accountID(t, db, "6100"), QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
	}, nil)
	if err == nil {
		t.Fatal("posted purchase despite failed event insert")
	}
	var n int
	if err = db.QueryRow(`SELECT (SELECT COUNT(*) FROM journal_entries) + (SELECT COUNT(*) FROM postings)
		+ (SELECT COUNT(*) FROM purchase_invoices) + (SELECT COUNT(*) FROM purchase_invoice_lines)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed posting left %d rows: %v", n, err)
	}
}

func TestCreditKeepsOriginalRateAndSignsEvents(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	d := issueSale(t, sqlDB, SalesInvoiceInput{
		Date: "2025-12-20",
		Lines: []SalesLineInput{
			{Description: "Food", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 1400},
			{Description: "Work", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550},
		},
	})
	if _, err := CreditSalesInvoice(ctx, sqlDB, d.ID, "2026-01-15", nil, "Returned"); err != nil {
		t.Fatalf("credit: %v", err)
	}
	events, err := ledger.ListTaxEvents(ctx, sqlDB, ledger.TaxSourceSalesInvoice, d.ID)
	if err != nil || len(events) != 4 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	for i := range 2 {
		orig, credit := events[i], events[i+2]
		if credit.AdjustmentOf == nil || *credit.AdjustmentOf != orig.ID || credit.TaxDate != "2026-01-15" ||
			credit.RateBP != orig.RateBP || credit.BaseCents != -orig.BaseCents || credit.VATCents != -orig.VATCents {
			t.Errorf("credit event %+v does not mirror %+v", credit, orig)
		}
	}
	if events[2].RateBP != 1400 || events[2].VATCents != -14_00 {
		t.Fatalf("credit in 2026 re-priced the 14 %% line: %+v", events[2])
	}
}

func TestGrossInputSplitIsStored(t *testing.T) {
	for _, basis := range []string{PriceBasisNet, PriceBasisGross} {
		if _, _, _, err := calcLineBasis(basis, 1000, 10_00, 2200); !errors.Is(err, tax.ErrUnsupportedVATRate) {
			t.Errorf("%s price with unsupported rate: %v", basis, err)
		}
	}
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	exp := accountID(t, sqlDB, "6100")
	gross := int64(10_00)
	vat := int64(2_03)
	_, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
		SupplierName: "Kahvila", Date: "2026-03-05", DueDate: "2026-03-05", PriceBasis: PriceBasisGross,
		ExpectedGrossCents: &gross, ExpectedVATCents: &vat,
		Lines: []PurchaseLineInput{
			{Description: "Lunch receipt", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 10_00, VATRateBP: 2550},
			{Description: "Book", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 0_05, VATRateBP: 1000},
		},
	}, nil)
	if !errors.Is(err, ErrGrossNetMismatch) {
		t.Fatalf("receipt total mismatch accepted: %v", err)
	}
	pid, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
		SupplierName: "Kahvila", Date: "2026-03-05", DueDate: "2026-03-05", PriceBasis: PriceBasisGross,
		ExpectedGrossCents: &gross, ExpectedVATCents: &vat,
		Lines: []PurchaseLineInput{{Description: "Lunch receipt", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 10_00, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		t.Fatalf("gross purchase: %v", err)
	}
	p, err := GetPurchaseInvoice(ctx, sqlDB, pid)
	if err != nil {
		t.Fatal(err)
	}
	// 10.00 * 25.5 / 125.5 = 2.0318 -> 2.03 VAT; net is the remainder.
	l := p.Lines[0]
	if p.PriceBasis != PriceBasisGross || l.GrossCents != 10_00 || l.VATCents != 2_03 || l.NetCents != 7_97 || p.TotalGrossCents != 10_00 {
		t.Fatalf("gross split = %+v / %+v", p.PurchaseInvoice, l)
	}
	var storedNet, storedVAT, storedGross int64
	if err := sqlDB.QueryRow(`SELECT net_cents, vat_cents, gross_cents FROM purchase_invoice_lines WHERE id = ?`, l.ID).Scan(&storedNet, &storedVAT, &storedGross); err != nil {
		t.Fatal(err)
	}
	if storedNet != 7_97 || storedVAT != 2_03 || storedGross != 10_00 {
		t.Fatalf("stored split = %d/%d/%d", storedNet, storedVAT, storedGross)
	}

	// Sales: VAT-inclusive prices split half-up per line (2.00 at 13.5 %: 0.2378 -> 0.24).
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2026-03-05", PriceBasis: PriceBasisGross, Lines: []SalesLineInput{
		{Description: "Coffee", QtyMilli: 1000, UnitPriceCents: 2_00, VATRateBP: 1350},
		{Description: "Service", QtyMilli: 1000, UnitPriceCents: 125_50, VATRateBP: 2550},
	}})
	if d.Lines[0].GrossCents != 2_00 || d.Lines[0].VATCents != 24 || d.Lines[0].NetCents != 1_76 ||
		d.Lines[1].NetCents != 100_00 || d.Lines[1].VATCents != 25_50 || d.TotalGrossCents != 127_50 {
		t.Fatalf("sales gross split = %+v", d.Lines)
	}
}

func TestPurchasePartialAndNoRecovery(t *testing.T) {
	ctx := context.Background()
	half, none := 5000, 0
	cases := []struct {
		name       string
		registered bool
		pct        *int
		deductible int64
		cost       int64
		code       tax.VATCode
	}{
		{"full", true, nil, 25_50, 100_00, tax.CodeDomesticStandard},
		{"half", true, &half, 12_75, 112_75, tax.CodeDomesticStandard},
		{"none", true, &none, 0, 125_50, tax.CodeDomesticStandard},
		{"not VAT registered", false, nil, 0, 125_50, tax.CodeNotVATLiable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sqlDB := setupCompanyDB(t, c.registered)
			pid, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
				SupplierName: "Toimittaja Oy", Date: "2026-04-01", DueDate: "2026-04-15", DeductiblePctBP: c.pct,
				Lines: []PurchaseLineInput{{Description: "Car costs", AccountID: accountID(t, sqlDB, "6100"), QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
			}, nil)
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			p, err := GetPurchaseInvoice(ctx, sqlDB, pid)
			if err != nil {
				t.Fatal(err)
			}
			l := p.Lines[0]
			if l.VATCode != c.code || l.GrossCents != 125_50 || l.VATCents != 25_50 || l.DeductibleVATCents != c.deductible ||
				l.NonrecoverableVATCents != 25_50-c.deductible || l.CostCents() != c.cost || p.TotalGrossCents != 125_50 {
				t.Fatalf("line = %+v", l)
			}
			sums := postingSums(t, sqlDB, *p.JournalEntryID)
			if sums["6100"][0] != c.cost || sums["1918"][0] != c.deductible || sums["2800"][1] != 125_50 {
				t.Fatalf("postings = %+v", sums)
			}
			events, err := ledger.ListTaxEvents(ctx, sqlDB, ledger.TaxSourcePurchaseInvoice, pid)
			if err != nil || len(events) != 1 || events[0].Role != ledger.TaxRoleInput || events[0].VATCents != 25_50 || events[0].DeductibleCents != c.deductible {
				t.Fatalf("events = %+v, %v", events, err)
			}
		})
	}
}

func TestPurchaseExemptionGroundsAndScope(t *testing.T) {
	for _, registered := range []bool{true, false} {
		db := setupCompanyDB(t, registered)
		ctx := t.Context()
		line := PurchaseLineInput{Description: "Insurance", AccountID: accountID(t, db, "6100"), QtyMilli: 1000, UnitPriceCents: 10_00}
		in := PurchaseInvoiceInput{SupplierName: "Supplier", Date: "2026-04-01", DueDate: "2026-04-30", VATTreatment: "exempt", Lines: []PurchaseLineInput{line}}
		for _, grounds := range []string{"", "unknown"} {
			in.ExemptGrounds = grounds
			if _, err := CreatePurchaseInvoice(ctx, db, in, nil); !errors.Is(err, tax.ErrExemptGroundsRequired) {
				t.Fatalf("exempt purchase with grounds %q: %v", grounds, err)
			}
		}
		in.ExemptGrounds = "insurance"
		in.Lines[0].VATRateBP = 2550
		if _, err := CreatePurchaseInvoice(ctx, db, in, nil); !errors.Is(err, tax.ErrUnsupportedVATRate) {
			t.Fatalf("supplier VAT silently discarded: %v", err)
		}
		in.Lines = []PurchaseLineInput{line, line, line}
		in.Lines[1].ExemptGrounds = "financial"
		in.Lines[2].VATCode = "out_of_scope"
		id, err := CreatePurchaseInvoice(ctx, db, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		d, err := GetPurchaseInvoice(ctx, db, id)
		if err != nil || len(d.Lines) != 3 || d.Lines[0].ExemptGrounds != "insurance" || d.Lines[1].ExemptGrounds != "financial" ||
			d.Lines[2].VATCode != "out_of_scope" || d.Lines[2].ExemptGrounds != "" || d.TotalVATCents != 0 || d.TotalGrossCents != 30_00 {
			t.Fatalf("registered=%v, purchase %+v: %v", registered, d, err)
		}
		events, err := ledger.ListTaxEventsByEntry(ctx, db, *d.JournalEntryID)
		if err != nil || len(events) != 3 || events[0].Treatment != "exempt" || events[2].Treatment != "out_of_scope" ||
			events[2].Role != ledger.TaxRoleInput || events[2].DeductibleCents != 0 {
			t.Fatalf("events %+v: %v", events, err)
		}
		if sums := postingSums(t, db, *d.JournalEntryID); len(sums) != 2 || sums["6100"][0] != 30_00 || sums["2800"][1] != 30_00 {
			t.Fatalf("postings: %+v", sums)
		}
	}
}

func TestPurchaseReverseChargeLineRequiresLiability(t *testing.T) {
	db := setupCompanyDB(t, true)
	if _, err := db.Exec(`UPDATE company SET vat_start_date = '2025-01-01', vat_end_date = '2025-12-31'`); err != nil {
		t.Fatal(err)
	}
	line := PurchaseLineInput{Description: "Goods", AccountID: accountID(t, db, "6100"), QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}
	in := PurchaseInvoiceInput{SupplierName: "Supplier", Date: "2026-01-05", DueDate: "2026-02-01", Lines: []PurchaseLineInput{line, line}}
	for _, code := range []string{"eu_goods", "eu_services", "non_eu_services"} {
		in.Lines[1].VATCode = code
		if _, err := CreatePurchaseInvoice(t.Context(), db, in, nil); !errors.Is(err, ErrInvalidVATDate) {
			t.Errorf("reverse-charge override %s after VAT end: %v", code, err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM purchase_invoices) + (SELECT COUNT(*) FROM tax_events) + (SELECT COUNT(*) FROM journal_entries)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused purchases left %d rows: %v", n, err)
	}
	in.VATDate = "2025-12-31"
	in.Lines[1].VATRateBP = 1400
	id, err := CreatePurchaseInvoice(t.Context(), db, in, nil)
	if err != nil {
		t.Fatalf("valid tax point despite later issue date: %v", err)
	}
	if _, err = ReversePurchaseInvoice(t.Context(), db, id, "2026-01-06", nil, ""); !errors.Is(err, ErrInvalidVATDate) {
		t.Fatalf("reverse charge adjustment outside liability: %v", err)
	}
	if _, err = ReversePurchaseInvoice(t.Context(), db, id, "2025-12-31", nil, ""); err != nil {
		t.Fatalf("adjustment on last day of liability: %v", err)
	}
}

func TestFinaliseRevalidatesStoredTaxFacts(t *testing.T) {
	db := setupCompanyDB(t, true)
	ctx := t.Context()
	id, err := CreateSalesDraft(ctx, db, SalesInvoiceInput{
		CustomerName: "Buyer", Date: "2026-04-01", DueDate: "2026-04-30",
		Lines: []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		change string
		want   error
	}{
		{"vat_code = 'margin_scheme'", tax.ErrUnsupportedVATTreatment},
		{"vat_code = 'domestic_standard', vat_rate_bp = 2400", tax.ErrUnsupportedVATRate},
		{"vat_rate_bp = 2550, gross_cents = 10000", ErrGrossNetMismatch},
	} {
		if _, err := db.Exec("UPDATE sales_invoice_lines SET "+tc.change+" WHERE invoice_id = ?", id); err != nil {
			t.Fatal(err)
		}
		if _, err := FinaliseSalesInvoice(ctx, db, id, nil); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", tc.change, err)
		}
	}
}

func TestUnsupportedScenariosAndAccountMisuseRefused(t *testing.T) {
	ctx := context.Background()
	for _, registered := range []bool{true, false} {
		sqlDB := setupCompanyDB(t, registered)
		exp := accountID(t, sqlDB, "6100")
		for _, tr := range tax.UnsupportedTreatments() {
			_, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
				CustomerName: "Client", Date: "2026-02-01", DueDate: "2026-03-01", VATTreatment: tr,
				Lines: []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
			}, nil)
			if !errors.Is(err, tax.ErrUnsupportedVATTreatment) {
				t.Errorf("registered=%v sales %s: %v", registered, tr, err)
			}
			_, err = CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
				SupplierName: "Supplier", Date: "2026-02-01", DueDate: "2026-03-01",
				Lines: []PurchaseLineInput{{Description: "Scrap", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550, VATCode: tr}},
			}, nil)
			if !errors.Is(err, tax.ErrUnsupportedVATTreatment) {
				t.Errorf("registered=%v purchase line %s: %v", registered, tr, err)
			}
		}
		var n int
		if err := sqlDB.QueryRow(`SELECT (SELECT COUNT(*) FROM sales_invoices) + (SELECT COUNT(*) FROM purchase_invoices) + (SELECT COUNT(*) FROM tax_events)`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("refused documents left rows: %d %v", n, err)
		}
	}

	sqlDB := setupCompanyDB(t, true)
	for _, code := range []string{"1910", "1918", "2960", "2800", "1700", "4000"} {
		_, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
			SupplierName: "Supplier", Date: "2026-02-01", DueDate: "2026-03-01",
			Lines: []PurchaseLineInput{{Description: "Misuse", AccountID: accountID(t, sqlDB, code), QtyMilli: 1000, UnitPriceCents: 10_00, VATRateBP: 2550}},
		}, nil)
		if !errors.Is(err, ledger.ErrAccountRole) {
			t.Errorf("purchase line on %s: %v", code, err)
		}
	}
	archived := accountID(t, sqlDB, "7000")
	if err := ledger.ArchiveAccount(ctx, sqlDB, archived, true, nil); err != nil {
		t.Fatal(err)
	}
	_, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
		SupplierName: "Supplier", Date: "2026-02-01", DueDate: "2026-03-01",
		Lines: []PurchaseLineInput{{Description: "Fee", AccountID: archived, QtyMilli: 1000, UnitPriceCents: 10_00, VATRateBP: 2550}},
	}, nil)
	if !errors.Is(err, ledger.ErrArchivedAccount) {
		t.Errorf("archived purchase account: %v", err)
	}
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tax.PostManualEntry(ctx, tx, ledger.EntryInput{Date: "2026-02-01", Description: "Manual", SourceType: "manual", Lines: []ledger.PostingInput{
		{AccountID: archived, DebitCents: 10_00}, {AccountID: accountID(t, tx, "1910"), CreditCents: 10_00},
	}})
	if !errors.Is(err, ledger.ErrArchivedAccount) {
		t.Errorf("archived manual entry account: %v", err)
	}
}

func TestVATDateValidation(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	if _, err := sqlDB.Exec(`UPDATE company SET book_start_date = '2025-01-01', vat_start_date = '2025-03-01'`); err != nil {
		t.Fatal(err)
	}
	sale := func(date, vatDate string) error {
		_, err := CreateSalesDraft(ctx, sqlDB, SalesInvoiceInput{
			CustomerName: "Client", Date: date, VATDate: vatDate, DueDate: "2025-12-31",
			Lines: []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
		}, nil)
		return err
	}
	if err := sale("2025-03-10", "2024-12-31"); !errors.Is(err, ErrInvalidVATDate) {
		t.Errorf("vat date before book start: %v", err)
	}
	if err := sale("2025-03-10", "2025-02-28"); !errors.Is(err, ErrInvalidVATDate) {
		t.Errorf("vat date outside liability: %v", err)
	}
	if err := sale("2025-03-10", "not-a-date"); !errors.Is(err, ErrInvalidVATDate) {
		t.Errorf("malformed vat date: %v", err)
	}
	if err := sale("2025-03-10", "2025-03-05"); err != nil {
		t.Errorf("valid earlier tax point refused: %v", err)
	}
	_, err := CreatePurchaseInvoice(ctx, sqlDB, PurchaseInvoiceInput{
		SupplierName: "Supplier", Date: "2025-03-10", VATDate: "2025-02-15", DueDate: "2025-04-01",
		Lines: []PurchaseLineInput{{Description: "Fee", AccountID: accountID(t, sqlDB, "6100"), QtyMilli: 1000, UnitPriceCents: 10_00, VATRateBP: 2550}},
	}, nil)
	if !errors.Is(err, ErrInvalidVATDate) {
		t.Errorf("purchase vat date outside liability: %v", err)
	}
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2025-03-20", Lines: []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 10_00, VATRateBP: 2550}}})
	if d.VATDate != "2025-03-20" {
		t.Fatalf("vat date default = %q", d.VATDate)
	}
	if _, err = CreditSalesInvoice(ctx, sqlDB, d.ID, "2025-02-28", nil, "Returned"); !errors.Is(err, ErrInvalidCreditNote) {
		t.Errorf("credit before the invoice: %v", err)
	}
	if _, err = sqlDB.Exec(`UPDATE company SET vat_end_date = '2025-03-31'`); err != nil {
		t.Fatal(err)
	}
	if _, err = CreditSalesInvoice(ctx, sqlDB, d.ID, "2025-04-15", nil, "Returned"); !errors.Is(err, ErrInvalidVATDate) {
		t.Errorf("credit outside liability: %v", err)
	}
}

func TestSalesClassificationRules(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	base := SalesInvoiceInput{CustomerName: "Client", Date: "2026-02-01", DueDate: "2026-03-01"}
	exempt := base
	exempt.VATTreatment = "exempt"
	exempt.Lines = []SalesLineInput{{Description: "Care", QtyMilli: 1000, UnitPriceCents: 50_00, VATRateBP: 0}}
	if _, err := CreateSalesDraft(ctx, sqlDB, exempt, nil); !errors.Is(err, tax.ErrExemptGroundsRequired) {
		t.Errorf("exempt without grounds: %v", err)
	}
	unknown := base
	unknown.Lines = []SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 50_00, VATRateBP: 2200}}
	if _, err := CreateSalesDraft(ctx, sqlDB, unknown, nil); !errors.Is(err, tax.ErrUnsupportedVATRate) {
		t.Errorf("unknown rate: %v", err)
	}
	legacy := base
	legacy.VATTreatment = "eu_b2b"
	legacy.Lines = unknown.Lines
	if _, err := CreateSalesDraft(ctx, sqlDB, legacy, nil); !errors.Is(err, tax.ErrAmbiguousVATTreatment) {
		t.Errorf("legacy eu_b2b: %v", err)
	}
	mixed := base
	mixed.Lines = []SalesLineInput{
		{Description: "Work", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550},
		{Description: "Export", QtyMilli: 1000, UnitPriceCents: 40_00, VATRateBP: 0, VATCode: "zero_rated_export"},
		{Description: "Care", QtyMilli: 1000, UnitPriceCents: 10_00, VATCode: "exempt", ExemptGrounds: tax.ExemptGrounds()[0]},
	}
	d := issueSale(t, sqlDB, mixed)
	if d.TotalVATCents != 25_50 || d.Lines[1].VATCode != "zero_rated_export" || d.Lines[2].ExemptGrounds != tax.ExemptGrounds()[0] {
		t.Fatalf("mixed classification = %+v", d.Lines)
	}
}
