package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

const csrfCookieName = "fk_csrf"

type ctxKey string

const (
	ctxKeySession ctxKey = "session"
	ctxKeyCSRF    ctxKey = "csrf"
)

func sessionFromContext(ctx context.Context) (auth.Session, bool) {
	sess, ok := ctx.Value(ctxKeySession).(auth.Session)
	return sess, ok
}

func csrfFromContext(ctx context.Context) string {
	tok, _ := ctx.Value(ctxKeyCSRF).(string)
	return tok
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered", "panic", rec, "stack", string(debug.Stack()))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		slog.Info("http",
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// withSessionAndCSRF loads any active session and enforces CSRF on mutating HTTP methods.
func (s *Server) withSessionAndCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Static assets and healthz do not use sessions or CSRF.
		if r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}

		ctx := r.Context()
		var expectedCSRF string
		var sess auth.Session
		hasSession := false

		if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
			if loaded, err := auth.LookupSession(ctx, s.db, c.Value); err == nil {
				sess = loaded
				hasSession = true
				expectedCSRF = sess.CSRFToken
				ctx = context.WithValue(ctx, ctxKeySession, sess)
			}
		}

		if !hasSession {
			if c, err := r.Cookie(csrfCookieName); err == nil && c.Value != "" {
				expectedCSRF = c.Value
			} else if r.Method == http.MethodGet || r.Method == http.MethodHead {
				tok, err := generateCSRFCookieToken()
				if err == nil {
					expectedCSRF = tok
					http.SetCookie(w, &http.Cookie{
						Name:     csrfCookieName,
						Value:    tok,
						Path:     "/",
						HttpOnly: true,
						SameSite: http.SameSiteLaxMode,
						Secure:   s.cfg.CookieSecure,
					})
				}
			}
		}

		if expectedCSRF != "" {
			ctx = context.WithValue(ctx, ctxKeyCSRF, expectedCSRF)
		}

		if isMutatingMethod(r.Method) {
			provided := extractCSRFToken(r)
			if !auth.VerifyCSRF(expectedCSRF, provided) {
				lang := i18n.DetectLang(r)
				http.Error(w, i18n.T(lang, "err.csrf"), http.StatusForbidden)
				return
			}
		}

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func extractCSRFToken(r *http.Request) string {
	if hdr := r.Header.Get("X-CSRF-Token"); hdr != "" {
		return hdr
	}
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		_ = r.ParseMultipartForm(12 << 20)
	} else {
		_ = r.ParseForm()
	}
	return r.FormValue("csrf_token")
}

func generateCSRFCookieToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *Server) requireSetupDone(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		count, err := auth.UserCount(r.Context(), s.db)
		if err != nil {
			slog.Error("check user count", "error", err)
			http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
			return
		}
		if count == 0 {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return s.requireSetupDone(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sessionFromContext(r.Context()); !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
