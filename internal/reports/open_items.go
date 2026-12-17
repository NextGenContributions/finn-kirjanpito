package reports

import (
	"context"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// OpenItem is an invoice with an amount outstanding at a date.
type OpenItem struct {
	Kind             string `json:"kind"`
	ID               int64  `json:"id"`
	Number           string `json:"number"`
	Party            string `json:"party"`
	Date             string `json:"date"`
	DueDate          string `json:"due_date"`
	OutstandingCents int64  `json:"outstanding_cents"`
}

// OpenItems lists receivables and payables outstanding at AsOf from the
// dated invoice, credit, payment and reversal entries, and compares their
// totals with the 1700 and 2800 control balances at the same date.
type OpenItems struct {
	AsOf              string     `json:"as_of"`
	Receivables       []OpenItem `json:"receivables"`
	Payables          []OpenItem `json:"payables"`
	ReceivablesCents  int64      `json:"receivables_cents"`
	PayablesCents     int64      `json:"payables_cents"`
	ControlARCents    int64      `json:"control_ar_cents"`
	ControlAPCents    int64      `json:"control_ap_cents"`
	ARDifferenceCents int64      `json:"ar_difference_cents"`
	APDifferenceCents int64      `json:"ap_difference_cents"`
}

// Reconciled reports whether both item lists equal their control accounts.
func (o OpenItems) Reconciled() bool { return o.ARDifferenceCents == 0 && o.APDifferenceCents == 0 }

// An entry counts at asOf when booked on or before it; a reversal counts from its own date.
const bookedSQL = `(SELECT j.date <= ?1 AND NOT EXISTS (SELECT 1 FROM journal_entries r WHERE r.id = j.reversed_by AND r.date <= ?1)
	FROM journal_entries j WHERE j.id = %s)`

const appliedPaymentsSQL = `COALESCE((SELECT SUM(pm.amount_cents) FROM payments pm JOIN journal_entries pj ON pj.id = pm.journal_entry_id
	WHERE pm.kind = '%s' AND pm.invoice_id = %s AND pj.date <= ?1
	  AND NOT EXISTS (SELECT 1 FROM journal_entries r WHERE r.id = pm.reversal_entry_id AND r.date <= ?1)), 0)`

var openReceivablesSQL = `SELECT id, number, party, date, due_date, outstanding FROM (
	SELECT s.id, COALESCE(s.number, NULLIF(s.opening_ref, ''), '') AS number, s.customer_name AS party, s.date, s.due_date,
	  s.total_gross_cents
	  + COALESCE((SELECT SUM(c.total_gross_cents) FROM sales_credit_notes c JOIN journal_entries cj ON cj.id = c.journal_entry_id
	              WHERE c.invoice_id = s.id AND c.legacy_reversal = 0 AND cj.date <= ?1
	                AND NOT EXISTS (SELECT 1 FROM journal_entries r WHERE r.id = cj.reversed_by AND r.date <= ?1)), 0)
	  - ` + fmt.Sprintf(appliedPaymentsSQL, "sales", "s.id") + ` AS outstanding
	FROM sales_invoices s
	WHERE s.journal_entry_id IS NOT NULL AND ` + fmt.Sprintf(bookedSQL, "s.journal_entry_id") + `)
	WHERE outstanding <> 0 ORDER BY date, id`

var openPayablesSQL = `SELECT id, number, party, date, due_date, outstanding FROM (
	SELECT p.id, p.invoice_ref AS number, p.supplier_name AS party, p.date, p.due_date,
	  p.total_gross_cents - ` + fmt.Sprintf(appliedPaymentsSQL, "purchase", "p.id") + ` AS outstanding
	FROM purchase_invoices p
	WHERE p.journal_entry_id IS NOT NULL AND ` + fmt.Sprintf(bookedSQL, "p.journal_entry_id") + `)
	WHERE outstanding <> 0 ORDER BY date, id`

// OpenItemsAsOf builds the receivable and payable item lists at asOf
// (YYYY-MM-DD) and reconciles them with the control accounts.
func OpenItemsAsOf(ctx context.Context, q ledger.Querier, asOf string) (OpenItems, error) {
	if _, err := time.Parse(time.DateOnly, asOf); err != nil {
		return OpenItems{}, ledger.ErrInvalidDate
	}
	out := OpenItems{AsOf: asOf}
	var err error
	if out.Receivables, out.ReceivablesCents, err = openItemRows(ctx, q, "sales", openReceivablesSQL, asOf); err != nil {
		return OpenItems{}, err
	}
	if out.Payables, out.PayablesCents, err = openItemRows(ctx, q, "purchase", openPayablesSQL, asOf); err != nil {
		return OpenItems{}, err
	}
	if err = q.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN a.code = '1700' THEN p.debit_cents - p.credit_cents END), 0),
		COALESCE(SUM(CASE WHEN a.code = '2800' THEN p.credit_cents - p.debit_cents END), 0)
		FROM postings p JOIN accounts a ON a.id = p.account_id JOIN journal_entries j ON j.id = p.entry_id
		WHERE a.code IN ('1700', '2800') AND j.date <= ?`, asOf).Scan(&out.ControlARCents, &out.ControlAPCents); err != nil {
		return OpenItems{}, fmt.Errorf("load AR/AP control balances: %w", err)
	}
	out.ARDifferenceCents = out.ControlARCents - out.ReceivablesCents
	out.APDifferenceCents = out.ControlAPCents - out.PayablesCents
	return out, nil
}

func openItemRows(ctx context.Context, q ledger.Querier, kind, query, asOf string) ([]OpenItem, int64, error) {
	rows, err := q.QueryContext(ctx, query, asOf)
	if err != nil {
		return nil, 0, fmt.Errorf("list open %s items: %w", kind, err)
	}
	defer rows.Close()
	var out []OpenItem
	var total int64
	for rows.Next() {
		it := OpenItem{Kind: kind}
		if err := rows.Scan(&it.ID, &it.Number, &it.Party, &it.Date, &it.DueDate, &it.OutstandingCents); err != nil {
			return nil, 0, fmt.Errorf("scan open %s item: %w", kind, err)
		}
		total += it.OutstandingCents
		out = append(out, it)
	}
	return out, total, rows.Err()
}
