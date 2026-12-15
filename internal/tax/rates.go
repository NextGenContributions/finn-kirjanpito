// Package tax centralizes Finnish tax rates, thresholds, statutory holidays, and filing deadline math.
package tax

import "time"

const (
	// VATStandardBP is the 2026 Finnish standard VAT rate (25.5% = 2550 basis points).
	VATStandardBP = 2550
	// VATReducedFoodBP is the 2026 Finnish reduced VAT rate for food/books/etc. (13.5% = 1350 bp).
	VATReducedFoodBP = 1350
	// VATReducedMediaBP is the 2026 Finnish reduced VAT rate for newspapers/periodicals (10% = 1000 bp).
	VATReducedMediaBP = 1000
	// VATZeroBP is the 0% VAT rate (EU B2B reverse charge, exports, exempt).
	VATZeroBP = 0

	// CorpTaxRateBP is Finland's corporate income tax rate (20% = 2000 bp).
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

// VATRateOption represents a selectable VAT rate in the UI.
type VATRateOption struct {
	BasisPoints int
	LabelPct    string
}

// RateTable holds the authoritative Finnish tax rates and statutory thresholds as of a date.
type RateTable struct {
	AsOf                      string
	VATStandardBP             int
	VATReducedFoodBP          int
	VATReducedMediaBP         int
	VATZeroBP                 int
	CorpTaxRateBP             int
	VATRegistrationTurnover   int64
	VATQuarterlyTurnoverLimit int64
	VATAnnualTurnoverLimit    int64
	VATCashBasisTurnoverLimit int64
	AuditBalanceSheetLimit    int64
	AuditTurnoverLimit        int64
	AuditMaxEmployees         int
	MicroBalanceSheetLimit    int64
	MicroTurnoverLimit        int64
	MicroMaxEmployees         int
	Rates                     []VATRateOption
}

// CurrentRates returns the Finnish tax rate table effective for asOf.
// Note: Effective 2026-01-01, the former 14% reduced rate was lowered to 13.5%
// and newspaper/periodical subscriptions were lowered to 10%.
func CurrentRates(asOf time.Time) RateTable {
	reducedFood := VATReducedFoodBP
	if !asOf.IsZero() && asOf.Year() < 2026 {
		reducedFood = 1400
	}
	asOfStr := "2026-01-01"
	if !asOf.IsZero() {
		asOfStr = asOf.Format("2006-01-02")
	}

	return RateTable{
		AsOf:                      asOfStr,
		VATStandardBP:             VATStandardBP,
		VATReducedFoodBP:          reducedFood,
		VATReducedMediaBP:         VATReducedMediaBP,
		VATZeroBP:                 VATZeroBP,
		CorpTaxRateBP:             CorpTaxRateBP,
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
		Rates: []VATRateOption{
			{BasisPoints: VATStandardBP, LabelPct: "25.5 %"},
			{BasisPoints: reducedFood, LabelPct: formatRatePct(reducedFood)},
			{BasisPoints: VATReducedMediaBP, LabelPct: "10 %"},
			{BasisPoints: VATZeroBP, LabelPct: "0 %"},
		},
	}
}

// IsValidVATRateBP reports whether bp is one of the supported Finnish VAT rates as of the given date.
func IsValidVATRateBP(bp int, asOf time.Time) bool {
	rt := CurrentRates(asOf)
	for _, r := range rt.Rates {
		if r.BasisPoints == bp {
			return true
		}
	}
	return false
}

func formatRatePct(bp int) string {
	if bp == 1400 {
		return "14 %"
	}
	return "13.5 %"
}
