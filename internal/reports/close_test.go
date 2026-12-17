package reports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// attestor returns userID, or a dedicated admin when userID is nil.
func attestor(t *testing.T, sqlDB *sql.DB, userID *int64) *int64 {
	t.Helper()
	if userID != nil {
		return userID
	}
	var id int64
	err := sqlDB.QueryRow(`SELECT id FROM users WHERE email = 'attestor@example.com'`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		id, err = auth.CreateUser(context.Background(), sqlDB, "attestor@example.com", "Attestor", "sufficiently long password", "admin")
	}
	if err != nil {
		t.Fatal(err)
	}
	return &id
}

// readySeal saves default notes, attests every attestable failing gate and
// returns in with the review digest and default sign-off filled in.
func readySeal(t *testing.T, sqlDB *sql.DB, year int, userID *int64, in SealInput) SealInput {
	t.Helper()
	ctx := context.Background()
	actor := attestor(t, sqlDB, userID)
	if n, err := GetYearEndNotes(ctx, sqlDB, year); err != nil {
		t.Fatal(err)
	} else if !n.Saved {
		if err := SaveYearEndNotes(ctx, sqlDB, n, actor); err != nil {
			t.Fatal(err)
		}
	}
	rd, err := GetReadiness(ctx, sqlDB, year, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range rd.Gates {
		if g.Status == GateFail && g.Attestable {
			if err = AttestGate(ctx, sqlDB, year, g.Key, "Reviewed in test: "+g.Key, actor); err != nil {
				t.Fatalf("attest %s: %v", g.Key, err)
			}
		}
	}
	_, _, digest, err := BuildStatementPack(ctx, sqlDB, year, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	in.ReviewDigest = digest
	if in.Preparer == "" {
		in.Preparer = "Test Preparer"
	}
	if in.Signatories == "" {
		in.Signatories = "Board Member"
	}
	if in.BoardApprovedOn == "" {
		in.BoardApprovedOn = signDate(rd.FYEndDate)
	}
	return in
}

// signDate is a valid board approval date for a year ending fyEnd.
func signDate(fyEnd string) string {
	end, _ := time.Parse(time.DateOnly, fyEnd)
	d := end.AddDate(0, 0, 30)
	if today := time.Now().UTC(); d.After(today) {
		d = today
	}
	return d.Format(time.DateOnly)
}

func failing(t *testing.T, err error) []string {
	t.Helper()
	var re *ReadinessError
	if !errors.As(err, &re) || !errors.Is(err, ErrYearNotReady) {
		t.Fatalf("err = %v, want *ReadinessError", err)
	}
	return re.Failing
}

func TestBankReadinessRequiresStatementAndIgnoredRowReview(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	schedulePosting(t, db, admin, "2025-12-31", "1910", "2080", 10_000)
	read := func() Readiness {
		t.Helper()
		r, err := GetReadiness(ctx, db, 2025, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := read(); !slices.ContainsFunc(r.Warnings, func(w ReadinessWarning) bool { return w.Key == "bank_without_statements" }) {
		t.Fatal("bank ledger movements without a statement were not flagged")
	}
	archiveExec(t, db, `INSERT INTO bank_imports (id, filename, row_count, statement_closing_cents, imported_at,
		period_start, period_end, file_path, source_difference_cents)
		VALUES (1, 'statement.csv', 0, 9000, '2026-01-02', '2025-12-01', '2025-12-31', 'statement.csv', 100)`)
	if g := read().Gate(GateBank); g.Status != GateFail || !g.Attestable || !strings.Contains(g.Basis, "ledger=10000/closing=9000/source_diff=100") {
		t.Fatalf("statement discrepancy not flagged: %+v", g)
	}
	if err := bank.ExplainDifference(ctx, db, 1, 10_000, "Reviewed against the December statement", admin); err != nil {
		t.Fatal(err)
	}
	if g := read().Gate(GateBank); g.Status != GatePass {
		t.Fatalf("reviewed difference still blocks: %+v", g)
	}
	archiveExec(t, db, `INSERT INTO bank_transactions (id, import_id, date, amount_cents, description, imported_at)
		VALUES (1, 1, '2025-12-15', -100, 'Unbooked fee', '2026-01-02')`)
	if err := bank.IgnoreTxn(ctx, db, 1, "Exclude from matching queue", admin); err != nil {
		t.Fatal(err)
	}
	if g := read().Gate(GateBank); g.Status != GateFail || !strings.Contains(g.Basis, "unmatched=0;sum=0;ignored=1") {
		t.Fatalf("ignored row not flagged: %+v", g)
	}
	if err := AttestGate(ctx, db, 2025, GateBank, "Verified the ignored row against supporting evidence", admin); err != nil {
		t.Fatal(err)
	}
	if g := read().Gate(GateBank); g.Status != GateAttested {
		t.Fatalf("ignored row review not applied: %+v", g)
	}
}

func TestPrematureCloseRefusedNamingFailingGates(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	if _, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	got := failing(t, LockYear(ctx, sqlDB, 2025, admin, SealInput{Preparer: "x", Signatories: "y", BoardApprovedOn: signDate("2025-12-31")}))
	for _, want := range []string{GateVAT, GateFixedAssets, GateAccruals, GateTax, GateNotes} {
		if !slices.Contains(got, want) {
			t.Fatalf("failing gates %v, want %s", got, want)
		}
	}
	if sealed, _ := IsYearLocked(ctx, sqlDB, 2025); sealed {
		t.Fatal("premature close sealed the year")
	}
	// A year that has not ended yet names that gate; attestations cannot help.
	current := tax.CurrentFinancialYear(time.Now().UTC(), 1)
	if rd, err := GetReadiness(ctx, sqlDB, current, time.Now()); err != nil || rd.Ready || rd.Gate(GateYearEnded).Status != GateFail {
		t.Fatalf("open year readiness: %+v %v", rd.Gate(GateYearEnded), err)
	}
	// Trial balance, closing, notes and year end can never be attested.
	for _, gate := range []string{GateTrialBalance, GateClosing, GateNotes, GateYearEnded} {
		if err := AttestGate(ctx, sqlDB, 2025, gate, "override", admin); !errors.Is(err, ErrGateNotAttestable) {
			t.Fatalf("attest %s: %v", gate, err)
		}
	}
	if err := AttestGate(ctx, sqlDB, 2025, GateBank, "nothing to attest", admin); !errors.Is(err, ErrGateNotAttestable) {
		t.Fatalf("attest passing bank gate: %v", err)
	}
	if err := AttestGate(ctx, sqlDB, 2025, GateTax, " ", admin); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("attest without reason: %v", err)
	}
	if err := AttestGate(ctx, sqlDB, 2025, GateTax, "reviewed", nil); !errors.Is(err, ErrActorRequired) {
		t.Fatalf("attest without actor: %v", err)
	}
	// Ready gates still need the reviewed pack and sign-off.
	in := readySeal(t, sqlDB, 2025, admin, SealInput{})
	if err := LockYear(ctx, sqlDB, 2025, admin, SealInput{Preparer: in.Preparer, Signatories: in.Signatories, BoardApprovedOn: in.BoardApprovedOn}); !errors.Is(err, ErrPackReviewRequired) {
		t.Fatalf("seal without review digest: %v", err)
	}
	bad := in
	bad.BoardApprovedOn = "2025-12-30"
	if err := LockYear(ctx, sqlDB, 2025, admin, bad); !errors.Is(err, ErrInvalidSignOff) {
		t.Fatalf("board approval before year end: %v", err)
	}
	bad = in
	bad.Audited = true
	if err := LockYear(ctx, sqlDB, 2025, admin, bad); !errors.Is(err, ErrInvalidSignOff) {
		t.Fatalf("audited without auditor: %v", err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, in); err != nil {
		t.Fatalf("seal when ready: %v", err)
	}
}

func TestPriorOpenProfitBlocksClosingAndSealing(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	schedulePosting(t, db, admin, "2024-12-10", "1910", "4000", 1_000_00)
	schedulePosting(t, db, admin, "2025-12-10", "1910", "4000", 500_00)
	rd, err := GetReadiness(ctx, db, 2025, time.Now())
	if g := rd.Gate(GateClosing); err != nil || g.Status != GateFail || g.Attestable || g.DetailKey != "yearend.gd_closing_prior_open" {
		t.Fatalf("closing gate = %+v (%v)", g, err)
	}
	if _, closeErr := PostYearEndClosing(ctx, db, 2025, admin); !errors.Is(closeErr, ErrPriorPLOpen) {
		t.Fatalf("post closing: %v", closeErr)
	}
	if _, sealErr := SealYear(ctx, db, 2025, admin, SealInput{}); !errors.Is(sealErr, ErrPriorPLOpen) {
		t.Fatalf("seal with prior-year P&L: %v", sealErr)
	}
	for _, year := range []int{2024, 2025} {
		if _, closeErr := PostYearEndClosing(ctx, db, year, admin); closeErr != nil {
			t.Fatalf("close %d in order: %v", year, closeErr)
		}
	}
	in := readySeal(t, db, 2025, admin, SealInput{})
	if _, sealErr := SealYear(ctx, db, 2025, admin, in); sealErr != nil {
		t.Fatal(sealErr)
	}
	bs, err := PMABalanceSheet(ctx, db, "2025-12-31")
	if err != nil || bs.CurrentPeriodProfitCents != 500_00 {
		t.Fatalf("current-year profit = %d (%v)", bs.CurrentPeriodProfitCents, err)
	}

	t.Run("later closing already posted", func(t *testing.T) {
		ctx, db := t.Context(), setupReportsDB(t)
		admin := scheduleAdmin(t, db)
		schedulePosting(t, db, admin, "2025-12-10", "1910", "4000", 500_00)
		if _, err := PostYearEndClosing(ctx, db, 2025, admin); err != nil {
			t.Fatal(err)
		}
		schedulePosting(t, db, admin, "2024-12-10", "1910", "4000", 1_000_00)
		if _, err := SealYear(ctx, db, 2025, admin, SealInput{}); !errors.Is(err, ErrPriorPLOpen) {
			t.Fatalf("sealed with both posted closing and open historical P&L: %v", err)
		}
		if _, err := PostYearEndClosing(ctx, db, 2024, admin); !errors.Is(err, ErrLaterYearClosed) {
			t.Fatalf("closing 2024 would leave 2025's retained earnings transfer stale: %v", err)
		}
		if _, err := ReopenYearClosing(ctx, db, 2025, admin, "Recompute after closing 2024"); err != nil {
			t.Fatal(err)
		}
		for _, year := range []int{2024, 2025} {
			if _, err := PostYearEndClosing(ctx, db, year, admin); err != nil {
				t.Fatal(err)
			}
		}
		bs, err := PMABalanceSheet(ctx, db, "2025-12-31")
		if err != nil || bs.CurrentPeriodProfitCents != 500_00 {
			t.Fatalf("reclosed year profit = %d (%v)", bs.CurrentPeriodProfitCents, err)
		}
	})
}

func TestStalePackAfterLedgerEditIsRefused(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	if _, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	in := readySeal(t, sqlDB, 2025, admin, SealInput{})
	// A result-neutral entry after the review changes the pack.
	if err := postLines(sqlDB, "2025-12-31", accountID(t, sqlDB, "1910"), accountID(t, sqlDB, "2939")); err != nil {
		t.Fatal(err)
	}
	if got := failing(t, LockYear(ctx, sqlDB, 2025, admin, in)); !slices.Equal(got, []string{GateAccruals}) {
		t.Fatalf("new manual entry should require a new accrual review, got %v", got)
	}
	if err := AttestGate(ctx, sqlDB, 2025, GateAccruals, "The new entry is a reclassification, not an accrual", admin); err != nil {
		t.Fatal(err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, in); !errors.Is(err, ErrPackStale) {
		t.Fatalf("seal with stale review digest: %v", err)
	}
	// Changing the notes after review is stale too.
	notes, _ := GetYearEndNotes(ctx, sqlDB, 2025)
	in = readySeal(t, sqlDB, 2025, admin, SealInput{})
	notes.Commitments = "Lease guarantee €5,000"
	if err := SaveYearEndNotes(ctx, sqlDB, notes, admin); err != nil {
		t.Fatal(err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, in); !errors.Is(err, ErrPackStale) {
		t.Fatalf("seal after notes edit: %v", err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{})); err != nil {
		t.Fatalf("seal after re-review: %v", err)
	}
}

func TestUnreviewedDifferencesAreRejectedUntilAttested(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	if _, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	// An equipment purchase booked to 1250 but missing from the register.
	if err := postLines(sqlDB, "2025-06-01", accountID(t, sqlDB, "1250"), accountID(t, sqlDB, "1910")); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO bank_transactions (date, amount_cents, description, imported_at) VALUES ('2025-10-01', -2500, 'Unknown fee', '2025-10-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	rd, err := GetReadiness(ctx, sqlDB, 2025, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	assets := rd.Gate(GateFixedAssets)
	if assets.Status != GateFail || !assets.Attestable || !strings.HasPrefix(assets.Basis, "assets=1;nbv=180000;gl=181000;") {
		t.Fatalf("fixed assets gate: %+v", assets)
	}
	if bank := rd.Gate(GateBank); bank.Status != GateFail || !strings.Contains(bank.Detail, "1 bank rows") {
		t.Fatalf("bank gate: %+v", bank)
	}
	if err = AttestGate(ctx, sqlDB, 2025, GateBank, "Bank fee explained by the December statement", admin); err != nil {
		t.Fatal(err)
	}
	// A new unexplained row makes the attestation stale.
	if _, err = sqlDB.Exec(`INSERT INTO bank_transactions (date, amount_cents, description, imported_at) VALUES ('2025-11-01', 9900, 'Unknown credit', '2025-11-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	rd, _ = GetReadiness(ctx, sqlDB, 2025, time.Now())
	if bank := rd.Gate(GateBank); bank.Passed || !bank.AttestationStale {
		t.Fatalf("stale bank attestation: %+v", bank)
	}
	if got := failing(t, LockYear(ctx, sqlDB, 2025, admin, SealInput{})); !slices.Contains(got, GateBank) || !slices.Contains(got, GateFixedAssets) {
		t.Fatalf("failing gates %v", got)
	}
	// Re-attesting withdraws the old one; the history is append-only.
	if err = AttestGate(ctx, sqlDB, 2025, GateBank, "Both rows explained by the bank statement", admin); err != nil {
		t.Fatal(err)
	}
	var active, total int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FILTER (WHERE revoked_at IS NULL), COUNT(*) FROM year_end_attestations WHERE gate = 'bank'`).Scan(&active, &total)
	if active != 1 || total != 2 {
		t.Fatalf("bank attestations active=%d total=%d", active, total)
	}
	if _, err = sqlDB.Exec(`DELETE FROM year_end_attestations`); err == nil {
		t.Fatal("attestations accepted a delete")
	}
	if err = WithdrawAttestation(ctx, sqlDB, 2025, GateBank, "", admin); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("withdraw without reason: %v", err)
	}
	if attestErr := AttestGate(ctx, sqlDB, 2025, GateFixedAssets, "Investigated the unmatched equipment posting", admin); attestErr != nil {
		t.Fatal(attestErr)
	}
	if got := failing(t, LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{}))); !slices.Contains(got, GateBalanceSpec) {
		t.Fatalf("asset attestation bypassed balance specification: %v", got)
	}
	if postErr := postLines(sqlDB, "2025-12-30", accountID(t, sqlDB, "1910"), accountID(t, sqlDB, "1250")); postErr != nil {
		t.Fatal(postErr)
	}
	if err = LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{})); err != nil {
		t.Fatal(err)
	}
	v, err := GetActiveStatementVersion(ctx, sqlDB, 2025)
	if err != nil || v == nil {
		t.Fatalf("version: %v %v", v, err)
	}
	var attested []string
	for _, g := range v.Pack.Gates {
		if g.Status == GateAttested && g.AttestationReason != "" && g.AttestedBy != "" {
			attested = append(attested, g.Key)
		}
	}
	if !slices.Contains(attested, GateBank) || !slices.Contains(attested, GateFixedAssets) {
		t.Fatalf("pack attestations %v", attested)
	}
	if err := AttestGate(ctx, sqlDB, 2025, GateTax, "after seal", admin); err == nil {
		t.Fatal("attestation accepted on a sealed year")
	}
}

func TestDormantAndNonCalendarYearsComplete(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupReportsDB(t)
	admin := attestor(t, sqlDB, nil)
	if _, err := sqlDB.Exec(`UPDATE company SET fy_start_month = 7`); err != nil {
		t.Fatal(err)
	}
	// FY 2023 (2023-07-01 – 2024-06-30) is dormant.
	in := readySeal(t, sqlDB, 2023, admin, SealInput{DormantAttestation: "No business activity in FY 2023/24"})
	if err := LockYear(ctx, sqlDB, 2023, admin, in); err != nil {
		t.Fatalf("dormant non-calendar seal: %v", err)
	}
	v, err := GetActiveStatementVersion(ctx, sqlDB, 2023)
	if err != nil || v == nil || v.FYStartDate != "2023-07-01" || v.FYEndDate != "2024-06-30" || !v.Pack.DormantYear ||
		v.SignOff.DormantAttestation == "" || v.Pack.ComparativesSource != ComparativesFirstYear {
		t.Fatalf("dormant version: %+v %v", v, err)
	}
	wantReasons(t, sqlDB, "2024-06", "year_close 2023")
	wantReasons(t, sqlDB, "2024-07")

	// FY 2024 (2024-07-01 – 2025-06-30) trades across the calendar year.
	acc1910, acc4000, acc6100 := accountID(t, sqlDB, "1910"), accountID(t, sqlDB, "4000"), accountID(t, sqlDB, "6100")
	for _, line := range []struct {
		date          string
		debit, credit int64
	}{{"2024-09-15", acc1910, acc4000}, {"2025-03-15", acc6100, acc1910}} {
		if err = postLines(sqlDB, line.date, line.debit, line.credit); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = PostYearEndClosing(ctx, sqlDB, 2024, admin); err != nil {
		t.Fatal(err)
	}
	rd, err := GetReadiness(ctx, sqlDB, 2024, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if vg := rd.Gate(GateVAT); vg.Status != GateFail || !strings.Contains(vg.Detail, "2024-Q3") || !strings.Contains(vg.Detail, "2025-Q2") || strings.Contains(vg.Detail, "2024-Q2") {
		t.Fatalf("non-calendar VAT gate: %+v", vg)
	}
	if rd.ComparativesSource != ComparativesSealedVersion {
		t.Fatalf("comparatives source %q", rd.ComparativesSource)
	}
	if err = LockYear(ctx, sqlDB, 2024, admin, readySeal(t, sqlDB, 2024, admin, SealInput{})); err != nil {
		t.Fatalf("non-calendar seal: %v", err)
	}
	v, err = GetActiveStatementVersion(ctx, sqlDB, 2024)
	if err != nil || v == nil || v.Pack.Comparatives == nil || v.Pack.Comparatives.Version != 1 || v.Pack.Comparatives.FYEndDate != "2024-06-30" {
		t.Fatalf("FY 2024 comparatives: %+v %v", v, err)
	}
	wantReasons(t, sqlDB, "2024-07", "year_close 2024")
	wantReasons(t, sqlDB, "2025-06", "year_close 2024")
	filings, err := GetStatutoryFilings(ctx, sqlDB, 2024, time.Now())
	if err != nil || filings[0].DueDate != "2025-10-31" || filings[1].DueDate != "2026-03-02" {
		t.Fatalf("non-calendar filing due dates: %+v %v", filings, err)
	}
}

func TestSealedPackIsImmutableAndReopenSupersedes(t *testing.T) {
	ctx := context.Background()
	sqlDB, admin := setupLockTrace(t)
	if _, err := PostYearEndDepreciation(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	in := readySeal(t, sqlDB, 2025, admin, SealInput{Audited: true, AuditorName: "Tarkastus Oy, KHT", AuditorReportOn: signDate("2025-12-31")})
	res, err := SealYear(ctx, sqlDB, 2025, admin, in)
	if err != nil || res.Version != 1 || res.PackHash == "" {
		t.Fatalf("seal: %+v %v", res, err)
	}
	v, err := GetActiveStatementVersion(ctx, sqlDB, 2025)
	if err != nil || v == nil {
		t.Fatal(err)
	}
	var packJSON string
	_ = sqlDB.QueryRow(`SELECT pack_json FROM statement_versions WHERE id = ?`, v.ID).Scan(&packJSON)
	sum := sha256.Sum256([]byte(packJSON))
	if !v.Verified || hex.EncodeToString(sum[:]) != v.PackHash || v.ReviewDigest != in.ReviewDigest || v.LedgerDigest == "" ||
		v.StatementsHash == "" || v.NotesHash == "" || v.SignOffHash == "" || v.ComparativesHash == "" ||
		!v.SignOff.Audited || v.SignOff.Preparer != "Test Preparer" || v.Pack.Notes.AccountingPrinciples == "" {
		t.Fatalf("sealed version: %+v", v)
	}
	// Notes cannot change while sealed, through the API or SQL.
	notes, _ := GetYearEndNotes(ctx, sqlDB, 2025)
	notes.Commitments = "changed after seal"
	wantLock(t, SaveYearEndNotes(ctx, sqlDB, notes, admin), ledger.LockYearClose, "2025")
	if _, err = sqlDB.Exec(`UPDATE year_end_notes SET commitments = 'sql edit' WHERE year = 2025`); err == nil {
		t.Fatal("sealed notes accepted an SQL update")
	}
	for _, stmt := range []string{
		`UPDATE statement_versions SET pack_json = '{}' WHERE id = 1`,
		`UPDATE statement_versions SET superseded_at = '2026-01-01', supersede_reason = 'x', pack_hash = 'x' WHERE id = 1`,
		`DELETE FROM statement_versions`,
	} {
		if _, err = sqlDB.Exec(stmt); err == nil {
			t.Fatalf("statement version accepted %s", stmt)
		}
	}
	if again, sealErr := SealYear(ctx, sqlDB, 2025, admin, in); sealErr != nil || !again.AlreadySealed || again.Version != 1 {
		t.Fatalf("repeated seal: %+v %v", again, err)
	}

	// Reopen needs an admin and a reason, is audited and supersedes the version.
	if err = ReopenYear(ctx, sqlDB, 2025, admin, " "); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("reopen without reason: %v", err)
	}
	if err = ReopenYear(ctx, sqlDB, 2025, createMember(t, sqlDB), "x"); !errors.Is(err, ledger.ErrAdminRequired) {
		t.Fatalf("reopen by member: %v", err)
	}
	if err = ReopenYear(ctx, sqlDB, 2025, admin, "Auditor found a missing commitment"); err != nil {
		t.Fatal(err)
	}
	var auditUser int64
	if err = sqlDB.QueryRow(`SELECT user_id FROM audit_log WHERE action = 'yearend_reopened' AND detail LIKE '%missing commitment%'`).Scan(&auditUser); err != nil || auditUser != *admin {
		t.Fatalf("reopen audit: %d %v", auditUser, err)
	}
	if active, _ := GetActiveStatementVersion(ctx, sqlDB, 2025); active != nil {
		t.Fatalf("active version after reopen: %+v", active)
	}
	if err = SaveYearEndNotes(ctx, sqlDB, notes, admin); err != nil {
		t.Fatalf("notes after reopen: %v", err)
	}
	res, err = SealYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{}))
	if err != nil || res.Version != 2 {
		t.Fatalf("reseal: %+v %v", res, err)
	}
	versions, err := ListStatementVersions(ctx, sqlDB, 2025)
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[1].Superseded != true ||
		versions[1].SupersedeReason != "Auditor found a missing commitment" || !versions[1].Verified ||
		versions[1].Pack.Notes.Commitments == "changed after seal" || versions[0].Pack.Notes.Commitments != "changed after seal" {
		t.Fatalf("versions: %+v %v", versions, err)
	}
}

func TestStatutoryHandoffsAreSeparateAndNeverInferred(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupReportsDB(t)
	admin := attestor(t, sqlDB, nil)
	if _, err := sqlDB.Exec(`UPDATE company SET vat_registered = 0`); err != nil {
		t.Fatal(err)
	}
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, FilingInput{Year: 2025, Kind: FilingKind6B, Stage: FilingPrepared, Date: "2026-02-01", UserID: admin}); !errors.Is(err, ErrNoStatementVersion) {
		t.Fatalf("filing before seal: %v", err)
	}
	if err := postLines(sqlDB, "2025-04-01", accountID(t, sqlDB, "1910"), accountID(t, sqlDB, "4000")); err != nil {
		t.Fatal(err)
	}
	if _, err := PostYearEndClosing(ctx, sqlDB, 2025, admin); err != nil {
		t.Fatal(err)
	}
	if err := LockYear(ctx, sqlDB, 2025, admin, readySeal(t, sqlDB, 2025, admin, SealInput{})); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := tax.SyncDeadlines(ctx, sqlDB, now); err != nil {
		t.Fatal(err)
	}
	// Printing, rebuilding and exporting the books never file anything.
	if _, _, _, err := BuildStatementPack(ctx, sqlDB, 2025, now); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteBooksExport(ctx, sqlDB, &bytes.Buffer{}, BooksExportRequest{Year: 2025}, now); err != nil {
		t.Fatal(err)
	}
	state := func() (string, string) {
		t.Helper()
		f, err := GetStatutoryFilings(ctx, sqlDB, 2025, now)
		if err != nil {
			t.Fatal(err)
		}
		return f[0].State, f[1].State
	}
	deadline := func(kind string) tax.Deadline {
		t.Helper()
		list, err := tax.ListDeadlines(ctx, sqlDB)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range list {
			if d.Kind == kind && d.Period == "2025" {
				return d
			}
		}
		t.Fatalf("no %s deadline", kind)
		return tax.Deadline{}
	}
	if s6b, sprh := state(); s6b != FilingPending || sprh != FilingPending {
		t.Fatalf("states after print/export: %s %s", s6b, sprh)
	}
	d6b := deadline("6b")
	if d6b.Status != "open" {
		t.Fatalf("6B deadline after print: %+v", d6b)
	}
	if _, err := tax.SetDeadlineStatus(ctx, sqlDB, d6b.ID, true, admin); !errors.Is(err, tax.ErrStatutoryDeadlineMustRecordFiling) {
		t.Fatalf("manual 6B done: %v", err)
	}

	in := FilingInput{Year: 2025, Kind: FilingKind6B, Stage: FilingPrepared, Date: "2026-02-01", UserID: admin}
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, in); err != nil {
		t.Fatal(err)
	}
	if s6b, _ := state(); s6b != FilingPrepared || deadline("6b").Status != "open" || deadline("6b").FilingStage != tax.FilingStagePrepared {
		t.Fatalf("prepared 6B: %s %+v", s6b, deadline("6b"))
	}
	in.Stage, in.Channel = FilingSubmitted, "omavero"
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, in); !errors.Is(err, ErrFilingEvidenceRequired) {
		t.Fatalf("submission without reference: %v", err)
	}
	in.Reference = "VERO-2026-123"
	in.Channel = "ytj"
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, in); !errors.Is(err, ErrInvalidFiling) {
		t.Fatalf("6B via YTJ: %v", err)
	}
	in.Channel = "omavero"
	accept := in
	accept.Stage, accept.Channel = FilingAccepted, ""
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, accept); !errors.Is(err, ErrFilingOrder) {
		t.Fatalf("acceptance before submission: %v", err)
	}
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, in); err != nil {
		t.Fatal(err)
	}
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, in); err != nil {
		t.Fatalf("identical repeat: %v", err)
	}
	other := in
	other.Reference = "different"
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, other); !errors.Is(err, ErrFilingRecorded) {
		t.Fatalf("conflicting repeat: %v", err)
	}
	if s6b, sprh := state(); s6b != FilingSubmitted || sprh != FilingPending {
		t.Fatalf("after 6B submission: %s %s", s6b, sprh)
	}
	if d := deadline("6b"); d.Status != "done" || d.FilingStage != tax.FilingStageSubmitted {
		t.Fatalf("6B deadline after submission: %+v", d)
	}
	if d := deadline("prh"); d.Status != "open" {
		t.Fatalf("PRH deadline after 6B: %+v", d)
	}
	if _, err := tax.SetDeadlineStatus(ctx, sqlDB, deadline("6b").ID, false, admin); !errors.Is(err, tax.ErrStatutoryDeadlineMustRecordFiling) {
		t.Fatalf("undo evidenced 6B deadline: %v", err)
	}
	accept.Reference = "Decision 2026-05"
	accept.Date = "2026-03-01"
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, accept); err != nil {
		t.Fatal(err)
	}

	prh := FilingInput{Year: 2025, Kind: FilingKindPRH, Stage: FilingSubmitted, Channel: "ytj", Date: "2026-03-10", Reference: "PRH-1", UserID: admin}
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, prh); !errors.Is(err, ErrAdoptionRequired) {
		t.Fatalf("PRH before adoption: %v", err)
	}
	if err := RecordAdoption(ctx, sqlDB, AdoptionInput{Year: 2025, AdoptedOn: "2025-12-01", UserID: admin}); !errors.Is(err, ErrInvalidAdoption) {
		t.Fatalf("adoption before approval: %v", err)
	}
	if err := RecordAdoption(ctx, sqlDB, AdoptionInput{Year: 2025, AdoptedOn: "2026-03-05", Note: "AGM minutes §4", UserID: admin}); err != nil {
		t.Fatal(err)
	}
	if err := RecordStatutoryFiling(ctx, sqlDB, nil, prh); err != nil {
		t.Fatal(err)
	}
	if s6b, sprh := state(); s6b != FilingAccepted || sprh != FilingSubmitted {
		t.Fatalf("final states: %s %s", s6b, sprh)
	}
	for _, action := range []string{"yearend_filing_prepared", "yearend_filing_submitted", "yearend_filing_accepted", "yearend_statements_adopted"} {
		var n int
		if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil || n == 0 {
			t.Fatalf("audit %s: %d %v", action, n, err)
		}
	}
	if _, err := sqlDB.Exec(`UPDATE statutory_filing_events SET reference = 'x'`); err == nil {
		t.Fatal("filing evidence accepted an update")
	}
}
