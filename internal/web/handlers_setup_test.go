package web

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/config"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
)

func newTestServer(t *testing.T) (*Server, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	sqlDB, err := db.Open(dir)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	cfg := config.Config{
		DataDir:      dir,
		Port:         "8080",
		CookieSecure: false,
	}
	srv, err := NewServer(cfg, sqlDB, "1.0.0-test")
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, sqlDB
}

func newNoRedirectClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

var csrfInputRe = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)

func extractCSRFFromHTML(t *testing.T, body string) string {
	t.Helper()
	m := csrfInputRe.FindStringSubmatch(body)
	if len(m) < 2 {
		t.Fatalf("csrf_token hidden input not found in HTML")
	}
	return m[1]
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func TestSetupLoginLogoutAndCSRF(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := newNoRedirectClient(t)

	// 1. /healthz returns 200 and security headers.
	resp, err := client.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `"db":"ok"`) {
		t.Fatalf("GET /healthz body = %q", body)
	}
	if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self'") {
		t.Fatalf("unexpected CSP header: %q", got)
	}

	// 2. Uninitialized DB redirects / -> /setup.
	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/setup" {
		t.Fatalf("GET / = %d loc=%q, want 303 -> /setup", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 3. GET /setup returns 200 with clean templates (no MISSING:, no inline script/style).
	resp, err = client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	setupHTML := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /setup status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(setupHTML, "MISSING:") {
		t.Fatalf("found missing i18n key in /setup HTML")
	}
	if strings.Contains(setupHTML, "style=") {
		t.Fatalf("found forbidden inline style attribute in /setup HTML")
	}
	csrf := extractCSRFFromHTML(t, setupHTML)
	now := time.Now()
	if !strings.Contains(setupHTML, `name="book_start_date" type="date" value="`+now.Format("2006")+`-01-01"`) ||
		!strings.Contains(setupHTML, `name="vat_start_date" type="date" value="`+now.Format(time.DateOnly)+`"`) ||
		!strings.Contains(setupHTML, `name="vat_end_date" type="date" value=""`) {
		t.Fatal("missing setup calendar defaults")
	}

	// 4. POST /setup without CSRF returns 403.
	noCSRFResp, err := http.PostForm(ts.URL+"/setup", url.Values{
		"admin_name": {"No CSRF"},
	})
	if err != nil {
		t.Fatalf("POST /setup without CSRF: %v", err)
	}
	_ = readBody(t, noCSRFResp)
	if noCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /setup without CSRF status = %d, want 403", noCSRFResp.StatusCode)
	}

	// 5. Complete POST /setup creates user + company + renames 1910 + logs in -> redirects to /.
	form := url.Values{
		"csrf_token":             {csrf},
		"admin_name":             {"Aino Virtanen"},
		"admin_email":            {"aino@nordiccode.fi"},
		"admin_password":         {"very-secure-passphrase"},
		"admin_password_confirm": {"very-secure-passphrase"},
		"company_name":           {"Nordic Code Oy"},
		"business_id":            {"1234567-8"},
		"vat_registered":         {"1"},
		"vat_number":             {"FI12345678"},
		"vat_period":             {"quarterly"},
		"fy_start_month":         {"1"},
		"book_start_date":        {"2024-01-01"},
		"vat_start_date":         {"2025-08-15"},
		"vat_end_date":           {"2025-08-14"},
		"bank_name":              {"OP Yritystili"},
	}
	resp, err = client.PostForm(ts.URL+"/setup", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("reversed VAT dates: got %d", resp.StatusCode)
	}
	form.Set("vat_end_date", "2025-09-15")
	resp, err = client.PostForm(ts.URL+"/setup", form)
	if err != nil {
		t.Fatalf("POST /setup: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("POST /setup = %d loc=%q, want 303 -> /", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Verify DB state.
	var companyName, bankAccName string
	if scanErr := sqlDB.QueryRow(`SELECT name FROM company WHERE id = 1`).Scan(&companyName); scanErr != nil {
		t.Fatalf("select company: %v", scanErr)
	}
	if companyName != "Nordic Code Oy" {
		t.Fatalf("company name = %q, want Nordic Code Oy", companyName)
	}
	if scanErr := sqlDB.QueryRow(`SELECT name_fi FROM accounts WHERE code = '1910'`).Scan(&bankAccName); scanErr != nil {
		t.Fatalf("select account 1910: %v", scanErr)
	}
	if bankAccName != "OP Yritystili" {
		t.Fatalf("account 1910 name = %q, want OP Yritystili", bankAccName)
	}

	// 6. GET /setup redirects away once setup is complete.
	resp, err = client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup after complete: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET /setup after complete status = %d, want 303", resp.StatusCode)
	}

	// 7. Authenticated GET / renders dashboard with company name & checklist.
	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / authenticated: %v", err)
	}
	dashHTML := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(dashHTML, "Nordic Code Oy") || !strings.Contains(dashHTML, "1 of 6 steps complete") {
		t.Fatalf("dashboard missing expected company or checklist progress")
	}
	dashCSRF := extractCSRFFromHTML(t, dashHTML)
	resp, err = client.Get(ts.URL + "/settings")
	if err != nil {
		t.Fatal(err)
	}
	settings := readBody(t, resp)
	for _, field := range []string{"book_start_date", "vat_start_date", "vat_end_date"} {
		if !strings.Contains(settings, `name="`+field+`" type="date" value="`+form.Get(field)+`"`) {
			t.Fatalf("settings missing saved %s", field)
		}
	}

	// 8. Switch language to Finnish via POST /lang.
	resp, err = client.PostForm(ts.URL+"/lang", url.Values{
		"csrf_token": {dashCSRF},
		"lang":       {"fi"},
		"next":       {"/"},
	})
	if err != nil {
		t.Fatalf("POST /lang: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /lang status = %d, want 303", resp.StatusCode)
	}

	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / in fi: %v", err)
	}
	fiDashHTML := readBody(t, resp)
	if !strings.Contains(fiDashHTML, "Aloituksen tarkistuslista") || strings.Contains(fiDashHTML, "MISSING:") {
		t.Fatalf("expected Finnish dashboard without missing keys")
	}

	// 9. Logout and verify unauthenticated / redirects to /login.
	resp, err = client.PostForm(ts.URL+"/logout", url.Values{
		"csrf_token": {dashCSRF},
	})
	if err != nil {
		t.Fatalf("POST /logout: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("POST /logout = %d loc=%q, want 303 -> /login", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / unauthenticated: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("GET / unauthenticated = %d loc=%q, want 303 -> /login", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 10. Login page works and authenticates valid credentials.
	resp, err = client.Get(ts.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	loginHTML := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200", resp.StatusCode)
	}
	loginCSRF := extractCSRFFromHTML(t, loginHTML)

	resp, err = client.PostForm(ts.URL+"/login", url.Values{
		"csrf_token": {loginCSRF},
		"email":      {"aino@nordiccode.fi"},
		"password":   {"wrong-password"},
	})
	if err != nil {
		t.Fatalf("POST /login invalid: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login invalid status = %d, want 401", resp.StatusCode)
	}

	resp, err = client.PostForm(ts.URL+"/login", url.Values{
		"csrf_token": {loginCSRF},
		"email":      {"aino@nordiccode.fi"},
		"password":   {"very-secure-passphrase"},
	})
	if err != nil {
		t.Fatalf("POST /login valid: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("POST /login valid = %d loc=%q, want 303 -> /", resp.StatusCode, resp.Header.Get("Location"))
	}
}
