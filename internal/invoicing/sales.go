package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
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
	ErrCompanyChanged       = errors.New("company settings changed; reload and retry")
	ErrDepreciationCalendar = errors.New("cannot change the financial-year start month while depreciation is posted")
)

// SalesLineInput represents one input line on a sales invoice.
type SalesLineInput struct {
	Description string
	QtyMilli    int64
	AccountID   int64
	ProductID   int64 // optional shorthand for a new line; never persisted
	Unit        string
	// UnitPriceCents is net or VAT-inclusive according to the invoice PriceBasis.
	UnitPriceCents int64
	VATRateBP      int
	// VATCode optionally overrides the invoice scenario for this line (see tax.LineCodes).
	VATCode       string
	ExemptGrounds string
}

// SalesInvoiceInput holds editable fields for creating or updating a draft sales invoice.
type SalesInvoiceInput struct {
	ContactID    *int64
	CustomerName string
	Date         string
	DueDate      string
	Notes        string
	// PaymentTermsDays overrides company terms; mutually exclusive with an explicit DueDate.
	PaymentTermsDays *int
	PaymentReference string
	// VATTreatment is the invoice scenario (tax.SalesTreatments); lines may override it.
	VATTreatment string
	// VATDate is the tax point; empty defaults to Date.
	VATDate string
	// SupplyDate is the date of supply printed on the invoice; empty prints the tax point.
	SupplyDate string
	// PriceBasis is "net" (default) or "gross" (unit prices include VAT).
	PriceBasis string
	// ExemptGrounds is the default grounds code for exempt lines.
	ExemptGrounds string
	// ExpectedGrossCents/ExpectedVATCents optionally cross-check the computed totals.
	ExpectedGrossCents *int64
	ExpectedVATCents   *int64
	Lines              []SalesLineInput
	vatScopeReason     string
	coarseTreatment    string
}

// SalesLine represents a stored sales_invoice_lines row.
type SalesLine struct {
	ID             int64
	InvoiceID      int64
	Description    string
	AccountID      int64 // zero only for legacy lines
	Unit           string
	QtyMilli       int64
	UnitPriceCents int64
	VATRateBP      int
	VATCode        tax.VATCode
	ExemptGrounds  string
	NetCents       int64
	VATCents       int64
	GrossCents     int64
}

// VATBreakdownRow summarizes net, VAT, and gross per VAT rate on an invoice.
type VATBreakdownRow struct {
	VATRateBP  int   `json:"vat_rate_bp"`
	NetCents   int64 `json:"net_cents"`
	VATCents   int64 `json:"vat_cents"`
	GrossCents int64 `json:"gross_cents"`
}

// SalesInvoice represents a row in sales_invoices.
type SalesInvoice struct {
	ID           int64
	Number       string
	ContactID    *int64
	CustomerName string
	Date         string
	DueDate      string

	PaymentTermsDays         *int
	PaymentReferenceOverride string
	PaymentReference         string
	RFReference              string
	// Status is the lifecycle: "draft", then issued as "sent" (issued, not
	// necessarily delivered), "paid" or "credited" (fully credited).
	Status          string
	Notes           string
	VATTreatment    string
	VATScopeReason  string
	VATDate         string
	SupplyDate      string
	VATScenario     string
	PriceBasis      string
	TotalNetCents   int64
	TotalVATCents   int64
	TotalGrossCents int64
	JournalEntryID  *int64
	CreatedAt       string
	// IssuedAt is the freeze time; empty for drafts and for legacy invoices without a finalise audit row.
	IssuedAt string
	// CreditStatus is "none", "partial" or "full".
	CreditStatus string
	// CreditedGrossCents is the total gross of the credit notes issued against this invoice (positive).
	CreditedGrossCents int64
	// PaidCents is the total of payments applied and not undone; status
	// "paid" is derived from it reaching the amount left after credits.
	PaidCents int64
	// Deliveries counts recorded deliveries; issue alone never counts as delivery.
	Deliveries int
	// OpeningID marks an open receivable brought in by opening balances:
	// it has no lines and no tax facts, and Number is its original number.
	OpeningID *int64
}

// Opening reports whether the invoice is an opening balance item.
func (s SalesInvoice) Opening() bool { return s.OpeningID != nil }

// Legacy reports whether the invoice was saved before per-line VAT classification.
func (s SalesInvoice) Legacy() bool { return s.VATScenario == "" }

// Issued reports whether the invoice has left draft.
func (s SalesInvoice) Issued() bool { return s.Status != "draft" }

// Delivered reports whether at least one delivery was recorded.
func (s SalesInvoice) Delivered() bool { return s.Deliveries > 0 }

// Overdue reports whether an open receivable is past its due date (ISO YYYY-MM-DD).
func (s SalesInvoice) Overdue(today string) bool {
	return s.Status == "sent" && s.DueDate != "" && s.DueDate < today
}

// OutstandingGrossCents is the receivable left after credit notes and applied payments.
func (s SalesInvoice) OutstandingGrossCents() int64 {
	return s.TotalGrossCents - s.CreditedGrossCents - s.PaidCents
}

// PartiallyPaid reports whether an open invoice has payments applied.
func (s SalesInvoice) PartiallyPaid() bool { return s.Status == "sent" && s.PaidCents > 0 }

// DisplayStatus returns the list status: partially paid or credited invoices show as such.
func (s SalesInvoice) DisplayStatus() string {
	if s.PartiallyPaid() {
		return "partially_paid"
	}
	if s.Status == "sent" && s.CreditStatus == "partial" {
		return "partially_credited"
	}
	return s.Status
}

const salesInvoiceColumns = `id, COALESCE(number, NULLIF(opening_ref, ''), ''), contact_id, customer_name, date, due_date, status, notes,
		vat_treatment, vat_scope_reason, vat_date, supply_date, vat_scenario, price_basis,
		total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at,
		COALESCE(issued_at, ''), credit_status,
		COALESCE((SELECT -SUM(c.total_gross_cents) FROM sales_credit_notes c WHERE c.invoice_id = sales_invoices.id), 0),
		(SELECT COUNT(*) FROM document_deliveries dd WHERE dd.doc_type = 'sales_invoice' AND dd.doc_id = sales_invoices.id),
		opening_id, payment_terms_days, payment_reference_override,
		COALESCE((SELECT r.reference FROM sales_payment_references r WHERE r.invoice_id = sales_invoices.id), ''),
		COALESCE((SELECT r.rf_reference FROM sales_payment_references r WHERE r.invoice_id = sales_invoices.id), ''),
		COALESCE((SELECT SUM(p.amount_cents) FROM payments p
		          WHERE p.kind = 'sales' AND p.invoice_id = sales_invoices.id AND p.reversal_entry_id IS NULL), 0)`

func scanSalesInvoice(scan func(...any) error, inv *SalesInvoice) error {
	var cid, jeID, openingID sql.NullInt64
	if err := scan(
		&inv.ID, &inv.Number, &cid, &inv.CustomerName, &inv.Date, &inv.DueDate, &inv.Status, &inv.Notes,
		&inv.VATTreatment, &inv.VATScopeReason, &inv.VATDate, &inv.SupplyDate, &inv.VATScenario, &inv.PriceBasis,
		&inv.TotalNetCents, &inv.TotalVATCents, &inv.TotalGrossCents, &jeID, &inv.CreatedAt,
		&inv.IssuedAt, &inv.CreditStatus, &inv.CreditedGrossCents, &inv.Deliveries, &openingID,
		&inv.PaymentTermsDays, &inv.PaymentReferenceOverride, &inv.PaymentReference, &inv.RFReference, &inv.PaidCents,
	); err != nil {
		return err
	}
	inv.OpeningID = nullInt64Ptr(openingID)
	if inv.VATDate == "" {
		inv.VATDate = inv.Date
	}
	if cid.Valid {
		v := cid.Int64
		inv.ContactID = &v
	}
	if jeID.Valid {
		v := jeID.Int64
		inv.JournalEntryID = &v
	}
	return nil
}

// SalesInvoiceDetail pairs a SalesInvoice with its lines, contact, company info, and VAT breakdown.
type SalesInvoiceDetail struct {
	SalesInvoice
	Lines        []SalesLine
	VATBreakdown []VATBreakdownRow
	Contact      *Contact
}

// VATCodes returns the distinct line VAT codes in line order.
func (d SalesInvoiceDetail) VATCodes() []string {
	return distinctStrings(len(d.Lines), func(i int) string { return string(d.Lines[i].VATCode) })
}

// ExemptGroundsUsed returns the distinct exemption grounds in line order.
func (d SalesInvoiceDetail) ExemptGroundsUsed() []string {
	return distinctStrings(len(d.Lines), func(i int) string { return d.Lines[i].ExemptGrounds })
}

func distinctStrings(n int, at func(int) string) []string {
	var out []string
	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		v := at(i)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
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

	BIC                     string                   `json:"bic"`
	EInvoiceAddress         string                   `json:"einvoice_address"`
	EInvoiceOperator        string                   `json:"einvoice_operator"`
	PaymentReferenceBase    string                   `json:"payment_reference_base"`
	DefaultPaymentTermsDays int                      `json:"default_payment_terms_days"`
	LateInterestMarginBP    int                      `json:"late_interest_margin_bp"`
	VATPayment              payment.AuthorityDetails `json:"vat_payment"`
}

func (c CompanyProfile) Calendar() tax.Calendar {
	return tax.Calendar{
		VATRegistered: c.VATRegistered, VATPeriod: c.VATPeriod, FYStartMonth: c.FYStartMonth,
		BookStartDate: c.BookStartDate, VATStartDate: c.VATStartDate, VATEndDate: c.VATEndDate,
	}
}

func (c CompanyProfile) salesVATScopeReason(date string) string {
	if c.Calendar().VATLiable(date) {
		return ""
	}
	if !c.VATRegistered {
		return "not_registered"
	}
	return "outside_vat_interval"
}

// LoadCompanyProfile loads the singleton company record.
func LoadCompanyProfile(ctx context.Context, q ledger.Querier) (CompanyProfile, error) {
	var c CompanyProfile
	var vatReg int
	err := q.QueryRowContext(
		ctx,
		`SELECT name, business_id, vat_number, vat_registered, vat_period, fy_start_month,
		        address, email, iban, bank_name, COALESCE(default_lang, 'en'),
		        book_start_date, vat_start_date, vat_end_date, bic, einvoice_address, einvoice_operator,
		        payment_reference_base, default_payment_terms_days, late_interest_margin_bp,
		        vat_payment_beneficiary, vat_payment_iban, vat_payment_reference, vat_payment_source
		 FROM company WHERE id = 1`,
	).Scan(&c.Name, &c.BusinessID, &c.VATNumber, &vatReg, &c.VATPeriod, &c.FYStartMonth, &c.Address, &c.Email, &c.IBAN, &c.BankName, &c.DefaultLang,
		&c.BookStartDate, &c.VATStartDate, &c.VATEndDate, &c.BIC, &c.EInvoiceAddress, &c.EInvoiceOperator, &c.PaymentReferenceBase,
		&c.DefaultPaymentTermsDays, &c.LateInterestMarginBP, &c.VATPayment.Beneficiary, &c.VATPayment.IBAN, &c.VATPayment.Reference, &c.VATPayment.Source)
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
	if err := normalizeCompanyPayment(&p); err != nil {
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

	var freeze bool
	if scanErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM company WHERE id=1 AND fy_start_month!=?)
		AND (EXISTS(SELECT 1 FROM asset_depreciations) OR EXISTS(SELECT 1 FROM asset_disposals))`, p.FYStartMonth).Scan(&freeze); scanErr != nil {
		return fmt.Errorf("check depreciation calendar: %w", scanErr)
	}
	if freeze {
		return ErrDepreciationCalendar
	}

	query := `UPDATE company
		 SET name = ?, business_id = ?, vat_number = ?, vat_registered = ?, vat_period = ?,
		     fy_start_month = ?, address = ?, email = ?, iban = ?, bank_name = ?,
		     book_start_date = ?, vat_start_date = ?, vat_end_date = ?, bic = ?, einvoice_address = ?, einvoice_operator = ?,
		     payment_reference_base = ?, default_payment_terms_days = ?, late_interest_margin_bp = ?,
		     vat_payment_beneficiary = ?, vat_payment_iban = ?, vat_payment_reference = ?, vat_payment_source = ?
		 WHERE id = 1`
	args := []any{
		p.Name, p.BusinessID, p.VATNumber, vatRegInt, p.VATPeriod,
		p.FYStartMonth, p.Address, p.Email, p.IBAN, p.BankName, p.BookStartDate, p.VATStartDate, p.VATEndDate,
		p.BIC, p.EInvoiceAddress, p.EInvoiceOperator, p.PaymentReferenceBase, p.DefaultPaymentTermsDays, p.LateInterestMarginBP,
		p.VATPayment.Beneficiary, p.VATPayment.IBAN, p.VATPayment.Reference, p.VATPayment.Source,
	}
	if expected != nil {
		query += ` AND name = ? AND business_id = ? AND vat_number = ? AND vat_registered = ?
		 AND vat_period = ? AND fy_start_month = ? AND address = ? AND email = ? AND iban = ? AND bank_name = ?
		 AND book_start_date = ? AND vat_start_date = ? AND vat_end_date = ?
		 AND bic = ? AND einvoice_address = ? AND einvoice_operator = ?
		 AND payment_reference_base = ? AND default_payment_terms_days = ? AND late_interest_margin_bp = ?
		 AND vat_payment_beneficiary = ? AND vat_payment_iban = ? AND vat_payment_reference = ? AND vat_payment_source = ?`
		expectedVAT := 0
		if expected.VATRegistered {
			expectedVAT = 1
		}
		args = append(args, expected.Name, expected.BusinessID, expected.VATNumber, expectedVAT,
			expected.VATPeriod, expected.FYStartMonth, expected.Address, expected.Email, expected.IBAN, expected.BankName,
			expected.BookStartDate, expected.VATStartDate, expected.VATEndDate, expected.BIC, expected.EInvoiceAddress, expected.EInvoiceOperator,
			expected.PaymentReferenceBase, expected.DefaultPaymentTermsDays, expected.LateInterestMarginBP,
			expected.VATPayment.Beneficiary, expected.VATPayment.IBAN, expected.VATPayment.Reference, expected.VATPayment.Source)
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
			vat_date, supply_date, vat_scenario, price_basis,
			total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at, payment_terms_days, payment_reference_override
		) VALUES (NULL, ?, ?, ?, ?, 'draft', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)`,
		norm.ContactID, norm.CustomerName, norm.Date, norm.DueDate, norm.Notes, norm.coarseTreatment, norm.vatScopeReason,
		norm.VATDate, norm.SupplyDate, norm.VATTreatment, norm.PriceBasis,
		netSum, vatSum, grossSum, now, norm.PaymentTermsDays, norm.PaymentReference,
	)
	if err != nil {
		return 0, fmt.Errorf("insert sales draft: %w", err)
	}
	invID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("sales draft last insert id: %w", err)
	}

	if err := insertSalesLines(ctx, tx, invID, lines); err != nil {
		return 0, err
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
		     vat_date = ?, supply_date = ?, vat_scenario = ?, price_basis = ?,
		     total_net_cents = ?, total_vat_cents = ?, total_gross_cents = ?, payment_terms_days = ?, payment_reference_override = ?
		 WHERE id = ?`,
		norm.ContactID, norm.CustomerName, norm.Date, norm.DueDate, norm.Notes, norm.coarseTreatment, norm.vatScopeReason,
		norm.VATDate, norm.SupplyDate, norm.VATTreatment, norm.PriceBasis,
		netSum, vatSum, grossSum, norm.PaymentTermsDays, norm.PaymentReference, id,
	); err != nil {
		return fmt.Errorf("update sales draft: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sales_invoice_lines WHERE invoice_id = ?`, id); err != nil {
		return fmt.Errorf("clear sales lines: %w", err)
	}
	if err := insertSalesLines(ctx, tx, id, lines); err != nil {
		return err
	}

	if err := ledger.WriteAudit(ctx, tx, userID, "sales_draft_updated", "sales_invoices", &id, norm.CustomerName); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update sales draft: %w", err)
	}
	return nil
}

// FinaliseSalesInvoice issues a draft: it validates the legally required
// seller, buyer, date, line and VAT data for the scenario (missing data
// returns an *IssueValidationError and consumes no number), assigns a
// gap-free YYYY-NNNN number, posts Dr 1700 (gross), Cr 4000/4010/4020 (net),
// Cr 2960 (VAT if > 0), and freezes the issued snapshot and rendered copy.
// Status becomes 'sent' (issued); delivery is recorded separately.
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

	if detail.Legacy() {
		return "", ErrDraftNeedsReview
	}
	comp, err := LoadCompanyProfile(ctx, tx)
	if err != nil {
		return "", err
	}

	invDate, err := time.Parse("2006-01-02", detail.Date)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ledger.ErrInvalidDate, detail.Date)
	}
	if comp.salesVATScopeReason(detail.VATDate) != detail.VATScopeReason {
		return "", fmt.Errorf("%w: VAT liability changed; review and save the draft again", ErrCompanyChanged)
	}
	if err = validateSalesDraft(ctx, tx, detail); err != nil {
		return "", err
	}
	if comp.IBAN != "" {
		if comp.IBAN, err = payment.NormalizeIBAN(comp.IBAN); err != nil {
			return "", fmt.Errorf("company payment details: %w", err)
		}
	}
	invNumber, err := AllocateSalesInvoiceNumber(ctx, tx, invDate.Year())
	if err != nil {
		return "", err
	}
	issuedAt := time.Now().UTC().Format(time.RFC3339)
	snap := buildInvoiceSnapshot(detail, comp, detail.Contact, invNumber, issuedAt)
	if err = validateSnapshot(snap, false); err != nil {
		return "", err
	}
	ref, err := assignPaymentReference(ctx, tx, comp.PaymentReferenceBase, detail.PaymentReferenceOverride, &id, nil)
	if err != nil {
		return "", err
	}
	pay := invoicePayment(ref, comp, detail.SalesInvoice)
	snap.Payment = &pay

	postings, events, err := salesPostings(ctx, tx, detail, invNumber)
	if err != nil {
		return "", err
	}

	srcID := id
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        detail.Date,
		Description: fmt.Sprintf("Sales invoice %s — %s", invNumber, detail.CustomerName),
		SourceType:  "sales_invoice",
		SourceID:    &srcID,
		CreatedBy:   userID,
		Lines:       postings,
		TaxEvents:   events,
	})
	if err != nil {
		return "", err
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE sales_invoices SET number = ?, status = 'sent', journal_entry_id = ?, issued_at = ? WHERE id = ?`,
		invNumber, entryID, issuedAt, id,
	); err != nil {
		return "", fmt.Errorf("update finalised sales invoice: %w", err)
	}
	if _, err := freezeDocument(ctx, tx, snap, id, userID, false); err != nil {
		return "", err
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "sales_invoice_finalised", "sales_invoices", &id, invNumber); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit finalise sales: %w", err)
	}
	return invNumber, nil
}

// MarkSalesInvoicePaid posts Dr 1910 / Cr 1700 for the whole outstanding
// amount, inserts a payments row, and sets status='paid'. Use
// RecordManualPayment for a partial amount.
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
	amount := detail.OutstandingGrossCents()
	if amount <= 0 {
		return 0, fmt.Errorf("%w: nothing is outstanding after credit notes and payments", ErrInvalidStatusTransition)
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
			{AccountID: acc1910.ID, DebitCents: amount, Description: detail.Number},
			{AccountID: acc1700.ID, CreditCents: amount, Description: detail.Number},
		},
	})
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO payments (kind, invoice_id, date, amount_cents, bank_txn_id, journal_entry_id, created_at, created_by)
		 VALUES ('sales', ?, ?, ?, ?, ?, ?, ?)`,
		id, strings.TrimSpace(payDate), amount, bankTxnID, entryID, now, userID,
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

// CreditSalesInvoice issues a full commercial credit note for the invoice,
// dated creditDate (empty: today) with the same tax point, and returns the
// credit note's journal entry ID. See IssueCreditNote for partial credits.
func CreditSalesInvoice(ctx context.Context, db *sql.DB, id int64, creditDate string, userID *int64, reason string) (int64, error) {
	note, err := IssueCreditNote(ctx, db, id, CreditNoteInput{Date: creditDate, Reason: reason, Scope: CreditScopeFull}, userID)
	if err != nil {
		return 0, err
	}
	return note.JournalEntryID, nil
}

// GetSalesInvoice loads a sales invoice, its lines, VAT rate breakdown, and optional linked contact.
func GetSalesInvoice(ctx context.Context, q ledger.Querier, id int64) (SalesInvoiceDetail, error) {
	return getSalesInvoiceInTx(ctx, q, id)
}

// ListSalesInvoices lists sales invoices ordered newest first, optionally filtered by status.
func ListSalesInvoices(ctx context.Context, q ledger.Querier, statusFilter string) ([]SalesInvoice, error) {
	query := `SELECT ` + salesInvoiceColumns + ` FROM sales_invoices`
	var args []any
	switch statusFilter {
	case "draft", "sent", "paid", "credited":
		query += ` WHERE status = ?`
		args = append(args, statusFilter)
	case "partially_credited":
		query += ` WHERE status = 'sent' AND credit_status = 'partial'`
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
		if scanErr := scanSalesInvoice(rows.Scan, &inv); scanErr != nil {
			return nil, fmt.Errorf("scan sales invoice: %w", scanErr)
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
	err := scanSalesInvoice(q.QueryRowContext(ctx, `SELECT `+salesInvoiceColumns+` FROM sales_invoices WHERE id = ?`, id).Scan, &d.SalesInvoice)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SalesInvoiceDetail{}, ErrSalesInvoiceNotFound
		}
		return SalesInvoiceDetail{}, fmt.Errorf("get sales invoice %d: %w", id, err)
	}
	if d.ContactID != nil {
		if c, cErr := GetContact(ctx, q, *d.ContactID); cErr == nil {
			d.Contact = &c
		}
	}

	rows, err := q.QueryContext(
		ctx,
		`SELECT id, invoice_id, description, qty_milli, unit_price_cents, vat_rate_bp, vat_code, exempt_grounds,
		        net_cents, vat_cents, gross_cents, COALESCE(account_id, 0), unit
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
			&l.VATRateBP, &l.VATCode, &l.ExemptGrounds, &l.NetCents, &l.VATCents, &l.GrossCents, &l.AccountID, &l.Unit,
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

func insertSalesLines(ctx context.Context, tx *sql.Tx, invID int64, lines []SalesLine) error {
	for _, l := range lines {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO sales_invoice_lines (
				invoice_id, description, qty_milli, unit_price_cents, vat_rate_bp, vat_code, exempt_grounds,
				net_cents, vat_cents, gross_cents, account_id, unit
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			invID, l.Description, l.QtyMilli, l.UnitPriceCents, l.VATRateBP, l.VATCode, l.ExemptGrounds,
			l.NetCents, l.VATCents, l.GrossCents, l.AccountID, l.Unit,
		); err != nil {
			return fmt.Errorf("insert sales line: %w", err)
		}
	}
	return nil
}

// Recheck the saved facts under the issuing transaction, without replacing
// the stored split or changing the line IDs that the tax events reference.
func validateSalesDraft(ctx context.Context, tx *sql.Tx, d SalesInvoiceDetail) error {
	in := SalesInvoiceInput{
		ContactID: d.ContactID, CustomerName: d.CustomerName, Date: d.Date, DueDate: d.DueDate,
		VATDate: d.VATDate, SupplyDate: d.SupplyDate, VATTreatment: d.VATScenario, PriceBasis: d.PriceBasis,
		ExpectedGrossCents: &d.TotalGrossCents, ExpectedVATCents: &d.TotalVATCents,
	}
	for _, l := range d.Lines {
		code := l.VATCode
		if code == tax.CodeNotVATLiable {
			code = tax.TreatmentDomestic
		}
		in.Lines = append(in.Lines, SalesLineInput{
			Description: l.Description, AccountID: l.AccountID, Unit: l.Unit, QtyMilli: l.QtyMilli, UnitPriceCents: l.UnitPriceCents,
			VATRateBP: l.VATRateBP, VATCode: string(code), ExemptGrounds: l.ExemptGrounds,
		})
	}
	norm, lines, net, _, _, err := prepareSalesInvoice(ctx, tx, in)
	if err != nil {
		return err
	}
	if net != d.TotalNetCents || norm.coarseTreatment != d.VATTreatment {
		return ErrGrossNetMismatch
	}
	for i, l := range lines {
		l.ID, l.InvoiceID = d.Lines[i].ID, d.ID
		if d.Lines[i].AccountID == 0 {
			l.AccountID = 0 // Draft saved before explicit line account mappings existed.
		}
		if l != d.Lines[i] {
			return fmt.Errorf("%w: stored sales line %d", ErrGrossNetMismatch, l.ID)
		}
	}
	return nil
}

// salesPostings builds Dr 1700 (gross), Cr income per line code (net) and
// Cr 2960 (VAT), plus one signed output tax event per stored line.
func salesPostings(ctx context.Context, tx *sql.Tx, detail SalesInvoiceDetail, invNumber string) ([]ledger.PostingInput, []ledger.TaxEventInput, error) {
	acc1700, err := ledger.RequirePostingAccount(ctx, tx, "1700")
	if err != nil {
		return nil, nil, err
	}
	credits := map[int64]int64{}
	var vatTotal int64
	events := make([]ledger.TaxEventInput, 0, len(detail.Lines))
	for _, l := range detail.Lines {
		acc, accErr := salesLineAccount(ctx, tx, l.AccountID, l.VATCode)
		if accErr != nil {
			return nil, nil, accErr
		}
		credits[acc.ID] += l.NetCents
		vatTotal += l.VATCents
		events = append(events, ledger.TaxEventInput{
			SourceType: ledger.TaxSourceSalesInvoice, SourceID: detail.ID, LineID: l.ID,
			Role: ledger.TaxRoleOutput, Treatment: string(l.VATCode), Jurisdiction: l.VATCode.Jurisdiction(),
			RateBP: l.VATRateBP, TaxDate: detail.VATDate,
			BaseCents: l.NetCents, VATCents: l.VATCents,
		})
	}
	postings := []ledger.PostingInput{{
		AccountID:   acc1700.ID,
		DebitCents:  detail.TotalGrossCents,
		Description: invNumber + " " + detail.CustomerName,
	}}
	for _, id := range sortedAccountIDs(credits) {
		if credits[id] <= 0 {
			continue
		}
		postings = append(postings, ledger.PostingInput{AccountID: id, CreditCents: credits[id], Description: invNumber})
	}
	if vatTotal > 0 {
		acc2960, accErr := ledger.RequirePostingAccount(ctx, tx, "2960")
		if accErr != nil {
			return nil, nil, accErr
		}
		postings = append(postings, ledger.PostingInput{AccountID: acc2960.ID, CreditCents: vatTotal, Description: invNumber})
	}
	return postings, events, nil
}

func sortedAccountIDs(amounts map[int64]int64) []int64 {
	ids := make([]int64, 0, len(amounts))
	for id := range amounts {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func salesLineAccount(ctx context.Context, q ledger.Querier, id int64, code tax.VATCode) (ledger.Account, error) {
	var acc ledger.Account
	var err error
	if id == 0 {
		acc, err = ledger.GetAccountByCode(ctx, q, salesAccountCode(code))
	} else {
		acc, err = ledger.GetAccountByID(ctx, q, id)
	}
	if err != nil {
		return ledger.Account{}, err
	}
	return acc, ledger.CheckSalesAccount(acc)
}

func prepareSalesInvoice(ctx context.Context, tx *sql.Tx, in SalesInvoiceInput) (SalesInvoiceInput, []SalesLine, int64, int64, int64, error) {
	fail := func(err error) (SalesInvoiceInput, []SalesLine, int64, int64, int64, error) {
		return SalesInvoiceInput{}, nil, 0, 0, 0, err
	}
	in.Date = strings.TrimSpace(in.Date)
	in.DueDate = strings.TrimSpace(in.DueDate)
	in.CustomerName = strings.TrimSpace(in.CustomerName)
	in.Notes = strings.TrimSpace(in.Notes)
	in.VATTreatment = strings.TrimSpace(in.VATTreatment)
	in.ExemptGrounds = strings.TrimSpace(in.ExemptGrounds)
	in.SupplyDate = strings.TrimSpace(in.SupplyDate)
	if in.SupplyDate != "" && !validDate(in.SupplyDate) {
		return fail(fmt.Errorf("%w: invalid supply date", ErrInvalidSalesInvoice))
	}
	if in.VATTreatment == "" {
		in.VATTreatment = tax.TreatmentDomestic
	}
	if err := tax.CheckTreatment(false, in.VATTreatment); err != nil {
		return fail(err)
	}
	basis, err := normalizePriceBasis(in.PriceBasis)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrInvalidSalesInvoice, err))
	}
	in.PriceBasis = basis

	invDate, err := time.Parse(time.DateOnly, in.Date)
	if err != nil {
		return fail(ledger.ErrInvalidDate)
	}
	var customer *Contact
	if in.ContactID != nil && *in.ContactID > 0 {
		c, cErr := GetContact(ctx, tx, *in.ContactID)
		if cErr != nil {
			return fail(cErr)
		}
		if c.Type != "customer" {
			return fail(fmt.Errorf("%w: contact is not a customer", ErrInvalidSalesInvoice))
		}
		customer = &c
		if in.CustomerName == "" {
			in.CustomerName = c.Name
		}
	} else {
		in.ContactID = nil
	}
	if in.CustomerName == "" {
		return fail(fmt.Errorf("%w: customer name is required", ErrInvalidSalesInvoice))
	}
	if len(in.Lines) == 0 {
		return fail(fmt.Errorf("%w: at least one line is required", ErrInvalidSalesInvoice))
	}

	comp, err := LoadCompanyProfile(ctx, tx)
	if err != nil {
		return fail(err)
	}
	if err = resolveSalesPayment(&in, comp, invDate); err != nil {
		return fail(err)
	}
	if in.VATDate, err = resolveVATDate(comp.Calendar(), in.Date, in.VATDate); err != nil {
		return fail(err)
	}
	taxDate, _ := time.Parse(time.DateOnly, in.VATDate)
	in.vatScopeReason = comp.salesVATScopeReason(in.VATDate)

	var lines []SalesLine
	var codes []tax.VATCode
	var netSum, vatSum, grossSum int64
	for _, li := range in.Lines {
		if li.ProductID != 0 {
			d, dErr := ProductLineDefaults(ctx, tx, li.ProductID, false, taxDate)
			if dErr != nil {
				return fail(dErr)
			}
			li.Description, li.Unit, li.AccountID = d.Description, d.Unit, d.AccountID
			li.VATCode, li.VATRateBP, li.UnitPriceCents = d.VATCode, d.VATRateBP, d.UnitPriceCents
			if in.PriceBasis == PriceBasisGross && in.vatScopeReason == "" {
				_, _, li.UnitPriceCents, err = CalcLine(1000, d.UnitPriceCents, d.VATRateBP)
				if err != nil {
					return fail(err)
				}
			}
		}
		desc := strings.TrimSpace(li.Description)
		if desc == "" || li.QtyMilli <= 0 || li.UnitPriceCents < 0 {
			return fail(fmt.Errorf("%w: invalid line item", ErrInvalidSalesInvoice))
		}
		requested := tax.VATCode(strings.TrimSpace(li.VATCode))
		if requested == "" {
			requested = tax.VATCode(in.VATTreatment)
		}
		if requested == tax.CodeEUGoods || requested == tax.CodeEUServices {
			if customer == nil || strings.TrimSpace(customer.VATNumber) == "" {
				return fail(ErrEUCustomerVATNumberRequired)
			}
		}
		var resolved tax.LineVAT
		if in.vatScopeReason != "" && (requested.IsDomesticRated() || requested == tax.TreatmentDomestic) {
			if lineErr := tax.CheckLine(false, in.VATTreatment, li.VATCode); lineErr != nil {
				return fail(lineErr)
			}
			if _, rateErr := tax.FamilyForBP(li.VATRateBP, taxDate); rateErr != nil {
				return fail(rateErr)
			}
			resolved = tax.LineVAT{Code: tax.CodeNotVATLiable}
		} else {
			resolved, err = tax.ResolveLine(false, in.VATTreatment, li.VATCode, li.VATRateBP, taxDate)
			if err != nil {
				return fail(err)
			}
			if in.vatScopeReason != "" && resolved.Code != tax.CodeExempt && resolved.Code != tax.CodeOutOfScope {
				return fail(fmt.Errorf("%w: %s outside VAT liability on %s requires accountant review", ErrInvalidVATDate, resolved.Code, in.VATDate))
			}
		}
		grounds, groundsErr := tax.ResolveExemptGrounds(resolved.Code, false, li.ExemptGrounds, in.ExemptGrounds)
		if groundsErr != nil {
			return fail(groundsErr)
		}
		net, vat, gross, calcErr := calcLineBasis(in.PriceBasis, li.QtyMilli, li.UnitPriceCents, resolved.RateBP)
		if calcErr != nil {
			return fail(calcErr)
		}
		acc, accErr := salesLineAccount(ctx, tx, li.AccountID, resolved.Code)
		if accErr != nil {
			return fail(accErr)
		}
		lines = append(lines, SalesLine{
			Description:    desc,
			AccountID:      acc.ID,
			Unit:           strings.TrimSpace(li.Unit),
			QtyMilli:       li.QtyMilli,
			UnitPriceCents: li.UnitPriceCents,
			VATRateBP:      resolved.RateBP,
			VATCode:        resolved.Code,
			ExemptGrounds:  grounds,
			NetCents:       net,
			VATCents:       vat,
			GrossCents:     gross,
		})
		codes = append(codes, resolved.Code)
		if netSum, err = addCents(netSum, net); err != nil {
			return fail(err)
		}
		if vatSum, err = addCents(vatSum, vat); err != nil {
			return fail(err)
		}
		if grossSum, err = addCents(grossSum, gross); err != nil {
			return fail(err)
		}
	}
	if err := checkExpectedTotals(in.ExpectedGrossCents, in.ExpectedVATCents, grossSum, vatSum); err != nil {
		return fail(err)
	}
	required := map[string]bool{"1700": true, "2960": vatSum > 0}
	for code, used := range required {
		if used {
			if _, accErr := ledger.RequirePostingAccount(ctx, tx, code); accErr != nil {
				return fail(accErr)
			}
		}
	}
	in.coarseTreatment = tax.CoarseSalesTreatment(codes)
	return in, lines, netSum, vatSum, grossSum, nil
}
