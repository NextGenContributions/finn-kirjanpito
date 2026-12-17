package reports

import (
	"context"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

type BalanceSpecControl struct {
	Code                   string                `json:"account_code"`
	ControlCents           int64                 `json:"control_cents"`
	TotalCents             int64                 `json:"item_total_cents"`
	DifferenceCents        int64                 `json:"unreconciled_cents"`
	HistoryDifferenceCount int                   `json:"item_history_difference_count"`
	Ageing                 []BalanceSpecAgeTotal `json:"ageing"`
	Items                  []BalanceSpecItem     `json:"items"`
}

type BalanceSpecAgeTotal struct {
	Bucket string `json:"bucket"`
	Cents  int64  `json:"cents"`
}

type BalanceSpecItem struct {
	OpenItem
	Bucket                 string                    `json:"bucket"`
	HistoryDifferenceCents int64                     `json:"history_difference_cents"`
	History                []BalanceSpecItemActivity `json:"history"`
}

type BalanceSpecItemActivity struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
	Date      string `json:"date"`
	EntryID   int64  `json:"entry_id"`
	Voucher   int64  `json:"voucher_number"`
	Cents     int64  `json:"change_cents"`
}

var specBuckets = []string{"not_due", "1_30", "31_60", "61_90", "over_90", "unknown"}

func ageBucket(asOf time.Time, due string) int {
	d, err := time.Parse(time.DateOnly, due)
	switch days := (asOf.Unix() - d.Unix()) / 86400; {
	case err != nil:
		return 5
	case days <= 0:
		return 0
	case days <= 30:
		return 1
	case days <= 60:
		return 2
	case days <= 90:
		return 3
	default:
		return 4
	}
}

func specControl(code string, total, control int64, items []OpenItem, asOf time.Time) BalanceSpecControl {
	c := BalanceSpecControl{Code: code, ControlCents: control, TotalCents: total, DifferenceCents: control - total}
	for _, k := range specBuckets {
		c.Ageing = append(c.Ageing, BalanceSpecAgeTotal{Bucket: k})
	}
	for _, item := range items {
		i := ageBucket(asOf, item.DueDate)
		c.Ageing[i].Cents += item.OutstandingCents
		c.Items = append(c.Items, BalanceSpecItem{OpenItem: item, Bucket: specBuckets[i], HistoryDifferenceCents: item.OutstandingCents})
	}
	return c
}

func (s *BalanceSpecification) loadOpenItems(ctx context.Context, q ledger.Querier) error {
	asOf, err := time.Parse(time.DateOnly, s.ToDate)
	if err != nil {
		return fmt.Errorf("specification cutoff: %w", err)
	}
	o, err := OpenItemsAsOf(ctx, q, s.ToDate)
	if err != nil {
		return err
	}
	s.AR = specControl(ledger.OpeningReceivablesAccount, o.ReceivablesCents, o.ControlARCents, o.Receivables, asOf)
	s.AP = specControl(ledger.OpeningPayablesAccount, o.PayablesCents, o.ControlAPCents, o.Payables, asOf)
	if len(s.AR.Items)+len(s.AP.Items) == 0 {
		return nil
	}
	// Use the same dated selection as the control totals. Keep both sides of
	// payment/credit reversals instead of dropping the original activity.
	rows, err := q.QueryContext(ctx, `WITH sales AS (`+openReceivablesSQL+`),
		purchases AS (`+openPayablesSQL+`), items AS (
			SELECT 'sales' AS kind, s.id, s.number, i.journal_entry_id, i.total_gross_cents, i.opening_id
			FROM sales s JOIN sales_invoices i ON i.id=s.id
			UNION ALL
			SELECT 'purchase', p.id, p.number, i.journal_entry_id, i.total_gross_cents, i.opening_id
			FROM purchases p JOIN purchase_invoices i ON i.id=p.id
		), activity AS (
			SELECT kind, id AS item_id, CASE WHEN opening_id IS NULL THEN 'invoice' ELSE 'opening' END AS activity,
				number AS ref, journal_entry_id AS entry_id, total_gross_cents AS cents FROM items
			UNION ALL
			SELECT 'sales', c.invoice_id, 'credit', c.number, c.journal_entry_id, c.total_gross_cents
				FROM sales_credit_notes c JOIN sales s ON s.id=c.invoice_id WHERE c.legacy_reversal=0
			UNION ALL
			SELECT 'sales', c.invoice_id, 'credit_reversal', c.number, j.reversed_by, -c.total_gross_cents
				FROM sales_credit_notes c JOIN sales s ON s.id=c.invoice_id JOIN journal_entries j ON j.id=c.journal_entry_id
				WHERE c.legacy_reversal=0
			UNION ALL
			SELECT p.kind, p.invoice_id, 'payment', CAST(p.id AS TEXT), p.journal_entry_id, -p.amount_cents
				FROM payments p JOIN items i ON i.kind=p.kind AND i.id=p.invoice_id
			UNION ALL
			SELECT p.kind, p.invoice_id, 'payment_reversal', CAST(p.id AS TEXT), p.reversal_entry_id, p.amount_cents
				FROM payments p JOIN items i ON i.kind=p.kind AND i.id=p.invoice_id
		)
		SELECT a.kind, a.item_id, a.activity, a.ref, j.date, j.id, j.number, a.cents
		FROM activity a JOIN journal_entries j ON j.id=a.entry_id WHERE j.date<=?1
		ORDER BY j.date, j.id, a.activity, a.ref`, s.ToDate)
	if err != nil {
		return fmt.Errorf("query balance specification item history: %w", err)
	}
	defer rows.Close()
	items := map[string]map[int64]*BalanceSpecItem{"sales": {}, "purchase": {}}
	for _, c := range []*BalanceSpecControl{&s.AR, &s.AP} {
		for i := range c.Items {
			item := &c.Items[i]
			items[item.Kind][item.ID] = item
		}
	}
	for rows.Next() {
		var kind string
		var id int64
		var h BalanceSpecItemActivity
		if err := rows.Scan(&kind, &id, &h.Kind, &h.Reference, &h.Date, &h.EntryID, &h.Voucher, &h.Cents); err != nil {
			return fmt.Errorf("read balance specification item history: %w", err)
		}
		item := items[kind][id]
		item.History = append(item.History, h)
		item.HistoryDifferenceCents -= h.Cents
	}
	for _, c := range []*BalanceSpecControl{&s.AR, &s.AP} {
		for _, item := range c.Items {
			if item.HistoryDifferenceCents != 0 {
				c.HistoryDifferenceCount++
				s.Reconciled = false
			}
		}
	}
	return rows.Err()
}
