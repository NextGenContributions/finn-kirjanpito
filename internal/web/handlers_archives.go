package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

const (
	maxArchiveUpload       = 256 << 20 // Includes multipart framing.
	archiveMultipartMemory = 1 << 20
	webExportBuildTimeout  = 25 * time.Second // Leave time to reply before the server's 30-second write deadline.
)

type yearArchivesView struct {
	baseView
	Company         invoicing.CompanyProfile
	Year            int
	Retention       reports.RetentionItem
	WithinRetention bool
	Archives        []reports.YearArchiveRecord
	IsAdmin         bool
	SuccessMsg      string
	Report          *reports.ArchiveReport
	ReportSubject   string
	ReportNote      string
}

func (s *Server) renderYearArchives(w http.ResponseWriter, r *http.Request, status, year int, errKey string, view yearArchivesView) {
	lang := i18n.DetectLang(r)
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for archives", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	list, err := reports.ListYearArchives(r.Context(), s.db, year)
	if err != nil {
		slog.Error("list year archives", "year", year, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	_, isAdmin := requireAdminUser(r)
	view.baseView = s.newBaseView(r, "archive.title", "yearend")
	view.Company, view.Year, view.Archives, view.IsAdmin = comp, year, list, isAdmin
	view.Retention = reports.ComputeRetentionDates(year, comp.FYStartMonth)
	view.WithinRetention = time.Now().UTC().Format(time.DateOnly) <= view.Retention.StatementsDeletableDate
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	switch r.URL.Query().Get("saved") {
	case "created":
		view.SuccessMsg = i18n.T(lang, "archive.saved_created")
	case "deleted":
		view.SuccessMsg = i18n.T(lang, "archive.saved_deleted")
	}
	s.render(w, r, status, "year_archives.html", view)
}

func (s *Server) handleYearArchives(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderYearArchives(w, r, http.StatusOK, year, "", yearArchivesView{})
}

func (s *Server) handleYearArchiveCreate(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), webExportBuildTimeout)
	defer cancel()
	if _, err := reports.CreateYearArchive(ctx, s.db, s.fileStore, s.cfg.DataDir, year, currentUserID(r), time.Now()); err != nil {
		slog.Error("create year archive", "year", year, "error", err)
		s.renderYearArchives(w, r, http.StatusInternalServerError, year, "err.internal", yearArchivesView{})
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d/archives?saved=created", year), http.StatusSeeOther)
}

// yearArchiveFromPath loads the archive named in the URL, checking that it
// belongs to the year in the URL.
func (s *Server) yearArchiveFromPath(w http.ResponseWriter, r *http.Request) (int, reports.YearArchiveRecord, bool) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return 0, reports.YearArchiveRecord{}, false
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return 0, reports.YearArchiveRecord{}, false
	}
	rec, err := reports.GetYearArchive(r.Context(), s.db, id)
	if errors.Is(err, reports.ErrArchiveNotFound) || err == nil && rec.Year != year {
		http.NotFound(w, r)
		return 0, reports.YearArchiveRecord{}, false
	}
	if err != nil {
		slog.Error("load year archive", "id", id, "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return 0, reports.YearArchiveRecord{}, false
	}
	return year, rec, true
}

func (s *Server) handleYearArchiveDownload(w http.ResponseWriter, r *http.Request) {
	year, rec, ok := s.yearArchiveFromPath(w, r)
	if !ok {
		return
	}
	f, err := reports.OpenYearArchive(s.cfg.DataDir, rec)
	switch {
	case errors.Is(err, reports.ErrArchiveNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, reports.ErrArchiveChanged):
		s.renderYearArchives(w, r, http.StatusConflict, year, "archive.err_changed", yearArchivesView{})
		return
	case err != nil:
		slog.Error("open year archive", "id", rec.ID, "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, rec.Filename))
	w.Header().Set("Content-Length", fmt.Sprint(rec.SizeBytes))
	if _, err := io.Copy(w, f); err != nil {
		slog.Error("send year archive", "id", rec.ID, "error", err)
	}
}

func (s *Server) handleYearArchiveVerify(w http.ResponseWriter, r *http.Request) {
	year, rec, ok := s.yearArchiveFromPath(w, r)
	if !ok {
		return
	}
	report, err := reports.VerifyStoredYearArchive(s.cfg.DataDir, rec)
	if errors.Is(err, reports.ErrArchiveNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Error("verify year archive", "id", rec.ID, "error", err)
		s.renderYearArchives(w, r, http.StatusInternalServerError, year, "err.internal", yearArchivesView{})
		return
	}
	s.renderYearArchives(w, r, http.StatusOK, year, "", yearArchivesView{Report: &report, ReportSubject: rec.Filename})
}

// handleYearArchiveVerifyUpload verifies an archive file supplied by the
// user (for example a restored copy). The file is not stored.
func (s *Server) handleYearArchiveVerifyUpload(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	lang := i18n.DetectLang(r)
	if parseErr := r.ParseMultipartForm(archiveMultipartMemory); parseErr != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(parseErr, &tooLarge) {
			http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
			return
		}
		s.renderYearArchives(w, r, http.StatusUnprocessableEntity, year, "archive.err_upload", yearArchivesView{})
		return
	}
	file, header, err := r.FormFile("archive")
	if err != nil || header.Size <= 0 || header.Size > maxArchiveUpload {
		s.renderYearArchives(w, r, http.StatusUnprocessableEntity, year, "archive.err_upload", yearArchivesView{})
		return
	}
	defer file.Close()
	report := reports.VerifyYearArchive(file, header.Size)
	view := yearArchivesView{Report: &report, ReportSubject: header.Filename}
	if report.ArchiveChecksum != "" {
		rec, found, findErr := reports.FindYearArchiveByChecksum(r.Context(), s.db, report.ArchiveChecksum)
		switch {
		case findErr != nil:
			slog.Error("find archive by checksum", "error", findErr)
		case found:
			view.ReportNote = i18n.T(lang, "archive.report_recorded", rec.ID, rec.CreatedAt)
		default:
			view.ReportNote = i18n.T(lang, "archive.report_unrecorded")
		}
	}
	s.renderYearArchives(w, r, http.StatusOK, year, "", view)
}

func (s *Server) handleYearArchiveDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	year, rec, ok := s.yearArchiveFromPath(w, r)
	if !ok {
		return
	}
	err := reports.DeleteYearArchive(r.Context(), s.db, s.cfg.DataDir, rec.ID, currentUserID(r), strings.TrimSpace(r.FormValue("reason")), time.Now())
	switch {
	case err == nil:
		http.Redirect(w, r, fmt.Sprintf("/year-end/%d/archives?saved=deleted", year), http.StatusSeeOther)
	case errors.Is(err, reports.ErrArchiveDeleteReason):
		s.renderYearArchives(w, r, http.StatusUnprocessableEntity, year, "archive.err_reason", yearArchivesView{})
	case errors.Is(err, reports.ErrArchiveAdminOnly):
		s.renderForbidden(w, r)
	case errors.Is(err, reports.ErrArchiveNotFound):
		http.NotFound(w, r)
	default:
		slog.Error("delete year archive", "id", rec.ID, "error", err)
		s.renderYearArchives(w, r, http.StatusInternalServerError, year, "err.internal", yearArchivesView{})
	}
}
