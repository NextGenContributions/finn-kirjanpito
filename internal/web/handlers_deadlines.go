package web

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type deadlineRowView struct {
	ID        int64
	Kind      string
	KindKey   string
	Period    string
	DueDate   string
	Status    string
	DoneAt    string
	DaysLeft  int
	IsOverdue bool
	Href      string
	// FilingStage refines a done VAT deadline: confirmed (locally only),
	// submitted, accepted or legacy_mark.
	FilingStage string
}

type deadlineMonthGroup struct {
	Month string
	Items []deadlineRowView
}

type deadlinesView struct {
	baseView
	VATRegistered bool
	VATPeriodKey  string
	Rows          []deadlineRowView
	Months        []deadlineMonthGroup
	OpenCount     int
	OverdueCount  int
}

func (s *Server) handleDeadlinesList(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	now := time.Now().UTC()
	todayStr := now.Format("2006-01-02")
	todayMidnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for deadlines", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	items, err := tax.SyncDeadlines(r.Context(), s.db, now)
	if err != nil {
		slog.Error("sync deadlines", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	view := deadlinesView{
		baseView:      s.newBaseView(r, "deadlines.title", "deadlines"),
		VATRegistered: comp.VATRegistered,
		VATPeriodKey:  vatPeriodLabelKey(comp.VATPeriod),
	}

	monthMap := make(map[string]*deadlineMonthGroup)
	var monthOrder []string

	for _, d := range items {
		dueT, _ := time.Parse("2006-01-02", d.DueDate)
		daysLeft := int(dueT.Sub(todayMidnight).Hours() / 24)
		isOverdue := d.Status == "open" && d.DueDate < todayStr
		if d.Status == "open" {
			view.OpenCount++
			if isOverdue {
				view.OverdueCount++
			}
		}

		rv := deadlineRowView{
			ID:          d.ID,
			Kind:        d.Kind,
			KindKey:     deadlineKindKey(d.Kind),
			Period:      d.Period,
			DueDate:     d.DueDate,
			Status:      d.Status,
			DoneAt:      d.DoneAt,
			DaysLeft:    daysLeft,
			IsOverdue:   isOverdue,
			Href:        deadlineHref(d.Kind, d.Period),
			FilingStage: d.FilingStage,
		}
		view.Rows = append(view.Rows, rv)

		ym := d.DueDate
		if len(ym) >= 7 {
			ym = ym[:7]
		}
		grp, ok := monthMap[ym]
		if !ok {
			grp = &deadlineMonthGroup{Month: ym}
			monthMap[ym] = grp
			monthOrder = append(monthOrder, ym)
		}
		grp.Items = append(grp.Items, rv)
	}

	for _, ym := range monthOrder {
		view.Months = append(view.Months, *monthMap[ym])
	}

	s.render(w, r, http.StatusOK, "deadlines.html", view)
}

func (s *Server) handleDeadlineToggle(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := tax.ToggleDeadline(r.Context(), s.db, id, currentUserID(r)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, tax.ErrVATDeadlineMustBeFiledFromReturn) {
			http.Error(w, i18n.T(lang, "deadlines.vat_file_from_return"), http.StatusConflict)
			return
		}
		if errors.Is(err, tax.ErrStatutoryDeadlineMustRecordFiling) {
			http.Error(w, i18n.T(lang, "deadlines.statutory_from_year_end"), http.StatusConflict)
			return
		}
		if errors.Is(err, tax.ErrEUSalesDeadlineMustRecordSubmission) {
			http.Error(w, i18n.T(lang, "eu_sales.err_deadline"), http.StatusConflict)
			return
		}
		slog.Error("toggle deadline", "id", id, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/deadlines", http.StatusSeeOther)
}

func deadlineKindKey(kind string) string {
	switch kind {
	case "vat":
		return "deadlines.kind_vat"
	case "6b":
		return "deadlines.kind_6b"
	case "prh":
		return "deadlines.kind_prh"
	case "eu_sales":
		return "deadlines.kind_eu_sales"
	default:
		return "deadlines.kind_vat"
	}
}

func deadlineHref(kind, period string) string {
	switch kind {
	case "vat":
		return "/vat/" + period
	case "6b", "prh":
		return "/year-end/" + period
	case "eu_sales":
		return euSalesMonthPath + period
	default:
		return "/deadlines"
	}
}
