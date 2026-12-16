package tax

import (
	"context"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

const euSalesTreatments = `('` + string(CodeEUGoods) + `','` + string(CodeEUServices) + `')`

// This finds issued lines that appear reportable but have no original tax
// fact. Do not assume that pre-classification EU invoices are all services.
const missingEUSalesFacts = `
	SELECT s.id, COALESCE(NULLIF(s.vat_date, ''), s.date) AS tax_date
	FROM sales_invoices s
	JOIN sales_invoice_lines l ON l.invoice_id = s.id
	WHERE s.status <> 'draft' AND s.vat_scope_reason = ''
	  AND (l.vat_code IN ` + euSalesTreatments + ` OR (l.vat_code = '' AND s.vat_treatment = 'eu_b2b'))
	  AND NOT EXISTS (SELECT 1 FROM tax_events e
	    WHERE e.source_type = 'sales_invoice' AND e.source_id = s.id AND e.line_id = l.id
	      AND e.role = 'output' AND e.adjustment_of IS NULL AND e.treatment IN ` + euSalesTreatments + `)`

// EUSalesMonths finds candidate months, including net-zero or credit-only
// activity and historical reminders. Current invoice status and later changes
// to the company's VAT frequency cannot erase a statement month.
func EUSalesMonths(ctx context.Context, q ledger.Querier) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT substr(tax_date, 1, 7) AS month FROM tax_events
		WHERE role = 'output' AND treatment IN `+euSalesTreatments+`
		UNION SELECT substr(tax_date, 1, 7) FROM (`+missingEUSalesFacts+`)
		UNION SELECT period FROM eu_sales_list_revisions
		UNION SELECT period FROM deadlines WHERE kind = 'eu_sales'
		ORDER BY month DESC`)
	if err != nil {
		return nil, fmt.Errorf("query EU sales months: %w", err)
	}
	defer rows.Close()
	var months []string
	for rows.Next() {
		var month string
		if err := rows.Scan(&month); err != nil {
			return nil, fmt.Errorf("scan EU sales month: %w", err)
		}
		months = append(months, month)
	}
	return months, rows.Err()
}

// MissingEUSalesFacts returns invoices to review rather than estimating
// customer VAT IDs or goods/services amounts from unclassified history.
func MissingEUSalesFacts(ctx context.Context, q ledger.Querier, start, end string) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT id FROM (`+missingEUSalesFacts+`)
		WHERE tax_date BETWEEN ? AND ? ORDER BY id`, start, end)
	if err != nil {
		return nil, fmt.Errorf("query missing EU sales facts: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan missing EU sales fact: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
