package vat

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func issueSale(t *testing.T, sqlDB *sql.DB, in invoicing.SalesInvoiceInput) int64 {
	t.Helper()
	ctx := context.Background()
	if in.ContactID == nil {
		in.ContactID, in.CustomerName = &testCustomerID, "Asiakas Oy"
	}
	if in.DueDate == "" {
		in.DueDate = in.Date
	}
	id, err := invoicing.CreateSalesDraft(ctx, sqlDB, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = invoicing.FinaliseSalesInvoice(ctx, sqlDB, id, nil); err != nil {
		t.Fatal(err)
	}
	return id
}

func line(desc string, cents int64, rateBP int) invoicing.SalesLineInput {
	return invoicing.SalesLineInput{Description: desc, QtyMilli: 1000, UnitPriceCents: cents, VATRateBP: rateBP}
}

// fields keeps only non-zero official fields, for compact comparisons.
func fields(s ReturnSummary) map[string]int64 {
	out := map[string]int64{}
	for f, c := range s.FieldCents() {
		if c != 0 {
			out[f] = c
		}
	}
	return out
}

func sameFields(t *testing.T, label string, got, want map[string]int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s fields = %v, want %v", label, got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s fields = %v, want %v", label, got, want)
		}
	}
}

func confirmed(t *testing.T, sqlDB *sql.DB, s ReturnSummary) *Snapshot {
	t.Helper()
	sn, err := ConfirmReturn(context.Background(), sqlDB, s.Period, nil, s.InputDigest)
	if err != nil {
		t.Fatalf("confirm %s: %v (variances %+v)", s.Period.Code, err, s.Variances)
	}
	return sn
}

func kinds(vs []Variance) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Kind+":"+v.Box)
	}
	return out
}

func TestCreditNoteInFollowingPeriodIsNegative(t *testing.T) {
	sqlDB := setupVATDB(t, "monthly")
	if _, err := sqlDB.Exec(`UPDATE company SET book_start_date = '2026-01-01'`); err != nil {
		t.Fatal(err)
	}
	id := issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-31", Lines: []invoicing.SalesLineInput{line("Work", 100_00, 2550)}})
	jan := mustReturn(t, sqlDB, "2026-01")
	sameFields(t, "January", fields(jan), map[string]int64{"301": 25_50, "308": 25_50})
	asOf := time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC)
	due, err := DueReturn(t.Context(), sqlDB, asOf)
	if err != nil || due == nil || due.State != DueUnconfirmed || due.Cents != 25_50 {
		t.Fatalf("before confirmation: %+v %v", due, err)
	}
	confirmed(t, sqlDB, jan)
	if _, err = invoicing.CreditSalesInvoice(t.Context(), sqlDB, id, "2026-02-01", nil, "Cancelled"); err != nil {
		t.Fatal(err)
	}
	due, err = DueReturn(t.Context(), sqlDB, asOf)
	if err != nil || due == nil || due.State != DueConfirmed || due.Cents != 25_50 || due.Summary.InputDigest != jan.InputDigest {
		t.Fatalf("after credit: %+v %v", due, err)
	}
	feb := mustReturn(t, sqlDB, "2026-02")
	b := feb.Box(BoxDomesticStandard)
	if b.Cents != -25_50 || b.BaseCents != -100_00 || feb.TotalSalesNetCents != -100_00 || feb.IsNil {
		t.Fatalf("February 301 = %+v, sales %d", b, feb.TotalSalesNetCents)
	}
	sameFields(t, "February", fields(feb), map[string]int64{"301": -25_50, "308": -25_50})
	if len(feb.Events) != 1 || feb.Events[0].VATCents != -25_50 || feb.Events[0].AdjustmentOf == nil ||
		*feb.Events[0].AdjustmentOf != jan.Events[0].ID || !strings.HasPrefix(feb.Events[0].Link, "/credit-notes/") || !slices.Equal(feb.Events[0].Fields, []string{"301"}) {
		t.Fatalf("February events = %+v", feb.Events)
	}
	if len(feb.Variances) != 0 || feb.Reconciliation.LedgerOutput != -25_50 || !feb.CanConfirm {
		t.Fatalf("February reconciliation = %+v %+v", feb.Variances, feb.Reconciliation)
	}
	if sn := confirmed(t, sqlDB, feb); sn.FieldCents()["301"] != -25_50 || sn.NetPayableCents != -25_50 {
		t.Fatalf("snapshot = %+v", sn)
	}
}

func TestMixedRateAndTreatmentsFillTheirFields(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	ctx := context.Background()
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-10",
		Lines: []invoicing.SalesLineInput{line("Dev", 1000_00, 2550), line("Lunch", 100_00, 1350), line("Magazine", 50_00, 1000)}})
	q1 := mustReturn(t, sqlDB, "2026-Q1")
	sameFields(t, "mixed", fields(q1), map[string]int64{"301": 255_00, "302": 13_50, "303": 5_00, "308": 273_50})
	if b := q1.Box(BoxDomesticMiddle); b.BaseCents != 100_00 || len(b.Rates) != 1 || b.Rates[0].RateBP != 1350 {
		t.Fatalf("302 = %+v", b)
	}

	euID, err := invoicing.CreateContact(ctx, sqlDB, invoicing.ContactInput{Type: "customer", Name: "Berlin GmbH", VATNumber: "DE123456789",
		Address: "Unter den Linden 1, 10117 Berlin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{ContactID: &euID, CustomerName: "Berlin GmbH", Date: "2026-04-02", VATTreatment: "eu_goods",
		Lines: []invoicing.SalesLineInput{line("Widgets", 500_00, 0)}})
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{ContactID: &euID, CustomerName: "Berlin GmbH", Date: "2026-04-03", VATTreatment: "eu_services",
		Lines: []invoicing.SalesLineInput{line("Consulting", 300_00, 0)}})
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-04-04", VATTreatment: "exempt", ExemptGrounds: "insurance",
		Lines: []invoicing.SalesLineInput{line("Insurance", 100_00, 0)}})
	q2 := mustReturn(t, sqlDB, "2026-Q2")
	// EU B2B fills 311/312 only; exempt sales are not part of 309.
	sameFields(t, "EU", fields(q2), map[string]int64{"311": 500_00, "312": 300_00})
	if q2.Box(InfoExemptSales).Cents != 100_00 || q2.Box(BoxZeroRatedTurnover).Cents != 0 || len(q2.Variances) != 0 || q2.IsNil {
		t.Fatalf("Q2 = %+v", q2)
	}
	if !q2.Box(BoxEUGoodsSales).EUSalesList || !q2.Box(BoxEUServicesSales).EUSalesList {
		t.Fatal("311/312 are not linked to the EU sales list")
	}
}

func TestNonRecoverablePurchaseVATIsCost(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	exp := mustAccount(t, sqlDB, "6200")
	none, half := 0, 5000
	for _, in := range []invoicing.PurchaseInvoiceInput{
		{SupplierName: "Ravintola", Date: "2026-02-03", DueDate: "2026-02-17", DeductiblePctBP: &none,
			Lines: []invoicing.PurchaseLineInput{{Description: "Entertainment", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 1350}}},
		{SupplierName: "Auto Oy", Date: "2026-02-04", DueDate: "2026-02-18", DeductiblePctBP: &half,
			Lines: []invoicing.PurchaseLineInput{{Description: "Car service", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 200_00, VATRateBP: 2550}}},
	} {
		if _, err := invoicingtest.PostPurchase(t, sqlDB, in); err != nil {
			t.Fatal(err)
		}
	}
	q1 := mustReturn(t, sqlDB, "2026-Q1")
	// Deductible: half of 51.00. The rest and the whole 13.50 stay in the cost.
	sameFields(t, "Q1", fields(q1), map[string]int64{"307": 25_50, "308": -25_50})
	if q1.Box(InfoNonDeductibleVAT).Cents != 13_50+25_50 || len(q1.Variances) != 0 || q1.Reconciliation.LedgerInput != 25_50 {
		t.Fatalf("Q1 = %+v %+v", q1.Box(InfoNonDeductibleVAT), q1.Variances)
	}
	var cost int64
	if err := sqlDB.QueryRow(`SELECT SUM(debit_cents - credit_cents) FROM postings WHERE account_id = ?`, exp).Scan(&cost); err != nil ||
		cost != 100_00+13_50+200_00+25_50 {
		t.Fatalf("expense = %d, %v", cost, err)
	}
}

func TestClassifiedManualVATLinesAreIncluded(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	ctx := context.Background()
	post := func(lines ...ledger.PostingInput) int64 {
		tx, err := sqlDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		id, err := tax.PostManualEntry(ctx, tx, ledger.EntryInput{SupportReference: "Receipt", Date: "2026-02-10", Description: "Manual", SourceType: "manual", Lines: lines})
		if err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return id
	}
	bank, out, in, sales, cost := mustAccount(t, sqlDB, "1910"), mustAccount(t, sqlDB, "2960"), mustAccount(t, sqlDB, "1918"), mustAccount(t, sqlDB, "4000"), mustAccount(t, sqlDB, "6000")
	saleID := post(ledger.PostingInput{AccountID: bank, DebitCents: 125_50}, ledger.PostingInput{AccountID: sales, CreditCents: 100_00},
		ledger.PostingInput{AccountID: out, CreditCents: 25_50, VAT: &ledger.PostingVAT{Class: ledger.VATClassOutputDomestic, RateBP: 2550, BaseCents: 100_00}})
	post(ledger.PostingInput{AccountID: cost, DebitCents: 40_00}, ledger.PostingInput{AccountID: in, DebitCents: 10_20,
		VAT: &ledger.PostingVAT{Class: ledger.VATClassInputDeductible, RateBP: 2550, BaseCents: 40_00}}, ledger.PostingInput{AccountID: bank, CreditCents: 50_20})
	post(ledger.PostingInput{AccountID: cost, DebitCents: 20_00}, ledger.PostingInput{AccountID: in, DebitCents: 5_00,
		VAT: &ledger.PostingVAT{Class: ledger.VATClassNonDeductible}}, ledger.PostingInput{AccountID: bank, CreditCents: 25_00})

	q1 := mustReturn(t, sqlDB, "2026-Q1")
	sameFields(t, "manual", fields(q1), map[string]int64{"301": 25_50, "307": 10_20, "308": 15_30})
	if len(q1.Variances) != 0 || q1.HasUnclassifiedVAT || !q1.CanConfirm || q1.Reconciliation.NonDeductibleOnVATAccounts != 5_00 {
		t.Fatalf("manual Q1 variances %+v recon %+v", q1.Variances, q1.Reconciliation)
	}
	if !slices.ContainsFunc(q1.Warnings, func(w Warning) bool { return w.Code == WarnNonDeductible }) {
		t.Fatalf("missing non-deductible warning: %+v", q1.Warnings)
	}
	if !slices.ContainsFunc(q1.Events, func(e EventLine) bool { return e.EntryID == saleID && e.Link == e.EntryLink }) {
		t.Fatalf("manual event drill-down: %+v", q1.Events)
	}
}

func TestModernDocumentsWithMissingEventsAreNotLegacy(t *testing.T) {
	db := setupVATDB(t, "monthly")
	issueSale(t, db, invoicing.SalesInvoiceInput{Date: "2026-02-01", VATDate: "2026-01-31",
		Lines: []invoicing.SalesLineInput{line("Work", 100_00, 2550)}})
	issueSale(t, db, invoicing.SalesInvoiceInput{Date: "2026-03-01", VATTreatment: "exempt", ExemptGrounds: "insurance",
		Lines: []invoicing.SalesLineInput{line("Insurance", 50_00, 0)}})
	none := 0
	if _, err := invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Shop", Date: "2026-03-31", DueDate: "2026-04-15", DeductiblePctBP: &none,
		Lines: []invoicing.PurchaseLineInput{{Description: "Entertainment", AccountID: mustAccount(t, db, "6100"),
			QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TRIGGER tax_events_no_delete; DELETE FROM tax_events`); err != nil {
		t.Fatal(err)
	}
	jan := mustReturn(t, db, "2026-01")
	if jan.UsedLegacyPath || jan.TotalSalesNetCents != 0 || jan.Reconciliation.LedgerOutput != 25_50 || !jan.HasLedgerVariance {
		t.Fatalf("missing events on tax date: %+v", jan)
	}
	if feb := mustReturn(t, db, "2026-02"); !feb.IsNil || feb.UsedLegacyPath || !feb.CanConfirm {
		t.Fatalf("sale leaked into book month: %+v", feb)
	}
	// Neither of these documents has a VAT posting to expose its missing event.
	mar := mustReturn(t, db, "2026-03")
	if mar.IsNil || mar.CanConfirm || mar.UsedLegacyPath || len(fields(mar)) != 0 ||
		!slices.Equal(kinds(mar.Variances), []string{"source:", "source:"}) ||
		mar.Variances[0].Link != "/sales/2" || mar.Variances[1].Link != "/purchases/1" {
		t.Fatalf("missing base-only events: %+v", mar)
	}
	if _, err := ConfirmReturn(t.Context(), db, mar.Period, nil, mar.InputDigest); !errors.Is(err, ErrReturnVariance) {
		t.Fatalf("confirmed missing events: %v", err)
	}
}

func TestOffsettingLedgerOnlyEntriesBlockConfirmation(t *testing.T) {
	db := setupVATDB(t, "monthly")
	bank, vat := mustAccount(t, db, "1910"), mustAccount(t, db, "2960")
	ids := make([]int64, 2)
	for i, source := range []string{ledger.SourceSalesInvoice, ledger.SourceSalesCreditNote} {
		id, err := ledger.CreateEntry(t.Context(), db, ledger.EntryInput{Date: "2026-01-01", Description: "Unmatched VAT",
			SourceType: source, Lines: []ledger.PostingInput{{AccountID: bank, DebitCents: 500}, {AccountID: vat, CreditCents: 500}}})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
		bank, vat = vat, bank
	}
	s := mustReturn(t, db, "2026-01")
	if s.CanConfirm || s.IsNil || !s.HasLedgerVariance || s.Reconciliation.LedgerNet != 0 || len(s.Variances) != 2 {
		t.Fatalf("offsetting entries: %+v", s)
	}
	for i, diff := range []int64{-500, 500} {
		v := s.Variances[i]
		if v.Kind != VarianceEntry || v.EntryID != ids[i] || v.EntryNumber == 0 || v.Account != "2960" || v.DiffCents != diff {
			t.Fatalf("unmatched entry %d: %+v", ids[i], v)
		}
	}
	if _, err := ConfirmReturn(t.Context(), db, s.Period, nil, s.InputDigest); !errors.Is(err, ErrReturnVariance) {
		t.Fatalf("confirmed offsetting entries: %v", err)
	}
}

func TestVATLedgerUsesDocumentTaxDateIndependently(t *testing.T) {
	db := setupVATDB(t, "monthly")
	issueSale(t, db, invoicing.SalesInvoiceInput{Date: "2026-02-03", VATDate: "2026-01-31",
		Lines: []invoicing.SalesLineInput{line("Work", 100_00, 2550)}})
	if _, err := db.Exec(`DROP TRIGGER tax_events_no_update; UPDATE tax_events SET tax_date='2026-02-01'`); err != nil {
		t.Fatal(err)
	}
	jan, feb := mustReturn(t, db, "2026-01"), mustReturn(t, db, "2026-02")
	if jan.LedgerVarianceCents != -25_50 || feb.LedgerVarianceCents != 25_50 || jan.CanConfirm || feb.CanConfirm {
		t.Fatalf("date mismatch: January %+v, February %+v", jan.Variances, feb.Variances)
	}
}

func TestCustomVATAccountAndSettlement(t *testing.T) {
	db := setupVATDB(t, "monthly")
	if _, err := db.Exec(`INSERT INTO accounts (code,name_fi,name_en,type,is_vat_account)
			VALUES ('19181','ALV','Additional input VAT','asset',1)`); err != nil {
		t.Fatal(err)
	}
	bank, vat := mustAccount(t, db, "1910"), mustAccount(t, db, "19181")
	for _, tc := range []struct{ date, source, class string }{
		{"2026-01-31", ledger.SourceManual, ledger.VATClassInputDeductible},
		{"2026-02-01", ledger.SourceManual, ledger.VATClassSettlement},
		{"2026-02-02", ledger.SourceVATTransfer, ""},
	} {
		var classification *ledger.PostingVAT
		if tc.class != "" {
			classification = &ledger.PostingVAT{Class: tc.class}
		}
		if _, err := ledger.CreateEntry(t.Context(), db, ledger.EntryInput{Date: tc.date, SourceType: tc.source,
			SupportReference: "Statement", Description: "VAT", Lines: []ledger.PostingInput{
				{AccountID: vat, DebitCents: 500, VAT: classification}, {AccountID: bank, CreditCents: 500},
			}}); err != nil {
			t.Fatal(err)
		}
	}
	jan, feb := mustReturn(t, db, "2026-01"), mustReturn(t, db, "2026-02")
	if !jan.CanConfirm || jan.Box(BoxDeductible).Cents != 500 || jan.Reconciliation.LedgerNet != -500 ||
		!feb.IsNil || !feb.CanConfirm || feb.Reconciliation.LedgerSettlement != 1000 || feb.Reconciliation.LedgerNet != 0 {
		t.Fatalf("custom account: January %+v, February %+v", jan, feb)
	}
}

func TestUnclassifiedLegsDoNotCancel(t *testing.T) {
	db := setupVATDB(t, "monthly")
	_, err := ledger.CreateEntry(t.Context(), db, ledger.EntryInput{
		Date: "2026-01-31", Description: "Pending classification", SupportReference: "Invoice",
		Lines: []ledger.PostingInput{
			{AccountID: mustAccount(t, db, "1918"), DebitCents: 25_50},
			{AccountID: mustAccount(t, db, "2960"), CreditCents: 25_50},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := mustReturn(t, db, "2026-01")
	if s.IsNil || s.CanConfirm || s.Reconciliation.LedgerInput != 25_50 || s.Reconciliation.LedgerOutput != 25_50 ||
		s.LedgerVarianceCents != 0 || !slices.Equal(kinds(s.Variances), []string{"leg:301–306", "leg:307", "unclassified:", "unclassified:"}) {
		t.Fatalf("offsetting unclassified VAT: %+v %+v", s.Reconciliation, s.Variances)
	}
	for _, v := range s.Variances[2:] {
		if v.DiffCents != -25_50 || v.PostingID == 0 || v.Link != "/journal/1" || !strings.Contains(v.Text("en"), "VAT class") {
			t.Fatalf("missing classification guidance: %+v", v)
		}
	}
	if _, err = ConfirmReturn(t.Context(), db, s.Period, nil, s.InputDigest); !errors.Is(err, ErrUnclassifiedVAT) {
		t.Fatalf("confirmed unclassified VAT: %v", err)
	}
}

func TestVATExportCSVNeutralizesFormulaCells(t *testing.T) {
	ctx, db := t.Context(), setupVATDB(t, "monthly")
	const description = "=1+1"
	if _, err := db.Exec(`UPDATE accounts SET name_en = '+SUM(1,2)' WHERE code = '2960'`); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.CreateEntry(ctx, db, ledger.EntryInput{
		Date: "2026-01-31", Description: description, SupportReference: "Invoice",
		Lines: []ledger.PostingInput{{AccountID: mustAccount(t, db, "1918"), DebitCents: 2550, Description: description},
			{AccountID: mustAccount(t, db, "2960"), CreditCents: 2550, Description: description}},
	}); err != nil {
		t.Fatal(err)
	}
	s := mustReturn(t, db, "2026-01")
	for _, text := range []string{"=1+1", "+1+1", "-1+1", "@SUM(1)"} {
		// Unknown variance kinds use their text verbatim, unlike today's
		// unclassified-message translation which starts with "Entry".
		s.Variances = append(s.Variances, Variance{Kind: text, DiffCents: -2550})
	}
	payload, err := ExportCSV(s, "en")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(payload), "\ufeff"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var account, unclassified bool
	protected := make(map[string]bool)
	for _, r := range rows {
		switch {
		case r[3] == "reconciliation" && r[5] == "account_2960_tax":
			account = r[6] == "'+SUM(1,2)"
		case r[3] == "variance" && r[5] == VarianceUnclassified:
			unclassified = unclassified || strings.HasPrefix(r[6], "Entry") && strings.Contains(r[6], description)
		case r[3] == "variance" && strings.HasPrefix(r[6], "'"):
			protected[r[6][1:]] = r[5] == r[6]
		}
	}
	if !account || !unclassified || len(protected) != 4 {
		t.Fatalf("formula CSV protections: account=%v unclassified=%v variance=%v", account, unclassified, protected)
	}
	for text, escaped := range protected {
		if !escaped {
			t.Fatalf("unsafe variance identifier for %q", text)
		}
	}
}

func TestReconciliationCatchesInjectedImbalance(t *testing.T) {
	ctx := context.Background()
	setup := func() (*sql.DB, int64) {
		sqlDB := setupVATDB(t, "quarterly")
		issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-15", Lines: []invoicing.SalesLineInput{line("Dev", 100_00, 2550)}})
		var entry int64
		if err := sqlDB.QueryRow(`SELECT id FROM journal_entries WHERE source_type = 'sales_invoice'`).Scan(&entry); err != nil {
			t.Fatal(err)
		}
		return sqlDB, entry
	}

	// Equal errors on output and input leave the net unchanged.
	sqlDB, entry := setup()
	if _, err := sqlDB.Exec(`INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents) VALUES (?, ?, 10_00, 0), (?, ?, 0, 10_00)`,
		entry, mustAccount(t, sqlDB, "1918"), entry, mustAccount(t, sqlDB, "2960")); err != nil {
		t.Fatal(err)
	}
	q1 := mustReturn(t, sqlDB, "2026-Q1")
	if got := kinds(q1.Variances); !slices.Equal(got, []string{"entry:301–306", "entry:307", "leg:301–306", "leg:307"}) ||
		q1.LedgerVarianceCents != 0 || !q1.HasLedgerVariance || q1.Status != StatusBlocked || q1.CanConfirm {
		t.Fatalf("equal-leg error: %v net %d status %s", got, q1.LedgerVarianceCents, q1.Status)
	}
	if v := q1.Variances[2]; v.EventCents != 25_50 || v.LedgerCents != 35_50 || v.DiffCents != -10_00 {
		t.Fatalf("output leg = %+v", v)
	}
	if _, err := ConfirmReturn(ctx, sqlDB, q1.Period, nil, q1.InputDigest); !errors.Is(err, ErrReturnVariance) {
		t.Fatalf("confirm with variance: %v", err)
	}
	var snapshots, locks int
	if err := sqlDB.QueryRow(`SELECT (SELECT COUNT(*) FROM vat_return_snapshots), (SELECT COUNT(*) FROM period_lock_reasons)`).Scan(&snapshots, &locks); err != nil ||
		snapshots != 0 || locks != 0 {
		t.Fatalf("refused confirmation wrote %d snapshots, %d locks (%v)", snapshots, locks, err)
	}

	// An event without a posting is caught too; the boxes show the event side.
	sqlDB, entry = setup()
	if _, err := sqlDB.Exec(`INSERT INTO tax_events (source_type, source_id, line_id, journal_entry_id, role, treatment, jurisdiction,
		rate_bp, tax_date, base_cents, vat_cents, deductible_cents, created_at)
		VALUES ('sales_invoice', 1, 999, ?, 'output', 'domestic_standard', 'FI', 2550, '2026-01-15', 10_00, 2_55, 0, '2026-01-15T00:00:00Z')`, entry); err != nil {
		t.Fatal(err)
	}
	q1 = mustReturn(t, sqlDB, "2026-Q1")
	if got := kinds(q1.Variances); !slices.Equal(got, []string{"entry:301–306", "source:301", "leg:301–306", "net:308"}) || q1.Box(BoxDomesticStandard).Cents != 28_05 ||
		q1.LedgerVarianceCents != 2_55 || q1.Variances[0].Link != "/journal/1" {
		t.Fatalf("missing posting: %v %+v", got, q1.Variances)
	}
	if _, err := ConfirmReturn(ctx, sqlDB, q1.Period, nil, q1.InputDigest); !errors.Is(err, ErrReturnVariance) {
		t.Fatalf("confirm with variance: %v", err)
	}
}

func TestNilAndZeroReturns(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	q1 := mustReturn(t, sqlDB, "2026-Q1")
	if !q1.IsNil || len(q1.FieldCents()) != 0 || len(q1.Events) != 0 || q1.Status != StatusReady || !q1.CanConfirm {
		t.Fatalf("nil Q1 = %+v", q1)
	}
	csv, err := ExportCSV(q1, "en")
	if err != nil || !strings.Contains(string(csv), ",box,056,no_activity,") || strings.Contains(string(csv), ",box,30") {
		t.Fatalf("nil CSV: %s %v", csv, err)
	}
	if sn := confirmed(t, sqlDB, q1); !sn.IsNil || len(sn.FieldCents()) != 0 || sn.NetPayableCents != 0 || sn.EventCount != 0 {
		t.Fatalf("nil snapshot = %+v", sn)
	}

	// A sale credited in the same period is a zero return, not a nil one.
	id := issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-04-10", Lines: []invoicing.SalesLineInput{line("Dev", 100_00, 2550)}})
	if _, err = invoicing.CreditSalesInvoice(context.Background(), sqlDB, id, "2026-05-10", nil, "Cancelled"); err != nil {
		t.Fatal(err)
	}
	q2 := mustReturn(t, sqlDB, "2026-Q2")
	if q2.IsNil || len(fields(q2)) != 0 || len(q2.FieldCents()) == 0 || len(q2.Events) != 2 || len(q2.Variances) != 0 {
		t.Fatalf("zero Q2 = %+v", q2)
	}
}

func TestPartialFirstPeriodCountsOnlyLiableDays(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-02-10", Lines: []invoicing.SalesLineInput{line("Before", 100_00, 2550)}})
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-02-20", Lines: []invoicing.SalesLineInput{line("After", 200_00, 2550)}})
	if _, err := sqlDB.Exec(`UPDATE company SET vat_start_date = '2026-02-15' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	q1 := mustReturn(t, sqlDB, "2026-Q1")
	sameFields(t, "partial", fields(q1), map[string]int64{"301": 51_00, "308": 51_00})
	if q1.CalcStart != "2026-02-15" || q1.CalcEnd != "2026-03-31" || len(q1.Variances) != 0 ||
		!slices.ContainsFunc(q1.Warnings, func(w Warning) bool { return w.Code == WarnPartialPeriod && w.From == "2026-02-15" }) {
		t.Fatalf("partial Q1 = %s–%s %+v %+v", q1.CalcStart, q1.CalcEnd, q1.Variances, q1.Warnings)
	}
	// The pre-registration posting is opening balance, not period movement.
	for _, a := range q1.Reconciliation.Accounts {
		if a.Code == "2960" && (a.Opening != 25_50 || a.Tax != 51_00) {
			t.Fatalf("2960 = %+v", a)
		}
	}
	if sn := confirmed(t, sqlDB, q1); sn.CalcStart != "2026-02-15" || sn.PeriodStart != "2026-01-01" {
		t.Fatalf("snapshot bounds = %+v", sn)
	}
}

func TestLastLiableDayIsInclusive(t *testing.T) {
	db := setupVATDB(t, "quarterly")
	for _, date := range []string{"2026-01-31", "2026-02-01", "2026-02-02"} {
		issueSale(t, db, invoicing.SalesInvoiceInput{Date: date, Lines: []invoicing.SalesLineInput{line("Work", 100_00, 2550)}})
	}
	if _, err := db.Exec(`UPDATE company SET vat_start_date='2026-02-01', vat_end_date='2026-02-01'`); err != nil {
		t.Fatal(err)
	}
	s := mustReturn(t, db, "2026-Q1")
	if !s.CanConfirm || len(s.Events) != 1 || s.Events[0].TaxDate != "2026-02-01" || s.Reconciliation.LedgerOutput != 25_50 {
		t.Fatalf("single liable day: %+v", s)
	}
	if _, err := db.Exec(`UPDATE company SET business_id='2345678-0'`); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfirmReturn(t.Context(), db, s.Period, nil, s.InputDigest); !errors.Is(err, ErrStaleReturn) {
		t.Fatalf("review reused for another taxpayer: %v", err)
	}
}

func TestConfirmationRollsBackWithAuditFailure(t *testing.T) {
	db := setupVATDB(t, "quarterly")
	if _, err := invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Shop", Date: "2026-01-02", DueDate: "2026-01-16",
		Lines: []invoicing.PurchaseLineInput{{Description: "Supplies", AccountID: mustAccount(t, db, "6100"),
			QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
	}); err != nil {
		t.Fatal(err)
	}
	s := mustReturn(t, db, "2026-Q1")
	if _, err := db.Exec(`CREATE TRIGGER fail_audit BEFORE INSERT ON audit_log WHEN NEW.action='vat_period_filed'
		BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfirmReturn(t.Context(), db, s.Period, nil, s.InputDigest); err == nil || !strings.Contains(err.Error(), "audit unavailable") {
		t.Fatalf("expected audit failure: %v", err)
	}
	after := mustReturn(t, db, s.Period.Code)
	if after.Snapshot != nil || after.IsFiled || !after.CanConfirm || after.InputDigest != s.InputDigest ||
		!slices.Equal(after.Reconciliation.Accounts, s.Reconciliation.Accounts) || auditCount(t, db, "vat_transfer_posted") != 0 {
		t.Fatalf("confirmation was partially committed: %+v", after)
	}
}

func TestConfirmationRulesAndImmutableSnapshot(t *testing.T) {
	sqlDB := setupVATDB(t, "quarterly")
	ctx := context.Background()
	admin, err := auth.CreateUser(ctx, sqlDB, "admin@example.test", "Admin", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-15", Lines: []invoicing.SalesLineInput{line("Dev", 100_00, 2550)}})
	q1 := mustReturn(t, sqlDB, "2026-Q1")

	monthly, _ := tax.BuildMonthlyPeriod(2026, time.January)
	current, _ := tax.PeriodForDate("quarterly", time.Now().UTC())
	future, _ := tax.BuildQuarterlyPeriod(time.Now().UTC().Year()+1, 1)
	for name, tc := range map[string]struct {
		period Period
		digest string
		want   error
	}{
		"other frequency": {monthly, "", ErrFilingConflict},
		"not ended":       {current, "", ErrPeriodNotEnded},
		"future":          {future, "", ErrFilingConflict},
		"missing review":  {q1.Period, "", ErrStaleReturn},
		"stale review":    {q1.Period, "0000", ErrStaleReturn},
	} {
		if _, err = ConfirmReturn(ctx, sqlDB, tc.period, &admin, tc.digest); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}

	sn := confirmed(t, sqlDB, q1)
	if sn.Revision != 1 || sn.InputDigest != q1.InputDigest || sn.RuleVersion != BoxRuleVersion || len(sn.Events) != 1 ||
		sn.Reconciliation.LedgerOutput != 25_50 || sn.FieldCents()["301"] != 25_50 {
		t.Fatalf("snapshot = %+v", sn)
	}
	again, err := ConfirmReturn(ctx, sqlDB, q1.Period, nil, q1.InputDigest)
	if err != nil || again.ID != sn.ID {
		t.Fatalf("repeat confirmation = %+v, %v", again, err)
	}
	if _, err = ConfirmReturn(ctx, sqlDB, q1.Period, &admin, ""); !errors.Is(err, ErrStaleReturn) {
		t.Fatalf("unreviewed repeat confirmation: %v", err)
	}
	for _, stmt := range []string{`UPDATE vat_return_snapshots SET net_payable_cents = 0`, `DELETE FROM vat_return_snapshots`,
		`INSERT OR REPLACE INTO vat_return_snapshots SELECT * FROM vat_return_snapshots`} {
		if _, err = sqlDB.Exec(stmt); err == nil || !strings.Contains(err.Error(), "immutable") {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	// A controlled reopen and a further sale change the live figures, never the snapshot.
	if err = ReopenFiledPeriod(ctx, sqlDB, "2026-Q1", &admin, "Missed invoice"); err != nil {
		t.Fatal(err)
	}
	if _, err = ConfirmReturn(ctx, sqlDB, q1.Period, &admin, q1.InputDigest); !errors.Is(err, ErrStaleReturn) {
		t.Fatalf("review reused across revisions: %v", err)
	}
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-03-20", Lines: []invoicing.SalesLineInput{line("Late", 100_00, 2550)}})
	live := mustReturn(t, sqlDB, "2026-Q1")
	if live.Box(BoxDomesticStandard).Cents != 51_00 || live.Snapshot == nil || live.Snapshot.FieldCents()["301"] != 25_50 ||
		!slices.ContainsFunc(live.Warnings, func(w Warning) bool { return w.Code == WarnSnapshotDrift }) {
		t.Fatalf("after reopen: live %d snapshot %+v warnings %+v", live.Box(BoxDomesticStandard).Cents, live.Snapshot, live.Warnings)
	}
	if _, err = ConfirmReturn(ctx, sqlDB, live.Period, &admin, q1.InputDigest); !errors.Is(err, ErrStaleReturn) {
		t.Fatalf("old digest accepted: %v", err)
	}
	if _, err = ConfirmReturn(ctx, sqlDB, live.Period, &admin, live.InputDigest); !errors.Is(err, ErrCorrectionRequired) {
		t.Fatalf("changed figures confirmed in place: %v", err)
	}
	if rev2, corrErr := CorrectReturn(ctx, sqlDB, live.Period, &admin, "Missed invoice", live.InputDigest); corrErr != nil ||
		rev2.Revision != 2 || rev2.FieldCents()["301"] != 51_00 {
		t.Fatalf("revision 2 = %+v, %v", rev2, corrErr)
	}
	var first int64
	if err = sqlDB.QueryRow(`SELECT output_vat_cents FROM vat_return_snapshots WHERE period = '2026-Q1' AND revision = 1`).Scan(&first); err != nil || first != 25_50 {
		t.Fatalf("revision 1 output = %d, %v", first, err)
	}
}
