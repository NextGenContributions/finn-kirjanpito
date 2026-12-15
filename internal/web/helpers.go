package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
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
