package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var (
	// ErrSalesInvoiceNotFound indicates no sales invoice matched the ID.
	ErrSalesInvoiceNotFound = errors.New("sales invoice not found")
	// ErrInvalidSalesInvoice indicates validation failure on sales invoice fields or lines.
	ErrInvalidSalesInvoice = errors.New("invalid sales invoice")
	// ErrEUCustomerVATNumberRequired indicates an EU B2B invoice has no customer VAT number.
	ErrEUCustomerVATNumberRequired = errors.New("EU B2B sales require a customer VAT number")
	// ErrInvalidStatusTransition indicates an illegal state change (e.g., editing a finalised invoice).
	ErrInvalidStatusTransition = errors.New("invalid invoice status transition")
	// ErrCompanyChanged indicates company settings changed since they were loaded.
	ErrCompanyChanged = errors.New("company settings changed; reload and retry")
)

// SalesLineInput represents one input line on a sales invoice.
type SalesLineInput struct {
	Description    string
	QtyMilli       int64
	UnitPriceCents int64
	VATRateBP      int
}

// SalesInvoiceInput holds editable fields for creating or updating a draft sales invoice.
type SalesInvoiceInput struct {
	ContactID      *int64
	CustomerName   string
	Date           string
	DueDate        string
	Notes          string
	VATTreatment   string // "domestic", "eu_b2b", "exempt"
	vatScopeReason string
	Lines          []SalesLineInput
}

// SalesLine represents a stored sales_invoice_lines row.
type SalesLine struct {
	ID             int64
	InvoiceID      int64
	Description    string
	QtyMilli       int64
	UnitPriceCents int64
	VATRateBP      int
	NetCents       int64
	VATCents       int64
	GrossCents     int64
}

// VATBreakdownRow summarizes net, VAT, and gross per VAT rate on an invoice.
type VATBreakdownRow struct {
	VATRateBP  int
	NetCents   int64
	VATCents   int64
	GrossCents int64
}

// SalesInvoice represents a row in sales_invoices.
type SalesInvoice struct {
	ID              int64
	Number          string
	ContactID       *int64
	CustomerName    string
	Date            string
	DueDate         string
	Status          string // "draft", "sent", "paid", "credited"
	Notes           string
	VATTreatment    string
	VATScopeReason  string
	TotalNetCents   int64
	TotalVATCents   int64
	TotalGrossCents int64
	JournalEntryID  *int64
	CreatedAt       string
}

// SalesInvoiceDetail pairs a SalesInvoice with its lines, contact, company info, and VAT breakdown.
type SalesInvoiceDetail struct {
	SalesInvoice
	Lines        []SalesLine
	VATBreakdown []VATBreakdownRow
	Contact      *Contact
}

// CompanyProfile holds company fields needed for posting decisions, settings, and printable invoices.
type CompanyProfile struct {
	Name          string `json:"name"`
	BusinessID    string `json:"business_id"`
	VATNumber     string `json:"vat_number"`
	VATRegistered bool   `json:"vat_registered"`
	VATPeriod     string `json:"vat_period"`
	FYStartMonth  int    `json:"fy_start_month"`
	BookStartDate string `json:"book_start_date"`
	VATStartDate  string `json:"vat_start_date"`
	VATEndDate    string `json:"vat_end_date"`
	Address       string `json:"address"`
	Email         string `json:"email"`
	IBAN          string `json:"iban"`
	BankName      string `json:"bank_name"`
	DefaultLang   string `json:"default_lang"`
}

func (c CompanyProfile) Calendar() tax.Calendar {
	return tax.Calendar{
		VATRegistered: c.VATRegistered, VATPeriod: c.VATPeriod, FYStartMonth: c.FYStartMonth,
		BookStartDate: c.BookStartDate, VATStartDate: c.VATStartDate, VATEndDate: c.VATEndDate,
	}
}

func (c CompanyProfile) salesVATScopeReason(date string) string {
	if !c.VATRegistered {
		return "not_registered"
	}
	if !c.Calendar().VATLiable(date) {
		return "outside_vat_interval"
	}
	return ""
}

// LoadCompanyProfile loads the singleton company record.
func LoadCompanyProfile(ctx context.Context, q ledger.Querier) (CompanyProfile, error) {
	var c CompanyProfile
	var vatReg int
	err := q.QueryRowContext(
		ctx,
		`SELECT name, business_id, vat_number, vat_registered, vat_period, fy_start_month,
		        address, email, iban, bank_name, COALESCE(default_lang, 'en'),
		        book_start_date, vat_start_date, vat_end_date
		 FROM company WHERE id = 1`,
	).Scan(&c.Name, &c.BusinessID, &c.VATNumber, &vatReg, &c.VATPeriod, &c.FYStartMonth, &c.Address, &c.Email, &c.IBAN, &c.BankName, &c.DefaultLang, &c.BookStartDate, &c.VATStartDate, &c.VATEndDate)
	if err != nil {
		return CompanyProfile{}, fmt.Errorf("load company profile: %w", err)
	}
	c.VATRegistered = vatReg == 1
	return c, nil
}

// UpdateCompanyProfile validates and persists updated company settings and logs the change to audit_log.
func UpdateCompanyProfile(ctx context.Context, db *sql.DB, p CompanyProfile, userID *int64) error {
	return updateCompanyProfile(ctx, db, p, nil, userID)
}

// UpdateCompanyProfileIfUnchanged refuses to overwrite a concurrently edited profile.
func UpdateCompanyProfileIfUnchanged(ctx context.Context, db *sql.DB, p, expected CompanyProfile, userID *int64) error {
	return updateCompanyProfile(ctx, db, p, &expected, userID)
}

func updateCompanyProfile(ctx context.Context, db *sql.DB, p CompanyProfile, expected *CompanyProfile, userID *int64) error {
	p.Name = strings.TrimSpace(p.Name)
	p.BusinessID = strings.TrimSpace(p.BusinessID)
	p.VATNumber = strings.TrimSpace(p.VATNumber)
	p.VATPeriod = strings.TrimSpace(p.VATPeriod)
	p.Address = strings.TrimSpace(p.Address)
	p.Email = strings.TrimSpace(p.Email)
	p.IBAN = strings.TrimSpace(p.IBAN)
	p.BankName = strings.TrimSpace(p.BankName)
	p.VATStartDate = strings.TrimSpace(p.VATStartDate)
	p.VATEndDate = strings.TrimSpace(p.VATEndDate)
	p.BookStartDate = strings.TrimSpace(p.BookStartDate)

	if p.Name == "" || p.BusinessID == "" {
		return ErrInvalidSalesInvoice
	}
	if p.VATPeriod != "monthly" && p.VATPeriod != "quarterly" && p.VATPeriod != "annual" {
		return ErrInvalidSalesInvoice
	}
	if p.FYStartMonth < 1 || p.FYStartMonth > 12 {
		return ErrInvalidSalesInvoice
	}
	if err := p.Calendar().ValidateDates(); err != nil {
		return err
	}

	vatRegInt := 0
	if p.VATRegistered {
		vatRegInt = 1
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update company: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	query := `UPDATE company
		 SET name = ?, business_id = ?, vat_number = ?, vat_registered = ?, vat_period = ?,
		     fy_start_month = ?, address = ?, email = ?, iban = ?, bank_name = ?,
		     book_start_date = ?, vat_start_date = ?, vat_end_date = ?
		 WHERE id = 1`
	args := []any{
		p.Name, p.BusinessID, p.VATNumber, vatRegInt, p.VATPeriod,
		p.FYStartMonth, p.Address, p.Email, p.IBAN, p.BankName, p.BookStartDate, p.VATStartDate, p.VATEndDate,
	}
	if expected != nil {
		query += ` AND name = ? AND business_id = ? AND vat_number = ? AND vat_registered = ?
		 AND vat_period = ? AND fy_start_month = ? AND address = ? AND email = ? AND iban = ? AND bank_name = ?
		 AND book_start_date = ? AND vat_start_date = ? AND vat_end_date = ?`
		expectedVAT := 0
		if expected.VATRegistered {
			expectedVAT = 1
		}
		args = append(args, expected.Name, expected.BusinessID, expected.VATNumber, expectedVAT,
			expected.VATPeriod, expected.FYStartMonth, expected.Address, expected.Email, expected.IBAN, expected.BankName,
			expected.BookStartDate, expected.VATStartDate, expected.VATEndDate)
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update company: %w", err)
	}
	if expected != nil {
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check company update: %w", err)
		}
		if changed != 1 {
			return ErrCompanyChanged
		}
	}

	if p.BankName != "" {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE accounts SET name_fi = ?, name_en = ? WHERE code = '1910'`,
			p.BankName, p.BankName,
		); err != nil {
			return fmt.Errorf("update bank account name: %w", err)
		}
	}

	detail := fmt.Sprintf("%s (vat_reg=%d vat_period=%s fy_start=%d book_start=%s vat_start=%s vat_end=%s)", p.Name, vatRegInt, p.VATPeriod, p.FYStartMonth, p.BookStartDate, p.VATStartDate, p.VATEndDate)
	if err := ledger.WriteAudit(ctx, tx, userID, "company_updated", "company", nil, detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update company: %w", err)
	}
	return nil
}

// UpdateDefaultLang persists the default UI language on the company record and writes an audit_log entry.
func UpdateDefaultLang(ctx context.Context, db *sql.DB, lang string, userID *int64) error {
	if lang != "fi" {
		lang = "en"
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update default lang: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE company SET default_lang = ? WHERE id = 1`, lang); err != nil {
		return fmt.Errorf("update default_lang: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "language_default_updated", "company", nil, lang); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update default lang: %w", err)
	}
	return nil
}

// CreateSalesDraft saves a new sales invoice in 'draft' status without assigning an invoice number or posting to the ledger.
func CreateSalesDraft(ctx context.Context, db *sql.DB, in SalesInvoiceInput, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create sales draft: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	norm, lines, netSum, vatSum, grossSum, err := prepareSalesInvoice(ctx, tx, in)
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO sales_invoices (
			number, contact_id, customer_name, date, due_date, status, notes, vat_treatment, vat_scope_reason,
			total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at
		) VALUES (NULL, ?, ?, ?, ?, 'draft', ?, ?, ?, ?, ?, ?, NULL, ?)`,
		norm.ContactID, norm.CustomerName, norm.Date, norm.DueDate, norm.Notes, norm.VATTreatment, norm.vatScopeReason,
		netSum, vatSum, grossSum, now,
	)
	if err != nil {
		return 0, fmt.Errorf("insert sales draft: %w", err)
	}
	invID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("sales draft last insert id: %w", err)
	}

	for _, l := range lines {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO sales_invoice_lines (
				invoice_id, description, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			invID, l.Description, l.QtyMilli, l.UnitPriceCents, l.VATRateBP, l.NetCents, l.VATCents, l.GrossCents,
		); err != nil {
			return 0, fmt.Errorf("insert sales line: %w", err)
		}
	}

	if err := ledger.WriteAudit(ctx, tx, userID, "sales_draft_created", "sales_invoices", &invID, norm.CustomerName); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit sales draft: %w", err)
	}
	return invID, nil
}

// UpdateSalesDraft updates an existing 'draft' sales invoice and replaces its lines.
func UpdateSalesDraft(ctx context.Context, db *sql.DB, id int64, in SalesInvoiceInput, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update sales draft: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var status string
	if scanErr := tx.QueryRowContext(ctx, `SELECT status FROM sales_invoices WHERE id = ?`, id).Scan(&status); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrSalesInvoiceNotFound
		}
		return fmt.Errorf("load sales status: %w", scanErr)
	}
	if status != "draft" {
		return fmt.Errorf("%w: only draft invoices can be edited", ErrInvalidStatusTransition)
	}

	norm, lines, netSum, vatSum, grossSum, err := prepareSalesInvoice(ctx, tx, in)
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE sales_invoices
		 SET contact_id = ?, customer_name = ?, date = ?, due_date = ?, notes = ?, vat_treatment = ?, vat_scope_reason = ?,
		     total_net_cents = ?, total_vat_cents = ?, total_gross_cents = ?
		 WHERE id = ?`,
		norm.ContactID, norm.CustomerName, norm.Date, norm.DueDate, norm.Notes, norm.VATTreatment, norm.vatScopeReason,
		netSum, vatSum, grossSum, id,
	); err != nil {
		return fmt.Errorf("update sales draft: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sales_invoice_lines WHERE invoice_id = ?`, id); err != nil {
		return fmt.Errorf("clear sales lines: %w", err)
	}
	for _, l := range lines {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO sales_invoice_lines (
				invoice_id, description, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, l.Description, l.QtyMilli, l.UnitPriceCents, l.VATRateBP, l.NetCents, l.VATCents, l.GrossCents,
		); err != nil {
			return fmt.Errorf("reinsert sales line: %w", err)
		}
	}

	if err := ledger.WriteAudit(ctx, tx, userID, "sales_draft_updated", "sales_invoices", &id, norm.CustomerName); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update sales draft: %w", err)
	}
	return nil
}

// FinaliseSalesInvoice assigns a gap-free YYYY-NNNN number, sets status='sent', and posts the
// double-entry journal entry: Dr 1700 (gross), Cr 4000/4010/4020 (net), Cr 2960 (VAT if > 0).
func FinaliseSalesInvoice(ctx context.Context, db *sql.DB, id int64, userID *int64) (string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin finalise sales: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	detail, err := getSalesInvoiceInTx(ctx, tx, id)
	if err != nil {
		return "", err
	}
	if detail.Status != "draft" {
		return "", fmt.Errorf("%w: invoice is already %s", ErrInvalidStatusTransition, detail.Status)
	}
	if len(detail.Lines) == 0 || detail.TotalGrossCents <= 0 {
		return "", fmt.Errorf("%w: invoice must have positive total", ErrInvalidSalesInvoice)
	}

	comp, err := LoadCompanyProfile(ctx, tx)
	if err != nil {
		return "", err
	}

	invDate, err := time.Parse("2006-01-02", detail.Date)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ledger.ErrInvalidDate, detail.Date)
	}
	if comp.salesVATScopeReason(detail.Date) != detail.VATScopeReason {
		return "", fmt.Errorf("%w: VAT liability changed; review and save the draft again", ErrCompanyChanged)
	}
	invNumber, err := AllocateSalesInvoiceNumber(ctx, tx, invDate.Year())
	if err != nil {
		return "", err
	}

	acc1700, err := ledger.GetAccountByCode(ctx, tx, "1700")
	if err != nil {
		return "", err
	}
	acc4000, err := ledger.GetAccountByCode(ctx, tx, "4000")
	if err != nil {
		return "", err
	}
	acc4010, err := ledger.GetAccountByCode(ctx, tx, "4010")
	if err != nil {
		return "", err
	}
	acc4020, err := ledger.GetAccountByCode(ctx, tx, "4020")
	if err != nil {
		return "", err
	}
	acc2960, err := ledger.GetAccountByCode(ctx, tx, "2960")
	if err != nil {
		return "", err
	}

	var credit4000, credit4010, credit4020, credit2960 int64
	for _, l := range detail.Lines {
		if detail.VATScopeReason != "" {
			credit4000 += l.NetCents
			continue
		}
		switch detail.VATTreatment {
		case "eu_b2b":
			credit4010 += l.NetCents
		case "exempt":
			credit4020 += l.NetCents
		default:
			if l.VATRateBP == 0 {
				credit4020 += l.NetCents
			} else {
				credit4000 += l.NetCents
			}
			credit2960 += l.VATCents
		}
	}

	postings := []ledger.PostingInput{
		{
			AccountID:   acc1700.ID,
			DebitCents:  detail.TotalGrossCents,
			Description: invNumber + " " + detail.CustomerName,
		},
	}
	if credit4000 > 0 {
		postings = append(postings, ledger.PostingInput{
			AccountID:   acc4000.ID,
			CreditCents: credit4000,
			Description: invNumber,
		})
	}
	if credit4010 > 0 {
		postings = append(postings, ledger.PostingInput{
			AccountID:   acc4010.ID,
			CreditCents: credit4010,
			Description: invNumber,
		})
	}
	if credit4020 > 0 {
		postings = append(postings, ledger.PostingInput{
			AccountID:   acc4020.ID,
			CreditCents: credit4020,
			Description: invNumber,
		})
	}
	if credit2960 > 0 {
		postings = append(postings, ledger.PostingInput{
			AccountID:   acc2960.ID,
			CreditCents: credit2960,
			Description: invNumber,
		})
	}

	srcID := id
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        detail.Date,
		Description: fmt.Sprintf("Sales invoice %s — %s", invNumber, detail.CustomerName),
		SourceType:  "sales_invoice",
		SourceID:    &srcID,
		CreatedBy:   userID,
		Lines:       postings,
	})
	if err != nil {
		return "", err
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE sales_invoices SET number = ?, status = 'sent', journal_entry_id = ? WHERE id = ?`,
		invNumber, entryID, id,
	); err != nil {
		return "", fmt.Errorf("update finalised sales invoice: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "sales_invoice_finalised", "sales_invoices", &id, invNumber); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit finalise sales: %w", err)
	}
	return invNumber, nil
}

// MarkSalesInvoicePaid posts Dr 1910 / Cr 1700, inserts a payments row, and sets status='paid'.
func MarkSalesInvoicePaid(ctx context.Context, db *sql.DB, id int64, payDate string, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin mark sales paid: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	entryID, err := MarkSalesInvoicePaidTx(ctx, tx, id, payDate, nil, userID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit mark sales paid: %w", err)
	}
	return entryID, nil
}

// MarkSalesInvoicePaidTx posts Dr 1910 / Cr 1700 inside an existing transaction, inserts a payments row
// (optionally linked to bankTxnID), and sets status='paid'.
func MarkSalesInvoicePaidTx(ctx context.Context, tx *sql.Tx, id int64, payDate string, bankTxnID, userID *int64) (int64, error) {
	if _, err := time.Parse("2006-01-02", strings.TrimSpace(payDate)); err != nil {
		return 0, ledger.ErrInvalidDate
	}

	detail, err := getSalesInvoiceInTx(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if detail.Status != "sent" {
		return 0, fmt.Errorf("%w: only sent invoices can be marked paid", ErrInvalidStatusTransition)
	}

	acc1910, err := ledger.GetAccountByCode(ctx, tx, "1910")
	if err != nil {
		return 0, err
	}
	acc1700, err := ledger.GetAccountByCode(ctx, tx, "1700")
	if err != nil {
		return 0, err
	}

	srcID := id
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        strings.TrimSpace(payDate),
		Description: fmt.Sprintf("Payment received for invoice %s — %s", detail.Number, detail.CustomerName),
		SourceType:  "sales_payment",
		SourceID:    &srcID,
		CreatedBy:   userID,
		Lines: []ledger.PostingInput{
			{AccountID: acc1910.ID, DebitCents: detail.TotalGrossCents, Description: detail.Number},
			{AccountID: acc1700.ID, CreditCents: detail.TotalGrossCents, Description: detail.Number},
		},
	})
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO payments (kind, invoice_id, date, amount_cents, bank_txn_id, journal_entry_id, created_at)
		 VALUES ('sales', ?, ?, ?, ?, ?, ?)`,
		id, strings.TrimSpace(payDate), detail.TotalGrossCents, bankTxnID, entryID, now,
	); err != nil {
		return 0, fmt.Errorf("insert sales payment: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE sales_invoices SET status = 'paid' WHERE id = ?`, id); err != nil {
		return 0, fmt.Errorf("mark sales invoice paid: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "sales_invoice_paid", "sales_invoices", &id, detail.Number); err != nil {
		return 0, err
	}
	return entryID, nil
}

// CreditSalesInvoice reverses a sent sales invoice's journal entry and marks status='credited'.
func CreditSalesInvoice(ctx context.Context, db *sql.DB, id int64, creditDate string, userID *int64, reason string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin credit sales: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	detail, err := getSalesInvoiceInTx(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if detail.Status != "sent" || detail.JournalEntryID == nil {
		return 0, fmt.Errorf("%w: only sent invoices can be credited", ErrInvalidStatusTransition)
	}

	if strings.TrimSpace(creditDate) == "" {
		creditDate = detail.Date
	}
	if strings.TrimSpace(reason) == "" {
		reason = fmt.Sprintf("Credit note for invoice %s — %s", detail.Number, detail.CustomerName)
	}

	revID, err := ledger.ReverseEntry(ctx, tx, *detail.JournalEntryID, creditDate, userID, reason)
	if err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE sales_invoices SET status = 'credited' WHERE id = ?`, id); err != nil {
		return 0, fmt.Errorf("mark sales invoice credited: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "sales_invoice_credited", "sales_invoices", &id, detail.Number); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit credit sales: %w", err)
	}
	return revID, nil
}

// GetSalesInvoice loads a sales invoice, its lines, VAT rate breakdown, and optional linked contact.
func GetSalesInvoice(ctx context.Context, q ledger.Querier, id int64) (SalesInvoiceDetail, error) {
	return getSalesInvoiceInTx(ctx, q, id)
}

// ListSalesInvoices lists sales invoices ordered newest first, optionally filtered by status.
func ListSalesInvoices(ctx context.Context, q ledger.Querier, statusFilter string) ([]SalesInvoice, error) {
	query := `
		SELECT id, COALESCE(number, ''), contact_id, customer_name, date, due_date, status, notes,
		       vat_treatment, vat_scope_reason, total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at
		FROM sales_invoices`
	var args []any
	if statusFilter == "draft" || statusFilter == "sent" || statusFilter == "paid" || statusFilter == "credited" {
		query += ` WHERE status = ?`
		args = append(args, statusFilter)
	}
	query += ` ORDER BY date DESC, id DESC`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list sales invoices: %w", err)
	}
	defer rows.Close()

	var out []SalesInvoice
	for rows.Next() {
		var inv SalesInvoice
		var cid, jeID sql.NullInt64
		if scanErr := rows.Scan(
			&inv.ID, &inv.Number, &cid, &inv.CustomerName, &inv.Date, &inv.DueDate, &inv.Status, &inv.Notes,
			&inv.VATTreatment, &inv.VATScopeReason, &inv.TotalNetCents, &inv.TotalVATCents, &inv.TotalGrossCents, &jeID, &inv.CreatedAt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan sales invoice: %w", scanErr)
		}
		if cid.Valid {
			v := cid.Int64
			inv.ContactID = &v
		}
		if jeID.Valid {
			v := jeID.Int64
			inv.JournalEntryID = &v
		}
		out = append(out, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sales invoices: %w", err)
	}
	return out, nil
}

func getSalesInvoiceInTx(ctx context.Context, q ledger.Querier, id int64) (SalesInvoiceDetail, error) {
	var d SalesInvoiceDetail
	var cid, jeID sql.NullInt64
	err := q.QueryRowContext(
		ctx,
		`SELECT id, COALESCE(number, ''), contact_id, customer_name, date, due_date, status, notes,
		        vat_treatment, vat_scope_reason, total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at
		 FROM sales_invoices WHERE id = ?`,
		id,
	).Scan(
		&d.ID, &d.Number, &cid, &d.CustomerName, &d.Date, &d.DueDate, &d.Status, &d.Notes,
		&d.VATTreatment, &d.VATScopeReason, &d.TotalNetCents, &d.TotalVATCents, &d.TotalGrossCents, &jeID, &d.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SalesInvoiceDetail{}, ErrSalesInvoiceNotFound
		}
		return SalesInvoiceDetail{}, fmt.Errorf("get sales invoice %d: %w", id, err)
	}
	if cid.Valid {
		v := cid.Int64
		d.ContactID = &v
		if c, cErr := GetContact(ctx, q, v); cErr == nil {
			d.Contact = &c
		}
	}
	if jeID.Valid {
		v := jeID.Int64
		d.JournalEntryID = &v
	}

	rows, err := q.QueryContext(
		ctx,
		`SELECT id, invoice_id, description, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents
		 FROM sales_invoice_lines WHERE invoice_id = ? ORDER BY id ASC`,
		id,
	)
	if err != nil {
		return SalesInvoiceDetail{}, fmt.Errorf("query sales lines: %w", err)
	}
	defer rows.Close()

	rateMap := make(map[int]*VATBreakdownRow)
	for rows.Next() {
		var l SalesLine
		if scanErr := rows.Scan(
			&l.ID, &l.InvoiceID, &l.Description, &l.QtyMilli, &l.UnitPriceCents,
			&l.VATRateBP, &l.NetCents, &l.VATCents, &l.GrossCents,
		); scanErr != nil {
			return SalesInvoiceDetail{}, fmt.Errorf("scan sales line: %w", scanErr)
		}
		d.Lines = append(d.Lines, l)
		row, ok := rateMap[l.VATRateBP]
		if !ok {
			row = &VATBreakdownRow{VATRateBP: l.VATRateBP}
			rateMap[l.VATRateBP] = row
		}
		row.NetCents += l.NetCents
		row.VATCents += l.VATCents
		row.GrossCents += l.GrossCents
	}
	if err := rows.Err(); err != nil {
		return SalesInvoiceDetail{}, fmt.Errorf("iterate sales lines: %w", err)
	}

	rates := make([]int, 0, len(rateMap))
	for r := range rateMap {
		rates = append(rates, r)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(rates)))
	for _, r := range rates {
		d.VATBreakdown = append(d.VATBreakdown, *rateMap[r])
	}
	return d, nil
}

func prepareSalesInvoice(ctx context.Context, tx *sql.Tx, in SalesInvoiceInput) (SalesInvoiceInput, []SalesLine, int64, int64, int64, error) {
	in.Date = strings.TrimSpace(in.Date)
	in.DueDate = strings.TrimSpace(in.DueDate)
	in.CustomerName = strings.TrimSpace(in.CustomerName)
	in.Notes = strings.TrimSpace(in.Notes)
	in.VATTreatment = strings.TrimSpace(in.VATTreatment)
	if in.VATTreatment == "" {
		in.VATTreatment = "domestic"
	}
	if in.VATTreatment != "domestic" && in.VATTreatment != "eu_b2b" && in.VATTreatment != "exempt" {
		return SalesInvoiceInput{}, nil, 0, 0, 0, fmt.Errorf("%w: invalid vat_treatment %q", ErrInvalidSalesInvoice, in.VATTreatment)
	}

	invDate, err := time.Parse("2006-01-02", in.Date)
	if err != nil {
		return SalesInvoiceInput{}, nil, 0, 0, 0, ledger.ErrInvalidDate
	}
	if _, dueErr := time.Parse("2006-01-02", in.DueDate); dueErr != nil {
		return SalesInvoiceInput{}, nil, 0, 0, 0, fmt.Errorf("%w: invalid due date", ErrInvalidSalesInvoice)
	}
	var customer *Contact
	if in.ContactID != nil && *in.ContactID > 0 {
		c, cErr := GetContact(ctx, tx, *in.ContactID)
		if cErr != nil {
			return SalesInvoiceInput{}, nil, 0, 0, 0, cErr
		}
		if c.Type != "customer" {
			return SalesInvoiceInput{}, nil, 0, 0, 0, fmt.Errorf("%w: contact is not a customer", ErrInvalidSalesInvoice)
		}
		customer = &c
		if in.CustomerName == "" {
			in.CustomerName = c.Name
		}
	} else {
		in.ContactID = nil
	}
	if in.VATTreatment == "eu_b2b" && (customer == nil || strings.TrimSpace(customer.VATNumber) == "") {
		return SalesInvoiceInput{}, nil, 0, 0, 0, ErrEUCustomerVATNumberRequired
	}
	if in.CustomerName == "" {
		return SalesInvoiceInput{}, nil, 0, 0, 0, fmt.Errorf("%w: customer name is required", ErrInvalidSalesInvoice)
	}
	if len(in.Lines) == 0 {
		return SalesInvoiceInput{}, nil, 0, 0, 0, fmt.Errorf("%w: at least one line is required", ErrInvalidSalesInvoice)
	}

	comp, err := LoadCompanyProfile(ctx, tx)
	if err != nil {
		return SalesInvoiceInput{}, nil, 0, 0, 0, err
	}

	in.vatScopeReason = comp.salesVATScopeReason(in.Date)
	var lines []SalesLine
	var netSum, vatSum, grossSum int64
	for _, li := range in.Lines {
		desc := strings.TrimSpace(li.Description)
		if desc == "" || li.QtyMilli <= 0 || li.UnitPriceCents < 0 {
			return SalesInvoiceInput{}, nil, 0, 0, 0, fmt.Errorf("%w: invalid line item", ErrInvalidSalesInvoice)
		}
		bp := li.VATRateBP
		if in.vatScopeReason != "" || in.VATTreatment != "domestic" {
			bp = 0
		} else if !tax.IsValidVATRateBP(bp, invDate) {
			return SalesInvoiceInput{}, nil, 0, 0, 0, fmt.Errorf("%w: unsupported VAT rate %s", ErrInvalidSalesInvoice, strconv.Itoa(bp))
		}
		net, vat, gross, calcErr := CalcLine(li.QtyMilli, li.UnitPriceCents, bp)
		if calcErr != nil {
			return SalesInvoiceInput{}, nil, 0, 0, 0, calcErr
		}
		lines = append(lines, SalesLine{
			Description:    desc,
			QtyMilli:       li.QtyMilli,
			UnitPriceCents: li.UnitPriceCents,
			VATRateBP:      bp,
			NetCents:       net,
			VATCents:       vat,
			GrossCents:     gross,
		})
		if netSum, err = addCents(netSum, net); err != nil {
			return SalesInvoiceInput{}, nil, 0, 0, 0, err
		}
		if vatSum, err = addCents(vatSum, vat); err != nil {
			return SalesInvoiceInput{}, nil, 0, 0, 0, err
		}
		if grossSum, err = addCents(grossSum, gross); err != nil {
			return SalesInvoiceInput{}, nil, 0, 0, 0, err
		}
	}
	return in, lines, netSum, vatSum, grossSum, nil
}
