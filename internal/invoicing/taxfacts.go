package invoicing

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Price bases for line unit prices.
const (
	PriceBasisNet   = "net"
	PriceBasisGross = "gross"
)

var (
	// ErrInvalidVATDate indicates a tax point outside the allowed range.
	ErrInvalidVATDate = tax.ErrInvalidVATDate
	// ErrGrossNetMismatch indicates entered document totals do not match the computed lines.
	ErrGrossNetMismatch = errors.New("entered totals do not match the invoice lines")
	// ErrDraftNeedsReview indicates a draft saved before VAT classification existed.
	ErrDraftNeedsReview = errors.New("draft has no VAT classification; review and save it again before issuing")
)

func normalizePriceBasis(basis string) (string, error) {
	switch strings.TrimSpace(basis) {
	case "", PriceBasisNet:
		return PriceBasisNet, nil
	case PriceBasisGross:
		return PriceBasisGross, nil
	default:
		return "", fmt.Errorf("invalid price basis %q (net or gross)", basis)
	}
}

// resolveVATDate defaults the tax point to the document date and validates it.
// It may not precede the bookkeeping start, and an explicit tax point cannot move
// a document issued inside the VAT liability interval out of that interval.
func resolveVATDate(cal tax.Calendar, docDate, vatDate string) (string, error) {
	vatDate = strings.TrimSpace(vatDate)
	if vatDate == "" {
		vatDate = docDate
	}
	return vatDate, cal.CheckTaxDate(vatDate, cal.VATLiable(docDate))
}

func checkExpectedTotals(expectedGross, expectedVAT *int64, gross, vat int64) error {
	if expectedGross != nil && *expectedGross != gross {
		return fmt.Errorf("%w: lines total %d cents incl. VAT, entered %d", ErrGrossNetMismatch, gross, *expectedGross)
	}
	if expectedVAT != nil && *expectedVAT != vat {
		return fmt.Errorf("%w: lines carry %d cents VAT, entered %d", ErrGrossNetMismatch, vat, *expectedVAT)
	}
	return nil
}

// salesAccountCode maps a line code onto the existing income accounts. The GL
// account is presentation; the line code and tax event carry the tax fact.
func salesAccountCode(code tax.VATCode) string {
	switch {
	case code == tax.CodeNotVATLiable || code.IsDomesticRated():
		return "4000"
	case code == tax.CodeEUGoods || code == tax.CodeEUServices:
		return "4010"
	default:
		return "4020"
	}
}
