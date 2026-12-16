// Package vat computes Finnish VAT returns, MyTax summaries and filing locks.
package vat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type Period = tax.Period

var ErrFilingConflict = errors.New("VAT period is incomplete, mismatched or conflicts with local filing history")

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

	SalesNet2550Cents   int64
	SalesVAT2550Cents   int64
	SalesNet1350Cents   int64
	SalesVAT1350Cents   int64
	SalesNet1000Cents   int64
	SalesVAT1000Cents   int64
	SalesNetEUB2BCents  int64
	SalesNetZeroCents   int64
	TotalSalesNetCents  int64
	SalesOutputVATCents int64

	PurchasesDomesticNetCents      int64
	PurchasesDomesticVATCents      int64
	PurchasesReverseChargeNetCents int64
	PurchasesReverseChargeVATCents int64
	TotalPurchasesNetCents         int64

	TotalOutputVATCents int64
	TotalInputVATCents  int64
	NetPayableCents     int64 // >0 payable to Vero, <0 refundable

	Ledger2960NetCents  int64
	Ledger1918NetCents  int64
	LedgerVarianceCents int64
	HasLedgerVariance   bool

	IsNil           bool
	IsFiled         bool
	IsOverdue       bool
	HistoryConflict bool
	CanMarkFiled    bool
}

// ComputeReturn aggregates sales invoices, purchase invoices, and VAT ledger postings
// for period as of today.
func ComputeReturn(ctx context.Context, q ledger.Querier, period Period, today time.Time) (ReturnSummary, error) {
	comp, err := invoicing.LoadCompanyProfile(ctx, q)
	if err != nil {
		return ReturnSummary{}, err
	}

	cal := comp.Calendar()
	period, err = cal.ParsePeriod(period.Code, today)
	if err != nil {
		return ReturnSummary{}, err
	}
	start, end := cal.ReturnBounds(period)
	s := ReturnSummary{
		Period:        period,
		VATRegistered: comp.VATRegistered,
	}

	// 1. Finalised (non-draft, non-credited) sales invoice lines within period.
	salesRows, err := q.QueryContext(
		ctx,
		`SELECT si.vat_treatment, sl.vat_rate_bp, COALESCE(SUM(sl.net_cents), 0), COALESCE(SUM(sl.vat_cents), 0)
		 FROM sales_invoices si
		 JOIN sales_invoice_lines sl ON sl.invoice_id = si.id
		 WHERE si.status IN ('sent', 'paid')
		   AND si.vat_scope_reason = ''
		   AND si.date >= ? AND si.date <= ?
		 GROUP BY si.vat_treatment, sl.vat_rate_bp`,
		start, end,
	)
	if err != nil {
		return ReturnSummary{}, fmt.Errorf("query vat sales: %w", err)
	}
	defer salesRows.Close()

	var salesDocs int
	for salesRows.Next() {
		var treatment string
		var rateBP int
		var netCents, vatCents int64
		if scanErr := salesRows.Scan(&treatment, &rateBP, &netCents, &vatCents); scanErr != nil {
			return ReturnSummary{}, fmt.Errorf("scan vat sales: %w", scanErr)
		}
		salesDocs++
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
			case 1350, 1400:
				s.SalesNet1350Cents += netCents
				s.SalesVAT1350Cents += vatCents
			case 1000:
				s.SalesNet1000Cents += netCents
				s.SalesVAT1000Cents += vatCents
			default:
				s.SalesNetZeroCents += netCents
			}
		}
	}
	if rowErr := salesRows.Err(); rowErr != nil {
		return ReturnSummary{}, fmt.Errorf("iterate vat sales: %w", rowErr)
	}

	// 2. Non-reversed purchase invoices within period.
	purchRows, err := q.QueryContext(
		ctx,
		`SELECT vat_treatment, COALESCE(SUM(total_net_cents), 0), COALESCE(SUM(total_vat_cents), 0), COUNT(*)
		 FROM purchase_invoices
		 WHERE status != 'reversed'
		   AND date >= ? AND date <= ?
		 GROUP BY vat_treatment`,
		start, end,
	)
	if err != nil {
		return ReturnSummary{}, fmt.Errorf("query vat purchases: %w", err)
	}
	defer purchRows.Close()

	var purchDocs int
	for purchRows.Next() {
		var treatment string
		var netCents, vatCents int64
		var cnt int
		if scanErr := purchRows.Scan(&treatment, &netCents, &vatCents, &cnt); scanErr != nil {
			return ReturnSummary{}, fmt.Errorf("scan vat purchases: %w", scanErr)
		}
		purchDocs += cnt
		s.TotalPurchasesNetCents += netCents
		switch treatment {
		case "reverse_charge", "eu_b2b":
			s.PurchasesReverseChargeNetCents += netCents
			s.PurchasesReverseChargeVATCents += vatCents
		default:
			s.PurchasesDomesticNetCents += netCents
			s.PurchasesDomesticVATCents += vatCents
		}
	}
	if err := purchRows.Err(); err != nil {
		return ReturnSummary{}, fmt.Errorf("iterate vat purchases: %w", err)
	}

	s.TotalOutputVATCents = s.SalesOutputVATCents + s.PurchasesReverseChargeVATCents
	s.TotalInputVATCents = s.PurchasesDomesticVATCents + s.PurchasesReverseChargeVATCents
	s.NetPayableCents = s.TotalOutputVATCents - s.TotalInputVATCents

	// 3. Cross-check against posted 2960 (VAT payable) and 1918 (VAT receivable) ledger activity.
	if err := q.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0)
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE a.code = '2960' AND j.date >= ? AND j.date <= ?`,
		start, end,
	).Scan(&s.Ledger2960NetCents); err != nil {
		return ReturnSummary{}, fmt.Errorf("query ledger 2960: %w", err)
	}
	if err := q.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.debit_cents - p.credit_cents), 0)
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE a.code = '1918' AND j.date >= ? AND j.date <= ?`,
		start, end,
	).Scan(&s.Ledger1918NetCents); err != nil {
		return ReturnSummary{}, fmt.Errorf("query ledger 1918: %w", err)
	}

	ledgerNetPayable := s.Ledger2960NetCents - s.Ledger1918NetCents
	s.LedgerVarianceCents = s.NetPayableCents - ledgerNetPayable
	s.HasLedgerVariance = s.LedgerVarianceCents != 0

	// 4. Nil check & filed status.
	s.IsNil = salesDocs == 0 && purchDocs == 0 && s.Ledger2960NetCents == 0 && s.Ledger1918NetCents == 0

	filed, conflict, historyErr := filingStatus(ctx, q, period)
	if historyErr != nil {
		return ReturnSummary{}, historyErr
	}
	s.IsFiled, s.HistoryConflict = filed, conflict
	s.CanMarkFiled = !s.IsFiled && !s.HistoryConflict && period.EndDate < today.Format(time.DateOnly)

	if !s.IsFiled && !today.IsZero() {
		todayStr := today.Format("2006-01-02")
		if todayStr > period.DueDate {
			s.IsOverdue = true
		}
	}

	return s, nil
}

// A local mark is not proof of submission. Never infer a filing from a lock or
// audit entry when an older sync may have removed the corresponding deadline.
func filingStatus(ctx context.Context, q ledger.Querier, p Period) (done, conflict bool, err error) {
	var audited bool
	var locks, vatLocks int
	err = q.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM deadlines WHERE kind='vat' AND period=? AND status='done'),
		EXISTS(SELECT 1 FROM audit_log WHERE action='vat_period_filed'
			AND (detail=? OR (actor_source='mcp' AND detail LIKE 'MCP: % — ' || ?))),
		COUNT(*), COUNT(*) FILTER (WHERE kind='vat')
		FROM period_locks WHERE period BETWEEN ? AND ?`,
		p.Code, p.Code, p.Code, p.Months[0], p.Months[len(p.Months)-1]).Scan(&done, &audited, &locks, &vatLocks)
	if err != nil {
		return false, false, fmt.Errorf("check VAT history: %w", err)
	}
	return done, done != audited || (done && locks != len(p.Months)) || (!done && vatLocks > 0), nil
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
	for _, m := range period.Months {
		if err := ledger.LockPeriod(ctx, tx, m, "vat", userID); err != nil {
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
	if err := ledger.WriteAudit(ctx, tx, userID, "vat_period_filed", "period_locks", nil, period.Code); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit mark vat filed: %w", err)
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
