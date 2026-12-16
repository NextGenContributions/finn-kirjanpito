package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

func validTheme(theme string) bool {
	return theme == "system" || theme == "light" || theme == "dark"
}

func themeFromCookie(r *http.Request) string {
	c, err := r.Cookie("fk_theme")
	if err == nil && validTheme(c.Value) {
		return c.Value
	}
	return "system"
}

func (s *Server) setThemeCookie(w http.ResponseWriter, theme string) {
	http.SetCookie(w, &http.Cookie{Name: "fk_theme", Value: theme, Path: "/", SameSite: http.SameSiteLaxMode, Secure: s.cfg.CookieSecure, MaxAge: 365 * 24 * 3600})
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) {
	theme := ""
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var input struct {
			Theme string `json:"theme"`
			Next  string `json:"next"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			http.Error(w, i18n.T(i18n.DetectLang(r), "theme.invalid"), http.StatusBadRequest)
			return
		}
		theme = input.Theme
		r.Form = map[string][]string{"next": {input.Next}}
	} else {
		theme = r.FormValue("theme")
	}
	if !validTheme(theme) {
		http.Error(w, i18n.T(i18n.DetectLang(r), "theme.invalid"), http.StatusBadRequest)
		return
	}
	if sess, ok := sessionFromContext(r.Context()); ok {
		if _, err := s.db.ExecContext(r.Context(), `UPDATE users SET theme = ? WHERE id = ?`, theme, sess.UserID); err != nil {
			slog.Error("update theme", "error", err)
			http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
			return
		}
	}
	s.setThemeCookie(w, theme)
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{"theme": theme}); err != nil {
			slog.Error("write theme response", "error", err)
		}
		return
	}
	http.Redirect(w, r, safeRedirectTarget(r), http.StatusSeeOther)
}
