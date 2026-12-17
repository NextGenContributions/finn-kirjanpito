package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Classifications for manual postings on VAT accounts.
const (
	VATClassOutputDomestic          = "output_domestic"
	VATClassInputDeductible         = "input_deductible"
	VATClassReverseChargeEUGoods    = "reverse_charge_eu_goods"
	VATClassReverseChargeEUServices = "reverse_charge_eu_services"
	VATClassReverseChargeNonEU      = "reverse_charge_non_eu_services"
	VATClassNonDeductible           = "non_deductible"
	// VATClassSettlement notes a VAT payment, refund or transfer. It is not a tax event.
	VATClassSettlement = "settlement"
)

var (
	// ErrVATClassification indicates an invalid or inappropriate VAT classification.
	ErrVATClassification = errors.New("invalid VAT classification")
	// ErrAlreadyClassified indicates the posting already has a VAT classification.
	ErrAlreadyClassified = errors.New("VAT posting is already classified; reverse the entry to change it")
	// ErrManagedVATPosting indicates the posting belongs to an invoice that records its own tax facts.
	ErrManagedVATPosting = errors.New("VAT posting belongs to an invoice and is classified by the invoice")
	// ErrPostingNotFound indicates no posting matched the ID.
	ErrPostingNotFound = errors.New("posting not found")
)

// VATClasses lists manual VAT classifications in display order.
func VATClasses() []string {
	return []string{VATClassOutputDomestic, VATClassInputDeductible, VATClassReverseChargeEUGoods,
		VATClassReverseChargeEUServices, VATClassReverseChargeNonEU, VATClassNonDeductible, VATClassSettlement}
}

// ValidVATClass reports whether c is a manual VAT classification.
func ValidVATClass(c string) bool {
	for _, v := range VATClasses() {
		if v == c {
			return true
		}
	}
	return false
}

// VATClassNeedsRate reports whether the classification maps tax to a rate-specific box.
func VATClassNeedsRate(c string) bool {
	return c == VATClassOutputDomestic || c == VATClassReverseChargeNonEU ||
		c == VATClassReverseChargeEUGoods || c == VATClassReverseChargeEUServices
}

// PostingVAT classifies a posting on a VAT account. RateBP must be validated
// against the tax date by the caller (package ledger cannot import tax rules).
type PostingVAT struct {
	Class     string
	RateBP    int
	BaseCents int64
	Note      string
}

// VATPosting is a posting on a VAT account with its classification, if any.
type VATPosting struct {
	PostingID      int64  `json:"posting_id"`
	EntryID        int64  `json:"entry_id"`
	EntryNumber    int64  `json:"entry_number"`
	Date           string `json:"date"`
	Description    string `json:"description"`
	SourceType     string `json:"source_type"`
	AccountCode    string `json:"account_code"`
	DebitCents     int64  `json:"debit_cents"`
	CreditCents    int64  `json:"credit_cents"`
	Classification string `json:"classification"`
	RateBP         int    `json:"rate_bp"`
	Note           string `json:"note"`
	Managed        bool   `json:"managed"`
}

// IsManagedTaxSource reports whether the workflow owns its VAT postings.
func IsManagedTaxSource(sourceType string) bool {
	return sourceType == TaxSourceSalesInvoice || sourceType == TaxSourcePurchaseInvoice ||
		sourceType == SourceSalesCreditNote || sourceType == SourceVATTransfer || sourceType == SourceVATSettlement
}

// ManagedTaxSourcesSQL lists IsManagedTaxSource values for SQL IN clauses.
const ManagedTaxSourcesSQL = `'sales_invoice', 'purchase_invoice', 'sales_credit_note', 'vat_transfer', 'vat_settlement'`

// SettlementSourcesSQL lists the sources whose VAT-account postings settle
// VAT with Vero (transfer, payment or refund) and never count as tax.
const SettlementSourcesSQL = `'vat_transfer', 'vat_settlement'`

// VATAccountsSQL also recognizes untyped legacy VAT accounts for reconciliation.
const VATAccountsSQL = `(a.role IN ('vat_input', 'vat_output') OR (a.role = '' AND a.is_vat_account = 1))`

// vatClassEvent maps a classified posting to its tax event. The sign follows the
// account side: credit on an output (liability) VAT account and debit on an input
// (asset) VAT account are positive.
func vatClassEvent(acc Account, debit, credit int64, v PostingVAT) (*TaxEventInput, error) {
	if !acc.IsVATAccount {
		return nil, fmt.Errorf("%w: account %s is not a VAT account", ErrVATClassification, acc.Code)
	}
	if !ValidVATClass(v.Class) {
		return nil, fmt.Errorf("%w: %q", ErrVATClassification, v.Class)
	}
	if v.RateBP < 0 || (VATClassNeedsRate(v.Class) && v.RateBP == 0) {
		return nil, fmt.Errorf("%w: %s needs the VAT rate", ErrVATClassification, v.Class)
	}
	outputSide := acc.Role == RoleVATOutput || (acc.Role == "" && acc.Type == "liability")
	inputSide := acc.Role == RoleVATInput || (acc.Role == "" && acc.Type == "asset")
	if !outputSide && !inputSide {
		return nil, fmt.Errorf("%w: account %s has no VAT side", ErrVATClassification, acc.Code)
	}
	signed := debit - credit
	if outputSide {
		signed = credit - debit
	}
	ev := &TaxEventInput{SourceType: TaxSourceJournalEntry, Treatment: v.Class, Jurisdiction: "FI", RateBP: v.RateBP, BaseCents: v.BaseCents, VATCents: signed}
	switch v.Class {
	case VATClassSettlement:
		return nil, nil
	case VATClassOutputDomestic:
		if !outputSide {
			return nil, fmt.Errorf("%w: output VAT must be on an output VAT account", ErrVATClassification)
		}
		ev.Role = TaxRoleOutput
	case VATClassInputDeductible, VATClassNonDeductible:
		if outputSide {
			return nil, fmt.Errorf("%w: input VAT must be on an input VAT account", ErrVATClassification)
		}
		ev.Role = TaxRoleInput
		if v.Class == VATClassInputDeductible {
			ev.DeductibleCents = signed
		}
	default:
		ev.Jurisdiction = "EU"
		if v.Class == VATClassReverseChargeNonEU {
			ev.Jurisdiction = "non_EU"
		}
		ev.Role = TaxRoleReverseInput
		ev.DeductibleCents = signed
		if outputSide {
			ev.Role = TaxRoleReverseOutput
			ev.DeductibleCents = 0
		}
	}
	return ev, nil
}

func writeVATClassification(ctx context.Context, tx *sql.Tx, entryID int64, date string, postingID int64, acc Account, debit, credit int64, v PostingVAT, userID *int64) error {
	ev, err := vatClassEvent(acc, debit, credit, v)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO journal_vat_classifications (posting_id, entry_id, classification, rate_bp, note, classified_by, classified_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		postingID, entryID, v.Class, v.RateBP, strings.TrimSpace(v.Note), userID, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("insert VAT classification: %w", err)
	}
	if ev == nil {
		return nil
	}
	ev.SourceID, ev.LineID, ev.TaxDate = entryID, postingID, date
	return insertTaxEvent(ctx, tx, entryID, *ev, nil)
}

// ClassifyVATPosting classifies an unclassified manual VAT posting inside tx and
// writes its tax event. Classification is append-only and refused in locked periods.
func ClassifyVATPosting(ctx context.Context, tx *sql.Tx, postingID int64, v PostingVAT, userID *int64) error {
	var entryID, accountID, debit, credit int64
	var classified bool
	err := tx.QueryRowContext(ctx,
		`SELECT p.entry_id, p.account_id, p.debit_cents, p.credit_cents,
		        EXISTS(SELECT 1 FROM journal_vat_classifications c WHERE c.posting_id = p.id)
		 FROM postings p WHERE p.id = ?`, postingID,
	).Scan(&entryID, &accountID, &debit, &credit, &classified)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPostingNotFound
	}
	if err != nil {
		return fmt.Errorf("load posting: %w", err)
	}
	if classified {
		return ErrAlreadyClassified
	}
	entry, err := getEntryRow(ctx, tx, entryID)
	if err != nil {
		return err
	}
	managed, err := entryIsManaged(ctx, tx, entry)
	if err != nil {
		return err
	}
	if managed {
		return ErrManagedVATPosting
	}
	// Classifying a posting changes the VAT return, never the result.
	if _, lockErr := CheckPostingDate(ctx, tx, entry.Date, Impact{VAT: true}); lockErr != nil {
		return lockErr
	}
	acc, err := GetAccountByID(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if err := writeVATClassification(ctx, tx, entry.ID, entry.Date, postingID, acc, debit, credit, v, userID); err != nil {
		return err
	}
	return WriteAudit(ctx, tx, userID, "vat_posting_classified", "postings", &postingID, fmt.Sprintf("#%d %s %s", entry.Number, v.Class, strings.TrimSpace(v.Note)))
}

func entryIsManaged(ctx context.Context, q Querier, e Entry) (bool, error) {
	if IsManagedTaxSource(e.SourceType) {
		return true, nil
	}
	if e.SourceType != "reversal" || e.Reverses == nil {
		return false, nil
	}
	orig, err := getEntryRow(ctx, q, *e.Reverses)
	if err != nil {
		return false, err
	}
	return IsManagedTaxSource(orig.SourceType), nil
}

const vatPostingSelect = `SELECT p.id, j.id, j.number, j.date, j.description, j.source_type, a.code,
	p.debit_cents, p.credit_cents, COALESCE(c.classification, ''), COALESCE(c.rate_bp, 0), COALESCE(c.note, ''),
	(j.source_type IN (` + ManagedTaxSourcesSQL + `)
	 OR (j.source_type = 'reversal' AND COALESCE(o.source_type, '') IN (` + ManagedTaxSourcesSQL + `)))
	FROM postings p
	JOIN accounts a ON a.id = p.account_id AND ` + VATAccountsSQL + `
	JOIN journal_entries j ON j.id = p.entry_id
	LEFT JOIN journal_entries o ON o.id = j.reverses
	LEFT JOIN journal_vat_classifications c ON c.posting_id = p.id`

func scanVATPostings(rows *sql.Rows) ([]VATPosting, error) {
	defer rows.Close()
	var out []VATPosting
	for rows.Next() {
		var v VATPosting
		if err := rows.Scan(&v.PostingID, &v.EntryID, &v.EntryNumber, &v.Date, &v.Description, &v.SourceType, &v.AccountCode,
			&v.DebitCents, &v.CreditCents, &v.Classification, &v.RateBP, &v.Note, &v.Managed); err != nil {
			return nil, fmt.Errorf("scan VAT posting: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate VAT postings: %w", err)
	}
	return out, nil
}

// ListEntryVATPostings returns the VAT-account postings of one entry with their classification.
func ListEntryVATPostings(ctx context.Context, q Querier, entryID int64) ([]VATPosting, error) {
	rows, err := q.QueryContext(ctx, vatPostingSelect+` WHERE j.id = ? ORDER BY p.id`, entryID)
	if err != nil {
		return nil, fmt.Errorf("list entry VAT postings: %w", err)
	}
	return scanVATPostings(rows)
}

// ListUnclassifiedVATPostings returns manual VAT-account postings dated within
// [from, to] that have neither a tax classification nor a settlement note.
func ListUnclassifiedVATPostings(ctx context.Context, q Querier, from, to string) ([]VATPosting, error) {
	rows, err := q.QueryContext(ctx, vatPostingSelect+`
		WHERE j.date >= ? AND j.date <= ? AND c.posting_id IS NULL
		  AND j.source_type NOT IN (`+ManagedTaxSourcesSQL+`)
		  AND NOT (j.source_type = 'reversal' AND COALESCE(o.source_type, '') IN (`+ManagedTaxSourcesSQL+`))
		ORDER BY j.date, j.number, p.id`, from, to)
	if err != nil {
		return nil, fmt.Errorf("list unclassified VAT postings: %w", err)
	}
	return scanVATPostings(rows)
}

type storedClassification struct {
	posting int64
	class   string
	rate    int
}

func loadClassifications(ctx context.Context, tx *sql.Tx, entryID int64) ([]storedClassification, error) {
	rows, err := tx.QueryContext(ctx, `SELECT posting_id, classification, rate_bp FROM journal_vat_classifications WHERE entry_id = ?`, entryID)
	if err != nil {
		return nil, fmt.Errorf("load VAT classifications: %w", err)
	}
	defer rows.Close()
	var list []storedClassification
	for rows.Next() {
		var c storedClassification
		if err := rows.Scan(&c.posting, &c.class, &c.rate); err != nil {
			return nil, fmt.Errorf("scan VAT classification: %w", err)
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// copyVATClassifications repeats the original postings' classifications on a reversal.
func copyVATClassifications(ctx context.Context, tx *sql.Tx, origEntry Entry, revEntryID int64, postingMap map[int64]int64, userID *int64) error {
	list, err := loadClassifications(ctx, tx, origEntry.ID)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, c := range list {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO journal_vat_classifications (posting_id, entry_id, classification, rate_bp, note, classified_by, classified_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			postingMap[c.posting], revEntryID, c.class, c.rate, fmt.Sprintf("Reversal of #%d", origEntry.Number), userID, now,
		); err != nil {
			return fmt.Errorf("copy VAT classification: %w", err)
		}
	}
	return nil
}
