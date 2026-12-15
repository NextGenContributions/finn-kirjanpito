package web

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

type loginView struct {
	baseView
	Email string
}

func (s *Server) newBaseView(r *http.Request, titleKey, activeNav string) baseView {
	lang := i18n.DetectLang(r)
	bv := baseView{
		Lang:        lang,
		TitleKey:    titleKey,
		Version:     s.version,
		CSRFToken:   csrfFromContext(r.Context()),
		ActiveNav:   activeNav,
		CurrentPath: r.URL.RequestURI(),
	}
	if sess, ok := sessionFromContext(r.Context()); ok {
		bv.Authenticated = true
		bv.UserName = sess.User.Name
		bv.UserRole = sess.User.Role
		bv.CSRFToken = sess.CSRFToken
	}
	return bv
}

func (s *Server) setSessionCookie(w http.ResponseWriter, rawToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.CookieSecure,
		MaxAge:   int(auth.SessionTTL.Seconds()),
	})
}

func (s *Server) handleLang(w http.ResponseWriter, r *http.Request) {
	lang := i18n.Normalize(r.FormValue("lang"))
	http.SetCookie(w, &http.Cookie{
		Name:     i18n.CookieName,
		Value:    lang,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.CookieSecure,
		MaxAge:   365 * 24 * 3600,
	})
	http.Redirect(w, r, safeRedirectTarget(r), http.StatusSeeOther)
}

func safeRedirectTarget(r *http.Request) string {
	candidates := []string{
		strings.TrimSpace(r.FormValue("next")),
		strings.TrimSpace(r.Header.Get("Referer")),
	}
	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
			return raw
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if u.Host != "" && strings.EqualFold(u.Host, r.Host) {
			path := u.Path
			if path == "" {
				path = "/"
			}
			if u.RawQuery != "" {
				path += "?" + u.RawQuery
			}
			if strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
				return path
			}
		}
	}
	return "/"
}

func (s *Server) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := sessionFromContext(r.Context()); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "login.html", loginView{
		baseView: s.newBaseView(r, "login.title", ""),
	})
}

func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")
	ip := clientIP(r)

	view := loginView{
		baseView: s.newBaseView(r, "login.title", ""),
		Email:    email,
	}

	if !s.limiter.Allow(ip, email) {
		view.ErrorMsg = i18n.T(lang, "login.error_rate_limit")
		s.render(w, r, http.StatusTooManyRequests, "login.html", view)
		return
	}

	u, err := auth.Authenticate(r.Context(), s.db, email, password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			s.limiter.RecordFailure(ip, email)
			view.ErrorMsg = i18n.T(lang, "login.error_invalid")
			s.render(w, r, http.StatusUnauthorized, "login.html", view)
			return
		}
		slog.Error("authenticate user", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "login.html", view)
		return
	}

	s.limiter.Reset(ip, email)

	rawToken, _, err := auth.CreateSession(r.Context(), s.db, u.ID)
	if err != nil {
		slog.Error("create session", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "login.html", view)
		return
	}

	s.setSessionCookie(w, rawToken)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if err := auth.DeleteSession(r.Context(), s.db, c.Value); err != nil {
			slog.Error("delete session on logout", "error", err)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.CookieSecure,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
