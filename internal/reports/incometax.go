package reports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Income tax workpaper (yhteisövero): reviewed book-to-tax adjustments, the
// loss pool, the tax-year rate, prepayments and the controlled tax entry. It
// supports the 6B return; it never records a 6B filing.

var (
	ErrIncomeTaxInvalid     = errors.New("invalid income tax workpaper input")
	ErrIncomeTaxStale       = errors.New("the income tax workpaper changed after it was reviewed; preview it again")
	ErrIncomeTaxRecorded    = errors.New("the income tax workpaper of this year is already recorded; reverse it with a reason first")
	ErrIncomeTaxOrder       = errors.New("a later financial year has a recorded income tax workpaper; reverse the later years first")
	ErrIncomeTaxUnverified  = errors.New("the financial year is not verified for the income tax entry")
	ErrIncomeTaxNotRecorded = errors.New("no recorded income tax workpaper for this year")
	ErrIncomeTaxNotFound    = errors.New("income tax adjustment or confirmed loss not found")
)

// Accounts of the income tax entry.
const (
	IncomeTaxExpenseAccount = "9900"
	IncomeTaxPayableAccount = "2940"
	IncomeTaxPrepaidAccount = "1765"
)

// Blockers that prevent recording the workpaper now.
const (
	IncomeTaxBlockYearOpen      = "year_open"
	IncomeTaxBlockUnbalanced    = "tb_unbalanced"
	IncomeTaxBlockSealed        = "sealed"
	IncomeTaxBlockClosing       = "closing_posted"
	IncomeTaxBlockLaterRecorded = "later_recorded"
	IncomeTaxBlockRecorded      = "recorded"
)

const incomeTaxNoteLimit = 1000

// IncomeTaxAdjustment is one reviewed adjustment with its legal source.
type IncomeTaxAdjustment struct {
	ID             int64  `json:"id"`
	Category       string `json:"category"`
	BaseCents      int64  `json:"base_cents"`
	EffectCents    int64  `json:"effect_cents"`
	Note           string `json:"note"`
	LegalSource    string `json:"legal_source"`
	LegalSourceURL string `json:"legal_source_url,omitempty"`
	Manual         bool   `json:"manual"`
	CreatedBy      string `json:"created_by,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
}

// IncomeTaxLossRow is one year of the loss carry-forward pool as seen from the workpaper year.
type IncomeTaxLossRow struct {
	LossYear        int    `json:"loss_year"`
	TaxYear         int    `json:"tax_year"`
	Source          string `json:"source"`
	ConfirmedID     int64  `json:"confirmed_id,omitempty"`
	Note            string `json:"note,omitempty"`
	OriginalCents   int64  `json:"original_cents"`
	UsedBeforeCents int64  `json:"used_before_cents"`
	AvailableCents  int64  `json:"available_cents"`
	UsedNowCents    int64  `json:"used_now_cents"`
	RemainingCents  int64  `json:"remaining_cents"`
	LastTaxYear     int    `json:"last_tax_year"`
	Expired         bool   `json:"expired"`
}

// IncomeTaxLine is one planned or posted line of the tax entry.
type IncomeTaxLine struct {
	AccountCode string `json:"account_code"`
	DebitCents  int64  `json:"debit_cents"`
	CreditCents int64  `json:"credit_cents"`
}

// IncomeTaxStep is one plain-language computation step.
type IncomeTaxStep struct {
	Key         string `json:"key"`
	AmountCents int64  `json:"amount_cents"`
	Explanation string `json:"explanation"`
}

// IncomeTaxRecord is a recorded workpaper and its tax entry, if any.
type IncomeTaxRecord struct {
	ID               int64               `json:"id"`
	Year             int                 `json:"year"`
	PostingDate      string              `json:"posting_date"`
	JournalEntryID   *int64              `json:"journal_entry_id,omitempty"`
	Digest           string              `json:"digest"`
	TaxableCents     int64               `json:"taxable_cents"`
	TaxCents         int64               `json:"tax_cents"`
	LossUsedCents    int64               `json:"loss_used_cents"`
	LossCreatedCents int64               `json:"loss_created_cents"`
	PostedBy         string              `json:"posted_by"`
	PostedAt         string              `json:"posted_at"`
	ReversalEntryID  *int64              `json:"reversal_entry_id,omitempty"`
	ReversedBy       string              `json:"reversed_by,omitempty"`
	ReversedAt       string              `json:"reversed_at,omitempty"`
	ReverseReason    string              `json:"reverse_reason,omitempty"`
	LossUses         []tax.LossUse       `json:"loss_uses"`
	Workpaper        *IncomeTaxWorkpaper `json:"workpaper,omitempty"`
}

// Active reports whether the record has not been reversed.
func (r IncomeTaxRecord) Active() bool { return r.ReversedAt == "" }

// IncomeTaxWorkpaper is the computed workpaper of one financial year.
type IncomeTaxWorkpaper struct {
	Year              int                      `json:"year"`
	FYStartDate       string                   `json:"fy_start_date"`
	FYEndDate         string                   `json:"fy_end_date"`
	TaxYear           int                      `json:"tax_year"`
	PreTaxProfitCents int64                    `json:"pre_tax_profit_cents"`
	Input             tax.CorporateTaxInput    `json:"input"`
	Adjustments       []IncomeTaxAdjustment    `json:"adjustments"`
	Losses            []IncomeTaxLossRow       `json:"losses"`
	Calc              tax.CorporateTaxResult   `json:"calculation"`
	Lines             []IncomeTaxLine          `json:"planned_lines"`
	PostingDate       string                   `json:"default_posting_date"`
	Steps             []IncomeTaxStep          `json:"steps"`
	CheckKeys         []string                 `json:"check_keys"`
	Checks            []string                 `json:"checks"`
	Blockers          []string                 `json:"blockers"`
	Digest            string                   `json:"digest"`
	Recorded          *IncomeTaxRecord         `json:"recorded,omitempty"`
	RecordedStale     bool                     `json:"recorded_stale"`
	History           []IncomeTaxRecord        `json:"history,omitempty"`
	Categories        []tax.AdjustmentCategory `json:"categories,omitempty"`
	Filed             bool                     `json:"filed"`
	FilingNote        string                   `json:"filing_note"`
}

// CanRecord reports whether the workpaper can be recorded now.
func (wp IncomeTaxWorkpaper) CanRecord() bool { return len(wp.Blockers) == 0 }

// HasBlocker reports whether key prevents recording.
func (wp IncomeTaxWorkpaper) HasBlocker(key string) bool {
	for _, b := range wp.Blockers {
		if b == key {
			return true
		}
	}
	return false
}

type incomeTaxDigest struct {
	Year        int                    `json:"year"`
	Start       string                 `json:"start"`
	End         string                 `json:"end"`
	Input       tax.CorporateTaxInput  `json:"input"`
	Adjustments []incomeTaxDigestLine  `json:"adjustments"`
	Losses      []IncomeTaxLossRow     `json:"losses"`
	Calc        tax.CorporateTaxResult `json:"calc"`
	Lines       []IncomeTaxLine        `json:"lines"`
}

type incomeTaxDigestLine struct {
	ID        int64  `json:"id"`
	Category  string `json:"category"`
	BaseCents int64  `json:"base_cents"`
	Note      string `json:"note"`
}

// BuildIncomeTaxWorkpaper computes the workpaper of fyYear from the books. It never writes.
func BuildIncomeTaxWorkpaper(ctx context.Context, q ledger.Querier, fyYear int, now time.Time) (IncomeTaxWorkpaper, error) {
	comp, err := invoicing.LoadCompanyProfile(ctx, q)
	if err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	start, end := tax.FinancialYearBounds(fyYear, comp.FYStartMonth)
	wp := IncomeTaxWorkpaper{Year: fyYear, FYStartDate: start.Format(time.DateOnly), FYEndDate: end.Format(time.DateOnly),
		TaxYear: end.Year(), Categories: tax.AdjustmentCategories(), Blockers: []string{},
		FilingNote: "The workpaper supports the 6B return. Printing, exporting or recording it never marks 6B as filed or submitted; record the filing separately after filing outside the app."}
	wp.PostingDate = wp.FYEndDate
	if wp.History, err = listIncomeTaxRecords(ctx, q, fyYear); err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	var ownEntry int64
	for i := range wp.History {
		if wp.History[i].Active() {
			wp.Recorded = &wp.History[i]
			if wp.Recorded.JournalEntryID != nil {
				ownEntry = *wp.Recorded.JournalEntryID
			}
		}
	}
	is, err := PMAIncomeStatement(ctx, q, wp.FYStartDate, wp.FYEndDate)
	if err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	wp.PreTaxProfitCents = is.PreTaxProfitCents
	in := tax.CorporateTaxInput{TaxYear: wp.TaxYear, PreTaxCents: is.PreTaxProfitCents, Adjustments: []tax.CorporateAdjustment{}}
	if err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(p.debit_cents-p.credit_cents),0) FROM postings p
		JOIN accounts a ON a.id=p.account_id JOIN journal_entries j ON j.id=p.entry_id
		WHERE a.type='expense' AND a.pma_group='income_taxes' AND j.source_type!='year_closing'
		AND j.date>=? AND j.date<=? AND j.id!=?`, wp.FYStartDate, wp.FYEndDate, ownEntry).Scan(&in.ExpensedCents); err != nil {
		return IncomeTaxWorkpaper{}, fmt.Errorf("income tax already expensed: %w", err)
	}
	if err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(p.debit_cents-p.credit_cents),0) FROM postings p
		JOIN accounts a ON a.id=p.account_id JOIN journal_entries j ON j.id=p.entry_id
		WHERE a.code=? AND j.date<=? AND j.id!=?`, IncomeTaxPrepaidAccount, wp.FYEndDate, ownEntry).Scan(&in.AdvancesCents); err != nil {
		return IncomeTaxWorkpaper{}, fmt.Errorf("income tax prepayments: %w", err)
	}
	if err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(p.credit_cents-p.debit_cents),0) FROM postings p
		JOIN accounts a ON a.id=p.account_id JOIN journal_entries j ON j.id=p.entry_id
		WHERE a.code=? AND j.date<=? AND j.id!=?`, IncomeTaxPayableAccount, wp.FYEndDate, ownEntry).Scan(&in.AccruedPayableCents); err != nil {
		return IncomeTaxWorkpaper{}, fmt.Errorf("income tax accrued payable: %w", err)
	}
	if wp.Adjustments, err = listIncomeTaxAdjustments(ctx, q, fyYear); err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	for _, a := range wp.Adjustments {
		in.Adjustments = append(in.Adjustments, tax.CorporateAdjustment{Category: a.Category, BaseCents: a.BaseCents})
	}
	if wp.Losses, err = incomeTaxLossPool(ctx, q, fyYear, comp.FYStartMonth, wp.TaxYear); err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	for _, l := range wp.Losses {
		if l.AvailableCents > 0 {
			in.Losses = append(in.Losses, tax.LossLayer{LossYear: l.LossYear, TaxYear: l.TaxYear, AvailableCents: l.AvailableCents})
		}
	}
	wp.Input = in
	if wp.Calc, err = tax.ComputeCorporateTax(in); err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	for i := range wp.Losses {
		for _, u := range wp.Calc.LossUses {
			if u.LossYear == wp.Losses[i].LossYear {
				wp.Losses[i].UsedNowCents = u.Cents
			}
		}
		wp.Losses[i].RemainingCents = wp.Losses[i].AvailableCents - wp.Losses[i].UsedNowCents
	}
	wp.Lines = incomeTaxLines(wp.Calc)
	if err = incomeTaxBlockers(ctx, q, &wp, now); err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	lines := make([]incomeTaxDigestLine, 0, len(wp.Adjustments))
	for _, a := range wp.Adjustments {
		lines = append(lines, incomeTaxDigestLine{ID: a.ID, Category: a.Category, BaseCents: a.BaseCents, Note: a.Note})
	}
	raw, err := json.Marshal(incomeTaxDigest{Year: fyYear, Start: wp.FYStartDate, End: wp.FYEndDate, Input: in,
		Adjustments: lines, Losses: wp.Losses, Calc: wp.Calc, Lines: wp.Lines})
	if err != nil {
		return IncomeTaxWorkpaper{}, err
	}
	sum := sha256.Sum256(raw)
	wp.Digest = hex.EncodeToString(sum[:])
	wp.RecordedStale = wp.Recorded != nil && wp.Recorded.Digest != wp.Digest
	wp.CheckKeys = incomeTaxCheckKeys(wp)
	wp.Localize("en")
	return wp, nil
}

// PlanIncomeTaxLines returns the entry lines a computation would book.
func PlanIncomeTaxLines(c tax.CorporateTaxResult) []IncomeTaxLine { return incomeTaxLines(c) }

// incomeTaxLines plans the VAT-neutral entry: the tax still to expense goes
// to 9900 against prepayments on 1765 first and 2940 for the rest; an excess
// already expensed first reverses unpaid accruals, then becomes a receivable.
func incomeTaxLines(c tax.CorporateTaxResult) []IncomeTaxLine {
	add := c.AdditionalExpenseCents
	switch {
	case add > 0:
		lines := []IncomeTaxLine{{AccountCode: IncomeTaxExpenseAccount, DebitCents: add}}
		fromPrepaid := min(add, max(c.AdvancesCents, 0))
		if fromPrepaid > 0 {
			lines = append(lines, IncomeTaxLine{AccountCode: IncomeTaxPrepaidAccount, CreditCents: fromPrepaid})
		}
		if add > fromPrepaid {
			lines = append(lines, IncomeTaxLine{AccountCode: IncomeTaxPayableAccount, CreditCents: add - fromPrepaid})
		}
		return lines
	case add < 0:
		lines := make([]IncomeTaxLine, 0, 3)
		fromPayable := min(-add, max(c.AccruedPayableCents, 0))
		if fromPayable > 0 {
			lines = append(lines, IncomeTaxLine{AccountCode: IncomeTaxPayableAccount, DebitCents: fromPayable})
		}
		if -add > fromPayable {
			lines = append(lines, IncomeTaxLine{AccountCode: IncomeTaxPrepaidAccount, DebitCents: -add - fromPayable})
		}
		return append(lines, IncomeTaxLine{AccountCode: IncomeTaxExpenseAccount, CreditCents: -add})
	}
	return []IncomeTaxLine{}
}

func incomeTaxBlockers(ctx context.Context, q ledger.Querier, wp *IncomeTaxWorkpaper, now time.Time) error {
	if wp.FYEndDate >= now.UTC().Format(time.DateOnly) {
		wp.Blockers = append(wp.Blockers, IncomeTaxBlockYearOpen)
	}
	tb, err := BuildTrialBalance(ctx, q, wp.FYEndDate)
	if err != nil {
		return err
	}
	if !tb.Balanced {
		wp.Blockers = append(wp.Blockers, IncomeTaxBlockUnbalanced)
	}
	sealed, err := IsYearLocked(ctx, q, wp.Year)
	if err != nil {
		return err
	}
	if sealed {
		wp.Blockers = append(wp.Blockers, IncomeTaxBlockSealed)
	}
	if _, closed, closeErr := currentClosing(ctx, q, wp.Year); closeErr != nil {
		return closeErr
	} else if closed && len(wp.Lines) > 0 {
		wp.Blockers = append(wp.Blockers, IncomeTaxBlockClosing)
	}
	later, err := laterIncomeTaxRecorded(ctx, q, wp.Year)
	if err != nil {
		return err
	}
	if later {
		wp.Blockers = append(wp.Blockers, IncomeTaxBlockLaterRecorded)
	}
	if wp.Recorded != nil {
		wp.Blockers = append(wp.Blockers, IncomeTaxBlockRecorded)
	}
	return nil
}

func laterIncomeTaxRecorded(ctx context.Context, q ledger.Querier, fyYear int) (bool, error) {
	var later bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM income_tax_postings WHERE fy_year>? AND reversed_at IS NULL)`, fyYear).Scan(&later)
	return later, err
}

func incomeTaxCheckKeys(wp IncomeTaxWorkpaper) []string {
	keys := []string{"check_fines", "check_representation", "check_interest", "check_dividends", "check_losses", "check_ownership",
		"check_advances", "check_expensed", "check_rate"}
	if wp.RecordedStale {
		keys = append([]string{"check_stale"}, keys...)
	}
	for _, l := range wp.Losses {
		if l.Expired && l.OriginalCents > l.UsedBeforeCents {
			keys = append(keys, "check_expired")
			break
		}
	}
	return append(keys, "check_not_filed")
}

// Localize fills the plain-language step explanations and check hints.
func (wp *IncomeTaxWorkpaper) Localize(lang string) {
	c := wp.Calc
	fmtEUR := func(cents int64) string { return money.FormatEUR(cents, lang) }
	steps := []IncomeTaxStep{
		{Key: "pretax", AmountCents: c.PreTaxCents, Explanation: i18n.T(lang, "incometax.step_pretax", wp.FYStartDate, wp.FYEndDate)},
		{Key: "add_back", AmountCents: c.AddBackCents, Explanation: i18n.T(lang, "incometax.step_add_back")},
		{Key: "deduction", AmountCents: -c.DeductionCents, Explanation: i18n.T(lang, "incometax.step_deduction")},
		{Key: "taxable_before_loss", AmountCents: c.TaxableBeforeLossCents, Explanation: i18n.T(lang, "incometax.step_taxable_before_loss")},
	}
	if c.LossCreatedCents > 0 {
		steps = append(steps, IncomeTaxStep{Key: "loss_created", AmountCents: c.LossCreatedCents,
			Explanation: i18n.T(lang, "incometax.step_loss_created", wp.TaxYear, tax.LossLastTaxYear(wp.TaxYear))})
	} else {
		steps = append(steps, IncomeTaxStep{Key: "loss_used", AmountCents: -c.LossUsedCents,
			Explanation: i18n.T(lang, "incometax.step_loss_used", fmtEUR(c.LossAvailableCents))})
	}
	steps = append(steps,
		IncomeTaxStep{Key: "taxable", AmountCents: c.TaxableCents, Explanation: i18n.T(lang, "incometax.step_taxable")},
		IncomeTaxStep{Key: "tax", AmountCents: c.TaxCents, Explanation: i18n.T(lang, "incometax.step_tax", tax.FormatRatePct(c.RateBP), wp.TaxYear, c.RateSource)},
		IncomeTaxStep{Key: "advances", AmountCents: -c.AdvancesCents, Explanation: i18n.T(lang, "incometax.step_advances", IncomeTaxPrepaidAccount)},
		IncomeTaxStep{Key: "expensed", AmountCents: -c.ExpensedCents, Explanation: i18n.T(lang, "incometax.step_expensed", IncomeTaxExpenseAccount)},
	)
	remaining := "incometax.step_payable"
	if c.RemainingCents < 0 {
		remaining = "incometax.step_refundable"
	}
	steps = append(steps, IncomeTaxStep{Key: "remaining", AmountCents: c.RemainingCents, Explanation: i18n.T(lang, remaining)})
	wp.Steps = steps
	wp.Checks = make([]string, 0, len(wp.CheckKeys))
	for _, k := range wp.CheckKeys {
		wp.Checks = append(wp.Checks, i18n.T(lang, "incometax."+k))
	}
}

func listIncomeTaxAdjustments(ctx context.Context, q ledger.Querier, fyYear int) ([]IncomeTaxAdjustment, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.id,a.category,a.base_cents,a.note,COALESCE(u.name,''),a.created_at
		FROM income_tax_adjustments a LEFT JOIN users u ON u.id=a.created_by
		WHERE a.fy_year=? AND a.removed_at IS NULL ORDER BY a.id`, fyYear)
	if err != nil {
		return nil, fmt.Errorf("list income tax adjustments: %w", err)
	}
	defer rows.Close()
	out := []IncomeTaxAdjustment{}
	for rows.Next() {
		var a IncomeTaxAdjustment
		if err := rows.Scan(&a.ID, &a.Category, &a.BaseCents, &a.Note, &a.CreatedBy, &a.CreatedAt); err != nil {
			return nil, err
		}
		c, ok := tax.LookupAdjustment(a.Category)
		if !ok {
			return nil, fmt.Errorf("%w: unknown category %q", ErrIncomeTaxInvalid, a.Category)
		}
		a.EffectCents, a.LegalSource, a.LegalSourceURL, a.Manual = c.Effect(a.BaseCents), c.Source, c.SourceURL, c.Manual
		out = append(out, a)
	}
	return out, rows.Err()
}

func queryIncomeTaxRows(ctx context.Context, q ledger.Querier, what, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// incomeTaxLossPool builds the pool of losses from years before fyYear: a
// loss confirmed by Vero supersedes the loss computed by that year's recorded
// workpaper; recorded earlier years consume it oldest first.
func incomeTaxLossPool(ctx context.Context, q ledger.Querier, fyYear, fyStartMonth, taxYear int) ([]IncomeTaxLossRow, error) {
	byYear := map[int]*IncomeTaxLossRow{}
	get := func(year int) *IncomeTaxLossRow {
		if byYear[year] == nil {
			_, end := tax.FinancialYearBounds(year, fyStartMonth)
			byYear[year] = &IncomeTaxLossRow{LossYear: year, TaxYear: end.Year(), LastTaxYear: tax.LossLastTaxYear(end.Year())}
		}
		return byYear[year]
	}
	err := queryIncomeTaxRows(ctx, q, "income tax computed losses", `SELECT fy_year,loss_created_cents FROM income_tax_postings
		WHERE reversed_at IS NULL AND fy_year<? AND loss_created_cents>0`, []any{fyYear}, func(rows *sql.Rows) error {
		var year int
		var cents int64
		if err := rows.Scan(&year, &cents); err != nil {
			return err
		}
		r := get(year)
		r.Source, r.OriginalCents = "workpaper", cents
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = queryIncomeTaxRows(ctx, q, "income tax confirmed losses", `SELECT id,loss_year,amount_cents,note FROM income_tax_losses
		WHERE removed_at IS NULL AND loss_year<?`, []any{fyYear}, func(rows *sql.Rows) error {
		var id, cents int64
		var year int
		var note string
		if scanErr := rows.Scan(&id, &year, &cents, &note); scanErr != nil {
			return scanErr
		}
		r := get(year)
		r.Source, r.ConfirmedID, r.OriginalCents, r.Note = "confirmed", id, cents, note
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = queryIncomeTaxRows(ctx, q, "income tax loss uses", `SELECT u.loss_year,SUM(u.cents) FROM income_tax_loss_uses u
		JOIN income_tax_postings p ON p.id=u.posting_id WHERE p.reversed_at IS NULL AND p.fy_year<? GROUP BY u.loss_year`, []any{fyYear}, func(rows *sql.Rows) error {
		var year int
		var cents int64
		if scanErr := rows.Scan(&year, &cents); scanErr != nil {
			return scanErr
		}
		get(year).UsedBeforeCents = cents
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]IncomeTaxLossRow, 0, len(byYear))
	for _, r := range byYear {
		if r.OriginalCents == 0 {
			continue
		}
		r.Expired = taxYear > r.LastTaxYear
		if !r.Expired {
			r.AvailableCents = max(r.OriginalCents-r.UsedBeforeCents, 0)
		}
		r.RemainingCents = r.AvailableCents
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LossYear < out[j].LossYear })
	return out, nil
}

func listIncomeTaxRecords(ctx context.Context, q ledger.Querier, fyYear int) ([]IncomeTaxRecord, error) {
	rows, err := q.QueryContext(ctx, `SELECT p.id,p.fy_year,p.posting_date,p.journal_entry_id,p.digest,p.taxable_cents,p.tax_cents,
		p.loss_used_cents,p.loss_created_cents,COALESCE(u.name,''),p.posted_at,p.reversal_entry_id,COALESCE(r.name,''),
		COALESCE(p.reversed_at,''),p.reverse_reason,p.workpaper_json
		FROM income_tax_postings p LEFT JOIN users u ON u.id=p.posted_by LEFT JOIN users r ON r.id=p.reversed_by
		WHERE (?=0 OR p.fy_year=?) ORDER BY p.fy_year,p.id`, fyYear, fyYear)
	if err != nil {
		return nil, fmt.Errorf("list income tax records: %w", err)
	}
	defer rows.Close()
	out := []IncomeTaxRecord{}
	for rows.Next() {
		var r IncomeTaxRecord
		var frozen string
		if err := rows.Scan(&r.ID, &r.Year, &r.PostingDate, &r.JournalEntryID, &r.Digest, &r.TaxableCents, &r.TaxCents,
			&r.LossUsedCents, &r.LossCreatedCents, &r.PostedBy, &r.PostedAt, &r.ReversalEntryID, &r.ReversedBy,
			&r.ReversedAt, &r.ReverseReason, &frozen); err != nil {
			return nil, err
		}
		var paper IncomeTaxWorkpaper
		if err := json.Unmarshal([]byte(frozen), &paper); err != nil {
			return nil, fmt.Errorf("read frozen income tax workpaper %d: %w", r.ID, err)
		}
		r.Workpaper = &paper
		r.LossUses = paper.Calc.LossUses
		if r.LossUses == nil {
			r.LossUses = []tax.LossUse{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListIncomeTaxRecords returns every recorded workpaper (all years when fyYear is 0).
func ListIncomeTaxRecords(ctx context.Context, q ledger.Querier, fyYear int) ([]IncomeTaxRecord, error) {
	return listIncomeTaxRecords(ctx, q, fyYear)
}

// ActiveIncomeTaxRecord returns the recorded, unreversed workpaper of fyYear, or nil.
func ActiveIncomeTaxRecord(ctx context.Context, q ledger.Querier, fyYear int) (*IncomeTaxRecord, error) {
	records, err := listIncomeTaxRecords(ctx, q, fyYear)
	if err != nil {
		return nil, err
	}
	for i := range records {
		if records[i].Active() {
			return &records[i], nil
		}
	}
	return nil, nil
}

// IncomeTaxPostInput confirms exactly the reviewed workpaper.
type IncomeTaxPostInput struct {
	Digest      string `json:"digest"`
	PostingDate string `json:"posting_date,omitempty"`
}

// PostIncomeTax records the reviewed workpaper and books its VAT-neutral tax
// entry in the caller's financial year. A retry with the same digest returns
// the existing record; the entry appears once.
func PostIncomeTax(ctx context.Context, db *sql.DB, fyYear int, in IncomeTaxPostInput, actor *int64, now time.Time) (IncomeTaxRecord, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return IncomeTaxRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, actor); roleErr != nil {
		return IncomeTaxRecord{}, roleErr
	}
	wp, err := BuildIncomeTaxWorkpaper(ctx, tx, fyYear, now)
	if err != nil {
		return IncomeTaxRecord{}, err
	}
	digest := strings.TrimSpace(in.Digest)
	if wp.Recorded != nil {
		if wp.Recorded.Digest == digest && !wp.RecordedStale {
			return *wp.Recorded, nil
		}
		return IncomeTaxRecord{}, ErrIncomeTaxRecorded
	}
	if digest != wp.Digest {
		return IncomeTaxRecord{}, ErrIncomeTaxStale
	}
	if wp.HasBlocker(IncomeTaxBlockSealed) {
		return IncomeTaxRecord{}, sealedLockError(fyYear, wp.FYEndDate)
	}
	if wp.HasBlocker(IncomeTaxBlockLaterRecorded) {
		return IncomeTaxRecord{}, ErrIncomeTaxOrder
	}
	if wp.HasBlocker(IncomeTaxBlockYearOpen) {
		return IncomeTaxRecord{}, fmt.Errorf("%w: the financial year ends on %s", ErrIncomeTaxUnverified, wp.FYEndDate)
	}
	if wp.HasBlocker(IncomeTaxBlockUnbalanced) {
		return IncomeTaxRecord{}, fmt.Errorf("%w: the trial balance does not balance at %s", ErrIncomeTaxUnverified, wp.FYEndDate)
	}
	date := strings.TrimSpace(in.PostingDate)
	if date == "" {
		date = wp.FYEndDate
	}
	if !validDate(date) || date < wp.FYStartDate || date > wp.FYEndDate {
		return IncomeTaxRecord{}, fmt.Errorf("%w: the posting date must fall within %s – %s", ErrIncomeTaxInvalid, wp.FYStartDate, wp.FYEndDate)
	}
	frozen := wp
	frozen.History, frozen.Recorded, frozen.Categories, frozen.Blockers = nil, nil, nil, []string{}
	frozen.PostingDate = date
	raw, err := json.Marshal(frozen)
	if err != nil {
		return IncomeTaxRecord{}, err
	}
	postedAt := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `INSERT INTO income_tax_postings (fy_year,posting_date,digest,workpaper_json,taxable_cents,tax_cents,
		loss_used_cents,loss_created_cents,posted_by,posted_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		fyYear, date, wp.Digest, string(raw), wp.Calc.TaxableCents, wp.Calc.TaxCents, wp.Calc.LossUsedCents, wp.Calc.LossCreatedCents, actor, postedAt)
	if err != nil {
		return IncomeTaxRecord{}, fmt.Errorf("record income tax workpaper: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return IncomeTaxRecord{}, err
	}
	var entryID *int64
	if len(wp.Lines) > 0 {
		lines := make([]ledger.PostingInput, 0, len(wp.Lines))
		for _, l := range wp.Lines {
			account, accountErr := incomeTaxAccount(ctx, tx, l.AccountCode)
			if accountErr != nil {
				return IncomeTaxRecord{}, accountErr
			}
			lines = append(lines, ledger.PostingInput{AccountID: account, DebitCents: l.DebitCents, CreditCents: l.CreditCents,
				Description: fmt.Sprintf("Income tax FY %d", fyYear)})
		}
		entry, postErr := ledger.PostEntry(ctx, tx, ledger.EntryInput{Date: date,
			Description: fmt.Sprintf("Income tax %d (workpaper #%d)", wp.TaxYear, id), SourceType: ledger.SourceIncomeTax,
			SourceID: &id, CreatedBy: actor, SupportReference: fmt.Sprintf("Income tax workpaper #%d, digest %s", id, wp.Digest[:16]),
			Lines: lines})
		if postErr != nil {
			return IncomeTaxRecord{}, postErr
		}
		entryID = &entry
		if _, err = tx.ExecContext(ctx, `UPDATE income_tax_postings SET journal_entry_id=? WHERE id=?`, entry, id); err != nil {
			return IncomeTaxRecord{}, err
		}
	}
	for _, u := range wp.Calc.LossUses {
		if _, err = tx.ExecContext(ctx, `INSERT INTO income_tax_loss_uses (posting_id,loss_year,cents) VALUES (?,?,?)`, id, u.LossYear, u.Cents); err != nil {
			return IncomeTaxRecord{}, err
		}
	}
	if err = ledger.WriteAudit(ctx, tx, actor, "income_tax_recorded", "income_tax_postings", &id,
		fmt.Sprintf("FY %d: taxable %d, tax %d, loss used %d, loss created %d, entry %s, digest %s", fyYear, wp.Calc.TaxableCents,
			wp.Calc.TaxCents, wp.Calc.LossUsedCents, wp.Calc.LossCreatedCents, optionalEntry(entryID), wp.Digest)); err != nil {
		return IncomeTaxRecord{}, err
	}
	record, err := ActiveIncomeTaxRecord(ctx, tx, fyYear)
	if err != nil || record == nil {
		return IncomeTaxRecord{}, fmt.Errorf("read recorded income tax workpaper: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return IncomeTaxRecord{}, err
	}
	return *record, nil
}

func optionalEntry(id *int64) string {
	if id == nil {
		return "none"
	}
	return fmt.Sprint(*id)
}

func incomeTaxAccount(ctx context.Context, q ledger.Querier, code string) (int64, error) {
	a, err := ledger.GetAccountByCode(ctx, q, code)
	if err != nil {
		return 0, err
	}
	ok := !a.Archived && !a.IsVATAccount
	switch code {
	case IncomeTaxExpenseAccount:
		ok = ok && a.Type == "expense" && a.PMAGroup == "income_taxes"
	case IncomeTaxPrepaidAccount:
		ok = ok && a.Type == "asset" && a.Role == ledger.RoleAsset
	case IncomeTaxPayableAccount:
		ok = ok && a.Type == "liability" && a.Role == ledger.RoleLiability
	}
	if !ok {
		return 0, fmt.Errorf("%w: configure income tax account %s (expense 9900 in income taxes, asset 1765, liability 2940)", ledger.ErrAccountRole, code)
	}
	return a.ID, nil
}

// ReverseIncomeTax reverses the recorded workpaper of fyYear and its entry on
// the original date, with a reason, so the year can be recomputed.
func ReverseIncomeTax(ctx context.Context, db *sql.DB, fyYear int, reason string, actor *int64) (IncomeTaxRecord, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return IncomeTaxRecord{}, ledger.ErrReasonRequired
	}
	if len(reason) > incomeTaxNoteLimit {
		return IncomeTaxRecord{}, fmt.Errorf("%w: the reason is limited to %d bytes", ErrIncomeTaxInvalid, incomeTaxNoteLimit)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return IncomeTaxRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, actor); roleErr != nil {
		return IncomeTaxRecord{}, roleErr
	}
	record, err := ActiveIncomeTaxRecord(ctx, tx, fyYear)
	if err != nil {
		return IncomeTaxRecord{}, err
	}
	if record == nil {
		return IncomeTaxRecord{}, ErrIncomeTaxNotRecorded
	}
	if later, laterErr := laterIncomeTaxRecorded(ctx, tx, fyYear); laterErr != nil {
		return IncomeTaxRecord{}, laterErr
	} else if later {
		return IncomeTaxRecord{}, ErrIncomeTaxOrder
	}
	if sealErr := ensureYearNotSealed(ctx, tx, fyYear); sealErr != nil {
		return IncomeTaxRecord{}, sealErr
	}
	var reversal *int64
	if record.JournalEntryID != nil {
		rev, revErr := ledger.ReverseManagedEntry(ctx, tx, *record.JournalEntryID, record.PostingDate, actor, reason, ledger.SourceIncomeTax)
		if revErr != nil {
			return IncomeTaxRecord{}, revErr
		}
		reversal = &rev
	}
	if _, err = tx.ExecContext(ctx, `UPDATE income_tax_postings SET reversal_entry_id=?,reversed_by=?,reversed_at=?,reverse_reason=? WHERE id=?`,
		reversal, actor, time.Now().UTC().Format(time.RFC3339), reason, record.ID); err != nil {
		return IncomeTaxRecord{}, err
	}
	if err = ledger.WriteAudit(ctx, tx, actor, "income_tax_reversed", "income_tax_postings", &record.ID,
		fmt.Sprintf("FY %d: reversal entry %s — %s", fyYear, optionalEntry(reversal), reason)); err != nil {
		return IncomeTaxRecord{}, err
	}
	records, err := listIncomeTaxRecords(ctx, tx, fyYear)
	if err != nil {
		return IncomeTaxRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return IncomeTaxRecord{}, err
	}
	for _, r := range records {
		if r.ID == record.ID {
			return r, nil
		}
	}
	return IncomeTaxRecord{}, ErrIncomeTaxNotRecorded
}

// IncomeTaxAdjustmentInput is one reviewed adjustment.
type IncomeTaxAdjustmentInput struct {
	Category  string `json:"category"`
	BaseCents int64  `json:"base_cents"`
	Note      string `json:"note"`
}

func incomeTaxWriteTx(ctx context.Context, db *sql.DB, actor *int64) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if roleErr := ledger.RequireAdmin(ctx, tx, actor); roleErr != nil {
		_ = tx.Rollback()
		return nil, roleErr
	}
	return tx, nil
}

func checkIncomeTaxYearEditable(ctx context.Context, q ledger.Querier, fyYear int) error {
	if fyYear < 1990 || fyYear > 2200 {
		return fmt.Errorf("%w: year %d", ErrIncomeTaxInvalid, fyYear)
	}
	if err := ensureYearNotSealed(ctx, q, fyYear); err != nil {
		return err
	}
	record, err := ActiveIncomeTaxRecord(ctx, q, fyYear)
	if err != nil {
		return err
	}
	if record != nil {
		return ErrIncomeTaxRecorded
	}
	return nil
}

// AddIncomeTaxAdjustment adds a reviewed adjustment to an unrecorded year.
func AddIncomeTaxAdjustment(ctx context.Context, db *sql.DB, fyYear int, in IncomeTaxAdjustmentInput, actor *int64) (int64, error) {
	category, ok := tax.LookupAdjustment(strings.TrimSpace(in.Category))
	note := strings.TrimSpace(in.Note)
	switch {
	case !ok:
		return 0, fmt.Errorf("%w: choose a documented adjustment category", ErrIncomeTaxInvalid)
	case in.BaseCents <= 0 || in.BaseCents > 1<<52:
		return 0, fmt.Errorf("%w: the booked amount must be positive", ErrIncomeTaxInvalid)
	case category.Manual && note == "":
		return 0, fmt.Errorf("%w: a manual adjustment needs a note with its reason and legal basis", ErrIncomeTaxInvalid)
	case len(note) > incomeTaxNoteLimit:
		return 0, fmt.Errorf("%w: the note is limited to %d bytes", ErrIncomeTaxInvalid, incomeTaxNoteLimit)
	}
	tx, err := incomeTaxWriteTx(ctx, db, actor)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = checkIncomeTaxYearEditable(ctx, tx, fyYear); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO income_tax_adjustments (fy_year,category,base_cents,note,created_by,created_at)
		VALUES (?,?,?,?,?,?)`, fyYear, category.Key, in.BaseCents, note, actor, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("add income tax adjustment: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := ledger.WriteAudit(ctx, tx, actor, "income_tax_adjustment_added", "income_tax_adjustments", &id,
		fmt.Sprintf("FY %d %s base %d (effect %d): %s", fyYear, category.Key, in.BaseCents, category.Effect(in.BaseCents), note)); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// RemoveIncomeTaxAdjustment withdraws an adjustment of an unrecorded year.
func RemoveIncomeTaxAdjustment(ctx context.Context, db *sql.DB, fyYear int, id int64, actor *int64) error {
	tx, err := incomeTaxWriteTx(ctx, db, actor)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = checkIncomeTaxYearEditable(ctx, tx, fyYear); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE income_tax_adjustments SET removed_at=?,removed_by=? WHERE id=? AND fy_year=? AND removed_at IS NULL`,
		time.Now().UTC().Format(time.RFC3339), actor, id, fyYear)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrIncomeTaxNotFound
	}
	if err := ledger.WriteAudit(ctx, tx, actor, "income_tax_adjustment_removed", "income_tax_adjustments", &id, fmt.Sprintf("FY %d", fyYear)); err != nil {
		return err
	}
	return tx.Commit()
}

// IncomeTaxLossInput is a loss confirmed in Vero's assessment.
type IncomeTaxLossInput struct {
	LossYear    int    `json:"loss_year"`
	AmountCents int64  `json:"amount_cents"`
	Note        string `json:"note"`
}

func checkLossPoolEditable(ctx context.Context, q ledger.Querier, lossYear int) error {
	later, err := laterIncomeTaxRecorded(ctx, q, lossYear)
	if err != nil {
		return err
	}
	if later {
		return ErrIncomeTaxOrder
	}
	return nil
}

// AddIncomeTaxLoss records a confirmed loss of lossYear (financial-year start year).
func AddIncomeTaxLoss(ctx context.Context, db *sql.DB, in IncomeTaxLossInput, actor *int64) (int64, error) {
	note := strings.TrimSpace(in.Note)
	switch {
	case in.LossYear < 1990 || in.LossYear > 2200:
		return 0, fmt.Errorf("%w: choose the loss financial year", ErrIncomeTaxInvalid)
	case in.AmountCents <= 0 || in.AmountCents > 1<<52:
		return 0, fmt.Errorf("%w: the confirmed loss must be positive", ErrIncomeTaxInvalid)
	case note == "" || len(note) > incomeTaxNoteLimit:
		return 0, fmt.Errorf("%w: reference the tax decision in the note (up to %d bytes)", ErrIncomeTaxInvalid, incomeTaxNoteLimit)
	}
	tx, err := incomeTaxWriteTx(ctx, db, actor)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = checkLossPoolEditable(ctx, tx, in.LossYear); err != nil {
		return 0, err
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM income_tax_losses WHERE loss_year=? AND removed_at IS NULL)`, in.LossYear).Scan(&exists); err != nil {
		return 0, err
	}
	if exists {
		return 0, fmt.Errorf("%w: remove the existing confirmed loss of %d first", ErrIncomeTaxInvalid, in.LossYear)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO income_tax_losses (loss_year,amount_cents,note,created_by,created_at) VALUES (?,?,?,?,?)`,
		in.LossYear, in.AmountCents, note, actor, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("add confirmed loss: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := ledger.WriteAudit(ctx, tx, actor, "income_tax_loss_added", "income_tax_losses", &id,
		fmt.Sprintf("Loss year %d: %d cents — %s", in.LossYear, in.AmountCents, note)); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// RemoveIncomeTaxLoss withdraws a confirmed loss no later recorded year depends on.
func RemoveIncomeTaxLoss(ctx context.Context, db *sql.DB, id int64, actor *int64) error {
	tx, err := incomeTaxWriteTx(ctx, db, actor)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var year int
	err = tx.QueryRowContext(ctx, `SELECT loss_year FROM income_tax_losses WHERE id=? AND removed_at IS NULL`, id).Scan(&year)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrIncomeTaxNotFound
	}
	if err != nil {
		return err
	}
	if err := checkLossPoolEditable(ctx, tx, year); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE income_tax_losses SET removed_at=?,removed_by=? WHERE id=?`,
		time.Now().UTC().Format(time.RFC3339), actor, id); err != nil {
		return err
	}
	if err := ledger.WriteAudit(ctx, tx, actor, "income_tax_loss_removed", "income_tax_losses", &id, fmt.Sprintf("Loss year %d", year)); err != nil {
		return err
	}
	return tx.Commit()
}

// ExportIncomeTaxCSV renders the workpaper for the accountant or the 6B
// preparation: every step, adjustment with its legal source, loss layer,
// planned entry line and check. It never records a filing.
func ExportIncomeTaxCSV(wp IncomeTaxWorkpaper, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	amount := func(cents int64) string { return money.FormatAmount(cents, lang) }
	rows := [][]string{{"section", "key", "description", "amount_eur", "legal_source", "note"},
		{"workpaper", "financial_year", wp.FYStartDate + " – " + wp.FYEndDate, "", "", ""},
		{"workpaper", "tax_year", fmt.Sprint(wp.TaxYear), "", wp.Calc.RateSource, tax.FormatRatePct(wp.Calc.RateBP)},
		{"workpaper", "digest", wp.Digest, "", "", ""},
		{"workpaper", "filed_6b", "no", "", "", wp.FilingNote}}
	if wp.Recorded != nil {
		rows = append(rows, []string{"workpaper", "recorded", fmt.Sprintf("#%d %s", wp.Recorded.ID, wp.Recorded.PostingDate), "", "", optionalEntry(wp.Recorded.JournalEntryID)})
	}
	for _, s := range wp.Steps {
		rows = append(rows, []string{"step", s.Key, s.Explanation, amount(s.AmountCents), "", ""})
	}
	for _, a := range wp.Adjustments {
		rows = append(rows, []string{"adjustment", a.Category, i18n.T(lang, "incometax.cat_"+a.Category) + " (" + amount(a.BaseCents) + ")",
			amount(a.EffectCents), a.LegalSource + " " + a.LegalSourceURL, a.Note})
	}
	for _, l := range wp.Losses {
		rows = append(rows, []string{"loss", fmt.Sprint(l.LossYear), fmt.Sprintf("%s; tax year %d; last tax year %d; available %s; remaining %s",
			l.Source, l.TaxYear, l.LastTaxYear, amount(l.AvailableCents), amount(l.RemainingCents)), amount(-l.UsedNowCents), "TVL 119 § " + tax.TVLURL, l.Note})
	}
	for _, l := range wp.Lines {
		rows = append(rows, []string{"entry_line", l.AccountCode, "", amount(l.DebitCents - l.CreditCents), "", ""})
	}
	for i, c := range wp.Checks {
		rows = append(rows, []string{"check", wp.CheckKeys[i], c, "", "", ""})
	}
	for _, r := range rows {
		for i := range r {
			r[i] = csvsafe.Cell(r[i])
		}
		if err := w.Write(r); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("write income tax csv: %w", err)
	}
	return buf.Bytes(), nil
}
