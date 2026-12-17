package ledger

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type AccountRole string

const (
	RoleSales     AccountRole = "sales"
	RoleRevenue   AccountRole = "revenue"
	RoleExpense   AccountRole = "expense"
	RoleVATOutput AccountRole = "vat_output"
	RoleVATInput  AccountRole = "vat_input"
	RoleAR        AccountRole = "ar"
	RoleAP        AccountRole = "ap"
	RoleBank      AccountRole = "bank"
	RoleEquity    AccountRole = "equity"
	RoleResult    AccountRole = "result"
	RoleRetained  AccountRole = "retained_earnings"
	RoleFixed     AccountRole = "fixed_asset"
	RoleAsset     AccountRole = "asset"
	RoleLiability AccountRole = "liability"
)

type RoleMapping struct {
	Role   AccountRole
	Type   string
	Groups []string
}

// AccountRoleMappings describes the posting groups (not subtotals) of the PMA reports.
func AccountRoleMappings() []RoleMapping {
	return []RoleMapping{
		{RoleSales, "income", []string{"turnover"}},
		{RoleRevenue, "income", []string{"other_income", "financial_income"}},
		{RoleExpense, "expense", []string{"other_expenses", "materials", "staff_costs", "depreciation", "financial_expenses", "income_taxes"}},
		{RoleVATOutput, "liability", []string{"liabilities_short"}},
		{RoleVATInput, "asset", []string{"receivables"}},
		{RoleAR, "asset", []string{"receivables"}},
		{RoleAP, "liability", []string{"liabilities_short"}},
		{RoleBank, "asset", []string{"cash"}},
		{RoleEquity, "equity", []string{"share_capital"}},
		{RoleResult, "equity", []string{"current_profit"}},
		{RoleRetained, "equity", []string{"retained_earnings"}},
		{RoleFixed, "asset", []string{"assets_tangible", "assets_intangible"}},
		{RoleAsset, "asset", []string{"receivables", "inventory", "investments", "cash"}},
		{RoleLiability, "liability", []string{"liabilities_short", "liabilities_long"}},
	}
}

func validMapping(accType string, role AccountRole, group string) bool {
	for _, mapping := range AccountRoleMappings() {
		if mapping.Role == role {
			return mapping.Type == accType && slices.Contains(mapping.Groups, group)
		}
	}
	return false
}

type ChartMapping struct {
	Code     string      `json:"code"`
	Type     string      `json:"type"`
	Role     AccountRole `json:"role"`
	PMAGroup string      `json:"pma_group"`
}

var ErrChartMapping = errors.New("unmapped or incompatible PMA accounts")

// ValidateChartMappings validates a chart/preset and reports all incompatible account codes.
func ValidateChartMappings(chart []ChartMapping) error {
	if len(chart) == 0 {
		return fmt.Errorf("%w: empty chart", ErrChartMapping)
	}
	var invalid []string
	seen := make(map[string]bool, len(chart))
	for _, a := range chart {
		if a.Code == "" || seen[a.Code] || !validMapping(a.Type, a.Role, a.PMAGroup) {
			invalid = append(invalid, fmt.Sprintf("%q (type=%q, role=%q, group=%q)", a.Code, a.Type, a.Role, a.PMAGroup))
		}
		seen[a.Code] = true
	}
	if len(invalid) != 0 {
		return fmt.Errorf("%w: %s", ErrChartMapping, strings.Join(invalid, "; "))
	}
	return nil
}

// ValidateChart checks all live and archived accounts so a report can't hide an unmapped account.
func ValidateChart(ctx context.Context, q Querier) error {
	rows, err := q.QueryContext(ctx, `SELECT code, type, role, pma_group FROM accounts ORDER BY code`)
	if err != nil {
		return fmt.Errorf("read chart mappings: %w", err)
	}
	defer rows.Close()
	var chart []ChartMapping
	for rows.Next() {
		var a ChartMapping
		if err := rows.Scan(&a.Code, &a.Type, &a.Role, &a.PMAGroup); err != nil {
			return fmt.Errorf("scan chart mapping: %w", err)
		}
		chart = append(chart, a)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate chart mappings: %w", err)
	}
	return ValidateChartMappings(chart)
}

func defaultRole(accType, group string) AccountRole {
	switch {
	case accType == "income" && group == "turnover":
		return RoleSales
	case accType == "income":
		return RoleRevenue
	case accType == "equity" && group == "current_profit":
		return RoleResult
	case accType == "equity" && group == "retained_earnings":
		return RoleRetained
	case accType == "asset" && (group == "assets_intangible" || group == "assets_tangible"):
		return RoleFixed
	default:
		return AccountRole(accType)
	}
}
