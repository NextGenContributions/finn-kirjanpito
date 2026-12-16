package websearch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/netguard"
)

const (
	ddgEndpoint   = "https://html.duckduckgo.com/html/"
	braveEndpoint = "https://api.search.brave.com/res/v1/web/search"
	// Firecrawl retired /v1/scrape on 10 Dec 2026 (HTTP 410); v2 returns the same
	// {success, data:{markdown, metadata}} shape.
	firecrawlEndpoint = "https://api.firecrawl.dev/v2/scrape"
	maxSearchBody     = 1 << 20
	maxScrapeBody     = 2 << 20
	maxSnippetRunes   = 500
	maxMarkdownBytes  = 24000
)

// Result is a title, canonical URL, and short search-result excerpt.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// SearchProvider performs a bounded public-web search.
type SearchProvider interface {
	Search(context.Context, string, int) ([]Result, error)
}

// ScrapeProvider fetches markdown through a trusted scrape provider.
type ScrapeProvider interface {
	Scrape(context.Context, string, string) (ScrapeResult, error)
}

type ScrapeResult struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	Markdown  string `json:"markdown"`
	Truncated bool   `json:"truncated"`
}

type DuckDuckGo struct {
	Client   *http.Client
	Endpoint string
}

func NewDuckDuckGo() *DuckDuckGo {
	return &DuckDuckGo{Client: boundedClient(10 * time.Second), Endpoint: ddgEndpoint}
}

func (p *DuckDuckGo) Search(ctx context.Context, query string, limit int) ([]Result, error) {
	form := url.Values{"q": {query}, "kl": {"fi-fi"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(ddgEndpoint), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, failure("search_request_failed", "Could not prepare the search request.", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; FinnKirjanpito/1.0; +https://github.com/NextGenContributions/finn-kirjanpito)")
	resp, err := p.client(10 * time.Second).Do(req)
	if err != nil {
		return nil, failure("search_unavailable", "DuckDuckGo search could not be reached.", err)
	}
	defer resp.Body.Close()
	body, err := readCapped(resp.Body, maxSearchBody)
	if err != nil {
		return nil, failure("search_response_invalid", "DuckDuckGo returned an invalid or oversized response.", err)
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusTooManyRequests || isDDGChallenge(body) {
		return nil, failure("search_blocked", "DuckDuckGo temporarily rate-limited or challenged this request. Configure Brave Search or SearXNG in Settings → Assistant.", nil)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, failure("search_provider_error", "DuckDuckGo returned an unsuccessful response.", fmt.Errorf("HTTP %d", resp.StatusCode))
	}
	results := parseDDG(body, limit)
	if len(results) == 0 {
		return nil, failure("search_blocked", "DuckDuckGo temporarily rate-limited or challenged this request. Configure Brave Search or SearXNG in Settings → Assistant.", nil)
	}
	return results, nil
}

func (p *DuckDuckGo) endpoint(fallback string) string {
	if p != nil && p.Endpoint != "" {
		return p.Endpoint
	}
	return fallback
}

func (p *DuckDuckGo) client(timeout time.Duration) *http.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return boundedClient(timeout)
}

var (
	htmlTagRE = regexp.MustCompile(`(?s)<[^>]*>`)
	attrRE    = regexp.MustCompile(`(?i)([a-z_:][-a-z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	openTagRE = regexp.MustCompile(`(?is)<([a-z][a-z0-9]*)\b([^>]*)>`)
)

func parseDDG(body []byte, limit int) []Result {
	type anchor struct {
		attrs string
		text  string
	}
	var anchors []anchor
	var snippets []string
	for _, match := range openTagRE.FindAllSubmatch(body, -1) {
		tag := strings.ToLower(string(match[1]))
		attrs := parseAttrs(string(match[2]))
		classes := strings.Fields(attrs["class"])
		if tag == "a" && hasClass(classes, "result__a") {
			anchors = append(anchors, anchor{attrs: string(match[2]), text: closeElementText(string(body), string(match[0]), tag)})
		}
		if hasClass(classes, "result__snippet") {
			snippets = append(snippets, closeElementText(string(body), string(match[0]), tag))
		}
	}
	results := make([]Result, 0, min(len(anchors), limit))
	seen := make(map[string]bool)
	for i, anchor := range anchors {
		attrs := parseAttrs(anchor.attrs)
		target, ok := ddgTarget(attrs["href"])
		if !ok || seen[target] {
			continue
		}
		seen[target] = true
		title := cleanText(anchor.text)
		snippet := ""
		if i < len(snippets) {
			snippet = truncateRunes(cleanText(snippets[i]), maxSnippetRunes)
		}
		results = append(results, Result{Title: title, URL: target, Snippet: snippet})
		if len(results) >= limit {
			break
		}
	}
	return results
}

func closeElementText(body, openTag, tag string) string {
	start := strings.Index(body, openTag)
	if start < 0 {
		return ""
	}
	start += len(openTag)
	closeTag := "</" + tag + ">"
	rel := strings.Index(strings.ToLower(body[start:]), closeTag)
	if rel < 0 {
		return ""
	}
	return body[start : start+rel]
}

func parseAttrs(raw string) map[string]string {
	attrs := make(map[string]string)
	for _, match := range attrRE.FindAllStringSubmatch(raw, -1) {
		value := match[2]
		if value == "" {
			value = match[3]
		}
		if value == "" {
			value = match[4]
		}
		attrs[strings.ToLower(match[1])] = html.UnescapeString(value)
	}
	return attrs
}

func hasClass(classes []string, want string) bool {
	for _, class := range classes {
		if class == want {
			return true
		}
	}
	return false
}

func cleanText(value string) string {
	value = htmlTagRE.ReplaceAllString(value, " ")
	value = html.UnescapeString(value)
	return strings.Join(strings.Fields(value), " ")
}

func ddgTarget(raw string) (string, bool) {
	u, err := url.Parse(html.UnescapeString(raw))
	if err != nil {
		return "", false
	}
	if target := u.Query().Get("uddg"); target != "" {
		raw = target
	}
	return normalizeResultURL(raw)
}

func isDDGChallenge(body []byte) bool {
	text := strings.ToLower(string(body))
	return strings.Contains(text, "captcha") || strings.Contains(text, "anomaly-modal") ||
		strings.Contains(text, "challenge-form")
}

type SearXNG struct {
	Client   *http.Client
	BaseURL  string
	Language string
}

func NewSearXNG(baseURL string) *SearXNG {
	return &SearXNG{Client: boundedClient(10 * time.Second), BaseURL: strings.TrimRight(baseURL, "/"), Language: "fi"}
}

func (p *SearXNG) Search(ctx context.Context, query string, limit int) ([]Result, error) {
	if p.BaseURL == "" {
		return nil, failure("provider_unavailable", "Configure a SearXNG base URL in Settings → Assistant.", nil)
	}
	u, err := url.Parse(p.BaseURL + "/search")
	if err != nil {
		return nil, failure("provider_unavailable", "The configured SearXNG URL is invalid.", err)
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("format", "json")
	language := p.Language
	if language == "" {
		language = "fi"
	}
	q.Set("language", language)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, failure("search_request_failed", "Could not prepare the search request.", err)
	}
	resp, err := p.client(10 * time.Second).Do(req)
	if err != nil {
		return nil, failure("search_unavailable", "SearXNG search could not be reached.", err)
	}
	defer resp.Body.Close()
	body, err := readCapped(resp.Body, maxSearchBody)
	if err != nil {
		return nil, failure("search_response_invalid", "SearXNG returned an invalid or oversized response.", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, failure("search_provider_error", "SearXNG returned an unsuccessful response.", fmt.Errorf("HTTP %d", resp.StatusCode))
	}
	var response struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, failure("search_response_invalid", "SearXNG returned malformed JSON.", err)
	}
	return normalizeResults(response.Results, limit, func(row struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Content string `json:"content"`
	}) Result {
		return Result{Title: row.Title, URL: row.URL, Snippet: row.Content}
	}), nil
}

func (p *SearXNG) client(timeout time.Duration) *http.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return boundedClient(timeout)
}

type Brave struct {
	Client   *http.Client
	Endpoint string
	APIKey   string
}

func NewBrave(apiKey string) *Brave {
	return &Brave{Client: boundedClient(10 * time.Second), Endpoint: braveEndpoint, APIKey: apiKey}
}

func (p *Brave) Search(ctx context.Context, query string, limit int) ([]Result, error) {
	if p.APIKey == "" {
		return nil, failure("provider_unavailable", "Add a Brave Search API key in Settings → Assistant.", nil)
	}
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = braveEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, failure("search_request_failed", "Could not prepare the search request.", err)
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("count", fmt.Sprint(limit))
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, failure("search_request_failed", "Could not prepare the search request.", err)
	}
	req.Header.Set("X-Subscription-Token", p.APIKey)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client(10 * time.Second).Do(req)
	if err != nil {
		return nil, failure("search_unavailable", "Brave Search could not be reached.", err)
	}
	defer resp.Body.Close()
	body, err := readCapped(resp.Body, maxSearchBody)
	if err != nil {
		return nil, failure("search_response_invalid", "Brave Search returned an invalid or oversized response.", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, failure("search_provider_error", "Brave Search returned an unsuccessful response.", fmt.Errorf("HTTP %d", resp.StatusCode))
	}
	var response struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, failure("search_response_invalid", "Brave Search returned malformed JSON.", err)
	}
	return normalizeResults(response.Web.Results, limit, func(row struct {
		Title       string `json:"title"`
		URL         string `json:"url"`
		Description string `json:"description"`
	}) Result {
		return Result{Title: row.Title, URL: row.URL, Snippet: row.Description}
	}), nil
}

func (p *Brave) client(timeout time.Duration) *http.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return boundedClient(timeout)
}

type Firecrawl struct {
	Client   *http.Client
	Endpoint string
}

func NewFirecrawl() *Firecrawl {
	return &Firecrawl{Client: boundedClient(20 * time.Second), Endpoint: firecrawlEndpoint}
}

func (p *Firecrawl) Scrape(ctx context.Context, targetURL, apiKey string) (ScrapeResult, error) {
	if apiKey == "" {
		return ScrapeResult{}, failure("scrape_unavailable", "Add a Firecrawl API key in Settings → Assistant.", nil)
	}
	payload, err := json.Marshal(map[string]any{"url": targetURL, "formats": []string{"markdown"}, "onlyMainContent": true})
	if err != nil {
		return ScrapeResult{}, failure("scrape_request_failed", "Could not prepare the scrape request.", err)
	}
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = firecrawlEndpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return ScrapeResult{}, failure("scrape_request_failed", "Could not prepare the scrape request.", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client(20 * time.Second).Do(req)
	if err != nil {
		return ScrapeResult{}, failure("scrape_unavailable", "Firecrawl could not be reached.", err)
	}
	defer resp.Body.Close()
	body, err := readCapped(resp.Body, maxScrapeBody)
	if err != nil {
		return ScrapeResult{}, failure("scrape_response_invalid", "Firecrawl returned an invalid or oversized response.", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var providerErr struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(body, &providerErr)
		detail := fmt.Errorf("HTTP %d", resp.StatusCode)
		if providerErr.Code != "" || providerErr.Error != "" {
			detail = fmt.Errorf("HTTP %d: %s %s", resp.StatusCode, providerErr.Code, providerErr.Error)
		}
		hint := "Firecrawl returned an unsuccessful response."
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			hint = "Firecrawl rejected this API key. Check the key in Settings → Assistant."
		case http.StatusPaymentRequired:
			hint = "Firecrawl reports insufficient credits for this account."
		case http.StatusTooManyRequests:
			hint = "Firecrawl rate limit reached. Try again shortly."
		case http.StatusGone:
			hint = "Firecrawl retired this API version. Update finn-kirjanpito to a newer release."
		}
		return ScrapeResult{}, failure("scrape_provider_error", hint, detail)
	}
	var response struct {
		Success bool `json:"success"`
		Data    struct {
			Markdown string `json:"markdown"`
			Metadata struct {
				Title string `json:"title"`
			} `json:"metadata"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return ScrapeResult{}, failure("scrape_response_invalid", "Firecrawl returned malformed JSON.", err)
	}
	if !response.Success {
		return ScrapeResult{}, failure("scrape_provider_error", "Firecrawl could not extract this page.", errorsFromText(response.Error))
	}
	markdown := response.Data.Markdown
	truncated := len(markdown) > maxMarkdownBytes
	if truncated {
		markdown = markdown[:maxMarkdownBytes]
		for !utf8.ValidString(markdown) {
			markdown = markdown[:len(markdown)-1]
		}
		markdown += "\n\n[Content truncated at 24,000 bytes.]"
	}
	return ScrapeResult{URL: targetURL, Title: response.Data.Metadata.Title, Markdown: markdown, Truncated: truncated}, nil
}

func (p *Firecrawl) client(timeout time.Duration) *http.Client {
	if p != nil && p.Client != nil {
		return p.Client
	}
	return boundedClient(timeout)
}

func errorsFromText(text string) error {
	if text == "" {
		return nil
	}
	return fmt.Errorf("%s", text)
}

func normalizeResults[T any](items []T, limit int, convert func(T) Result) []Result {
	results := make([]Result, 0, min(len(items), limit))
	seen := make(map[string]bool)
	for _, item := range items {
		result := convert(item)
		canonical, ok := normalizeResultURL(result.URL)
		if !ok || seen[canonical] {
			continue
		}
		seen[canonical] = true
		result.URL = canonical
		result.Title = cleanText(result.Title)
		result.Snippet = truncateRunes(cleanText(result.Snippet), maxSnippetRunes)
		results = append(results, result)
		if len(results) == limit {
			break
		}
	}
	return results
}

func normalizeResultURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	if port := u.Port(); port != "" && port != "80" && port != "443" {
		return "", false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	return u.String(), true
}

func readCapped(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, nil
}

func truncateRunes(value string, maxRunes int) string {
	runes := []rune(value)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return value
}

func boundedClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{DialContext: netguard.DialContext},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
