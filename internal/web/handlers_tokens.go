package web

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

type tokensView struct {
	baseView
	Tokens   []auth.APIToken
	RawToken string
}

func (s *Server) renderTokens(w http.ResponseWriter, r *http.Request, status int, raw, errKey string) {
	sess, _ := sessionFromContext(r.Context())
	items, err := auth.ListAPITokens(r.Context(), s.db, sess.User)
	if err != nil {
		slog.Error("list API tokens", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), 500)
		return
	}
	view := tokensView{baseView: s.newBaseView(r, "tokens.title", "settings"), Tokens: items, RawToken: raw}
	if errKey != "" {
		view.ErrorMsg = i18n.T(view.Lang, errKey)
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, status, "settings_tokens.html", view)
}

func (s *Server) handleTokensGet(w http.ResponseWriter, r *http.Request) {
	s.renderTokens(w, r, http.StatusOK, "", "")
}

func (s *Server) handleTokensCreate(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	days := 0
	var err error
	if r.FormValue("expires_in_days") != "" {
		days, err = strconv.Atoi(r.FormValue("expires_in_days"))
	}
	if err != nil {
		s.renderTokens(w, r, 422, "", "tokens.invalid")
		return
	}
	raw, err := auth.CreateAPIToken(r.Context(), s.db, sess.UserID, r.FormValue("name"), r.FormValue("scope"), days)
	if errors.Is(err, auth.ErrInvalidInput) {
		s.renderTokens(w, r, 422, "", "tokens.invalid")
		return
	}
	if err != nil {
		slog.Error("create API token", "error", err)
		s.renderTokens(w, r, 500, "", "err.internal")
		return
	}
	s.renderTokens(w, r, http.StatusCreated, raw, "")
}

func (s *Server) handleTokensRevoke(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	err = auth.RevokeAPIToken(r.Context(), s.db, sess.User, id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Error("revoke API token", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), 500)
		return
	}
	http.Redirect(w, r, "/settings/tokens", http.StatusSeeOther)
}

func (s *Server) handleTokensRevokeAll(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	if err := auth.RevokeOwnAPITokens(r.Context(), s.db, sess.User); err != nil {
		slog.Error("revoke API tokens", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), 500)
		return
	}
	http.Redirect(w, r, "/settings/tokens", http.StatusSeeOther)
}
