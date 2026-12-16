package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

type yearEndView struct {
	baseView
	Company       invoicing.CompanyProfile
	Status        reports.YearEndStatus
	Assets        []reports.AssetView
	AssetAccounts []ledger.AccountWithBalance
	DepAccounts   []ledger.AccountWithBalance
	Notes         reports.YearEndNotes
	Years         []int
	Today         string
	IsAdmin       bool
}

type yearEndPackView struct {
	baseView
	Company         invoicing.CompanyProfile
	Status          reports.YearEndStatus
	IncomeStatement reports.IncomeStatementReport
	BalanceSheet    reports.BalanceSheetReport
	TrialBalance    reports.TrialBalanceReport
	Notes           reports.YearEndNotes
	Assets          []reports.AssetView
}

func (s *Server) handleYearEndIndex(w http.ResponseWriter, r *http.Request) {
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	fyStartMonth := 1
	if err == nil {
		fyStartMonth = comp.FYStartMonth
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", currentFYYear(fyStartMonth)), http.StatusSeeOther)
}

func (s *Server) handleYearEnd(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderYearEnd(w, r, http.StatusOK, year, "")
}

func (s *Server) renderYearEnd(w http.ResponseWriter, r *http.Request, status int, year int, errKey string) {
	lang := i18n.DetectLang(r)
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for year-end", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	st, err := reports.GetYearEndStatus(r.Context(), s.db, year)
	if err != nil {
		slog.Error("get year-end status", "year", year, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	assets, err := reports.ListAssets(r.Context(), s.db, year, st.FYStartDate, st.FYEndDate)
	if err != nil {
		slog.Error("list year-end assets", "year", year, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	notes, err := reports.GetYearEndNotes(r.Context(), s.db, year)
	if err != nil {
		slog.Error("get year-end notes", "year", year, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	allAccs, _ := ledger.ListAccounts(r.Context(), s.db, false)
	var assetAccs, depAccs []ledger.AccountWithBalance
	for _, a := range allAccs {
		if a.Type == "asset" && !a.IsBank && !a.IsVATAccount && a.Code != "1700" {
			assetAccs = append(assetAccs, a)
		}
		if a.Type == "expense" && (a.Code == "8000" || a.PMAGroup == "depreciation") {
			depAccs = append(depAccs, a)
		}
	}

	view := yearEndView{
		baseView:      s.newBaseView(r, "yearend.title", "yearend"),
		Company:       comp,
		Status:        st,
		Assets:        assets,
		AssetAccounts: assetAccs,
		DepAccounts:   depAccs,
		Notes:         notes,
		Years:         selectableYears(year),
		Today:         todayISO(),
	}
	_, view.IsAdmin = requireAdminUser(r)
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "yearend.html", view)
}

func (s *Server) handleYearEndAssetCreate(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in, parseErr := parseAssetForm(r)
	if parseErr != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_asset")
		return
	}
	if _, err := reports.CreateAsset(r.Context(), s.db, in, currentUserID(r)); err != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_asset")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) handleYearEndAssetUpdate(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	assetID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in, parseErr := parseAssetForm(r)
	if parseErr != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_asset")
		return
	}
	if err := reports.UpdateAsset(r.Context(), s.db, assetID, in, currentUserID(r)); err != nil {
		if errors.Is(err, reports.ErrAssetNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "yearend.err_asset"
		if errors.Is(err, reports.ErrAssetHasDepreciations) {
			errKey = "yearend.err_asset_depreciated"
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) handleYearEndAssetDelete(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	assetID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := reports.DeleteAsset(r.Context(), s.db, assetID, currentUserID(r)); err != nil {
		if errors.Is(err, reports.ErrAssetNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "yearend.err_asset"
		if errors.Is(err, reports.ErrAssetHasDepreciations) {
			errKey = "yearend.err_asset_depreciated"
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) handleYearEndDepreciate(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := reports.PostYearEndDepreciation(r.Context(), s.db, year, currentUserID(r)); err != nil {
		errKey := "err.internal"
		if k := controlErrKey(err); k != "" {
			errKey = k
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) handleYearEndClose(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := reports.PostYearEndClosing(r.Context(), s.db, year, currentUserID(r)); err != nil {
		errKey := "err.internal"
		if k := controlErrKey(err); k != "" {
			errKey = k
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) handleYearEndNotes(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	empAvg, convErr := strconv.Atoi(strings.TrimSpace(r.FormValue("employee_avg")))
	if convErr != nil || empAvg < 0 {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_notes")
		return
	}
	in := reports.YearEndNotes{
		Year:                 year,
		AccountingPrinciples: r.FormValue("accounting_principles"),
		Commitments:          r.FormValue("commitments"),
		RelatedPartyNotes:    r.FormValue("related_party_notes"),
		AuditorNote:          r.FormValue("auditor_note"),
		EmployeeAvg:          empAvg,
	}
	if err := reports.SaveYearEndNotes(r.Context(), s.db, in, currentUserID(r)); err != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_notes")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) handleYearEndLock(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in := reports.SealInput{Note: r.FormValue("note"), DormantAttestation: r.FormValue("dormant_attestation")}
	if err := reports.LockYear(r.Context(), s.db, year, currentUserID(r), in); err != nil {
		if k := controlErrKey(err); k != "" {
			s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, k)
			return
		}
		slog.Error("lock year", "year", year, "error", err)
		s.renderYearEnd(w, r, http.StatusInternalServerError, year, "err.internal")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

// handleYearEndReopen is the controlled reopen of a sealed year (admin, reason, audit).
func (s *Server) handleYearEndReopen(w http.ResponseWriter, r *http.Request) {
	s.yearEndControlled(w, r, func(year int, reason string) error {
		return reports.ReopenYear(r.Context(), s.db, year, currentUserID(r), reason)
	})
}

// handleYearEndReopenClosing is the controlled reopen of a posted closing (admin, reason, audit).
func (s *Server) handleYearEndReopenClosing(w http.ResponseWriter, r *http.Request) {
	s.yearEndControlled(w, r, func(year int, reason string) error {
		_, err := reports.ReopenYearClosing(r.Context(), s.db, year, currentUserID(r), reason)
		return err
	})
}

// handleYearEndDepreciationReverse reverses one posted depreciation entry.
func (s *Server) handleYearEndDepreciationReverse(w http.ResponseWriter, r *http.Request) {
	entryID, err := parsePathID(r, "entry")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := reports.ReverseDepreciation(r.Context(), s.db, entryID, currentUserID(r), r.FormValue("reason")); err != nil {
		errKey := "err.internal"
		if k := controlErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, reports.ErrDepreciationNotFound) {
			http.NotFound(w, r)
			return
		} else {
			slog.Error("reverse depreciation", "entry", entryID, "error", err)
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) yearEndControlled(w http.ResponseWriter, r *http.Request, action func(year int, reason string) error) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	if err := action(year, strings.TrimSpace(r.FormValue("reason"))); err != nil {
		errKey := controlErrKey(err)
		if errKey == "" {
			slog.Error("year-end controlled reopen", "year", year, "error", err)
			errKey = "err.internal"
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", year), http.StatusSeeOther)
}

func (s *Server) handleYearEndPack(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for year-end pack", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	st, err := reports.GetYearEndStatus(r.Context(), s.db, year)
	if err != nil {
		slog.Error("get year-end status for pack", "year", year, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	isRep, err := reports.PMAIncomeStatement(r.Context(), s.db, st.FYStartDate, st.FYEndDate)
	if err != nil {
		slog.Error("get income statement for pack", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	bsRep, err := reports.PMABalanceSheet(r.Context(), s.db, st.FYEndDate)
	if err != nil {
		slog.Error("get balance sheet for pack", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	tbRep, err := reports.BuildTrialBalance(r.Context(), s.db, st.FYEndDate)
	if err != nil {
		slog.Error("get trial balance for pack", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	notes, err := reports.GetYearEndNotes(r.Context(), s.db, year)
	if err != nil {
		slog.Error("get notes for pack", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	assets, _ := reports.ListAssets(r.Context(), s.db, year, st.FYStartDate, st.FYEndDate)

	s.render(w, r, http.StatusOK, "yearend_pack_print.html", yearEndPackView{
		baseView:        s.newBaseView(r, "yearend.pack_title", "yearend"),
		Company:         comp,
		Status:          st,
		IncomeStatement: isRep,
		BalanceSheet:    bsRep,
		TrialBalance:    tbRep,
		Notes:           notes,
		Assets:          assets,
	})
}

func parseYearParam(r *http.Request) (int, error) {
	y, err := strconv.Atoi(strings.TrimSpace(r.PathValue("year")))
	if err != nil || y < 1990 || y > 2200 {
		return 0, errors.New("invalid year")
	}
	return y, nil
}

func parseAssetForm(r *http.Request) (reports.AssetInput, error) {
	costCents, err := money.ParseEUR(r.FormValue("cost"))
	if err != nil {
		return reports.AssetInput{}, err
	}
	salvageCents := int64(0)
	if rawSal := strings.TrimSpace(r.FormValue("salvage")); rawSal != "" {
		salvageCents, err = money.ParseEUR(rawSal)
		if err != nil {
			return reports.AssetInput{}, err
		}
	}
	life, err := strconv.Atoi(strings.TrimSpace(r.FormValue("useful_life_years")))
	if err != nil || life <= 0 {
		return reports.AssetInput{}, errors.New("invalid useful life")
	}
	accID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("account_id")), 10, 64)
	depAccID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("depreciation_account_id")), 10, 64)
	return reports.AssetInput{
		Name:                  r.FormValue("name"),
		AcquiredDate:          r.FormValue("acquired_date"),
		CostCents:             costCents,
		SalvageCents:          salvageCents,
		UsefulLifeYears:       life,
		AccountID:             accID,
		DepreciationAccountID: depAccID,
		DisposedDate:          r.FormValue("disposed_date"),
	}, nil
}
