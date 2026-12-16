package reports

import (
	"context"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// MonthlyPLRow represents one line in the 12-month P&L table.
type MonthlyPLRow struct {
	Key          string    `json:"key"`
	HeadingFI    string    `json:"heading_fi"`
	HelperEN     string    `json:"helper_en"`
	MonthlyCents [12]int64 `json:"monthly_cents"`
	TotalCents   int64     `json:"total_cents"`
	IsSubtotal   bool      `json:"is_subtotal"`
	IsTotal      bool      `json:"is_total"`
}

// MonthlyPLReport holds the 12-month profit and loss breakdown for one financial year.
type MonthlyPLReport struct {
	Year       int            `json:"year"`
	StartDate  string         `json:"start_date"`
	EndDate    string         `json:"end_date"`
	Months     [12]string     `json:"months"`
	Rows       []MonthlyPLRow `json:"rows"`
	NetProfits [12]int64      `json:"net_profits_cents"`
	TotalNet   int64          `json:"total_net_cents"`
}

// MonthlyPL computes a 12-column monthly P&L table for the financial year starting in fyYear / fyStartMonth.
// Year-closing entries are excluded so closed financial years retain their monthly operational figures.
func MonthlyPL(ctx context.Context, q ledger.Querier, fyYear, fyStartMonth int) (MonthlyPLReport, error) {
	fyStart, fyEnd := tax.FinancialYearBounds(fyYear, fyStartMonth)
	startStr := fyStart.Format("2006-01-02")
	endStr := fyEnd.Format("2006-01-02")

	rep := MonthlyPLReport{
		Year:      fyYear,
		StartDate: startStr,
		EndDate:   endStr,
	}
	monthIdx := make(map[string]int, 12)
	for i := 0; i < 12; i++ {
		m := fyStart.AddDate(0, i, 0).Format("2006-01")
		rep.Months[i] = m
		monthIdx[m] = i
	}

	rows, err := q.QueryContext(
		ctx,
		`SELECT j.period, a.code, a.type, a.pma_group,
		        COALESCE(SUM(p.debit_cents), 0), COALESCE(SUM(p.credit_cents), 0)
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE a.type IN ('income', 'expense')
		   AND j.source_type != 'year_closing'
		   AND j.date >= ? AND j.date <= ?
		 GROUP BY j.period, a.id`,
		startStr, endStr,
	)
	if err != nil {
		return MonthlyPLReport{}, fmt.Errorf("query monthly pl: %w", err)
	}
	defer rows.Close()

	var (
		turnover, otherIncome, materials, staff, depr, otherExp, finNet, taxes [12]int64
	)

	for rows.Next() {
		var period, code, accType, pmaGroup string
		var debit, credit int64
		if scanErr := rows.Scan(&period, &code, &accType, &pmaGroup, &debit, &credit); scanErr != nil {
			return MonthlyPLReport{}, fmt.Errorf("scan monthly pl: %w", scanErr)
		}
		idx, ok := monthIdx[period]
		if !ok {
			continue
		}
		g := normalizePLGroup(code, accType, pmaGroup)
		switch g {
		case "turnover":
			turnover[idx] += credit - debit
		case "other_income":
			otherIncome[idx] += credit - debit
		case "materials":
			materials[idx] -= debit - credit
		case "staff_costs":
			staff[idx] -= debit - credit
		case "depreciation":
			depr[idx] -= debit - credit
		case "other_expenses":
			otherExp[idx] -= debit - credit
		case "financial_income":
			finNet[idx] += credit - debit
		case "financial_expenses":
			finNet[idx] -= debit - credit
		case "income_taxes":
			taxes[idx] -= debit - credit
		}
	}
	if err := rows.Err(); err != nil {
		return MonthlyPLReport{}, fmt.Errorf("iterate monthly pl: %w", err)
	}

	var opProfit, netProfit [12]int64
	for i := 0; i < 12; i++ {
		opProfit[i] = turnover[i] + otherIncome[i] + materials[i] + staff[i] + depr[i] + otherExp[i]
		netProfit[i] = opProfit[i] + finNet[i] + taxes[i]
		rep.NetProfits[i] = netProfit[i]
		rep.TotalNet += netProfit[i]
	}

	makeRow := func(key, fi, en string, vals [12]int64, sub, tot bool) MonthlyPLRow {
		var sum int64
		for _, v := range vals {
			sum += v
		}
		return MonthlyPLRow{
			Key:          key,
			HeadingFI:    fi,
			HelperEN:     en,
			MonthlyCents: vals,
			TotalCents:   sum,
			IsSubtotal:   sub,
			IsTotal:      tot,
		}
	}

	rep.Rows = []MonthlyPLRow{
		makeRow("turnover", "Liikevaihto", "Net turnover", turnover, false, false),
		makeRow("other_income", "Liiketoiminnan muut tuotot", "Other operating income", otherIncome, false, false),
		makeRow("materials", "Materiaalit ja palvelut", "Materials and services", materials, false, false),
		makeRow("staff_costs", "Henkilöstökulut", "Staff costs", staff, false, false),
		makeRow("depreciation", "Poistot ja arvonalentumiset", "Depreciation", depr, false, false),
		makeRow("other_expenses", "Liiketoiminnan muut kulut", "Other operating expenses", otherExp, false, false),
		makeRow("operating_profit", "Liikevoitto (-tappio)", "Operating profit (loss)", opProfit, true, false),
		makeRow("financial_net", "Rahoitustuotot ja -kulut", "Financial income & expenses", finNet, false, false),
		makeRow("income_taxes", "Tuloverot", "Income taxes", taxes, false, false),
		makeRow("net_profit", "Tilikauden voitto (tappio)", "Profit (loss) for the period", netProfit, false, true),
	}

	return rep, nil
}
