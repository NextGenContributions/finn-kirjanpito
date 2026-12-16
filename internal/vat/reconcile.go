package vat

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Variance kinds. Every variance blocks confirmation.
const (
	// VarianceUnclassified is a manual VAT-account posting with no tax classification.
	VarianceUnclassified = "unclassified"
	// VarianceEntry is a journal entry whose VAT postings differ from its tax events.
	VarianceEntry = "entry"
	// VarianceLeg compares all output (301–306) or input (307) tax with the VAT accounts.
	VarianceLeg = "leg"
	// VarianceNet compares the payable 308 with the net VAT ledger movement.
	VarianceNet = "net"
	// VarianceAccount is movement on a VAT account that is neither asset nor liability.
	VarianceAccount = "account"
	// VarianceLegacyReview is a pre-P0.3 document the field map cannot place without guessing.
	VarianceLegacyReview = "legacy_review"
	// VarianceSource includes missing base-only events that never touch a VAT account.
	VarianceSource = "source"
)

// Ledger sides of a VAT account.
const (
	SideOutput = "output"
	SideInput  = "input"
	SideOther  = "other"
)

// Variance is one blocking difference, per field/account/entry, in cents.
type Variance struct {
	Kind        string `json:"kind"`
	Box         string `json:"box,omitempty"`
	Account     string `json:"account,omitempty"`
	EntryID     int64  `json:"journal_entry_id,omitempty"`
	EntryNumber int64  `json:"journal_entry_number,omitempty"`
	PostingID   int64  `json:"posting_id,omitempty"`
	SourceType  string `json:"source_type,omitempty"`
	SourceID    int64  `json:"source_id,omitempty"`
	LineID      int64  `json:"line_id,omitempty"`
	SourceCents int64  `json:"source_cents,omitempty"`
	Description string `json:"description,omitempty"`
	EventCents  int64  `json:"event_cents"`
	LedgerCents int64  `json:"ledger_cents"`
	// DiffCents is event − ledger, event − source, or the legacy amount to review.
	DiffCents int64  `json:"diff_cents"`
	Link      string `json:"link,omitempty"`
}

// Text explains the variance and what to do, in lang.
func (v Variance) Text(lang string) string {
	f := func(c int64) string { return money.FormatAmount(c, lang) + " €" }
	switch v.Kind {
	case VarianceUnclassified:
		return i18n.T(lang, "vat.var_unclassified", v.EntryNumber, v.Account, f(v.LedgerCents), v.Description)
	case VarianceEntry:
		return i18n.T(lang, "vat.var_entry", v.EntryNumber, v.Account, f(v.LedgerCents), f(v.EventCents), f(v.DiffCents))
	case VarianceLeg:
		return i18n.T(lang, "vat.var_leg", v.Box, f(v.EventCents), v.Account, f(v.LedgerCents), f(v.DiffCents))
	case VarianceNet:
		return i18n.T(lang, "vat.var_net", f(v.EventCents), f(v.LedgerCents), f(v.DiffCents))
	case VarianceAccount:
		return i18n.T(lang, "vat.var_account", v.Account, f(v.LedgerCents))
	case VarianceLegacyReview:
		return i18n.T(lang, "vat.var_legacy_review", v.Description, f(v.DiffCents), v.Box)
	case VarianceSource:
		return i18n.T(lang, "vat.var_source", v.SourceType, v.SourceID, v.LineID, f(v.SourceCents), f(v.EventCents))
	}
	return v.Kind
}

// ledgerDifference reports whether the variance is a ledger difference (not
// a classification or legacy-review item).
func (v Variance) ledgerDifference() bool {
	return v.Kind == VarianceEntry || v.Kind == VarianceLeg || v.Kind == VarianceNet || v.Kind == VarianceAccount
}

// AccountMovement is one VAT account in the period, sign-adjusted by side
// (credit positive on output accounts, debit positive on input accounts).
type AccountMovement struct {
	ID      int64  `json:"account_id"`
	Code    string `json:"code"`
	NameFI  string `json:"name_fi"`
	NameEN  string `json:"name_en"`
	Side    string `json:"side"`
	Opening int64  `json:"opening_cents"`
	Closing int64  `json:"closing_cents"`
	// Movement = Closing − Opening = Settlement + NonDeductible + Tax.
	// Unclassified lines stay in Tax until explicitly classified.
	Movement      int64 `json:"movement_cents"`
	Settlement    int64 `json:"settlement_cents"`
	Unclassified  int64 `json:"unclassified_cents"`
	NonDeductible int64 `json:"non_deductible_cents"`
	Tax           int64 `json:"tax_cents"`
	Postings      int   `json:"postings"`
}

// Name returns the account name in lang.
func (a AccountMovement) Name(lang string) string {
	if i18n.Normalize(lang) == i18n.LangFI || a.NameEN == "" {
		return a.NameFI
	}
	return a.NameEN
}

// Reconciliation holds both calculation sides. The event side comes from the
// tax events (and legacy documents); the ledger side is computed only from
// postings on VAT accounts, dated by the entry's tax point.
type Reconciliation struct {
	EventOutput int64 `json:"event_output_cents"`
	// EventInput is deductible VAT only (307).
	EventInput int64 `json:"event_input_cents"`
	// EventNet is the payable 308 = output − deductible.
	EventNet     int64 `json:"event_net_cents"`
	LedgerOutput int64 `json:"ledger_output_cents"`
	LedgerInput  int64 `json:"ledger_input_cents"`
	LedgerNet    int64 `json:"ledger_net_cents"`
	// LedgerSettlement is debits minus credits across VAT accounts for non-tax
	// entries: payments positive, refunds negative, internal transfers net zero.
	LedgerSettlement int64 `json:"ledger_settlement_cents"`
	// NonDeductibleOnVATAccounts is non-deductible VAT a manual line left on an input VAT account.
	NonDeductibleOnVATAccounts int64             `json:"non_deductible_on_vat_accounts_cents"`
	Accounts                   []AccountMovement `json:"accounts"`
}

// The full balances remain in the snapshot for drilldown, but a transfer,
// payment or change to an earlier period's balance is not a return input.
func (r Reconciliation) taxInputs() Reconciliation {
	r.LedgerSettlement = 0
	r.Accounts = slices.Clone(r.Accounts)
	for i := range r.Accounts {
		a := &r.Accounts[i]
		a.Opening, a.Closing, a.Movement, a.Settlement = 0, 0, 0, 0
	}
	return r
}

func (r Reconciliation) hasTaxMovement() bool {
	for _, a := range r.Accounts {
		if a.Postings > 0 {
			return true
		}
	}
	return false
}

func accountSide(accountType string) string {
	switch accountType {
	case "liability":
		return SideOutput
	case "asset":
		return SideInput
	}
	return SideOther
}

// Take the tax point from the posted document, never from the tax events
// being checked. Manual entries and reversals use their own journal date.
const vatPostingsCTE = `WITH vp AS (
	SELECT p.entry_id, j.number, j.source_type, p.account_id, a.code, a.type AS account_type,
	       COALESCE(c.posting_id, 0) AS classified_posting,
	       p.debit_cents - p.credit_cents AS dc,
	       COALESCE(NULLIF(si.vat_date, ''), NULLIF(pi.vat_date, ''), cn.vat_date, j.date) AS d,
	       (COALESCE(c.classification, '') = 'settlement' OR j.source_type IN (` + ledger.SettlementSourcesSQL + `)
	        OR (j.source_type = 'reversal' AND COALESCE(o.source_type, '') IN (` + ledger.SettlementSourcesSQL + `))) AS settle,
	       COALESCE(c.classification, '') = 'non_deductible' AS non_deductible,
	       (c.posting_id IS NULL AND j.source_type NOT IN (` + ledger.ManagedTaxSourcesSQL + `)
	        AND NOT (j.source_type = 'reversal' AND COALESCE(o.source_type, '') IN (` + ledger.ManagedTaxSourcesSQL + `))) AS unclassified
	FROM postings p
	JOIN accounts a ON a.id = p.account_id AND ` + ledger.VATAccountsSQL + `
	JOIN journal_entries j ON j.id = p.entry_id
	LEFT JOIN journal_entries o ON o.id = j.reverses
	LEFT JOIN journal_vat_classifications c ON c.posting_id = p.id
	LEFT JOIN sales_invoices si ON j.source_type = 'sales_invoice' AND si.id = j.source_id AND si.journal_entry_id = j.id
	LEFT JOIN purchase_invoices pi ON j.source_type = 'purchase_invoice' AND pi.id = j.source_id AND pi.journal_entry_id = j.id
	LEFT JOIN sales_credit_notes cn ON j.source_type = 'sales_credit_note' AND cn.id = j.source_id AND cn.journal_entry_id = j.id)`

func (s *ReturnSummary) loadAccounts(ctx context.Context, q ledger.Querier, start, end string) error {
	rows, err := q.QueryContext(ctx, vatPostingsCTE+`
		SELECT a.id, a.code, a.name_fi, a.name_en, a.type,
		       COALESCE(SUM(CASE WHEN vp.d < ? THEN vp.dc END), 0),
		       COALESCE(SUM(CASE WHEN vp.d <= ? THEN vp.dc END), 0),
		       COALESCE(SUM(CASE WHEN vp.d >= ? AND vp.d <= ? AND vp.settle THEN vp.dc END), 0),
		       COALESCE(SUM(CASE WHEN vp.d >= ? AND vp.d <= ? AND NOT vp.settle AND vp.unclassified THEN vp.dc END), 0),
		       COALESCE(SUM(CASE WHEN vp.d >= ? AND vp.d <= ? AND NOT vp.settle AND vp.non_deductible THEN vp.dc END), 0),
		       COUNT(CASE WHEN vp.d >= ? AND vp.d <= ? AND NOT vp.settle THEN 1 END)
		FROM accounts a
		LEFT JOIN vp ON vp.account_id = a.id
		WHERE `+ledger.VATAccountsSQL+`
		GROUP BY a.id ORDER BY a.code`, start, end, start, end, start, end, start, end, start, end)
	if err != nil {
		return fmt.Errorf("query VAT accounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a AccountMovement
		var accountType string
		if err := rows.Scan(&a.ID, &a.Code, &a.NameFI, &a.NameEN, &accountType, &a.Opening, &a.Closing, &a.Settlement, &a.Unclassified, &a.NonDeductible, &a.Postings); err != nil {
			return fmt.Errorf("scan VAT accounts: %w", err)
		}
		a.Side = accountSide(accountType)
		if a.Side == SideOutput {
			a.Opening, a.Closing, a.Settlement, a.Unclassified = -a.Opening, -a.Closing, -a.Settlement, -a.Unclassified
		}
		a.Movement = a.Closing - a.Opening
		a.Tax = a.Movement - a.Settlement - a.NonDeductible
		s.Reconciliation.Accounts = append(s.Reconciliation.Accounts, a)
	}
	return rows.Err()
}

type entryAccount struct {
	id, posting int64
	code        string
}

type entryCheck struct {
	number           int64
	source, box      string
	expected, actual int64
	hasEvent         bool
}

type entryChecks map[entryAccount]entryCheck

func (checks entryChecks) expect(id, number int64, source string, posting int64, manualAccount string, output, input int64) {
	add := func(code, box string, cents int64) {
		if cents == 0 || id == 0 {
			return
		}
		if manualAccount != "" {
			code = manualAccount
		}
		key := entryAccount{id, posting, code}
		v := checks[key]
		v.number, v.source, v.box, v.hasEvent = number, source, box, true
		v.expected += cents
		checks[key] = v
	}
	add("2960", "301–306", output)
	add("1918", "307", input)
}

// Compare the union of both sides, including ledger entries with no event.
// Invoice lines can share one control posting. Manual classifications have
// their own posting IDs and must match even within a single journal entry.
func (s *ReturnSummary) checkEntries(ctx context.Context, q ledger.Querier, checks entryChecks, start, end string) error {
	rows, err := q.QueryContext(ctx, vatPostingsCTE+`
		SELECT vp.entry_id, vp.number, vp.source_type, vp.classified_posting, vp.code, vp.account_type, SUM(vp.dc) FROM vp
		WHERE vp.d >= ? AND vp.d <= ? AND NOT vp.settle AND NOT vp.unclassified
		GROUP BY vp.entry_id, vp.account_id, vp.classified_posting`, start, end)
	if err != nil {
		return fmt.Errorf("query entry VAT postings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key entryAccount
		var number, dc int64
		var source, accountType string
		if err := rows.Scan(&key.id, &number, &source, &key.posting, &key.code, &accountType, &dc); err != nil {
			return fmt.Errorf("scan entry VAT postings: %w", err)
		}
		v := checks[key]
		v.number, v.source = number, source
		v.actual, v.box = dc, "307"
		if accountSide(accountType) == SideOutput {
			v.actual, v.box = -dc, "301–306"
		}
		checks[key] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var diffs []Variance
	for k, v := range checks {
		if v.hasEvent && v.expected == v.actual {
			continue
		}
		diffs = append(diffs, Variance{Kind: VarianceEntry, Box: v.box, Account: k.code, EntryID: k.id, EntryNumber: v.number, PostingID: k.posting,
			SourceType: v.source, EventCents: v.expected, LedgerCents: v.actual, DiffCents: v.expected - v.actual, Link: fmt.Sprintf("/journal/%d", k.id)})
	}
	sort.Slice(diffs, func(i, j int) bool {
		a, b := diffs[i], diffs[j]
		if a.EntryNumber != b.EntryNumber {
			return a.EntryNumber < b.EntryNumber
		}
		if a.Box != b.Box {
			return a.Box < b.Box
		}
		if a.Account != b.Account {
			return a.Account < b.Account
		}
		return a.PostingID < b.PostingID
	})
	s.Variances = append(s.Variances, diffs...)
	return nil
}

// Check source lines in both directions, without ever deriving return amounts
// from them. VAT-free sales and fully non-recoverable purchases have no VAT
// posting, so an account comparison alone cannot detect lost events.
func (s *ReturnSummary) checkSources(ctx context.Context, q ledger.Querier, start, end string) error {
	rows, err := q.QueryContext(ctx, `
		WITH sources(kind, doc, line, entry, tax_date, code, rate, base, vat, deductible, adjustment) AS (
			SELECT 'sales_invoice', si.id, sl.id, si.journal_entry_id, COALESCE(NULLIF(si.vat_date,''), si.date),
			       sl.vat_code, sl.vat_rate_bp, sl.net_cents, sl.vat_cents, 0, 0
			FROM sales_invoices si LEFT JOIN sales_invoice_lines sl ON sl.invoice_id = si.id
			WHERE si.status <> 'draft' AND NOT (`+legacySale+`)
			UNION ALL
			SELECT 'sales_invoice', cn.invoice_id, cl.invoice_line_id, cn.journal_entry_id, cn.vat_date,
			       cl.vat_code, cl.vat_rate_bp, cl.net_cents, cl.vat_cents, 0, 1
			FROM sales_credit_notes cn LEFT JOIN sales_credit_note_lines cl ON cl.credit_note_id = cn.id
			WHERE cn.legacy_reversal = 0
			UNION ALL
			SELECT 'purchase_invoice', pi.id, pl.id, pi.journal_entry_id, COALESCE(NULLIF(pi.vat_date,''), pi.date),
			       pl.vat_code, pl.vat_rate_bp, pl.net_cents, pl.vat_cents, pl.deductible_vat_cents, 0
			FROM purchase_invoices pi LEFT JOIN purchase_invoice_lines pl ON pl.invoice_id = pi.id
			WHERE NOT (`+legacyPurchase+`)
			UNION ALL
			SELECT 'purchase_invoice', pi.id, pl.id, rev.id, rev.date,
			       pl.vat_code, pl.vat_rate_bp, -pl.net_cents, -pl.vat_cents, -pl.deductible_vat_cents, 1
			FROM purchase_invoices pi LEFT JOIN purchase_invoice_lines pl ON pl.invoice_id = pi.id
			JOIN journal_entries orig ON orig.id = pi.journal_entry_id
			JOIN journal_entries rev ON rev.id = orig.reversed_by
			WHERE NOT (`+legacyPurchase+`)
		)
		SELECT kind, doc, COALESCE(line, 0), COALESCE(entry, 0), tax_date, COALESCE(code, ''), COALESCE(rate, 0),
		       COALESCE(base, 0), COALESCE(vat, 0), COALESCE(deductible, 0), adjustment
		FROM sources WHERE tax_date BETWEEN ? AND ? ORDER BY entry, line, kind, doc`, start, end)
	if err != nil {
		return fmt.Errorf("query VAT source lines: %w", err)
	}
	defer rows.Close()
	type key struct {
		entry, doc, line int64
		kind, role       string
	}
	eventKey := func(e EventLine) key { return key{e.EntryID, e.SourceID, e.LineID, e.SourceType, e.Role} }
	events := make(map[key]EventLine)
	for _, e := range s.Events {
		if e.SourceType != ledger.TaxSourceJournalEntry {
			events[eventKey(e)] = e
		}
	}
	for rows.Next() {
		var line EventLine
		var adjustment bool
		if err := rows.Scan(&line.SourceType, &line.SourceID, &line.LineID, &line.EntryID, &line.TaxDate, &line.Treatment,
			&line.RateBP, &line.BaseCents, &line.VATCents, &line.DeductibleCents, &adjustment); err != nil {
			return fmt.Errorf("scan VAT source line: %w", err)
		}
		code := tax.VATCode(line.Treatment)
		check := func(role string, deductible int64) {
			want := line
			want.Role, want.DeductibleCents = role, deductible
			k := eventKey(want)
			e, ok := events[k]
			delete(events, k)
			if ok && e.TaxDate == line.TaxDate &&
				e.Treatment == line.Treatment && e.Jurisdiction == code.Jurisdiction() && e.RateBP == line.RateBP &&
				e.BaseCents == line.BaseCents && e.VATCents == line.VATCents && e.DeductibleCents == deductible &&
				(e.AdjustmentOf != nil) == adjustment {
				return
			}
			s.sourceVariance(want, e)
		}
		switch {
		case line.SourceType == ledger.TaxSourceSalesInvoice:
			check(ledger.TaxRoleOutput, 0)
		case code.IsReverseCharge():
			check(ledger.TaxRoleReverseOutput, 0)
			check(ledger.TaxRoleReverseInput, line.DeductibleCents)
		default:
			check(ledger.TaxRoleInput, line.DeductibleCents)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, e := range s.Events {
		if _, ok := events[eventKey(e)]; ok {
			s.sourceVariance(EventLine{}, e)
		}
	}
	return nil
}

func (s *ReturnSummary) sourceVariance(line, event EventLine) {
	ref := line
	if ref.SourceID == 0 {
		ref = event
	}
	link := event.Link
	if link == "" {
		link = documentLink(ref.SourceType, ref.SourceID, "", 0, ref.EntryID)
	}
	source, actual := line.BaseCents, event.BaseCents
	switch {
	case line.DeductibleCents != event.DeductibleCents:
		source, actual = line.DeductibleCents, event.DeductibleCents
	case line.VATCents != event.VATCents:
		source, actual = line.VATCents, event.VATCents
	}
	s.Variances = append(s.Variances, Variance{
		Kind: VarianceSource, SourceType: ref.SourceType, SourceID: ref.SourceID, LineID: ref.LineID, EntryID: ref.EntryID,
		Box: strings.Join(event.Fields, "/"), SourceCents: source, EventCents: actual, DiffCents: actual - source, Link: link,
	})
}

// reconcile computes the ledger side independently and lists every variance.
func (s *ReturnSummary) reconcile(ctx context.Context, q ledger.Querier, expected entryChecks, start, end string) error {
	r := &s.Reconciliation
	if err := s.loadAccounts(ctx, q, start, end); err != nil {
		return err
	}
	var outputAccounts, inputAccounts []string
	for _, a := range r.Accounts {
		if a.Side == SideOutput {
			r.LedgerSettlement -= a.Settlement
		} else {
			r.LedgerSettlement += a.Settlement
		}
		r.NonDeductibleOnVATAccounts += a.NonDeductible
		switch a.Side {
		case SideOutput:
			r.LedgerOutput += a.Tax
			outputAccounts = append(outputAccounts, a.Code)
		case SideInput:
			r.LedgerInput += a.Tax
			inputAccounts = append(inputAccounts, a.Code)
		default:
			if a.Postings > 0 {
				s.Variances = append(s.Variances, Variance{Kind: VarianceAccount, Account: a.Code, LedgerCents: a.Tax,
					DiffCents: -a.Tax, Link: fmt.Sprintf("/journal?account=%d", a.ID)})
			}
		}
		switch a.Code {
		case "2960":
			s.Ledger2960NetCents = a.Tax
		case "1918":
			s.Ledger1918NetCents = a.Tax
		}
	}
	r.LedgerNet = r.LedgerOutput - r.LedgerInput

	if err := s.checkEntries(ctx, q, expected, start, end); err != nil {
		return err
	}
	if err := s.checkSources(ctx, q, start, end); err != nil {
		return err
	}
	r.EventOutput, r.EventInput, r.EventNet = s.TotalOutputVATCents, s.TotalInputVATCents, s.NetPayableCents
	if d := r.EventOutput - r.LedgerOutput; d != 0 {
		s.Variances = append(s.Variances, Variance{Kind: VarianceLeg, Box: "301–306", Account: joinCodes(outputAccounts),
			EventCents: r.EventOutput, LedgerCents: r.LedgerOutput, DiffCents: d, Link: "/journal"})
	}
	if d := r.EventInput - r.LedgerInput; d != 0 {
		s.Variances = append(s.Variances, Variance{Kind: VarianceLeg, Box: "307", Account: joinCodes(inputAccounts),
			EventCents: r.EventInput, LedgerCents: r.LedgerInput, DiffCents: d, Link: "/journal"})
	}
	if d := r.EventNet - r.LedgerNet; d != 0 {
		s.Variances = append(s.Variances, Variance{Kind: VarianceNet, Box: "308", Account: joinCodes(append(outputAccounts, inputAccounts...)),
			EventCents: r.EventNet, LedgerCents: r.LedgerNet, DiffCents: d, Link: "/journal"})
	}
	s.LedgerVarianceCents = r.EventNet - r.LedgerNet

	unclassified, err := ledger.ListUnclassifiedVATPostings(ctx, q, start, end)
	if err != nil {
		return err
	}
	s.UnclassifiedVATPostings = unclassified
	s.HasUnclassifiedVAT = len(unclassified) > 0
	for _, p := range unclassified {
		cents := p.DebitCents - p.CreditCents
		for _, a := range r.Accounts {
			if a.Code == p.AccountCode && a.Side == SideOutput {
				cents = -cents
				break
			}
		}
		s.Variances = append(s.Variances, Variance{Kind: VarianceUnclassified, Account: p.AccountCode, EntryID: p.EntryID, EntryNumber: p.EntryNumber,
			PostingID: p.PostingID, SourceType: p.SourceType, Description: p.Description, LedgerCents: cents,
			DiffCents: -cents, Link: fmt.Sprintf("/journal/%d", p.EntryID)})
	}
	for _, v := range s.Variances {
		if v.ledgerDifference() {
			s.HasLedgerVariance = true
		}
	}
	return nil
}

func joinCodes(codes []string) string { return strings.Join(codes, ", ") }
