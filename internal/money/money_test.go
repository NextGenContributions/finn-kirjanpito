package money

import "testing"

func TestParseEUR(t *testing.T) {
	tests := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"0", 0, false},
		{"0.00", 0, false},
		{"0,00", 0, false},
		{"42", 4200, false},
		{"42.5", 4250, false},
		{"42,5", 4250, false},
		{"42.50", 4250, false},
		{"1 234,56", 123456, false},
		{"1\u00a0234,56 €", 123456, false},
		{"-12.34", -1234, false},
		{"−1 000,05", -100005, false},
		{"+9.99", 999, false},
		{".50", 50, false},
		{"", 0, true},
		{"abc", 0, true},
		{"12.345", 0, true},
		{"1,234.56", 0, true},
		{"12..34", 0, true},
		{"12,3 4", 0, true},
		{"9999999999999999999", 0, true},
	}

	for _, tc := range tests {
		got, err := ParseEUR(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseEUR(%q) = %d, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseEUR(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseEUR(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestFormatEUR(t *testing.T) {
	tests := []struct {
		cents int64
		lang  string
		want  string
	}{
		{0, "en", "0.00 €"},
		{0, "fi", "0,00 €"},
		{123456, "en", "1,234.56 €"},
		{123456, "fi", "1 234,56 €"},
		{-9905, "en", "-99.05 €"},
		{-1000000, "fi", "-10 000,00 €"},
		{5, "en", "0.05 €"},
	}

	for _, tc := range tests {
		got := FormatEUR(tc.cents, tc.lang)
		if got != tc.want {
			t.Errorf("FormatEUR(%d, %q) = %q, want %q", tc.cents, tc.lang, got, tc.want)
		}
	}
}
