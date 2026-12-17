package tax

import (
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// ResolveVATDefault resolves a suggested treatment and rate, not a stored line's tax facts.
func ResolveVATDefault(d ledger.VATDefault, purchase bool, date time.Time) (LineVAT, error) {
	if d.Treatment == "" {
		return LineVAT{}, nil
	}
	code := VATCode(d.Treatment)
	if d.Treatment == TreatmentDomestic {
		code = domesticCode(RateFamily(d.RateFamily))
	}
	var rate int
	if d.RateFamily != "" && (purchase || code.IsDomesticRated()) {
		var err error
		rate, err = VATRateFor(RateFamily(d.RateFamily), date)
		if err != nil {
			return LineVAT{}, err
		}
	}
	return ResolveLine(purchase, TreatmentDomestic, string(code), rate, date)
}
