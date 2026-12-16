package reports

import (
	"context"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

type bookBalance struct {
	ledger.TrialBalanceRow
	opening      int64
	periodDebit  int64
	periodCredit int64
}

func bookBalances(ctx context.Context, q ledger.Querier, before, through string) ([]bookBalance, error) {
	opening, err := ledger.TrialBalance(ctx, q, "", before)
	if err != nil {
		return nil, fmt.Errorf("books opening balances: %w", err)
	}
	closing, err := ledger.TrialBalance(ctx, q, "", through)
	if err != nil {
		return nil, fmt.Errorf("books closing trial balance: %w", err)
	}
	initial := make(map[int64]ledger.TrialBalanceRow, len(opening.Rows))
	for _, row := range opening.Rows {
		initial[row.AccountID] = row
	}
	balances := make([]bookBalance, 0, len(closing.Rows))
	for _, row := range closing.Rows {
		start := initial[row.AccountID]
		balances = append(balances, bookBalance{TrialBalanceRow: row, opening: start.BalanceCents,
			periodDebit: row.DebitCents - start.DebitCents, periodCredit: row.CreditCents - start.CreditCents})
	}
	return balances, nil
}

func writeBooksLedger(ctx context.Context, q ledger.Querier, c *booksCSV, filter ledger.EntryFilter, balances []bookBalance) error {
	var next int
	var running, debit, credit int64
	var started bool
	start := func(b bookBalance) error {
		started, running = true, b.opening
		return c.row(booksText(b.Code), "opening", filter.FromDate, "", "", "", "", "", "", decimal(running))
	}
	finish := func() error {
		b := balances[next]
		if !started {
			if err := start(b); err != nil {
				return err
			}
		}
		if running != b.BalanceCents || debit != b.periodDebit || credit != b.periodCredit {
			return fmt.Errorf("ledger and trial balance differ for account %s", b.Code)
		}
		next++
		started, debit, credit = false, 0, 0
		return c.row(booksText(b.Code), "closing", filter.ToDate, "", "", "", "", "", "", decimal(running))
	}
	err := ledger.WalkBookPostings(ctx, q, filter, true, func(p ledger.BookPosting) error {
		for next < len(balances) && balances[next].AccountID != p.AccountID {
			if err := finish(); err != nil {
				return err
			}
		}
		if next == len(balances) {
			return fmt.Errorf("ledger posting %d has no closing trial balance account %d", p.ID, p.AccountID)
		}
		if !started {
			if err := start(balances[next]); err != nil {
				return err
			}
		}
		debit += p.DebitCents
		credit += p.CreditCents
		running += p.BalanceChangeCents()
		return c.row(booksText(p.AccountCode), "posting", p.Date, decimal(p.EntryID), decimal(p.Number), decimal(p.ID),
			booksText(p.Description), decimal(p.DebitCents), decimal(p.CreditCents), decimal(running))
	})
	if err != nil {
		return err
	}
	for next < len(balances) {
		if err := finish(); err != nil {
			return err
		}
	}
	return nil
}

func writeBooksTrialBalance(c *booksCSV, balances []bookBalance) error {
	for _, b := range balances {
		if err := c.row(booksText(b.Code), booksText(b.NameFI), booksText(b.NameEN), b.Type,
			decimal(b.opening), decimal(b.periodDebit), decimal(b.periodCredit), decimal(b.BalanceCents)); err != nil {
			return err
		}
	}
	return nil
}
