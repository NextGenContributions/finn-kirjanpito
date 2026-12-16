package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

const euSalesMonthPath = "/vat/eu-sales-list/month/"

type euSalesView struct {
	baseView
	Sales      vat.EUSalesList
	Figures    vat.EUSalesFigures
	Changes    []vat.EUSalesChange
	Active     *vat.EUSalesRevision
	Worksheet  vat.EUSalesRevision
	Structured bool
	Today      string
	Guide      string
	Channels   []string
}

func (s *Server) handleEUSalesList(w http.ResponseWriter, r *http.Request) {
	lists, err := vat.ListEUSalesLists(r.Context(), s.db, time.Now().UTC())
	if err != nil {
		s.euSalesHTTPError(w, r, err)
		return
	}
	base := s.newBaseView(r, "eu_sales.title", "vat")
	s.render(w, r, http.StatusOK, "eu_sales_list.html", struct {
		baseView
		Lists []vat.EUSalesList
		Guide string
	}{base, lists, vat.EUSalesVeroGuide(base.Lang)})
}

func (s *Server) handleEUSalesDetail(w http.ResponseWriter, r *http.Request) {
	s.renderEUSalesDetail(w, r, http.StatusOK, "")
}

func (s *Server) renderEUSalesDetail(w http.ResponseWriter, r *http.Request, status int, errKey string) {
	now := time.Now().UTC()
	list, err := vat.ComputeEUSalesList(r.Context(), s.db, r.PathValue("period"), now)
	if err != nil {
		s.euSalesHTTPError(w, r, err)
		return
	}
	base := s.newBaseView(r, "eu_sales.title", "vat")
	view := euSalesView{
		baseView: base, Sales: list, Figures: list.Figures, Changes: list.Pending,
		Active: list.FindRevision(list.Revision), Structured: s.cfg.IlmoitinSoftwareID != "",
		Today: now.Format(time.DateOnly), Guide: vat.EUSalesVeroGuide(base.Lang), Channels: vat.Channels,
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(view.Lang, errKey)
	}
	s.render(w, r, status, "eu_sales_detail.html", view)
}

func (s *Server) handleEUSalesAction(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("period")
	var err error
	switch action := r.PathValue("action"); action {
	case "confirm", "correct":
		revision, parseErr := strconv.Atoi(r.FormValue("revision"))
		if parseErr != nil || revision < 0 {
			s.renderEUSalesDetail(w, r, http.StatusUnprocessableEntity, "eu_sales.err_stale")
			return
		}
		err = vat.ConfirmEUSalesList(r.Context(), s.db, vat.EUSalesConfirmInput{
			Period: code, Revision: revision, InputDigest: r.FormValue("input_digest"),
			Reason: r.FormValue("reason"), Replacement: action == "correct", UserID: currentUserID(r),
		})
	case "submit", "accept":
		receipt, closeReceipt, uploadErr := formReceipt(r)
		if uploadErr != nil {
			s.renderEUSalesDetail(w, r, http.StatusBadRequest, "err.upload")
			return
		}
		defer closeReceipt()
		err = vat.RecordEUSalesEvidence(r.Context(), s.db, s.fileStore, vat.EUSalesEvidenceInput{
			Period: code, Revision: formRevision(r), Accept: action == "accept", Date: r.FormValue("date"),
			Channel: r.FormValue("channel"), Reference: r.FormValue("reference"), Note: r.FormValue("note"),
			Receipt: receipt, UserID: currentUserID(r),
		})
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		if key := euSalesErrKey(err); key != "" && !errors.Is(err, vat.ErrEUSalesPeriod) {
			s.renderEUSalesDetail(w, r, http.StatusUnprocessableEntity, key)
		} else {
			s.euSalesHTTPError(w, r, err)
		}
		return
	}
	http.Redirect(w, r, euSalesMonthPath+code, http.StatusSeeOther)
}

func (s *Server) handleEUSalesExport(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	list, err := vat.ComputeEUSalesList(r.Context(), s.db, r.PathValue("period"), now)
	if err != nil {
		s.euSalesHTTPError(w, r, err)
		return
	}
	var rev int
	if arg := r.URL.Query().Get("revision"); arg != "" {
		rev, err = strconv.Atoi(arg)
		if err != nil || rev < 1 {
			s.euSalesHTTPError(w, r, vat.ErrRevisionNotFound)
			return
		}
	}
	frozen, err := list.ExportRevision(rev)
	if err != nil {
		s.euSalesHTTPError(w, r, err)
		return
	}
	lang := i18n.DetectLang(r)
	var filename, media string
	var content []byte
	switch r.PathValue("format") {
	case "csv":
		filename, media = frozen.WorksheetFilename(), "text/csv; charset=utf-8"
		content, err = vat.ExportEUSalesWorksheet(frozen, lang)
	case "vsralvyv":
		media = "text/plain; charset=us-ascii"
		filename, content, err = vat.ExportEUSalesVSRALVYV(frozen, s.cfg.IlmoitinSoftwareID, now)
	case "print":
		base := s.newBaseView(r, "eu_sales.title", "vat")
		base.IsPrint = true
		s.render(w, r, http.StatusOK, "eu_sales_detail.html", euSalesView{
			baseView: base, Sales: list, Figures: frozen.Figures, Changes: frozen.Changes, Worksheet: frozen,
		})
		return
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.euSalesHTTPError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", media)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	if _, err := w.Write(content); err != nil {
		slog.Error("write EU sales export", "error", err)
	}
}

func euSalesErrKey(err error) string {
	switch {
	case errors.Is(err, vat.ErrEUSalesPeriod):
		return "eu_sales.err_period"
	case errors.Is(err, vat.ErrEUSalesOpen):
		return "eu_sales.err_open"
	case errors.Is(err, vat.ErrEUSalesBlocked):
		return "eu_sales.blocked"
	case errors.Is(err, vat.ErrEUSalesNoSales):
		return "eu_sales.no_sales"
	case errors.Is(err, vat.ErrEUSalesStale):
		return "eu_sales.err_stale"
	case errors.Is(err, vat.ErrEUSalesChange):
		return "eu_sales.err_change"
	case errors.Is(err, vat.ErrEUSalesEvidenceLength):
		return "eu_sales.err_evidence_length"
	case errors.Is(err, vat.ErrInvalidFilingDate):
		return "eu_sales.err_evidence_date"
	case errors.Is(err, vat.ErrEUSalesFileID):
		return "eu_sales.err_file_id"
	case errors.Is(err, vat.ErrEUSalesFilePeriod):
		return "eu_sales.err_file_period"
	case errors.Is(err, vat.ErrEUSalesFileAmount):
		return "eu_sales.err_file_amount"
	default:
		return vatErrKey(err)
	}
}

func (s *Server) euSalesHTTPError(w http.ResponseWriter, r *http.Request, err error) {
	key, status := euSalesErrKey(err), http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, vat.ErrEUSalesPeriod), errors.Is(err, vat.ErrRevisionNotFound):
		status = http.StatusNotFound
	case key == "":
		slog.Error("EU sales list", "period", r.PathValue("period"), "error", err)
		key, status = "err.internal", http.StatusInternalServerError
	}
	http.Error(w, i18n.T(i18n.DetectLang(r), key), status)
}
