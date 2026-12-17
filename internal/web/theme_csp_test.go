package web

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func TestThemeContrast(t *testing.T) {
	cssBytes, err := fs.ReadFile(embeddedFS, "static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(cssBytes)
	darkStart := strings.Index(css, `[data-theme="dark"]`)
	if darkStart < 0 {
		t.Fatal("dark theme missing")
	}
	mediaStart := strings.Index(css, "@media (prefers-color-scheme: dark)")
	if mediaStart < 0 {
		t.Fatal("automatic dark theme missing")
	}
	blocks := map[string]string{
		"light":     css[:strings.Index(css, "}")],
		"dark":      css[darkStart : darkStart+strings.Index(css[darkStart:], "}")],
		"auto dark": css[mediaStart : mediaStart+strings.Index(css[mediaStart:], "}")],
	}
	token := regexp.MustCompile(`(--[\w-]+):\s*#([0-9a-fA-F]{6})\s*;`)
	luminance := func(value string) float64 {
		t.Helper()
		var channels [3]float64
		for i := range channels {
			n, err := strconv.ParseUint(value[i*2:i*2+2], 16, 8)
			if err != nil {
				t.Fatal(err)
			}
			v := float64(n) / 255
			if v <= 0.04045 {
				channels[i] = v / 12.92
			} else {
				channels[i] = math.Pow((v+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*channels[0] + 0.7152*channels[1] + 0.0722*channels[2]
	}
	pairs := []struct {
		fg, bg string
		min    float64
	}{
		{"--primary-ink", "--primary-btn-bg", 4.5},
		{"--ink", "--success-bg", 4.5},
		{"--ink", "--chat-user-bg", 4.5},
		{"--control-border", "--surface", 3},
		{"--control-border", "--bg", 3},
		{"--primary", "--accent-soft", 4.5},
		{"--primary", "--surface", 4.5},
		{"--ink-muted", "--bg", 4.5},
		{"--ink-muted", "--surface-muted", 4.5},
		{"--success-ink", "--success-bg", 4.5},
		{"--warn-ink", "--warn-bg", 4.5},
		{"--error-ink", "--error-bg", 4.5},
	}
	for name, block := range blocks {
		colors := map[string]string{}
		for _, match := range token.FindAllStringSubmatch(block, -1) {
			colors[match[1]] = match[2]
		}
		for _, pair := range pairs {
			if colors[pair.fg] == "" || colors[pair.bg] == "" {
				t.Fatalf("%s: missing %s or %s", name, pair.fg, pair.bg)
			}
			a, b := luminance(colors[pair.fg]), luminance(colors[pair.bg])
			ratio := (math.Max(a, b) + 0.05) / (math.Min(a, b) + 0.05)
			if ratio < pair.min {
				t.Errorf("%s %s/%s: %.2f < %.1f", name, pair.fg, pair.bg, ratio, pair.min)
			}
		}
	}
	if !strings.Contains(css, ".help-q:hover {\n  background: var(--primary-btn-bg)") ||
		!strings.Contains(css, ".assistant-message-user a {\n  color: var(--ink)") {
		t.Error("component rules do not use the tested contrast tokens")
	}
	if strings.LastIndex(css, ".assistant-confirmation {\n  border-color: var(--warn-border);\n  background: var(--warn-bg);") < strings.LastIndex(css, "background: var(--chat-tool-bg);") {
		t.Error("confirmation warning styles are overridden by tool-row styles")
	}
}

func TestDefaultVATRateIsPassedToInvoiceCalculator(t *testing.T) {
	srv, _ := newTestServer(t)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if !strings.Contains(res.Body.String(), fmt.Sprintf(`data-default-vat-bp="%d"`, tax.CurrentRates(time.Now().UTC()).VATStandardBP)) {
		t.Fatal("server default VAT rate missing from page")
	}
	js, err := fs.ReadFile(embeddedFS, "static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `getAttribute("data-default-vat-bp")`) {
		t.Fatal("calculator does not read server rate")
	}
}
func TestThemePersistence(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "theme@example.com", "Theme", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"theme": {"dark"}}
	req := httptest.NewRequest(http.MethodPost, "/theme", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"theme":"dark"`) {
		t.Fatalf("theme response: %d %s", res.Code, res.Body.String())
	}
	var theme string
	if err := database.QueryRow(`SELECT theme FROM users WHERE id = ?`, userID).Scan(&theme); err != nil || theme != "dark" {
		t.Fatalf("stored theme: %q %v", theme, err)
	}
	cookies := res.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != "fk_theme" || cookies[0].Value != "dark" || cookies[0].HttpOnly {
		t.Fatalf("theme cookie: %+v", cookies)
	}
	req = httptest.NewRequest(http.MethodGet, "/help", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `data-theme="dark"`) {
		t.Fatalf("help response: %d %s", res.Code, res.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/theme", strings.NewReader(`{"theme":"light"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusSeeOther {
		t.Fatalf("JSON theme response: %d %s", res.Code, res.Body.String())
	}
}

func TestThemeCSSAndTemplateCSP(t *testing.T) {
	cssBytes, err := fs.ReadFile(embeddedFS, "static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(cssBytes)
	rootEnd := strings.Index(css, "}")
	darkStart := strings.Index(css, `[data-theme="dark"]`)
	darkEnd := darkStart + strings.Index(css[darkStart:], "}")
	if rootEnd < 0 || darkStart < 0 || darkEnd < darkStart {
		t.Fatal("missing theme blocks")
	}
	variables := regexp.MustCompile(`--[\w-]+:\s*(?:#[0-9a-fA-F]+|rgba?\()`).FindAllString(css[:rootEnd], -1)
	for _, v := range variables {
		name := strings.Split(v, ":")[0]
		if !strings.Contains(css[darkStart:darkEnd], name+":") {
			t.Errorf("dark override missing %s", name)
		}
	}
	colors := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|rgba?\s*\(`)
	stack := []string{}
	start := 0
	for pos, char := range css {
		switch char {
		case '{':
			stack = append(stack, strings.TrimSpace(css[start:pos]))
			start = pos + 1
		case '}':
			if len(stack) == 0 {
				t.Fatal("unbalanced CSS")
			}
			declarations := css[start:pos]
			if colors.MatchString(declarations) {
				allowed := false
				for _, selector := range stack {
					if selector == ":root" || strings.Contains(selector, `[data-theme="dark"]`) || strings.Contains(selector, `[data-resolved-theme="dark"]`) || strings.Contains(selector, "prefers-color-scheme: dark") || selector == "@media print" {
						allowed = true
					}
				}
				if !allowed {
					t.Errorf("raw color outside theme or print rules: %s", stack[len(stack)-1])
				}
			}
			stack = stack[:len(stack)-1]
			start = pos + 1
		}
	}
	disallowed := regexp.MustCompile(`(?i)\s(?:on[a-z]+|style)\s*=|<(?:style|script)\b`)
	scriptSrc := regexp.MustCompile(`(?i)<script\s+src="/static/[^"]+\.js"(?:\s+defer)?\s*>\s*</script>`)
	entries, err := fs.Glob(embeddedFS, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range entries {
		content, readErr := fs.ReadFile(embeddedFS, path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, match := range disallowed.FindAllString(scriptSrc.ReplaceAllString(string(content), ""), -1) {
			t.Errorf("%s: disallowed %q", path, match)
		}
	}
}
