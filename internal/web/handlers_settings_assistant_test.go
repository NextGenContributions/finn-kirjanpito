package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
	"github.com/nextgencontributions/finn-kirjanpito/internal/websearch"
)

func TestAssistantMemorySettingsOwnershipAndLimits(t *testing.T) {
	srv, database := newTestServer(t)
	user1, err := auth.CreateUser(context.Background(), database, "memory1@example.com", "One", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}

	user2, err := auth.CreateUser(context.Background(), database, "memory2@example.com", "Two", "a sufficiently long password", "member")
	if err != nil {
		t.Fatal(err)
	}
	token1, session1, err := auth.CreateSession(context.Background(), database, user1)
	if err != nil {
		t.Fatal(err)
	}
	token2, _, err := auth.CreateSession(context.Background(), database, user2)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, token, csrf string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	content := "<private preference>"
	form := url.Values{"memory": {content}}
	if res := request("POST", "/settings/assistant/memory", token1, "", form); res.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: %d", res.Code)
	}
	if res := request("POST", "/settings/assistant/memory", token1, session1.CSRFToken, form); res.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", res.Code, res.Body.String())
	}
	if res := request("GET", "/settings/assistant", token1, "", nil); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "&lt;private preference&gt;") {
		t.Fatalf("owner view: %d %s", res.Code, res.Body.String())
	}
	if res := request("GET", "/settings/assistant", token2, "", nil); res.Code != http.StatusOK || strings.Contains(res.Body.String(), "private preference") {
		t.Fatalf("other user's view: %d %s", res.Code, res.Body.String())
	}
	if res := request("POST", "/settings/assistant/memory", token1, session1.CSRFToken, url.Values{"memory": {strings.Repeat("ä", 2049)}}); res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("oversized memory: %d", res.Code)
	}
	if got, err := srv.memory.Read(user1); err != nil || got != content {
		t.Fatalf("memory changed after rejected save: %q, %v", got, err)
	}
	if res := request("POST", "/settings/assistant/memory", token1, session1.CSRFToken, url.Values{"memory": {content}, "clear": {"1"}}); res.Code != http.StatusSeeOther {
		t.Fatalf("clear: %d", res.Code)
	}
	if got, err := srv.memory.Read(user1); err != nil || got != "" {
		t.Fatalf("memory not cleared: %q, %v", got, err)
	}
}

func TestAssistantSettingsRecoversOrphanedSecrets(t *testing.T) {
	srv, database := newTestServer(t)
	oldBox := settingscrypto.SecretBox{DataDir: t.TempDir()}
	ciphertext, err := oldBox.Encrypt("old-secret")
	if err != nil {
		t.Fatal(err)
	}

	if _, err = database.Exec(`UPDATE agent_settings SET llm_api_key_enc = ?, brave_api_key_enc = ?, firecrawl_api_key_enc = ? WHERE id = 1`, ciphertext, ciphertext, ciphertext); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(context.Background(), database, "restore@example.com", "Admin", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/settings/assistant", strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req = httptest.NewRequest(method, "/settings/assistant/config", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-CSRF-Token", session.CSRFToken)
		}
		req.Header.Set("Accept-Language", "en")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	res := request(http.MethodGet, nil)
	if res.Code != http.StatusOK || strings.Count(res.Body.String(), "Key unreadable — please re-enter") != 3 {
		t.Fatalf("orphaned secrets: %d %s", res.Code, res.Body.String())
	}
	form := url.Values{
		"provider": {"openai"}, "api_style": {"responses"}, "model": {"test"},
		"max_output_tokens": {"4096"}, "search_provider": {"duckduckgo"},
		"api_key": {"new-llm"}, "brave_api_key": {"new-brave"}, "firecrawl_api_key": {"new-firecrawl"},
	}
	if res = request(http.MethodPost, form); res.Code != http.StatusSeeOther {
		t.Fatalf("replace secrets: %d %s", res.Code, res.Body.String())
	}
	res = request(http.MethodGet, nil)
	body := res.Body.String()
	if res.Code != http.StatusOK || strings.Contains(body, "Key unreadable") ||
		!strings.Contains(body, "••••-llm") || !strings.Contains(body, "••••rave") || !strings.Contains(body, "••••rawl") {
		t.Fatalf("replaced secrets: %d %s", res.Code, res.Body.String())
	}
}

func TestAssistantSettingsCanDisableAndPreservesMemoryOnConfigError(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "assistant-settings@example.test", "Admin", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.memory.Update(context.Background(), userID, "overwrite", "Keep this memory", "", ""); err != nil {
		t.Fatal(err)
	}
	post := func(form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/settings/assistant/config", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-CSRF-Token", session.CSRFToken)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	form := url.Values{
		"provider": {"openai"}, "base_url": {"https://api.openai.com/v1"},
		"api_style": {"responses"}, "max_output_tokens": {"4096"},
		"search_provider": {"duckduckgo"}, "web_search_enabled": {"1"},
	}
	if res := post(form); res.Code != http.StatusSeeOther {
		t.Fatalf("disable/save search with empty model: %d %s", res.Code, res.Body.String())
	}
	var enabled int
	if err := database.QueryRow(`SELECT enabled FROM agent_settings WHERE id = 1`).Scan(&enabled); err != nil || enabled != 0 {
		t.Fatalf("assistant enabled=%d err=%v", enabled, err)
	}
	form.Set("base_url", "invalid")
	if res := post(form); res.Code != http.StatusUnprocessableEntity || !strings.Contains(res.Body.String(), "Keep this memory") {
		t.Fatalf("config error should preserve memory: %d %s", res.Code, res.Body.String())
	}
}

type settingsTestSearch struct{}

func (settingsTestSearch) Search(_ context.Context, query string, _ int) ([]websearch.Result, error) {
	if query != "vero.fi arvonlisävero" {
		return nil, fmt.Errorf("unexpected query %q", query)
	}
	return []websearch.Result{{URL: "https://www.vero.fi/"}}, nil
}

type settingsTestScraper struct{}

func (settingsTestScraper) Scrape(_ context.Context, target, key string) (websearch.ScrapeResult, error) {
	if target != "https://www.vero.fi/en/" || key != "firecrawl-test-key" {
		return websearch.ScrapeResult{}, errors.New("unexpected scrape request")
	}
	return websearch.ScrapeResult{URL: target}, nil
}

func TestAssistantWebProviderTests(t *testing.T) {
	srv, database := newTestServer(t)
	user, err := auth.CreateUser(context.Background(), database, "web-test@example.com", "Admin", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, user)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.webSearchSettings.Save(context.Background(), websearch.SettingsInput{Provider: websearch.ProviderDuckDuckGo, FirecrawlAPIKey: "firecrawl-test-key"}); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Tools.WebSearch.SearchProviders[websearch.ProviderDuckDuckGo] = settingsTestSearch{}
	srv.assistant.Tools.WebSearch.Scraper = settingsTestScraper{}
	for _, path := range []string{"/settings/assistant/test-search", "/settings/assistant/test-scrape"} {
		noCSRF := httptest.NewRequest(http.MethodPost, path, nil)
		noCSRF.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		rejected := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rejected, noCSRF)
		if rejected.Code != http.StatusForbidden {
			t.Errorf("%s without CSRF: %d", path, rejected.Code)
		}
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		req.Header.Set("X-CSRF-Token", session.CSRFToken)
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"ok":true`) {
			t.Errorf("%s: %d %s", path, res.Code, res.Body.String())
		}
	}
}
