package reports

import (
	"context"
	"errors"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// ComparativesOpening means the prior-year figures were staged with the
// opening balances of a company that migrated during the financial year.
const ComparativesOpening = "opening"

// openingComparatives builds the statements of fyYear-1 from the posted
// opening whose cutover falls in fyYear. With a cutover on the first day of
// the year the balance sheet is the opening balances; with a mid-year cutover
// it is the staged prior year-end balance sheet. The income statement comes
// from the staged prior-year comparatives in both cases. The opening is
// returned with nil comparatives when a mid-year cutover staged no prior
// balance sheet, and both are nil when no opening falls in fyYear.
func openingComparatives(ctx context.Context, q ledger.Querier, fyYear, fyStartMonth int) (*PackComparatives, *ledger.Opening, error) {
	o, err := ledger.ActiveOpening(ctx, q)
	if err != nil || o == nil || o.Status != ledger.OpeningPosted {
		return nil, nil, err
	}
	start, end := tax.FinancialYearBounds(fyYear, fyStartMonth)
	startDay, endDay := start.Format(time.DateOnly), end.Format(time.DateOnly)
	if o.CutoverDate < startDay || o.CutoverDate > endDay {
		return nil, nil, nil
	}
	priorBalances := o.Input.Balances
	if o.CutoverDate != startDay {
		if len(o.Input.ComparativeBalances) == 0 {
			return nil, o, nil
		}
		priorBalances = o.Input.ComparativeBalances
	}
	pStart, pEnd := tax.FinancialYearBounds(fyYear-1, fyStartMonth)
	rows := func(lines []ledger.OpeningAccountLine) ([]pmaRow, error) {
		out := make([]pmaRow, 0, len(lines))
		for _, l := range lines {
			acc, accErr := ledger.GetAccountByCode(ctx, q, l.AccountCode)
			if errors.Is(accErr, ledger.ErrAccountNotFound) {
				continue
			}
			if accErr != nil {
				return nil, accErr
			}
			r := pmaRow{ID: acc.ID, Code: acc.Code, NameFI: acc.NameFI, NameEN: acc.NameEN, Type: acc.Type, PMAGroup: acc.PMAGroup}
			amt := l.AmountCents
			if acc.Type != "asset" && acc.Type != "expense" {
				amt = -amt
			}
			if amt > 0 {
				r.Debit = amt
			} else {
				r.Credit = -amt
			}
			out = append(out, r)
		}
		return out, nil
	}
	bsRows, err := rows(priorBalances)
	if err != nil {
		return nil, nil, err
	}
	plRows, err := rows(o.Input.Comparatives)
	if err != nil {
		return nil, nil, err
	}
	c := &PackComparatives{Year: fyYear - 1, FYStartDate: pStart.Format(time.DateOnly), FYEndDate: pEnd.Format(time.DateOnly)}
	c.IncomeStatement = incomeStatementFromRows(c.FYStartDate, c.FYEndDate, plRows)
	c.BalanceSheet = balanceSheetFromRows(c.FYEndDate, bsRows, 0)
	return c, o, nil
}

// openingWarnings flags a trial-balance-only opening inside the year.
func openingWarnings(ctx context.Context, q ledger.Querier, start, end string) ([]ReadinessWarning, error) {
	o, err := ledger.ActiveOpening(ctx, q)
	if err != nil || o == nil || o.Status != ledger.OpeningPosted || !o.NotItemised || o.CutoverDate < start || o.CutoverDate > end {
		return nil, err
	}
	var recv, pay int64
	for _, l := range o.Input.Balances {
		switch l.AccountCode {
		case ledger.OpeningReceivablesAccount:
			recv = l.AmountCents
		case ledger.OpeningPayablesAccount:
			pay = l.AmountCents
		}
	}
	return []ReadinessWarning{newWarning("opening_not_itemised", "/opening", "yearend.gw_opening_not_itemised", eur(recv), eur(pay))}, nil
}
