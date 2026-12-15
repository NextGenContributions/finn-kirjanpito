// Package money provides exact integer-cent EUR parsing and bilingual formatting.
package money

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var (
	// ErrInvalidAmount indicates an unparseable or out-of-range monetary string.
	ErrInvalidAmount = errors.New("invalid monetary amount")
)

// ParseEUR parses a euro amount string into integer cents without using floating point.
// It accepts '.' or ',' as the decimal separator, optional leading '+'/'-'/'−',
// spaces as thousands separators, and at most 2 decimal places.
func ParseEUR(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, ErrInvalidAmount
	}

	neg := false
	switch {
	case strings.HasPrefix(s, "-"):
		neg = true
		s = s[1:]
	case strings.HasPrefix(s, "−"):
		neg = true
		s = strings.TrimPrefix(s, "−")
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	}

	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "€")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, ErrInvalidAmount
	}

	// Count decimal separators; reject ambiguous inputs containing more than one.
	sepIdx := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '.' || s[i] == ',' {
			if sepIdx != -1 {
				return 0, ErrInvalidAmount
			}
			sepIdx = i
		}
	}

	wholeRaw := s
	fracRaw := ""
	if sepIdx != -1 {
		wholeRaw = s[:sepIdx]
		fracRaw = s[sepIdx+1:]
	}

	wholeStr := stripGroupingSpaces(wholeRaw)
	if fracRaw != stripGroupingSpaces(fracRaw) {
		return 0, ErrInvalidAmount
	}
	if wholeStr == "" && fracRaw == "" {
		return 0, ErrInvalidAmount
	}
	if len(fracRaw) > 2 {
		return 0, ErrInvalidAmount
	}
	if !allASCII(wholeStr) || !allASCII(fracRaw) {
		return 0, ErrInvalidAmount
	}

	var whole int64
	if wholeStr != "" {
		var err error
		whole, err = strconv.ParseInt(wholeStr, 10, 64)
		if err != nil {
			return 0, ErrInvalidAmount
		}
	}

	var frac int64
	if fracRaw != "" {
		padded := fracRaw
		if len(padded) == 1 {
			padded += "0"
		}
		var err error
		frac, err = strconv.ParseInt(padded, 10, 64)
		if err != nil {
			return 0, ErrInvalidAmount
		}
	}

	if whole > (math.MaxInt64-frac)/100 {
		return 0, ErrInvalidAmount
	}
	cents := whole*100 + frac
	if neg {
		return -cents, nil
	}
	return cents, nil
}

// FormatEUR formats integer cents as a localized euro string (e.g. "1 234,56 €" for fi, "1,234.56 €" for en).
func FormatEUR(cents int64, lang string) string {
	return FormatAmount(cents, lang) + " €"
}

// FormatAmount formats integer cents without a currency symbol using the locale's separators.
func FormatAmount(cents int64, lang string) string {
	neg := cents < 0
	var abs uint64
	if neg {
		// Safe against math.MinInt64 overflow.
		abs = uint64(-(cents + 1)) + 1
	} else {
		abs = uint64(cents)
	}

	whole := abs / 100
	frac := abs % 100

	thousandsSep := ","
	decSep := "."
	if lang == "fi" {
		thousandsSep = " "
		decSep = ","
	}

	wholeStr := formatThousands(strconv.FormatUint(whole, 10), thousandsSep)
	if neg {
		return fmt.Sprintf("-%s%s%02d", wholeStr, decSep, frac)
	}
	return fmt.Sprintf("%s%s%02d", wholeStr, decSep, frac)
}

func formatThousands(digits, sep string) string {
	n := len(digits)
	if n <= 3 {
		return digits
	}
	var b strings.Builder
	rem := n % 3
	if rem > 0 {
		b.WriteString(digits[:rem])
	}
	for i := rem; i < n; i += 3 {
		if b.Len() > 0 {
			b.WriteString(sep)
		}
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

func stripGroupingSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case ' ', '\u00a0', '\u202f':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func allASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
