// Package vat computes Finnish VAT returns, MyTax summaries and filing locks.
package vat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type Period = tax.Period

var ErrFilingConflict = errors.New("VAT period is incomplete, mismatched or conflicts with local filing history")

// ErrUnclassifiedVAT indicates manual VAT postings in the period that have not been classified.
var ErrUnclassifiedVAT = errors.New("VAT period has unclassified manual VAT postings; classify them before filing")

func ParsePeriod(ctx context.Context, q ledger.Querier, code string) (Period, error) {
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return Period{}, err
	}
	return cal.ParsePeriod(code, time.Now().UTC())
}

// ReturnSummary holds all Finnish MyTax (OmaVero) VAT return figures for one period.
type ReturnSummary struct {
	Period        Period
	VATRegistered bool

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

	Ledger2960NetCents  int64
	Ledger1918NetCents  int64
	LedgerVarianceCents int64
	HasLedgerVariance   bool

	// UnclassifiedVATPostings are manual VAT-account postings with no tax classification.
	// They are not summed into any box and block marking the period filed.
	UnclassifiedVATPostings []ledger.VATPosting
	HasUnclassifiedVAT      bool
	EventDocuments          int
	LegacyDocuments         int

	IsNil           bool
	IsFiled         bool
	IsOverdue       bool
	HistoryConflict bool
	CanMarkFiled    bool
}

// ErrUnknownTaxEvent indicates a stored tax event the calculator cannot place in a box.
var ErrUnknownTaxEvent = errors.New("tax event cannot be mapped to a VAT return figure")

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

// ComputeReturn aggregates tax events, legacy invoices without events, and VAT
// ledger postings for period as of today.
func ComputeReturn(ctx context.Context, q ledger.Querier, period Period, today time.Time) (ReturnSummary, error) {
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return ReturnSummary{}, err
	}
	period, err = cal.ParsePeriod(period.Code, today)
	if err != nil {
		return ReturnSummary{}, err
	}
	start, end := cal.ReturnBounds(period)
	s := ReturnSummary{
		Period:        period,
		VATRegistered: cal.VATRegistered,
	}

	if err = s.addTaxEvents(ctx, q, start, end); err != nil {
		return ReturnSummary{}, err
	}
	if err = s.addLegacySales(ctx, q, start, end); err != nil {
		return ReturnSummary{}, err
	}
	if err = s.addLegacyPurchases(ctx, q, start, end); err != nil {
		return ReturnSummary{}, err
	}

	s.TotalOutputVATCents = s.SalesOutputVATCents + s.PurchasesReverseChargeVATCents
	s.TotalInputVATCents = s.PurchasesDomesticVATCents + s.PurchasesReverseChargeDeductibleCents + s.ManualInputVATCents
	s.NetPayableCents = s.TotalOutputVATCents - s.TotalInputVATCents

	if err = s.ledgerCrossCheck(ctx, q, start, end); err != nil {
		return ReturnSummary{}, err
	}
	unclassified, err := ledger.ListUnclassifiedVATPostings(ctx, q, start, end)
	if err != nil {
		return ReturnSummary{}, err
	}
	s.UnclassifiedVATPostings = unclassified
	s.HasUnclassifiedVAT = len(unclassified) > 0

	s.IsNil = s.EventDocuments == 0 && s.LegacyDocuments == 0 && !s.HasUnclassifiedVAT &&
		s.Ledger2960NetCents == 0 && s.Ledger1918NetCents == 0

	filed, conflict, historyErr := filingStatus(ctx, q, period)
	if historyErr != nil {
		return ReturnSummary{}, historyErr
	}
	s.IsFiled, s.HistoryConflict = filed, conflict
	s.CanMarkFiled = !s.IsFiled && !s.HistoryConflict && !s.HasUnclassifiedVAT && period.EndDate < today.Format(time.DateOnly)

	if !s.IsFiled && !today.IsZero() {
		todayStr := today.Format("2006-01-02")
		if todayStr > period.DueDate {
			s.IsOverdue = true
		}
	}

	return s, nil
}

// addTaxEvents sums signed tax events by tax date. Credits and reversals carry
// negative amounts at the original rate, so document status never decides tax.
func (s *ReturnSummary) addTaxEvents(ctx context.Context, q ledger.Querier, start, end string) error {
	rows, err := q.QueryContext(ctx,
		`SELECT source_type, role, treatment, rate_bp,
		        COALESCE(SUM(base_cents), 0), COALESCE(SUM(vat_cents), 0), COALESCE(SUM(deductible_cents), 0)
		 FROM tax_events
		 WHERE tax_date >= ? AND tax_date <= ?
		 GROUP BY source_type, role, treatment, rate_bp
		 ORDER BY source_type, role, treatment, rate_bp`, start, end)
	if err != nil {
		return fmt.Errorf("query tax events: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var source, role, treatment string
		var rateBP int
		var base, vat, deductible int64
		if err := rows.Scan(&source, &role, &treatment, &rateBP, &base, &vat, &deductible); err != nil {
			return fmt.Errorf("scan tax events: %w", err)
		}
		if err := s.addEvent(source, role, treatment, rateBP, base, vat, deductible); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate tax events: %w", err)
	}
	return q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (SELECT DISTINCT source_type, source_id FROM tax_events WHERE tax_date >= ? AND tax_date <= ?)`,
		start, end).Scan(&s.EventDocuments)
}

func (s *ReturnSummary) addEvent(source, role, treatment string, rateBP int, base, vat, deductible int64) error {
	unknown := fmt.Errorf("%w: %s %s %s", ErrUnknownTaxEvent, source, role, treatment)
	code := tax.VATCode(treatment)
	// Adjustments can carry an older rate version than their own tax date.
	if !tax.KnownVATRate(rateBP) || (rateBP == 0 && (code.IsDomesticRated() || role == ledger.TaxRoleReverseInput || role == ledger.TaxRoleReverseOutput)) {
		return fmt.Errorf("%w: %s at %d bp", tax.ErrUnsupportedVATRate, treatment, rateBP)
	}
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
		default:
			return unknown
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
		case code.IsDomesticRated() || code == tax.CodeExempt:
			s.PurchasesDomesticNetCents += base
			s.PurchasesDomesticVATCents += deductible
			s.PurchasesNonDeductibleVATCents += vat - deductible
			s.TotalPurchasesNetCents += base
			if code == tax.CodeExempt {
				s.PurchasesExemptNetCents += base
			}
		default:
			return unknown
		}
	case ledger.TaxRoleReverseOutput:
		switch treatment {
		case string(tax.CodeEUGoods), ledger.VATClassReverseChargeEUGoods:
			s.PurchasesEUGoodsNetCents += base
			s.PurchasesEUGoodsVATCents += vat
		case string(tax.CodeEUServices), ledger.VATClassReverseChargeEUServices:
			s.PurchasesEUServicesNetCents += base
			s.PurchasesEUServicesVATCents += vat
		case string(tax.CodeNonEUServices), ledger.VATClassReverseChargeNonEU:
			s.PurchasesNonEUServicesNetCents += base
			s.PurchasesNonEUServicesVATCents += vat
		default:
			return unknown
		}
		s.PurchasesReverseChargeNetCents += base
		s.PurchasesReverseChargeVATCents += vat
		if source == ledger.TaxSourcePurchaseInvoice {
			s.TotalPurchasesNetCents += base
		}
	case ledger.TaxRoleReverseInput:
		switch treatment {
		case string(tax.CodeEUGoods), string(tax.CodeEUServices), string(tax.CodeNonEUServices),
			ledger.VATClassReverseChargeEUGoods, ledger.VATClassReverseChargeEUServices, ledger.VATClassReverseChargeNonEU:
		default:
			return unknown
		}
		s.PurchasesReverseChargeDeductibleCents += deductible
		s.PurchasesNonDeductibleVATCents += vat - deductible
	default:
		return unknown
	}
	return nil
}

// addLegacySales is the compatibility path for invoices finalised before tax
// events existed. It keeps their original status-based behaviour unchanged.
func (s *ReturnSummary) addLegacySales(ctx context.Context, q ledger.Querier, start, end string) error {
	rows, err := q.QueryContext(
		ctx,
		`SELECT si.id, si.vat_treatment, sl.vat_rate_bp, SUM(sl.net_cents), SUM(sl.vat_cents)
		 FROM sales_invoices si
		 JOIN sales_invoice_lines sl ON sl.invoice_id = si.id
		 WHERE si.status IN ('sent', 'paid')
		   AND si.vat_scope_reason = ''
		   AND si.date >= ? AND si.date <= ?
		   AND NOT EXISTS (SELECT 1 FROM tax_events te WHERE te.source_type = 'sales_invoice' AND te.source_id = si.id)
		 GROUP BY si.id, sl.vat_rate_bp ORDER BY si.id`,
		start, end,
	)
	if err != nil {
		return fmt.Errorf("query vat sales: %w", err)
	}
	defer rows.Close()

	var lastID int64
	for rows.Next() {
		var treatment string
		var rateBP int
		var id, netCents, vatCents int64
		if scanErr := rows.Scan(&id, &treatment, &rateBP, &netCents, &vatCents); scanErr != nil {
			return fmt.Errorf("scan vat sales: %w", scanErr)
		}
		if id != lastID {
			s.LegacyDocuments++
			lastID = id
		}
		s.TotalSalesNetCents += netCents
		s.SalesOutputVATCents += vatCents

		switch treatment {
		case "eu_b2b":
			s.SalesNetEUB2BCents += netCents
		case "exempt":
			s.SalesNetZeroCents += netCents
		default:
			switch rateBP {
			case 2550:
				s.SalesNet2550Cents += netCents
				s.SalesVAT2550Cents += vatCents
			case 2400:
				s.SalesNet2400Cents += netCents
				s.SalesVAT2400Cents += vatCents
			case 1400:
				s.SalesNet1400Cents += netCents
				s.SalesVAT1400Cents += vatCents
			case 1350:
				s.SalesNet1350Cents += netCents
				s.SalesVAT1350Cents += vatCents
			case 1000:
				s.SalesNet1000Cents += netCents
				s.SalesVAT1000Cents += vatCents
			case 0:
				s.SalesNetZeroCents += netCents
			default:
				return fmt.Errorf("%w: legacy sales line at %d bp", tax.ErrUnsupportedVATRate, rateBP)
			}
		}
	}
	if rowErr := rows.Err(); rowErr != nil {
		return fmt.Errorf("iterate vat sales: %w", rowErr)
	}
	return nil
}

// addLegacyPurchases is the compatibility path for purchases booked before tax events existed.
func (s *ReturnSummary) addLegacyPurchases(ctx context.Context, q ledger.Querier, start, end string) error {
	rows, err := q.QueryContext(
		ctx,
		`SELECT vat_treatment, COALESCE(SUM(total_net_cents), 0), COALESCE(SUM(total_vat_cents), 0), COUNT(*)
		 FROM purchase_invoices pi
		 WHERE status != 'reversed'
		   AND date >= ? AND date <= ?
		   AND NOT EXISTS (SELECT 1 FROM tax_events te WHERE te.source_type = 'purchase_invoice' AND te.source_id = pi.id)
		 GROUP BY vat_treatment`,
		start, end,
	)
	if err != nil {
		return fmt.Errorf("query vat purchases: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var treatment string
		var netCents, vatCents int64
		var cnt int
		if scanErr := rows.Scan(&treatment, &netCents, &vatCents, &cnt); scanErr != nil {
			return fmt.Errorf("scan vat purchases: %w", scanErr)
		}
		s.LegacyDocuments += cnt
		s.TotalPurchasesNetCents += netCents
		switch treatment {
		case "reverse_charge", "eu_b2b":
			s.PurchasesReverseChargeNetCents += netCents
			s.PurchasesReverseChargeVATCents += vatCents
			s.PurchasesReverseChargeDeductibleCents += vatCents
		default:
			s.PurchasesDomesticNetCents += netCents
			s.PurchasesDomesticVATCents += vatCents
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate vat purchases: %w", err)
	}
	return nil
}

// ledgerCrossCheck compares the computed return with posted 2960/1918 activity.
// Entries with tax events are dated by their tax point; postings noted as VAT
// settlements (payments, refunds, transfers) are excluded.
func (s *ReturnSummary) ledgerCrossCheck(ctx context.Context, q ledger.Querier, start, end string) error {
	const ledgerSum = `SELECT COALESCE(SUM(%s), 0)
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 JOIN journal_entries j ON j.id = p.entry_id
		 LEFT JOIN (SELECT journal_entry_id, MIN(tax_date) AS tax_date FROM tax_events GROUP BY journal_entry_id) te
		   ON te.journal_entry_id = j.id
		 WHERE a.code = ? AND COALESCE(te.tax_date, j.date) >= ? AND COALESCE(te.tax_date, j.date) <= ?
		   AND NOT EXISTS (SELECT 1 FROM journal_vat_classifications c WHERE c.posting_id = p.id AND c.classification = 'settlement')`
	if err := q.QueryRowContext(ctx, fmt.Sprintf(ledgerSum, "p.credit_cents - p.debit_cents"), "2960", start, end).Scan(&s.Ledger2960NetCents); err != nil {
		return fmt.Errorf("query ledger 2960: %w", err)
	}
	if err := q.QueryRowContext(ctx, fmt.Sprintf(ledgerSum, "p.debit_cents - p.credit_cents"), "1918", start, end).Scan(&s.Ledger1918NetCents); err != nil {
		return fmt.Errorf("query ledger 1918: %w", err)
	}
	ledgerNetPayable := s.Ledger2960NetCents - s.Ledger1918NetCents
	s.LedgerVarianceCents = s.NetPayableCents - ledgerNetPayable
	s.HasLedgerVariance = s.LedgerVarianceCents != 0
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

// MarkPeriodFiled locks all calendar months belonging to period and records an audit trail row.
func MarkPeriodFiled(ctx context.Context, db *sql.DB, period Period, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin mark vat filed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cal, err := tax.LoadCalendar(ctx, tx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	canonical, err := cal.ParsePeriod(period.Code, now)
	if err != nil {
		return err
	}
	if period.Kind != canonical.Kind || canonical.EndDate >= now.Format(time.DateOnly) || cal.OverlapsFiling(canonical) {
		return ErrFilingConflict
	}
	period = canonical
	done, conflict, err := filingStatus(ctx, tx, period)
	if err != nil {
		return err
	}
	if conflict {
		return ErrFilingConflict
	}
	if done {
		return nil
	}
	start, end := cal.ReturnBounds(period)
	unclassified, err := ledger.ListUnclassifiedVATPostings(ctx, tx, start, end)
	if err != nil {
		return err
	}
	if len(unclassified) > 0 {
		return fmt.Errorf("%w (%d)", ErrUnclassifiedVAT, len(unclassified))
	}
	for _, m := range period.Months {
		if err := ledger.LockPeriod(ctx, tx, m, ledger.LockVATFiling, period.Code, "", userID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO deadlines (kind, period, due_date, status, done_at)
		 VALUES ('vat', ?, ?, 'done', ?)
		 ON CONFLICT(kind, period) DO UPDATE SET status = 'done', done_at = COALESCE(deadlines.done_at, excluded.done_at)`,
		period.Code, period.DueDate, now.Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("mark vat deadline done: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "vat_period_filed", "period_lock_reasons", nil, period.Code); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit mark vat filed: %w", err)
	}
	return nil
}

// ErrNotFiled indicates a controlled VAT reopen was requested for a period that is not filed.
var ErrNotFiled = errors.New("VAT period is not marked filed")

// ReopenFiledPeriod is the controlled reopen of a filed VAT return: an
// administrator with a written reason releases only this filing's VAT locks
// and reopens its deadline. Year-close and manual locks on the same months
// stay active. A corrected return must then be filed again.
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

// ExportCSV renders a period's MyTax VAT return breakdown as UTF-8 CSV.
func ExportCSV(s ReturnSummary, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)

	rows := [][]string{
		{"period", "due_date", "status", "item", "amount_eur"},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_net_25_5", money.FormatAmount(s.SalesNet2550Cents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_vat_25_5", money.FormatAmount(s.SalesVAT2550Cents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_net_13_5", money.FormatAmount(s.SalesNet1350Cents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_vat_13_5", money.FormatAmount(s.SalesVAT1350Cents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_net_10_0", money.FormatAmount(s.SalesNet1000Cents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_vat_10_0", money.FormatAmount(s.SalesVAT1000Cents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_net_eu_b2b_0", money.FormatAmount(s.SalesNetEUB2BCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "sales_net_exempt_0", money.FormatAmount(s.SalesNetZeroCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "purchases_domestic_net", money.FormatAmount(s.PurchasesDomesticNetCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "purchases_domestic_vat", money.FormatAmount(s.PurchasesDomesticVATCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "purchases_reverse_charge_net", money.FormatAmount(s.PurchasesReverseChargeNetCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "purchases_reverse_charge_vat", money.FormatAmount(s.PurchasesReverseChargeVATCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "total_output_vat", money.FormatAmount(s.TotalOutputVATCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "total_input_vat", money.FormatAmount(s.TotalInputVATCents, lang)},
		{s.Period.Code, s.Period.DueDate, filedLabel(s), "net_vat_payable", money.FormatAmount(s.NetPayableCents, lang)},
	}
	extra := []struct {
		item  string
		cents int64
	}{
		{"sales_net_24_0", s.SalesNet2400Cents},
		{"sales_vat_24_0", s.SalesVAT2400Cents},
		{"sales_net_14_0", s.SalesNet1400Cents},
		{"sales_vat_14_0", s.SalesVAT1400Cents},
		{"sales_net_eu_goods_0", s.SalesNetEUGoodsCents},
		{"sales_net_eu_services_0", s.SalesNetEUServicesCents},
		{"sales_net_non_eu_services", s.SalesNetNonEUServicesCents},
		{"sales_net_zero_rated", s.SalesNetZeroRatedCents},
		{"sales_net_exempt", s.SalesNetExemptCents},
		{"sales_net_out_of_scope", s.SalesNetOutOfScopeCents},
		{"purchases_exempt_net", s.PurchasesExemptNetCents},
		{"purchases_out_of_scope_net", s.PurchasesOutOfScopeNetCents},
		{"purchases_eu_goods_net", s.PurchasesEUGoodsNetCents},
		{"purchases_eu_goods_vat", s.PurchasesEUGoodsVATCents},
		{"purchases_eu_services_net", s.PurchasesEUServicesNetCents},
		{"purchases_eu_services_vat", s.PurchasesEUServicesVATCents},
		{"purchases_non_eu_services_net", s.PurchasesNonEUServicesNetCents},
		{"purchases_non_eu_services_vat", s.PurchasesNonEUServicesVATCents},
		{"purchases_reverse_charge_deductible_vat", s.PurchasesReverseChargeDeductibleCents},
		{"purchases_non_deductible_vat", s.PurchasesNonDeductibleVATCents},
		{"manual_output_vat", s.ManualOutputVATCents},
		{"manual_input_vat", s.ManualInputVATCents},
	}
	for _, r := range extra {
		rows = append(rows, []string{s.Period.Code, s.Period.DueDate, filedLabel(s), r.item, money.FormatAmount(r.cents, lang)})
	}
	if s.HasUnclassifiedVAT {
		rows = append(rows, []string{s.Period.Code, s.Period.DueDate, filedLabel(s), "unclassified_vat_postings", strconv.Itoa(len(s.UnclassifiedVATPostings))})
	}

	if err := w.WriteAll(rows); err != nil {
		return nil, fmt.Errorf("write vat csv: %w", err)
	}
	return buf.Bytes(), nil
}

func filedLabel(s ReturnSummary) string {
	if s.IsFiled {
		return "filed"
	}
	if s.IsNil {
		return "nil_due"
	}
	return "open"
}
