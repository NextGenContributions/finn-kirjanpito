package web

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

type balanceSpecView struct {
	baseView
	Spec     reports.BalanceSpecification
	Controls []reports.BalanceSpecControl
}

func (s *Server) handleBalanceSpecification(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	fail := func(err error) {
		slog.Error("read private balance specification", "year", year, "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
	}
	spec, err := reports.GetBalanceSpecification(r.Context(), s.db, year)
	if err != nil {
		fail(err)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/export.csv") {
		var data bytes.Buffer
		if err := reports.WriteBalanceSpecificationCSV(&data, spec); err != nil {
			fail(err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="private-balance-specification-%d.csv"`, year))
		if _, err := w.Write(data.Bytes()); err != nil {
			slog.Error("send private balance specification CSV", "year", year, "error", err)
		}
		return
	}
	s.render(w, r, http.StatusOK, "balance_specification.html", balanceSpecView{
		baseView: s.newBaseView(r, "balance_spec.title", "yearend"), Spec: spec,
		Controls: []reports.BalanceSpecControl{spec.AR, spec.AP},
	})
}
