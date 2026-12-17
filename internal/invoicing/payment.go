package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var (
	ErrPaymentSettings      = errors.New("invalid company payment settings")
	ErrPaymentTerms         = errors.New("use either a due date or payment terms of 0-365 days")
	ErrPaymentReferenceUsed = errors.New("payment reference already assigned to an issued document")
)

func normalizeCompanyPayment(p *CompanyProfile) error {
	p.PaymentReferenceBase = strings.TrimSpace(p.PaymentReferenceBase)
	if _, err := payment.DomesticReference(p.PaymentReferenceBase + "100"); err != nil ||
		len(p.PaymentReferenceBase) < 1 || len(p.PaymentReferenceBase) > 8 {
		return fmt.Errorf("%w: reference base must contain 1-8 digits", ErrPaymentSettings)
	}
	if p.DefaultPaymentTermsDays < 0 || p.DefaultPaymentTermsDays > 365 ||
		(p.LateInterestMarginBP != 700 && p.LateInterestMarginBP != 800) {
		return ErrPaymentSettings
	}
	p.IBAN, p.BIC = strings.TrimSpace(p.IBAN), strings.TrimSpace(p.BIC)
	p.EInvoiceAddress, p.EInvoiceOperator = strings.TrimSpace(p.EInvoiceAddress), strings.TrimSpace(p.EInvoiceOperator)
	if len(p.EInvoiceAddress) > 100 || len(p.EInvoiceOperator) > 100 {
		return fmt.Errorf("%w: e-invoice address or operator too long", ErrPaymentSettings)
	}
	var err error
	if p.IBAN != "" {
		if p.IBAN, err = payment.NormalizeIBAN(p.IBAN); err != nil {
			return err
		}
	}
	if p.BIC != "" {
		if p.BIC, err = payment.NormalizeBIC(p.BIC); err != nil {
			return err
		}
	}
	p.VATPayment, err = p.VATPayment.Normalize()
	return err
}

func resolveSalesPayment(in *SalesInvoiceInput, comp CompanyProfile, date time.Time) error {
	in.PaymentReference = strings.TrimSpace(in.PaymentReference)
	if in.PaymentReference != "" {
		ref, err := payment.NormalizeReference(in.PaymentReference)
		if err != nil {
			return err
		}
		in.PaymentReference = ref
	}
	if in.DueDate != "" {
		if in.PaymentTermsDays != nil || !validDate(in.DueDate) || in.DueDate < in.Date {
			return ErrPaymentTerms
		}
		return nil
	}
	days := comp.DefaultPaymentTermsDays
	if in.PaymentTermsDays != nil {
		days = *in.PaymentTermsDays
	}
	if days < 0 || days > 365 {
		return ErrPaymentTerms
	}
	in.PaymentTermsDays = &days
	in.DueDate = date.AddDate(0, 0, days).Format(time.DateOnly)
	if !validDate(in.DueDate) {
		return ErrPaymentTerms
	}
	return nil
}

// DocumentPayment contains immutable, document-specific reference and interest facts.
type DocumentPayment struct {
	Reference        string `json:"reference"`
	RFReference      string `json:"rf_reference"`
	VirtualBarcode   string `json:"virtual_barcode,omitempty"`
	InterestStarts   string `json:"interest_starts,omitempty"`
	InterestMarginBP int    `json:"interest_margin_bp,omitempty"`
	InterestRateBP   *int   `json:"interest_rate_bp,omitempty"`
}

func invoicePayment(p DocumentPayment, c CompanyProfile, inv SalesInvoice) DocumentPayment {
	p.VirtualBarcode = payment.VirtualBarcode(c.IBAN, p.Reference, inv.DueDate, inv.TotalGrossCents)
	due, _ := time.Parse(time.DateOnly, inv.DueDate)
	p.InterestStarts = due.AddDate(0, 0, 1).Format(time.DateOnly)
	p.InterestMarginBP = c.LateInterestMarginBP
	if bp, ok := tax.InterestReferenceRateBP(inv.Date); ok {
		rate := bp + c.LateInterestMarginBP
		p.InterestRateBP = &rate
	}
	return p
}

// assignPaymentReference reserves both domestic and RF forms in one registry.
// An explicit reference never silently changes; generated numbers skip reserved values.
func assignPaymentReference(ctx context.Context, tx *sql.Tx, base, override string, invoiceID, creditID *int64) (DocumentPayment, error) {
	for {
		ref := override
		var err error
		if ref == "" {
			var seq int64
			if err = tx.QueryRowContext(ctx, `INSERT INTO sequences (key, last_val) VALUES ('sales_payment_reference', 1)
				ON CONFLICT(key) DO UPDATE SET last_val = last_val + 1 RETURNING last_val`).Scan(&seq); err != nil {
				return DocumentPayment{}, fmt.Errorf("allocate payment reference sequence: %w", err)
			}
			ref, err = payment.DomesticReference(fmt.Sprintf("%s%03d", base, seq))
		} else {
			ref, err = payment.NormalizeReference(ref)
		}
		if err != nil {
			return DocumentPayment{}, fmt.Errorf("assign payment reference: %w", err)
		}
		var domesticKey any
		rf := ref
		if !strings.HasPrefix(ref, "RF") {
			domesticKey = payment.ReferenceKey(ref)
			if rf, err = payment.RFReference(ref); err != nil {
				return DocumentPayment{}, err
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO sales_payment_references (invoice_id, credit_note_id, reference, rf_reference, domestic_key, rf_key)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(domestic_key) DO NOTHING ON CONFLICT(rf_key) DO NOTHING`,
			invoiceID, creditID, ref, rf, domesticKey, payment.ReferenceKey(rf))
		if err != nil {
			return DocumentPayment{}, fmt.Errorf("reserve payment reference: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return DocumentPayment{}, fmt.Errorf("check payment reference reservation: %w", err)
		}
		if count == 1 {
			return DocumentPayment{Reference: ref, RFReference: rf}, nil
		}
		if override != "" {
			return DocumentPayment{}, ErrPaymentReferenceUsed
		}
	}
}

// FindSalesPaymentReference resolves a bank reference. A claimed reference
// with invoice ID zero belongs to a credit note, not a receivable.
func FindSalesPaymentReference(ctx context.Context, q ledger.Querier, reference string) (id int64, claimed bool, err error) {
	key := payment.ReferenceKey(reference)
	if key == "" {
		return 0, false, nil
	}
	err = q.QueryRowContext(ctx, `SELECT COALESCE(invoice_id, 0) FROM sales_payment_references WHERE domestic_key = ? OR rf_key = ?`, key, key).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("look up payment reference: %w", err)
	default:
		return id, true, nil
	}
}
