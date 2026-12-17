package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type assetsPage struct {
	baseView
	Year, Life                     int
	Years                          []int
	Assets                         []reports.AssetView
	CostAccounts, Contra, Expenses []ledger.AccountWithBalance
	Selected                       reports.AssetView
	Today                          string
}

func (s *Server) handleAssets(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	comp, err := invoicing.LoadCompanyProfile(ctx, s.db)
	if err != nil {
		scheduleFailure(w, r, err)
		return
	}
	year := resolveFYYear(r.URL.Query().Get("year"), comp.FYStartMonth)
	start, end := tax.FinancialYearBounds(year, comp.FYStartMonth)
	assets, err := reports.ListAssets(ctx, s.db, year, start.Format(time.DateOnly), end.Format(time.DateOnly))
	if err != nil {
		scheduleFailure(w, r, err)
		return
	}
	view := assetsPage{baseView: s.newBaseView(r, "yearend.assets_title", "assets"),
		Year: year, Years: selectableYears(year), Assets: assets, Life: 4, Today: time.Now().Format(time.DateOnly)}
	if view.IsAdmin {
		accounts, accountErr := ledger.ListAccounts(ctx, s.db, false)
		if accountErr != nil {
			scheduleFailure(w, r, accountErr)
			return
		}
		for _, a := range accounts {
			switch {
			case a.Role == ledger.RoleFixed:
				if a.Code != "1239" && a.Code != "1259" {
					view.CostAccounts = append(view.CostAccounts, a)
				}
				if a.Code != "1230" && a.Code != "1250" {
					view.Contra = append(view.Contra, a)
				}
			case a.Role == ledger.RoleExpense && a.PMAGroup == "depreciation":
				view.Expenses = append(view.Expenses, a)
			}
		}
	}
	if raw := r.URL.Query().Get("edit"); raw != "" {
		edit, _ := strconv.ParseInt(raw, 10, 64)
		for _, a := range assets {
			if a.ID == edit {
				view.Selected, view.Life = a, a.UsefulLifeYears
				break
			}
		}
		if view.Selected.ID == 0 {
			scheduleFailure(w, r, reports.ErrAssetNotFound)
			return
		}
	}
	s.render(w, r, http.StatusOK, "assets.html", view)
}

func (s *Server) handleAssetWrite(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), currentUserID(r)
	year, err := strconv.Atoi(r.FormValue("year"))
	if err != nil || year < 1990 || year > 2200 {
		scheduleFailure(w, r, ledger.ErrInvalidDate)
		return
	}
	id, err := scheduleFormID(r, "asset_id")
	if err != nil {
		scheduleFailure(w, r, err)
		return
	}
	switch r.PathValue("action") {
	case "save":
		in, parseErr := parseAssetForm(r)
		if parseErr != nil {
			err = fmt.Errorf("%w: %w", reports.ErrInvalidAsset, parseErr)
		} else if id == 0 {
			_, err = reports.CreateAsset(ctx, s.db, in, actor)
		} else {
			err = reports.UpdateAsset(ctx, s.db, id, in, actor)
		}
	case "post-depreciation":
		_, err = reports.PostYearEndDepreciation(ctx, s.db, year, actor)
	case "dispose":
		var proceeds int64
		proceeds, err = scheduleFormAmount(r, "proceeds")
		if err == nil {
			var postingID int64
			postingID, err = scheduleFormID(r, "proceeds_posting_id")
			if err == nil {
				_, err = reports.DisposeAsset(ctx, s.db, reports.DisposalInput{AssetID: id, Date: r.FormValue("date"),
					ProceedsCents: proceeds, ProceedsPostingID: postingID,
					NonVATBankSale: r.FormValue("non_vat_bank_sale") == "on", Reference: r.FormValue("reference")}, actor)
			}
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		scheduleFailure(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/assets?year=%d", year), http.StatusSeeOther)
}

type accrualsPage struct {
	baseView
	Schedules  []ledger.AccrualSchedule
	Run        *ledger.AccrualRun
	SourceKind string
	SourceLine int64
	Today      string
}

func (s *Server) renderAccruals(w http.ResponseWriter, r *http.Request, run *ledger.AccrualRun) {
	schedules, err := ledger.ListAccruals(r.Context(), s.db, 0, "", "")
	if err != nil {
		scheduleFailure(w, r, err)
		return
	}
	kind := r.URL.Query().Get("source_kind")
	line, _ := strconv.ParseInt(r.URL.Query().Get("source_line_id"), 10, 64)
	if kind != ledger.SourceManual && kind != ledger.SourcePurchaseInvoice && kind != ledger.SourceSalesInvoice || line <= 0 {
		kind, line = "", 0
	}
	for _, a := range schedules {
		if a.SourceKind == kind && a.SourceLine == line {
			http.Redirect(w, r, fmt.Sprintf("/accruals#schedule-%d", a.ID), http.StatusSeeOther)
			return
		}
	}
	view := accrualsPage{baseView: s.newBaseView(r, "schedules.accruals", "accruals"),
		Schedules: schedules, Run: run, SourceKind: kind, SourceLine: line, Today: time.Now().Format(time.DateOnly)}
	s.render(w, r, http.StatusOK, "accruals.html", view)
}

func (s *Server) handleAccruals(w http.ResponseWriter, r *http.Request) {
	s.renderAccruals(w, r, nil)
}

func (s *Server) handleAccrualWrite(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), currentUserID(r)
	id, err := scheduleFormID(r, "schedule_id")
	if err != nil {
		scheduleFailure(w, r, err)
		return
	}
	switch r.PathValue("action") {
	case "create":
		var in ledger.AccrualInput
		in, err = parseAccrualForm(r)
		if err == nil {
			id, err = ledger.CreateAccrual(ctx, s.db, in, actor)
		}
	case "run":
		var out ledger.AccrualRun
		out, err = ledger.RunAccrual(ctx, s.db, id, r.FormValue("through_date"), actor)
		if err == nil {
			s.renderAccruals(w, r, &out)
			return
		}
	case "cancel":
		_, err = ledger.CancelAccrual(ctx, s.db, id, r.FormValue("date"), r.FormValue("reason"), actor)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		scheduleFailure(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/accruals#schedule-%d", id), http.StatusSeeOther)
}

func parseAccrualForm(r *http.Request) (ledger.AccrualInput, error) {
	line, err := scheduleFormID(r, "source_line_id")
	if err != nil || line == 0 {
		return ledger.AccrualInput{}, ledger.ErrInvalidAccrual
	}
	months := 0
	if raw := r.FormValue("months"); raw != "" {
		months, err = strconv.Atoi(raw)
		if err != nil || months <= 0 {
			return ledger.AccrualInput{}, ledger.ErrInvalidAccrual
		}
	}
	amount, err := scheduleFormAmount(r, "amount")
	if err != nil || amount < 0 || amount == 0 && r.FormValue("amount") != "" {
		return ledger.AccrualInput{}, ledger.ErrInvalidAccrual
	}
	ends := strings.FieldsFunc(r.FormValue("period_ends"), func(r rune) bool { return r == ',' || r == '\n' })
	for i := range ends {
		ends[i] = strings.TrimSpace(ends[i])
	}
	return ledger.AccrualInput{SourceKind: r.FormValue("source_kind"), SourceLine: line, AmountCents: amount,
		Template: r.FormValue("template"), StartDate: r.FormValue("start_date"), EndDate: r.FormValue("end_date"), Months: months, PeriodEnds: ends}, nil
}

func scheduleFormID(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.FormValue(name))
	if raw == "" || raw == "0" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 0 {
		return 0, reports.ErrInvalidAsset
	}
	return id, nil
}

func scheduleFormAmount(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.FormValue(name))
	if raw == "" {
		return 0, nil
	}
	amount, err := money.ParseEUR(raw)
	if err != nil {
		return 0, reports.ErrInvalidAsset
	}
	return amount, nil
}

func scheduleFailure(w http.ResponseWriter, r *http.Request, err error) {
	lang := i18n.DetectLang(r)
	key, status := "", http.StatusBadRequest
	switch {
	case errors.Is(err, ledger.ErrAdminRequired):
		key, status = "schedules.admin", http.StatusForbidden
	case errors.Is(err, ledger.ErrPeriodLocked):
		lock, _ := ledger.AsLockError(err)
		http.Error(w, i18n.T(lang, "schedules.locked", lock.Date, lock.Period), http.StatusConflict)
		return
	case errors.Is(err, ledger.ErrAccrualNotFound), errors.Is(err, reports.ErrAssetNotFound):
		key, status = "schedules.not_found", http.StatusNotFound
	case errors.Is(err, ledger.ErrAccrualSource), errors.Is(err, ledger.ErrAccrualComplete):
		key, status = "schedules.accrual_conflict", http.StatusConflict
	case errors.Is(err, ledger.ErrAssetYearFrozen), errors.Is(err, reports.ErrAssetHasDepreciations), errors.Is(err, reports.ErrAssetDisposed):
		key, status = "schedules.frozen", http.StatusConflict
	case errors.Is(err, reports.ErrDepreciationOrder):
		key, status = "schedules.order", http.StatusConflict
	case errors.Is(err, ledger.ErrAccountRole), errors.Is(err, ledger.ErrAccountNotFound), errors.Is(err, ledger.ErrArchivedAccount), errors.Is(err, ledger.ErrChartMapping):
		key = "schedules.invalid_account"
	case errors.Is(err, ledger.ErrInvalidAccrual):
		key = "schedules.invalid_accrual"
	case errors.Is(err, ledger.ErrReasonRequired), errors.Is(err, ledger.ErrInvalidDate), errors.Is(err, reports.ErrInvalidAsset):
		key = "schedules.invalid_input"
	default:
		slog.Error("accounting schedule", "error", err)
		key, status = "err.internal", http.StatusInternalServerError
	}
	http.Error(w, i18n.T(lang, key), status)
}
