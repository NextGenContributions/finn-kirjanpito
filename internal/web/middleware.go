package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"mime"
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

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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

const maxMultipartMemory = 13 << 20

func isArchiveVerifyUpload(r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.Path, "/year-end/")
	year, suffix, found := strings.Cut(path, "/")
	return r.Method == http.MethodPost && ok && found && year != "" && suffix == "archives/verify"
}

// withSessionAndCSRF loads any active session and enforces CSRF on mutating HTTP methods.
func (s *Server) withSessionAndCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Static assets and healthz do not use sessions or CSRF.
		if r.URL.Path == "/healthz" || r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		// Limit multipart parsing even when CSRF is supplied in the form body.
		if r.Method == http.MethodPost && (r.URL.Path == "/assistant" || strings.HasPrefix(r.URL.Path, "/assistant/")) {
			limit := int64(64 << 10)
			if r.URL.Path == "/assistant/api/attachments" || strings.HasSuffix(r.URL.Path, "/attachments") {
				limit = 11 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		archiveUpload := isArchiveVerifyUpload(r)
		if isMultipartForm(r) {
			limit := int64(maxMultipartMemory)
			if archiveUpload {
				limit = maxArchiveUpload
				if r.ContentLength > limit {
					http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
					return
				}
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			defer func() {
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()
		}

		ctx := r.Context()
		var expectedCSRF string
		var sess auth.Session
		hasSession := false

		if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
			if loaded, err := auth.LookupSession(ctx, s.db, c.Value); err == nil {
				sess = loaded
				hasSession = true
				if r.URL.Path != "/theme" && themeFromCookie(r) != sess.User.Theme {
					s.setThemeCookie(w, sess.User.Theme)
				}
				expectedCSRF = sess.CSRFToken
				ctx = context.WithValue(ctx, ctxKeySession, sess)
			}
		}

		if !hasSession {
			if archiveUpload {
				http.Error(w, i18n.T(i18n.DetectLang(r), "err.csrf"), http.StatusForbidden)
				return
			}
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
			provided, err := extractCSRFToken(r, archiveUpload)
			var tooLarge *http.MaxBytesError
			if archiveUpload && errors.As(err, &tooLarge) {
				http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
				return
			}
			if !auth.VerifyCSRF(expectedCSRF, provided) {
				lang := i18n.DetectLang(r)
				http.Error(w, i18n.T(lang, "err.csrf"), http.StatusForbidden)
				return
			}
		}

		r = r.WithContext(ctx)
		next.ServeHTTP(w, r)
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

func extractCSRFToken(r *http.Request, archiveUpload bool) (string, error) {
	if hdr := r.Header.Get("X-CSRF-Token"); hdr != "" {
		return hdr, nil
	}
	if isMultipartForm(r) {
		memory := int64(maxMultipartMemory)
		if archiveUpload {
			memory = archiveMultipartMemory
		}
		if err := r.ParseMultipartForm(memory); err != nil {
			return "", err
		}
	} else if err := r.ParseForm(); err != nil {
		return "", err
	}
	return r.FormValue("csrf_token"), nil
}

func isMultipartForm(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "multipart/form-data"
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

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireAdminUser(r); !ok {
			s.renderForbidden(w, r)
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
