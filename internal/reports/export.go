package reports

import (
	"bytes"
	"encoding/csv"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

// ExportTrialBalanceCSV renders a trial balance report as UTF-8 CSV.
func ExportTrialBalanceCSV(rep TrialBalanceReport, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"code", "account_fi", "account_en", "type", "debit_eur", "credit_eur", "balance_eur"})
	for _, r := range rep.Rows {
		_ = w.Write([]string{
			csvsafe.Cell(r.Code),
			csvsafe.Cell(r.NameFI),
			csvsafe.Cell(r.NameEN),
			csvsafe.Cell(r.Type),
			money.FormatAmount(r.DebitCents, lang),
			money.FormatAmount(r.CreditCents, lang),
			money.FormatAmount(r.BalanceCents, lang),
		})
	}
	_ = w.Write([]string{
		"TOTAL", "", "", "",
		money.FormatAmount(rep.TotalDebitCents, lang),
		money.FormatAmount(rep.TotalCreditCents, lang),
		money.FormatAmount(rep.NetSumCents, lang),
	})
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("write trial balance csv: %w", err)
	}
	return buf.Bytes(), nil
}

// ExportIncomeStatementCSV renders a PMA income statement as UTF-8 CSV.
func ExportIncomeStatementCSV(rep IncomeStatementReport, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"heading_fi", "helper_en", "amount_eur"})
	for _, l := range rep.Lines {
		_ = w.Write([]string{
			csvsafe.Cell(l.HeadingFI),
			csvsafe.Cell(l.HelperEN),
			money.FormatAmount(l.AmountCents, lang),
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("write income statement csv: %w", err)
	}
	return buf.Bytes(), nil
}

// ExportBalanceSheetCSV renders a PMA balance sheet as UTF-8 CSV.
func ExportBalanceSheetCSV(rep BalanceSheetReport, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"section", "heading_fi", "helper_en", "amount_eur"})
	for _, l := range rep.AssetLines {
		_ = w.Write([]string{csvsafe.Cell("Vastaavaa / Assets"), csvsafe.Cell(l.HeadingFI), csvsafe.Cell(l.HelperEN), money.FormatAmount(l.AmountCents, lang)})
	}
	for _, l := range rep.EquityLines {
		_ = w.Write([]string{csvsafe.Cell("Vastattavaa / Equity"), csvsafe.Cell(l.HeadingFI), csvsafe.Cell(l.HelperEN), money.FormatAmount(l.AmountCents, lang)})
	}
	for _, l := range rep.LiabilityLines {
		_ = w.Write([]string{csvsafe.Cell("Vastattavaa / Liabilities"), csvsafe.Cell(l.HeadingFI), csvsafe.Cell(l.HelperEN), money.FormatAmount(l.AmountCents, lang)})
	}
	_ = w.Write([]string{
		"Vastattavaa / Total",
		csvsafe.Cell("Vastattavaa yhteensä"),
		csvsafe.Cell("Total equity and liabilities"),
		money.FormatAmount(rep.TotalEquityAndLiabilities, lang),
	})
	if s := rep.ScheduleBalances; s != nil {
		for _, item := range []struct {
			fi, en string
			cents  int64
		}{
			{"Käyttöomaisuus, hankintameno", "Fixed assets, gross cost", s.FixedGrossCents},
			{"Kertyneet poistot", "Accumulated depreciation", s.FixedAccumulatedCents},
			{"Käyttöomaisuus, kirjanpitoarvo", "Fixed assets, net book value", s.FixedNetCents},
			{"Jaksotetut ennakkoon maksetut kulut", "Scheduled prepaid expenses", s.PrepaidExpenseCents},
		} {
			_ = w.Write([]string{"Laskelmat / Schedules", item.fi, item.en, money.FormatAmount(item.cents, lang)})
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("write balance sheet csv: %w", err)
	}
	return buf.Bytes(), nil
}

// ExportMonthlyPLCSV renders a 12-month P&L table as UTF-8 CSV.
func ExportMonthlyPLCSV(rep MonthlyPLReport, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	header := make([]string, 0, 15)
	header = append(header, "heading_fi", "helper_en")
	for _, m := range rep.Months {
		header = append(header, m)
	}
	header = append(header, "total_eur")
	_ = w.Write(header)

	for _, r := range rep.Rows {
		row := make([]string, 0, 15)
		row = append(row, csvsafe.Cell(r.HeadingFI), csvsafe.Cell(r.HelperEN))
		for _, c := range r.MonthlyCents {
			row = append(row, money.FormatAmount(c, lang))
		}
		row = append(row, money.FormatAmount(r.TotalCents, lang))
		_ = w.Write(row)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("write monthly pl csv: %w", err)
	}
	return buf.Bytes(), nil
}
