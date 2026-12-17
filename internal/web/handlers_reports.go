package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type trialBalanceView struct {
	baseView
	Company invoicing.CompanyProfile
	AsOf    string
	Report  reports.TrialBalanceReport
	Year    int
}

type incomeStatementView struct {
	baseView
	Company invoicing.CompanyProfile
	Year    int
	Years   []int
	Report  reports.IncomeStatementReport
}

type balanceSheetView struct {
	baseView
	Company invoicing.CompanyProfile
	AsOf    string
	Report  reports.BalanceSheetReport
}

type monthlyPLView struct {
	baseView
	Company invoicing.CompanyProfile
	Year    int
	Years   []int
	Report  reports.MonthlyPLReport
}

func (s *Server) handleReportsIndex(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/reports/trial-balance", http.StatusSeeOther)
}

func (s *Server) handleReportTrialBalance(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	asOf := strings.TrimSpace(r.URL.Query().Get("as_of"))
	if asOf != "" {
		if _, err := time.Parse("2006-01-02", asOf); err != nil {
			asOf = ""
		}
	}

	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for trial balance", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	rep, err := reports.BuildTrialBalance(r.Context(), s.db, asOf)
	if err != nil {
		slog.Error("build trial balance", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("format") == "csv" {
		csvBytes, csvErr := reports.ExportTrialBalanceCSV(rep, lang)
		if csvErr != nil {
			slog.Error("export trial balance csv", "error", csvErr)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		writeCSVDownload(w, "trial-balance.csv", csvBytes)
		return
	}

	s.render(w, r, http.StatusOK, "report_trial_balance.html", trialBalanceView{
		baseView: s.newBaseView(r, "reports.tb_title", "reports"),
		Company:  comp,
		AsOf:     asOf,
		Report:   rep,
		Year:     currentFYYear(comp.FYStartMonth),
	})
}

func (s *Server) handleReportBooksExport(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var year int
	if raw := query.Get("year"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n == 0 {
			http.Error(w, i18n.T(i18n.DetectLang(r), "reports.books_invalid_period"), http.StatusBadRequest)
			return
		}
		year = n
	}
	if format := query.Get("format"); format != "" && format != "zip" {
		http.Error(w, i18n.T(i18n.DetectLang(r), "reports.books_invalid_format"), http.StatusBadRequest)
		return
	}
	request := reports.BooksExportRequest{Year: year, FromDate: query.Get("from"), ToDate: query.Get("to")}
	serveReportDownload(w, r, "application/zip", func(dst io.Writer) (string, error) {
		ctx, cancel := context.WithTimeout(r.Context(), webExportBuildTimeout)
		defer cancel()
		return reports.WriteBooksExport(ctx, s.db, dst, request, time.Now())
	})
}

func (s *Server) handleReportIncomeStatement(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for income statement", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	year := resolveFYYear(r.URL.Query().Get("year"), comp.FYStartMonth)
	fyStart, fyEnd := tax.FinancialYearBounds(year, comp.FYStartMonth)
	fromDate := strings.TrimSpace(r.URL.Query().Get("from"))
	toDate := strings.TrimSpace(r.URL.Query().Get("to"))
	if fromDate == "" || toDate == "" {
		fromDate = fyStart.Format("2006-01-02")
		toDate = fyEnd.Format("2006-01-02")
	}

	rep, err := reports.PMAIncomeStatement(r.Context(), s.db, fromDate, toDate)
	if err != nil {
		if writeChartReportError(w, lang, err) {
			return
		}
		slog.Error("build pma income statement", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("format") == "csv" {
		csvBytes, csvErr := reports.ExportIncomeStatementCSV(rep, lang)
		if csvErr != nil {
			slog.Error("export income statement csv", "error", csvErr)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		writeCSVDownload(w, "income-statement-"+strconv.Itoa(year)+".csv", csvBytes)
		return
	}

	s.render(w, r, http.StatusOK, "report_income_statement.html", incomeStatementView{
		baseView: s.newBaseView(r, "reports.is_title", "reports"),
		Company:  comp,
		Year:     year,
		Years:    selectableYears(year),
		Report:   rep,
	})
}

func (s *Server) handleReportBalanceSheet(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for balance sheet", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	asOf := strings.TrimSpace(r.URL.Query().Get("as_of"))
	if asOf == "" {
		_, fyEnd := tax.FinancialYearBounds(currentFYYear(comp.FYStartMonth), comp.FYStartMonth)
		asOf = fyEnd.Format("2006-01-02")
	} else if _, pErr := time.Parse("2006-01-02", asOf); pErr != nil {
		_, fyEnd := tax.FinancialYearBounds(currentFYYear(comp.FYStartMonth), comp.FYStartMonth)
		asOf = fyEnd.Format("2006-01-02")
	}

	rep, err := reports.PMABalanceSheet(r.Context(), s.db, asOf)
	if err != nil {
		if writeChartReportError(w, lang, err) {
			return
		}
		slog.Error("build pma balance sheet", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("format") == "csv" {
		csvBytes, csvErr := reports.ExportBalanceSheetCSV(rep, lang)
		if csvErr != nil {
			slog.Error("export balance sheet csv", "error", csvErr)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		writeCSVDownload(w, "balance-sheet-"+asOf+".csv", csvBytes)
		return
	}

	s.render(w, r, http.StatusOK, "report_balance_sheet.html", balanceSheetView{
		baseView: s.newBaseView(r, "reports.bs_title", "reports"),
		Company:  comp,
		AsOf:     asOf,
		Report:   rep,
	})
}

func (s *Server) handleReportMonthlyPL(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for monthly pl", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	year := resolveFYYear(r.URL.Query().Get("year"), comp.FYStartMonth)
	rep, err := reports.MonthlyPL(r.Context(), s.db, year, comp.FYStartMonth)
	if err != nil {
		if writeChartReportError(w, lang, err) {
			return
		}
		slog.Error("build monthly pl", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("format") == "csv" {
		csvBytes, csvErr := reports.ExportMonthlyPLCSV(rep, lang)
		if csvErr != nil {
			slog.Error("export monthly pl csv", "error", csvErr)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		writeCSVDownload(w, "monthly-pl-"+strconv.Itoa(year)+".csv", csvBytes)
		return
	}

	s.render(w, r, http.StatusOK, "report_monthly_pl.html", monthlyPLView{
		baseView: s.newBaseView(r, "reports.monthly_title", "reports"),
		Company:  comp,
		Year:     year,
		Years:    selectableYears(year),
		Report:   rep,
	})
}

func writeChartReportError(w http.ResponseWriter, lang string, err error) bool {
	if !errors.Is(err, ledger.ErrChartMapping) {
		return false
	}
	http.Error(w, i18n.T(lang, "accounts.chart_invalid")+" "+err.Error(), http.StatusUnprocessableEntity)
	return true
}

func currentFYYear(fyStartMonth int) int {
	now := time.Now().UTC()
	if fyStartMonth < 1 || fyStartMonth > 12 {
		fyStartMonth = 1
	}
	y := now.Year()
	if int(now.Month()) < fyStartMonth {
		y--
	}
	return y
}

func resolveFYYear(raw string, fyStartMonth int) int {
	if y, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && y >= 1990 && y <= 2200 {
		return y
	}
	return currentFYYear(fyStartMonth)
}

func selectableYears(selected int) []int {
	nowY := time.Now().UTC().Year()
	minY := nowY - 2
	maxY := nowY + 1
	if selected < minY {
		minY = selected
	}
	if selected > maxY {
		maxY = selected
	}
	var years []int
	for y := maxY; y >= minY; y-- {
		years = append(years, y)
	}
	return years
}
