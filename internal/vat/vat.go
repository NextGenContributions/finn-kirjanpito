// Package vat computes Finnish VAT returns from signed tax events, maps them
// to the official return fields, reconciles them independently with the VAT
// ledger accounts and confirms them with an immutable snapshot.
package vat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type Period = tax.Period

var (
	ErrFilingConflict = errors.New("VAT period is incomplete, mismatched or conflicts with local filing history")
	// ErrUnclassifiedVAT indicates manual VAT postings in the period that have not been classified.
	ErrUnclassifiedVAT = errors.New("VAT period has unclassified manual VAT postings; classify them before filing")
	// ErrUnknownTaxEvent indicates a stored tax event the calculator cannot place in a box.
	ErrUnknownTaxEvent = errors.New("tax event cannot be mapped to a VAT return figure")
	// ErrBoxMismatch indicates the box mapping disagrees with the event totals (internal invariant).
	ErrBoxMismatch = errors.New("VAT return boxes do not add up to the tax events")
)

// Return statuses.
const (
	StatusConfirmed  = "confirmed"
	StatusLegacyMark = "legacy_mark"
	StatusInProgress = "in_progress"
	StatusReady      = "ready"
	StatusBlocked    = "blocked"
	StatusConflict   = "conflict"
)

func ParsePeriod(ctx context.Context, q ledger.Querier, code string) (Period, error) {
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return Period{}, err
	}
	return cal.ParsePeriod(code, time.Now().UTC())
}

// Facts is the descriptive breakdown of the period's events by rate and
// treatment. Official return fields are in ReturnSummary.Boxes; both are
// computed in one pass and checked against each other.
type Facts struct {
	SalesNet2550Cents int64
	SalesVAT2550Cents int64
	// SalesNet2400Cents/SalesVAT2400Cents hold the general rate before 1 Sep 2024.
	SalesNet2400Cents int64
	SalesVAT2400Cents int64
	SalesNet1400Cents int64
	SalesVAT1400Cents int64
	SalesNet1350Cents int64
	SalesVAT1350Cents int64
	SalesNet1000Cents int64
	SalesVAT1000Cents int64
	// SalesNetEUB2BCents is the total of EU goods and services (including legacy invoices).
	SalesNetEUB2BCents         int64
	SalesNetEUGoodsCents       int64
	SalesNetEUServicesCents    int64
	SalesNetNonEUServicesCents int64
	// SalesNetZeroCents is zero-rated plus exempt turnover (including legacy invoices).
	SalesNetZeroCents       int64
	SalesNetZeroRatedCents  int64
	SalesNetExemptCents     int64
	SalesNetOutOfScopeCents int64
	TotalSalesNetCents      int64
	SalesOutputVATCents     int64

	PurchasesDomesticNetCents int64
	// PurchasesDomesticVATCents is the deductible VAT on domestic purchases.
	PurchasesDomesticVATCents      int64
	PurchasesExemptNetCents        int64
	PurchasesOutOfScopeNetCents    int64
	PurchasesNonDeductibleVATCents int64
	// PurchasesReverseCharge* are totals over EU goods, EU services and non-EU services.
	PurchasesReverseChargeNetCents        int64
	PurchasesReverseChargeVATCents        int64
	PurchasesReverseChargeDeductibleCents int64
	PurchasesEUGoodsNetCents              int64
	PurchasesEUGoodsVATCents              int64
	PurchasesEUServicesNetCents           int64
	PurchasesEUServicesVATCents           int64
	PurchasesNonEUServicesNetCents        int64
	PurchasesNonEUServicesVATCents        int64
	TotalPurchasesNetCents                int64

	// ManualOutputVATCents/ManualInputVATCents come from classified manual VAT postings.
	ManualOutputVATCents int64
	ManualInputVATCents  int64

	TotalOutputVATCents int64
	TotalInputVATCents  int64
	NetPayableCents     int64 // >0 payable to Vero, <0 refundable
}

// ReturnSummary is the computed VAT return of one period. The web page, the
// tools, the dashboard and the CSV export all read this one structure.
type ReturnSummary struct {
	Period        Period
	VATRegistered bool
	// CalcStart/CalcEnd are the period clipped to the VAT liability interval;
	// events are selected by tax date within these inclusive bounds.
	CalcStart   string
	CalcEnd     string
	RuleVersion string

	Facts

	Boxes  []Box
	Events []EventLine

	Reconciliation        Reconciliation
	EUSalesReconciliation EUSalesReconciliation
	// Variances must be empty before the return can be confirmed.
	Variances []Variance
	Warnings  []Warning

	// Ledger2960NetCents/Ledger1918NetCents are the tax movements (settlements
	// excluded) of the standard VAT accounts, kept for older clients.
	Ledger2960NetCents  int64
	Ledger1918NetCents  int64
	LedgerVarianceCents int64
	HasLedgerVariance   bool

	// UnclassifiedVATPostings are manual VAT-account postings with no tax classification.
	// They are not summed into any box and block confirmation.
	UnclassifiedVATPostings []ledger.VATPosting
	HasUnclassifiedVAT      bool
	EventDocuments          int
	LegacyDocuments         int
	// UsedLegacyPath is set when documents without tax events (pre-P0.3) were counted.
	UsedLegacyPath bool
	legacyKeys     []string

	// InputDigest identifies exactly the reviewed inputs and figures.
	InputDigest string
	// Snapshot is the latest (active) confirmed revision, if any.
	Snapshot *Snapshot
	// Filing is the persisted lifecycle: revisions, submission and
	// acceptance evidence, and settlement of the active revision.
	Filing Filing
	// PaymentInstruction is present only for a filed, outstanding payable with
	// manually sourced Tax Administration payment details.
	PaymentInstruction *payment.AuthorityDetails

	Status          string
	IsNil           bool
	IsFiled         bool // Local deadline/lock only. Filing.Submitted reports external evidence.
	IsOverdue       bool
	HistoryConflict bool
	CanConfirm      bool
}

// Box returns the computed line for a box code.
func (s *ReturnSummary) Box(code string) Box {
	for _, b := range s.Boxes {
		if b.Code == code {
			return b
		}
	}
	return Box{}
}

// FieldCents returns the official field map (field number → cents) of
// supported fields, the form a manual MyTax entry or a snapshot uses.
func (s *ReturnSummary) FieldCents() map[string]int64 {
	out := make(map[string]int64)
	for _, b := range s.Boxes {
		if b.Field != "" && b.Supported {
			out[b.Field] = b.Cents
		}
	}
	return out
}

// Read the schedule, tax facts, ledger and filing history at the same cutoff.
// Callers such as year-end checks may already have a transaction.
func readSnapshot(ctx context.Context, q ledger.Querier) (ledger.Querier, func(), error) {
	db, ok := q.(*sql.DB)
	if !ok {
		return q, func() {}, nil
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("begin VAT return read: %w", err)
	}
	return tx, func() { _ = tx.Rollback() }, nil
}

// ComputeReturn computes the return for period as of today.
func ComputeReturn(ctx context.Context, q ledger.Querier, period Period, today time.Time) (ReturnSummary, error) {
	q, closeRead, err := readSnapshot(ctx, q)
	if err != nil {
		return ReturnSummary{}, err
	}
	defer closeRead()
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return ReturnSummary{}, err
	}
	period, err = cal.ParsePeriod(period.Code, today)
	if err != nil {
		return ReturnSummary{}, err
	}
	return compute(ctx, q, cal, period, today)
}

func compute(ctx context.Context, q ledger.Querier, cal tax.Calendar, period Period, today time.Time) (ReturnSummary, error) {
	start, end := cal.ReturnBounds(period)
	s := ReturnSummary{
		Period:        period,
		VATRegistered: cal.VATRegistered,
		CalcStart:     start,
		CalcEnd:       end,
		RuleVersion:   BoxRuleVersion,
	}
	acc := newBoxAccumulator()
	expected := make(entryChecks)

	if err := s.addTaxEvents(ctx, q, acc, expected, start, end); err != nil {
		return ReturnSummary{}, err
	}
	if err := s.addLegacySales(ctx, q, acc, expected, start, end); err != nil {
		return ReturnSummary{}, err
	}
	if err := s.addLegacyPurchases(ctx, q, acc, expected, start, end); err != nil {
		return ReturnSummary{}, err
	}
	s.UsedLegacyPath = s.LegacyDocuments > 0

	s.TotalOutputVATCents = s.SalesOutputVATCents + s.PurchasesReverseChargeVATCents
	s.TotalInputVATCents = s.PurchasesDomesticVATCents + s.PurchasesReverseChargeDeductibleCents + s.ManualInputVATCents
	s.NetPayableCents = s.TotalOutputVATCents - s.TotalInputVATCents
	s.Boxes = acc.boxes()
	if err := s.checkBoxes(); err != nil {
		return ReturnSummary{}, err
	}
	if err := s.reconcileEUSales(ctx, q); err != nil {
		return ReturnSummary{}, err
	}

	if err := s.reconcile(ctx, q, expected, start, end); err != nil {
		return ReturnSummary{}, err
	}

	s.IsNil = s.EventDocuments == 0 && s.LegacyDocuments == 0 && len(s.Variances) == 0 && !s.Reconciliation.hasTaxMovement()
	if s.IsNil {
		// A nil return reports only the 056 flag, not zero amounts in 301–320.
		s.Boxes = nil
	}

	filed, conflict, err := filingStatus(ctx, q, period)
	if err != nil {
		return ReturnSummary{}, err
	}
	s.IsFiled, s.HistoryConflict = filed, conflict
	if err = s.loadFiling(ctx, q); err != nil {
		return ReturnSummary{}, err
	}
	todayStr := today.Format(time.DateOnly)
	ended := period.EndDate < todayStr
	if s.InputDigest, err = s.digest(ctx, q); err != nil {
		return ReturnSummary{}, err
	}
	s.addWarnings(start, end)

	switch {
	case s.HistoryConflict || cal.OverlapsFiling(period):
		s.Status = StatusConflict
	case s.IsFiled && s.Snapshot == nil:
		s.Status = StatusLegacyMark
	case s.IsFiled:
		s.Status = StatusConfirmed
	case !ended:
		s.Status = StatusInProgress
	case len(s.Variances) > 0:
		s.Status = StatusBlocked
	default:
		s.Status = StatusReady
	}
	s.CanConfirm = s.Status == StatusReady
	s.previewCorrection()
	s.IsOverdue = !today.IsZero() && todayStr > period.DueDate &&
		(!s.IsFiled || !s.Filing.Submitted() || s.Filing.OutstandingCents > 0)
	if s.Status == StatusConfirmed && s.Snapshot != nil && s.Snapshot.InputDigest == s.InputDigest &&
		s.Filing.Submitted() && s.Filing.CanSettle && s.Filing.PayableCents > 0 && s.Filing.OutstandingCents > 0 {
		comp, loadErr := invoicing.LoadCompanyProfile(ctx, q)
		if loadErr != nil {
			return ReturnSummary{}, loadErr
		}
		if details := comp.VATPayment; details.Beneficiary != "" && details.IBAN != "" && details.Reference != "" && details.Source != "" {
			s.PaymentInstruction = &details
		}
	}
	return s, nil
}

// checkBoxes cross-checks the official lines against the descriptive facts.
func (s *ReturnSummary) checkBoxes() error {
	var taxSum int64
	for _, b := range s.Boxes {
		if b.Tax {
			taxSum += b.Cents
		}
		if !b.Supported && (b.Cents != 0 || b.BaseCents != 0) {
			return fmt.Errorf("%w: unsupported field %s has a value", ErrBoxMismatch, b.Field)
		}
	}
	deductible, payable := s.Box(BoxDeductible).Cents, s.Box(BoxPayable).Cents
	if taxSum != s.TotalOutputVATCents || deductible != s.TotalInputVATCents || payable != s.NetPayableCents {
		return fmt.Errorf("%w: tax %d/%d, deductible %d/%d, payable %d/%d", ErrBoxMismatch,
			taxSum, s.TotalOutputVATCents, deductible, s.TotalInputVATCents, payable, s.NetPayableCents)
	}
	return nil
}

func (s *ReturnSummary) addDomesticSale(rateBP int, net, vat int64) error {
	switch rateBP {
	case 2550:
		s.SalesNet2550Cents += net
		s.SalesVAT2550Cents += vat
	case 2400:
		s.SalesNet2400Cents += net
		s.SalesVAT2400Cents += vat
	case 1400:
		s.SalesNet1400Cents += net
		s.SalesVAT1400Cents += vat
	case 1350:
		s.SalesNet1350Cents += net
		s.SalesVAT1350Cents += vat
	case 1000:
		s.SalesNet1000Cents += net
		s.SalesVAT1000Cents += vat
	default:
		return fmt.Errorf("%w: rate %d bp", tax.ErrUnsupportedVATRate, rateBP)
	}
	s.SalesOutputVATCents += vat
	return nil
}

// addFacts adds one event to the descriptive breakdown. mapEvent has already
// rejected unknown roles, treatments and rates.
func (s *ReturnSummary) addFacts(source, role, treatment string, rateBP int, base, vat, deductible int64) error {
	code := tax.VATCode(treatment)
	switch role {
	case ledger.TaxRoleOutput:
		switch {
		case treatment == ledger.VATClassOutputDomestic:
			s.ManualOutputVATCents += vat
			s.TotalSalesNetCents += base
			return s.addDomesticSale(rateBP, base, vat)
		case code == tax.CodeNotVATLiable:
			return nil
		case code.IsDomesticRated():
			s.TotalSalesNetCents += base
			return s.addDomesticSale(rateBP, base, vat)
		}
		s.TotalSalesNetCents += base
		switch code {
		case tax.CodeEUGoods:
			s.SalesNetEUGoodsCents += base
			s.SalesNetEUB2BCents += base
		case tax.CodeEUServices:
			s.SalesNetEUServicesCents += base
			s.SalesNetEUB2BCents += base
		case tax.CodeNonEUServices:
			s.SalesNetNonEUServicesCents += base
		case tax.CodeZeroRatedExport:
			s.SalesNetZeroRatedCents += base
			s.SalesNetZeroCents += base
		case tax.CodeExempt:
			s.SalesNetExemptCents += base
			s.SalesNetZeroCents += base
		case tax.CodeOutOfScope:
			s.SalesNetOutOfScopeCents += base
		}
	case ledger.TaxRoleInput:
		switch {
		case treatment == ledger.VATClassInputDeductible:
			s.ManualInputVATCents += deductible
		case treatment == ledger.VATClassNonDeductible:
			s.PurchasesNonDeductibleVATCents += vat
		case code == tax.CodeNotVATLiable:
			return nil
		case code == tax.CodeOutOfScope:
			s.PurchasesOutOfScopeNetCents += base
			s.TotalPurchasesNetCents += base
		default:
			s.PurchasesDomesticNetCents += base
			s.PurchasesDomesticVATCents += deductible
			s.PurchasesNonDeductibleVATCents += vat - deductible
			s.TotalPurchasesNetCents += base
			if code == tax.CodeExempt {
				s.PurchasesExemptNetCents += base
			}
		}
	case ledger.TaxRoleReverseOutput:
		switch eventClass(treatment) {
		case string(tax.CodeEUGoods):
			s.PurchasesEUGoodsNetCents += base
			s.PurchasesEUGoodsVATCents += vat
		case string(tax.CodeEUServices):
			s.PurchasesEUServicesNetCents += base
			s.PurchasesEUServicesVATCents += vat
		case string(tax.CodeNonEUServices):
			s.PurchasesNonEUServicesNetCents += base
			s.PurchasesNonEUServicesVATCents += vat
		}
		s.PurchasesReverseChargeNetCents += base
		s.PurchasesReverseChargeVATCents += vat
		if source == ledger.TaxSourcePurchaseInvoice {
			s.TotalPurchasesNetCents += base
		}
	case ledger.TaxRoleReverseInput:
		s.PurchasesReverseChargeDeductibleCents += deductible
		s.PurchasesNonDeductibleVATCents += vat - deductible
	}
	return nil
}

// A local mark is not proof of submission. Never infer a filing from a lock or
// audit entry when an older sync may have removed the corresponding deadline.
// A controlled reopen balances its filing audit with a vat_period_reopened row.
func filingStatus(ctx context.Context, q ledger.Querier, p Period) (done, conflict bool, err error) {
	var filed, reopened, vatLocks int
	err = q.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM deadlines WHERE kind='vat' AND period=? AND status='done'),
		(SELECT COUNT(*) FROM audit_log WHERE action='vat_period_filed'
			AND (detail=? OR (actor_source='mcp' AND detail LIKE 'MCP: % — ' || ?))),
		(SELECT COUNT(*) FROM audit_log WHERE action='vat_period_reopened'
			AND (detail LIKE ? || ' — %' OR (actor_source='mcp' AND detail LIKE 'MCP: % — ' || ? || ' — %'))),
		(SELECT COUNT(DISTINCT period) FROM period_lock_reasons
			WHERE reason='vat_filing' AND released_at IS NULL AND period BETWEEN ? AND ?)`,
		p.Code, p.Code, p.Code, p.Code, p.Code, p.Months[0], p.Months[len(p.Months)-1]).Scan(&done, &filed, &reopened, &vatLocks)
	if err != nil {
		return false, false, fmt.Errorf("check VAT history: %w", err)
	}
	audited := filed > reopened
	return done, done != audited || (done && vatLocks != len(p.Months)) || (!done && vatLocks > 0), nil
}

// ErrNotFiled indicates a controlled VAT reopen was requested for a period that is not filed.
var ErrNotFiled = errors.New("VAT return is not confirmed and locked")

// ReopenFiledPeriod is the controlled reopen of a filed VAT return: an
// administrator with a written reason releases only this filing's VAT locks
// and reopens its deadline. Year-close and manual locks on the same months
// stay active, and the confirmed snapshot is kept. An unchanged return is
// then locked again by ConfirmReturn; changed figures need CorrectReturn,
// which stores the next revision with its reason and delta.
func ReopenFiledPeriod(ctx context.Context, db *sql.DB, code string, userID *int64, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ledger.ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reopen vat period: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if requireAdminErr := ledger.RequireAdmin(ctx, tx, userID); requireAdminErr != nil {
		return requireAdminErr
	}
	cal, err := tax.LoadCalendar(ctx, tx)
	if err != nil {
		return err
	}
	period, err := cal.ParsePeriod(code, time.Now().UTC())
	if err != nil {
		return err
	}
	done, _, err := filingStatus(ctx, tx, period)
	if err != nil {
		return err
	}
	if !done {
		return ErrNotFiled
	}
	if _, err := ledger.ReleaseLocks(ctx, tx, ledger.LockVATFiling, period.Code, userID, reason); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE deadlines SET status = 'open', done_at = NULL WHERE kind = 'vat' AND period = ?`, period.Code); err != nil {
		return fmt.Errorf("reopen vat deadline: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "vat_period_reopened", "period_lock_reasons", nil, period.Code+" — "+reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reopen vat period: %w", err)
	}
	return nil
}
