package web

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

func (s *Server) handleFileGet(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	v, err := files.GetVoucher(r.Context(), s.db, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		slog.Error("get voucher", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}

	if v.JournalEntryID == nil {
		var allowed bool
		if err = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(
			SELECT 1 FROM purchase_documents p JOIN purchase_drafts d ON d.id=p.draft_id
			WHERE p.voucher_id=? AND d.owner_id=? AND p.removed_at IS NULL AND d.status='staged')
			OR EXISTS (SELECT 1 FROM purchase_invoices WHERE voucher_id=?)
			OR EXISTS (SELECT 1 FROM vat_return_submissions WHERE receipt_voucher_id=? OR acceptance_voucher_id=?)`,
			id, currentUserID(r), id, id, id).Scan(&allowed); err != nil {
			slog.Error("check staged receipt", "error", err)
			http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
			return
		}
		if !allowed {
			http.NotFound(w, r)
			return
		}
	}
	f, err := s.fileStore.Open(v.Path)
	if err != nil {
		slog.Error("open voucher file", "id", id, "error", err)
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	safeName := strings.ReplaceAll(filepath.Base(v.Filename), `"`, "")
	if safeName == "" {
		safeName = fmt.Sprintf("voucher-%d", id)
	}

	w.Header().Set("Content-Type", v.MIME)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, safeName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}
