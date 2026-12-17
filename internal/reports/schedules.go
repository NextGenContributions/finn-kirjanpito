package reports

import (
	"context"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

type ScheduleBalances struct {
	FixedGrossCents       int64 `json:"fixed_gross_cents"`
	FixedAccumulatedCents int64 `json:"fixed_accumulated_cents"`
	FixedNetCents         int64 `json:"fixed_net_cents"`
	PrepaidExpenseCents   int64 `json:"prepaid_expense_cents"`
}

func scheduleBalances(ctx context.Context, q ledger.Querier, asOf string) (ScheduleBalances, error) {
	var b ScheduleBalances
	err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(a.cost_cents),0),
		COALESCE(SUM(a.opening_accumulated_cents+COALESCE((SELECT SUM(d.amount_cents)
			FROM asset_depreciations d JOIN journal_entries j ON j.id=d.journal_entry_id
			WHERE d.asset_id=a.id AND (?='' OR j.date<=?)),0)),0)
		FROM assets a LEFT JOIN opening_balances o ON o.id=a.opening_id
		WHERE (?='' OR MAX(a.acquired_date,COALESCE(o.cutover_date,''))<=?)
			AND (a.disposed_date IS NULL OR (?!='' AND a.disposed_date>?))`, asOf, asOf, asOf, asOf, asOf, asOf).
		Scan(&b.FixedGrossCents, &b.FixedAccumulatedCents)
	if err != nil {
		return b, fmt.Errorf("fixed asset schedule totals: %w", err)
	}
	b.FixedNetCents = b.FixedGrossCents - b.FixedAccumulatedCents
	err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(p.debit_cents-p.credit_cents),0)
		FROM accrual_schedules s JOIN journal_entries j ON j.source_type=? AND j.source_id=s.id
		JOIN postings p ON p.entry_id=j.id AND p.account_id=s.clearing_account_id
		WHERE s.template=? AND (?='' OR j.date<=?)`, ledger.SourceAccrual, ledger.PrepaidExpense, asOf, asOf).
		Scan(&b.PrepaidExpenseCents)
	if err != nil {
		return b, fmt.Errorf("prepayment schedule total: %w", err)
	}
	return b, nil
}

func pendingAccruals(ctx context.Context, q ledger.Querier, cutoff string) (int, error) {
	var pending int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM accrual_periods p JOIN accrual_schedules s ON s.id=p.schedule_id
		WHERE p.amount_cents>0 AND p.journal_entry_id IS NULL AND p.end_date<=? AND s.cancel_entry_id IS NULL`,
		cutoff).Scan(&pending)
	if err != nil {
		return 0, fmt.Errorf("check due accrual periods: %w", err)
	}
	return pending, nil
}
