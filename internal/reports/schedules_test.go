package reports

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func scheduleAdmin(t *testing.T, db *sql.DB) *int64 {
	t.Helper()
	id, err := auth.CreateUser(t.Context(), db, "admin@example.com", "Admin", "a long test password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	return &id
}

func schedulePosting(t *testing.T, db *sql.DB, actor *int64, date, debit, credit string, cents int64) (int64, int64) {
	t.Helper()
	debitID, creditID := accountID(t, db, debit), accountID(t, db, credit)
	entry, err := ledger.CreateEntry(t.Context(), db, ledger.EntryInput{Date: date, Description: "Documented transaction",
		CreatedBy: actor, SupportReference: "Evidence 123", Lines: []ledger.PostingInput{
			{AccountID: debitID, DebitCents: cents}, {AccountID: creditID, CreditCents: cents},
		}})
	if err != nil {
		t.Fatal(err)
	}
	var posting int64
	if err := db.QueryRow(`SELECT id FROM postings WHERE entry_id=? AND account_id=?`, entry, debitID).Scan(&posting); err != nil {
		t.Fatal(err)
	}
	return entry, posting
}

func wantMovement(t *testing.T, db *sql.DB, entry int64, date, account string, signed int64) {
	t.Helper()
	var gotDate string
	var cents int64
	err := db.QueryRow(`SELECT j.date,SUM(p.debit_cents-p.credit_cents) FROM journal_entries j
		JOIN postings p ON p.entry_id=j.id JOIN accounts a ON a.id=p.account_id WHERE j.id=? AND a.code=? GROUP BY j.id`,
		entry, account).Scan(&gotDate, &cents)
	if err != nil || gotDate != date || cents != signed {
		t.Fatalf("entry %d account %s: got %s/%d (%v), want %s/%d", entry, account, gotDate, cents, err, date, signed)
	}
}

func TestP16AccrualLeapYearLocksAndVAT(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	_, source := schedulePosting(t, db, admin, "2027-12-10", "6100", "1910", 12347)
	in := ledger.AccrualInput{SourceKind: ledger.SourceManual, SourceLine: source, Template: ledger.PrepaidExpense,
		StartDate: "2027-12-15", EndDate: "2028-03-10"}
	if _, err := ledger.CreateAccrual(ctx, db, in, createMember(t, db)); !errors.Is(err, ledger.ErrAdminRequired) {
		t.Fatalf("member created a schedule: %v", err)
	}
	bad := in
	bad.Template = ledger.DeferredIncome
	if _, err := ledger.CreateAccrual(ctx, db, bad, admin); !errors.Is(err, ledger.ErrAccountRole) {
		t.Fatalf("wrong template/account: %v", err)
	}
	id, err := ledger.CreateAccrual(ctx, db, in, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, createErr := ledger.CreateAccrual(ctx, db, in, admin); !errors.Is(createErr, ledger.ErrAccrualSource) {
		t.Fatalf("duplicated source: %v", createErr)
	}
	rd, err := GetReadiness(ctx, db, 2027, time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || rd.Gate(GateAccruals).Attestable || rd.Gate(GateAccruals).Passed {
		t.Fatalf("unposted December is not a hard gate: %+v %v", rd.Gate(GateAccruals), err)
	}
	if _, closeErr := PostYearEndClosing(ctx, db, 2027, admin); !errors.Is(closeErr, ErrYearSchedulesPending) {
		t.Fatalf("closing allowed before due December accrual: %v", closeErr)
	}
	if lockErr := ledger.LockPeriodManual(ctx, db, "2028-02", admin, "month closed"); lockErr != nil {
		t.Fatal(lockErr)
	}
	out, err := ledger.RunAccrual(ctx, db, id, "2028-03-31", admin)
	if err != nil || len(out.Posted) != 3 || len(out.Skipped) != 1 || out.Skipped[0].Date != "2028-02-29" || !out.Skipped[0].Has(ledger.LockManual) {
		t.Fatalf("locked run: %+v %v", out, err)
	}
	bs, err := PMABalanceSheet(ctx, db, "2027-12-31")
	if err != nil || bs.ScheduleBalances == nil || bs.ScheduleBalances.PrepaidExpenseCents != 9934 {
		t.Fatalf("prepaid at year end: %+v %v", bs.ScheduleBalances, err)
	}
	if unlockErr := ledger.UnlockPeriod(ctx, db, "2028-02", admin, "open for review"); unlockErr != nil {
		t.Fatal(unlockErr)
	}
	out, err = ledger.RunAccrual(ctx, db, id, "2028-03-31", admin)
	if err != nil || len(out.Posted) != 1 || out.Posted[0].EndDate != "2028-02-29" {
		t.Fatalf("unlocked retry: %+v %v", out, err)
	}
	out, err = ledger.RunAccrual(ctx, db, id, "2028-03-31", admin)
	if err != nil || len(out.Posted)+len(out.Skipped) != 0 {
		t.Fatalf("idempotent run: %+v %v", out, err)
	}
	schedules, err := ledger.ListAccruals(ctx, db, id, "", "")
	if err != nil || len(schedules) != 1 || len(schedules[0].Periods) != 4 {
		t.Fatalf("workpaper: %+v %v", schedules, err)
	}
	wantMovement(t, db, schedules[0].InitialEntry, "2027-12-10", "1980", 12347)
	for i, want := range []struct {
		date  string
		cents int64
	}{{"2027-12-31", 2413}, {"2028-01-31", 4399}, {"2028-02-29", 4116}, {"2028-03-10", 1419}} {
		p := schedules[0].Periods[i]
		if p.EntryID == nil || p.Cents != want.cents || p.EndDate != want.date {
			t.Fatalf("period %d: %+v, want %+v", i, p, want)
		}
		wantMovement(t, db, *p.EntryID, want.date, "1980", -want.cents)
		wantMovement(t, db, *p.EntryID, want.date, "6100", want.cents)
	}
	rd, err = GetReadiness(ctx, db, 2027, time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || !rd.Gate(GateAccruals).Attestable {
		t.Fatalf("posted periods did not clear the hard gate: %+v %v", rd.Gate(GateAccruals), err)
	}
}

func TestP16LatePurchaseCustomPeriodsAndCancellation(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	halfDeductible := 5000
	invoice, err := invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Late Oy", Date: "2028-02-10", DueDate: "2028-02-28", VATTreatment: "domestic",
		Lines: []invoicing.PurchaseLineInput{{Description: "Late expense", AccountID: accountID(t, db, "6100"),
			QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550, DeductiblePctBP: &halfDeductible}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var source int64
	if scanErr := db.QueryRow(`SELECT id FROM purchase_invoice_lines WHERE invoice_id=?`, invoice).Scan(&source); scanErr != nil {
		t.Fatal(scanErr)
	}
	id, err := ledger.CreateAccrual(ctx, db, ledger.AccrualInput{SourceKind: ledger.SourcePurchaseInvoice, SourceLine: source,
		Template: ledger.LateExpense, StartDate: "2027-12-15", PeriodEnds: []string{"2027-12-31", "2028-01-15"}}, admin)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ledger.RunAccrual(ctx, db, id, "2027-12-31", admin)
	if err != nil || len(out.Posted) != 1 || out.Posted[0].Cents != 5990 {
		t.Fatalf("custom accrual including nonrecoverable VAT: %+v %v", out, err)
	}
	posted := *out.Posted[0].EntryID
	wantMovement(t, db, posted, "2027-12-31", "2980", -5990)
	wantMovement(t, db, posted, "2027-12-31", "6100", 5990)
	cleared, err := ledger.CancelAccrual(ctx, db, id, "2028-02-11", "Service terminated", admin)
	if err != nil {
		t.Fatal(err)
	}
	wantMovement(t, db, cleared, "2028-02-11", "2980", -5285)
	out, err = ledger.RunAccrual(ctx, db, id, "2028-03-31", admin)
	if err != nil || len(out.Posted) != 0 {
		t.Fatalf("cancelled periods posted: %+v %v", out, err)
	}
	schedules, err := ledger.ListAccruals(ctx, db, id, "", "")
	if err != nil || len(schedules) != 1 || *schedules[0].Periods[0].EntryID != posted || schedules[0].Periods[1].EntryID != nil ||
		schedules[0].CancelReason != "Service terminated" {
		t.Fatalf("cancel modified historical periods: %+v %v", schedules, err)
	}
	if count, pendingErr := pendingAccruals(ctx, db, "2028-01-31"); pendingErr != nil || count != 0 {
		t.Fatalf("cancelled periods still block readiness: %d %v", count, pendingErr)
	}
	wantMovement(t, db, schedules[0].InitialEntry, "2028-02-10", "2980", 11275)
	spec := loadSpec(t, db, 2027)
	if len(spec.Accruals) != 1 || spec.Accruals[0].ClosingCents != 5990 || spec.Accruals[0].InitialEntry != 0 ||
		spec.Accruals[0].CancelEntry != nil || findSpecAccount(t, spec, "2980").ScheduleDifference != 0 {
		t.Fatalf("late accrual at year end: %+v", spec.Accruals)
	}
	var vatEvents, cancellationAudits int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM tax_events WHERE source_type='purchase_invoice'),
		(SELECT COUNT(*) FROM audit_log WHERE action='accrual_cancelled' AND entity_id=? AND user_id=?)`, id, *admin).
		Scan(&vatEvents, &cancellationAudits); err != nil || vatEvents != 1 || cancellationAudits != 1 {
		t.Fatalf("tax events=%d cancellation audits=%d: %v", vatEvents, cancellationAudits, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM tax_events t JOIN journal_entries j ON j.id=t.journal_entry_id WHERE j.source_type=?`,
		ledger.SourceAccrual).Scan(&vatEvents); err != nil || vatEvents != 0 {
		t.Fatalf("duplicated VAT on accrual: %d %v", vatEvents, err)
	}
}

func TestP16DepreciationFrozenAndDisposal(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	_, costPosting := schedulePosting(t, db, admin, "2024-07-01", "1250", "1910", 120001)
	_, lossPosting := schedulePosting(t, db, admin, "2024-01-01", "1250", "1910", 24000)
	in := AssetInput{Name: "Laptop", Category: "IT", Method: AssetStraightLine, AcquiredDate: "2024-07-01", CostCents: 120001,
		SalvageCents: 20001, UsefulLifeYears: 4, AccountID: accountID(t, db, "1250"), AcquisitionPostingID: costPosting}
	bad := in
	bad.AccumulatedAccountID = accountID(t, db, "1918")
	if _, err := CreateAsset(ctx, db, bad, admin); !errors.Is(err, ledger.ErrAccountRole) {
		t.Fatalf("VAT contra accepted: %v", err)
	}
	id, err := CreateAsset(ctx, db, in, admin)
	if err != nil {
		t.Fatal(err)
	}
	lossID, err := CreateAsset(ctx, db, AssetInput{Name: "Retired laptop", AcquiredDate: "2024-01-01", CostCents: 24000, SalvageCents: 6000,
		UsefulLifeYears: 4, AccountID: in.AccountID, AcquisitionPostingID: lossPosting}, admin)
	if err != nil {
		t.Fatal(err)
	}
	n, err := PostYearEndDepreciation(ctx, db, 2024, admin)
	if err != nil || n != 2 {
		t.Fatalf("annual batch: %d %v", n, err)
	}
	var entries, lines int
	if scanErr := db.QueryRow(`SELECT COUNT(*), (SELECT COUNT(*) FROM postings p JOIN journal_entries j ON j.id=p.entry_id
		WHERE j.source_type='depreciation') FROM journal_entries WHERE source_type='depreciation'`).Scan(&entries, &lines); scanErr != nil || entries != 1 || lines != 4 {
		t.Fatalf("want one entry, four lines: %d/%d %v", entries, lines, scanErr)
	}
	bad = in
	bad.SalvageCents++
	if updateErr := UpdateAsset(ctx, db, id, bad, admin); !errors.Is(updateErr, ErrAssetHasDepreciations) {
		t.Fatalf("changed posted residual: %v", updateErr)
	}
	bad = in
	bad.AcquisitionPostingID = 0
	if _, createErr := CreateAsset(ctx, db, bad, admin); !errors.Is(createErr, ledger.ErrAssetYearFrozen) {
		t.Fatalf("added cost to a frozen year: %v", createErr)
	}
	if count, postErr := PostYearEndDepreciation(ctx, db, 2024, admin); count != 0 || postErr != nil {
		t.Fatalf("annual retry: %d %v", count, postErr)
	}
	bs, err := PMABalanceSheet(ctx, db, "2024-12-31")
	if err != nil || bs.ScheduleBalances == nil || *bs.ScheduleBalances != (ScheduleBalances{FixedGrossCents: 144001,
		FixedAccumulatedCents: 17000, FixedNetCents: 127001}) {
		t.Fatalf("fixed asset report: %+v %v", bs.ScheduleBalances, err)
	}
	out, err := DisposeAsset(ctx, db, DisposalInput{AssetID: lossID, Date: "2025-07-15", Reference: "Scrapped"}, admin)
	if err != nil || out.GainLossCents != -16875 || out.CarryingCents != 16875 {
		t.Fatalf("disposal after prorated depreciation: %+v %v", out, err)
	}
	wantMovement(t, db, out.JournalEntryID, "2025-07-15", "8000", 2625)
	wantMovement(t, db, out.JournalEntryID, "2025-07-15", "6000", 16875)
	wantMovement(t, db, out.JournalEntryID, "2025-07-15", "1250", -24000)
	wantMovement(t, db, out.JournalEntryID, "2025-07-15", "1259", 4500)
	spec := loadSpec(t, db, 2024)
	if len(spec.FixedAssets) != 2 || spec.FixedAssets[0].DisposedDate != "" || spec.FixedAssets[0].DisposalEntry != 0 ||
		findSpecAccount(t, spec, "1250").ScheduleDifference != 0 || findSpecAccount(t, spec, "1259").ScheduleDifference != 0 {
		t.Fatalf("historical asset carried amounts: %+v", spec.FixedAssets)
	}
	for year := 2025; year <= 2028; year++ {
		if count, postErr := PostYearEndDepreciation(ctx, db, year, admin); count != 1 || postErr != nil {
			t.Fatalf("FY %d: %d %v", year, count, postErr)
		}
	}
	rows, err := db.Query(`SELECT amount_cents FROM asset_depreciations WHERE asset_id=? ORDER BY fy_year`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var annual []int64
	for rows.Next() {
		var cents int64
		if scanErr := rows.Scan(&cents); scanErr != nil {
			t.Fatal(scanErr)
		}
		annual = append(annual, cents)
	}
	if rowsErr := rows.Err(); rowsErr != nil || !slices.Equal(annual, []int64{12500, 25000, 25000, 25000, 12500}) {
		t.Fatalf("straight-line schedule %v: %v", annual, rowsErr)
	}
	rows.Close()
	sale, err := invoicing.CreateSalesDraft(ctx, db, invoicing.SalesInvoiceInput{ContactID: &testCustomerID,
		CustomerName: "Asiakas Oy", Date: "2029-01-01", DueDate: "2029-01-31", VATTreatment: "domestic",
		Lines: []invoicing.SalesLineInput{{Description: "Used laptop", QtyMilli: 1000, UnitPriceCents: 25000, VATRateBP: 2550}}}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, issueErr := invoicing.FinaliseSalesInvoice(ctx, db, sale, admin); issueErr != nil {
		t.Fatal(issueErr)
	}
	var proceedsPosting int64
	if scanErr := db.QueryRow(`SELECT p.id FROM postings p JOIN sales_invoices s ON s.journal_entry_id=p.entry_id
		JOIN accounts a ON a.id=p.account_id WHERE s.id=? AND a.code='4000'`, sale).Scan(&proceedsPosting); scanErr != nil {
		t.Fatal(scanErr)
	}
	out, err = DisposeAsset(ctx, db, DisposalInput{AssetID: id, Date: "2029-01-01", ProceedsCents: 25000,
		ProceedsPostingID: proceedsPosting, Reference: "Asset sale invoice"}, admin)
	if err != nil || out.CarryingCents != 20001 || out.GainLossCents != 4999 {
		t.Fatalf("residual and gain: %+v %v (asset %d)", out, err, id)
	}
	wantMovement(t, db, out.JournalEntryID, "2029-01-01", "4900", -4999)
	wantMovement(t, db, out.JournalEntryID, "2029-01-01", "4000", 25000)
	wantMovement(t, db, out.JournalEntryID, "2029-01-01", "1259", 100000)
	if scanErr := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='asset_disposed' AND entity_id=? AND detail LIKE ?`,
		id, fmt.Sprintf("Entry %d,%%", out.JournalEntryID)).Scan(&entries); scanErr != nil || entries != 1 {
		t.Fatalf("disposal audit: %d %v", entries, scanErr)
	}
	if scanErr := db.QueryRow(`SELECT COUNT(*) FROM tax_events WHERE journal_entry_id=?`, out.JournalEntryID).Scan(&entries); scanErr != nil || entries != 0 {
		t.Fatalf("disposal duplicated VAT: %d tax events (%v)", entries, scanErr)
	}
}
