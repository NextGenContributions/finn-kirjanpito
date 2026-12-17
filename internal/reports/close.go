package reports

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

// Readiness gate keys, in checklist order. Every gate blocks the seal until
// it passes, is attested (only where the law leaves the matter to the
// preparer's judgement) or does not apply.
const (
	GateYearEnded        = "year_ended"
	GateTrialBalance     = "trial_balance"
	GateBalanceSpec      = "balance_specification"
	GateClosing          = "closing"
	GateVAT              = "vat"
	GateBank             = "bank"
	GatePurchaseEvidence = "purchase_evidence"
	GateFixedAssets      = "fixed_assets"
	GateAccruals         = "accruals"
	GateTax              = "tax"
	GateComparatives     = "comparatives"
	GateNotes            = "notes"
)

// Gate statuses.
const (
	GatePass          = "pass"
	GateFail          = "fail"
	GateAttested      = "attested"
	GateNotApplicable = "not_applicable"
)

// Comparatives sources recorded in a statement pack.
const (
	ComparativesFirstYear     = "first_year"
	ComparativesSealedVersion = "sealed_version"
	ComparativesLedger        = "ledger_attested"
)

var (
	// ErrYearNotReady matches a *ReadinessError.
	ErrYearNotReady = errors.New("financial year is not ready to seal")
	// ErrGateNotAttestable indicates the gate passes already or the law does not allow an override for its current state.
	ErrGateNotAttestable = errors.New("this readiness gate cannot be attested in its current state")
	// ErrAttestationNotFound indicates there is no active attestation to withdraw.
	ErrAttestationNotFound = errors.New("no active attestation for this gate")
	// ErrActorRequired indicates an attestation or sign-off needs a signed-in user.
	ErrActorRequired = errors.New("a signed-in user must record this")
	// ErrAttestationLength indicates an over-long attestation reason.
	ErrAttestationLength = errors.New("attestation reason is limited to 1000 characters")
)

// ReadinessError names every failing gate that refuses the seal.
type ReadinessError struct {
	Year    int
	Failing []string
}

func (e *ReadinessError) Error() string {
	return fmt.Sprintf("financial year %d is not ready to seal; failing gates: %s", e.Year, strings.Join(e.Failing, ", "))
}

// Is reports ErrYearNotReady.
func (e *ReadinessError) Is(target error) bool { return target == ErrYearNotReady }

// Attestation is a preparer's recorded judgement that overrides one gate for
// exactly the facts in Basis.
type Attestation struct {
	ID         int64  `json:"id"`
	Year       int    `json:"year"`
	Gate       string `json:"gate"`
	Reason     string `json:"reason"`
	Basis      string `json:"basis"`
	AttestedBy string `json:"attested_by"`
	AttestedAt string `json:"attested_at"`
}

// ReadinessGate is one blocking close check computed from the books.
type ReadinessGate struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	Passed bool   `json:"passed"`
	// Attestable is set when the gate fails and its current state may be
	// overridden by a reasoned attestation; ReviewRequired when the gate
	// always needs one (a review cannot be inferred from data).
	Attestable     bool   `json:"attestable"`
	ReviewRequired bool   `json:"review_required"`
	Why            string `json:"why"`
	Detail         string `json:"detail"`
	DetailKey      string `json:"-"`
	DetailArgs     []any  `json:"-"`
	FixURL         string `json:"fix_url"`
	// Basis is the fact string an attestation must match.
	Basis            string       `json:"basis,omitempty"`
	Attestation      *Attestation `json:"attestation,omitempty"`
	AttestationStale bool         `json:"attestation_stale"`
}

// ReadinessWarning is a non-blocking observation.
type ReadinessWarning struct {
	Key        string `json:"key"`
	Detail     string `json:"detail"`
	DetailKey  string `json:"-"`
	DetailArgs []any  `json:"-"`
	FixURL     string `json:"fix_url"`
}

// Readiness is the closing checklist of a financial year.
type Readiness struct {
	Year        int                `json:"year"`
	FYStartDate string             `json:"fy_start_date"`
	FYEndDate   string             `json:"fy_end_date"`
	Gates       []ReadinessGate    `json:"gates"`
	Warnings    []ReadinessWarning `json:"warnings"`
	Ready       bool               `json:"ready"`
	Failing     []string           `json:"failing"`
	Sealed      bool               `json:"sealed"`
	// DormantYear means nothing to close: the seal needs a dormant-year attestation.
	DormantYear bool `json:"dormant_year"`
	// ComparativesSource tells where the prior-year figures come from.
	ComparativesSource string `json:"comparatives_source"`
	balanceSpec        *BalanceSpecification
}

// Gate returns the gate with key, or a zero gate.
func (r Readiness) Gate(key string) ReadinessGate {
	for _, g := range r.Gates {
		if g.Key == key {
			return g
		}
	}
	return ReadinessGate{}
}

// attestableGates may be overridden by a reasoned attestation.
var attestableGates = map[string]bool{
	GateVAT: true, GateBank: true, GatePurchaseEvidence: true, GateFixedAssets: true,
	GateAccruals: true, GateTax: true, GateComparatives: true,
}

// IsAttestableGate reports whether gate accepts attestations at all.
func IsAttestableGate(gate string) bool { return attestableGates[gate] }

func newGate(key string) ReadinessGate {
	return ReadinessGate{Key: key, Why: i18n.T("en", "yearend.gate_"+key+"_why")}
}

func (g *ReadinessGate) set(status, detailKey string, args ...any) {
	g.Status = status
	g.Passed = status != GateFail
	g.DetailKey, g.DetailArgs = detailKey, args
	g.Detail = i18n.T("en", detailKey, args...)
}

func newWarning(key, fixURL, detailKey string, args ...any) ReadinessWarning {
	return ReadinessWarning{Key: key, FixURL: fixURL, DetailKey: detailKey, DetailArgs: args, Detail: i18n.T("en", detailKey, args...)}
}

func eur(cents int64) string { return money.FormatEUR(cents, "en") }

// GetReadiness computes the closing checklist of fyYear from the books.
func GetReadiness(ctx context.Context, q ledger.Querier, fyYear int, now time.Time) (Readiness, error) {
	return reportSnapshot(ctx, q, func(q ledger.Querier) (Readiness, error) {
		return getReadiness(ctx, q, fyYear, now)
	})
}

func getReadiness(ctx context.Context, q ledger.Querier, fyYear int, now time.Time) (Readiness, error) {
	st, err := GetYearEndStatus(ctx, q, fyYear)
	if err != nil {
		return Readiness{}, err
	}
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return Readiness{}, err
	}
	rd := Readiness{Year: fyYear, FYStartDate: st.FYStartDate, FYEndDate: st.FYEndDate, Sealed: st.YearLocked}
	start, end := st.FYStartDate, st.FYEndDate
	yearURL := fmt.Sprintf("/year-end/%d", fyYear)

	// 1. The year has ended.
	g := newGate(GateYearEnded)
	if today := now.UTC().Format(time.DateOnly); end >= today {
		g.set(GateFail, "yearend.gd_year_open", end)
	} else {
		g.set(GatePass, "yearend.gd_year_ended", end)
	}
	rd.Gates = append(rd.Gates, g)

	// 2. Trial balance and balance sheet balance at the year end.
	g = newGate(GateTrialBalance)
	g.FixURL = "/reports/trial-balance"
	tb, err := BuildTrialBalance(ctx, q, end)
	if err != nil {
		return Readiness{}, err
	}
	bs, err := PMABalanceSheet(ctx, q, end)
	if err != nil {
		return Readiness{}, err
	}
	args := []any{eur(tb.TotalDebitCents), eur(tb.TotalCreditCents), eur(bs.TotalAssetsCents), eur(bs.TotalEquityAndLiabilities)}
	if tb.Balanced && bs.Balanced {
		g.set(GatePass, "yearend.gd_tb_balanced", args...)
	} else {
		g.set(GateFail, "yearend.gd_tb_unbalanced", args...)
	}
	rd.Gates = append(rd.Gates, g)

	company, err := invoicing.LoadCompanyProfile(ctx, q)
	if err != nil {
		return Readiness{}, err
	}
	spec, err := buildBalanceSpecification(ctx, q, company, fyYear, start, end, tb, bs)
	if err != nil {
		return Readiness{}, err
	}
	rd.balanceSpec = &spec
	g = newGate(GateBalanceSpec)
	g.FixURL = yearURL + "/balance-specification"
	if spec.Reconciled {
		g.set(GatePass, "balance_spec.gate_pass")
	} else {
		g.set(GateFail, "balance_spec.gate_fail")
	}
	rd.Gates = append(rd.Gates, g)

	// 3. Closing entry posted and still valid, or nothing to close.
	g = newGate(GateClosing)
	g.FixURL = yearURL + "?stage=review#closing"
	fyStart, _ := tax.FinancialYearBounds(fyYear, cal.FYStartMonth)
	priorOpen, err := priorPLOpen(ctx, q, fyStart)
	if err != nil {
		return Readiness{}, err
	}
	switch {
	case priorOpen:
		g.set(GateFail, "yearend.gd_closing_prior_open")
	case st.ClosingDone && st.ClosingStale:
		g.set(GateFail, "yearend.gd_closing_stale")
	case st.ClosingDone:
		g.set(GatePass, "yearend.gd_closing_done", derefID(st.ClosingEntryID))
	case st.NothingToClose:
		rd.DormantYear = true
		g.set(GatePass, "yearend.gd_closing_dormant")
	default:
		g.set(GateFail, "yearend.gd_closing_missing")
	}
	rd.Gates = append(rd.Gates, g)

	// 4. VAT.
	g, warnings, err := vatGate(ctx, q, cal, start, end, now)
	if err != nil {
		return Readiness{}, err
	}
	rd.Gates = append(rd.Gates, g)
	rd.Warnings = append(rd.Warnings, warnings...)

	// 5. Bank reconciliation.
	g, warning, err := bankGate(ctx, q, start, end)
	if err != nil {
		return Readiness{}, err
	}
	rd.Gates = append(rd.Gates, g)
	if warning != nil {
		rd.Warnings = append(rd.Warnings, *warning)
	}

	// 6. Purchase and journal evidence.
	g = newGate(GatePurchaseEvidence)
	var unsupported int64
	if err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM journal_entries j
		WHERE j.source_type = 'manual' AND j.date >= ? AND j.date <= ? AND trim(j.support_reference) = ''
		  AND NOT EXISTS (SELECT 1 FROM vouchers v WHERE v.journal_entry_id = j.id)`, start, end).Scan(&unsupported); err != nil {
		return Readiness{}, fmt.Errorf("count unsupported entries: %w", err)
	}
	missing := int64(st.MissingReceiptsCount)
	g.FixURL = "/purchases"
	if missing == 0 && unsupported > 0 {
		g.FixURL = "/journal"
	}
	if missing == 0 && unsupported == 0 {
		g.set(GatePass, "yearend.gd_evidence_ok")
	} else {
		g.Attestable = true
		g.Basis = fmt.Sprintf("missing=%d;unsupported=%d", missing, unsupported)
		g.set(GateFail, "yearend.gd_evidence_missing", missing, unsupported)
	}
	rd.Gates = append(rd.Gates, g)

	// 7. Fixed assets register and depreciation.
	g, err = fixedAssetsGate(ctx, q, fyYear, start, end, st, bs)
	if err != nil {
		return Readiness{}, err
	}
	g.FixURL = fmt.Sprintf("/assets?year=%d", fyYear)
	rd.Gates = append(rd.Gates, g)

	is, err := PMAIncomeStatement(ctx, q, start, end)
	if err != nil {
		return Readiness{}, err
	}

	// 8. Accruals (jaksotukset) review.
	g = newGate(GateAccruals)
	g.FixURL = "/accruals"
	if st.PendingAccrualPeriods > 0 {
		g.set(GateFail, "schedules.accrual_pending", st.PendingAccrualPeriods)
	} else {
		schedules, listErr := ledger.ListAccruals(ctx, q, 0, start, end)
		if listErr != nil {
			return Readiness{}, listErr
		}
		paper, encodeErr := json.Marshal(schedules)
		if encodeErr != nil {
			return Readiness{}, encodeErr
		}
		g.Attestable, g.ReviewRequired = true, true
		g.Basis = fmt.Sprintf("manual=%d;result=%d;schedules=%x", st.ManualAccrualsCount, is.NetProfitCents, sha256.Sum256(paper))
		g.set(GateFail, "schedules.accrual_review", len(schedules), st.ManualAccrualsCount, eur(is.NetProfitCents))
	}
	rd.Gates = append(rd.Gates, g)

	// 9. Income tax workpaper: a recorded workpaper that still matches the
	// books passes; otherwise the reviewed manual attestation path remains.
	g, err = incomeTaxGate(ctx, q, fyYear, is, now)
	if err != nil {
		return Readiness{}, err
	}
	rd.Gates = append(rd.Gates, g)
	if is.PreTaxProfitCents > 0 && is.IncomeTaxesCents == 0 && g.Status != GatePass {
		rd.Warnings = append(rd.Warnings, newWarning("no_income_tax", g.FixURL, "yearend.gw_no_income_tax", eur(is.PreTaxProfitCents)))
	}

	// 10. Prior-year comparatives.
	g, source, err := comparativesGate(ctx, q, cal, fyYear, start)
	if err != nil {
		return Readiness{}, err
	}
	rd.ComparativesSource = source
	rd.Gates = append(rd.Gates, g)

	// 11. Notes.
	g = newGate(GateNotes)
	g.FixURL = yearURL + "?stage=statements#notes"
	notes, err := GetYearEndNotes(ctx, q, fyYear)
	if err != nil {
		return Readiness{}, err
	}
	if notes.Saved && strings.TrimSpace(notes.AccountingPrinciples) != "" {
		g.set(GatePass, "yearend.gd_notes_ok")
	} else {
		g.set(GateFail, "yearend.gd_notes_missing")
	}
	rd.Gates = append(rd.Gates, g)

	// Non-blocking warnings.
	var drafts int64
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales_invoices WHERE status = 'draft' AND date >= ? AND date <= ?`,
		start, end).Scan(&drafts); err != nil {
		return Readiness{}, fmt.Errorf("count draft sales: %w", err)
	}
	if drafts > 0 {
		rd.Warnings = append(rd.Warnings, newWarning("draft_sales", "/sales", "yearend.gw_draft_sales", drafts))
	}
	var purchaseDrafts int64
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM purchase_drafts WHERE status IN ('draft', 'staged')`).Scan(&purchaseDrafts); err != nil {
		return Readiness{}, fmt.Errorf("count purchase drafts: %w", err)
	}
	if purchaseDrafts > 0 {
		rd.Warnings = append(rd.Warnings, newWarning("purchase_drafts", "/purchases", "yearend.gw_purchase_drafts", purchaseDrafts))
	}
	openingWarns, owErr := openingWarnings(ctx, q, start, end)
	if owErr != nil {
		return Readiness{}, owErr
	}
	rd.Warnings = append(rd.Warnings, openingWarns...)
	if rd.DormantYear && !rd.Sealed {
		rd.Warnings = append(rd.Warnings, newWarning("dormant", yearURL+"?stage=signoff", "yearend.gw_dormant"))
	}

	if err := applyAttestations(ctx, q, &rd); err != nil {
		return Readiness{}, err
	}
	rd.Ready = true
	for _, gate := range rd.Gates {
		if !gate.Passed {
			rd.Ready = false
			rd.Failing = append(rd.Failing, gate.Key)
		}
	}
	return rd, nil
}

func bankGate(ctx context.Context, q ledger.Querier, start, end string) (ReadinessGate, *ReadinessWarning, error) {
	g := newGate(GateBank)
	g.FixURL = "/bank"
	var unmatched, unmatchedSum, ignored int64
	// A partly allocated row stays open for its unapplied remainder only.
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE matched_type=''),
		COALESCE(SUM(amount_cents - (CASE WHEN amount_cents < 0 THEN -1 ELSE 1 END) *
			COALESCE((SELECT SUM(a.bank_amount_cents) FROM payment_allocations a WHERE a.bank_txn_id=t.id AND a.reversal_entry_id IS NULL), 0))
			FILTER (WHERE matched_type=''), 0),
		COUNT(*) FILTER (WHERE matched_type='ignored')
		FROM bank_transactions t
		WHERE deleted_at IS NULL AND matched_type IN ('', 'ignored') AND date BETWEEN ?1 AND ?2`,
		start, end).Scan(&unmatched, &unmatchedSum, &ignored); err != nil {
		return g, nil, fmt.Errorf("count unreconciled bank rows: %w", err)
	}
	imports, differences, err := bankStatementDifferences(ctx, q, start, end)
	if err != nil {
		return g, nil, err
	}
	switch {
	case ignored > 0 || len(differences) > 0:
		g.Attestable = true
		g.Basis = fmt.Sprintf("unmatched=%d;sum=%d;ignored=%d;statements=%s", unmatched, unmatchedSum, ignored, strings.Join(differences, ","))
		g.set(GateFail, "yearend.gd_bank_review", unmatched, eur(unmatchedSum), ignored, len(differences))
	case unmatched > 0:
		g.Attestable = true
		g.Basis = fmt.Sprintf("unmatched=%d;sum=%d", unmatched, unmatchedSum)
		g.set(GateFail, "yearend.gd_bank_open", unmatched, eur(unmatchedSum))
	default:
		g.set(GatePass, "yearend.gd_bank_ok")
	}
	if imports == 0 {
		var movements bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM postings p
			JOIN journal_entries j ON j.id=p.entry_id JOIN accounts a ON a.id=p.account_id
			WHERE a.code='1910' AND j.date BETWEEN ? AND ?)`, start, end).Scan(&movements); err != nil {
			return g, nil, fmt.Errorf("check movements without bank statements: %w", err)
		}
		if movements {
			w := newWarning("bank_without_statements", g.FixURL, "yearend.gw_bank_without_statements")
			return g, &w, nil
		}
	}
	return g, nil, nil
}

func bankStatementDifferences(ctx context.Context, q ledger.Querier, start, end string) (int, []string, error) {
	rows, err := q.QueryContext(ctx, `SELECT i.id, COALESCE(i.source_difference_cents,0), i.statement_closing_cents,
		i.explained_ledger_cents, (SELECT COALESCE(SUM(p.debit_cents-p.credit_cents),0)
			FROM postings p JOIN accounts a ON a.id=p.account_id JOIN journal_entries j ON j.id=p.entry_id
			WHERE a.code='1910' AND (i.period_end='' OR j.date<=i.period_end))
		FROM bank_imports i WHERE i.deleted_at IS NULL AND (
			(i.period_start<>'' AND i.period_start<=?2 AND i.period_end>=?1)
			OR EXISTS (SELECT 1 FROM bank_transactions t WHERE t.import_id=i.id AND t.deleted_at IS NULL AND t.date BETWEEN ?1 AND ?2))
		ORDER BY i.id`, start, end)
	if err != nil {
		return 0, nil, fmt.Errorf("query bank statements for close: %w", err)
	}
	defer rows.Close()
	var count int
	var differences []string
	for rows.Next() {
		var id, source, cutoff int64
		var closing, explained sql.NullInt64
		if err := rows.Scan(&id, &source, &closing, &explained, &cutoff); err != nil {
			return 0, nil, fmt.Errorf("read bank statement for close: %w", err)
		}
		count++
		if (source != 0 || (closing.Valid && closing.Int64 != cutoff)) && (!explained.Valid || explained.Int64 != cutoff) {
			statement := "-"
			if closing.Valid {
				statement = fmt.Sprint(closing.Int64)
			}
			differences = append(differences, fmt.Sprintf("%d:ledger=%d/closing=%s/source_diff=%d", id, cutoff, statement, source))
		}
	}
	return count, differences, rows.Err()
}

func incomeTaxGate(ctx context.Context, q ledger.Querier, fyYear int, is IncomeStatementReport, now time.Time) (ReadinessGate, error) {
	g := newGate(GateTax)
	g.FixURL = fmt.Sprintf("/year-end/%d/income-tax", fyYear)
	g.Attestable, g.ReviewRequired = true, true
	g.Basis = fmt.Sprintf("pretax=%d;tax=%d", is.PreTaxProfitCents, is.IncomeTaxesCents)
	wp, err := BuildIncomeTaxWorkpaper(ctx, q, fyYear, now)
	switch {
	case errors.Is(err, tax.ErrCorpTaxYear):
	case err != nil:
		return g, err
	case wp.Recorded != nil && !wp.RecordedStale:
		g.Attestable, g.ReviewRequired = false, false
		g.set(GatePass, "incometax.gd_recorded", wp.Recorded.ID, eur(wp.Recorded.TaxCents), optionalEntry(wp.Recorded.JournalEntryID))
		return g, nil
	case wp.Recorded != nil:
		g.Basis += ";workpaper_stale=" + wp.Digest
		g.set(GateFail, "incometax.gd_stale", wp.Recorded.ID)
		return g, nil
	}
	g.set(GateFail, "yearend.gd_tax_review", eur(is.PreTaxProfitCents), eur(is.IncomeTaxesCents))
	return g, nil
}

func derefID(id *int64) int64 {
	if id == nil {
		return 0
	}
	return *id
}

// vatGate requires every VAT return ending in the year to be confirmed
// (a confirmed nil return counts) and no unclassified VAT or conflict in any
// overlapping period. Returns that end after the year end are not yet due as
// part of this close and are reported as warnings.
func vatGate(ctx context.Context, q ledger.Querier, cal tax.Calendar, start, end string, now time.Time) (ReadinessGate, []ReadinessWarning, error) {
	g := newGate(GateVAT)
	g.FixURL = "/vat"
	if !cal.VATRegistered && cal.VATEndDate == "" {
		g.set(GateNotApplicable, "yearend.gd_vat_na")
		return g, nil, nil
	}
	startT, _ := time.Parse(time.DateOnly, start)
	endT, _ := time.Parse(time.DateOnly, end)
	years := []int{startT.Year()}
	if endT.Year() != startT.Year() {
		years = append(years, endT.Year())
	}
	periods, err := cal.Periods(years, now.UTC())
	if err != nil {
		return g, nil, err
	}
	var unconfirmed, unclassified, conflicts, later []string
	confirmed := 0
	for i := len(periods) - 1; i >= 0; i-- {
		p := periods[i]
		pStart, pEnd := cal.ReturnBounds(p)
		if pEnd < start || pStart > end || pStart > pEnd {
			continue
		}
		sum, err := vat.ComputeReturn(ctx, q, p, now.UTC())
		if err != nil {
			return g, nil, err
		}
		if sum.HasUnclassifiedVAT {
			unclassified = append(unclassified, p.Code)
		}
		if sum.HistoryConflict {
			conflicts = append(conflicts, p.Code)
		}
		switch {
		case sum.IsFiled:
			confirmed++
		case pEnd <= end:
			unconfirmed = append(unconfirmed, p.Code)
		default:
			later = append(later, p.Code)
		}
	}
	var warnings []ReadinessWarning
	if len(later) > 0 {
		warnings = append(warnings, newWarning("vat_after_year_end", "/vat/"+later[0], "yearend.gw_vat_after_year_end", strings.Join(later, ", ")))
	}
	switch {
	case len(unclassified) > 0 || len(conflicts) > 0:
		problem := append(append([]string{}, unclassified...), conflicts...)
		g.FixURL = "/vat/" + problem[0]
		g.set(GateFail, "yearend.gd_vat_blocked", strings.Join(unclassified, ", "), strings.Join(conflicts, ", "))
	case len(unconfirmed) > 0:
		g.FixURL = "/vat/" + unconfirmed[0]
		g.Attestable = true
		g.Basis = "unconfirmed=" + strings.Join(unconfirmed, ",")
		g.set(GateFail, "yearend.gd_vat_unconfirmed", strings.Join(unconfirmed, ", "))
	default:
		g.set(GatePass, "yearend.gd_vat_ok", confirmed)
	}
	return g, warnings, nil
}

// fixedAssetsGate requires planned depreciation to be posted and the register
// to be reviewed against the ledger whenever the year has fixed assets.
func fixedAssetsGate(ctx context.Context, q ledger.Querier, fyYear int, start, end string, st YearEndStatus, bs BalanceSheetReport) (ReadinessGate, error) {
	g := newGate(GateFixedAssets)
	assets, err := ListAssets(ctx, q, fyYear, start, end)
	if err != nil {
		return g, err
	}
	expected := map[int64]int64{}
	var count, nbv int64
	var register []AssetView
	for _, a := range assets {
		if max(a.AcquiredDate, a.OpeningDate) > end || (a.DisposedDate != "" && a.DisposedDate < start) {
			continue
		}
		count++
		register = append(register, a)
		if _, ok := expected[a.AccountID]; !ok {
			expected[a.AccountID] = 0
		}
		if a.AccumulatedAccountID != 0 {
			if _, ok := expected[a.AccumulatedAccountID]; !ok {
				expected[a.AccumulatedAccountID] = 0
			}
		}
		if a.DisposalEntryID == nil || a.DisposedDate > end {
			net := a.NetBookValueCents
			if !a.DepreciatedForYear {
				net -= a.PlannedYearCents
			}
			nbv += net
			if a.AccumulatedAccountID == 0 {
				expected[a.AccountID] += net
			} else {
				cost := a.CostCents - a.OpeningAccumulated - a.LegacyDirectCents
				expected[a.AccountID] += cost
				expected[a.AccumulatedAccountID] += net - cost
			}
		}
	}
	var gl int64
	actual := map[int64]int64{}
	for _, line := range bs.AssetLines {
		for _, acc := range line.Accounts {
			_, registered := expected[acc.AccountID]
			if line.Key == "assets_tangible" || line.Key == "assets_intangible" || registered {
				gl += acc.AmountCents
				actual[acc.AccountID] = acc.AmountCents
			}
		}
	}
	if count == 0 && gl == 0 {
		g.set(GateNotApplicable, "yearend.gd_assets_na")
		return g, nil
	}
	if st.UndepreciatedAssetsCount > 0 {
		g.set(GateFail, "yearend.gd_assets_pending", st.UndepreciatedAssetsCount)
		return g, nil
	}
	g.Attestable, g.ReviewRequired = true, true
	unreconciled := 0
	for id, amount := range actual {
		if expected[id] != amount {
			unreconciled++
		}
	}
	for id, amount := range expected {
		if _, ok := actual[id]; !ok && amount != 0 {
			unreconciled++
		}
	}
	paper, err := json.Marshal(struct {
		Register []AssetView
		Actual   map[int64]int64
	}{register, actual})
	if err != nil {
		return g, err
	}
	g.Basis = fmt.Sprintf("assets=%d;nbv=%d;gl=%d;register=%x", count, nbv, gl, sha256.Sum256(paper))
	g.set(GateFail, "schedules.assets_review", count, eur(nbv), eur(gl), eur(gl-nbv), unreconciled)
	return g, nil
}

// comparativesGate ties the prior-year figures: from the prior year's sealed
// statement version when there is one, otherwise from the ledger with an
// attestation (statements prepared outside the app). A first financial year
// has no comparatives.
func comparativesGate(ctx context.Context, q ledger.Querier, cal tax.Calendar, fyYear int, start string) (ReadinessGate, string, error) {
	g := newGate(GateComparatives)
	g.FixURL = fmt.Sprintf("/year-end/%d", fyYear-1)
	prior, err := GetActiveStatementVersion(ctx, q, fyYear-1)
	if err != nil {
		return g, "", err
	}
	if prior == nil {
		oc, o, ocErr := openingComparatives(ctx, q, fyYear, cal.FYStartMonth)
		if ocErr != nil {
			return g, "", ocErr
		}
		if o != nil {
			g.FixURL = "/opening"
			switch {
			case oc == nil:
				g.Attestable = true
				g.Basis = fmt.Sprintf("opening=%d;cutover=%s;no_prior_balance_sheet", o.ID, o.CutoverDate)
				g.set(GateFail, "yearend.gd_comparatives_opening_mid_year", o.ID, o.CutoverDate, fyYear-1)
			case len(o.Input.Comparatives) == 0:
				g.Attestable = true
				g.Basis = fmt.Sprintf("opening=%d;figures=%s", o.ID, shortHash(oc.figures()))
				g.set(GateFail, "yearend.gd_comparatives_opening_no_pnl", o.ID, fyYear-1)
			default:
				g.set(GatePass, "yearend.gd_comparatives_opening", fyYear-1, o.ID)
			}
			return g, ComparativesOpening, nil
		}
		first, firstErr := isFirstFinancialYear(ctx, q, cal, start)
		if firstErr != nil {
			return g, "", firstErr
		}
		if first {
			g.set(GateNotApplicable, "yearend.gd_comparatives_first")
			return g, ComparativesFirstYear, nil
		}
	}
	live, err := buildComparatives(ctx, q, fyYear-1, cal.FYStartMonth)
	if err != nil {
		return g, "", err
	}
	if prior != nil {
		if prior.Pack.figures() != live.figures() {
			g.set(GateFail, "yearend.gd_comparatives_changed", fyYear-1, prior.Version)
		} else {
			g.set(GatePass, "yearend.gd_comparatives_sealed", fyYear-1, prior.Version)
		}
		return g, ComparativesSealedVersion, nil
	}
	g.Attestable = true
	g.Basis = fmt.Sprintf("prior=%d;figures=%s", fyYear-1, shortHash(live.figures()))
	g.set(GateFail, "yearend.gd_comparatives_unsealed", fyYear-1)
	return g, ComparativesLedger, nil
}

// isFirstFinancialYear reports a year with no earlier bookkeeping.
func isFirstFinancialYear(ctx context.Context, q ledger.Querier, cal tax.Calendar, start string) (bool, error) {
	if cal.BookStartDate != "" && cal.BookStartDate >= start {
		return true, nil
	}
	var earlier bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM journal_entries WHERE date < ?)`, start).Scan(&earlier); err != nil {
		return false, fmt.Errorf("check earlier entries: %w", err)
	}
	return !earlier, nil
}

func applyAttestations(ctx context.Context, q ledger.Querier, rd *Readiness) error {
	active, err := activeAttestations(ctx, q, rd.Year)
	if err != nil {
		return err
	}
	for i := range rd.Gates {
		g := &rd.Gates[i]
		a, ok := active[g.Key]
		if !ok {
			continue
		}
		g.Attestation = &a
		if g.Status != GateFail {
			continue
		}
		if g.Attestable && a.Basis == g.Basis {
			g.Status, g.Passed = GateAttested, true
		} else {
			g.AttestationStale = true
		}
	}
	return nil
}

func activeAttestations(ctx context.Context, q ledger.Querier, fyYear int) (map[string]Attestation, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.id, a.year, a.gate, a.reason, a.basis, COALESCE(u.name, ''), a.attested_at
		FROM year_end_attestations a LEFT JOIN users u ON u.id = a.attested_by
		WHERE a.year = ? AND a.revoked_at IS NULL`, fyYear)
	if err != nil {
		return nil, fmt.Errorf("load attestations: %w", err)
	}
	defer rows.Close()
	out := map[string]Attestation{}
	for rows.Next() {
		var a Attestation
		if err := rows.Scan(&a.ID, &a.Year, &a.Gate, &a.Reason, &a.Basis, &a.AttestedBy, &a.AttestedAt); err != nil {
			return nil, fmt.Errorf("scan attestation: %w", err)
		}
		out[a.Gate] = a
	}
	return out, rows.Err()
}

// AttestGate records the preparer's reasoned override of one failing gate. It
// covers exactly the gate's current facts: when the books change, the gate
// fails again until it is reviewed and attested anew. A previous attestation
// of the same gate is withdrawn in the same transaction.
func AttestGate(ctx context.Context, db *sql.DB, fyYear int, gate, reason string, userID *int64) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ledger.ErrReasonRequired
	}
	if utf8.RuneCountInString(reason) > 1000 {
		return ErrAttestationLength
	}
	if userID == nil {
		return ErrActorRequired
	}
	if !IsAttestableGate(gate) {
		return ErrGateNotAttestable
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin attest gate: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return roleErr
	}
	if err = ensureYearNotSealed(ctx, tx, fyYear); err != nil {
		return err
	}
	rd, err := GetReadiness(ctx, tx, fyYear, time.Now().UTC())
	if err != nil {
		return err
	}
	g := rd.Gate(gate)
	if !g.Attestable || g.Status == GatePass || g.Status == GateNotApplicable {
		return ErrGateNotAttestable
	}
	if g.Status == GateAttested && g.Attestation != nil && g.Attestation.Reason == reason {
		return tx.Commit()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err = tx.ExecContext(ctx, `UPDATE year_end_attestations SET revoked_at = ?, revoked_by = ?, revoke_reason = ?
		WHERE year = ? AND gate = ? AND revoked_at IS NULL`, now, userID, "superseded by a new attestation", fyYear, gate); err != nil {
		return fmt.Errorf("supersede attestation: %w", err)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO year_end_attestations (year, gate, reason, basis, attested_by, attested_at)
		VALUES (?, ?, ?, ?, ?, ?)`, fyYear, gate, reason, g.Basis, userID, now)
	if err != nil {
		return fmt.Errorf("insert attestation: %w", err)
	}
	id, _ := res.LastInsertId()
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_gate_attested", "year_end_attestations", &id,
		fmt.Sprintf("FY %d %s [%s] — %s", fyYear, gate, g.Basis, reason)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit attest gate: %w", err)
	}
	return nil
}

// WithdrawAttestation withdraws the active attestation of gate with a reason.
func WithdrawAttestation(ctx context.Context, db *sql.DB, fyYear int, gate, reason string, userID *int64) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ledger.ErrReasonRequired
	}
	if userID == nil {
		return ErrActorRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin withdraw attestation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return roleErr
	}
	if err = ensureYearNotSealed(ctx, tx, fyYear); err != nil {
		return err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM year_end_attestations WHERE year = ? AND gate = ? AND revoked_at IS NULL`,
		fyYear, gate).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAttestationNotFound
	}
	if err != nil {
		return fmt.Errorf("load attestation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE year_end_attestations SET revoked_at = ?, revoked_by = ?, revoke_reason = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), userID, reason, id); err != nil {
		return fmt.Errorf("withdraw attestation: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_gate_attestation_withdrawn", "year_end_attestations", &id,
		fmt.Sprintf("FY %d %s — %s", fyYear, gate, reason)); err != nil {
		return err
	}
	return tx.Commit()
}
