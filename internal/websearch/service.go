package websearch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strings"
)

// Service pairs search results with the conversation-scoped scrape allowlist.
type Service struct {
	Settings        *SettingsStore
	SearchProviders map[string]SearchProvider
	Scraper         ScrapeProvider
	Resolver        IPResolver
}

func NewService(settings *SettingsStore) *Service {
	return &Service{
		Settings: settings,
		SearchProviders: map[string]SearchProvider{
			ProviderDuckDuckGo: NewDuckDuckGo(),
		},
		Scraper:  NewFirecrawl(),
		Resolver: net.DefaultResolver,
	}
}

// TestSearch checks the saved provider without creating a conversation or storing URLs.
func (s *Service) TestSearch(ctx context.Context) (int, error) {
	if s == nil || s.Settings == nil {
		return 0, failure("search_unavailable", "Web search is not configured.", nil)
	}
	settings, err := s.Settings.load(ctx)
	if err != nil {
		return 0, failure("settings_unavailable", "Web search settings could not be loaded.", err)
	}
	provider, err := s.provider(settings)
	if err != nil {
		return 0, err
	}
	results, err := provider.Search(ctx, "vero.fi arvonlisävero", 5)
	if err != nil {
		return 0, err
	}
	return len(results), nil
}

// TestScrape checks the saved Firecrawl key against a fixed public page.
func (s *Service) TestScrape(ctx context.Context) error {
	if s == nil || s.Settings == nil {
		return failure("scrape_unavailable", "Web scrape is not configured.", nil)
	}
	settings, err := s.Settings.load(ctx)
	if err != nil {
		return failure("settings_unavailable", "Web search settings could not be loaded.", err)
	}
	if settings.FirecrawlAPIKey == "" {
		return failure("scrape_unavailable", "Add a Firecrawl API key in Settings → Assistant.", nil)
	}
	scraper := s.Scraper
	if scraper == nil {
		scraper = NewFirecrawl()
	}
	_, err = scraper.Scrape(ctx, "https://www.vero.fi/en/", settings.FirecrawlAPIKey)
	return err
}

// Search discovers pages, then records exactly those returned URLs for this conversation.
func (s *Service) Search(ctx context.Context, conversationID, query string, maxResults int) (string, []Result, error) {
	if s == nil || s.Settings == nil {
		return "", nil, failure("search_unavailable", "Web search is not configured.", nil)
	}
	if strings.TrimSpace(conversationID) == "" {
		return "", nil, failure("conversation_required", "Search must be associated with an active conversation.", nil)
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return "", nil, failure("invalid_query", "Enter a search query.", nil)
	}
	if len(query) > 500 {
		return "", nil, failure("invalid_query", "Search queries are limited to 500 bytes.", nil)
	}
	if maxResults == 0 {
		maxResults = 5
	} else if maxResults < 1 {
		maxResults = 1
	}
	if maxResults > 8 {
		maxResults = 8
	}
	settings, err := s.Settings.load(ctx)
	if err != nil {
		return "", nil, failure("settings_unavailable", "Web search settings could not be loaded.", err)
	}
	if !settings.Enabled {
		return "", nil, failure("search_disabled", "Enable web search in Settings → Assistant before using it.", nil)
	}
	provider, err := s.provider(settings)
	if err != nil {
		return "", nil, err
	}
	results, err := provider.Search(ctx, query, maxResults)
	if err != nil {
		return "", nil, err
	}
	if len(results) > maxResults {
		results = results[:maxResults]
	}
	if err := s.recordURLs(ctx, conversationID, results); err != nil {
		return "", nil, failure("search_storage_failed", "Search completed, but its results could not be associated with this conversation.", err)
	}
	return settings.Provider, results, nil
}

func (s *Service) provider(settings runtimeSettings) (SearchProvider, error) {
	if settings.Provider == ProviderBrave {
		if settings.BraveAPIKey == "" {
			return nil, failure("provider_unavailable", "Add a Brave Search API key in Settings → Assistant.", nil)
		}
		if provider := s.SearchProviders[settings.Provider]; provider != nil {
			return provider, nil
		}
		return NewBrave(settings.BraveAPIKey), nil
	}
	if settings.Provider == ProviderSearXNG {
		if settings.SearXNGBaseURL == "" {
			return nil, failure("provider_unavailable", "Configure a SearXNG base URL in Settings → Assistant.", nil)
		}
		if provider := s.SearchProviders[settings.Provider]; provider != nil {
			return provider, nil
		}
		return NewSearXNG(settings.SearXNGBaseURL), nil
	}
	provider := s.SearchProviders[settings.Provider]
	if provider == nil {
		return nil, failure("provider_unavailable", "The selected web search provider is unavailable.", nil)
	}
	return provider, nil
}

func (s *Service) recordURLs(ctx context.Context, conversationID string, results []Result) error {
	if s.Settings == nil || s.Settings.DB == nil {
		return errors.New("web search database is unavailable")
	}
	tx, err := s.Settings.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, result := range results {
		normalized, ok := normalizeResultURL(result.URL)
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_search_urls (conversation_id, url, recorded_at)
			VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			ON CONFLICT(conversation_id, url) DO UPDATE SET recorded_at = excluded.recorded_at`,
			conversationID, normalized); err != nil {
			return fmt.Errorf("record search result URL: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit search result URLs: %w", err)
	}
	return nil
}

// Scrape accepts only a URL previously returned by web_search in this conversation.
func (s *Service) Scrape(ctx context.Context, conversationID, rawURL string) (ScrapeResult, error) {
	if s == nil || s.Settings == nil || s.Settings.DB == nil {
		return ScrapeResult{}, failure("scrape_unavailable", "Web scrape is not configured.", nil)
	}
	if strings.TrimSpace(conversationID) == "" {
		return ScrapeResult{}, failure("conversation_required", "Scraping must be associated with an active conversation.", nil)
	}
	normalized, err := normalizeScrapeAllowlistURL(rawURL)
	if err != nil {
		return ScrapeResult{}, failure("invalid_scrape_url", "Only HTTPS URLs on the standard port, without embedded credentials, can be scraped.", err)
	}
	var exists int
	err = s.Settings.DB.QueryRowContext(ctx, `SELECT 1 FROM agent_search_urls WHERE conversation_id = ? AND url = ?`,
		conversationID, normalized).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ScrapeResult{}, failure("url_not_from_search", "This URL was not returned by web_search in the current conversation.", nil)
	}
	if err != nil {
		return ScrapeResult{}, failure("allowlist_unavailable", "The conversation's search URL allowlist could not be checked.", err)
	}
	safeURL, err := validateScrapeURL(ctx, normalized, s.Resolver)
	if err != nil {
		return ScrapeResult{}, err
	}
	settings, err := s.Settings.load(ctx)
	if err != nil {
		return ScrapeResult{}, failure("settings_unavailable", "Web search settings could not be loaded.", err)
	}
	if !settings.Enabled {
		return ScrapeResult{}, failure("search_disabled", "Enable web search in Settings → Assistant before using it.", nil)
	}
	if !settings.FirecrawlKeySet || settings.FirecrawlAPIKey == "" {
		return ScrapeResult{}, failure("scrape_unavailable", "Add a Firecrawl API key in Settings → Assistant before using web_scrape.", nil)
	}
	scraper := s.Scraper
	if scraper == nil {
		scraper = NewFirecrawl()
	}
	result, err := scraper.Scrape(ctx, safeURL, settings.FirecrawlAPIKey)
	if err != nil {
		return ScrapeResult{}, err
	}
	return result, nil
}
