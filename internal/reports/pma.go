package reports

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// PMAAccountAmount represents one account contributing to a PMA statement line.
type PMAAccountAmount struct {
	AccountID   int64  `json:"account_id"`
	Code        string `json:"code"`
	NameFI      string `json:"name_fi"`
	NameEN      string `json:"name_en"`
	AmountCents int64  `json:"amount_cents"`
}

// Name returns the account name in the requested language.
func (a PMAAccountAmount) Name(lang string) string {
	if lang == "fi" {
		return a.NameFI
	}
	return a.NameEN
}

// PMALine represents one statutory line in the Finnish PMA income statement or balance sheet.
type PMALine struct {
	Key         string             `json:"key"`
	HeadingFI   string             `json:"heading_fi"`
	HelperEN    string             `json:"helper_en"`
	AmountCents int64              `json:"amount_cents"`
	IsSubtotal  bool               `json:"is_subtotal"`
	IsTotal     bool               `json:"is_total"`
	Accounts    []PMAAccountAmount `json:"accounts"`
}

// IncomeStatementReport holds the Finnish PMA micro-company income statement (Tuloslaskelma).
type IncomeStatementReport struct {
	FromDate              string    `json:"from_date"`
	ToDate                string    `json:"to_date"`
	TurnoverCents         int64     `json:"turnover_cents"`
	OtherIncomeCents      int64     `json:"other_income_cents"`
	MaterialsCents        int64     `json:"materials_cents"`
	StaffCostsCents       int64     `json:"staff_costs_cents"`
	DepreciationCents     int64     `json:"depreciation_cents"`
	OtherExpensesCents    int64     `json:"other_expenses_cents"`
	OperatingProfitCents  int64     `json:"operating_profit_cents"`
	FinancialIncomeCents  int64     `json:"financial_income_cents"`
	FinancialExpenseCents int64     `json:"financial_expense_cents"`
	FinancialNetCents     int64     `json:"financial_net_cents"`
	PreTaxProfitCents     int64     `json:"pre_tax_profit_cents"`
	IncomeTaxesCents      int64     `json:"income_taxes_cents"`
	NetProfitCents        int64     `json:"net_profit_cents"`
	Lines                 []PMALine `json:"lines"`
}

// BalanceSheetReport holds the Finnish PMA micro-company balance sheet (Tase).
type BalanceSheetReport struct {
	AsOfDate                  string    `json:"as_of_date"`
	AssetLines                []PMALine `json:"asset_lines"`
	EquityLines               []PMALine `json:"equity_lines"`
	LiabilityLines            []PMALine `json:"liability_lines"`
	TotalAssetsCents          int64     `json:"total_assets_cents"`
	TotalEquityCents          int64     `json:"total_equity_cents"`
	TotalLiabilitiesCents     int64     `json:"total_liabilities_cents"`
	TotalEquityAndLiabilities int64     `json:"total_equity_and_liabilities_cents"`
	ShareCapitalCents         int64     `json:"share_capital_cents"`
	RetainedEarningsCents     int64     `json:"retained_earnings_cents"`
	CurrentPeriodProfitCents  int64     `json:"current_period_profit_cents"`
	Balanced                  bool      `json:"balanced"`
}

// PMAIncomeStatement computes the micro-company income statement for [fromDate, toDate],
// excluding year_closing entries so closed financial years continue to display operational results.
func PMAIncomeStatement(ctx context.Context, q ledger.Querier, fromDate, toDate string) (IncomeStatementReport, error) {
	var conds []string
	var args []any
	conds = append(conds, "j.source_type != 'year_closing'")
	if strings.TrimSpace(fromDate) != "" {
		conds = append(conds, "j.date >= ?")
		args = append(args, strings.TrimSpace(fromDate))
	}
	if strings.TrimSpace(toDate) != "" {
		conds = append(conds, "j.date <= ?")
		args = append(args, strings.TrimSpace(toDate))
	}

	query := fmt.Sprintf(`
		SELECT a.id, a.code, a.name_fi, a.name_en, a.type, a.pma_group,
		       COALESCE(SUM(p.debit_cents), 0) AS debit_cents,
		       COALESCE(SUM(p.credit_cents), 0) AS credit_cents
		FROM accounts a
		JOIN postings p ON p.account_id = a.id
		JOIN journal_entries j ON j.id = p.entry_id AND %s
		WHERE a.type IN ('income', 'expense')
		GROUP BY a.id
		HAVING debit_cents != 0 OR credit_cents != 0
		ORDER BY a.code ASC
	`, strings.Join(conds, " AND "))

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return IncomeStatementReport{}, fmt.Errorf("query pma income statement: %w", err)
	}
	balances, err := scanPMARows(rows)
	if err != nil {
		return IncomeStatementReport{}, fmt.Errorf("pma income rows: %w", err)
	}
	return incomeStatementFromRows(fromDate, toDate, balances), nil
}

// pmaRow is one account's debit and credit totals feeding a PMA statement.
type pmaRow struct {
	ID       int64
	Code     string
	NameFI   string
	NameEN   string
	Type     string
	PMAGroup string
	Debit    int64
	Credit   int64
}

func scanPMARows(rows *sql.Rows) ([]pmaRow, error) {
	defer rows.Close()
	var out []pmaRow
	for rows.Next() {
		var r pmaRow
		if err := rows.Scan(&r.ID, &r.Code, &r.NameFI, &r.NameEN, &r.Type, &r.PMAGroup, &r.Debit, &r.Credit); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func incomeStatementFromRows(fromDate, toDate string, balances []pmaRow) IncomeStatementReport {
	grouped := make(map[string][]PMAAccountAmount)
	totals := make(map[string]int64)

	for _, b := range balances {
		id, code, nameFI, nameEN, accType, pmaGroup, debit, credit := b.ID, b.Code, b.NameFI, b.NameEN, b.Type, b.PMAGroup, b.Debit, b.Credit
		group := normalizePLGroup(code, accType, pmaGroup)
		var amt int64
		if isIncomeGroup(group, accType) {
			amt = credit - debit
		} else {
			amt = debit - credit
		}
		if amt == 0 {
			continue
		}
		totals[group] += amt
		displayAmt := amt
		if !isIncomeGroup(group, accType) {
			displayAmt = -amt
		}
		grouped[group] = append(grouped[group], PMAAccountAmount{
			AccountID:   id,
			Code:        code,
			NameFI:      nameFI,
			NameEN:      nameEN,
			AmountCents: displayAmt,
		})
	}

	r := IncomeStatementReport{
		FromDate:              fromDate,
		ToDate:                toDate,
		TurnoverCents:         totals["turnover"],
		OtherIncomeCents:      totals["other_income"],
		MaterialsCents:        totals["materials"],
		StaffCostsCents:       totals["staff_costs"],
		DepreciationCents:     totals["depreciation"],
		OtherExpensesCents:    totals["other_expenses"],
		FinancialIncomeCents:  totals["financial_income"],
		FinancialExpenseCents: totals["financial_expenses"],
		IncomeTaxesCents:      totals["income_taxes"],
	}
	r.OperatingProfitCents = r.TurnoverCents + r.OtherIncomeCents -
		r.MaterialsCents - r.StaffCostsCents - r.DepreciationCents - r.OtherExpensesCents
	r.FinancialNetCents = r.FinancialIncomeCents - r.FinancialExpenseCents
	r.PreTaxProfitCents = r.OperatingProfitCents + r.FinancialNetCents
	r.NetProfitCents = r.PreTaxProfitCents - r.IncomeTaxesCents

	r.Lines = []PMALine{
		{Key: "turnover", HeadingFI: "1. Liikevaihto", HelperEN: "Net turnover", AmountCents: r.TurnoverCents, Accounts: grouped["turnover"]},
		{Key: "other_income", HeadingFI: "2. Liiketoiminnan muut tuotot", HelperEN: "Other operating income", AmountCents: r.OtherIncomeCents, Accounts: grouped["other_income"]},
		{Key: "materials", HeadingFI: "3. Materiaalit ja palvelut", HelperEN: "Materials and services", AmountCents: -r.MaterialsCents, Accounts: grouped["materials"]},
		{Key: "staff_costs", HeadingFI: "4. Henkilöstökulut", HelperEN: "Staff costs", AmountCents: -r.StaffCostsCents, Accounts: grouped["staff_costs"]},
		{Key: "depreciation", HeadingFI: "5. Poistot ja arvonalentumiset", HelperEN: "Depreciation and impairment", AmountCents: -r.DepreciationCents, Accounts: grouped["depreciation"]},
		{Key: "other_expenses", HeadingFI: "6. Liiketoiminnan muut kulut", HelperEN: "Other operating expenses", AmountCents: -r.OtherExpensesCents, Accounts: grouped["other_expenses"]},
		{Key: "operating_profit", HeadingFI: "7. Liikevoitto (-tappio)", HelperEN: "Operating profit (loss)", AmountCents: r.OperatingProfitCents, IsSubtotal: true},
		{Key: "financial_net", HeadingFI: "8. Rahoitustuotot ja -kulut", HelperEN: "Financial income and expenses", AmountCents: r.FinancialNetCents, Accounts: append(grouped["financial_income"], grouped["financial_expenses"]...)},
		{Key: "pre_tax_profit", HeadingFI: "9. Voitto (tappio) ennen tilinpäätössiirtoja ja veroja", HelperEN: "Profit (loss) before appropriations and taxes", AmountCents: r.PreTaxProfitCents, IsSubtotal: true},
		{Key: "income_taxes", HeadingFI: "10. Tuloverot", HelperEN: "Income taxes", AmountCents: -r.IncomeTaxesCents, Accounts: grouped["income_taxes"]},
		{Key: "net_profit", HeadingFI: "11. Tilikauden voitto (tappio)", HelperEN: "Profit (loss) for the period", AmountCents: r.NetProfitCents, IsTotal: true},
	}
	return r
}

// PMABalanceSheet computes the Finnish PMA balance sheet as of asOfDate.
// Unclosed P&L net income up to asOfDate is folded into current_profit (2090) so
// Assets == Equity + Liabilities holds identically both before and after closing entries.
func PMABalanceSheet(ctx context.Context, q ledger.Querier, asOfDate string) (BalanceSheetReport, error) {
	dateFilter := ""
	var args []any
	if strings.TrimSpace(asOfDate) != "" {
		dateFilter = "AND j.date <= ?"
		args = append(args, strings.TrimSpace(asOfDate))
	}

	query := fmt.Sprintf(`
		SELECT a.id, a.code, a.name_fi, a.name_en, a.type, a.pma_group,
		       COALESCE(SUM(p.debit_cents), 0) AS debit_cents,
		       COALESCE(SUM(p.credit_cents), 0) AS credit_cents
		FROM accounts a
		JOIN postings p ON p.account_id = a.id
		JOIN journal_entries j ON j.id = p.entry_id %s
		WHERE a.type IN ('asset', 'liability', 'equity')
		GROUP BY a.id
		HAVING debit_cents != 0 OR credit_cents != 0
		ORDER BY a.code ASC
	`, dateFilter)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return BalanceSheetReport{}, fmt.Errorf("query pma balance sheet: %w", err)
	}
	balances, err := scanPMARows(rows)
	if err != nil {
		return BalanceSheetReport{}, fmt.Errorf("pma balance rows: %w", err)
	}

	// Unclosed P&L up to asOfDate (becomes 0 once closing entry zeroes P&L into 2090).
	var unclosedPL int64
	plQuery := fmt.Sprintf(`
		SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0)
		FROM postings p
		JOIN accounts a ON a.id = p.account_id
		JOIN journal_entries j ON j.id = p.entry_id %s
		WHERE a.type IN ('income', 'expense')
	`, dateFilter)
	if err := q.QueryRowContext(ctx, plQuery, args...).Scan(&unclosedPL); err != nil {
		return BalanceSheetReport{}, fmt.Errorf("query unclosed pl for balance sheet: %w", err)
	}

	return balanceSheetFromRows(asOfDate, balances, unclosedPL), nil
}

func balanceSheetFromRows(asOfDate string, balances []pmaRow, unclosedPL int64) BalanceSheetReport {
	grouped := make(map[string][]PMAAccountAmount)
	totals := make(map[string]int64)

	for _, r := range balances {
		id, code, nameFI, nameEN, accType, pmaGroup, debit, credit := r.ID, r.Code, r.NameFI, r.NameEN, r.Type, r.PMAGroup, r.Debit, r.Credit
		group := normalizeBSGroup(code, accType, pmaGroup)
		var amt int64
		if accType == "asset" {
			amt = debit - credit
		} else {
			amt = credit - debit
		}
		if amt == 0 {
			continue
		}
		totals[group] += amt
		grouped[group] = append(grouped[group], PMAAccountAmount{
			AccountID:   id,
			Code:        code,
			NameFI:      nameFI,
			NameEN:      nameEN,
			AmountCents: amt,
		})
	}

	currentProfit := totals["current_profit"] + unclosedPL

	b := BalanceSheetReport{
		AsOfDate:                 asOfDate,
		ShareCapitalCents:        totals["share_capital"],
		RetainedEarningsCents:    totals["retained_earnings"],
		CurrentPeriodProfitCents: currentProfit,
	}

	nonCurrentAssets := totals["assets_intangible"] + totals["assets_tangible"] + totals["investments"]
	currentAssets := totals["inventory"] + totals["receivables"] + totals["cash"]
	b.TotalAssetsCents = nonCurrentAssets + currentAssets

	b.AssetLines = []PMALine{
		{Key: "assets_noncurrent", HeadingFI: "A. Pysyvät vastaavat", HelperEN: "Non-current assets", AmountCents: nonCurrentAssets, IsSubtotal: true},
		{Key: "assets_intangible", HeadingFI: "I. Aineettomat hyödykkeet", HelperEN: "Intangible assets", AmountCents: totals["assets_intangible"], Accounts: grouped["assets_intangible"]},
		{Key: "assets_tangible", HeadingFI: "II. Aineelliset hyödykkeet", HelperEN: "Tangible assets", AmountCents: totals["assets_tangible"], Accounts: grouped["assets_tangible"]},
		{Key: "investments", HeadingFI: "III. Sijoitukset", HelperEN: "Investments", AmountCents: totals["investments"], Accounts: grouped["investments"]},
		{Key: "assets_current", HeadingFI: "B. Vaihtuvat vastaavat", HelperEN: "Current assets", AmountCents: currentAssets, IsSubtotal: true},
		{Key: "inventory", HeadingFI: "I. Vaihto-omaisuus", HelperEN: "Inventories", AmountCents: totals["inventory"], Accounts: grouped["inventory"]},
		{Key: "receivables", HeadingFI: "II. Saamiset", HelperEN: "Receivables", AmountCents: totals["receivables"], Accounts: grouped["receivables"]},
		{Key: "cash", HeadingFI: "III. Rahat ja pankkisaamiset", HelperEN: "Cash and bank balances", AmountCents: totals["cash"], Accounts: grouped["cash"]},
		{Key: "total_assets", HeadingFI: "Vastaavaa yhteensä", HelperEN: "Total assets", AmountCents: b.TotalAssetsCents, IsTotal: true},
	}

	b.TotalEquityCents = b.ShareCapitalCents + b.RetainedEarningsCents + b.CurrentPeriodProfitCents
	b.EquityLines = []PMALine{
		{Key: "equity_total", HeadingFI: "A. Oma pääoma", HelperEN: "Equity", AmountCents: b.TotalEquityCents, IsSubtotal: true},
		{Key: "share_capital", HeadingFI: "I. Osakepääoma", HelperEN: "Share capital", AmountCents: b.ShareCapitalCents, Accounts: grouped["share_capital"]},
		{Key: "retained_earnings", HeadingFI: "II. Edellisten tilikausien voitto (tappio)", HelperEN: "Retained earnings", AmountCents: b.RetainedEarningsCents, Accounts: grouped["retained_earnings"]},
		{Key: "current_profit", HeadingFI: "III. Tilikauden voitto (tappio)", HelperEN: "Profit (loss) for the period", AmountCents: b.CurrentPeriodProfitCents, Accounts: grouped["current_profit"]},
	}

	b.TotalLiabilitiesCents = totals["liabilities_long"] + totals["liabilities_short"]
	b.LiabilityLines = []PMALine{
		{Key: "liabilities_total", HeadingFI: "C. Vieras pääoma", HelperEN: "Liabilities", AmountCents: b.TotalLiabilitiesCents, IsSubtotal: true},
		{Key: "liabilities_long", HeadingFI: "I. Pitkäaikainen vieras pääoma", HelperEN: "Long-term liabilities", AmountCents: totals["liabilities_long"], Accounts: grouped["liabilities_long"]},
		{Key: "liabilities_short", HeadingFI: "II. Lyhytaikainen vieras pääoma", HelperEN: "Short-term liabilities", AmountCents: totals["liabilities_short"], Accounts: grouped["liabilities_short"]},
	}

	b.TotalEquityAndLiabilities = b.TotalEquityCents + b.TotalLiabilitiesCents
	b.Balanced = b.TotalAssetsCents == b.TotalEquityAndLiabilities
	return b
}

func normalizePLGroup(code, accType, pmaGroup string) string {
	switch pmaGroup {
	case "turnover", "other_income", "materials", "staff_costs", "depreciation",
		"other_expenses", "financial_income", "financial_expenses", "income_taxes":
		return pmaGroup
	}
	switch {
	case strings.HasPrefix(code, "49"):
		return "other_income"
	case strings.HasPrefix(code, "4"):
		return "turnover"
	case strings.HasPrefix(code, "5"):
		return "materials"
	case strings.HasPrefix(code, "7"):
		return "staff_costs"
	case strings.HasPrefix(code, "8"):
		return "depreciation"
	case strings.HasPrefix(code, "99"):
		return "income_taxes"
	case strings.HasPrefix(code, "9") && accType == "income":
		return "financial_income"
	case strings.HasPrefix(code, "9"):
		return "financial_expenses"
	case accType == "income":
		return "other_income"
	default:
		return "other_expenses"
	}
}

func isIncomeGroup(group, accType string) bool {
	if group == "turnover" || group == "other_income" || group == "financial_income" {
		return true
	}
	if group == "materials" || group == "staff_costs" || group == "depreciation" ||
		group == "other_expenses" || group == "financial_expenses" || group == "income_taxes" {
		return false
	}
	return accType == "income"
}

func normalizeBSGroup(code, accType, pmaGroup string) string {
	switch pmaGroup {
	case "assets_intangible", "assets_tangible", "investments", "inventory", "receivables", "cash",
		"share_capital", "retained_earnings", "current_profit", "liabilities_long", "liabilities_short":
		return pmaGroup
	}
	switch accType {
	case "asset":
		switch {
		case strings.HasPrefix(code, "123"):
			return "assets_intangible"
		case strings.HasPrefix(code, "12"):
			return "assets_tangible"
		case strings.HasPrefix(code, "19"):
			return "cash"
		default:
			return "receivables"
		}
	case "equity":
		switch code {
		case "2010":
			return "share_capital"
		case "2090":
			return "current_profit"
		default:
			return "retained_earnings"
		}
	default:
		return "liabilities_short"
	}
}
