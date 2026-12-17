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
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type incomeTaxPage struct {
	baseView
	WP         reports.IncomeTaxWorkpaper
	Categories []tax.AdjustmentCategory
	Rate       string
}

func (s *Server) renderIncomeTax(w http.ResponseWriter, r *http.Request, status, year int, errKey string) {
	wp, err := reports.BuildIncomeTaxWorkpaper(r.Context(), s.db, year, time.Now().UTC())
	if err != nil {
		incomeTaxFailure(w, r, err)
		return
	}
	lang := i18n.DetectLang(r)
	wp.Localize(lang)
	view := incomeTaxPage{baseView: s.newBaseView(r, "incometax.title", "yearend"), WP: wp,
		Categories: tax.AdjustmentCategories(), Rate: tax.FormatRatePct(wp.Calc.RateBP)}
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "income_tax.html", view)
}

func (s *Server) handleIncomeTax(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderIncomeTax(w, r, http.StatusOK, year, "")
}

func (s *Server) handleIncomeTaxCSV(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	wp, err := reports.BuildIncomeTaxWorkpaper(r.Context(), s.db, year, time.Now().UTC())
	if err != nil {
		incomeTaxFailure(w, r, err)
		return
	}
	lang := i18n.DetectLang(r)
	wp.Localize(lang)
	body, err := reports.ExportIncomeTaxCSV(wp, lang)
	if err != nil {
		incomeTaxFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="income-tax-workpaper-%d.csv"`, year))
	_, _ = w.Write(body)
}

func (s *Server) handleIncomeTaxWrite(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctx, actor := r.Context(), currentUserID(r)
	formID := func(name string) int64 {
		id, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue(name)), 10, 64)
		return id
	}
	switch r.PathValue("action") {
	case "adjustment-add":
		var base int64
		if base, err = money.ParseEUR(strings.TrimSpace(r.FormValue("base"))); err != nil {
			err = reports.ErrIncomeTaxInvalid
			break
		}
		_, err = reports.AddIncomeTaxAdjustment(ctx, s.db, year, reports.IncomeTaxAdjustmentInput{
			Category: r.FormValue("category"), BaseCents: base, Note: r.FormValue("note")}, actor)
	case "adjustment-remove":
		err = reports.RemoveIncomeTaxAdjustment(ctx, s.db, year, formID("adjustment_id"), actor)
	case "loss-add":
		var amount int64
		lossYear, convErr := strconv.Atoi(strings.TrimSpace(r.FormValue("loss_year")))
		if amount, err = money.ParseEUR(strings.TrimSpace(r.FormValue("amount"))); err != nil || convErr != nil {
			err = reports.ErrIncomeTaxInvalid
			break
		}
		_, err = reports.AddIncomeTaxLoss(ctx, s.db, reports.IncomeTaxLossInput{LossYear: lossYear, AmountCents: amount, Note: r.FormValue("note")}, actor)
	case "loss-remove":
		err = reports.RemoveIncomeTaxLoss(ctx, s.db, formID("loss_id"), actor)
	case "post":
		_, err = reports.PostIncomeTax(ctx, s.db, year, reports.IncomeTaxPostInput{Digest: r.FormValue("digest"),
			PostingDate: r.FormValue("posting_date")}, actor, time.Now().UTC())
	case "reverse":
		_, err = reports.ReverseIncomeTax(ctx, s.db, year, r.FormValue("reason"), actor)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		key, status := incomeTaxErrKey(err)
		if status == http.StatusInternalServerError {
			slog.Error("income tax workpaper", "year", year, "error", err)
		}
		s.renderIncomeTax(w, r, status, year, key)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d/income-tax", year), http.StatusSeeOther)
}

func incomeTaxErrKey(err error) (string, int) {
	switch {
	case errors.Is(err, ledger.ErrAdminRequired):
		return "common.err_admin_required", http.StatusForbidden
	case errors.Is(err, reports.ErrIncomeTaxStale):
		return "incometax.err_stale", http.StatusConflict
	case errors.Is(err, reports.ErrIncomeTaxRecorded):
		return "incometax.err_recorded", http.StatusConflict
	case errors.Is(err, reports.ErrIncomeTaxOrder):
		return "incometax.err_order", http.StatusConflict
	case errors.Is(err, reports.ErrIncomeTaxUnverified):
		return "incometax.err_unverified", http.StatusConflict
	case errors.Is(err, reports.ErrIncomeTaxNotRecorded), errors.Is(err, reports.ErrIncomeTaxNotFound):
		return "incometax.err_not_found", http.StatusNotFound
	case errors.Is(err, reports.ErrIncomeTaxInvalid), errors.Is(err, tax.ErrCorporateAmount):
		return "incometax.err_invalid", http.StatusUnprocessableEntity
	case errors.Is(err, ledger.ErrAccountRole), errors.Is(err, ledger.ErrAccountNotFound):
		return "incometax.err_accounts", http.StatusUnprocessableEntity
	}
	if k := controlErrKey(err); k != "" {
		return k, http.StatusConflict
	}
	return "err.internal", http.StatusInternalServerError
}

func incomeTaxFailure(w http.ResponseWriter, r *http.Request, err error) {
	lang := i18n.DetectLang(r)
	if errors.Is(err, tax.ErrCorpTaxYear) {
		http.Error(w, i18n.T(lang, "incometax.err_tax_year"), http.StatusUnprocessableEntity)
		return
	}
	slog.Error("income tax workpaper", "error", err)
	http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
}
