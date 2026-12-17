package payment

import (
	"errors"
	"fmt"
	"strings"
)

// AuthorityDetails are separate from the seller's bank details and invoice references.
type AuthorityDetails struct {
	Beneficiary string `json:"beneficiary"`
	IBAN        string `json:"iban"`
	Reference   string `json:"reference"`
	Source      string `json:"source"`
}

var ErrAuthorityDetails = errors.New("VAT payment details require a beneficiary, IBAN, taxpayer reference and MyTax source")

// Normalize validates manually verified details; an entirely empty set disables instructions.
func (d AuthorityDetails) Normalize() (AuthorityDetails, error) {
	d.Beneficiary, d.IBAN = strings.TrimSpace(d.Beneficiary), strings.TrimSpace(d.IBAN)
	d.Reference, d.Source = strings.TrimSpace(d.Reference), strings.TrimSpace(d.Source)
	if d == (AuthorityDetails{}) {
		return d, nil
	}
	if d.Beneficiary == "" || d.IBAN == "" || d.Reference == "" || d.Source == "" || len(d.Beneficiary) > 200 || len(d.Source) > 300 {
		return AuthorityDetails{}, ErrAuthorityDetails
	}
	var err error
	if d.IBAN, err = NormalizeIBAN(d.IBAN); err != nil {
		return AuthorityDetails{}, fmt.Errorf("%w: %w", ErrAuthorityDetails, err)
	}
	if d.Reference, err = NormalizeReference(d.Reference); err != nil {
		return AuthorityDetails{}, fmt.Errorf("%w: %w", ErrAuthorityDetails, err)
	}
	return d, nil
}
