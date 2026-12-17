// Package tax centralizes Finnish tax rates, thresholds, statutory holidays, and filing deadline math.
package tax

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// VATStandardBP is the Finnish standard VAT rate from 2024-09-01 (25.5% = 2550 basis points).
	VATStandardBP = 2550
	// VATReducedFoodBP is the Finnish middle VAT rate from 2026-01-01 (13.5% = 1350 bp).
	VATReducedFoodBP = 1350
	// VATReducedMediaBP is the Finnish lowest reduced VAT rate (10% = 1000 bp).
	VATReducedMediaBP = 1000
	// VATZeroBP is the 0% VAT rate (EU B2B reverse charge, exports, exempt).
	VATZeroBP = 0

	// CorpTaxRateBP is Finland's corporate income tax rate for tax years
	// 2014–2026 (20% = 2000 bp). Use CorpTaxRateFor for a specific tax year.
	CorpTaxRateBP = 2000

	// Thresholds in integer euro cents (2026 Finnish rules).
	VATRegistrationTurnoverCents int64 = 20_000_00  // €20,000 calendar-year turnover
	VATQuarterlyTurnoverCents    int64 = 100_000_00 // €100,000 turnover ceiling for quarterly VAT
	VATAnnualTurnoverCents       int64 = 30_000_00  // €30,000 turnover ceiling for annual VAT
	VATCashBasisTurnoverCents    int64 = 500_000_00 // €500,000 turnover ceiling for cash-basis VAT

	AuditBalanceSheetCents int64 = 100_000_00 // €100,000 balance sheet total
	AuditTurnoverCents     int64 = 200_000_00 // €200,000 turnover
	AuditMaxEmployees      int   = 3

	MicroBalanceSheetCents int64 = 450_000_00 // €450,000 balance sheet total
	MicroTurnoverCents     int64 = 900_000_00 // €900,000 turnover
	MicroMaxEmployees      int   = 10
)

// VATRateOption represents a selectable VAT rate in the UI. ValidFrom is inclusive and
// ValidTo exclusive; empty bounds are open within the supported history.
type VATRateOption struct {
	BasisPoints int        `json:"basis_points"`
	LabelPct    string     `json:"label_pct"`
	Family      RateFamily `json:"family"`
	ValidFrom   string     `json:"valid_from,omitempty"`
	ValidTo     string     `json:"valid_to,omitempty"`
}

// RateTable holds the authoritative Finnish tax rates and statutory thresholds as of a date.
type RateTable struct {
	AsOf                      string          `json:"as_of"`
	VATStandardBP             int             `json:"vat_standard_bp"`
	VATReducedFoodBP          int             `json:"vat_reduced_food_bp"`
	VATReducedMediaBP         int             `json:"vat_reduced_media_bp"`
	VATZeroBP                 int             `json:"vat_zero_bp"`
	CorpTaxRateBP             int             `json:"corp_tax_rate_bp"`
	VATRegistrationTurnover   int64           `json:"vat_registration_turnover_cents"`
	VATQuarterlyTurnoverLimit int64           `json:"vat_quarterly_turnover_limit_cents"`
	VATAnnualTurnoverLimit    int64           `json:"vat_annual_turnover_limit_cents"`
	VATCashBasisTurnoverLimit int64           `json:"vat_cash_basis_turnover_limit_cents"`
	AuditBalanceSheetLimit    int64           `json:"audit_balance_sheet_limit_cents"`
	AuditTurnoverLimit        int64           `json:"audit_turnover_limit_cents"`
	AuditMaxEmployees         int             `json:"audit_max_employees"`
	MicroBalanceSheetLimit    int64           `json:"micro_balance_sheet_limit_cents"`
	MicroTurnoverLimit        int64           `json:"micro_turnover_limit_cents"`
	MicroMaxEmployees         int             `json:"micro_max_employees"`
	Rates                     []VATRateOption `json:"rates"`
}

// RateFamily groups VAT rates that replace each other over time.
type RateFamily string

const (
	RateStandard RateFamily = "standard"
	RateMiddle   RateFamily = "middle"
	RateReduced  RateFamily = "reduced"
	RateZero     RateFamily = "zero"
)

// VATHistoryStart is the first tax date covered by the reviewed rate history
// (the 24 / 14 / 10 % rates took effect on 1 January 2013). Earlier tax points
// must be handled outside the application rather than priced at a later rate.
const VATHistoryStart = "2013-01-01"

var (
	// ErrUnsupportedVATRate indicates a basis-point value that is not a Finnish VAT rate on the tax date.
	ErrUnsupportedVATRate = errors.New("unsupported VAT rate for the tax date")
	// ErrTaxDateOutOfRange indicates a tax date before the reviewed rate history.
	ErrTaxDateOutOfRange = errors.New("tax date is before the supported VAT rate history (2013-01-01)")
)

type rateVersion struct {
	family   RateFamily
	bp       int
	from, to string // inclusive from, exclusive to; empty = open
}

// vatRateHistory is the versioned Finnish VAT rate table. Sources: Vero rate
// change guidance for 1 Sep 2024 (24 % -> 25.5 %) and 1 Jan 2026 (14 % -> 13.5 %).
// Which goods or services belong to a family is a separate, user-reviewed decision.
var vatRateHistory = []rateVersion{
	{RateStandard, 2400, VATHistoryStart, "2024-09-01"},
	{RateStandard, 2550, "2024-09-01", ""},
	{RateMiddle, 1400, VATHistoryStart, "2026-01-01"},
	{RateMiddle, 1350, "2026-01-01", ""},
	{RateReduced, 1000, VATHistoryStart, ""},
	{RateZero, 0, VATHistoryStart, ""},
}

func (v rateVersion) covers(date string) bool {
	return date >= v.from && (v.to == "" || date < v.to)
}

func dateKeyTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	return t
}

func dateKey(t time.Time) string {
	if t.IsZero() {
		return "2026-01-01"
	}
	return t.Format(time.DateOnly)
}

// VATRateFor resolves the basis points of a rate family on the tax date.
func VATRateFor(family RateFamily, taxDate time.Time) (int, error) {
	date := dateKey(taxDate)
	if date < VATHistoryStart {
		return 0, ErrTaxDateOutOfRange
	}
	for _, v := range vatRateHistory {
		if v.family == family && v.covers(date) {
			return v.bp, nil
		}
	}
	return 0, fmt.Errorf("%w: family %q", ErrUnsupportedVATRate, family)
}

// FamilyForBP returns the family of bp on the tax date. Unknown or out-of-date
// values are errors; they never fall back to the zero rate.
func FamilyForBP(bp int, taxDate time.Time) (RateFamily, error) {
	date := dateKey(taxDate)
	if date < VATHistoryStart {
		return "", ErrTaxDateOutOfRange
	}
	for _, v := range vatRateHistory {
		if v.bp == bp && v.covers(date) {
			return v.family, nil
		}
	}
	return "", fmt.Errorf("%w: %s on %s", ErrUnsupportedVATRate, FormatRatePct(bp), date)
}

// KnownVATRate reports whether bp appears anywhere in the supported history.
func KnownVATRate(bp int) bool {
	for _, v := range vatRateHistory {
		if v.bp == bp {
			return true
		}
	}
	return false
}

// RatesOn returns the selectable rates on the tax date, highest first.
func RatesOn(taxDate time.Time) []VATRateOption {
	date := dateKey(taxDate)
	var out []VATRateOption
	for _, v := range vatRateHistory {
		if v.covers(date) {
			out = append(out, v.option())
		}
	}
	sortRates(out)
	return out
}

// AllVATRates returns every rate version so forms can switch options when the tax date changes.
func AllVATRates() []VATRateOption {
	out := make([]VATRateOption, 0, len(vatRateHistory))
	for _, v := range vatRateHistory {
		out = append(out, v.option())
	}
	sortRates(out)
	return out
}

func (v rateVersion) option() VATRateOption {
	return VATRateOption{BasisPoints: v.bp, LabelPct: FormatRatePct(v.bp), Family: v.family, ValidFrom: v.from, ValidTo: v.to}
}

func sortRates(r []VATRateOption) {
	sort.SliceStable(r, func(i, j int) bool { return r[i].BasisPoints > r[j].BasisPoints })
}

// CurrentRates returns the Finnish tax rate table effective for asOf.
// A zero asOf means the current (2026) table.
func CurrentRates(asOf time.Time) RateTable {
	if !asOf.IsZero() && dateKey(asOf) < VATHistoryStart {
		asOf = time.Date(2013, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	standard, _ := VATRateFor(RateStandard, asOf)
	middle, _ := VATRateFor(RateMiddle, asOf)
	reduced, _ := VATRateFor(RateReduced, asOf)
	corp, _, corpErr := CorpTaxRateFor(dateKeyTime(asOf).Year())
	if corpErr != nil {
		corp = CorpTaxRateBP
	}

	return RateTable{
		AsOf:                      dateKey(asOf),
		VATStandardBP:             standard,
		VATReducedFoodBP:          middle,
		VATReducedMediaBP:         reduced,
		VATZeroBP:                 VATZeroBP,
		CorpTaxRateBP:             corp,
		VATRegistrationTurnover:   VATRegistrationTurnoverCents,
		VATQuarterlyTurnoverLimit: VATQuarterlyTurnoverCents,
		VATAnnualTurnoverLimit:    VATAnnualTurnoverCents,
		VATCashBasisTurnoverLimit: VATCashBasisTurnoverCents,
		AuditBalanceSheetLimit:    AuditBalanceSheetCents,
		AuditTurnoverLimit:        AuditTurnoverCents,
		AuditMaxEmployees:         AuditMaxEmployees,
		MicroBalanceSheetLimit:    MicroBalanceSheetCents,
		MicroTurnoverLimit:        MicroTurnoverCents,
		MicroMaxEmployees:         MicroMaxEmployees,
		Rates:                     RatesOn(asOf),
	}
}

// IsValidVATRateBP reports whether bp is one of the supported Finnish VAT rates as of the given date.
func IsValidVATRateBP(bp int, asOf time.Time) bool {
	_, err := FamilyForBP(bp, asOf)
	return err == nil
}

// FormatRatePct renders basis points as a percentage label, e.g. 2550 -> "25.5 %".
func FormatRatePct(bp int) string {
	if bp%100 == 0 {
		return fmt.Sprintf("%d %%", bp/100)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%02d", bp/100, bp%100), "0"), ".") + " %"
}
