package tax

// InterestReferenceRateBP returns the Bank of Finland's confirmed Interest Act
// reference rate at date (ISO YYYY-MM-DD). Do not extrapolate beyond the table.
// https://www.suomenpankki.fi/en/statistics/data-and-charts/mfi-balance-sheet/tables/rati-taulukot-en/viitekorko_en/
func InterestReferenceRateBP(date string) (int, bool) {
	switch {
	case date < "2023-01-01" || date >= "2027-01-01":
		return 0, false
	case date < "2023-07-01":
		return 250, true
	case date < "2024-01-01":
		return 400, true
	case date < "2025-01-01":
		return 450, true
	case date < "2025-07-01":
		return 350, true
	default:
		return 250, true
	}
}
