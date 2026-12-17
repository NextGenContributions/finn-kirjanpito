package payment

import (
	"errors"
	"testing"
)

func TestPublishedReferenceCheckDigits(t *testing.T) {
	// Finance Finland, Forming a Finnish Reference Number (p. 2) and
	// Structure of the RF Creditor Reference (ISO 11649) (p. 2).
	if got, err := DomesticReference("123456"); err != nil || got != "1234561" {
		t.Fatalf("domestic reference = %q, %v", got, err)
	}
	for _, tt := range []struct{ stem, want string }{
		{"1234", "RF541234"},
		{"REF1234", "RF98REF1234"},
	} {
		if got, err := RFReference(tt.stem); err != nil || got != tt.want {
			t.Errorf("RFReference(%q) = %q, %v; want %q", tt.stem, got, err, tt.want)
		}
	}
	for _, tt := range []struct{ input, want string }{
		{"12 34561", "1234561"},
		{"00012 34561", "0001234561"},
		{"rf98 REF1\u00a0234", "RF98REF1234"},
	} {
		if got, err := NormalizeReference(tt.input); err != nil || got != tt.want {
			t.Errorf("NormalizeReference(%q) = %q, %v; want %q", tt.input, got, err, tt.want)
		}
	}
	for _, invalid := range []string{"0000", "1234562", "RF97 REF1 234", "RF54", "RF54-1234"} {
		if _, err := NormalizeReference(invalid); !errors.Is(err, ErrReference) {
			t.Errorf("reference %q: %v, want invalid reference", invalid, err)
		}
	}
}

func TestVirtualBarcodeFinanceFinlandFixtures(t *testing.T) {
	// Bank Bar Code Guide v5.3, §§13.1 (invoice 1) and 12 (numeric RF).
	for _, tt := range []struct {
		iban, ref, date, want string
		cents                 int64
	}{
		{"FI79 4405 2020 0360 82", "86851 62596 19897", "2010-06-12", "479440520200360820048831500000000868516259619897100612", 488315},
		{"FI58 1017 1000 0001 22", "RF06 5595 8224 3294 671", "2010-01-31", "558101710000001220004829906000000559582243294671100131", 48299},
		{"FI58 1017 1000 0001 22", "RF98 REF1 234", "2010-01-31", "", 48299},
		{"FI58 1017 1000 0001 22", "1234561", "2010-01-31", "", -48299},
		{"DE89 3704 0044 0532 0130 00", "1234561", "2010-01-31", "", 48299},
	} {
		if got := VirtualBarcode(tt.iban, tt.ref, tt.date, tt.cents); got != tt.want {
			t.Errorf("VirtualBarcode(%q, %q, %d) = %q; want %q", tt.iban, tt.ref, tt.cents, got, tt.want)
		}
	}
}
