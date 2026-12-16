package websearch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
)

func TestDuckDuckGoHTMLSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("q") != "vero arvonlisävero" || r.Form.Get("kl") != "fi-fi" {
			t.Errorf("form = %v", r.Form)
		}
		_, _ = fmt.Fprint(w, `<div class="result">
			<a class="result__a" href="https://duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.test%2Fvat%3Fx%3D1&amp;rut=ignored"><b>VAT</b> guide</a>
			<div class="result__snippet">Clear &amp; useful <b>VAT</b> information</div>
		</div>`)
	}))
	defer server.Close()

	results, err := (&DuckDuckGo{Endpoint: server.URL, Client: server.Client()}).Search(context.Background(), "vero arvonlisävero", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Title != "VAT guide" ||
		results[0].URL != "https://example.test/vat?x=1" ||
		results[0].Snippet != "Clear & useful VAT information" {
		t.Fatalf("results = %#v", results)
	}
}

func TestDuckDuckGoBlockedChallenge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprint(w, "captcha challenge")
	}))
	defer server.Close()
	_, err := (&DuckDuckGo{Endpoint: server.URL, Client: server.Client()}).Search(context.Background(), "query", 5)
	assertCode(t, err, "search_blocked")
}

func TestDefaultSearchClientBlocksPrivateDestinations(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("private destination should not be reached")
	}))
	defer server.Close()
	_, err := (&DuckDuckGo{Endpoint: server.URL}).Search(context.Background(), "query", 5)
	assertCode(t, err, "search_unavailable")
}

func TestSearXNGJSONSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("q") != "query" ||
			r.URL.Query().Get("format") != "json" || r.URL.Query().Get("language") != "fi" {
			t.Errorf("request = %s", r.URL.String())
		}
		_, _ = fmt.Fprint(w, `{"results":[{"title":"Title","url":"https://EXAMPLE.test/a#part","content":"<b>Useful</b> excerpt"}]}`)
	}))
	defer server.Close()
	p := NewSearXNG(server.URL)
	p.Client = server.Client()
	results, err := p.Search(context.Background(), "query", 5)
	if err != nil || len(results) != 1 {
		t.Fatalf("search = %#v, %v", results, err)
	}
	if results[0].URL != "https://example.test/a" || results[0].Snippet != "Useful excerpt" {
		t.Fatalf("result = %#v", results[0])
	}
}

func TestBraveJSONSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Subscription-Token"); got != "brave-secret" {
			t.Errorf("authorization token = %q", got)
		}
		if r.URL.Query().Get("q") != "query" || r.URL.Query().Get("count") != "3" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		_, _ = fmt.Fprint(w, `{"web":{"results":[{"title":"Brave result","url":"https://example.test/","description":"An excerpt"}]}}`)
	}))
	defer server.Close()
	p := NewBrave("brave-secret")
	p.Endpoint, p.Client = server.URL, server.Client()
	results, err := p.Search(context.Background(), "query", 3)
	if err != nil || len(results) != 1 || results[0].Title != "Brave result" {
		t.Fatalf("search = %#v, %v", results, err)
	}
}

func TestFirecrawlScrapeAndTruncation(t *testing.T) {
	var seenAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		var payload struct {
			URL     string   `json:"url"`
			Formats []string `json:"formats"`
			Main    bool     `json:"onlyMainContent"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.URL != "https://example.test/page" || strings.Join(payload.Formats, ",") != "markdown" || !payload.Main {
			t.Errorf("payload = %+v", payload)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"markdown": strings.Repeat("x", maxMarkdownBytes+2),
			"metadata": map[string]string{"title": "Page"},
		}})
	}))
	defer server.Close()
	p := NewFirecrawl()
	p.Endpoint, p.Client = server.URL, server.Client()
	result, err := p.Scrape(context.Background(), "https://example.test/page", "firecrawl-secret")
	if err != nil {
		t.Fatal(err)
	}
	if seenAuth != "Bearer firecrawl-secret" || !result.Truncated || result.Title != "Page" ||
		!strings.HasSuffix(result.Markdown, "[Content truncated at 24,000 bytes.]") {
		t.Fatalf("scrape result: auth=%q result=%+v", seenAuth, result)
	}
}

func TestFirecrawlDefaultEndpointIsV2AndErrorHints(t *testing.T) {
	if firecrawlEndpoint != "https://api.firecrawl.dev/v2/scrape" {
		t.Fatalf("firecrawlEndpoint = %q, want v2/scrape", firecrawlEndpoint)
	}
	cases := []struct {
		status int
		body   string
		hint   string
	}{
		{http.StatusUnauthorized, `{"success":false,"error":"Invalid token"}`, "API key"},
		{http.StatusPaymentRequired, `{"success":false,"code":"insufficient_credits","error":"Payment required"}`, "credits"},
		{http.StatusGone, `{"error":"gone"}`, "retired"},
	}
	for _, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		p := NewFirecrawl()
		p.Endpoint, p.Client = server.URL, server.Client()
		_, err := p.Scrape(context.Background(), "https://example.test/page", "key")
		server.Close()
		if err == nil {
			t.Fatalf("status %d: expected error", tc.status)
		}
		var providerErr *Error
		if !errors.As(err, &providerErr) || !strings.Contains(providerErr.Hint, tc.hint) {
			t.Fatalf("status %d: hint = %+v, want contains %q", tc.status, providerErr, tc.hint)
		}
	}
}

func TestSearchSettingsEncryptionAndProviderSelection(t *testing.T) {
	database, store, conversationID := searchFixture(t)
	ctx := context.Background()
	local := "http://127.0.0.1:8080"
	if err := store.Save(ctx, SettingsInput{
		Enabled: true, Provider: ProviderBrave, SearXNGBaseURL: local,
		BraveAPIKey: "brave-secret", FirecrawlAPIKey: "firecrawl-secret",
	}); err != nil {
		t.Fatal(err)
	}
	safe, err := store.Load(ctx)
	if err != nil || safe.Provider != ProviderBrave || !safe.Enabled || !safe.BraveKeySet ||
		!safe.FirecrawlKeySet || safe.BraveKeyHint != "••••cret" || safe.FirecrawlKeyHint != "••••cret" {
		t.Fatalf("public settings = %+v, %v", safe, err)
	}
	var encrypted string
	if err := database.QueryRow(`SELECT brave_api_key_enc FROM agent_settings WHERE id = 1`).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(encrypted, "brave-secret") {
		t.Fatal("API key was stored in plaintext")
	}
	if err := store.Save(ctx, SettingsInput{Enabled: true, Provider: ProviderBrave}); err != nil {
		t.Fatal(err)
	}

	service := NewService(store)
	for _, providerName := range []string{ProviderDuckDuckGo, ProviderSearXNG, ProviderBrave} {
		if err := store.Save(ctx, SettingsInput{
			Enabled: true, Provider: providerName, SearXNGBaseURL: local,
			BraveAPIKey: "brave-secret",
		}); err != nil {
			t.Fatal(err)
		}
		mock := &mockSearchProvider{results: []Result{{Title: "found", URL: "https://example.test/page", Snippet: "snippet"}}}
		service.SearchProviders[providerName] = mock
		provider, results, err := service.Search(ctx, conversationID, "query", 99)
		if err != nil || provider != providerName || len(results) != 1 || mock.limit != 8 {
			t.Fatalf("selected provider=%q results=%+v limit=%d err=%v", provider, results, mock.limit, err)
		}
	}
	var stored int
	if err := database.QueryRow(`SELECT COUNT(*) FROM agent_search_urls WHERE conversation_id = ? AND url = ?`,
		conversationID, "https://example.test/page").Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("allowlist row count=%d, err=%v", stored, err)
	}
}

func TestSearchDisabledAndProviderUnavailable(t *testing.T) {
	_, store, conversationID := searchFixture(t)
	service := NewService(store)
	_, _, err := service.Search(context.Background(), conversationID, "query", 5)
	assertCode(t, err, "search_disabled")
	err = store.Save(context.Background(), SettingsInput{Enabled: true, Provider: ProviderBrave})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = service.Search(context.Background(), conversationID, "query", 5)
	assertCode(t, err, "provider_unavailable")
}

func TestScrapeRequiresConversationAllowlistAndPublicHTTPS(t *testing.T) {
	database, store, conversationID := searchFixture(t)
	if err := store.Save(context.Background(), SettingsInput{
		Enabled: true, Provider: ProviderDuckDuckGo, FirecrawlAPIKey: "firecrawl-secret",
	}); err != nil {
		t.Fatal(err)
	}
	service := NewService(store)
	resolver := &staticResolver{ips: []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}}
	service.Resolver = resolver
	scraper := &mockScraper{}
	service.Scraper = scraper
	if _, err := service.Scrape(context.Background(), conversationID, "https://example.test/private"); codeOf(err) != "url_not_from_search" {
		t.Fatalf("allowlist failure = %v", err)
	}
	for _, invalid := range []string{
		"http://example.test/", "https://user:pass@example.test/", "https://example.test:8443/",
	} {
		if _, err := service.Scrape(context.Background(), conversationID, invalid); codeOf(err) != "invalid_scrape_url" {
			t.Errorf("%s error = %v", invalid, err)
		}
	}
	for _, privateURL := range []string{"https://localhost/", "https://192.168.1.1/"} {
		if _, err := database.Exec(`INSERT INTO agent_search_urls (conversation_id,url,recorded_at) VALUES (?,?,?)`,
			conversationID, privateURL, "now"); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Scrape(context.Background(), conversationID, privateURL); codeOf(err) != "url_blocked" {
			t.Errorf("%s error = %v", privateURL, err)
		}
	}
	if _, err := database.Exec(`INSERT INTO agent_search_urls (conversation_id,url,recorded_at) VALUES (?,?,?)`,
		conversationID, "https://example.test/private", "now"); err != nil {
		t.Fatal(err)
	}
	resolver.ips = []net.IPAddr{{IP: net.ParseIP("10.0.0.2")}}
	if _, err := service.Scrape(context.Background(), conversationID, "https://example.test/private"); codeOf(err) != "url_blocked" {
		t.Fatalf("private DNS error = %v", err)
	}
	if scraper.calls.Load() != 0 {
		t.Fatal("Firecrawl called for rejected URL")
	}
}

func TestScrapeUsesOnlyAllowlistedPage(t *testing.T) {
	database, store, conversationID := searchFixture(t)
	if err := store.Save(context.Background(), SettingsInput{
		Enabled: true, Provider: ProviderDuckDuckGo, FirecrawlAPIKey: "firecrawl-secret",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO agent_search_urls (conversation_id,url,recorded_at) VALUES (?,?,?)`,
		conversationID, "https://example.test/page", "now"); err != nil {
		t.Fatal(err)
	}
	service := NewService(store)
	service.Resolver = &staticResolver{ips: []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}}
	scraper := &mockScraper{}
	service.Scraper = scraper
	got, err := service.Scrape(context.Background(), conversationID, "https://EXAMPLE.test/page#top")
	if err != nil || got.Title != "mock" || scraper.calls.Load() != 1 || scraper.key != "firecrawl-secret" {
		t.Fatalf("scrape = %+v, calls=%d err=%v", got, scraper.calls.Load(), err)
	}
}

func TestProviderTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		_, _ = fmt.Fprint(w, `{"web":{"results":[]}}`)
	}))
	defer server.Close()
	p := NewBrave("key")
	p.Endpoint = server.URL
	p.Client = &http.Client{Timeout: 20 * time.Millisecond}
	_, err := p.Search(context.Background(), "query", 5)
	assertCode(t, err, "search_unavailable")
	var typed *Error
	if !errors.As(err, &typed) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %#v", err)
	}
}

func TestSettingsRejectUnsafeSearXNGHTTP(t *testing.T) {
	_, store, _ := searchFixture(t)
	if err := store.Save(context.Background(), SettingsInput{Provider: ProviderSearXNG, SearXNGBaseURL: "http://search.example.com"}); err == nil {
		t.Fatal("public HTTP SearXNG accepted")
	}
	if err := store.Save(context.Background(), SettingsInput{Provider: ProviderSearXNG, SearXNGBaseURL: "http://127.0.0.1:8080"}); err != nil {
		t.Fatalf("local HTTP SearXNG rejected: %v", err)
	}
}

type mockSearchProvider struct {
	results []Result
	limit   int
}

func (m *mockSearchProvider) Search(_ context.Context, _ string, limit int) ([]Result, error) {
	m.limit = limit
	return m.results, nil
}

type mockScraper struct {
	calls atomic.Int32
	key   string
}

func (m *mockScraper) Scrape(_ context.Context, targetURL, key string) (ScrapeResult, error) {
	m.calls.Add(1)
	m.key = key
	return ScrapeResult{URL: targetURL, Title: "mock", Markdown: "content"}, nil
}

type staticResolver struct {
	ips []net.IPAddr
	err error
}

func (r *staticResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return r.ips, r.err
}

func searchFixture(t *testing.T) (*sql.DB, *SettingsStore, string) {
	t.Helper()
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	userID, err := auth.CreateUser(context.Background(), database, "websearch@example.test", "Test", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	conversationID := "websearch-test"
	if _, err := database.Exec(`INSERT INTO agent_conversations (id,user_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`,
		conversationID, userID, "test", "now", "now"); err != nil {
		t.Fatal(err)
	}
	return database, &SettingsStore{DB: database, Box: settingscrypto.SecretBox{DataDir: dir}}, conversationID
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	if got := codeOf(err); got != code {
		t.Fatalf("error code = %q, err=%v; want %q", got, err, code)
	}
}

func codeOf(err error) string {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Code
	}
	return ""
}
