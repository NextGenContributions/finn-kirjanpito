package reports

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// testCustomerID is the customer contact (with an address) seeded by setupReportsDB.
var testCustomerID int64 = 1

func setupReportsDB(t *testing.T) *sql.DB {
	t.Helper()
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	_, err = sqlDB.Exec(`
		INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, address, created_at, onboarded_at)
		VALUES (1, 'Report Oy', '2345678-0', 'FI23456780', 1, 'quarterly', 1, 'Raporttikatu 1, 00100 Helsinki', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO contacts (id, type, name, address, created_at) VALUES (1, 'customer', 'Asiakas Oy', 'Asiakaskatu 2, 00200 Helsinki', '2026-01-01T00:00:00Z');
	`)
	if err != nil {
		t.Fatalf("insert company: %v", err)
	}
	return sqlDB
}

func accountID(t *testing.T, sqlDB *sql.DB, code string) int64 {
	t.Helper()
	acc, err := ledger.GetAccountByCode(context.Background(), sqlDB, code)
	if err != nil {
		t.Fatalf("get account %s: %v", code, err)
	}
	return acc.ID
}

func TestCalendarTurnoverSpansTwoFinancialYears(t *testing.T) {
	ctx := t.Context()
	database := setupReportsDB(t)
	if _, err := database.Exec(`UPDATE company SET fy_start_month=4`); err != nil {
		t.Fatal(err)
	}
	for i, date := range []string{"2024-12-31", "2025-01-01", "2025-12-31", "2026-01-01"} {
		id, err := invoicing.CreateSalesDraft(ctx, database, invoicing.SalesInvoiceInput{
			ContactID: &testCustomerID, CustomerName: "Client", Date: date, DueDate: date,
			Lines: []invoicing.SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: int64(i+1) * 100_00, VATRateBP: 2550}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := invoicing.FinaliseSalesInvoice(ctx, database, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ledger.CreateEntry(ctx, database, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2025-02-15", Description: "Other income",
		Lines: []ledger.PostingInput{
			{AccountID: accountID(t, database, "1910"), DebitCents: 90000},
			{AccountID: accountID(t, database, "4900"), CreditCents: 90000},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, database, 2024, scheduleAdmin(t, database)); err != nil {
		t.Fatal(err)
	}
	got, err := tax.CalendarTurnover(ctx, database, 2025)
	if err != nil || got != 500_00 {
		t.Fatalf("2025 net sales = %d, want 50000: %v", got, err)
	}
}

func TestCalendarTurnoverVATThresholdWithMixedSources(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	sale := func(code tax.VATCode, rate int, cents int64, account int64) int64 {
		t.Helper()
		id, err := invoicing.CreateSalesDraft(ctx, db, invoicing.SalesInvoiceInput{
			ContactID: &testCustomerID, Date: "2025-03-01", DueDate: "2025-03-15", ExemptGrounds: "health_care",
			Lines: []invoicing.SalesLineInput{{Description: "Services", VATCode: string(code), VATRateBP: rate,
				AccountID: account, QtyMilli: 1000, UnitPriceCents: cents}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := invoicing.FinaliseSalesInvoice(ctx, db, id, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	expect := func(want int64) {
		t.Helper()
		if got, err := tax.CalendarTurnover(ctx, db, 2025); err != nil || got != want {
			t.Fatalf("calendar turnover = %d, want %d (%v)", got, want, err)
		}
	}
	sale(tax.CodeExempt, 0, 25_000_00, accountID(t, db, "4020"))
	sale(tax.CodeOutOfScope, 0, 7_000_00, accountID(t, db, "4000"))
	expect(0)
	id := sale(tax.CodeDomesticStandard, 2550, 11_000_00, 0)
	if _, err := invoicing.IssueCreditNote(ctx, db, id, invoicing.CreditNoteInput{Date: "2025-03-20", Reason: "Cancelled order"}, nil); err != nil {
		t.Fatal(err)
	}
	sale(tax.CodeDomesticStandard, 2550, 10_000_00, 0)
	post := func(source, account string, cents int64) {
		t.Helper()
		if _, err := ledger.CreateEntry(ctx, db, ledger.EntryInput{
			Date: "2025-06-11", Description: "Counter sale", SourceType: source, SupportReference: "Daily till receipt",
			Lines: []ledger.PostingInput{{AccountID: accountID(t, db, "1910"), DebitCents: cents},
				{AccountID: accountID(t, db, account), CreditCents: cents}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	post("manual", "4000", 8_000_00)
	post("bank_entry", "4000", 1_999_99)
	post("manual", "4020", 25_000_00)
	expect(tax.VATRegistrationTurnoverCents - 1)
	post("bank_entry", "4000", 1)
	expect(tax.VATRegistrationTurnoverCents)
	post("manual", "4000", 1)
	expect(tax.VATRegistrationTurnoverCents + 1)
}

func TestTrialBalanceCSVEscapesFormulaLikeAccountNames(t *testing.T) {
	csvBytes, err := ExportTrialBalanceCSV(TrialBalanceReport{
		Rows: []ledger.TrialBalanceRow{{Code: "9999", NameFI: "=HYPERLINK(\"https://example.invalid\")"}},
	}, "en")
	if err != nil {
		t.Fatalf("ExportTrialBalanceCSV: %v", err)
	}
	if !strings.Contains(string(csvBytes), "'=HYPERLINK") {
		t.Fatalf("formula-like account name was not escaped: %s", csvBytes)
	}
}

func TestTrialBalancePMAReportsAndCSV(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupReportsDB(t)

	acc1910 := accountID(t, sqlDB, "1910")
	acc2010 := accountID(t, sqlDB, "2010")
	acc4000 := accountID(t, sqlDB, "4000")
	acc6100 := accountID(t, sqlDB, "6100")
	acc1250 := accountID(t, sqlDB, "1250")

	// 1. Share capital 2,500.00 EUR on 2026-01-10.
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-01-10",
		Description:      "Share capital",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 250000},
			{AccountID: acc2010, CreditCents: 250000},
		},
	}); err != nil {
		t.Fatalf("share capital entry: %v", err)
	}

	// 2. Sales revenue 1,000.00 EUR on 2026-03-15.
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-03-15",
		Description:      "Cash sale",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 100000},
			{AccountID: acc4000, CreditCents: 100000},
		},
	}); err != nil {
		t.Fatalf("sales entry: %v", err)
	}

	// 3. Cloud expense 200.00 EUR on 2026-04-05.
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-04-05",
		Description:      "Cloud hosting",
		Lines: []ledger.PostingInput{
			{AccountID: acc6100, DebitCents: 20000},
			{AccountID: acc1910, CreditCents: 20000},
		},
	}); err != nil {
		t.Fatalf("expense entry: %v", err)
	}

	// 4. Equipment purchase 600.00 EUR on 2026-06-01.
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-06-01",
		Description:      "Laptop",
		Lines: []ledger.PostingInput{
			{AccountID: acc1250, DebitCents: 60000},
			{AccountID: acc1910, CreditCents: 60000},
		},
	}); err != nil {
		t.Fatalf("equipment entry: %v", err)
	}

	// Trial balance sums to zero as of 2026-03-31 and as of 2026-12-31.
	tbQ1, err := BuildTrialBalance(ctx, sqlDB, "2026-03-31")
	if err != nil {
		t.Fatalf("BuildTrialBalance Q1: %v", err)
	}
	if !tbQ1.Balanced || tbQ1.NetSumCents != 0 || tbQ1.TotalDebitCents != 350000 {
		t.Fatalf("unexpected Q1 trial balance: %+v", tbQ1)
	}

	tbFull, err := BuildTrialBalance(ctx, sqlDB, "2026-12-31")
	if err != nil {
		t.Fatalf("BuildTrialBalance full: %v", err)
	}
	if !tbFull.Balanced || tbFull.NetSumCents != 0 {
		t.Fatalf("full trial balance unbalanced: %+v", tbFull)
	}

	// PMA Income Statement before closing.
	isRep, err := PMAIncomeStatement(ctx, sqlDB, "2026-01-01", "2026-12-31")
	if err != nil {
		t.Fatalf("PMAIncomeStatement: %v", err)
	}
	if isRep.TurnoverCents != 100000 || isRep.OtherExpensesCents != 20000 || isRep.OperatingProfitCents != 80000 || isRep.NetProfitCents != 80000 {
		t.Fatalf("unexpected income statement: %+v", isRep)
	}

	// PMA Balance Sheet before closing: cash = 2500 + 1000 - 200 - 600 = 2700, equipment = 600 -> Assets = 3300; Equity = 2500 + 800 = 3300.
	bsBefore, err := PMABalanceSheet(ctx, sqlDB, "2026-12-31")
	if err != nil {
		t.Fatalf("PMABalanceSheet before closing: %v", err)
	}
	if !bsBefore.Balanced || bsBefore.TotalAssetsCents != 330000 || bsBefore.CurrentPeriodProfitCents != 80000 {
		t.Fatalf("unexpected balance sheet before closing: %+v", bsBefore)
	}

	// Monthly P&L matches annual profit across 12 months.
	mpl, err := MonthlyPL(ctx, sqlDB, 2026, 1)
	if err != nil {
		t.Fatalf("MonthlyPL: %v", err)
	}
	if mpl.NetProfits[2] != 100000 || mpl.NetProfits[3] != -20000 || mpl.TotalNet != 80000 {
		t.Fatalf("unexpected monthly PL: %+v", mpl)
	}

	// Post year-end closing entry and verify Income Statement, Balance Sheet, and Monthly P&L still report correctly!
	if _, closeErr := PostYearEndClosing(ctx, sqlDB, 2026, scheduleAdmin(t, sqlDB)); closeErr != nil {
		t.Fatalf("PostYearEndClosing: %v", closeErr)
	}
	isAfter, err := PMAIncomeStatement(ctx, sqlDB, "2026-01-01", "2026-12-31")
	if err != nil {
		t.Fatalf("PMAIncomeStatement after closing: %v", err)
	}
	if isAfter.NetProfitCents != 80000 {
		t.Fatalf("income statement after closing profit = %d, want 80000", isAfter.NetProfitCents)
	}
	bsAfter, err := PMABalanceSheet(ctx, sqlDB, "2026-12-31")
	if err != nil {
		t.Fatalf("PMABalanceSheet after closing: %v", err)
	}
	if !bsAfter.Balanced || bsAfter.TotalAssetsCents != 330000 || bsAfter.CurrentPeriodProfitCents != 80000 {
		t.Fatalf("unexpected balance sheet after closing: %+v", bsAfter)
	}

	// Verify CSV exports.
	tbCSV, err := ExportTrialBalanceCSV(tbFull, "en")
	if err != nil || !strings.Contains(string(tbCSV), "TOTAL") {
		t.Fatalf("ExportTrialBalanceCSV failed: err=%v", err)
	}
	isCSV, err := ExportIncomeStatementCSV(isAfter, "fi")
	if err != nil || !strings.Contains(string(isCSV), "Liikevaihto") {
		t.Fatalf("ExportIncomeStatementCSV failed: err=%v", err)
	}
	bsCSV, err := ExportBalanceSheetCSV(bsAfter, "fi")
	if err != nil || !strings.Contains(string(bsCSV), "Vastaavaa") {
		t.Fatalf("ExportBalanceSheetCSV failed: err=%v", err)
	}
	mplCSV, err := ExportMonthlyPLCSV(mpl, "en")
	if err != nil || !strings.Contains(string(mplCSV), "2026-03") {
		t.Fatalf("ExportMonthlyPLCSV failed: err=%v", err)
	}
}
