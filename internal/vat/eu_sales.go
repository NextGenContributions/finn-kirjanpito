package vat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

const euSalesRuleVersion = "FI-VSRALVYV-1.4"

var (
	ErrEUSalesPeriod  = errors.New("EU sales lists use a calendar month (YYYY-MM)")
	ErrEUSalesOpen    = errors.New("the EU sales list month has not ended")
	ErrEUSalesBlocked = errors.New("EU sales facts need review before confirming or exporting")
	ErrEUSalesNoSales = errors.New("there are no EU sales to report for this month")
	ErrEUSalesStale   = errors.New("the EU sales list changed since review; reload it")
	ErrEUSalesChange  = errors.New("a replacement needs changed amounts and a prior submitted EU sales list")
)

type EUSalesAmounts struct {
	GoodsCents    int64 `json:"goods_cents"`
	ServicesCents int64 `json:"services_cents"`
	TotalCents    int64 `json:"total_cents"`
}

func (a *EUSalesAmounts) add(goods, services int64) {
	a.GoodsCents += goods
	a.ServicesCents += services
	a.TotalCents += goods + services
}

func (a EUSalesAmounts) difference(before EUSalesAmounts) EUSalesAmounts {
	var delta EUSalesAmounts
	delta.add(a.GoodsCents-before.GoodsCents, a.ServicesCents-before.ServicesCents)
	return delta
}

type EUSalesRow struct {
	VATID string `json:"vat_id"`
	EUSalesAmounts
}

type EUSalesIssue struct {
	Problem string `json:"problem"`
	EventID int64  `json:"event_id,omitempty"`
	Link    string `json:"link"`
}

type EUSalesFigures struct {
	Rows     []EUSalesRow   `json:"rows"`
	Totals   EUSalesAmounts `json:"totals"`
	EventIDs []int64        `json:"event_ids"`
	Issues   []EUSalesIssue `json:"issues,omitempty"`
}

type EUSalesChange struct {
	VATID string         `json:"vat_id"`
	After EUSalesAmounts `json:"replacement"`
	Delta EUSalesAmounts `json:"delta"`
}

type EUSalesList struct {
	Period      Period            `json:"period"`
	VATPeriod   string            `json:"vat_return_period,omitempty"`
	BusinessID  string            `json:"business_id"`
	RuleVersion string            `json:"rule_version"`
	Figures     EUSalesFigures    `json:"figures"`
	Revision    int               `json:"active_revision"`
	Revisions   []EUSalesRevision `json:"revisions"`
	InputDigest string            `json:"input_digest"`
	Stage       string            `json:"stage"`
	Changed     bool              `json:"changed_since_confirmation"`
	CanConfirm  bool              `json:"can_confirm"`
	CanCorrect  bool              `json:"can_correct"`
	Pending     []EUSalesChange   `json:"pending_changes,omitempty"`
}

func (s EUSalesList) FindRevision(n int) *EUSalesRevision {
	for i := range s.Revisions {
		if s.Revisions[i].Revision == n {
			return &s.Revisions[i]
		}
	}
	return nil
}

func euSalesPeriod(code string, today time.Time) (Period, error) {
	// VSRALVYV §2: always monthly, irrespective of the VAT return frequency.
	month, err := time.Parse("2006-01", code)
	if err != nil || month.Format("2006-01") != code || month.Year() < 1990 ||
		code > today.Format("2006-01") {
		return Period{}, ErrEUSalesPeriod
	}
	p, err := tax.BuildMonthlyPeriod(month.Year(), month.Month())
	if err != nil {
		return Period{}, err
	}
	p.DueDate = tax.EUSalesListDueDate(month).Format(time.DateOnly)
	return p, nil
}

// ComputeEUSalesList reads live signed facts and immutable filing history at
// the same cutoff. VAT return frequency selects only the reconciliation link.
func ComputeEUSalesList(ctx context.Context, q ledger.Querier, code string, today time.Time) (EUSalesList, error) {
	p, err := euSalesPeriod(code, today)
	if err != nil {
		return EUSalesList{}, err
	}
	q, closeRead, err := readSnapshot(ctx, q)
	if err != nil {
		return EUSalesList{}, err
	}
	defer closeRead()
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return EUSalesList{}, err
	}
	return computeEUSalesList(ctx, q, p, cal.VATPeriod, today)
}

func ListEUSalesLists(ctx context.Context, q ledger.Querier, today time.Time) ([]EUSalesList, error) {
	q, closeRead, err := readSnapshot(ctx, q)
	if err != nil {
		return nil, err
	}
	defer closeRead()
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return nil, err
	}
	months, err := tax.EUSalesMonths(ctx, q)
	if err != nil {
		return nil, err
	}
	lists := make([]EUSalesList, 0, len(months))
	for _, month := range months {
		if month > today.Format("2006-01") {
			continue
		}
		p, err := euSalesPeriod(month, today)
		if err != nil {
			return nil, fmt.Errorf("stored EU sales month %q: %w", month, err)
		}
		s, err := computeEUSalesList(ctx, q, p, cal.VATPeriod, today)
		if err != nil {
			return nil, err
		}
		lists = append(lists, s)
	}
	return lists, nil
}

func computeEUSalesList(ctx context.Context, q ledger.Querier, p Period, frequency string, today time.Time) (EUSalesList, error) {
	s := EUSalesList{Period: p, Stage: StageComputed, RuleVersion: euSalesRuleVersion}
	month, err := time.Parse(time.DateOnly, p.StartDate)
	if err != nil {
		return s, err
	}
	vatPeriod, err := tax.PeriodForDate(frequency, month)
	if err != nil {
		return s, err
	}
	s.VATPeriod = vatPeriod.Code
	if scanErr := q.QueryRowContext(ctx, `SELECT business_id FROM company WHERE id = 1`).Scan(&s.BusinessID); scanErr != nil {
		return s, fmt.Errorf("load EU sales list taxpayer: %w", scanErr)
	}
	s.Figures, err = collectEUSales(ctx, q, p.StartDate, p.EndDate)
	if err != nil {
		return s, err
	}
	s.Revisions, err = loadEUSalesRevisions(ctx, q, p.Code)
	if err != nil {
		return s, err
	}
	data, err := json.Marshal(s.snapshot())
	if err != nil {
		return s, fmt.Errorf("encode EU sales list: %w", err)
	}
	s.InputDigest = fmt.Sprintf("%x", sha256.Sum256(data))
	ready := p.EndDate < today.Format(time.DateOnly) && len(s.Figures.Issues) == 0
	if len(s.Revisions) == 0 {
		var legacy bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deadlines
			WHERE kind = 'eu_sales' AND period = ? AND status = 'done')`, p.Code).Scan(&legacy); err != nil {
			return s, fmt.Errorf("load legacy EU sales deadline: %w", err)
		}
		if legacy {
			s.Stage = StageLegacyMark
		}
		s.CanConfirm = ready && len(s.Figures.Rows) > 0
		return s, nil
	}
	head := s.Revisions[0]
	s.Revision, s.Stage = head.Revision, head.Stage()
	s.Changed = s.InputDigest != head.InputDigest
	base := s.lastSubmitted()
	if base != nil {
		s.Pending = euSalesDelta(base.Figures.Rows, s.Figures.Rows)
		s.CanCorrect = ready && s.Changed && len(s.Pending) > 0
	} else {
		s.CanConfirm = ready && s.Changed && len(s.Figures.Rows) > 0
	}
	return s, nil
}

func collectEUSales(ctx context.Context, q ledger.Querier, start, end string) (EUSalesFigures, error) {
	fig := EUSalesFigures{Rows: []EUSalesRow{}, EventIDs: []int64{}}
	rows, err := q.QueryContext(ctx, `SELECT e.id, e.source_type, e.source_id, e.treatment, e.jurisdiction,
		e.base_cents, e.rate_bp, e.vat_cents, e.deductible_cents,
		j.id, j.source_type, COALESCE(j.source_id, 0),
		d.id IS NOT NULL, COALESCE(json_extract(d.snapshot_json, '$.buyer.vat_number'), '')
		FROM tax_events e
		JOIN journal_entries j ON j.id = e.journal_entry_id
		LEFT JOIN issued_documents d ON e.source_type = 'sales_invoice' AND d.doc_type = 'sales_invoice' AND d.doc_id = e.source_id
		WHERE e.tax_date BETWEEN ? AND ? AND e.role = 'output' AND e.treatment IN (?, ?)
		ORDER BY e.id`, start, end, tax.CodeEUGoods, tax.CodeEUServices)
	if err != nil {
		return fig, fmt.Errorf("query EU sales events: %w", err)
	}
	defer rows.Close()
	byVAT := make(map[string]EUSalesAmounts)
	for rows.Next() {
		var id, sourceID, entryID, entrySourceID, cents, vatCents, deductible int64
		var rate int
		var source, treatment, jurisdiction, entrySource, vatID string
		var frozen bool
		if scanErr := rows.Scan(&id, &source, &sourceID, &treatment, &jurisdiction, &cents, &rate, &vatCents, &deductible,
			&entryID, &entrySource, &entrySourceID, &frozen, &vatID); scanErr != nil {
			return fig, fmt.Errorf("scan EU sales event: %w", scanErr)
		}
		fig.EventIDs = append(fig.EventIDs, id)
		goods := treatment == string(tax.CodeEUGoods)
		var problem string
		switch {
		case jurisdiction != "EU" || rate != 0 || vatCents != 0 || deductible != 0:
			problem = "classification"
		case !frozen:
			problem = "no_snapshot"
		default:
			problem = invoicing.CheckEUVATID(vatID, goods)
		}
		if problem != "" {
			fig.Issues = append(fig.Issues, EUSalesIssue{problem, id, documentLink(source, sourceID, entrySource, entrySourceID, entryID)})
			continue
		}
		vatID = invoicing.NormalizeVATID(vatID)
		a := byVAT[vatID]
		if goods {
			a.add(cents, 0)
		} else {
			a.add(0, cents)
		}
		byVAT[vatID] = a
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return fig, rowsErr
	}
	for vatID, amounts := range byVAT {
		fig.Rows = append(fig.Rows, EUSalesRow{vatID, amounts})
		fig.Totals.add(amounts.GoodsCents, amounts.ServicesCents)
	}
	slices.SortFunc(fig.Rows, func(a, b EUSalesRow) int { return strings.Compare(a.VATID, b.VATID) })
	missing, err := tax.MissingEUSalesFacts(ctx, q, start, end)
	if err != nil {
		return fig, err
	}
	for _, id := range missing {
		fig.Issues = append(fig.Issues, EUSalesIssue{Problem: "unclassified", Link: fmt.Sprintf("/sales/%d", id)})
	}
	return fig, nil
}

func euSalesDelta(before, after []EUSalesRow) []EUSalesChange {
	byVAT := make(map[string]EUSalesChange, len(before)+len(after))
	for _, row := range before {
		byVAT[row.VATID] = EUSalesChange{VATID: row.VATID, Delta: (EUSalesAmounts{}).difference(row.EUSalesAmounts)}
	}
	for _, row := range after {
		c := byVAT[row.VATID]
		c.VATID, c.After = row.VATID, row.EUSalesAmounts
		c.Delta.add(row.GoodsCents, row.ServicesCents)
		byVAT[row.VATID] = c
	}
	var delta []EUSalesChange
	for _, c := range byVAT {
		if c.Delta != (EUSalesAmounts{}) {
			delta = append(delta, c)
		}
	}
	slices.SortFunc(delta, func(a, b EUSalesChange) int { return strings.Compare(a.VATID, b.VATID) })
	return delta
}
