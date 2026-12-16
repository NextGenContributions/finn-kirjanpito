package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

type vatListView struct {
	baseView
	VATRegistered bool
	VATPeriodKey  string
	Summaries     []vat.ReturnSummary
}

type vatDetailView struct {
	baseView
	Summary vat.ReturnSummary
	IsAdmin bool
}

func (s *Server) handleVATList(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	comp, err := tax.LoadCalendar(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for vat list", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	now := time.Now().UTC()
	periods, err := comp.Periods([]int{now.Year(), now.Year() - 1}, now)
	if err != nil {
		slog.Error("list vat periods", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	summaries := make([]vat.ReturnSummary, 0, len(periods))
	for _, p := range periods {
		sum, cErr := vat.ComputeReturn(r.Context(), s.db, p, now)
		if cErr != nil {
			slog.Error("compute vat period", "period", p.Code, "error", cErr)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		summaries = append(summaries, sum)
	}

	s.render(w, r, http.StatusOK, "vat_list.html", vatListView{
		baseView:      s.newBaseView(r, "vat.title", "vat"),
		VATRegistered: comp.VATRegistered,
		VATPeriodKey:  vatPeriodLabelKey(comp.VATPeriod),
		Summaries:     summaries,
	})
}

func (s *Server) handleVATDetail(w http.ResponseWriter, r *http.Request) {
	s.renderVATDetail(w, r, http.StatusOK, "")
}

func (s *Server) renderVATDetail(w http.ResponseWriter, r *http.Request, status int, errKey string) {
	lang := i18n.DetectLang(r)
	period, err := vat.ParsePeriod(r.Context(), s.db, r.PathValue("period"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sum, err := vat.ComputeReturn(r.Context(), s.db, period, time.Now().UTC())
	if err != nil {
		slog.Error("compute vat return", "period", period.Code, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	pageContext := s.newBaseView(r, "vat.detail_title", "vat")
	setPageContextSummary(&pageContext, fmt.Sprintf("%s, net payable %d cents, filed=%t", sum.Period, sum.NetPayableCents, sum.IsFiled))
	if errKey != "" {
		pageContext.ErrorMsg = i18n.T(lang, errKey)
	}
	_, isAdmin := requireAdminUser(r)
	s.render(w, r, status, "vat_detail.html", vatDetailView{
		baseView: pageContext,
		Summary:  sum,
		IsAdmin:  isAdmin,
	})
}

// handleVATReopen is the controlled reopen of a filed VAT return: admin only,
// with a reason; it releases only this return's VAT filing locks.
func (s *Server) handleVATReopen(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	code := r.PathValue("period")
	if err := vat.ReopenFiledPeriod(r.Context(), s.db, code, currentUserID(r), r.FormValue("reason")); err != nil {
		errKey := controlErrKey(err)
		if errors.Is(err, vat.ErrNotFiled) {
			errKey = "vat.err_not_filed"
		} else if errKey == "" {
			slog.Error("reopen vat period", "period", code, "error", err)
			errKey = "err.internal"
		}
		s.renderVATDetail(w, r, http.StatusUnprocessableEntity, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/vat/%s", code), http.StatusSeeOther)
}

func (s *Server) handleVATFile(w http.ResponseWriter, r *http.Request) {
	period, err := vat.ParsePeriod(r.Context(), s.db, r.PathValue("period"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := vat.MarkPeriodFiled(r.Context(), s.db, period, currentUserID(r)); err != nil {
		if errors.Is(err, vat.ErrFilingConflict) {
			http.Error(w, i18n.T(i18n.DetectLang(r), "vat.filing_conflict"), http.StatusConflict)
			return
		}
		if errors.Is(err, vat.ErrUnclassifiedVAT) {
			http.Error(w, i18n.T(i18n.DetectLang(r), "vat.unclassified_notice"), http.StatusConflict)
			return
		}
		slog.Error("mark vat period filed", "period", period.Code, "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/vat/%s", period.Code), http.StatusSeeOther)
}

func (s *Server) handleVATCSV(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	period, err := vat.ParsePeriod(r.Context(), s.db, r.PathValue("period"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sum, err := vat.ComputeReturn(r.Context(), s.db, period, time.Now().UTC())
	if err != nil {
		slog.Error("compute vat csv", "period", period.Code, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	csvBytes, err := vat.ExportCSV(sum, lang)
	if err != nil {
		slog.Error("export vat csv", "period", period.Code, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	writeCSVDownload(w, "vat-"+period.Code+".csv", csvBytes)
}

func vatPeriodLabelKey(p string) string {
	switch p {
	case "quarterly":
		return "setup.vat_period_quarterly"
	case "annual":
		return "setup.vat_period_annual"
	default:
		return "setup.vat_period_monthly"
	}
}
