package web

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

func int64Str(v int64) string {
	return strconv.FormatInt(v, 10)
}

func parsePathID(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return id, nil
}

func currentUserID(r *http.Request) *int64 {
	if sess, ok := sessionFromContext(r.Context()); ok {
		id := sess.UserID
		return &id
	}
	return nil
}

func todayISO() string {
	return time.Now().UTC().Format("2006-01-02")
}

func defaultDueDateISO() string {
	return time.Now().UTC().AddDate(0, 0, 14).Format("2006-01-02")
}

func writeCSVDownload(w http.ResponseWriter, filename string, data []byte) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// Stage report downloads before sending headers so a failed read never returns a partial report.
func serveReportDownload(w http.ResponseWriter, r *http.Request, contentType string, build func(io.Writer) (string, error)) {
	lang := i18n.DetectLang(r)
	fail := func(err error) {
		if errors.Is(err, reports.ErrBooksExportPeriod) {
			http.Error(w, i18n.T(lang, "reports.books_invalid_period"), http.StatusBadRequest)
			return
		}
		slog.Error("prepare report download", "path", r.URL.Path, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
	}
	file, err := os.CreateTemp("", "finn-report-*")
	if err != nil {
		fail(err)
		return
	}
	defer func() {
		_ = file.Close()
		if removeErr := os.Remove(file.Name()); removeErr != nil {
			slog.Error("remove staged report", "error", removeErr)
		}
	}()
	filename, err := build(file)
	if err != nil {
		fail(err)
		return
	}
	info, err := file.Stat()
	if err != nil {
		fail(err)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		fail(err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Length", int64Str(info.Size()))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		if _, err := io.Copy(w, file); err != nil {
			slog.Error("send report download", "path", r.URL.Path, "error", err)
		}
	}
}
