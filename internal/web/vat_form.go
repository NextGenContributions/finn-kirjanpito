package web

import (
	"errors"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// vatChoices carries the VAT selection lists rendered by invoice forms.
type vatChoices struct {
	Treatments    []string
	Unsupported   []string
	LineCodes     []string
	ExemptGrounds []string
	AllRates      []tax.VATRateOption
}

func newVATChoices(purchase bool) vatChoices {
	c := vatChoices{
		Unsupported:   tax.UnsupportedTreatments(),
		LineCodes:     tax.LineCodes(purchase),
		ExemptGrounds: tax.ExemptGrounds(),
		AllRates:      tax.AllVATRates(),
	}
	if purchase {
		c.Treatments = tax.PurchaseTreatments()
		c.ExemptGrounds = tax.PurchaseExemptGrounds()
	} else {
		c.Treatments = tax.SalesTreatments()
	}
	return c
}

func formatVATRate(bp int, lang string) string {
	label := tax.FormatRatePct(bp)
	if lang == i18n.LangFI {
		label = strings.Replace(label, ".", ",", 1)
	}
	return label
}

func formatPctBP(bp int, lang string) string {
	return formatVATRate(bp, lang)
}

// vatCodeKey returns the label key of a line VAT code; legacy lines have no code.
func vatCodeKey(code tax.VATCode) string {
	if code == "" {
		return "vatcode.legacy"
	}
	return "vatcode." + string(code)
}

// printNoteKey returns the invoice legend required for a line code, or "".
func printNoteKey(code string) string {
	switch tax.VATCode(code) {
	case tax.CodeEUGoods, tax.CodeEUServices, tax.CodeZeroRatedExport, tax.CodeNonEUServices, tax.CodeExempt, tax.CodeOutOfScope:
		return "sales.print_note_" + code
	}
	return ""
}

// rateValidOn reports whether a rate option applies on the ISO date; invalid dates show all rates.
func rateValidOn(o tax.VATRateOption, date string) bool {
	if len(date) != len("2006-01-02") {
		return true
	}
	return (o.ValidFrom == "" || date >= o.ValidFrom) && (o.ValidTo == "" || date < o.ValidTo)
}

// vatFieldsView feeds the "vat_fields" partial.
type vatFieldsView struct {
	Lang          string
	Prefix        string
	Direction     string // "sales" or "purchases"
	VATTreatment  string
	VATDate       string
	PriceBasis    string
	ExemptGrounds string
	DeductiblePct string
	ReceiptTotal  string
	ReceiptVAT    string
	VAT           vatChoices
}

// rateSelectView feeds the "rate_options" partial.
type rateSelectView struct {
	Lang     string
	Selected int
	TaxDate  string
	Rates    []tax.VATRateOption
}

// lineCodeSelectView feeds the "line_code_options" partial.
type lineCodeSelectView struct {
	Lang          string
	Selected      string
	Codes         []string
	Grounds       string
	ExemptGrounds []string
}

// VATFields returns the partial view for the sales VAT fields.
func (v salesFormView) VATFields(prefix string) vatFieldsView {
	return vatFieldsView{Lang: v.Lang, Prefix: prefix, Direction: "sales", VATTreatment: v.VATTreatment,
		VATDate: v.VATDate, PriceBasis: v.PriceBasis, ExemptGrounds: v.ExemptGrounds,
		ReceiptTotal: v.ReceiptTotal, ReceiptVAT: v.ReceiptVAT, VAT: v.VAT}
}

// RateSelect returns the rate options for one sales line.
func (v salesFormView) RateSelect(bp int) rateSelectView {
	return rateSelectView{Lang: v.Lang, Selected: bp, TaxDate: v.TaxDate(), Rates: v.VAT.AllRates}
}

// LineCodeSelect returns the line VAT code options for one sales line.
func (v salesFormView) LineCodeSelect(code, grounds string) lineCodeSelectView {
	return lineCodeSelectView{Lang: v.Lang, Selected: code, Codes: v.VAT.LineCodes, Grounds: grounds, ExemptGrounds: v.VAT.ExemptGrounds}
}

// taxErrKey maps tax-fact domain errors to user-facing messages; "" means not a tax-fact error.
func taxErrKey(err error) string {
	switch {
	case errors.Is(err, tax.ErrUnsupportedVATTreatment):
		return "vat.err_unsupported_treatment"
	case errors.Is(err, tax.ErrAmbiguousVATTreatment):
		return "vat.err_ambiguous_treatment"
	case errors.Is(err, tax.ErrInvalidVATTreatment):
		return "vat.err_invalid_treatment"
	case errors.Is(err, tax.ErrExemptGroundsRequired):
		return "vat.err_exempt_grounds"
	case errors.Is(err, tax.ErrReverseChargeRateRequired):
		return "vat.err_rc_rate"
	case errors.Is(err, tax.ErrUnsupportedVATRate):
		return "vat.err_rate_for_date"
	case errors.Is(err, tax.ErrTaxDateOutOfRange), errors.Is(err, invoicing.ErrInvalidVATDate):
		return "vat.err_vat_date"
	case errors.Is(err, invoicing.ErrGrossNetMismatch):
		return "vat.err_gross_mismatch"
	case errors.Is(err, invoicing.ErrDraftNeedsReview):
		return "vat.err_draft_review"
	case errors.Is(err, ledger.ErrArchivedAccount):
		return "accounts.err_archived_use"
	case errors.Is(err, ledger.ErrAccountRole):
		return "accounts.err_role"
	case errors.Is(err, ledger.ErrVATClassification), errors.Is(err, ledger.ErrAlreadyClassified), errors.Is(err, ledger.ErrManagedVATPosting):
		return "vat.err_classification"
	}
	return ""
}

// parseOptionalEUR parses an optional euro amount; empty input returns nil.
func parseOptionalEUR(raw string) (*int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	v, err := money.ParseEUR(raw)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// parsePercentBP parses "50", "50,5" or "50.5" percent into basis points; empty returns nil.
func parsePercentBP(raw string) (*int, error) {
	raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "%"))
	if raw == "" {
		return nil, nil
	}
	cents, err := money.ParseEUR(raw)
	if err != nil {
		return nil, err
	}
	if cents < 0 || cents > 10000 {
		return nil, strconv.ErrRange
	}
	bp := int(cents)
	return &bp, nil
}
