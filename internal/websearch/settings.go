package websearch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"

	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
)

const (
	ProviderDuckDuckGo = "duckduckgo"
	ProviderSearXNG    = "searxng"
	ProviderBrave      = "brave"
)

// Settings is safe for display: credentials are represented only by presence and a hint.
type Settings struct {
	Enabled                bool
	Provider               string
	SearXNGBaseURL         string
	BraveKeySet            bool
	BraveKeyHint           string
	BraveKeyUnreadable     bool
	FirecrawlKeySet        bool
	FirecrawlKeyHint       string
	FirecrawlKeyUnreadable bool
}

// SettingsInput contains unencrypted values from a trusted settings backend.
// Empty key fields preserve stored keys unless the matching clear flag is set.
type SettingsInput struct {
	Enabled              bool
	Provider             string
	SearXNGBaseURL       string
	BraveAPIKey          string
	ClearBraveAPIKey     bool
	FirecrawlAPIKey      string
	ClearFirecrawlAPIKey bool
}

type runtimeSettings struct {
	Settings
	BraveAPIKey     string
	FirecrawlAPIKey string
}

// SettingsStore persists web-search preferences and encrypted provider credentials.
type SettingsStore struct {
	DB  *sql.DB
	Box settingscrypto.SecretBox
}

func (s *SettingsStore) Load(ctx context.Context) (Settings, error) {
	runtime, err := s.loadSettings(ctx, true)
	return runtime.Settings, err
}

func (s *SettingsStore) load(ctx context.Context) (runtimeSettings, error) {
	return s.loadSettings(ctx, false)
}

func (s *SettingsStore) loadSettings(ctx context.Context, forDisplay bool) (runtimeSettings, error) {
	if s == nil || s.DB == nil {
		return runtimeSettings{}, errors.New("web search settings database is unavailable")
	}
	var enabled int
	var provider, baseURL, braveEnc, braveHint, firecrawlEnc, firecrawlHint string
	err := s.DB.QueryRowContext(ctx, `SELECT web_search_enabled, web_search_provider, searxng_base_url,
		brave_api_key_enc, brave_api_key_hint, firecrawl_api_key_enc, firecrawl_api_key_hint
		FROM agent_settings WHERE id = 1`).Scan(&enabled, &provider, &baseURL, &braveEnc, &braveHint, &firecrawlEnc, &firecrawlHint)
	if err != nil {
		return runtimeSettings{}, fmt.Errorf("load web search settings: %w", err)
	}
	settings := runtimeSettings{Settings: Settings{
		Enabled: enabled == 1, Provider: provider, SearXNGBaseURL: baseURL,
		BraveKeySet: braveEnc != "", BraveKeyHint: braveHint,
		FirecrawlKeySet: firecrawlEnc != "", FirecrawlKeyHint: firecrawlHint,
	}}
	if braveEnc != "" {
		settings.BraveAPIKey, err = s.Box.Decrypt(braveEnc)
		if err != nil {
			if !forDisplay {
				return runtimeSettings{}, fmt.Errorf("decrypt Brave API key: %w", err)
			}
			slog.Warn("Brave API key is unreadable; please re-enter it", "error", err)
			settings.BraveKeyUnreadable = true
		}
	}
	if firecrawlEnc != "" {
		settings.FirecrawlAPIKey, err = s.Box.Decrypt(firecrawlEnc)
		if err != nil {
			if !forDisplay {
				return runtimeSettings{}, fmt.Errorf("decrypt Firecrawl API key: %w", err)
			}
			slog.Warn("Firecrawl API key is unreadable; please re-enter it", "error", err)
			settings.FirecrawlKeyUnreadable = true
		}
	}
	return settings, nil
}

// Save validates settings and atomically stores encrypted credentials.
func (s *SettingsStore) Save(ctx context.Context, input SettingsInput) error {
	if s == nil || s.DB == nil {
		return errors.New("web search settings database is unavailable")
	}
	if input.Provider != ProviderDuckDuckGo && input.Provider != ProviderSearXNG && input.Provider != ProviderBrave {
		return errors.New("unsupported web search provider")
	}
	if len(input.BraveAPIKey) > 4096 || len(input.FirecrawlAPIKey) > 4096 {
		return errors.New("provider API keys are limited to 4096 bytes")
	}
	baseURL, err := validateSearXNGBaseURL(input.SearXNGBaseURL)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin web search settings update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var braveEnc, braveHint, firecrawlEnc, firecrawlHint string
	if err = tx.QueryRowContext(ctx, `SELECT brave_api_key_enc, brave_api_key_hint,
		firecrawl_api_key_enc, firecrawl_api_key_hint FROM agent_settings WHERE id = 1`).
		Scan(&braveEnc, &braveHint, &firecrawlEnc, &firecrawlHint); err != nil {
		return fmt.Errorf("read existing web search credentials: %w", err)
	}
	if input.ClearBraveAPIKey {
		braveEnc, braveHint = "", ""
	} else if input.BraveAPIKey != "" {
		braveEnc, err = s.Box.Encrypt(input.BraveAPIKey)
		if err != nil {
			return fmt.Errorf("encrypt Brave API key: %w", err)
		}
		braveHint = keyHint(input.BraveAPIKey)
	}
	if input.ClearFirecrawlAPIKey {
		firecrawlEnc, firecrawlHint = "", ""
	} else if input.FirecrawlAPIKey != "" {
		firecrawlEnc, err = s.Box.Encrypt(input.FirecrawlAPIKey)
		if err != nil {
			return fmt.Errorf("encrypt Firecrawl API key: %w", err)
		}
		firecrawlHint = keyHint(input.FirecrawlAPIKey)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_settings SET web_search_enabled = ?, web_search_provider = ?,
		searxng_base_url = ?, brave_api_key_enc = ?, brave_api_key_hint = ?,
		firecrawl_api_key_enc = ?, firecrawl_api_key_hint = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE id = 1`, input.Enabled, input.Provider, baseURL, braveEnc, braveHint, firecrawlEnc, firecrawlHint); err != nil {
		return fmt.Errorf("save web search settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit web search settings: %w", err)
	}
	return nil
}

func keyHint(key string) string {
	if len(key) <= 4 {
		return "••••" + key
	}
	return "••••" + key[len(key)-4:]
}

func validateSearXNGBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(strings.TrimRight(raw, "/"))
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("SearXNG base URL must be an absolute HTTP(S) URL without credentials, query, or fragment")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if u.Scheme == "http" && !isLocalOrPrivateHost(host) {
		return "", errors.New("plain HTTP SearXNG URLs are allowed only for local or LAN instances")
	}
	u.Host = formatURLHost(host, u.Port())
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func isLocalOrPrivateHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".lan") ||
		strings.HasSuffix(host, ".home.arpa") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}
