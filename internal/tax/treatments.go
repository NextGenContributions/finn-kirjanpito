package tax

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// VATCode classifies one sales or purchase line. It is persisted on the line and
// on its tax events; the GL account is only a presentation of this fact.
type VATCode string

const (
	CodeDomesticStandard VATCode = "domestic_standard"
	CodeDomesticMiddle   VATCode = "domestic_middle"
	CodeDomesticReduced  VATCode = "domestic_reduced"
	// CodeZeroRatedExport is qualifying zero-rated turnover, e.g. goods exported outside the EU.
	CodeZeroRatedExport VATCode = "zero_rated_export"
	// CodeExempt requires a recognised grounds code on the line.
	CodeExempt     VATCode = "exempt"
	CodeOutOfScope VATCode = "out_of_scope"
	CodeEUGoods    VATCode = "eu_goods"
	CodeEUServices VATCode = "eu_services"
	// CodeNonEUServices is a B2B service sold to or bought from a business outside the EU.
	CodeNonEUServices VATCode = "non_eu_services"
	// CodeNotVATLiable is assigned by the system when the seller is outside VAT liability on the tax date.
	CodeNotVATLiable VATCode = "not_vat_liable"
)

// Jurisdictions stored on tax events.
const (
	JurisdictionFI    = "FI"
	JurisdictionEU    = "EU"
	JurisdictionNonEU = "non_EU"
)

// TreatmentDomestic is the document scenario that derives each line code from its rate.
const TreatmentDomestic = "domestic"

var (
	ErrInvalidVATDate = errors.New("invalid VAT date (tax point)")
	// ErrUnsupportedVATTreatment is returned for scenarios the application deliberately does not model yet.
	ErrUnsupportedVATTreatment = errors.New("VAT treatment not supported — handle with an accountant / manual adjustment")
	// ErrAmbiguousVATTreatment is returned for legacy generic treatments that do not say goods vs services or EU vs non-EU.
	ErrAmbiguousVATTreatment = errors.New("ambiguous VAT treatment")
	// ErrInvalidVATTreatment is returned for unknown treatment or line codes.
	ErrInvalidVATTreatment   = errors.New("invalid VAT treatment")
	ErrExemptGroundsRequired = errors.New("exempt lines require a recognised exemption grounds code")
	// ErrReverseChargeRateRequired is returned when a reverse-charge line has no Finnish rate to self-assess.
	ErrReverseChargeRateRequired = errors.New("reverse-charge lines need the Finnish VAT rate that applies to the purchase")
)

// CheckTaxDate checks the common tax point boundaries. Non-liable domestic
// purchases can still record supplier VAT as cost, but cannot claim input VAT.
func (c Calendar) CheckTaxDate(date string, requireLiability bool) error {
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return fmt.Errorf("%w: %q", ErrInvalidVATDate, date)
	}
	if date < c.BookStartDate {
		return fmt.Errorf("%w: %s is before the bookkeeping start %s", ErrInvalidVATDate, date, c.BookStartDate)
	}
	if date < VATHistoryStart {
		return fmt.Errorf("%w: %w", ErrInvalidVATDate, ErrTaxDateOutOfRange)
	}
	if requireLiability && !c.VATLiable(date) {
		return fmt.Errorf("%w: %s is outside the VAT liability period; consult an accountant", ErrInvalidVATDate, date)
	}
	return nil
}

// UnsupportedTreatments lists refused scenario values in display order.
func UnsupportedTreatments() []string {
	return []string{"construction_reverse_charge", "scrap_reverse_charge", "import_goods", "margin_scheme", "cash_basis", "advance_payment", "travel_agency"}
}

var ambiguousTreatments = map[string]string{
	"eu_b2b":         "choose eu_goods or eu_services",
	"reverse_charge": "choose eu_services, eu_goods or non_eu_services",
}

// SalesTreatments are the supported sales scenarios in display order.
func SalesTreatments() []string {
	return []string{TreatmentDomestic, string(CodeZeroRatedExport), string(CodeEUGoods), string(CodeEUServices), string(CodeNonEUServices), string(CodeExempt), string(CodeOutOfScope)}
}

// PurchaseTreatments are the supported purchase scenarios in display order.
func PurchaseTreatments() []string {
	return []string{TreatmentDomestic, string(CodeExempt), string(CodeOutOfScope), string(CodeEUGoods), string(CodeEUServices), string(CodeNonEUServices)}
}

// ExemptGrounds are the recognised exemption categories for both directions.
func ExemptGrounds() []string {
	return []string{"real_estate", "health_care", "social_welfare", "education", "financial", "insurance", "lottery", "copyright_performance"}
}

func PurchaseExemptGrounds() []string {
	return append(ExemptGrounds(), "supplier_not_registered")
}

// ValidExemptGrounds reports whether g is a recognised exemption category.
func ValidExemptGrounds(g string) bool {
	return slices.Contains(ExemptGrounds(), g)
}

// ResolveExemptGrounds applies a document default only to exempt lines.
func ResolveExemptGrounds(code VATCode, purchase bool, line, document string) (string, error) {
	if code != CodeExempt {
		return "", nil
	}
	g := strings.TrimSpace(line)
	if g == "" {
		g = strings.TrimSpace(document)
	}
	if ValidExemptGrounds(g) || (purchase && slices.Contains(PurchaseExemptGrounds(), g)) {
		return g, nil
	}
	return "", ErrExemptGroundsRequired
}

// CheckTreatment validates a document-level scenario for the given direction.
func CheckTreatment(purchase bool, treatment string) error {
	treatment = strings.TrimSpace(treatment)
	if slices.Contains(UnsupportedTreatments(), treatment) {
		return fmt.Errorf("%w: %s", ErrUnsupportedVATTreatment, treatment)
	}
	if hint, ok := ambiguousTreatments[treatment]; ok {
		return fmt.Errorf("%w %q: %s", ErrAmbiguousVATTreatment, treatment, hint)
	}
	list := SalesTreatments()
	if purchase {
		list = PurchaseTreatments()
	}
	if slices.Contains(list, treatment) {
		return nil
	}
	return fmt.Errorf("%w %q", ErrInvalidVATTreatment, treatment)
}

// LineVAT is a resolved line classification.
type LineVAT struct {
	Code   VATCode
	RateBP int
}

// ResolveLine resolves the line code and rate on the tax date. lineCode may be
// empty to derive it from the document treatment. Never discard supplier VAT
// by interpreting a rated purchase as exempt or outside the scope of VAT.
func ResolveLine(purchase bool, treatment, lineCode string, bp int, taxDate time.Time) (LineVAT, error) {
	if err := CheckLine(purchase, treatment, lineCode); err != nil {
		return LineVAT{}, err
	}
	code := strings.TrimSpace(lineCode)
	if code == "" {
		code = strings.TrimSpace(treatment)
	}
	family, err := FamilyForBP(bp, taxDate)
	if err != nil {
		return LineVAT{}, err
	}

	switch VATCode(code) {
	case CodeDomesticStandard, CodeDomesticMiddle, CodeDomesticReduced:
		want, err := VATRateFor(VATCode(code).Family(), taxDate)
		if err != nil {
			return LineVAT{}, err
		}
		if bp != 0 && bp != want {
			return LineVAT{}, fmt.Errorf("%w: %s is not the %s rate on %s (%s)", ErrUnsupportedVATRate, FormatRatePct(bp), VATCode(code).Family(), dateKey(taxDate), FormatRatePct(want))
		}
		return LineVAT{Code: VATCode(code), RateBP: want}, nil
	case "domestic":
		if bp == 0 && purchase {
			return LineVAT{}, fmt.Errorf("%w: 0 %% is not a domestic rate; choose exempt when the supplier charged no VAT", ErrUnsupportedVATRate)
		}
		if bp == 0 {
			return LineVAT{}, fmt.Errorf("%w: 0 %% is not a domestic rate; choose zero-rated export, exempt or out of scope", ErrUnsupportedVATRate)
		}
		return LineVAT{Code: domesticCode(family), RateBP: bp}, nil
	case CodeEUGoods, CodeEUServices, CodeNonEUServices:
		if !purchase {
			return LineVAT{Code: VATCode(code)}, nil
		}
		if bp == 0 {
			return LineVAT{}, ErrReverseChargeRateRequired
		}
		return LineVAT{Code: VATCode(code), RateBP: bp}, nil
	case CodeExempt, CodeOutOfScope, CodeZeroRatedExport:
		if purchase && bp != 0 {
			return LineVAT{}, fmt.Errorf("%w: %s purchases require 0 %% supplier VAT; use domestic and set the deductible share if VAT was charged", ErrUnsupportedVATRate, code)
		}
		return LineVAT{Code: VATCode(code)}, nil
	default:
		return LineVAT{}, fmt.Errorf("%w: %s", ErrInvalidVATTreatment, code)
	}
}

// CheckLine validates the scenario even when the line overrides it.
func CheckLine(purchase bool, treatment, lineCode string) error {
	if err := CheckTreatment(purchase, treatment); err != nil {
		return err
	}
	code := strings.TrimSpace(lineCode)
	if code == "" || VATCode(code).IsDomesticRated() {
		return nil
	}
	return CheckTreatment(purchase, code)
}

// LineCodes lists the per-line codes accepted for the given direction.
func LineCodes(purchase bool) []string {
	treatments := SalesTreatments()
	if purchase {
		treatments = PurchaseTreatments()
	}
	// Replace the document's generic domestic option with the three families.
	return append([]string{string(CodeDomesticStandard), string(CodeDomesticMiddle), string(CodeDomesticReduced)}, treatments[1:]...)
}

func domesticCode(f RateFamily) VATCode {
	switch f {
	case RateStandard:
		return CodeDomesticStandard
	case RateMiddle:
		return CodeDomesticMiddle
	default:
		return CodeDomesticReduced
	}
}

// Family returns the rate family of a domestic code.
func (c VATCode) Family() RateFamily {
	switch c {
	case CodeDomesticStandard:
		return RateStandard
	case CodeDomesticMiddle:
		return RateMiddle
	case CodeDomesticReduced:
		return RateReduced
	default:
		return RateZero
	}
}

// IsDomesticRated reports whether the code carries Finnish output or input VAT at a rate.
func (c VATCode) IsDomesticRated() bool { return c.Family() != RateZero }

// IsReverseCharge reports whether a purchase with this code is self-assessed by the buyer.
func (c VATCode) IsReverseCharge() bool {
	return c == CodeEUGoods || c == CodeEUServices || c == CodeNonEUServices
}

// Jurisdiction returns the tax-event jurisdiction of the code.
func (c VATCode) Jurisdiction() string {
	switch c {
	case CodeEUGoods, CodeEUServices:
		return JurisdictionEU
	case CodeZeroRatedExport, CodeNonEUServices:
		return JurisdictionNonEU
	default:
		return JurisdictionFI
	}
}

// CoarseSalesTreatment maps line codes onto the legacy sales_invoices.vat_treatment column.
func CoarseSalesTreatment(codes []VATCode) string {
	coarse := "exempt"
	for _, c := range codes {
		switch {
		case c == CodeEUGoods || c == CodeEUServices:
			return "eu_b2b"
		case c.IsDomesticRated() || c == CodeNotVATLiable:
			coarse = "domestic"
		}
	}
	return coarse
}

// CoarsePurchaseTreatment maps line codes onto the legacy purchase_invoices.vat_treatment column.
func CoarsePurchaseTreatment(codes []VATCode) string {
	coarse := "exempt"
	for _, c := range codes {
		switch {
		case c == CodeEUGoods || c == CodeEUServices:
			return "eu_b2b"
		case c == CodeNonEUServices:
			coarse = "reverse_charge"
		case (c.IsDomesticRated() || c == CodeNotVATLiable) && coarse == "exempt":
			coarse = "domestic"
		}
	}
	return coarse
}
