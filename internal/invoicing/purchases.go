package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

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
	Description    string
	AccountID      int64
	QtyMilli       int64
	UnitPriceCents int64
	VATRateBP      int
}

// PurchaseInvoiceInput holds fields for creating a purchase invoice.
type PurchaseInvoiceInput struct {
	SupplierName string
	ContactID    *int64
	InvoiceRef   string
	Date         string
	DueDate      string
	VATTreatment string // "domestic", "reverse_charge", "eu_b2b", "exempt"
	Lines        []PurchaseLineInput
}

// PurchaseLine represents a stored purchase_invoice_lines row.
type PurchaseLine struct {
	ID             int64
	InvoiceID      int64
	Description    string
	AccountID      int64
	AccountCode    string
	AccountFI      string
	AccountEN      string
	QtyMilli       int64
	UnitPriceCents int64
	VATRateBP      int
	NetCents       int64
	VATCents       int64
	GrossCents     int64
}

// AccountName returns the line's expense/asset account name in lang.
func (l PurchaseLine) AccountName(lang string) string {
	if lang == "fi" {
		return l.AccountFI
	}
	return l.AccountEN
}

// PurchaseInvoice represents a row in purchase_invoices.
type PurchaseInvoice struct {
	ID              int64
	SupplierName    string
	ContactID       *int64
	InvoiceRef      string
	Date            string
	DueDate         string
	VATTreatment    string
	Status          string // "unpaid", "paid", "reversed"
	TotalNetCents   int64
	TotalVATCents   int64
	TotalGrossCents int64
	JournalEntryID  *int64
	VoucherID       *int64
	CreatedAt       string
}

// MissingReceipt reports whether this purchase has no attached voucher.
func (p PurchaseInvoice) MissingReceipt() bool {
	return p.VoucherID == nil && p.Status != "reversed"
}

// PurchaseInvoiceDetail pairs a PurchaseInvoice with its lines and optional contact.
type PurchaseInvoiceDetail struct {
	PurchaseInvoice
	Lines   []PurchaseLine
	Contact *Contact
}

// CreatePurchaseInvoice creates a purchase invoice, its lines, and posts the corresponding double-entry
// journal entry atomically:
//   - domestic (VAT-registered): Dr expense (net), Dr 1918 (VAT), Cr 2800 (gross)
//   - reverse_charge / eu_b2b (VAT-registered): Dr expense (net), Dr 1918 (self-assessed VAT), Cr 2800 (net), Cr 2960 (self-assessed VAT)
//   - exempt or not VAT-registered: Dr expense (net), Cr 2800 (net)
func CreatePurchaseInvoice(ctx context.Context, db *sql.DB, in PurchaseInvoiceInput, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create purchase: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	norm, lines, netSum, vatSum, grossSum, comp, err := preparePurchaseInvoice(ctx, tx, in)
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO purchase_invoices (
			supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment, status,
			total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, voucher_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, 'unpaid', ?, ?, ?, NULL, NULL, ?)`,
		norm.SupplierName, norm.ContactID, norm.InvoiceRef, norm.Date, norm.DueDate, norm.VATTreatment,
		netSum, vatSum, grossSum, now,
	)
	if err != nil {
		return 0, fmt.Errorf("insert purchase invoice: %w", err)
	}
	invID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("purchase last insert id: %w", err)
	}

	var postings []ledger.PostingInput
	for _, l := range lines {
		if _, insErr := tx.ExecContext(
			ctx,
			`INSERT INTO purchase_invoice_lines (
				invoice_id, description, account_id, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			invID, l.Description, l.AccountID, l.QtyMilli, l.UnitPriceCents, l.VATRateBP, l.NetCents, l.VATCents, l.GrossCents,
		); insErr != nil {
			return 0, fmt.Errorf("insert purchase line: %w", insErr)
		}
		postings = append(postings, ledger.PostingInput{
			AccountID:   l.AccountID,
			DebitCents:  l.NetCents,
			Description: l.Description,
		})
	}

	acc2800, err := ledger.GetAccountByCode(ctx, tx, "2800")
	if err != nil {
		return 0, err
	}
	acc1918, err := ledger.GetAccountByCode(ctx, tx, "1918")
	if err != nil {
		return 0, err
	}
	acc2960, err := ledger.GetAccountByCode(ctx, tx, "2960")
	if err != nil {
		return 0, err
	}

	isReverseCharge := norm.VATTreatment == "reverse_charge" || norm.VATTreatment == "eu_b2b"
	if comp.Calendar().VATLiable(norm.Date) && vatSum > 0 {
		postings = append(postings, ledger.PostingInput{
			AccountID:   acc1918.ID,
			DebitCents:  vatSum,
			Description: norm.SupplierName,
		})
	}

	postings = append(postings, ledger.PostingInput{
		AccountID:   acc2800.ID,
		CreditCents: grossSum,
		Description: norm.SupplierName,
	})

	if comp.Calendar().VATLiable(norm.Date) && isReverseCharge && vatSum > 0 {
		postings = append(postings, ledger.PostingInput{
			AccountID:   acc2960.ID,
			CreditCents: vatSum,
			Description: norm.SupplierName + " (reverse charge)",
		})
	}

	desc := fmt.Sprintf("Purchase — %s", norm.SupplierName)
	if norm.InvoiceRef != "" {
		desc = fmt.Sprintf("Purchase %s — %s", norm.InvoiceRef, norm.SupplierName)
	}
	srcID := invID
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        norm.Date,
		Description: desc,
		SourceType:  "purchase_invoice",
		SourceID:    &srcID,
		CreatedBy:   userID,
		Lines:       postings,
	})
	if err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET journal_entry_id = ? WHERE id = ?`, entryID, invID); err != nil {
		return 0, fmt.Errorf("link purchase journal entry: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "purchase_invoice_created", "purchase_invoices", &invID, desc); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit create purchase: %w", err)
	}
	return invID, nil
}

// AttachPurchaseVoucher links an uploaded voucher ID to a purchase invoice and writes an audit row.
func AttachPurchaseVoucher(ctx context.Context, db *sql.DB, purchaseID, voucherID int64, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin attach voucher: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET voucher_id = ? WHERE id = ?`, voucherID, purchaseID)
	if err != nil {
		return fmt.Errorf("attach voucher to purchase: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrPurchaseInvoiceNotFound
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "purchase_voucher_attached", "purchase_invoices", &purchaseID, fmt.Sprintf("voucher #%d", voucherID)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit attach voucher: %w", err)
	}
	return nil
}

// MarkPurchasePaid posts Dr 2800 / Cr 1910, inserts a payments row, and sets status='paid'.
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
			{AccountID: acc2800.ID, DebitCents: detail.TotalGrossCents, Description: detail.SupplierName},
			{AccountID: acc1910.ID, CreditCents: detail.TotalGrossCents, Description: detail.SupplierName},
		},
	})
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO payments (kind, invoice_id, date, amount_cents, bank_txn_id, journal_entry_id, created_at)
		 VALUES ('purchase', ?, ?, ?, ?, ?, ?)`,
		id, strings.TrimSpace(payDate), detail.TotalGrossCents, bankTxnID, entryID, now,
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
	if detail.Status != "unpaid" || detail.JournalEntryID == nil {
		return 0, fmt.Errorf("%w: only unpaid purchase invoices can be reversed", ErrInvalidStatusTransition)
	}

	if strings.TrimSpace(reverseDate) == "" {
		reverseDate = detail.Date
	}
	if strings.TrimSpace(reason) == "" {
		reason = fmt.Sprintf("Reverse purchase — %s", detail.SupplierName)
	}
	revID, err := ledger.ReverseEntry(ctx, tx, *detail.JournalEntryID, reverseDate, userID, reason)
	if err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET status = 'reversed' WHERE id = ?`, id); err != nil {
		return 0, fmt.Errorf("mark purchase reversed: %w", err)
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
		SELECT id, supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment, status,
		       total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, voucher_id, created_at
		FROM purchase_invoices`
	var args []any
	if statusFilter == "unpaid" || statusFilter == "paid" || statusFilter == "reversed" {
		query += ` WHERE status = ?`
		args = append(args, statusFilter)
	}
	query += ` ORDER BY date DESC, id DESC`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list purchase invoices: %w", err)
	}
	defer rows.Close()

	var out []PurchaseInvoice
	for rows.Next() {
		var p PurchaseInvoice
		var cid, jeID, vID sql.NullInt64
		if scanErr := rows.Scan(
			&p.ID, &p.SupplierName, &cid, &p.InvoiceRef, &p.Date, &p.DueDate, &p.VATTreatment, &p.Status,
			&p.TotalNetCents, &p.TotalVATCents, &p.TotalGrossCents, &jeID, &vID, &p.CreatedAt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan purchase invoice: %w", scanErr)
		}
		p.ContactID = nullInt64Ptr(cid)
		p.JournalEntryID = nullInt64Ptr(jeID)
		p.VoucherID = nullInt64Ptr(vID)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate purchase invoices: %w", err)
	}
	return out, nil
}

func getPurchaseInvoiceInTx(ctx context.Context, q ledger.Querier, id int64) (PurchaseInvoiceDetail, error) {
	var d PurchaseInvoiceDetail
	var cid, jeID, vID sql.NullInt64
	err := q.QueryRowContext(
		ctx,
		`SELECT id, supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment, status,
		        total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, voucher_id, created_at
		 FROM purchase_invoices WHERE id = ?`,
		id,
	).Scan(
		&d.ID, &d.SupplierName, &cid, &d.InvoiceRef, &d.Date, &d.DueDate, &d.VATTreatment, &d.Status,
		&d.TotalNetCents, &d.TotalVATCents, &d.TotalGrossCents, &jeID, &vID, &d.CreatedAt,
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
	if d.ContactID != nil {
		if c, cErr := GetContact(ctx, q, *d.ContactID); cErr == nil {
			d.Contact = &c
		}
	}

	rows, err := q.QueryContext(
		ctx,
		`SELECT l.id, l.invoice_id, l.description, l.account_id, a.code, a.name_fi, a.name_en,
		        l.qty_milli, l.unit_price_cents, l.vat_rate_bp, l.net_cents, l.vat_cents, l.gross_cents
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
			&l.QtyMilli, &l.UnitPriceCents, &l.VATRateBP, &l.NetCents, &l.VATCents, &l.GrossCents,
		); scanErr != nil {
			return PurchaseInvoiceDetail{}, fmt.Errorf("scan purchase line: %w", scanErr)
		}
		d.Lines = append(d.Lines, l)
	}
	if err := rows.Err(); err != nil {
		return PurchaseInvoiceDetail{}, fmt.Errorf("iterate purchase lines: %w", err)
	}
	return d, nil
}

func preparePurchaseInvoice(ctx context.Context, tx *sql.Tx, in PurchaseInvoiceInput) (PurchaseInvoiceInput, []PurchaseLine, int64, int64, int64, CompanyProfile, error) {
	in.SupplierName = strings.TrimSpace(in.SupplierName)
	in.InvoiceRef = strings.TrimSpace(in.InvoiceRef)
	in.Date = strings.TrimSpace(in.Date)
	in.DueDate = strings.TrimSpace(in.DueDate)
	in.VATTreatment = strings.TrimSpace(in.VATTreatment)
	if in.VATTreatment == "" {
		in.VATTreatment = "domestic"
	}
	if in.VATTreatment != "domestic" && in.VATTreatment != "reverse_charge" && in.VATTreatment != "eu_b2b" && in.VATTreatment != "exempt" {
		return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: invalid vat_treatment %q", ErrInvalidPurchaseInvoice, in.VATTreatment)
	}

	invDate, err := time.Parse("2006-01-02", in.Date)
	if err != nil {
		return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, ledger.ErrInvalidDate
	}
	if _, dueErr := time.Parse("2006-01-02", in.DueDate); dueErr != nil {
		return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: invalid due date", ErrInvalidPurchaseInvoice)
	}

	if in.ContactID != nil && *in.ContactID > 0 {
		c, cErr := GetContact(ctx, tx, *in.ContactID)
		if cErr != nil {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, cErr
		}
		if c.Type != "supplier" {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: contact is not a supplier", ErrInvalidPurchaseInvoice)
		}
		if in.SupplierName == "" {
			in.SupplierName = c.Name
		}
	} else {
		in.ContactID = nil
	}
	if in.SupplierName == "" {
		return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: supplier name is required", ErrInvalidPurchaseInvoice)
	}
	if len(in.Lines) == 0 {
		return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: at least one line is required", ErrInvalidPurchaseInvoice)
	}

	comp, err := LoadCompanyProfile(ctx, tx)
	if err != nil {
		return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, err
	}

	isReverseCharge := in.VATTreatment == "reverse_charge" || in.VATTreatment == "eu_b2b"
	var lines []PurchaseLine
	var netSum, vatSum, grossSum int64
	for _, li := range in.Lines {
		desc := strings.TrimSpace(li.Description)
		if desc == "" || li.AccountID <= 0 || li.QtyMilli <= 0 || li.UnitPriceCents < 0 {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: invalid purchase line", ErrInvalidPurchaseInvoice)
		}
		if _, accErr := ledger.GetAccountByID(ctx, tx, li.AccountID); accErr != nil {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, accErr
		}

		var bp int
		var net, vat, gross int64
		switch {
		case !comp.Calendar().VATLiable(in.Date) || in.VATTreatment == "exempt":
			bp = 0
			net, vat, gross, err = CalcLine(li.QtyMilli, li.UnitPriceCents, 0)
		case isReverseCharge:
			bp = li.VATRateBP
			if bp <= 0 {
				bp = tax.CurrentRates(invDate).VATStandardBP
			} else if !tax.IsValidVATRateBP(bp, invDate) {
				return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: invalid VAT rate", ErrInvalidPurchaseInvoice)
			}
			net, vat, _, err = CalcLine(li.QtyMilli, li.UnitPriceCents, bp)
			// Supplier bills €0 VAT; payable (gross) equals net while self-assessed VAT is booked on 1918/2960.
			gross = net
		default:
			bp = li.VATRateBP
			if !tax.IsValidVATRateBP(bp, invDate) {
				return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, fmt.Errorf("%w: invalid VAT rate", ErrInvalidPurchaseInvoice)
			}
			net, vat, gross, err = CalcLine(li.QtyMilli, li.UnitPriceCents, bp)
		}
		if err != nil {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, err
		}

		lines = append(lines, PurchaseLine{
			Description:    desc,
			AccountID:      li.AccountID,
			QtyMilli:       li.QtyMilli,
			UnitPriceCents: li.UnitPriceCents,
			VATRateBP:      bp,
			NetCents:       net,
			VATCents:       vat,
			GrossCents:     gross,
		})
		if netSum, err = addCents(netSum, net); err != nil {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, err
		}
		if vatSum, err = addCents(vatSum, vat); err != nil {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, err
		}
		if grossSum, err = addCents(grossSum, gross); err != nil {
			return PurchaseInvoiceInput{}, nil, 0, 0, 0, CompanyProfile{}, err
		}
	}

	return in, lines, netSum, vatSum, grossSum, comp, nil
}

func nullInt64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
