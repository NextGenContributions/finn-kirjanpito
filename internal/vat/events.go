package vat

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Box is one computed return line.
type Box struct {
	BoxDef
	// Cents is the reported value: tax for tax lines, turnover or purchases
	// for base lines, the payable (negative = refundable) for 308.
	Cents int64
	// BaseCents is the informational net base of 301–303 (not reported).
	BaseCents int64
	// Rates splits 301–303 by the rate actually used (e.g. 24 % and 25.5 %).
	Rates []RatePart
	// Events counts the tax events (and legacy documents) behind the line.
	Events int
}

// RatePart is the rate detail of a domestic tax line.
type RatePart struct {
	RateBP    int
	BaseCents int64
	VATCents  int64
}

// EventLine is one signed tax event of the period with the lines it fills,
// for drill-down from a box to the event, its posting and its document.
type EventLine struct {
	ID              int64  `json:"id"`
	SourceType      string `json:"source_type"`
	SourceID        int64  `json:"source_id"`
	LineID          int64  `json:"line_id"`
	EntryID         int64  `json:"journal_entry_id"`
	EntryNumber     int64  `json:"journal_entry_number"`
	Role            string `json:"role"`
	Treatment       string `json:"treatment"`
	Jurisdiction    string `json:"jurisdiction"`
	RateBP          int    `json:"rate_bp"`
	TaxDate         string `json:"tax_date"`
	BaseCents       int64  `json:"base_cents"`
	VATCents        int64  `json:"vat_cents"`
	DeductibleCents int64  `json:"deductible_cents"`
	AdjustmentOf    *int64 `json:"adjustment_of,omitempty"`
	// Fields lists the return lines the event fills (field number or code).
	Fields []string `json:"fields"`
	// Link opens the source document; EntryLink opens the journal entry.
	Link      string `json:"link"`
	EntryLink string `json:"entry_link"`
}

type boxAccumulator struct {
	values map[string]*Box
}

func newBoxAccumulator() *boxAccumulator {
	a := &boxAccumulator{values: make(map[string]*Box, len(boxDefs))}
	for _, d := range boxDefs {
		a.values[d.Code] = &Box{BoxDef: d}
	}
	return a
}

func (a *boxAccumulator) add(code string, cents int64, base bool, rateBP int) {
	b := a.values[code]
	if base {
		b.BaseCents += cents
	} else {
		b.Cents += cents
	}
	if b.Group != GroupDomesticTax {
		return
	}
	i := slices.IndexFunc(b.Rates, func(r RatePart) bool { return r.RateBP == rateBP })
	if i < 0 {
		b.Rates = append(b.Rates, RatePart{RateBP: rateBP})
		i = len(b.Rates) - 1
	}
	if base {
		b.Rates[i].BaseCents += cents
	} else {
		b.Rates[i].VATCents += cents
	}
}

// hit applies resolved contributions and returns the fields they touched.
func (a *boxAccumulator) hit(hits []boxHit, rateBP int) []string {
	var fields []string
	for _, h := range hits {
		if h.Cents == 0 {
			continue
		}
		a.add(h.Box, h.Cents, h.Base, rateBP)
		b := a.values[h.Box]
		label := b.Field
		if label == "" {
			label = b.Code
		}
		if !slices.Contains(fields, label) {
			fields = append(fields, label)
			b.Events++
		}
	}
	return fields
}

// boxes finalises 308 = tax lines − 307 and returns the lines in display order.
func (a *boxAccumulator) boxes() []Box {
	var taxSum int64
	for _, d := range boxDefs {
		if d.Tax {
			taxSum += a.values[d.Code].Cents
		}
	}
	a.values[BoxPayable].Cents = taxSum - a.values[BoxDeductible].Cents
	out := make([]Box, 0, len(boxDefs))
	for _, d := range boxDefs {
		b := *a.values[d.Code]
		slices.SortFunc(b.Rates, func(x, y RatePart) int { return y.RateBP - x.RateBP })
		out = append(out, b)
	}
	return out
}

func documentLink(sourceType string, sourceID int64, entrySource string, entrySourceID, entryID int64) string {
	switch {
	case entrySource == ledger.SourceSalesCreditNote && entrySourceID > 0:
		return fmt.Sprintf("/credit-notes/%d", entrySourceID)
	case sourceType == ledger.TaxSourceSalesInvoice:
		return fmt.Sprintf("/sales/%d", sourceID)
	case sourceType == ledger.TaxSourcePurchaseInvoice:
		return fmt.Sprintf("/purchases/%d", sourceID)
	}
	return fmt.Sprintf("/journal/%d", entryID)
}

// addTaxEvents maps the signed tax events dated (by tax point) within the
// inclusive bounds. Credits and reversals carry negative amounts at the
// original rate and treatment, so document status never decides tax.
func (s *ReturnSummary) addTaxEvents(ctx context.Context, q ledger.Querier, acc *boxAccumulator, expected entryChecks, start, end string) error {
	rows, err := q.QueryContext(ctx,
		`SELECT te.id, te.source_type, te.source_id, te.line_id, te.journal_entry_id, j.number, j.source_type, j.source_id,
		        te.role, te.treatment, te.jurisdiction, te.rate_bp, te.tax_date, te.base_cents, te.vat_cents,
		        te.deductible_cents, te.adjustment_of, COALESCE(a.code, ''),
		        te.source_type = 'journal_entry' AND (
		            te.source_id <> j.id OR te.tax_date <> j.date OR c.posting_id IS NULL
		            OR c.classification <> te.treatment OR c.rate_bp <> te.rate_bp)
		 FROM tax_events te
		 JOIN journal_entries j ON j.id = te.journal_entry_id
		 LEFT JOIN postings p ON te.source_type = 'journal_entry' AND p.id = te.line_id AND p.entry_id = j.id
		 LEFT JOIN accounts a ON a.id = p.account_id
		 LEFT JOIN journal_vat_classifications c ON c.posting_id = p.id AND c.entry_id = j.id
		 WHERE te.tax_date >= ? AND te.tax_date <= ?
		 ORDER BY te.tax_date, te.id`, start, end)
	if err != nil {
		return fmt.Errorf("query tax events: %w", err)
	}
	defer rows.Close()
	docs := make(map[string]bool)
	for rows.Next() {
		var e EventLine
		var entrySource, manualAccount string
		var entrySourceID, adj sql.NullInt64
		var manualMismatch bool
		if err := rows.Scan(&e.ID, &e.SourceType, &e.SourceID, &e.LineID, &e.EntryID, &e.EntryNumber, &entrySource, &entrySourceID,
			&e.Role, &e.Treatment, &e.Jurisdiction, &e.RateBP, &e.TaxDate, &e.BaseCents, &e.VATCents,
			&e.DeductibleCents, &adj, &manualAccount, &manualMismatch); err != nil {
			return fmt.Errorf("scan tax events: %w", err)
		}
		if adj.Valid {
			e.AdjustmentOf = &adj.Int64
		}
		hits, rule, err := mapEvent(e.Role, e.Treatment, e.RateBP, e.BaseCents, e.VATCents, e.DeductibleCents)
		if err != nil {
			return fmt.Errorf("tax event %d: %w", e.ID, err)
		}
		if err := s.addFacts(e.SourceType, e.Role, e.Treatment, e.RateBP, e.BaseCents, e.VATCents, e.DeductibleCents); err != nil {
			return fmt.Errorf("tax event %d: %w", e.ID, err)
		}
		e.Fields = acc.hit(hits, e.RateBP)
		e.Link = documentLink(e.SourceType, e.SourceID, entrySource, entrySourceID.Int64, e.EntryID)
		e.EntryLink = fmt.Sprintf("/journal/%d", e.EntryID)
		s.Events = append(s.Events, e)

		var posting int64
		if e.SourceType == ledger.TaxSourceJournalEntry {
			posting = e.LineID
			if manualMismatch {
				s.sourceVariance(EventLine{}, e)
			}
		}
		out, in := expectedLedger(rule, e.VATCents, e.DeductibleCents)
		expected.expect(e.EntryID, e.EntryNumber, entrySource, posting, manualAccount, out, in)
		docs[fmt.Sprintf("%s:%d", e.SourceType, e.SourceID)] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate tax events: %w", err)
	}
	s.EventDocuments = len(docs)
	return nil
}

// Migration 0013 left the tax point, scenario and all line codes empty on
// old documents. Missing events alone are never evidence of a legacy invoice.
const legacySale = `si.vat_scenario = '' AND si.vat_date = ''
	AND NOT EXISTS (SELECT 1 FROM sales_invoice_lines l WHERE l.invoice_id = si.id AND l.vat_code <> '')
	AND NOT EXISTS (SELECT 1 FROM issued_documents d WHERE d.doc_type = 'sales_invoice' AND d.doc_id = si.id)
	AND NOT EXISTS (SELECT 1 FROM tax_events te WHERE te.source_type = 'sales_invoice' AND te.source_id = si.id)`

const legacyPurchase = `pi.vat_scenario = '' AND pi.vat_date = ''
	AND NOT EXISTS (SELECT 1 FROM purchase_invoice_lines l WHERE l.invoice_id = pi.id AND l.vat_code <> '')
	AND NOT EXISTS (SELECT 1 FROM purchase_drafts d WHERE d.invoice_id = pi.id)
	AND NOT EXISTS (SELECT 1 FROM tax_events te WHERE te.source_type = 'purchase_invoice' AND te.source_id = pi.id)`

// legacyItem is an ambiguous pre-P0.3 amount that needs a human decision.
type legacyItem struct {
	sourceType string
	id         int64
	label      string
	fields     string
	cents      int64
}

// addLegacySales is the compatibility path for invoices finalised before tax
// events existed (pre-P0.3): status-based selection by invoice date, exactly
// as those documents were reported before. Domestic rates fill 301–303;
// generic 0 % and EU B2B treatments are not split into fields here.
func (s *ReturnSummary) addLegacySales(ctx context.Context, q ledger.Querier, acc *boxAccumulator, expected entryChecks, start, end string) error {
	rows, err := q.QueryContext(
		ctx,
		`SELECT si.id, COALESCE(si.number, ''), si.vat_treatment, sl.vat_rate_bp, SUM(sl.net_cents), SUM(sl.vat_cents),
		        COALESCE(j.id, 0), COALESCE(j.number, 0)
		 FROM sales_invoices si
		 JOIN sales_invoice_lines sl ON sl.invoice_id = si.id
		 LEFT JOIN journal_entries j ON j.id = si.journal_entry_id
		 WHERE si.status IN ('sent', 'paid')
		   AND si.opening_id IS NULL
		   AND si.vat_scope_reason = ''
		   AND si.date >= ? AND si.date <= ?
		   AND `+legacySale+`
		 GROUP BY si.id, sl.vat_rate_bp ORDER BY si.id, sl.vat_rate_bp`,
		start, end,
	)
	if err != nil {
		return fmt.Errorf("query vat sales: %w", err)
	}
	defer rows.Close()

	var lastID int64
	var review []legacyItem
	for rows.Next() {
		var number, treatment string
		var rateBP int
		var id, netCents, vatCents, entryID, entryNumber int64
		if scanErr := rows.Scan(&id, &number, &treatment, &rateBP, &netCents, &vatCents, &entryID, &entryNumber); scanErr != nil {
			return fmt.Errorf("scan vat sales: %w", scanErr)
		}
		if id != lastID {
			s.LegacyDocuments++
			lastID = id
		}
		s.legacyKeys = append(s.legacyKeys, fmt.Sprintf("sale:%d:%d:%s:%d:%d:%d", id, entryID, treatment, rateBP, netCents, vatCents))
		expected.expect(entryID, entryNumber, ledger.SourceSalesInvoice, 0, "", vatCents, 0)
		s.TotalSalesNetCents += netCents

		ambiguous := []boxHit{{Box: InfoLegacyUnallocated, Cents: netCents}, {Box: InfoLegacyUnallocatedTaxes, Cents: vatCents}}
		switch {
		case treatment == "eu_b2b":
			s.SalesOutputVATCents += vatCents
			s.SalesNetEUB2BCents += netCents
			acc.hit(ambiguous, rateBP)
			review = append(review, legacyItem{ledger.TaxSourceSalesInvoice, id, number, "311/312", netCents})
		case treatment == "exempt" || rateBP == 0:
			s.SalesOutputVATCents += vatCents
			s.SalesNetZeroCents += netCents
			acc.hit(ambiguous, rateBP)
			review = append(review, legacyItem{ledger.TaxSourceSalesInvoice, id, number, "309/–", netCents})
		default:
			box, ok := rateBoxes[rateBP]
			if !ok {
				return fmt.Errorf("%w: legacy sales line at %d bp", tax.ErrUnsupportedVATRate, rateBP)
			}
			if err := s.addDomesticSale(rateBP, netCents, vatCents); err != nil {
				return err
			}
			acc.hit([]boxHit{{Box: box, Cents: vatCents}, {Box: box, Cents: netCents, Base: true}}, rateBP)
		}
	}
	if rowErr := rows.Err(); rowErr != nil {
		return fmt.Errorf("iterate vat sales: %w", rowErr)
	}
	s.addLegacyReview(review)
	return nil
}

// addLegacyPurchases is the compatibility path for purchases booked before
// tax events existed. Their VAT was claimed in full. A generic reverse-charge
// purchase cannot be placed in 301, 305 or 306 without guessing.
func (s *ReturnSummary) addLegacyPurchases(ctx context.Context, q ledger.Querier, acc *boxAccumulator, expected entryChecks, start, end string) error {
	rows, err := q.QueryContext(
		ctx,
		`SELECT pi.id, pi.supplier_name, pi.vat_treatment, pi.total_net_cents, pi.total_vat_cents,
		        COALESCE(j.id, 0), COALESCE(j.number, 0)
		 FROM purchase_invoices pi
		 LEFT JOIN journal_entries j ON j.id = pi.journal_entry_id
		 WHERE pi.status != 'reversed'
		   AND pi.opening_id IS NULL
		   AND pi.date >= ? AND pi.date <= ?
		   AND `+legacyPurchase+`
		 ORDER BY pi.id`,
		start, end,
	)
	if err != nil {
		return fmt.Errorf("query vat purchases: %w", err)
	}
	defer rows.Close()

	var review []legacyItem
	for rows.Next() {
		var id, netCents, vatCents, entryID, entryNumber int64
		var supplier, treatment string
		if scanErr := rows.Scan(&id, &supplier, &treatment, &netCents, &vatCents, &entryID, &entryNumber); scanErr != nil {
			return fmt.Errorf("scan vat purchases: %w", scanErr)
		}
		s.LegacyDocuments++
		s.legacyKeys = append(s.legacyKeys, fmt.Sprintf("purchase:%d:%d:%s:%d:%d", id, entryID, treatment, netCents, vatCents))
		s.TotalPurchasesNetCents += netCents
		var output int64
		switch treatment {
		case "reverse_charge", "eu_b2b":
			output = vatCents
			s.PurchasesReverseChargeNetCents += netCents
			s.PurchasesReverseChargeVATCents += vatCents
			s.PurchasesReverseChargeDeductibleCents += vatCents
			acc.hit([]boxHit{{Box: InfoLegacyUnallocatedTaxes, Cents: vatCents}, {Box: InfoLegacyUnallocated, Cents: netCents},
				{Box: BoxDeductible, Cents: vatCents}}, 0)
			review = append(review, legacyItem{ledger.TaxSourcePurchaseInvoice, id, supplier, "301/305/306", vatCents})
		default:
			s.PurchasesDomesticNetCents += netCents
			s.PurchasesDomesticVATCents += vatCents
			acc.hit([]boxHit{{Box: BoxDeductible, Cents: vatCents}, {Box: InfoDomesticPurchases, Cents: netCents}}, 0)
		}
		expected.expect(entryID, entryNumber, ledger.SourcePurchaseInvoice, 0, "", output, vatCents)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate vat purchases: %w", err)
	}
	s.addLegacyReview(review)
	return nil
}

func (s *ReturnSummary) addLegacyReview(items []legacyItem) {
	for _, it := range items {
		link := fmt.Sprintf("/sales/%d", it.id)
		if it.sourceType == ledger.TaxSourcePurchaseInvoice {
			link = fmt.Sprintf("/purchases/%d", it.id)
		}
		s.Variances = append(s.Variances, Variance{
			Kind: VarianceLegacyReview, Box: it.fields, SourceType: it.sourceType, SourceID: it.id,
			Description: it.label, DiffCents: it.cents, Link: link,
		})
	}
}
