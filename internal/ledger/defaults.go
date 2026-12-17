package ledger

import (
	"errors"
	"fmt"
	"slices"
)

// VATDefault stores a rate family, not a calendar-specific percentage.
type VATDefault struct {
	Treatment  string `json:"vat_treatment"`
	RateFamily string `json:"vat_rate_family"`
}

var ErrVATDefault = errors.New("invalid default VAT treatment or rate family")

func DefaultTreatments() []string {
	return []string{"domestic", "exempt", "out_of_scope", "zero_rated_export", "eu_goods", "eu_services", "non_eu_services"}
}

func DefaultRateFamilies() []string { return []string{"standard", "middle", "reduced"} }

// Validate checks whether this default can be used in the specified direction.
func (d VATDefault) Validate(sale, purchase bool) error {
	hasRate := slices.Contains(DefaultRateFamilies(), d.RateFamily)
	valid := false
	switch d.Treatment {
	case "domestic":
		valid = hasRate
	case "", "exempt", "out_of_scope":
		valid = d.RateFamily == ""
	case "zero_rated_export":
		valid = !purchase && sale && d.RateFamily == ""
	case "eu_goods", "eu_services", "non_eu_services":
		valid = (purchase && hasRate) || (!purchase && d.RateFamily == "")
	}
	if !valid {
		return fmt.Errorf("%w: %q / %q", ErrVATDefault, d.Treatment, d.RateFamily)
	}
	return nil
}
