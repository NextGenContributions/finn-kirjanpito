package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

type vatListView struct {
	baseView
	VATRegistered bool
	VATPeriodKey  string
	Summaries     []vat.ReturnSummary
	Totals        []vat.StatusTotal
}

type vatDetailView struct {
	baseView
	Summary vat.ReturnSummary
	IsAdmin bool
	// Reported/Info/Unsupported split the box table for the template.
	Reported    []vat.Box
	Info        []vat.Box
	Unsupported []vat.Box
	Confirmed   map[string]int64
	NilField    string
	// Selected is the revision shown in detail (?revision=N, default active).
	Selected       *vat.Revision
	NextStep       string
	Channels       []string
	Today          string
	BankCandidates []vat.BankCandidate
	BankAccounts   []ledger.Account
	DefaultAccount string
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
	summaries, err := vat.ListReturns(r.Context(), s.db, []int{now.Year(), now.Year() - 1}, now)
	if err != nil {
		slog.Error("list vat periods", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, http.StatusOK, "vat_list.html", vatListView{
		baseView:      s.newBaseView(r, "vat.title", "vat"),
		VATRegistered: comp.VATRegistered,
		VATPeriodKey:  vatPeriodLabelKey(comp.VATPeriod),
		Summaries:     summaries,
		Totals:        vat.Totals(summaries),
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
	setPageContextSummary(&pageContext, fmt.Sprintf("%s, field 308 payable %d cents, status=%s, stage=%s, active=%s, outstanding %d cents, settlement=%s, next=%s, variances=%d, confirmed_locally=%t",
		sum.Period.Code, sum.NetPayableCents, sum.Status, sum.Filing.Stage, sum.Filing.ActiveLabel, sum.Filing.OutstandingCents,
		sum.Filing.SettlementState, sum.NextStep(), len(sum.Variances), sum.IsFiled))
	if errKey != "" {
		pageContext.ErrorMsg = i18n.T(lang, errKey)
	}
	_, isAdmin := requireAdminUser(r)
	view := vatDetailView{baseView: pageContext, Summary: sum, IsAdmin: isAdmin, NilField: vat.NilField}
	for _, b := range sum.Boxes {
		switch {
		case b.Field == "":
			if b.Cents != 0 || b.BaseCents != 0 {
				view.Info = append(view.Info, b)
			}
		case b.Supported:
			view.Reported = append(view.Reported, b)
		default:
			view.Unsupported = append(view.Unsupported, b)
		}
	}
	view.NextStep, view.Channels, view.DefaultAccount = sum.NextStep(), vat.Channels, vat.DefaultSettlementAccount
	view.Today = time.Now().UTC().Format(time.DateOnly)
	view.Selected = sum.Filing.Active()
	if n, convErr := strconv.Atoi(r.FormValue("revision")); convErr == nil {
		if rev := sum.Filing.FindRevision(n); rev != nil {
			view.Selected = rev
		}
	}
	if view.Selected != nil {
		view.Confirmed = view.Selected.Fields
	}
	if sum.Filing.CanSettle {
		view.BankAccounts = s.bankAccounts(r)
		if view.BankCandidates, err = vat.SettlementCandidates(r.Context(), s.db, sum.Filing, sum.Period.EndDate); err != nil {
			slog.Error("list vat settlement candidates", "period", period.Code, "error", err)
		}
	}
	s.render(w, r, status, "vat_detail.html", view)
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
		errKey := vatErrKey(err)
		if errKey == "" {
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
	if _, err := vat.ConfirmReturn(r.Context(), s.db, period, currentUserID(r), r.PostFormValue("input_digest")); err != nil {
		errKey := vatErrKey(err)
		if errKey == "" {
			slog.Error("confirm vat return", "period", period.Code, "error", err)
			http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
			return
		}
		s.renderVATDetail(w, r, http.StatusConflict, errKey)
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
