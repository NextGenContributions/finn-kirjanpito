// Package payment handles payment identifiers and copyable Finnish bank barcodes.
package payment

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

var (
	ErrReference = errors.New("invalid Finnish or RF payment reference")
	ErrIBAN      = errors.New("invalid IBAN")
	ErrBIC       = errors.New("invalid BIC (expected 8 or 11 characters)")
)

func compact(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return -1
		case r >= 'a' && r <= 'z':
			return r - ('a' - 'A')
		default:
			return r
		}
	}, s)
}

func digit(c byte) bool  { return c >= '0' && c <= '9' }
func letter(c byte) bool { return c >= 'A' && c <= 'Z' }

func decimal(s string) bool {
	for i := range len(s) {
		if !digit(s[i]) {
			return false
		}
	}
	return true
}

// DomesticReference appends the Finnish 7-3-1 check digit to a numeric stem.
func DomesticReference(stem string) (string, error) {
	if len(stem) < 3 || len(stem) > 19 || !decimal(stem) || strings.TrimLeft(stem, "0") == "" {
		return "", ErrReference
	}
	weights := [...]int{7, 3, 1}
	sum := 0
	for i := range len(stem) {
		sum += int(stem[len(stem)-1-i]-'0') * weights[i%len(weights)]
	}
	return stem + string(rune('0'+(10-sum%10)%10)), nil
}

func mod97(s string) (int, bool) {
	n := 0
	for i := range len(s) {
		c := s[i]
		switch {
		case digit(c):
			n = (n*10 + int(c-'0')) % 97
		case letter(c):
			n = (n*100 + int(c-'A') + 10) % 97
		default:
			return 0, false
		}
	}
	return n, true
}

// RFReference creates an ISO 11649 RF reference from a creditor identifier.
func RFReference(payload string) (string, error) {
	payload = compact(payload)
	if len(payload) < 1 || len(payload) > 21 {
		return "", ErrReference
	}
	n, ok := mod97(payload + "RF00")
	if !ok {
		return "", ErrReference
	}
	return fmt.Sprintf("RF%02d%s", 98-n, payload), nil
}

// NormalizeReference validates a reference and removes spacing without losing leading zeros.
func NormalizeReference(raw string) (string, error) {
	ref := compact(raw)
	if strings.HasPrefix(ref, "RF") {
		if len(ref) >= 5 {
			expected, err := RFReference(ref[4:])
			if err == nil && expected == ref {
				return ref, nil
			}
		}
	} else if len(ref) >= 4 {
		expected, err := DomesticReference(ref[:len(ref)-1])
		if err == nil && expected == ref {
			return ref, nil
		}
	}
	return "", ErrReference
}

// ReferenceKey accounts for leading zero padding in bank exports. It returns
// empty if the export does not contain a valid structured reference.
func ReferenceKey(raw string) string {
	ref := compact(raw)
	if len(ref) > 0 && len(ref) < 4 && decimal(ref) {
		ref = strings.Repeat("0", 4-len(ref)) + ref
	}
	ref, err := NormalizeReference(ref)
	if err != nil {
		return ""
	}
	if strings.HasPrefix(ref, "RF") {
		payload := strings.TrimLeft(ref[4:], "0")
		if payload == "" {
			payload = "0"
		}
		return ref[:4] + payload
	}
	return strings.TrimLeft(ref, "0")
}

// NormalizeIBAN verifies the checksum and IBAN field syntax (including the Finnish BBAN length).
func NormalizeIBAN(raw string) (string, error) {
	iban := compact(raw)
	if len(iban) < 15 || len(iban) > 34 || !letter(iban[0]) || !letter(iban[1]) ||
		!decimal(iban[2:4]) || iban[2:4] < "02" || iban[2:4] > "98" {
		return "", ErrIBAN
	}
	if strings.HasPrefix(iban, "FI") && (len(iban) != 18 || !decimal(iban[4:])) {
		return "", ErrIBAN
	}
	if remainder, ok := mod97(iban[4:] + iban[:4]); !ok || remainder != 1 {
		return "", ErrIBAN
	}
	return iban, nil
}

// NormalizeBIC validates the ISO 9362 field format, not directory membership.
func NormalizeBIC(raw string) (string, error) {
	bic := compact(raw)
	if len(bic) != 8 && len(bic) != 11 {
		return "", ErrBIC
	}
	for i := range len(bic) {
		if !letter(bic[i]) && (i < 6 || !digit(bic[i])) {
			return "", ErrBIC
		}
	}
	return bic, nil
}

// VirtualBarcode returns the 54-digit Finance Finland bank-barcode payload
// (version 4 domestic or 5 numeric RF), or empty if it is not representable.
func VirtualBarcode(iban, reference, dueDate string, cents int64) string {
	iban, err := NormalizeIBAN(iban)
	if err != nil || !strings.HasPrefix(iban, "FI") || cents <= 0 || cents > 99_999_999 {
		return ""
	}
	ref, err := NormalizeReference(reference)
	if err != nil {
		return ""
	}
	date, err := time.Parse(time.DateOnly, dueDate)
	if err != nil {
		return ""
	}
	if !strings.HasPrefix(ref, "RF") {
		return fmt.Sprintf("4%s%08d000%020s%s", iban[2:], cents, ref, date.Format("060102"))
	}
	if !decimal(ref[4:]) {
		return ""
	}
	return fmt.Sprintf("5%s%08d%s%021s%s", iban[2:], cents, ref[2:4], ref[4:], date.Format("060102"))
}
