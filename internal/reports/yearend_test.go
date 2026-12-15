package reports

import (
	"context"
	"errors"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestAssetCRUDAndDepreciationIdempotency(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupReportsDB(t)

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
	}, nil)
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
	}, nil); updErr != nil {
		t.Fatalf("UpdateAsset: %v", updErr)
	}

	// Create and delete a temporary asset.
	tmpID, err := CreateAsset(ctx, sqlDB, AssetInput{
		Name:            "Temp item",
		AcquiredDate:    "2026-01-01",
		CostCents:       10000,
		UsefulLifeYears: 2,
		AccountID:       acc1250,
	}, nil)
	if err != nil {
		t.Fatalf("CreateAsset tmp: %v", err)
	}
	if delErr := DeleteAsset(ctx, sqlDB, tmpID, nil); delErr != nil {
		t.Fatalf("DeleteAsset tmp: %v", delErr)
	}

	// Post depreciation for 2026 -> 1 entry created for €300.00 (Dr 8000 / Cr 1250).
	posted, err := PostYearEndDepreciation(ctx, sqlDB, 2026, nil)
	if err != nil || posted != 1 {
		t.Fatalf("PostYearEndDepreciation first = %d, err=%v", posted, err)
	}

	// Idempotent second call for 2026 posts 0 new entries!
	posted2, err := PostYearEndDepreciation(ctx, sqlDB, 2026, nil)
	if err != nil || posted2 != 0 {
		t.Fatalf("PostYearEndDepreciation second = %d, err=%v", posted2, err)
	}

	// Deleting asset with posted depreciation is refused.
	if err := DeleteAsset(ctx, sqlDB, assetID, nil); !errors.Is(err, ErrAssetHasDepreciations) {
		t.Fatalf("DeleteAsset after dep err = %v, want ErrAssetHasDepreciations", err)
	}

	// Check ledger balances: 8000 has +300.00 debit, 1250 has -300.00 credit.
	var dep8000, cr1250 int64
	_ = sqlDB.QueryRow(`SELECT COALESCE(SUM(p.debit_cents - p.credit_cents), 0) FROM postings p WHERE p.account_id = ?`, acc8000).Scan(&dep8000)
	_ = sqlDB.QueryRow(`SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0) FROM postings p WHERE p.account_id = ?`, acc1250).Scan(&cr1250)
	if dep8000 != 30000 || cr1250 != 30000 {
		t.Fatalf("dep8000=%d cr1250=%d, want 30000", dep8000, cr1250)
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
		Date:        "2025-05-10",
		Description: "2025 sales",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 100000},
			{AccountID: acc4000, CreditCents: 100000},
		},
	}); err != nil {
		t.Fatalf("2025 sales: %v", err)
	}
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		Date:        "2025-06-10",
		Description: "2025 expense",
		Lines: []ledger.PostingInput{
			{AccountID: acc6100, DebitCents: 30000},
			{AccountID: acc1910, CreditCents: 30000},
		},
	}); err != nil {
		t.Fatalf("2025 expense: %v", err)
	}

	// Close 2025 -> 2090 = 70000, 2080 = 0, P&L = 0.
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, nil); err != nil {
		t.Fatalf("close 2025: %v", err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, nil); !errors.Is(err, ErrAlreadyClosed) {
		t.Fatalf("duplicate close 2025 err = %v, want ErrAlreadyClosed", err)
	}

	// Lock 2025 -> all 12 months locked + year_locks row; posting into 2025-08 fails with ErrPeriodLocked.
	if err := LockYear(ctx, sqlDB, 2025, nil); err != nil {
		t.Fatalf("LockYear 2025: %v", err)
	}
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		Date:        "2025-08-01",
		Description: "Late entry in locked year",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 100},
			{AccountID: acc4000, CreditCents: 100},
		},
	}); !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("post into locked year err = %v, want ErrPeriodLocked", err)
	}

	// Year 2026: +€500 sales, -€100 expense => €400 profit.
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		Date:        "2026-03-10",
		Description: "2026 sales",
		Lines: []ledger.PostingInput{
			{AccountID: acc1910, DebitCents: 50000},
			{AccountID: acc4000, CreditCents: 50000},
		},
	}); err != nil {
		t.Fatalf("2026 sales: %v", err)
	}
	if _, err := ledger.CreateEntry(ctx, sqlDB, ledger.EntryInput{
		Date:        "2026-04-10",
		Description: "2026 expense",
		Lines: []ledger.PostingInput{
			{AccountID: acc6100, DebitCents: 10000},
			{AccountID: acc1910, CreditCents: 10000},
		},
	}); err != nil {
		t.Fatalf("2026 expense: %v", err)
	}

	// Close 2026 -> prior 2090 (€700) carried to 2080, current 2026 profit (€400) in 2090, all P&L zeroed!
	if _, err := PostYearEndClosing(ctx, sqlDB, 2026, nil); err != nil {
		t.Fatalf("close 2026: %v", err)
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
	if err := SaveYearEndNotes(ctx, sqlDB, YearEndNotes{
		Year:                 2026,
		AccountingPrinciples: "PMA straight-line",
		Commitments:          "Office lease €500/mo",
		RelatedPartyNotes:    "None",
		AuditorNote:          "No auditor required",
		EmployeeAvg:          1,
	}, nil); err != nil {
		t.Fatalf("SaveYearEndNotes: %v", err)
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
