package reports

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

var incomeTaxNow = time.Date(2031, 1, 15, 0, 0, 0, 0, time.UTC)

func recordIncomeTax(t *testing.T, db *sql.DB, year int, actor *int64) (IncomeTaxWorkpaper, IncomeTaxRecord) {
	t.Helper()
	wp, err := BuildIncomeTaxWorkpaper(t.Context(), db, year, incomeTaxNow)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := PostIncomeTax(t.Context(), db, year, IncomeTaxPostInput{Digest: wp.Digest}, actor, incomeTaxNow)
	if err != nil {
		t.Fatalf("record FY %d: %v", year, err)
	}
	return wp, rec
}

func accountBalance(t *testing.T, db *sql.DB, code, through string) int64 {
	t.Helper()
	var cents int64
	if err := db.QueryRow(`SELECT COALESCE(SUM(p.debit_cents-p.credit_cents),0) FROM postings p JOIN accounts a ON a.id=p.account_id
		JOIN journal_entries j ON j.id=p.entry_id WHERE a.code=? AND j.date<=?`, code, through).Scan(&cents); err != nil {
		t.Fatal(err)
	}
	return cents
}

func TestIncomeTaxDistinguishesAccruedAndPaidTax(t *testing.T) {
	for _, tc := range []struct {
		name      string
		payment   int64
		remaining int64
		payable   int64
		prepaid   int64
		debitTo   string
	}{
		{"unpaid accrual", 0, 400_000, -400_000, 0, "2940"},
		{"partially paid accrual", 250_000, 150_000, -150_000, 0, "2940"},
		{"paid accrual", 500_000, -100_000, 0, 100_000, "1765"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupReportsDB(t)
			admin := scheduleAdmin(t, db)
			schedulePosting(t, db, admin, "2025-03-01", "1910", "9000", 2_000_000)
			schedulePosting(t, db, admin, "2025-06-01", "9900", "2940", 500_000)
			if tc.payment > 0 {
				schedulePosting(t, db, admin, "2025-10-01", "2940", "1910", tc.payment)
			}
			wp, rec := recordIncomeTax(t, db, 2025, admin)
			if wp.Calc.RemainingCents != tc.remaining || rec.JournalEntryID == nil {
				t.Fatalf("remaining = %d, want %d; entry = %v", wp.Calc.RemainingCents, tc.remaining, rec.JournalEntryID)
			}
			wantMovement(t, db, *rec.JournalEntryID, "2025-12-31", tc.debitTo, 100_000)
			for code, want := range map[string]int64{"9900": 400_000, "2940": tc.payable, "1765": tc.prepaid} {
				if got := accountBalance(t, db, code, "2025-12-31"); got != want {
					t.Errorf("%s balance = %d, want %d", code, got, want)
				}
			}
		})
	}
}

func TestP17ProfitWithNondeductibleCostAndAdvances(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	schedulePosting(t, db, admin, "2025-03-01", "1910", "9000", 1_000_000)
	schedulePosting(t, db, admin, "2025-04-01", "6100", "1910", 50_000)
	schedulePosting(t, db, admin, "2025-05-01", "6100", "1910", 20_001)
	schedulePosting(t, db, admin, "2025-06-01", "1765", "1910", 100_000)

	for _, in := range []IncomeTaxAdjustmentInput{
		{Category: "fines_penalties", BaseCents: 50_000, Note: "Police fine"},
		{Category: "representation_50", BaseCents: 20_001},
	} {
		if _, err := AddIncomeTaxAdjustment(ctx, db, 2025, in, admin); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := AddIncomeTaxAdjustment(ctx, db, 2025, IncomeTaxAdjustmentInput{Category: "manual_add", BaseCents: 1}, admin); !errors.Is(err, ErrIncomeTaxInvalid) {
		t.Fatalf("manual adjustment without a note: %v", err)
	}
	if _, err := AddIncomeTaxAdjustment(ctx, db, 2025, IncomeTaxAdjustmentInput{Category: "fines_penalties", BaseCents: 1}, createMember(t, db)); !errors.Is(err, ledger.ErrAdminRequired) {
		t.Fatalf("member changed the workpaper: %v", err)
	}

	open, err := BuildIncomeTaxWorkpaper(ctx, db, 2025, time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = PostIncomeTax(ctx, db, 2025, IncomeTaxPostInput{Digest: open.Digest}, admin, time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, ErrIncomeTaxUnverified) {
		t.Fatalf("unverified (open) year recorded: %v", err)
	}

	wp, err := BuildIncomeTaxWorkpaper(ctx, db, 2025, incomeTaxNow)
	if err != nil {
		t.Fatal(err)
	}
	// 10 000 − 500 − 200.01 = 9 299.99; + 500 fines + 100.01 (half of 200.01 rounded up) = 9 900.00.
	c := wp.Calc
	if c.PreTaxCents != 929_999 || c.AddBackCents != 60_001 || c.TaxableCents != 990_000 || c.RateBP != 2000 ||
		c.TaxCents != 198_000 || c.AdvancesCents != 100_000 || c.RemainingCents != 98_000 || !wp.CanRecord() {
		t.Fatalf("workpaper: %+v blockers %v", c, wp.Blockers)
	}
	if _, err = PostIncomeTax(ctx, db, 2025, IncomeTaxPostInput{Digest: strings.Repeat("0", 64)}, admin, incomeTaxNow); !errors.Is(err, ErrIncomeTaxStale) {
		t.Fatalf("unreviewed digest: %v", err)
	}
	if _, err = PostIncomeTax(ctx, db, 2025, IncomeTaxPostInput{Digest: wp.Digest, PostingDate: "2026-01-01"}, admin, incomeTaxNow); !errors.Is(err, ErrIncomeTaxInvalid) {
		t.Fatalf("posting date outside the year: %v", err)
	}

	// A filed VAT return locks December for VAT only; the VAT-neutral tax entry passes.
	if err = ledger.LockPeriod(ctx, db, "2025-12", ledger.LockVATFiling, "2025Q4", "filed", admin); err != nil {
		t.Fatal(err)
	}
	rec, err := PostIncomeTax(ctx, db, 2025, IncomeTaxPostInput{Digest: wp.Digest}, admin, incomeTaxNow)
	if err != nil || rec.JournalEntryID == nil || rec.TaxCents != 198_000 || rec.PostingDate != "2025-12-31" {
		t.Fatalf("record: %+v %v", rec, err)
	}
	again, err := PostIncomeTax(ctx, db, 2025, IncomeTaxPostInput{Digest: wp.Digest}, admin, incomeTaxNow)
	if err != nil || again.ID != rec.ID {
		t.Fatalf("retry recorded twice: %+v %v", again, err)
	}
	var entries int
	if err = db.QueryRow(`SELECT COUNT(*) FROM journal_entries WHERE source_type='income_tax'`).Scan(&entries); err != nil || entries != 1 {
		t.Fatalf("tax entries = %d (%v), want 1", entries, err)
	}
	wantMovement(t, db, *rec.JournalEntryID, "2025-12-31", "9900", 198_000)
	wantMovement(t, db, *rec.JournalEntryID, "2025-12-31", "1765", -100_000)
	wantMovement(t, db, *rec.JournalEntryID, "2025-12-31", "2940", -98_000)
	if _, err = ledger.ReverseEntryDB(ctx, db, *rec.JournalEntryID, "", admin, "generic"); !errors.Is(err, ledger.ErrManagedSource) {
		t.Fatalf("generic reversal of the tax entry: %v", err)
	}

	after, err := BuildIncomeTaxWorkpaper(ctx, db, 2025, incomeTaxNow)
	if err != nil || after.RecordedStale || after.Digest != wp.Digest || !after.HasBlocker(IncomeTaxBlockRecorded) {
		t.Fatalf("posting does not reconcile to the workpaper: stale=%v %v", after.RecordedStale, err)
	}
	rd, err := GetReadiness(ctx, db, 2025, incomeTaxNow)
	if err != nil || rd.Gate(GateTax).Status != GatePass {
		t.Fatalf("tax gate: %+v %v", rd.Gate(GateTax), err)
	}
	pack, _, _, err := BuildStatementPack(ctx, db, 2025, incomeTaxNow)
	if err != nil || pack.IncomeTax == nil || pack.IncomeTax.ID != rec.ID || pack.IncomeTax.Workpaper == nil {
		t.Fatalf("pack evidence: %+v %v", pack.IncomeTax, err)
	}
	if _, err = AddIncomeTaxAdjustment(ctx, db, 2025, IncomeTaxAdjustmentInput{Category: "fines_penalties", BaseCents: 1}, admin); !errors.Is(err, ErrIncomeTaxRecorded) {
		t.Fatalf("recorded workpaper edited: %v", err)
	}

	// Export never records a 6B filing.
	csvBody, err := ExportIncomeTaxCSV(after, "en")
	if err != nil || !strings.Contains(string(csvBody), "filed_6b,no") || !strings.Contains(string(csvBody), "EVL 16 § 5 kohta") {
		t.Fatalf("export: %s %v", csvBody, err)
	}
	filings, err := GetStatutoryFilings(ctx, db, 2025, incomeTaxNow)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range filings {
		if len(f.Events) != 0 {
			t.Fatalf("workpaper recorded a %s filing: %+v", f.Kind, f)
		}
	}

	// A sealed year refuses the reversal; once reopened, the controlled reversal works.
	if _, err = db.Exec(`INSERT INTO fiscal_year_seals (year,start_date,end_date,sealed_at) VALUES (2025,'2025-01-01','2025-12-31','2026-03-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err = ReverseIncomeTax(ctx, db, 2025, "assessment differs", admin); !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("reversal in a sealed year: %v", err)
	}
	if _, err = db.Exec(`UPDATE fiscal_year_seals SET reopened_at='2026-03-02',reopen_reason='assessment' WHERE year=2025`); err != nil {
		t.Fatal(err)
	}
	reversed, err := ReverseIncomeTax(ctx, db, 2025, "assessment differs", admin)
	if err != nil || reversed.Active() || reversed.ReversalEntryID == nil {
		t.Fatalf("reverse: %+v %v", reversed, err)
	}
	if bal := accountBalance(t, db, "9900", "2025-12-31"); bal != 0 {
		t.Fatalf("9900 after reversal = %d", bal)
	}
	if rd, err = GetReadiness(ctx, db, 2025, incomeTaxNow); err != nil || rd.Gate(GateTax).Status == GatePass {
		t.Fatalf("gate after reversal: %+v %v", rd.Gate(GateTax), err)
	}
	var audits int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action IN ('income_tax_recorded','income_tax_reversed','income_tax_adjustment_added')`).Scan(&audits); err != nil || audits != 4 {
		t.Fatalf("audit entries = %d (%v)", audits, err)
	}
}

func TestP17SealedYearAndPostedClosingBlockPosting(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	schedulePosting(t, db, admin, "2025-03-01", "1910", "9000", 100_000)
	if _, err := db.Exec(`INSERT INTO fiscal_year_seals (year,start_date,end_date,sealed_at) VALUES (2025,'2025-01-01','2025-12-31','2026-03-01')`); err != nil {
		t.Fatal(err)
	}
	wp, err := BuildIncomeTaxWorkpaper(ctx, db, 2025, incomeTaxNow)
	if err != nil || !wp.HasBlocker(IncomeTaxBlockSealed) {
		t.Fatalf("sealed blocker: %v %v", wp.Blockers, err)
	}
	if _, err = PostIncomeTax(ctx, db, 2025, IncomeTaxPostInput{Digest: wp.Digest}, admin, incomeTaxNow); !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("posted into a sealed year: %v", err)
	}
	if _, err = db.Exec(`UPDATE fiscal_year_seals SET reopened_at='2026-03-02',reopen_reason='review'`); err != nil {
		t.Fatal(err)
	}
	if _, err = PostYearEndClosing(ctx, db, 2025, admin); err != nil {
		t.Fatal(err)
	}
	wp, err = BuildIncomeTaxWorkpaper(ctx, db, 2025, incomeTaxNow)
	if err != nil || wp.Calc.TaxCents != 20_000 || !wp.HasBlocker(IncomeTaxBlockClosing) {
		t.Fatalf("closing blocker: %+v %v %v", wp.Calc, wp.Blockers, err)
	}
	if _, err := PostIncomeTax(ctx, db, 2025, IncomeTaxPostInput{Digest: wp.Digest}, admin, incomeTaxNow); !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("posted after the closing entry: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM income_tax_postings`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("refused posting left a record: %d %v", count, err)
	}
}

func TestP17LossRefundAndPoolAcrossYears(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	// A loss confirmed by Vero before the books moved here; it expires after tax year 2030.
	if _, err := AddIncomeTaxLoss(ctx, db, IncomeTaxLossInput{LossYear: 2020, AmountCents: 50_000, Note: "Vero decision 2021"}, admin); err != nil {
		t.Fatal(err)
	}
	// 2024: loss with prepayments and advances already booked to 9900 → refund.
	schedulePosting(t, db, admin, "2024-02-01", "6100", "1910", 300_000)
	schedulePosting(t, db, admin, "2024-03-01", "1765", "1910", 50_000)
	schedulePosting(t, db, admin, "2024-04-01", "9900", "1910", 80_000)
	wp, rec := recordIncomeTax(t, db, 2024, admin)
	if wp.Calc.LossCreatedCents != 300_000 || wp.Calc.TaxCents != 0 || wp.Calc.RemainingCents != -130_000 || len(wp.Calc.LossUses) != 0 ||
		rec.JournalEntryID == nil || rec.LossCreatedCents != 300_000 {
		t.Fatalf("loss year: %+v %+v", wp.Calc, rec)
	}
	wantMovement(t, db, *rec.JournalEntryID, "2024-12-31", "1765", 80_000)
	wantMovement(t, db, *rec.JournalEntryID, "2024-12-31", "9900", -80_000)
	if got := accountBalance(t, db, "1765", "2024-12-31"); got != 130_000 {
		t.Fatalf("refund receivable = %d", got)
	}

	// 2025: profit 2 000 uses the 2020 loss (500) and 1 500 of the 2024 loss.
	schedulePosting(t, db, admin, "2025-05-01", "1910", "9000", 200_000)
	wp, rec = recordIncomeTax(t, db, 2025, admin)
	if wp.Calc.LossUsedCents != 200_000 || wp.Calc.TaxCents != 0 || len(wp.Calc.LossUses) != 2 ||
		wp.Calc.LossUses[0].LossYear != 2020 || wp.Calc.LossUses[0].Cents != 50_000 || wp.Calc.LossUses[1].Cents != 150_000 || rec.JournalEntryID != nil {
		t.Fatalf("2025 loss use: %+v %+v", wp.Calc, rec)
	}

	// 2026: profit 5 000 uses the remaining 1 500 of 2024; 2020 is used up.
	schedulePosting(t, db, admin, "2026-05-01", "1910", "9000", 500_000)
	wp, err := BuildIncomeTaxWorkpaper(ctx, db, 2026, incomeTaxNow)
	if err != nil || wp.Calc.LossUsedCents != 150_000 || wp.Calc.TaxableCents != 350_000 || wp.Calc.TaxCents != 70_000 {
		t.Fatalf("2026: %+v %v", wp.Calc, err)
	}
	if len(wp.Losses) != 2 || wp.Losses[0].AvailableCents != 0 || wp.Losses[1].UsedBeforeCents != 150_000 || wp.Losses[1].RemainingCents != 0 {
		t.Fatalf("2026 loss pool: %+v", wp.Losses)
	}
	recordIncomeTax(t, db, 2026, admin)

	// Earlier years cannot change under a later recorded year.
	if _, err = ReverseIncomeTax(ctx, db, 2025, "fix", admin); !errors.Is(err, ErrIncomeTaxOrder) {
		t.Fatalf("reversed under a later year: %v", err)
	}
	if _, err = AddIncomeTaxLoss(ctx, db, IncomeTaxLossInput{LossYear: 2023, AmountCents: 1, Note: "late"}, admin); !errors.Is(err, ErrIncomeTaxOrder) {
		t.Fatalf("loss pool changed under a recorded year: %v", err)
	}
	// 2027: 18 % rate, no losses left, no adjustments → result × rate.
	schedulePosting(t, db, admin, "2027-05-01", "1910", "9000", 123_457)
	wp, err = BuildIncomeTaxWorkpaper(ctx, db, 2027, incomeTaxNow)
	if err != nil || wp.Calc.RateBP != 1800 || wp.Calc.TaxCents != 22_222 || wp.Calc.LossUsedCents != 0 {
		t.Fatalf("2027: %+v %v", wp.Calc, err)
	}
}

func TestP17RateFollowsTaxYearOfNonCalendarYear(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	if _, err := db.Exec(`UPDATE company SET fy_start_month=7`); err != nil {
		t.Fatal(err)
	}
	for year, want := range map[int]int{2025: 2000, 2026: 1800} {
		wp, err := BuildIncomeTaxWorkpaper(ctx, db, year, incomeTaxNow)
		if err != nil || wp.Calc.RateBP != want || wp.TaxYear != year+1 {
			t.Fatalf("FY %d: tax year %d rate %d (%v), want %d", year, wp.TaxYear, wp.Calc.RateBP, err, want)
		}
	}
}
