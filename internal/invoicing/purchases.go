package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var (
	// ErrPurchaseInvoiceNotFound indicates no purchase invoice matched the ID.
	ErrPurchaseInvoiceNotFound = errors.New("purchase invoice not found")
	// ErrInvalidPurchaseInvoice indicates validation failure on purchase invoice fields or lines.
	ErrInvalidPurchaseInvoice = errors.New("invalid purchase invoice")
)

// PurchaseLineInput represents one input line on a purchase invoice.
type PurchaseLineInput struct {
	Description string
	AccountID   int64
	QtyMilli    int64
	ProductID   int64 // optional shorthand for a new line; never persisted
	Unit        string
	// UnitPriceCents is net or VAT-inclusive according to the invoice PriceBasis.
	// Reverse-charge lines carry no supplier VAT, so their price is always the net amount.
	UnitPriceCents int64
	VATRateBP      int
	// VATCode optionally overrides the invoice scenario for this line (see tax.LineCodes).
	VATCode       string
	ExemptGrounds string
	// DeductiblePctBP overrides the invoice deductible share (0–10000); nil inherits it.
	DeductiblePctBP *int
}

// PurchaseInvoiceInput holds fields for creating a purchase invoice.
type PurchaseInvoiceInput struct {
	PurchaseEvidence
	Store        *files.Store `json:"-"`
	SupplierName string
	ContactID    *int64
	InvoiceRef   string
	Date         string
	DueDate      string
	// VATTreatment is the purchase scenario (tax.PurchaseTreatments); lines may override it.
	VATTreatment string
	// VATDate is the tax point; empty defaults to Date.
	VATDate string
	// PriceBasis is "net" (default) or "gross" (receipt amounts include VAT).
	PriceBasis string
	// ExemptGrounds is the default grounds code for exempt lines.
	ExemptGrounds string
	// DeductiblePctBP is the deductible share of VAT in basis points; nil means 100 %.
	DeductiblePctBP *int
	// ExpectedGrossCents/ExpectedVATCents optionally cross-check the receipt total
	// and the VAT charged by the supplier against the computed lines.
	ExpectedGrossCents *int64
	ExpectedVATCents   *int64
	Lines              []PurchaseLineInput
	coarseTreatment    string
}

// PurchaseLine represents a stored purchase_invoice_lines row.
type PurchaseLine struct {
	ID             int64
	InvoiceID      int64
	Description    string
	Unit           string
	AccountID      int64
	AccountCode    string
	AccountFI      string
	AccountEN      string
	QtyMilli       int64
	UnitPriceCents int64
	VATRateBP      int
	VATCode        tax.VATCode
	ExemptGrounds  string
	NetCents       int64
	// VATCents is the assessed VAT: charged by the supplier, or self-assessed under reverse charge.
	VATCents int64
	// GrossCents is the amount payable to the supplier.
	GrossCents             int64
	DeductiblePctBP        int
	DeductibleVATCents     int64
	NonrecoverableVATCents int64
}

// CostCents is the amount debited to the expense or asset account.
func (l PurchaseLine) CostCents() int64 { return l.NetCents + l.NonrecoverableVATCents }

// AccountName returns the line's expense/asset account name in lang.
func (l PurchaseLine) AccountName(lang string) string {
	if lang == "fi" {
		return l.AccountFI
	}
	return l.AccountEN
}

// PurchaseInvoice represents a row in purchase_invoices.
type PurchaseInvoice struct {
	PurchaseEvidence
	ID              int64
	SupplierName    string
	ContactID       *int64
	InvoiceRef      string
	Date            string
	DueDate         string
	VATTreatment    string
	VATDate         string
	VATScenario     string
	PriceBasis      string
	Status          string // "unpaid", "paid", "reversed"
	TotalNetCents   int64
	TotalVATCents   int64
	TotalGrossCents int64
	JournalEntryID  *int64
	VoucherID       *int64
	CreatedAt       string
	// OpeningID marks an open payable brought in by opening balances.
	OpeningID *int64
	// PaidCents is the total of payments applied and not undone.
	PaidCents int64
}

// OutstandingCents is the payable left after applied payments.
func (p PurchaseInvoice) OutstandingCents() int64 { return p.TotalGrossCents - p.PaidCents }

// PartiallyPaid reports whether an unpaid purchase has payments applied.
func (p PurchaseInvoice) PartiallyPaid() bool { return p.Status == "unpaid" && p.PaidCents > 0 }

// DisplayStatus returns the list status including partial payment.
func (p PurchaseInvoice) DisplayStatus() string {
	if p.PartiallyPaid() {
		return "partially_paid"
	}
	return p.Status
}

// PurchasePaidSQL sums the payments applied to purchase alias p.
const PurchasePaidSQL = `COALESCE((SELECT SUM(pm.amount_cents) FROM payments pm
	WHERE pm.kind = 'purchase' AND pm.invoice_id = p.id AND pm.reversal_entry_id IS NULL), 0)`

// Opening reports whether the purchase is an opening balance item.
func (p PurchaseInvoice) Opening() bool { return p.OpeningID != nil }

// Legacy reports whether the purchase was booked before per-line VAT classification.
func (p PurchaseInvoice) Legacy() bool { return p.VATScenario == "" }

// MissingReceipt reports whether this purchase has no attached voucher.
func (p PurchaseInvoice) MissingReceipt() bool {
	return p.VoucherID == nil && p.OverrideType == "" && p.Status != "reversed" && p.OpeningID == nil
}

// PurchaseInvoiceDetail pairs a PurchaseInvoice with its lines and optional contact.
type PurchaseInvoiceDetail struct {
	PurchaseInvoice
	Lines     []PurchaseLine
	Contact   *Contact
	Documents []PurchaseDocument
}

// CreatePurchaseInvoice creates a purchase invoice, its lines, and posts the corresponding double-entry
// journal entry and tax events atomically:
//   - domestic: Dr expense (net + nonrecoverable VAT), Dr 1918 (deductible VAT), Cr 2800 (supplier gross)
//   - reverse charge (eu_goods, eu_services, non_eu_services): Dr expense (net + nonrecoverable),
//     Dr 1918 (deductible self-assessed VAT), Cr 2800 (net), Cr 2960 (self-assessed VAT)
//   - exempt or out-of-scope: Dr expense (net), Cr 2800 (net)
//   - domestic buyer outside VAT liability: Dr expense (supplier gross), Cr 2800 (supplier gross)
func CreatePurchaseInvoice(ctx context.Context, db *sql.DB, in PurchaseInvoiceInput, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create purchase: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	norm, lines, netSum, vatSum, grossSum, err := preparePurchaseInvoice(ctx, tx, in)
	if err != nil {
		return 0, err
	}
	draft, err := reviewEvidence(ctx, tx, norm, lines, userID)
	if err != nil {
		return 0, err
	}
	if draft.InvoiceID != 0 {
		return draft.InvoiceID, nil
	}
	if err = checkImportReview(ctx, tx, draft.DraftID, norm, grossSum); err != nil {
		return 0, err
	}
	var primary *int64
	if len(draft.Documents) > 0 {
		primary = &draft.Documents[0].ID
	}

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO purchase_invoices (
			supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment, status,
			vat_date, vat_scenario, price_basis,
			total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, voucher_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, 'unpaid', ?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
		norm.SupplierName, norm.ContactID, norm.InvoiceRef, norm.Date, norm.DueDate, norm.coarseTreatment,
		norm.VATDate, norm.VATTreatment, norm.PriceBasis,
		netSum, vatSum, grossSum, primary, now,
	)
	if err != nil {
		return 0, fmt.Errorf("insert purchase invoice: %w", err)
	}
	invID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("purchase last insert id: %w", err)
	}

	var postings []ledger.PostingInput
	var events []ledger.TaxEventInput
	var deductible, reverseVAT int64
	for _, l := range lines {
		lineRes, insErr := tx.ExecContext(
			ctx,
			`INSERT INTO purchase_invoice_lines (
				invoice_id, description, account_id, qty_milli, unit_price_cents, vat_rate_bp, vat_code, exempt_grounds,
				net_cents, vat_cents, gross_cents, deductible_pct_bp, deductible_vat_cents, nonrecoverable_vat_cents, unit
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			invID, l.Description, l.AccountID, l.QtyMilli, l.UnitPriceCents, l.VATRateBP, l.VATCode, l.ExemptGrounds,
			l.NetCents, l.VATCents, l.GrossCents, l.DeductiblePctBP, l.DeductibleVATCents, l.NonrecoverableVATCents, l.Unit,
		)
		if insErr != nil {
			return 0, fmt.Errorf("insert purchase line: %w", insErr)
		}
		lineID, idErr := lineRes.LastInsertId()
		if idErr != nil {
			return 0, fmt.Errorf("purchase line id: %w", idErr)
		}
		postings = append(postings, ledger.PostingInput{
			AccountID:   l.AccountID,
			DebitCents:  l.CostCents(),
			Description: l.Description,
		})
		deductible += l.DeductibleVATCents
		ev := ledger.TaxEventInput{
			SourceType: ledger.TaxSourcePurchaseInvoice, SourceID: invID, LineID: lineID,
			Treatment: string(l.VATCode), Jurisdiction: l.VATCode.Jurisdiction(), RateBP: l.VATRateBP, TaxDate: norm.VATDate,
			BaseCents: l.NetCents, VATCents: l.VATCents, DeductibleCents: l.DeductibleVATCents,
		}
		if l.VATCode.IsReverseCharge() {
			reverseVAT += l.VATCents
			out := ev
			out.Role, out.DeductibleCents = ledger.TaxRoleReverseOutput, 0
			ev.Role = ledger.TaxRoleReverseInput
			events = append(events, out, ev)
			continue
		}
		ev.Role = ledger.TaxRoleInput
		events = append(events, ev)
	}

	if deductible > 0 {
		acc1918, accErr := ledger.RequirePostingAccount(ctx, tx, "1918")
		if accErr != nil {
			return 0, accErr
		}
		postings = append(postings, ledger.PostingInput{AccountID: acc1918.ID, DebitCents: deductible, Description: norm.SupplierName})
	}
	acc2800, err := ledger.RequirePostingAccount(ctx, tx, "2800")
	if err != nil {
		return 0, err
	}
	postings = append(postings, ledger.PostingInput{AccountID: acc2800.ID, CreditCents: grossSum, Description: norm.SupplierName})
	if reverseVAT > 0 {
		acc2960, accErr := ledger.RequirePostingAccount(ctx, tx, "2960")
		if accErr != nil {
			return 0, accErr
		}
		postings = append(postings, ledger.PostingInput{AccountID: acc2960.ID, CreditCents: reverseVAT, Description: norm.SupplierName + " (reverse charge)"})
	}

	desc := fmt.Sprintf("Purchase — %s", norm.SupplierName)
	if norm.InvoiceRef != "" {
		desc = fmt.Sprintf("Purchase %s — %s", norm.InvoiceRef, norm.SupplierName)
	}
	srcID := invID
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:             norm.Date,
		Description:      desc,
		SourceType:       "purchase_invoice",
		SupportReference: draft.OverrideReference,
		SourceID:         &srcID,
		CreatedBy:        userID,
		Lines:            postings,
		TaxEvents:        events,
	})
	if err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET journal_entry_id = ? WHERE id = ?`, entryID, invID); err != nil {
		return 0, fmt.Errorf("link purchase journal entry: %w", err)
	}
	if err := linkEvidence(ctx, tx, draft, invID, entryID, userID); err != nil {
		return 0, err
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "purchase_invoice_created", "purchase_invoices", &invID, desc); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit create purchase: %w", err)
	}
	return invID, nil
}

// AttachLegacyReceipt fills a missing historical link; never replace posted evidence.
func AttachLegacyReceipt(ctx context.Context, db *sql.DB, store *files.Store, purchaseID int64, upload files.Upload, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin attach voucher: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	p, err := GetPurchaseInvoice(ctx, tx, purchaseID)
	if err != nil {
		return err
	}
	if !p.MissingReceipt() || p.DraftID != 0 || p.JournalEntryID == nil {
		return ErrInvalidStatusTransition
	}
	year, err := time.Parse(time.DateOnly, p.Date)
	if err != nil {
		return err
	}
	v, err := files.SaveVoucherTx(ctx, tx, store, p.JournalEntryID, userID, upload, year.Year())
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET voucher_id=? WHERE id=?`, v.ID, purchaseID); err != nil {
		return err
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "purchase_voucher_attached", "purchase_invoices", &purchaseID, fmt.Sprintf("voucher #%d", v.ID)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit attach voucher: %w", err)
	}
	return nil
}

// MarkPurchasePaid posts Dr 2800 / Cr 1910 for the whole outstanding amount,
// inserts a payments row, and sets status='paid'. Use RecordManualPayment for
// a partial amount.
func MarkPurchasePaid(ctx context.Context, db *sql.DB, id int64, payDate string, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin mark purchase paid: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	entryID, err := MarkPurchasePaidTx(ctx, tx, id, payDate, nil, userID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit mark purchase paid: %w", err)
	}
	return entryID, nil
}

// MarkPurchasePaidTx posts Dr 2800 / Cr 1910 inside an existing transaction, inserts a payments row
// (optionally linked to bankTxnID), and sets status='paid'.
func MarkPurchasePaidTx(ctx context.Context, tx *sql.Tx, id int64, payDate string, bankTxnID, userID *int64) (int64, error) {
	if _, err := time.Parse("2006-01-02", strings.TrimSpace(payDate)); err != nil {
		return 0, ledger.ErrInvalidDate
	}

	detail, err := getPurchaseInvoiceInTx(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if detail.Status != "unpaid" {
		return 0, fmt.Errorf("%w: only unpaid purchases can be marked paid", ErrInvalidStatusTransition)
	}
	amount := detail.OutstandingCents()
	if amount <= 0 {
		return 0, fmt.Errorf("%w: nothing is outstanding after payments", ErrInvalidStatusTransition)
	}

	acc2800, err := ledger.GetAccountByCode(ctx, tx, "2800")
	if err != nil {
		return 0, err
	}
	acc1910, err := ledger.GetAccountByCode(ctx, tx, "1910")
	if err != nil {
		return 0, err
	}

	desc := fmt.Sprintf("Payment to %s", detail.SupplierName)
	if detail.InvoiceRef != "" {
		desc = fmt.Sprintf("Payment %s — %s", detail.InvoiceRef, detail.SupplierName)
	}
	srcID := id
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        strings.TrimSpace(payDate),
		Description: desc,
		SourceType:  "purchase_payment",
		SourceID:    &srcID,
		CreatedBy:   userID,
		Lines: []ledger.PostingInput{
			{AccountID: acc2800.ID, DebitCents: amount, Description: detail.SupplierName},
			{AccountID: acc1910.ID, CreditCents: amount, Description: detail.SupplierName},
		},
	})
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO payments (kind, invoice_id, date, amount_cents, bank_txn_id, journal_entry_id, created_at, created_by)
		 VALUES ('purchase', ?, ?, ?, ?, ?, ?, ?)`,
		id, strings.TrimSpace(payDate), amount, bankTxnID, entryID, now, userID,
	); err != nil {
		return 0, fmt.Errorf("insert purchase payment: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET status = 'paid' WHERE id = ?`, id); err != nil {
		return 0, fmt.Errorf("mark purchase paid: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "purchase_invoice_paid", "purchase_invoices", &id, desc); err != nil {
		return 0, err
	}
	return entryID, nil
}

// ReversePurchaseInvoice reverses an unpaid purchase's journal entry and marks status='reversed'.
func ReversePurchaseInvoice(ctx context.Context, db *sql.DB, id int64, reverseDate string, userID *int64, reason string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin reverse purchase: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	detail, err := getPurchaseInvoiceInTx(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if detail.Opening() {
		return 0, ledger.ErrOpeningItem
	}
	if detail.Status != "unpaid" || detail.JournalEntryID == nil {
		return 0, fmt.Errorf("%w: only unpaid purchase invoices can be reversed", ErrInvalidStatusTransition)
	}
	if detail.PaidCents > 0 {
		return 0, fmt.Errorf("%w: undo the payments applied to this purchase before reversing it", ErrInvalidStatusTransition)
	}

	if strings.TrimSpace(reverseDate) == "" {
		reverseDate = detail.Date
	}
	if strings.TrimSpace(reason) == "" {
		reason = fmt.Sprintf("Reverse purchase — %s", detail.SupplierName)
	}
	revID, err := tax.ReverseManagedEntry(ctx, tx, *detail.JournalEntryID, reverseDate, userID, reason, ledger.SourcePurchaseInvoice)
	if err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET status = 'reversed' WHERE id = ?`, id); err != nil {
		return 0, fmt.Errorf("mark purchase reversed: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_drafts SET status='archived' WHERE invoice_id=?`, id); err != nil {
		return 0, err
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "purchase_invoice_reversed", "purchase_invoices", &id, detail.SupplierName); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit reverse purchase: %w", err)
	}
	return revID, nil
}

// GetPurchaseInvoice loads a purchase invoice, its lines, and optional contact.
func GetPurchaseInvoice(ctx context.Context, q ledger.Querier, id int64) (PurchaseInvoiceDetail, error) {
	return getPurchaseInvoiceInTx(ctx, q, id)
}

// ListPurchaseInvoices returns purchase invoices ordered newest first, optionally filtered by status.
func ListPurchaseInvoices(ctx context.Context, q ledger.Querier, statusFilter string) ([]PurchaseInvoice, error) {
	query := `
		SELECT p.id, supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment, p.status,
		       vat_date, vat_scenario, price_basis,
		       total_net_cents, total_vat_cents, total_gross_cents, p.journal_entry_id, voucher_id, p.created_at,
		       COALESCE(d.id,0),COALESCE(d.override_type,''),p.opening_id, ` + PurchasePaidSQL + `
		FROM purchase_invoices p LEFT JOIN purchase_drafts d ON d.invoice_id=p.id`
	var args []any
	if statusFilter == "unpaid" || statusFilter == "paid" || statusFilter == "reversed" {
		query += ` WHERE p.status = ?`
		args = append(args, statusFilter)
	}
	query += ` ORDER BY date DESC, p.id DESC`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list purchase invoices: %w", err)
	}
	defer rows.Close()

	var out []PurchaseInvoice
	for rows.Next() {
		var p PurchaseInvoice
		var cid, jeID, vID, openingID sql.NullInt64
		if scanErr := rows.Scan(
			&p.ID, &p.SupplierName, &cid, &p.InvoiceRef, &p.Date, &p.DueDate, &p.VATTreatment, &p.Status,
			&p.VATDate, &p.VATScenario, &p.PriceBasis,
			&p.TotalNetCents, &p.TotalVATCents, &p.TotalGrossCents, &jeID, &vID, &p.CreatedAt, &p.DraftID, &p.OverrideType, &openingID, &p.PaidCents,
		); scanErr != nil {
			return nil, fmt.Errorf("scan purchase invoice: %w", scanErr)
		}
		if p.VATDate == "" {
			p.VATDate = p.Date
		}
		p.ContactID = nullInt64Ptr(cid)
		p.JournalEntryID = nullInt64Ptr(jeID)
		p.VoucherID = nullInt64Ptr(vID)
		p.OpeningID = nullInt64Ptr(openingID)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate purchase invoices: %w", err)
	}
	return out, nil
}

func getPurchaseInvoiceInTx(ctx context.Context, q ledger.Querier, id int64) (PurchaseInvoiceDetail, error) {
	var d PurchaseInvoiceDetail
	var cid, jeID, vID, openingID sql.NullInt64
	err := q.QueryRowContext(
		ctx,
		`SELECT p.id, supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment, p.status,
		        vat_date, vat_scenario, price_basis,
		        total_net_cents, total_vat_cents, total_gross_cents, p.journal_entry_id, voucher_id, p.created_at,
		        COALESCE(d.id,0),COALESCE(d.revision,0),COALESCE(d.override_type,''),COALESCE(d.override_reference,''),COALESCE(d.override_reason,''),
		        p.opening_id, `+PurchasePaidSQL+`
		 FROM purchase_invoices p LEFT JOIN purchase_drafts d ON d.invoice_id=p.id WHERE p.id = ?`,
		id,
	).Scan(
		&d.ID, &d.SupplierName, &cid, &d.InvoiceRef, &d.Date, &d.DueDate, &d.VATTreatment, &d.Status,
		&d.VATDate, &d.VATScenario, &d.PriceBasis,
		&d.TotalNetCents, &d.TotalVATCents, &d.TotalGrossCents, &jeID, &vID, &d.CreatedAt, &d.DraftID, &d.Revision, &d.OverrideType, &d.OverrideReference, &d.OverrideReason,
		&openingID, &d.PaidCents,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PurchaseInvoiceDetail{}, ErrPurchaseInvoiceNotFound
		}
		return PurchaseInvoiceDetail{}, fmt.Errorf("get purchase invoice %d: %w", id, err)
	}
	d.ContactID = nullInt64Ptr(cid)
	d.JournalEntryID = nullInt64Ptr(jeID)
	d.VoucherID = nullInt64Ptr(vID)
	d.OpeningID = nullInt64Ptr(openingID)
	if d.DraftID != 0 {
		d.Documents, err = purchaseDocuments(ctx, q, d.DraftID)
		if err != nil {
			return d, err
		}
	}
	if d.VATDate == "" {
		d.VATDate = d.Date
	}
	if d.ContactID != nil {
		if c, cErr := GetContact(ctx, q, *d.ContactID); cErr == nil {
			d.Contact = &c
		}
	}

	rows, err := q.QueryContext(
		ctx,
		`SELECT l.id, l.invoice_id, l.description, l.account_id, a.code, a.name_fi, a.name_en,
		        l.qty_milli, l.unit_price_cents, l.vat_rate_bp, l.vat_code, l.exempt_grounds, l.net_cents, l.vat_cents, l.gross_cents,
		        l.deductible_pct_bp, l.deductible_vat_cents, l.nonrecoverable_vat_cents, l.unit
		 FROM purchase_invoice_lines l
		 JOIN accounts a ON a.id = l.account_id
		 WHERE l.invoice_id = ?
		 ORDER BY l.id ASC`,
		id,
	)
	if err != nil {
		return PurchaseInvoiceDetail{}, fmt.Errorf("query purchase lines: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var l PurchaseLine
		if scanErr := rows.Scan(
			&l.ID, &l.InvoiceID, &l.Description, &l.AccountID, &l.AccountCode, &l.AccountFI, &l.AccountEN,
			&l.QtyMilli, &l.UnitPriceCents, &l.VATRateBP, &l.VATCode, &l.ExemptGrounds, &l.NetCents, &l.VATCents, &l.GrossCents,
			&l.DeductiblePctBP, &l.DeductibleVATCents, &l.NonrecoverableVATCents, &l.Unit,
		); scanErr != nil {
			return PurchaseInvoiceDetail{}, fmt.Errorf("scan purchase line: %w", scanErr)
		}
		if l.VATCode == "" && d.VATTreatment != "exempt" {
			// Legacy rows recorded the full VAT on 1918 when VAT applied.
			l.DeductibleVATCents = l.VATCents
		}
		d.Lines = append(d.Lines, l)
	}
	if err := rows.Err(); err != nil {
		return PurchaseInvoiceDetail{}, fmt.Errorf("iterate purchase lines: %w", err)
	}
	return d, nil
}

func preparePurchaseInvoice(ctx context.Context, tx *sql.Tx, in PurchaseInvoiceInput) (PurchaseInvoiceInput, []PurchaseLine, int64, int64, int64, error) {
	fail := func(err error) (PurchaseInvoiceInput, []PurchaseLine, int64, int64, int64, error) {
		return PurchaseInvoiceInput{}, nil, 0, 0, 0, err
	}
	in.SupplierName = strings.TrimSpace(in.SupplierName)
	in.InvoiceRef = strings.TrimSpace(in.InvoiceRef)
	in.Date = strings.TrimSpace(in.Date)
	in.DueDate = strings.TrimSpace(in.DueDate)
	in.VATTreatment = strings.TrimSpace(in.VATTreatment)
	if in.VATTreatment == "" {
		in.VATTreatment = tax.TreatmentDomestic
	}
	if err := tax.CheckTreatment(true, in.VATTreatment); err != nil {
		return fail(err)
	}
	basis, err := normalizePriceBasis(in.PriceBasis)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrInvalidPurchaseInvoice, err))
	}
	in.PriceBasis = basis
	headerPct := 10000
	if in.DeductiblePctBP != nil {
		headerPct = *in.DeductiblePctBP
	}
	if headerPct < 0 || headerPct > 10000 {
		return fail(fmt.Errorf("%w: deductible share must be 0–100 %%", ErrInvalidPurchaseInvoice))
	}

	if _, parseErr := time.Parse("2006-01-02", in.Date); parseErr != nil {
		return fail(ledger.ErrInvalidDate)
	}
	if _, dueErr := time.Parse("2006-01-02", in.DueDate); dueErr != nil {
		return fail(fmt.Errorf("%w: invalid due date", ErrInvalidPurchaseInvoice))
	}

	if in.ContactID != nil && *in.ContactID > 0 {
		c, cErr := GetContact(ctx, tx, *in.ContactID)
		if cErr != nil {
			return fail(cErr)
		}
		if c.Type != "supplier" {
			return fail(fmt.Errorf("%w: contact is not a supplier", ErrInvalidPurchaseInvoice))
		}
		if in.SupplierName == "" {
			in.SupplierName = c.Name
		}
	} else {
		in.ContactID = nil
	}
	if in.SupplierName == "" {
		return fail(fmt.Errorf("%w: supplier name is required", ErrInvalidPurchaseInvoice))
	}
	if len(in.Lines) == 0 {
		return fail(fmt.Errorf("%w: at least one line is required", ErrInvalidPurchaseInvoice))
	}

	comp, err := LoadCompanyProfile(ctx, tx)
	if err != nil {
		return fail(err)
	}
	if in.VATDate, err = resolveVATDate(comp.Calendar(), in.Date, in.VATDate); err != nil {
		return fail(err)
	}
	taxDate, _ := time.Parse(time.DateOnly, in.VATDate)
	liable := comp.Calendar().VATLiable(in.VATDate)

	var lines []PurchaseLine
	var codes []tax.VATCode
	var netSum, vatSum, grossSum, supplierVAT int64
	for _, li := range in.Lines {
		if li.ProductID != 0 {
			d, dErr := ProductLineDefaults(ctx, tx, li.ProductID, true, taxDate)
			if dErr != nil {
				return fail(dErr)
			}
			li.Description, li.Unit, li.AccountID = d.Description, d.Unit, d.AccountID
			li.VATCode, li.VATRateBP, li.UnitPriceCents = d.VATCode, d.VATRateBP, d.UnitPriceCents
			if in.PriceBasis == PriceBasisGross && !tax.VATCode(d.VATCode).IsReverseCharge() {
				_, _, li.UnitPriceCents, err = CalcLine(1000, d.UnitPriceCents, d.VATRateBP)
				if err != nil {
					return fail(err)
				}
			}
		}
		desc := strings.TrimSpace(li.Description)
		if desc == "" || li.AccountID <= 0 || li.QtyMilli <= 0 || li.UnitPriceCents < 0 {
			return fail(fmt.Errorf("%w: invalid purchase line", ErrInvalidPurchaseInvoice))
		}
		acc, accErr := ledger.GetAccountByID(ctx, tx, li.AccountID)
		if accErr != nil {
			return fail(accErr)
		}
		if roleErr := ledger.CheckCostAccount(acc); roleErr != nil {
			return fail(roleErr)
		}
		pct := headerPct
		if li.DeductiblePctBP != nil {
			pct = *li.DeductiblePctBP
		}
		if pct < 0 || pct > 10000 {
			return fail(fmt.Errorf("%w: deductible share must be 0–100 %%", ErrInvalidPurchaseInvoice))
		}

		resolved, resErr := tax.ResolveLine(true, in.VATTreatment, li.VATCode, li.VATRateBP, taxDate)
		if resErr != nil {
			return fail(resErr)
		}
		grounds, groundsErr := tax.ResolveExemptGrounds(resolved.Code, true, li.ExemptGrounds, in.ExemptGrounds)
		if groundsErr != nil {
			return fail(groundsErr)
		}
		line := PurchaseLine{
			Description: desc, AccountID: li.AccountID, Unit: strings.TrimSpace(li.Unit), QtyMilli: li.QtyMilli, UnitPriceCents: li.UnitPriceCents,
			VATRateBP: resolved.RateBP, VATCode: resolved.Code, ExemptGrounds: grounds,
		}
		var calcErr error
		if resolved.Code.IsReverseCharge() {
			if !liable {
				return fail(fmt.Errorf("%w: reverse charge outside VAT liability on %s requires accountant review", ErrInvalidVATDate, in.VATDate))
			}
			// Supplier bills no Finnish VAT: payable equals net; VAT is self-assessed on 2960/1918.
			line.NetCents, line.VATCents, _, calcErr = CalcLine(li.QtyMilli, li.UnitPriceCents, resolved.RateBP)
			line.GrossCents = line.NetCents
		} else {
			line.NetCents, line.VATCents, line.GrossCents, calcErr = calcLineBasis(in.PriceBasis, li.QtyMilli, li.UnitPriceCents, resolved.RateBP)
			supplierVAT += line.VATCents
			if !resolved.Code.IsDomesticRated() {
				pct = 0
			} else if !liable {
				// Supplier VAT is a cost for a buyer outside VAT liability; it is never dropped.
				line.VATCode = tax.CodeNotVATLiable
				pct = 0
			}
		}
		if calcErr != nil {
			return fail(calcErr)
		}
		if line.VATCents > math.MaxInt64/10000 {
			return fail(ErrAmountOverflow)
		}
		line.DeductiblePctBP = pct
		line.DeductibleVATCents = halfUpDiv(line.VATCents*int64(pct), 10000)
		line.NonrecoverableVATCents = line.VATCents - line.DeductibleVATCents
		lines = append(lines, line)
		codes = append(codes, line.VATCode)
		if netSum, err = addCents(netSum, line.NetCents); err != nil {
			return fail(err)
		}
		if vatSum, err = addCents(vatSum, line.VATCents); err != nil {
			return fail(err)
		}
		if grossSum, err = addCents(grossSum, line.GrossCents); err != nil {
			return fail(err)
		}
	}
	if err := checkExpectedTotals(in.ExpectedGrossCents, in.ExpectedVATCents, grossSum, supplierVAT); err != nil {
		return fail(err)
	}
	in.coarseTreatment = tax.CoarsePurchaseTreatment(codes)
	return in, lines, netSum, vatSum, grossSum, nil
}

func nullInt64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
