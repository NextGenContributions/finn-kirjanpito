package reports

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

func TestAssetCRUDAndDepreciationIdempotency(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupReportsDB(t)
	admin := scheduleAdmin(t, sqlDB)

	acc1250 := accountID(t, sqlDB, "1250")
	acc8000 := accountID(t, sqlDB, "8000")

	// Create laptop acquired 2026-07-01 (6 months in 2026): cost €2,400, salvage €0, life 4 years -> annual €600, 2026 = €300.
	assetID, err := CreateAsset(ctx, sqlDB, AssetInput{
		Name:                  "Workstation",
		AcquiredDate:          "2026-07-01",
		CostCents:             240000,
		SalvageCents:          0,
		UsefulLifeYears:       4,
		AccountID:             acc1250,
		DepreciationAccountID: acc8000,
	}, admin)
	if err != nil {
		t.Fatalf("CreateAsset: %v", err)
	}

	// Update name before depreciation succeeds.
	if updErr := UpdateAsset(ctx, sqlDB, assetID, AssetInput{
		Name:                  "Workstation Pro",
		AcquiredDate:          "2026-07-01",
		CostCents:             240000,
		SalvageCents:          0,
		UsefulLifeYears:       4,
		AccountID:             acc1250,
		DepreciationAccountID: acc8000,
	}, admin); updErr != nil {
		t.Fatalf("UpdateAsset: %v", updErr)
	}

	// Create and delete a temporary asset.
	tmpID, err := CreateAsset(ctx, sqlDB, AssetInput{
		Name:            "Temp item",
		AcquiredDate:    "2026-01-01",
		CostCents:       10000,
		UsefulLifeYears: 2,
		AccountID:       acc1250,
	}, admin)
	if err != nil {
		t.Fatalf("CreateAsset tmp: %v", err)
	}
	if delErr := DeleteAsset(ctx, sqlDB, tmpID, admin); delErr != nil {
		t.Fatalf("DeleteAsset tmp: %v", delErr)
	}

	// Post depreciation for 2026 -> 1 entry created for €300.00 (Dr 8000 / Cr 1259).
	posted, err := PostYearEndDepreciation(ctx, sqlDB, 2026, admin)
	if err != nil || posted != 1 {
		t.Fatalf("PostYearEndDepreciation first = %d, err=%v", posted, err)
	}

	// Idempotent second call for 2026 posts 0 new entries!
	posted2, err := PostYearEndDepreciation(ctx, sqlDB, 2026, admin)
	if err != nil || posted2 != 0 {
		t.Fatalf("PostYearEndDepreciation second = %d, err=%v", posted2, err)
	}

	// Deleting asset with posted depreciation is refused.
	if err := DeleteAsset(ctx, sqlDB, assetID, admin); !errors.Is(err, ErrAssetHasDepreciations) {
		t.Fatalf("DeleteAsset after dep err = %v, want ErrAssetHasDepreciations", err)
	}

	// Check ledger balances: 8000 has +300.00 debit, 1259 has +300.00 credit.
	var dep8000, cr1259 int64
	_ = sqlDB.QueryRow(`SELECT COALESCE(SUM(p.debit_cents - p.credit_cents), 0) FROM postings p WHERE p.account_id = ?`, acc8000).Scan(&dep8000)
	_ = sqlDB.QueryRow(`SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0) FROM postings p WHERE p.account_id = ?`, accountID(t, sqlDB, "1259")).Scan(&cr1259)
	if dep8000 != 30000 || cr1259 != 30000 {
		t.Fatalf("dep8000=%d cr1259=%d, want 30000", dep8000, cr1259)
	}
}

func TestClosingEntryMultiYearAndYearLock(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupReportsDB(t)

	acc1910 := accountID(t, sqlDB, "1910")
	acc4000 := accountID(t, sqlDB, "4000")
	acc6100 := accountID(t, sqlDB, "6100")
	acc2080 := accountID(t, sqlDB, "2080")
	acc2090 := accountID(t, sqlDB, "2090")

	// Year 2025: +€1,000 sales, -€300 expense => €700 profit.
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2025-05-10",
		Description:      "2025 sales",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 100000},
			{AccountID: acc4000, CreditCents: 100000},
		},
	}); err != nil {
		t.Fatalf("2025 sales: %v", err)
	}
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2025-06-10",
		Description:      "2025 expense",
		Lines: []ledger.PostingInput{
			{AccountID: acc6100, DebitCents: 30000},
			{AccountID: acc1910, CreditCents: 30000},
		},
	}); err != nil {
		t.Fatalf("2025 expense: %v", err)
	}

	// Close 2025 -> 2090 = 70000, 2080 = 0, P&L = 0.
	admin := scheduleAdmin(t, sqlDB)
	closingID, err := PostYearEndClosing(ctx, sqlDB, 2025, admin)
	if err != nil {
		t.Fatalf("close 2025: %v", err)
	}
	if again, postYearEndClosingErr := PostYearEndClosing(ctx, sqlDB, 2025, admin); postYearEndClosingErr != nil || again != closingID {
		t.Fatalf("repeated close 2025 = %d, %v; want idempotent %d", again, postYearEndClosingErr, closingID)
	}

	// Seal 2025 -> all 12 months locked; posting into 2025-08 fails with ErrPeriodLocked.
	if lockYearErr := LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{})); lockYearErr != nil {
		t.Fatalf("LockYear 2025: %v", lockYearErr)
	}
	if _, createEntryErr := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2025-08-01",
		Description:      "Late entry in locked year",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 100},
			{AccountID: acc4000, CreditCents: 100},
		},
	}); !errors.Is(createEntryErr, ledger.ErrPeriodLocked) {
		t.Fatalf("post into locked year createEntryErr = %v, want ErrPeriodLocked", createEntryErr)
	}

	// Year 2026: +€500 sales, -€100 expense => €400 profit.
	if _, createEntryErr := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-03-10",
		Description:      "2026 sales",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 50000},
			{AccountID: acc4000, CreditCents: 50000},
		},
	}); createEntryErr != nil {
		t.Fatalf("2026 sales: %v", createEntryErr)
	}
	if _, createEntryErr := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-04-10",
		Description:      "2026 expense",
		Lines: []ledger.PostingInput{
			{AccountID: acc6100, DebitCents: 10000},
			{AccountID: acc1910, CreditCents: 10000},
		},
	}); createEntryErr != nil {
		t.Fatalf("2026 expense: %v", createEntryErr)
	}

	// Close 2026 -> prior 2090 (€700) carried to 2080, current 2026 profit (€400) in 2090, all P&L zeroed!
	if _, postYearEndClosingErr := PostYearEndClosing(ctx, sqlDB, 2026, admin); postYearEndClosingErr != nil {
		t.Fatalf("close 2026: %v", postYearEndClosingErr)
	}

	var bal2080, bal2090, balPL int64
	_ = sqlDB.QueryRow(`SELECT COALESCE(SUM(credit_cents - debit_cents), 0) FROM postings WHERE account_id = ?`, acc2080).Scan(&bal2080)
	_ = sqlDB.QueryRow(`SELECT COALESCE(SUM(credit_cents - debit_cents), 0) FROM postings WHERE account_id = ?`, acc2090).Scan(&bal2090)
	_ = sqlDB.QueryRow(`
		SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0)
		FROM postings p JOIN accounts a ON a.id = p.account_id
		WHERE a.type IN ('income', 'expense')
	`).Scan(&balPL)
	if bal2080 != 70000 || bal2090 != 40000 || balPL != 0 {
		t.Fatalf("unexpected closing balances: 2080=%d 2090=%d PL=%d (want 70000, 40000, 0)", bal2080, bal2090, balPL)
	}

	// Save notes & check GetYearEndStatus.
	if saveYearEndNotesErr := SaveYearEndNotes(ctx, sqlDB, YearEndNotes{
		Year:                 2026,
		AccountingPrinciples: "PMA straight-line",
		Commitments:          "Office lease €500/mo",
		RelatedPartyNotes:    "None",
		AuditorNote:          "No auditor required",
		EmployeeAvg:          1,
	}, nil); saveYearEndNotesErr != nil {
		t.Fatalf("SaveYearEndNotes: %v", saveYearEndNotesErr)
	}

	st, err := GetYearEndStatus(ctx, sqlDB, 2026)
	if err != nil {
		t.Fatalf("GetYearEndStatus: %v", err)
	}
	if !st.ClosingDone || !st.NotesSaved || st.YearLocked {
		t.Fatalf("unexpected year-end status: %+v", st)
	}
	if st.Due6B != "2027-04-30" || st.DuePRH != "2027-08-31" {
		t.Fatalf("unexpected deadlines: 6B=%s PRH=%s", st.Due6B, st.DuePRH)
	}
}

// setupLockTrace books the December trace of the parity design (§2 trace 3):
// a VAT sale in November 2025 and an asset to depreciate at year end.
func setupLockTrace(t *testing.T) (*sql.DB, *int64) {
	t.Helper()
	ctx := context.Background()
	sqlDB := setupReportsDB(t)
	adminID, err := auth.CreateUser(ctx, sqlDB, "admin@example.com", "Admin", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	admin := &adminID
	invID, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{
		ContactID: &testCustomerID, CustomerName: "Asiakas Oy", Date: "2025-11-10", DueDate: "2025-11-24", VATTreatment: "domestic",
		Lines: []invoicing.SalesLineInput{{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 100000, VATRateBP: 2550}},
	}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoicing.FinaliseSalesInvoice(ctx, sqlDB, invID, admin); err != nil {
		t.Fatal(err)
	}
	_, acquisition := schedulePosting(t, sqlDB, admin, "2025-01-01", "1250", "1910", 240000)
	if _, err := CreateAsset(ctx, sqlDB, AssetInput{
		Name: "Laptop", AcquiredDate: "2025-01-01", CostCents: 240000, UsefulLifeYears: 4,
		AccountID: accountID(t, sqlDB, "1250"), DepreciationAccountID: accountID(t, sqlDB, "8000"),
		AcquisitionPostingID: acquisition,
	}, admin); err != nil {
		t.Fatal(err)
	}
	return sqlDB, admin
}

func createMember(t *testing.T, sqlDB *sql.DB) *int64 {
	t.Helper()
	id, err := auth.CreateUser(context.Background(), sqlDB, "member@example.com", "Member", "sufficiently long password", "member")
	if err != nil {
		t.Fatal(err)
	}
	return &id
}

func fileVAT(t *testing.T, sqlDB *sql.DB, code string, userID *int64) {
	t.Helper()
	s, err := vat.ComputeReturn(t.Context(), sqlDB, vat.Period{Code: code}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vat.ConfirmReturn(t.Context(), sqlDB, s.Period, userID, s.InputDigest); err != nil {
		t.Fatalf("file VAT %s: %v", code, err)
	}
}

func postLines(sqlDB *sql.DB, date string, debit, credit int64) error {
	_, err := ledger.CreateEntry(context.Background(), sqlDB, ledger.EntryInput{
		SupportReference: "Test archive #1",
		Date:             date, Description: "Adjustment " + date,
		Lines: []ledger.PostingInput{{AccountID: debit, DebitCents: 1000}, {AccountID: credit, CreditCents: 1000}},
	})
	return err
}

func wantLock(t *testing.T, err error, reason ledger.LockReason, ref string) *ledger.LockError {
	t.Helper()
	le, ok := ledger.AsLockError(err)
	if !ok || le.Primary().Reason != reason || le.Primary().Ref != ref {
		t.Fatalf("err = %v, want %s %s lock", err, reason, ref)
	}
	return le
}

func activeReasons(t *testing.T, sqlDB *sql.DB, period string) []string {
	t.Helper()
	locks, err := ledger.ActiveLocks(context.Background(), sqlDB, period)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, l := range locks {
		out = append(out, l.String())
	}
	return out
}

func wantReasons(t *testing.T, sqlDB *sql.DB, period string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := activeReasons(t, sqlDB, period); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s lock reasons = %v, want %v", period, got, want)
	}
}

func TestDecemberTraceVATFiledBeforeYearSeal(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	acc1910, acc2939, acc2960, acc6100 := accountID(t, sqlDB, "1910"), accountID(t, sqlDB, "2939"), accountID(t, sqlDB, "2960"), accountID(t, sqlDB, "6100")
	fileVAT(t, sqlDB, "2025-Q4", admin)

	// VAT-changing postings into filed December are refused and name the filing.
	wantLock(t, postLines(sqlDB, "2025-12-20", acc1910, acc2960), ledger.LockVATFiling, "2025-Q4")
	lateID, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{
		CustomerName: "Late Oy", Date: "2025-12-15", DueDate: "2025-12-29", VATTreatment: "domestic",
		Lines: []invoicing.SalesLineInput{{Description: "Late", QtyMilli: 1000, UnitPriceCents: 1000, VATRateBP: 2550}},
	}, admin)
	if err != nil {
		t.Fatal(err)
	}
	_, err = invoicing.FinaliseSalesInvoice(ctx, sqlDB, lateID, admin)
	wantLock(t, err, ledger.LockVATFiling, "2025-Q4")

	// VAT-neutral accrual, depreciation and closing are allowed before the seal.
	if postLinesErr := postLines(sqlDB, "2025-12-31", acc6100, acc2939); postLinesErr != nil {
		t.Fatalf("VAT-neutral accrual: %v", postLinesErr)
	}
	if n, postYearEndDepreciationErr := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); postYearEndDepreciationErr != nil || n != 1 {
		t.Fatalf("depreciation in VAT-filed December = %d, %v", n, postYearEndDepreciationErr)
	}
	closingID, err := PostYearEndClosing(ctx, sqlDB, 2025, admin)
	if err != nil {
		t.Fatalf("closing in VAT-filed December: %v", err)
	}
	if again, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil || again != closingID {
		t.Fatalf("repeated closing = %d, %v; want %d", again, err, closingID)
	}
	var waived int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'vat_neutral_adjustment' AND detail LIKE '%2025-Q4%'`).Scan(&waived); err != nil || waived != 3 {
		t.Fatalf("vat_neutral_adjustment audits = %d, %v; want 3", waived, err)
	}

	// The completed close refuses a later P&L posting dated before the seal.
	wantLock(t, postLines(sqlDB, "2025-06-15", acc6100, acc1910), ledger.LockClosingEntry, "2025")

	if err := LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{Note: "Board approved"})); err != nil {
		t.Fatalf("seal 2025: %v", err)
	}
	wantReasons(t, sqlDB, "2025-12", "year_close 2025", "vat_filing 2025-Q4")
	wantReasons(t, sqlDB, "2025-06", "year_close 2025")

	// After the seal nothing posts in the year.
	wantLock(t, postLines(sqlDB, "2025-12-31", acc6100, acc2939), ledger.LockYearClose, "2025")
	le := wantLock(t, postLines(sqlDB, "2025-12-31", acc1910, acc2960), ledger.LockYearClose, "2025")
	if !le.Has(ledger.LockVATFiling) {
		t.Fatalf("VAT-changing posting after seal should report both reasons: %v", le)
	}
}

func TestDecemberTraceYearSealedBeforeVATFiling(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	if _, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{})); err != nil {
		t.Fatal(err)
	}
	wantReasons(t, sqlDB, "2025-12", "year_close 2025")

	fileVAT(t, sqlDB, "2025-Q4", admin)
	wantReasons(t, sqlDB, "2025-12", "year_close 2025", "vat_filing 2025-Q4")
	q4, err := vat.ParsePeriod(ctx, sqlDB, "2025-Q4")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := vat.ComputeReturn(ctx, sqlDB, q4, time.Now().UTC())
	if err != nil || !sum.IsFiled || sum.HistoryConflict {
		t.Fatalf("Q4 after seal-then-file: filed=%v conflict=%v err=%v", sum.IsFiled, sum.HistoryConflict, err)
	}
	le := wantLock(t, postLines(sqlDB, "2025-11-30", accountID(t, sqlDB, "1910"), accountID(t, sqlDB, "2960")), ledger.LockYearClose, "2025")
	if !le.Has(ledger.LockVATFiling) {
		t.Fatalf("expected both reasons, got %v", le)
	}
}

func TestRemovingOneLockReasonNeverRemovesAnother(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	member := createMember(t, sqlDB)
	fileVAT(t, sqlDB, "2025-Q4", admin)
	if _, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{})); err != nil {
		t.Fatal(err)
	}
	if err := ledger.LockPeriodManual(ctx, sqlDB, "2025-11", admin, "auditor review"); err != nil {
		t.Fatal(err)
	}
	wantReasons(t, sqlDB, "2025-11", "year_close 2025", "manual", "vat_filing 2025-Q4")

	// The generic unlock refuses and points to both controlled reopen workflows.
	err := ledger.UnlockPeriod(ctx, sqlDB, "2025-11", admin, "try generic unlock")
	var cre *ledger.ControlledReopenError
	if !errors.As(err, &cre) || len(cre.Reasons) != 2 || !strings.Contains(err.Error(), "VAT return page") || !strings.Contains(err.Error(), "year-end page") {
		t.Fatalf("generic unlock err = %v, want controlled reopen for VAT and year", err)
	}
	wantReasons(t, sqlDB, "2025-11", "year_close 2025", "manual", "vat_filing 2025-Q4")

	// Each reopen needs an administrator and a written reason.
	if reopenFiledPeriodErr := vat.ReopenFiledPeriod(ctx, sqlDB, "2025-Q4", admin, " "); !errors.Is(reopenFiledPeriodErr, ledger.ErrReasonRequired) {
		t.Fatalf("VAT reopen without reason: %v", reopenFiledPeriodErr)
	}
	if reopenFiledPeriodErr := vat.ReopenFiledPeriod(ctx, sqlDB, "2025-Q4", member, "fix"); !errors.Is(reopenFiledPeriodErr, ledger.ErrAdminRequired) {
		t.Fatalf("VAT reopen by member: %v", reopenFiledPeriodErr)
	}
	if reopenYearErr := ReopenYear(ctx, sqlDB, 2025, admin, ""); !errors.Is(reopenYearErr, ledger.ErrReasonRequired) {
		t.Fatalf("year reopen without reason: %v", reopenYearErr)
	}
	if reopenYearErr := ReopenYear(ctx, sqlDB, 2025, member, "fix"); !errors.Is(reopenYearErr, ledger.ErrAdminRequired) {
		t.Fatalf("year reopen by member: %v", reopenYearErr)
	}

	// Reopening the VAT return keeps the seal and the manual lock.
	if reopenFiledPeriodErr := vat.ReopenFiledPeriod(ctx, sqlDB, "2025-Q4", admin, "corrected return"); reopenFiledPeriodErr != nil {
		t.Fatal(reopenFiledPeriodErr)
	}
	wantReasons(t, sqlDB, "2025-11", "year_close 2025", "manual")
	wantReasons(t, sqlDB, "2025-12", "year_close 2025")
	fileVAT(t, sqlDB, "2025-Q4", admin)
	wantReasons(t, sqlDB, "2025-12", "year_close 2025", "vat_filing 2025-Q4")

	// Reopening the year keeps the VAT filing and the manual lock.
	if reopenYearErr := ReopenYear(ctx, sqlDB, 2025, admin, "auditor adjustment"); reopenYearErr != nil {
		t.Fatal(reopenYearErr)
	}
	wantReasons(t, sqlDB, "2025-11", "manual", "vat_filing 2025-Q4")
	wantReasons(t, sqlDB, "2025-06")
	if unlockPeriodErr := ledger.UnlockPeriod(ctx, sqlDB, "2025-11", admin, "try again"); !errors.As(unlockPeriodErr, &cre) || len(cre.Reasons) != 1 {
		t.Fatalf("generic unlock with VAT filed: %v", unlockPeriodErr)
	}
	if reopenFiledPeriodErr := vat.ReopenFiledPeriod(ctx, sqlDB, "2025-Q4", admin, "second correction"); reopenFiledPeriodErr != nil {
		t.Fatal(reopenFiledPeriodErr)
	}
	if unlockPeriodErr := ledger.UnlockPeriod(ctx, sqlDB, "2025-11", admin, "review done"); unlockPeriodErr != nil {
		t.Fatal(unlockPeriodErr)
	}
	wantReasons(t, sqlDB, "2025-11")

	// Every change records actor, reason and timestamp, and the audit log is append-only.
	for action, reason := range map[string]string{
		"vat_period_reopened": "corrected return", "yearend_reopened": "auditor adjustment",
		"period_unlocked": "review done", "period_lock_released": "second correction", "period_locked": "auditor review",
	} {
		var userID sql.NullInt64
		var at string
		if scanErr := sqlDB.QueryRow(`SELECT user_id, at FROM audit_log WHERE action = ? AND detail LIKE '%' || ? || '%'`, action, reason).Scan(&userID, &at); scanErr != nil || userID.Int64 != *admin || at == "" {
			t.Fatalf("%s audit for %q: user=%v at=%q scanErr=%v", action, reason, userID, at, scanErr)
		}
	}
	released, err := ledger.ListReleasedLocks(ctx, sqlDB, 100)
	if err != nil || len(released) == 0 || released[0].ReleaseReason == "" || released[0].ReleasedBy == nil {
		t.Fatalf("released lock history: %+v, %v", released, err)
	}
	if _, err := sqlDB.Exec(`UPDATE audit_log SET detail = 'rewritten'`); err == nil {
		t.Fatal("audit_log accepted an update")
	}
	if _, err := sqlDB.Exec(`DELETE FROM audit_log`); err == nil {
		t.Fatal("audit_log accepted a delete")
	}
	if _, err := sqlDB.Exec(`DELETE FROM period_lock_reasons`); err == nil {
		t.Fatal("period_lock_reasons accepted a delete")
	}
}

func TestDormantYearSealNeedsAttestationAndActiveYearNeedsClosing(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupReportsDB(t)
	admin := scheduleAdmin(t, sqlDB)
	if err := LockYear(ctx, sqlDB, 2024, admin, SealInput{}); !errors.Is(err, ErrDormantAttestationRequired) {
		t.Fatalf("dormant seal without attestation: %v", err)
	}
	if st, err := GetYearEndStatus(ctx, sqlDB, 2024); err != nil || !st.NothingToClose || st.YearLocked {
		t.Fatalf("dormant status before seal: %+v, %v", st, err)
	}
	if err := LockYear(ctx, sqlDB, 2024, admin, readySeal(t, sqlDB, 2024, admin, SealInput{DormantAttestation: "No business activity in 2024"})); err != nil {
		t.Fatalf("dormant seal: %v", err)
	}
	st, err := GetYearEndStatus(ctx, sqlDB, 2024)
	if err != nil || !st.YearLocked || st.Seal == nil || st.Seal.DormantAttestation != "No business activity in 2024" || st.Seal.ClosingEntryID != nil {
		t.Fatalf("dormant status after seal: %+v, %v", st, err)
	}
	wantReasons(t, sqlDB, "2024-07", "year_close 2024")

	// A year with results cannot be sealed by attestation; it needs its closing.
	if err := postLines(sqlDB, "2025-03-01", accountID(t, sqlDB, "6100"), accountID(t, sqlDB, "1910")); err != nil {
		t.Fatal(err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, SealInput{DormantAttestation: "dormant"}); !errors.Is(err, ErrClosingRequired) {
		t.Fatalf("seal without closing: %v", err)
	}
}

func TestClosingReopenRequiresAdminReasonAndRecloseIsExplicit(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	member := createMember(t, sqlDB)
	acc6100, acc2939 := accountID(t, sqlDB, "6100"), accountID(t, sqlDB, "2939")
	depEntry := func() int64 {
		t.Helper()
		var id int64
		if err := sqlDB.QueryRow(`SELECT journal_entry_id FROM asset_depreciations WHERE fy_year = 2025`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if _, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}

	// Managed entries refuse the generic reversal and name their workflow.
	var mse *ledger.ManagedSourceError
	if _, err := ledger.ReverseEntryDB(ctx, sqlDB, depEntry(), "2025-12-31", admin, "x"); !errors.As(err, &mse) || mse.Workflow != ledger.WorkflowDepreciationReversal {
		t.Fatalf("generic depreciation reversal: %v", err)
	}
	if _, err := ReverseDepreciation(ctx, sqlDB, depEntry(), admin, ""); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("depreciation reversal without reason: %v", err)
	}
	if _, err := ReverseDepreciation(ctx, sqlDB, depEntry(), admin, "wrong useful life"); err != nil {
		t.Fatal(err)
	}
	if n, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil || n != 1 {
		t.Fatalf("re-post depreciation = %d, %v", n, err)
	}

	closingID, err := PostYearEndClosing(ctx, sqlDB, 2025, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, reverseEntryDBErr := ledger.ReverseEntryDB(ctx, sqlDB, closingID, "2026-01-01", admin, "x"); !errors.As(reverseEntryDBErr, &mse) || mse.Workflow != ledger.WorkflowClosingReopen {
		t.Fatalf("generic closing reversal: %v", reverseEntryDBErr)
	}
	_, err = ReverseDepreciation(ctx, sqlDB, depEntry(), admin, "after close")
	wantLock(t, err, ledger.LockClosingEntry, "2025")

	if _, reopenYearClosingErr := ReopenYearClosing(ctx, sqlDB, 2025, admin, ""); !errors.Is(reopenYearClosingErr, ledger.ErrReasonRequired) {
		t.Fatalf("closing reopen without reason: %v", reopenYearClosingErr)
	}
	if _, reopenYearClosingErr := ReopenYearClosing(ctx, sqlDB, 2025, member, "x"); !errors.Is(reopenYearClosingErr, ledger.ErrAdminRequired) {
		t.Fatalf("closing reopen by member: %v", reopenYearClosingErr)
	}
	if lockYearErr := LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{})); lockYearErr != nil {
		t.Fatal(lockYearErr)
	}
	_, err = ReopenYearClosing(ctx, sqlDB, 2025, admin, "sealed")
	wantLock(t, err, ledger.LockYearClose, "2025")
	if reopenYearErr := ReopenYear(ctx, sqlDB, 2025, admin, "late invoice"); reopenYearErr != nil {
		t.Fatal(reopenYearErr)
	}
	// Reopening the seal alone keeps the closing guard.
	wantLock(t, postLines(sqlDB, "2025-12-31", acc6100, acc2939), ledger.LockClosingEntry, "2025")

	if _, reopenYearClosingErr := ReopenYearClosing(ctx, sqlDB, 2025, admin, "missing accrual"); reopenYearClosingErr != nil {
		t.Fatal(reopenYearClosingErr)
	}
	if postLinesErr := postLines(sqlDB, "2025-12-31", acc6100, acc2939); postLinesErr != nil {
		t.Fatalf("P&L correction after closing reopen: %v", postLinesErr)
	}
	if lockYearErr := LockYear(ctx, sqlDB, 2025, admin, SealInput{}); !errors.Is(lockYearErr, ErrClosingRequired) {
		t.Fatalf("seal after closing reopen: %v", lockYearErr)
	}
	recloseID, err := PostYearEndClosing(ctx, sqlDB, 2025, admin)
	if err != nil || recloseID == closingID {
		t.Fatalf("reclose = %d, %v (old %d)", recloseID, err, closingID)
	}
	st, err := GetYearEndStatus(ctx, sqlDB, 2025)
	if err != nil || !st.ClosingDone || st.ClosingStale || st.ClosingEntryID == nil || *st.ClosingEntryID != recloseID {
		t.Fatalf("status after reclose: %+v, %v", st, err)
	}
	var userID int64
	if err := sqlDB.QueryRow(`SELECT user_id FROM audit_log WHERE action = 'yearend_closing_reopened' AND detail LIKE '%missing accrual%'`).Scan(&userID); err != nil || userID != *admin {
		t.Fatalf("closing reopen audit: user=%d err=%v", userID, err)
	}
}
