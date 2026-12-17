package reports

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

func loadSpec(t *testing.T, db *sql.DB, year int) BalanceSpecification {
	t.Helper()
	s, err := GetBalanceSpecification(t.Context(), db, year)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func findSpecAccount(t *testing.T, s BalanceSpecification, code string) *BalanceSpecAccount {
	t.Helper()
	for _, row := range s.Accounts {
		if row.Code == code {
			return row
		}
	}
	t.Fatalf("no specification for %s", code)
	return nil
}

func TestUnscheduledAccrualBlocksBalanceSpecificationGate(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	schedulePosting(t, db, admin, "2025-12-10", "1980", "1910", 100_00)
	spec := loadSpec(t, db, 2025)
	if a := findSpecAccount(t, spec, "1980"); !spec.BooksBalanced || spec.Reconciled || a.ScheduleDifference != 100_00 {
		t.Fatalf("unscheduled prepayment: reconciled=%v account=%+v", spec.Reconciled, a)
	}
	rd, err := GetReadiness(ctx, db, 2025, time.Now())
	if g := rd.Gate(GateBalanceSpec); err != nil || g.Status != GateFail || g.Attestable {
		t.Fatalf("balance specification gate = %+v (%v)", g, err)
	}
}

func TestVATRefundPresentedAsYearEndReceivable(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	if _, err := invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Supplier Oy", Date: "2025-12-10", DueDate: "2025-12-24", VATTreatment: "domestic",
		Lines: []invoicing.PurchaseLineInput{{Description: "Services", AccountID: accountID(t, db, "6100"),
			QtyMilli: 1000, UnitPriceCents: 392_157, VATRateBP: 2550}},
	}); err != nil {
		t.Fatal(err)
	}
	p, err := vat.ParsePeriod(ctx, db, "2025-Q4")
	if err != nil {
		t.Fatal(err)
	}
	r, err := vat.ComputeReturn(ctx, db, p, time.Now())
	if err != nil || r.NetPayableCents != -100_000 {
		t.Fatalf("refund = %d (%v)", r.NetPayableCents, err)
	}
	if _, confirmErr := vat.ConfirmReturn(ctx, db, p, admin, r.InputDigest); confirmErr != nil {
		t.Fatal(confirmErr)
	}
	bs, err := PMABalanceSheet(ctx, db, "2025-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if !bs.Balanced || bs.TotalAssetsCents != 100_000 || bs.TotalLiabilitiesCents != 492_157 ||
		!slices.ContainsFunc(bs.AssetLines, func(line PMALine) bool {
			return line.Key == "receivables" && slices.ContainsFunc(line.Accounts, func(a PMAAccountAmount) bool {
				return a.Code == "2960" && a.AmountCents == 100_000
			})
		}) {
		t.Fatalf("unexpected PMA presentation: %+v", bs)
	}
	spec := loadSpec(t, db, 2025)
	if a := findSpecAccount(t, spec, "2960"); a.StatementCents != 100_000 || a.StatementDifference != 0 ||
		spec.AssetDifferenceCents != 0 || spec.EquityLiabDifferenceCents != 0 {
		t.Fatalf("specification does not tie to reclassified settlement balance: %+v", a)
	}
}

func TestBalanceSpecificationHistoricalItemsAndControls(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	id, err := invoicing.CreateSalesDraft(ctx, db, invoicing.SalesInvoiceInput{
		ContactID: &testCustomerID, CustomerName: "Private customer", Date: "2025-10-15", DueDate: "2025-11-30",
		Lines: []invoicing.SalesLineInput{{Description: "Work", QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = invoicing.FinaliseSalesInvoice(ctx, db, id, nil); err != nil {
		t.Fatal(err)
	}
	invoice, err := invoicing.GetSalesInvoice(ctx, db, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, creditErr := invoicing.IssueCreditNote(ctx, db, id, invoicing.CreditNoteInput{
		Date: "2025-11-01", Reason: "Price adjustment", Scope: "partial",
		Lines: []invoicing.CreditNoteLineInput{{InvoiceLineID: invoice.Lines[0].ID, GrossCents: 2550}},
	}, nil); creditErr != nil {
		t.Fatal(creditErr)
	}
	purchase, err := invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Private supplier", InvoiceRef: "AP-1", Date: "2025-11-25", DueDate: "2025-12-31",
		Lines: []invoicing.PurchaseLineInput{{Description: "Hosting", AccountID: accountID(t, db, "6100"),
			QtyMilli: 1000, UnitPriceCents: 5000, VATRateBP: 2550}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pay := func(direction, date string, invoiceID, amount int64) invoicing.Allocation {
		t.Helper()
		p, payErr := invoicing.RecordManualPayment(ctx, db, invoicing.AllocationInput{
			Direction: direction, Date: date, Invoices: []invoicing.AllocationInvoice{{InvoiceID: invoiceID, AmountCents: amount}},
		}, nil)
		if payErr != nil {
			t.Fatal(payErr)
		}
		return p
	}
	pay("sales", "2025-11-21", id, 1000)
	p := pay("purchase", "2025-12-01", purchase, 2000)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, undoErr := invoicing.UndoAllocationTx(ctx, tx, p.ID, "2025-12-02", nil, "Wrong account"); undoErr != nil {
		t.Fatal(undoErr)
	}
	if commitErr := tx.Commit(); commitErr != nil {
		t.Fatal(commitErr)
	}
	period, err := vat.ParsePeriod(ctx, db, "2025-Q4")
	if err != nil {
		t.Fatal(err)
	}
	ret, err := vat.ComputeReturn(ctx, db, period, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	admin := attestor(t, db, nil)
	snapshot, err := vat.ConfirmReturn(ctx, db, period, admin, ret.InputDigest)
	if err != nil {
		t.Fatal(err)
	}
	if _, submitErr := vat.SubmitReturn(ctx, db, nil, vat.SubmissionInput{Period: "2025-Q4", Channel: vat.ChannelOmaVero,
		SubmittedOn: "2026-02-02", VeroReference: "VAT-2025-Q4", UserID: admin}); submitErr != nil {
		t.Fatal(submitErr)
	}

	s := loadSpec(t, db, 2025)
	bs, err := PMABalanceSheet(ctx, db, "2025-12-31")
	if err != nil || !s.Reconciled || s.AssetsCents != bs.TotalAssetsCents || s.EquityLiabilitiesCents != bs.TotalEquityAndLiabilities || s.UnclosedProfitCents == 0 {
		t.Fatalf("balance sheet tie: %+v, %v", s, err)
	}
	ar, ap := findSpecAccount(t, s, "1700"), findSpecAccount(t, s, "2800")
	if ar.ClosingCents != 9000 || ap.ClosingCents != 6275 || s.AR.TotalCents != ar.ClosingCents || s.AP.TotalCents != ap.ClosingCents ||
		len(s.AR.Items) != 1 || len(s.AP.Items) != 1 || s.AR.Items[0].Bucket != "31_60" || s.AP.Items[0].Bucket != "not_due" {
		t.Fatalf("item controls: %+v / %+v", s.AR, s.AP)
	}
	if len(s.AR.Items[0].History) != 3 || s.AR.Items[0].History[1].Kind != "credit" || s.AR.Items[0].History[2].Cents != -1000 ||
		len(s.AP.Items[0].History) != 3 || s.AP.Items[0].History[2].Kind != "payment_reversal" || s.AP.Items[0].History[2].Cents != 2000 {
		t.Fatalf("history: %+v / %+v", s.AR.Items, s.AP.Items)
	}
	if !slices.ContainsFunc(s.VAT, func(m BalanceSpecVATMovement) bool {
		return m.EntryID == snapshot.TransferEntryID && slices.ContainsFunc(m.Returns, func(r BalanceSpecVATReturn) bool {
			return r.ID == snapshot.ID && r.SubmissionRef == "VAT-2025-Q4"
		})
	}) || !slices.ContainsFunc(s.VAT, func(m BalanceSpecVATMovement) bool {
		return m.EntryID == derefID(invoice.JournalEntryID) && len(m.Returns) == 1 && m.Returns[0].ID == snapshot.ID
	}) {
		t.Fatalf("missing VAT return links: %+v", s.VAT)
	}
	tb, err := BuildTrialBalance(ctx, db, s.ToDate)
	if err != nil {
		t.Fatal(err)
	}
	company, err := invoicing.LoadCompanyProfile(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bs.AssetLines {
		for i, a := range line.Accounts {
			if a.Code == "1700" {
				line.Accounts[i].AmountCents++
			}
		}
	}
	bs.TotalAssetsCents++
	bs.TotalEquityAndLiabilities++
	mismatch, err := buildBalanceSpecification(ctx, db, company, s.Year, s.FromDate, s.ToDate, tb, bs)
	if err != nil || mismatch.Reconciled || mismatch.AssetDifferenceCents != -1 ||
		findSpecAccount(t, mismatch, "1700").StatementDifference != -1 {
		t.Fatalf("statement-only difference concealed: %+v, %v", mismatch, err)
	}

	pay("sales", "2026-01-05", id, 9000)
	pay("purchase", "2026-01-05", purchase, 6275)
	after := loadSpec(t, db, 2025)
	if !reflect.DeepEqual(s, after) {
		t.Fatalf("later payment changed the cutoff report: %+v / %+v", s, after)
	}

	// A balanced, orphan cent on the control changes neither the TB nor PMA
	// balance check; the specification must still reject it.
	if _, injectErr := db.Exec(`INSERT INTO journal_entries(id,number,date,period,description,created_at)
		VALUES(1000,1000,'2025-12-31','2025-12','Injected orphan cent','2025-12-31');
		INSERT INTO postings(entry_id,account_id,debit_cents,credit_cents)
		SELECT 1000,id,1,0 FROM accounts WHERE code='1700' UNION ALL
		SELECT 1000,id,0,1 FROM accounts WHERE code='2080'`); injectErr != nil {
		t.Fatal(injectErr)
	}
	diff := loadSpec(t, db, 2025)
	if diff.Reconciled || !diff.BooksBalanced || diff.AR.DifferenceCents != 1 || findSpecAccount(t, diff, "1700").TrialDifference != 0 {
		t.Fatalf("unreconciled cent concealed: %+v", diff)
	}
	if _, closeErr := PostYearEndClosing(ctx, db, 2025, admin); closeErr != nil {
		t.Fatal(closeErr)
	}
	if got := failing(t, LockYear(ctx, db, 2025, admin, SealInput{})); !slices.Contains(got, GateBalanceSpec) {
		t.Fatalf("specification did not block seal: %v", got)
	}
	if attestErr := AttestGate(ctx, db, 2025, GateBalanceSpec, "ignore cent", admin); !errors.Is(attestErr, ErrGateNotAttestable) {
		t.Fatalf("specification allowed override: %v", attestErr)
	}
}

func TestBalanceSpecificationSealedPriorAndOpeningMismatch(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	if _, err := db.Exec(`UPDATE company SET fy_start_month=4,vat_registered=0`); err != nil {
		t.Fatal(err)
	}
	admin := attestor(t, db, nil)
	_, _ = schedulePosting(t, db, admin, "2025-03-31", "1910", "2010", 10000)
	in := readySeal(t, db, 2024, admin, SealInput{DormantAttestation: "No P&L movements in the year"})
	if err := LockYear(ctx, db, 2024, admin, in); err != nil {
		t.Fatal(err)
	}
	_, _ = schedulePosting(t, db, admin, "2025-04-01", "1910", "2010", 2500)
	s := loadSpec(t, db, 2025)
	a := findSpecAccount(t, s, "1910")
	if !s.Reconciled || !s.CompareOpening || s.PriorSource != ComparativesSealedVersion || s.PriorDate != "2025-03-31" ||
		a.OpeningCents != 10000 || a.PriorClosingCents != 10000 || a.ClosingCents != 12500 || len(a.Movements) != 1 ||
		!slices.Equal(a.Movements[0].Counterparts, []string{"2010"}) {
		t.Fatalf("non-calendar roll-forward: %+v / %+v", s, a)
	}
	if _, err := db.Exec(`INSERT INTO journal_entries(id,number,date,period,description,created_at)
		VALUES(1000,1000,'2025-03-31','2025-03','Injected backdated cent','2025-04-02');
		INSERT INTO postings(entry_id,account_id,debit_cents,credit_cents)
		SELECT 1000,id,1,0 FROM accounts WHERE code='1910' UNION ALL
		SELECT 1000,id,0,1 FROM accounts WHERE code='2010'`); err != nil {
		t.Fatal(err)
	}
	s = loadSpec(t, db, 2025)
	if a = findSpecAccount(t, s, "1910"); s.Reconciled || a.OpeningCents != 10001 || a.PriorClosingCents != 10000 ||
		a.OpeningDifference != 1 || a.TrialDifference != 0 || a.StatementDifference != 0 {
		t.Fatalf("opening difference concealed: %+v / %+v", s, a)
	}
	frozen := loadSpec(t, db, 2024)
	if frozen.StatementVersion != 1 || findSpecAccount(t, frozen, "1910").ClosingCents != 10000 {
		t.Fatalf("sealed attachment changed: %+v", frozen)
	}
}

func TestBalanceSpecificationAgeBoundaries(t *testing.T) {
	asOf := time.Date(2024, time.March, 31, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		days int
		want string
	}{{-1, "not_due"}, {0, "not_due"}, {1, "1_30"}, {30, "1_30"}, {31, "31_60"},
		{60, "31_60"}, {61, "61_90"}, {90, "61_90"}, {91, "over_90"}} {
		due := asOf.AddDate(0, 0, -tc.days).Format(time.DateOnly)
		if got := specBuckets[ageBucket(asOf, due)]; got != tc.want {
			t.Errorf("%d days overdue: got %s, want %s", tc.days, got, tc.want)
		}
	}
	if got := specBuckets[ageBucket(asOf, "")]; got != "unknown" {
		t.Errorf("missing due date was classified as %s", got)
	}
}
