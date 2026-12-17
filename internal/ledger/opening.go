package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Opening balance (tilinavaus) workflow. The domain rules live here so that
// the web page, tools and MCP share them; invoicing creates the open items.

// SourceOpening entries have source_id = opening_balances.id.
const SourceOpening = "opening"

// WorkflowOpeningReplace owns corrections of an opening entry.
const WorkflowOpeningReplace = "opening_replace"

// Opening statuses.
const (
	OpeningDraft      = "draft"
	OpeningPosted     = "posted"
	OpeningSkipped    = "skipped"
	OpeningSuperseded = "superseded"
	OpeningDiscarded  = "discarded"
)

// Control accounts that itemised opening receivables and payables must tie to.
const (
	OpeningReceivablesAccount = "1700"
	OpeningPayablesAccount    = "2800"
	defaultDepreciationCode   = "8000"
)

var (
	// ErrOpeningInvalid matches an *OpeningValidationError.
	ErrOpeningInvalid = errors.New("opening balances do not pass validation")
	// ErrOpeningStale indicates the reviewed preview no longer matches the payload.
	ErrOpeningStale = errors.New("opening balances changed after the preview; review the new preview and its digest")
	// ErrOpeningReplaceRequired indicates a posted opening exists and the new payload differs.
	ErrOpeningReplaceRequired = errors.New("opening balances are already posted; replace them explicitly with a reason")
	// ErrOpeningNotFound indicates no opening matched.
	ErrOpeningNotFound = errors.New("opening balances not found")
	// ErrOpeningSettled indicates an opening item was paid, credited or depreciated after posting.
	ErrOpeningSettled = errors.New("an opening item has been settled or depreciated since posting; undo that first")
	// ErrOpeningAttestationRequired indicates a skip without the preparer's attestation.
	ErrOpeningAttestationRequired = errors.New("an attestation in your own words is required")
	// ErrOpeningActive indicates a skip while opening balances are posted.
	ErrOpeningActive = errors.New("opening balances are posted; replace them instead of skipping")
	// ErrOpeningItem indicates a normal invoice workflow applied to an opening item.
	ErrOpeningItem = errors.New("this is an opening balance item: it has no revenue, purchase or VAT to credit or reverse; settle it with a payment, or correct the opening balances")
)

// OpeningAccountLine is one account balance in its natural sign: positive is
// a debit balance for assets and expenses and a credit balance for
// liabilities, equity and income.
type OpeningAccountLine struct {
	AccountCode string `json:"account_code"`
	AmountCents int64  `json:"amount_cents"`
}

// OpeningReceivable is one unpaid customer invoice at the cutover.
type OpeningReceivable struct {
	Customer      string `json:"customer"`
	InvoiceNumber string `json:"invoice_number"`
	Date          string `json:"date"`
	DueDate       string `json:"due_date"`
	AmountCents   int64  `json:"amount_cents"`
}

// OpeningPayable is one unpaid supplier invoice at the cutover.
type OpeningPayable struct {
	Supplier    string `json:"supplier"`
	Reference   string `json:"reference"`
	Date        string `json:"date"`
	DueDate     string `json:"due_date"`
	AmountCents int64  `json:"amount_cents"`
}

// OpeningAsset is one fixed asset carried into the register at its
// accumulated depreciation; its net book value is part of the asset account.
type OpeningAsset struct {
	Name                    string `json:"name"`
	AccountCode             string `json:"account_code"`
	DepreciationAccountCode string `json:"depreciation_account_code"`
	AcquiredDate            string `json:"acquired_date"`
	CostCents               int64  `json:"cost_cents"`
	AccumulatedCents        int64  `json:"accumulated_cents"`
	UsefulLifeYears         int    `json:"useful_life_years"`
	SalvageCents            int64  `json:"salvage_cents"`
}

// NetBookValueCents is the asset's carrying amount at the cutover.
func (a OpeningAsset) NetBookValueCents() int64 { return a.CostCents - a.AccumulatedCents }

// OpeningInput is the staged opening payload.
type OpeningInput struct {
	CutoverDate string               `json:"cutover_date"`
	SourceNote  string               `json:"source_note"`
	Balances    []OpeningAccountLine `json:"balances"`
	Receivables []OpeningReceivable  `json:"receivables"`
	Payables    []OpeningPayable     `json:"payables"`
	Assets      []OpeningAsset       `json:"assets"`
	// Comparatives are the prior financial year's income and expense totals
	// (natural sign), used as the income statement comparatives of the first
	// financial statements.
	Comparatives []OpeningAccountLine `json:"comparatives"`
	// ComparativeBalances are the balance-sheet balances at the end of the
	// prior financial year (natural sign). A mid-year cutover needs them for
	// the balance sheet comparatives; with a cutover on the first day of a
	// financial year the opening balances are that balance sheet, so any
	// line given must equal the opening balance.
	ComparativeBalances []OpeningAccountLine `json:"comparative_balances,omitempty"`
	// NotItemised migrates a trial balance only: receivables and payables are
	// not open items. It needs the preparer's attestation.
	NotItemised            bool   `json:"not_itemised"`
	NotItemisedAttestation string `json:"not_itemised_attestation"`
}

// NormalizeOpening trims text, drops zero balance lines and sorts every list,
// so that the same facts in another order have the same digest.
func NormalizeOpening(in OpeningInput) OpeningInput {
	out := OpeningInput{
		CutoverDate:            strings.TrimSpace(in.CutoverDate),
		SourceNote:             strings.TrimSpace(in.SourceNote),
		NotItemised:            in.NotItemised,
		NotItemisedAttestation: strings.TrimSpace(in.NotItemisedAttestation),
	}
	if !out.NotItemised {
		out.NotItemisedAttestation = ""
	}
	norm := func(lines []OpeningAccountLine) []OpeningAccountLine {
		res := []OpeningAccountLine{}
		for _, l := range lines {
			l.AccountCode = strings.TrimSpace(l.AccountCode)
			if l.AccountCode == "" && l.AmountCents == 0 {
				continue
			}
			if l.AmountCents == 0 {
				continue
			}
			res = append(res, l)
		}
		sort.SliceStable(res, func(i, j int) bool { return res[i].AccountCode < res[j].AccountCode })
		return res
	}
	out.Balances, out.Comparatives, out.ComparativeBalances = norm(in.Balances), norm(in.Comparatives), norm(in.ComparativeBalances)
	out.Receivables = []OpeningReceivable{}
	for _, r := range in.Receivables {
		r.Customer, r.InvoiceNumber = strings.TrimSpace(r.Customer), strings.TrimSpace(r.InvoiceNumber)
		r.Date, r.DueDate = strings.TrimSpace(r.Date), strings.TrimSpace(r.DueDate)
		if r.DueDate == "" {
			r.DueDate = r.Date
		}
		out.Receivables = append(out.Receivables, r)
	}
	sort.SliceStable(out.Receivables, func(i, j int) bool {
		a, b := out.Receivables[i], out.Receivables[j]
		if a.InvoiceNumber != b.InvoiceNumber {
			return a.InvoiceNumber < b.InvoiceNumber
		}
		return a.Customer < b.Customer
	})
	out.Payables = []OpeningPayable{}
	for _, p := range in.Payables {
		p.Supplier, p.Reference = strings.TrimSpace(p.Supplier), strings.TrimSpace(p.Reference)
		p.Date, p.DueDate = strings.TrimSpace(p.Date), strings.TrimSpace(p.DueDate)
		if p.DueDate == "" {
			p.DueDate = p.Date
		}
		out.Payables = append(out.Payables, p)
	}
	sort.SliceStable(out.Payables, func(i, j int) bool {
		a, b := out.Payables[i], out.Payables[j]
		if a.Supplier != b.Supplier {
			return a.Supplier < b.Supplier
		}
		if a.Reference != b.Reference {
			return a.Reference < b.Reference
		}
		return a.Date < b.Date
	})
	out.Assets = []OpeningAsset{}
	for _, a := range in.Assets {
		a.Name, a.AccountCode = strings.TrimSpace(a.Name), strings.TrimSpace(a.AccountCode)
		a.DepreciationAccountCode = strings.TrimSpace(a.DepreciationAccountCode)
		if a.DepreciationAccountCode == "" {
			a.DepreciationAccountCode = defaultDepreciationCode
		}
		a.AcquiredDate = strings.TrimSpace(a.AcquiredDate)
		out.Assets = append(out.Assets, a)
	}
	sort.SliceStable(out.Assets, func(i, j int) bool {
		a, b := out.Assets[i], out.Assets[j]
		if a.AccountCode != b.AccountCode {
			return a.AccountCode < b.AccountCode
		}
		if a.AcquiredDate != b.AcquiredDate {
			return a.AcquiredDate < b.AcquiredDate
		}
		return a.Name < b.Name
	})
	return out
}

// OpeningDigest identifies a normalised payload.
func OpeningDigest(in OpeningInput) string {
	raw, _ := json.Marshal(NormalizeOpening(in))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// OpeningIssue is one validation error or warning. Ref names the account or
// item; Cents carries the amounts in the message, in message order.
type OpeningIssue struct {
	Code    string  `json:"code"`
	Ref     string  `json:"ref,omitempty"`
	Cents   []int64 `json:"cents,omitempty"`
	Message string  `json:"message"`
}

// OpeningValidationError lists every rule the payload breaks.
type OpeningValidationError struct {
	Issues []OpeningIssue
}

func (e *OpeningValidationError) Error() string {
	parts := make([]string, len(e.Issues))
	for i, is := range e.Issues {
		parts[i] = is.Message
	}
	return fmt.Sprintf("%s: %s", ErrOpeningInvalid, strings.Join(parts, "; "))
}

// Unwrap lets errors.Is(err, ErrOpeningInvalid) match.
func (e *OpeningValidationError) Unwrap() error { return ErrOpeningInvalid }

// OpeningPreviewLine is one posting of the opening entry.
type OpeningPreviewLine struct {
	AccountID   int64  `json:"account_id"`
	Code        string `json:"code"`
	NameFI      string `json:"name_fi"`
	NameEN      string `json:"name_en"`
	Type        string `json:"type"`
	AmountCents int64  `json:"amount_cents"`
	DebitCents  int64  `json:"debit_cents"`
	CreditCents int64  `json:"credit_cents"`
	VATCarry    bool   `json:"vat_carry"`
}

// Name returns the account name in lang.
func (l OpeningPreviewLine) Name(lang string) string {
	if lang == "fi" {
		return l.NameFI
	}
	return l.NameEN
}

// OpeningPreview is the reviewable result of validating a payload. Posting
// is allowed only when Errors is empty and the digest matches.
type OpeningPreview struct {
	Input  OpeningInput         `json:"input"`
	Digest string               `json:"digest"`
	Lines  []OpeningPreviewLine `json:"lines"`

	TotalAssetsCents      int64 `json:"total_assets_cents"`
	TotalLiabilitiesCents int64 `json:"total_liabilities_cents"`
	TotalEquityCents      int64 `json:"total_equity_cents"`
	ResultCents           int64 `json:"result_cents"`
	DifferenceCents       int64 `json:"difference_cents"`
	TotalDebitCents       int64 `json:"total_debit_cents"`

	ReceivablesItemsCents   int64 `json:"receivables_items_cents"`
	ReceivablesControlCents int64 `json:"receivables_control_cents"`
	PayablesItemsCents      int64 `json:"payables_items_cents"`
	PayablesControlCents    int64 `json:"payables_control_cents"`
	AssetsItemsCents        int64 `json:"assets_items_cents"`

	FYStartDate string `json:"fy_start_date"`
	MidYear     bool   `json:"mid_year"`

	Errors   []OpeningIssue `json:"errors"`
	Warnings []OpeningIssue `json:"warnings"`
	CanPost  bool           `json:"can_post"`

	// Active is the posted or skipped opening, if any.
	Active *Opening `json:"active,omitempty"`
	// AlreadyPosted: the active opening has exactly this payload; posting is a no-op.
	AlreadyPosted bool `json:"already_posted"`
	// ReplaceRequired: a different opening is posted; posting replaces it with a reason.
	ReplaceRequired bool `json:"replace_required"`
}

// ValidationError returns the preview's errors as an error, or nil.
func (p OpeningPreview) ValidationError() error {
	if len(p.Errors) == 0 {
		return nil
	}
	return &OpeningValidationError{Issues: p.Errors}
}

// Opening is one stored opening_balances row.
type Opening struct {
	ID               int64        `json:"id"`
	Status           string       `json:"status"`
	CutoverDate      string       `json:"cutover_date"`
	Input            OpeningInput `json:"input"`
	Digest           string       `json:"digest"`
	NotItemised      bool         `json:"not_itemised"`
	Attestation      string       `json:"attestation"`
	SourceNote       string       `json:"source_note"`
	JournalEntryID   *int64       `json:"journal_entry_id,omitempty"`
	ReversalEntryID  *int64       `json:"reversal_entry_id,omitempty"`
	ReplacesID       *int64       `json:"replaces_id,omitempty"`
	SupersededBy     *int64       `json:"superseded_by,omitempty"`
	SupersededReason string       `json:"superseded_reason,omitempty"`
	CreatedAt        string       `json:"created_at"`
	UpdatedAt        string       `json:"updated_at"`
	PostedAt         string       `json:"posted_at,omitempty"`
	PostedByName     string       `json:"posted_by_name,omitempty"`
}

const openingColumns = `o.id, o.status, o.cutover_date, o.payload_json, o.payload_sha256, o.not_itemised, o.attestation,
	o.source_note, o.journal_entry_id, o.reversal_entry_id, o.replaces_id, o.superseded_by, o.superseded_reason,
	o.created_at, o.updated_at, COALESCE(o.posted_at, ''), COALESCE(u.name, '')`

func scanOpening(scan func(...any) error) (Opening, error) {
	var o Opening
	var payload string
	var je, rev, repl, sup sql.NullInt64
	if err := scan(&o.ID, &o.Status, &o.CutoverDate, &payload, &o.Digest, &o.NotItemised, &o.Attestation,
		&o.SourceNote, &je, &rev, &repl, &sup, &o.SupersededReason, &o.CreatedAt, &o.UpdatedAt, &o.PostedAt, &o.PostedByName); err != nil {
		return Opening{}, err
	}
	if err := json.Unmarshal([]byte(payload), &o.Input); err != nil {
		return Opening{}, fmt.Errorf("decode opening payload %d: %w", o.ID, err)
	}
	o.Input = NormalizeOpening(o.Input)
	o.JournalEntryID, o.ReversalEntryID, o.ReplacesID, o.SupersededBy = nullIntPtr(je), nullIntPtr(rev), nullIntPtr(repl), nullIntPtr(sup)
	return o, nil
}

func queryOpening(ctx context.Context, q Querier, where string, args ...any) (*Opening, error) {
	row := q.QueryRowContext(ctx, `SELECT `+openingColumns+` FROM opening_balances o
		LEFT JOIN users u ON u.id = o.posted_by WHERE `+where+` ORDER BY o.id DESC LIMIT 1`, args...)
	o, err := scanOpening(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load opening balances: %w", err)
	}
	return &o, nil
}

// GetOpening loads one opening by ID.
func GetOpening(ctx context.Context, q Querier, id int64) (Opening, error) {
	o, err := queryOpening(ctx, q, "o.id = ?", id)
	if err != nil {
		return Opening{}, err
	}
	if o == nil {
		return Opening{}, ErrOpeningNotFound
	}
	return *o, nil
}

// ActiveOpening returns the posted or skipped opening, or nil.
func ActiveOpening(ctx context.Context, q Querier) (*Opening, error) {
	return queryOpening(ctx, q, "o.status IN ('posted', 'skipped')")
}

// DraftOpening returns the staged draft, or nil.
func DraftOpening(ctx context.Context, q Querier) (*Opening, error) {
	return queryOpening(ctx, q, "o.status = 'draft'")
}

// ListOpenings returns every opening row, newest first.
func ListOpenings(ctx context.Context, q Querier) ([]Opening, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+openingColumns+` FROM opening_balances o
		LEFT JOIN users u ON u.id = o.posted_by ORDER BY o.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list opening balances: %w", err)
	}
	defer rows.Close()
	var out []Opening
	for rows.Next() {
		o, err := scanOpening(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SaveOpeningDraft stores in as the single draft (created or replaced) and returns its ID.
func SaveOpeningDraft(ctx context.Context, q Querier, in OpeningInput, userID *int64) (int64, error) {
	in = NormalizeOpening(in)
	raw, err := json.Marshal(in)
	if err != nil {
		return 0, fmt.Errorf("encode opening payload: %w", err)
	}
	digest := OpeningDigest(in)
	now := time.Now().UTC().Format(time.RFC3339)
	draft, err := DraftOpening(ctx, q)
	if err != nil {
		return 0, err
	}
	if draft != nil {
		if draft.Digest == digest {
			return draft.ID, nil
		}
		if _, err = q.ExecContext(ctx, `UPDATE opening_balances SET cutover_date = ?, payload_json = ?, payload_sha256 = ?,
			not_itemised = ?, attestation = ?, source_note = ?, updated_at = ? WHERE id = ? AND status = 'draft'`,
			in.CutoverDate, string(raw), digest, in.NotItemised, in.NotItemisedAttestation, in.SourceNote, now, draft.ID); err != nil {
			return 0, fmt.Errorf("update opening draft: %w", err)
		}
		return draft.ID, WriteAudit(ctx, q, userID, "opening_draft_saved", "opening_balances", &draft.ID, digest)
	}
	res, err := q.ExecContext(ctx, `INSERT INTO opening_balances (status, cutover_date, payload_json, payload_sha256,
		not_itemised, attestation, source_note, created_by, created_at, updated_at) VALUES ('draft', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.CutoverDate, string(raw), digest, in.NotItemised, in.NotItemisedAttestation, in.SourceNote, userID, now, now)
	if err != nil {
		return 0, fmt.Errorf("insert opening draft: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, WriteAudit(ctx, q, userID, "opening_draft_saved", "opening_balances", &id, digest)
}

// DiscardOpeningDraft marks the draft discarded; it is kept as history.
func DiscardOpeningDraft(ctx context.Context, q Querier, userID *int64) error {
	draft, err := DraftOpening(ctx, q)
	if err != nil || draft == nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `UPDATE opening_balances SET status = 'discarded', updated_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), draft.ID); err != nil {
		return fmt.Errorf("discard opening draft: %w", err)
	}
	return WriteAudit(ctx, q, userID, "opening_draft_discarded", "opening_balances", &draft.ID, draft.Digest)
}

func naturalDebit(accType string) bool { return accType == "asset" || accType == "expense" }

func fyStartOf(ctx context.Context, q Querier, date string) (string, error) {
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return "", ErrInvalidDate
	}
	month := 1
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(fy_start_month), 1) FROM company`).Scan(&month); err != nil {
		return "", fmt.Errorf("load financial year start: %w", err)
	}
	year := d.Year()
	if int(d.Month()) < month {
		year--
	}
	return time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), nil
}

func eurText(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d EUR", sign, cents/100, cents%100)
}

type issueList []OpeningIssue

func (l *issueList) add(code, ref, msg string, cents ...int64) {
	*l = append(*l, OpeningIssue{Code: code, Ref: ref, Cents: cents, Message: msg})
}

func validDay(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// PreviewOpening validates in against the chart and the books and returns
// the opening entry it would post. An error is returned only when the books
// cannot be read; rule violations are in Errors.
func PreviewOpening(ctx context.Context, q Querier, in OpeningInput) (OpeningPreview, error) {
	in = NormalizeOpening(in)
	p := OpeningPreview{Input: in, Digest: OpeningDigest(in), Lines: []OpeningPreviewLine{}, Errors: []OpeningIssue{}, Warnings: []OpeningIssue{}}
	var errs, warns issueList

	dateOK := validDay(in.CutoverDate)
	if !dateOK {
		errs.add("cutover_date", "", "give the cutover date (YYYY-MM-DD): the first day the books in this app cover")
	} else {
		start, err := fyStartOf(ctx, q, in.CutoverDate)
		if err != nil {
			return OpeningPreview{}, err
		}
		p.FYStartDate, p.MidYear = start, start != in.CutoverDate
		if p.MidYear {
			warns.add("mid_year", start, fmt.Sprintf("mid-year cutover: the financial year started %s, so enter the year-to-date income and expense balances too", start))
		}
	}
	if in.SourceNote == "" {
		errs.add("provenance_required", "", "describe where the figures come from (previous system, report and date), so the opening can be traced")
	}

	seen := map[string]bool{}
	var hasVAT, hasPnL bool
	control := map[string]int64{}
	assetBalances := map[string]int64{}
	assetGroups := map[string]bool{}
	for _, l := range in.Balances {
		if seen[l.AccountCode] {
			errs.add("duplicate_account", l.AccountCode, fmt.Sprintf("account %s is listed twice; enter one balance per account", l.AccountCode))
			continue
		}
		seen[l.AccountCode] = true
		acc, err := GetAccountByCode(ctx, q, l.AccountCode)
		if errors.Is(err, ErrAccountNotFound) {
			errs.add("unknown_account", l.AccountCode, fmt.Sprintf("account %s is not in the chart of accounts; create it on the Accounts page first", l.AccountCode))
			continue
		}
		if err != nil {
			return OpeningPreview{}, err
		}
		if acc.Archived {
			errs.add("archived_account", acc.Code, fmt.Sprintf("account %s is archived and cannot receive an opening balance", acc.Code))
			continue
		}
		line := OpeningPreviewLine{AccountID: acc.ID, Code: acc.Code, NameFI: acc.NameFI, NameEN: acc.NameEN, Type: acc.Type,
			AmountCents: l.AmountCents, VATCarry: acc.IsVATAccount}
		amt := l.AmountCents
		if !naturalDebit(acc.Type) {
			amt = -amt
		}
		if amt > 0 {
			line.DebitCents = amt
		} else {
			line.CreditCents = -amt
		}
		p.TotalDebitCents += line.DebitCents
		switch acc.Type {
		case "asset":
			p.TotalAssetsCents += l.AmountCents
			if acc.PMAGroup == "assets_tangible" || acc.PMAGroup == "assets_intangible" {
				assetGroups[acc.Code] = true
			}
			assetBalances[acc.Code] = l.AmountCents
		case "liability":
			p.TotalLiabilitiesCents += l.AmountCents
		case "equity":
			p.TotalEquityCents += l.AmountCents
		case "income":
			p.ResultCents += l.AmountCents
			hasPnL = true
		case "expense":
			p.ResultCents -= l.AmountCents
			hasPnL = true
		}
		if (acc.Type == "income" || acc.Type == "expense") && dateOK && !p.MidYear {
			errs.add("pnl_at_fy_start", acc.Code, fmt.Sprintf("account %s is an income or expense account: a cutover on the first day of the financial year opens only balance-sheet accounts (bring the prior result in 2080 or 2090)", acc.Code))
		}
		if acc.IsVATAccount {
			hasVAT = true
			warns.add("vat_carry", acc.Code, fmt.Sprintf("the %s balance on VAT account %s is carried as an earlier period's VAT payable or receivable (a settlement balance), never as new VAT in a return", eurText(l.AmountCents), acc.Code), l.AmountCents)
		}
		control[acc.Code] = l.AmountCents
		p.Lines = append(p.Lines, line)
	}
	if len(in.Balances) == 0 {
		errs.add("no_balances", "", "enter at least one account balance; a company with nothing to open records a skip with an attestation instead")
	}
	p.DifferenceCents = p.TotalAssetsCents - p.TotalLiabilitiesCents - p.TotalEquityCents - p.ResultCents
	if p.DifferenceCents != 0 {
		errs.add("unbalanced", "", fmt.Sprintf("balances do not tie: assets %s must equal liabilities %s + equity %s + year-to-date result %s (difference %s)",
			eurText(p.TotalAssetsCents), eurText(p.TotalLiabilitiesCents), eurText(p.TotalEquityCents), eurText(p.ResultCents), eurText(p.DifferenceCents)),
			p.TotalAssetsCents, p.TotalLiabilitiesCents, p.TotalEquityCents, p.ResultCents, p.DifferenceCents)
	}

	p.ReceivablesControlCents = control[OpeningReceivablesAccount]
	p.PayablesControlCents = control[OpeningPayablesAccount]
	if err := validateOpeningItems(ctx, q, in, &p, &errs, &warns); err != nil {
		return OpeningPreview{}, err
	}
	if in.NotItemised {
		if in.NotItemisedAttestation == "" {
			errs.add("attestation_required", "", "a trial-balance-only migration needs your attestation that the receivables and payables are not itemised and why")
		}
		if len(in.Receivables) > 0 || len(in.Payables) > 0 {
			errs.add("not_itemised_with_items", "", "remove the itemised receivables and payables, or clear the not-itemised option")
		}
		warns.add("not_itemised", "", fmt.Sprintf("NOT ITEMISED: receivables %s and payables %s are opened as bare account balances. No open invoices are created, so customer payments and supplier payments cannot be matched to them; book each settlement by hand and keep the itemised list from the previous system",
			eurText(p.ReceivablesControlCents), eurText(p.PayablesControlCents)), p.ReceivablesControlCents, p.PayablesControlCents)
	} else {
		if p.ReceivablesItemsCents != p.ReceivablesControlCents {
			errs.add("receivables_mismatch", OpeningReceivablesAccount, fmt.Sprintf("itemised receivables total %s but account %s Trade receivables is %s (difference %s)",
				eurText(p.ReceivablesItemsCents), OpeningReceivablesAccount, eurText(p.ReceivablesControlCents), eurText(p.ReceivablesItemsCents-p.ReceivablesControlCents)),
				p.ReceivablesItemsCents, p.ReceivablesControlCents, p.ReceivablesItemsCents-p.ReceivablesControlCents)
		}
		if p.PayablesItemsCents != p.PayablesControlCents {
			errs.add("payables_mismatch", OpeningPayablesAccount, fmt.Sprintf("itemised payables total %s but account %s Trade payables is %s (difference %s)",
				eurText(p.PayablesItemsCents), OpeningPayablesAccount, eurText(p.PayablesControlCents), eurText(p.PayablesItemsCents-p.PayablesControlCents)),
				p.PayablesItemsCents, p.PayablesControlCents, p.PayablesItemsCents-p.PayablesControlCents)
		}
	}

	itemised := map[string]int64{}
	for _, a := range in.Assets {
		itemised[a.AccountCode] += a.NetBookValueCents()
		p.AssetsItemsCents += a.NetBookValueCents()
	}
	codes := make([]string, 0, len(itemised))
	for code := range itemised {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		if itemised[code] != assetBalances[code] {
			errs.add("assets_mismatch", code, fmt.Sprintf("fixed assets on account %s have a net book value of %s but the account balance is %s (difference %s)",
				code, eurText(itemised[code]), eurText(assetBalances[code]), eurText(itemised[code]-assetBalances[code])),
				itemised[code], assetBalances[code], itemised[code]-assetBalances[code])
		}
	}
	groupCodes := make([]string, 0, len(assetGroups))
	for code := range assetGroups {
		groupCodes = append(groupCodes, code)
	}
	sort.Strings(groupCodes)
	for _, code := range groupCodes {
		if _, ok := itemised[code]; !ok {
			warns.add("assets_not_itemised", code, fmt.Sprintf("account %s has a fixed-asset balance of %s but no assets in the register: add them so depreciation can be planned", code, eurText(assetBalances[code])), assetBalances[code])
		}
	}

	if err := validateOpeningComparatives(ctx, q, in, &p, control, &errs, &warns); err != nil {
		return OpeningPreview{}, err
	}

	if dateOK {
		var earlier int64
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM journal_entries WHERE date < ? AND source_type != 'opening'
			AND NOT (source_type = 'reversal' AND reverses IN (SELECT id FROM journal_entries WHERE source_type = 'opening'))`,
			in.CutoverDate).Scan(&earlier); err != nil {
			return OpeningPreview{}, fmt.Errorf("count entries before cutover: %w", err)
		}
		if earlier > 0 {
			warns.add("entries_before_cutover", in.CutoverDate, fmt.Sprintf("%d journal entries are dated before the cutover %s: their balances are already in the books and would be counted twice; open only what they do not cover", earlier, in.CutoverDate), earlier)
		}
		var bookStart string
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(book_start_date), '') FROM company`).Scan(&bookStart); err != nil {
			return OpeningPreview{}, fmt.Errorf("load bookkeeping start: %w", err)
		}
		if bookStart != "" && bookStart != in.CutoverDate {
			warns.add("book_start", bookStart, fmt.Sprintf("the bookkeeping start date in Settings is %s; for a migration it is usually the cutover date %s", bookStart, in.CutoverDate))
		}
		if _, lockErr := CheckPostingDate(ctx, q, in.CutoverDate, Impact{VAT: hasVAT, Result: hasPnL}); lockErr != nil {
			if le, ok := AsLockError(lockErr); ok {
				errs.add("period_locked", le.Period, fmt.Sprintf("the cutover month %s is locked (%s): an admin must reopen it through its controlled workflow first", le.Period, le.Primary()))
			} else {
				return OpeningPreview{}, lockErr
			}
		}
	}

	active, err := ActiveOpening(ctx, q)
	if err != nil {
		return OpeningPreview{}, err
	}
	p.Active = active
	if active != nil && active.Status == OpeningPosted {
		if active.Digest == p.Digest {
			p.AlreadyPosted = true
		} else {
			p.ReplaceRequired = true
		}
	}
	p.Errors, p.Warnings = errs, warns
	if p.Errors == nil {
		p.Errors = []OpeningIssue{}
	}
	if p.Warnings == nil {
		p.Warnings = []OpeningIssue{}
	}
	p.CanPost = len(p.Errors) == 0 && !p.AlreadyPosted
	return p, nil
}

func validateOpeningItems(ctx context.Context, q Querier, in OpeningInput, p *OpeningPreview, errs, warns *issueList) error {
	dateOK := validDay(in.CutoverDate)
	numbers := map[string]bool{}
	for i, r := range in.Receivables {
		ref := fmt.Sprintf("receivable %d", i+1)
		if r.InvoiceNumber != "" {
			ref = "receivable " + r.InvoiceNumber
		}
		switch {
		case r.Customer == "" || r.InvoiceNumber == "":
			errs.add("receivable_invalid", ref, ref+": give the customer and the invoice number")
		case !validDay(r.Date) || !validDay(r.DueDate):
			errs.add("receivable_invalid", ref, ref+": give the invoice date (and due date) as YYYY-MM-DD")
		case r.DueDate < r.Date:
			errs.add("receivable_invalid", ref, ref+": the due date is before the invoice date")
		case dateOK && r.Date >= in.CutoverDate:
			errs.add("item_after_cutover", ref, ref+": an open item at the cutover must be dated before "+in.CutoverDate+"; book later invoices as normal sales")
		case r.AmountCents <= 0:
			errs.add("receivable_invalid", ref, ref+": the open amount must be positive (book a customer credit balance as another liability)")
		case numbers[r.InvoiceNumber]:
			errs.add("receivable_duplicate", ref, ref+": the invoice number is listed twice")
		}
		numbers[r.InvoiceNumber] = true
		if r.AmountCents > 0 {
			p.ReceivablesItemsCents += r.AmountCents
		}
		var exists bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sales_invoices WHERE number = ? AND opening_id IS NULL)`, r.InvoiceNumber).Scan(&exists); err != nil {
			return fmt.Errorf("check opening receivable number: %w", err)
		}
		if exists {
			warns.add("receivable_number_exists", ref, ref+": a sales invoice with this number is already booked in this app; make sure the receivable is not counted twice")
		}
	}
	keys := map[string]bool{}
	for i, py := range in.Payables {
		ref := fmt.Sprintf("payable %d", i+1)
		if py.Reference != "" {
			ref = "payable " + py.Supplier + " " + py.Reference
		}
		key := py.Supplier + "\x00" + py.Reference
		switch {
		case py.Supplier == "" || py.Reference == "":
			errs.add("payable_invalid", ref, ref+": give the supplier and the invoice reference")
		case !validDay(py.Date) || !validDay(py.DueDate):
			errs.add("payable_invalid", ref, ref+": give the invoice date (and due date) as YYYY-MM-DD")
		case py.DueDate < py.Date:
			errs.add("payable_invalid", ref, ref+": the due date is before the invoice date")
		case dateOK && py.Date >= in.CutoverDate:
			errs.add("item_after_cutover", ref, ref+": an open item at the cutover must be dated before "+in.CutoverDate+"; book later invoices as normal purchases")
		case py.AmountCents <= 0:
			errs.add("payable_invalid", ref, ref+": the open amount must be positive (book a supplier debit balance as another receivable)")
		case keys[key]:
			errs.add("payable_duplicate", ref, ref+": the supplier reference is listed twice")
		}
		keys[key] = true
		if py.AmountCents > 0 {
			p.PayablesItemsCents += py.AmountCents
		}
	}
	for i, a := range in.Assets {
		ref := fmt.Sprintf("asset %d", i+1)
		if a.Name != "" {
			ref = "asset " + a.Name
		}
		acc, err := GetAccountByCode(ctx, q, a.AccountCode)
		if err != nil && !errors.Is(err, ErrAccountNotFound) {
			return err
		}
		dep, depErr := GetAccountByCode(ctx, q, a.DepreciationAccountCode)
		if depErr != nil && !errors.Is(depErr, ErrAccountNotFound) {
			return depErr
		}
		switch {
		case a.Name == "":
			errs.add("asset_invalid", ref, ref+": give the asset a name")
		case err != nil || acc.Type != "asset" || acc.IsBank || acc.IsVATAccount || acc.Code == OpeningReceivablesAccount:
			errs.add("asset_invalid", ref, ref+": choose a fixed-asset account (for example 1230 or 1250)")
		case depErr != nil || dep.Type != "expense":
			errs.add("asset_invalid", ref, ref+": choose an expense account for depreciation (for example 8000)")
		case !validDay(a.AcquiredDate) || (dateOK && a.AcquiredDate >= in.CutoverDate):
			errs.add("asset_invalid", ref, ref+": the acquisition date must be before the cutover")
		case a.CostCents <= 0 || a.AccumulatedCents < 0 || a.AccumulatedCents > a.CostCents:
			errs.add("asset_invalid", ref, ref+": the cost must be positive and the accumulated depreciation between zero and the cost")
		case a.UsefulLifeYears <= 0 || a.SalvageCents < 0 || a.SalvageCents > a.CostCents:
			errs.add("asset_invalid", ref, ref+": give a useful life of at least one year and a residual value not above the cost")
		}
	}
	return nil
}

func validateOpeningComparatives(ctx context.Context, q Querier, in OpeningInput, p *OpeningPreview, control map[string]int64, errs, warns *issueList) error {
	seen := map[string]bool{}
	var result int64
	for _, l := range in.Comparatives {
		acc, err := GetAccountByCode(ctx, q, l.AccountCode)
		if err != nil && !errors.Is(err, ErrAccountNotFound) {
			return err
		}
		switch {
		case err != nil || (acc.Type != "income" && acc.Type != "expense"):
			errs.add("comparative_invalid", l.AccountCode, fmt.Sprintf("prior-year comparative %s must be an income or expense account of the chart", l.AccountCode))
			continue
		case seen[l.AccountCode]:
			errs.add("comparative_invalid", l.AccountCode, fmt.Sprintf("prior-year comparative %s is listed twice", l.AccountCode))
			continue
		}
		seen[l.AccountCode] = true
		if acc.Type == "income" {
			result += l.AmountCents
		} else {
			result -= l.AmountCents
		}
	}

	seenBS := map[string]bool{}
	priorBS := map[string]int64{}
	var assets, liabilities, equity int64
	for _, l := range in.ComparativeBalances {
		acc, err := GetAccountByCode(ctx, q, l.AccountCode)
		if err != nil && !errors.Is(err, ErrAccountNotFound) {
			return err
		}
		switch {
		case err != nil || (acc.Type != "asset" && acc.Type != "liability" && acc.Type != "equity"):
			errs.add("comparative_balance_invalid", l.AccountCode, fmt.Sprintf("prior year-end balance %s must be a balance-sheet account of the chart", l.AccountCode))
			continue
		case seenBS[l.AccountCode]:
			errs.add("comparative_balance_invalid", l.AccountCode, fmt.Sprintf("prior year-end balance %s is listed twice", l.AccountCode))
			continue
		}
		seenBS[l.AccountCode] = true
		priorBS[l.AccountCode] = l.AmountCents
		switch acc.Type {
		case "asset":
			assets += l.AmountCents
		case "liability":
			liabilities += l.AmountCents
		case "equity":
			equity += l.AmountCents
		}
	}
	if len(in.ComparativeBalances) > 0 {
		if !p.MidYear {
			for _, l := range in.ComparativeBalances {
				if seenBS[l.AccountCode] && control[l.AccountCode] != l.AmountCents {
					errs.add("comparative_balance_differs", l.AccountCode, fmt.Sprintf("with a cutover on the first day of the financial year the opening balances are the prior year-end balance sheet: the prior-year %s on account %s differs from its opening balance %s", eurText(l.AmountCents), l.AccountCode, eurText(control[l.AccountCode])), l.AmountCents, control[l.AccountCode])
				}
			}
		} else if diff := assets - liabilities - equity; diff != 0 {
			errs.add("comparative_unbalanced", "", fmt.Sprintf("the prior year-end balance sheet does not tie: assets %s must equal liabilities %s + equity %s (difference %s); include the prior year's result in %s",
				eurText(assets), eurText(liabilities), eurText(equity), eurText(diff), CurrentYearResultAccount), assets, liabilities, equity, diff)
		}
	}
	if p.MidYear {
		switch {
		case len(in.ComparativeBalances) == 0:
			warns.add("comparatives_mid_year", "", "mid-year cutover: enter the balance sheet at the end of the prior financial year in the Prior year column, and the prior-year income and expenses, so the first financial statements have comparatives; otherwise they must be attested at year end")
		case len(in.Comparatives) == 0:
			warns.add("comparatives_no_pnl", "", "the prior year-end balance sheet is entered but not the prior-year income and expenses; the first financial statements will lack the income statement comparatives unless attested")
		}
	}
	if len(in.Comparatives) == 0 {
		return nil
	}
	if p.MidYear {
		if prior, ok := priorBS[CurrentYearResultAccount]; ok && prior != result {
			warns.add("comparative_result", CurrentYearResultAccount, fmt.Sprintf("the prior-year comparatives give a result of %s but the prior year-end balance of account %s is %s", eurText(result), CurrentYearResultAccount, eurText(prior)), result, prior)
		}
	} else if prior, ok := control[CurrentYearResultAccount]; ok && prior != result {
		warns.add("comparative_result", CurrentYearResultAccount, fmt.Sprintf("the prior-year comparatives give a result of %s but account %s holds %s", eurText(result), CurrentYearResultAccount, eurText(prior)), result, prior)
	}
	return nil
}

// OpeningEntryLines builds the postings of a valid preview. VAT-account
// balances carry a settlement classification: they are an earlier period's
// VAT payable or receivable and never count as tax in a return.
func OpeningEntryLines(p OpeningPreview) []PostingInput {
	lines := make([]PostingInput, 0, len(p.Lines))
	for _, l := range p.Lines {
		in := PostingInput{AccountID: l.AccountID, DebitCents: l.DebitCents, CreditCents: l.CreditCents, Description: "Opening balance " + l.Code}
		if l.VATCarry {
			in.VAT = &PostingVAT{Class: VATClassSettlement, Note: "opening VAT carry"}
		}
		lines = append(lines, in)
	}
	return lines
}

// MarkOpeningPosted promotes the draft id to posted with its entry.
func MarkOpeningPosted(ctx context.Context, tx *sql.Tx, id, entryID int64, replaces *int64, userID *int64) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `UPDATE opening_balances SET status = 'posted', journal_entry_id = ?, replaces_id = ?,
		posted_by = ?, posted_at = ?, updated_at = ? WHERE id = ? AND status = 'draft'`, entryID, replaces, userID, now, now, id)
	if err != nil {
		return fmt.Errorf("mark opening posted: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrOpeningStale
	}
	return nil
}

// SupersedeOpening marks the active opening superseded by next (nil when a
// skip is withdrawn by a posting) with the reversal of its entry, if any.
func SupersedeOpening(ctx context.Context, tx *sql.Tx, id int64, next, reversal *int64, reason string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE opening_balances SET status = 'superseded', superseded_by = ?, reversal_entry_id = ?,
		superseded_reason = ?, updated_at = ? WHERE id = ?`, next, reversal, strings.TrimSpace(reason), time.Now().UTC().Format(time.RFC3339), id); err != nil {
		return fmt.Errorf("supersede opening: %w", err)
	}
	return nil
}

// InsertOpeningSkip records that the company has no opening balances to bring in.
func InsertOpeningSkip(ctx context.Context, tx *sql.Tx, cutover, attestation string, userID *int64) (int64, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	in := NormalizeOpening(OpeningInput{CutoverDate: cutover})
	raw, _ := json.Marshal(in)
	res, err := tx.ExecContext(ctx, `INSERT INTO opening_balances (status, cutover_date, payload_json, payload_sha256, attestation,
		created_by, created_at, updated_at, posted_by, posted_at) VALUES ('skipped', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.CutoverDate, string(raw), OpeningDigest(in), strings.TrimSpace(attestation), userID, now, now, userID, now)
	if err != nil {
		return 0, fmt.Errorf("record opening skip: %w", err)
	}
	return res.LastInsertId()
}
