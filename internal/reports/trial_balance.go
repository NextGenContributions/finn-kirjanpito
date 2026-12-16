// Package reports generates statutory Finnish PMA financial statements, trial balances,
// monthly P&L tables, CSV exports, and year-end closing workflows.
package reports

import (
	"context"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// TrialBalanceReport wraps ledger trial balance totals as of a given cutoff date.
type TrialBalanceReport struct {
	AsOfDate         string                   `json:"as_of_date"`
	Rows             []ledger.TrialBalanceRow `json:"rows"`
	TotalDebitCents  int64                    `json:"total_debit_cents"`
	TotalCreditCents int64                    `json:"total_credit_cents"`
	NetSumCents      int64                    `json:"net_sum_cents"`
	Balanced         bool                     `json:"balanced"`
}

// BuildTrialBalance computes per-account debit/credit totals and natural balances up to asOfDate
// (inclusive). An empty asOfDate includes all posted entries.
func BuildTrialBalance(ctx context.Context, q ledger.Querier, asOfDate string) (TrialBalanceReport, error) {
	asOfDate = strings.TrimSpace(asOfDate)
	tb, err := ledger.TrialBalance(ctx, q, "", asOfDate)
	if err != nil {
		return TrialBalanceReport{}, err
	}
	return TrialBalanceReport{
		AsOfDate:         asOfDate,
		Rows:             tb.Rows,
		TotalDebitCents:  tb.TotalDebitCents,
		TotalCreditCents: tb.TotalCreditCents,
		NetSumCents:      tb.TotalDebitCents - tb.TotalCreditCents,
		Balanced:         tb.Balanced,
	}, nil
}
