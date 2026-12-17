package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
)

// Settings is safe to return to callers; the saved LLM key is never exposed.
type Settings struct {
	Enabled            bool
	Provider           string
	BaseURL            string
	APIStyle           string
	Model              string
	APIKeySet          bool
	APIKeyHint         string
	APIKeyUnreadable   bool
	MaxOutputTokens    int
	DocumentProcessing bool
}

// SettingsInput leaves the key unchanged when APIKey is empty, unless ClearAPIKey is set.
type SettingsInput struct {
	Enabled            bool
	Provider           string
	BaseURL            string
	APIStyle           string
	Model              string
	APIKey             string
	ClearAPIKey        bool
	MaxOutputTokens    int
	DocumentProcessing bool
}

// SettingsStore persists LLM settings. Web search settings are managed by websearch.SettingsStore.
type SettingsStore struct {
	DB                *sql.DB
	Box               settingscrypto.SecretBox
	HTTP              *http.Client
	StreamIdleTimeout time.Duration
}

func (s *SettingsStore) load(ctx context.Context) (Settings, string, error) {
	if s == nil || s.DB == nil {
		return Settings{}, "", errors.New("assistant settings database is unavailable")
	}
	var result Settings
	var encrypted string
	err := s.DB.QueryRowContext(ctx, `SELECT enabled, provider_preset, base_url, api_style, model,
		llm_api_key_enc, llm_api_key_hint, max_output_tokens, document_processing FROM agent_settings WHERE id = 1`).
		Scan(&result.Enabled, &result.Provider, &result.BaseURL, &result.APIStyle, &result.Model, &encrypted, &result.APIKeyHint, &result.MaxOutputTokens, &result.DocumentProcessing)
	if err != nil {
		return Settings{}, "", fmt.Errorf("load assistant settings: %w", err)
	}
	result.APIKeySet = encrypted != ""
	return result, encrypted, nil
}

// Load returns configuration with only a key-presence sentinel.
func (s *SettingsStore) Load(ctx context.Context) (Settings, error) {
	settings, encrypted, err := s.load(ctx)
	if err == nil && encrypted != "" {
		if _, decryptErr := s.Box.Decrypt(encrypted); decryptErr != nil {
			slog.Warn("LLM API key is unreadable; please re-enter it", "error", decryptErr)
			settings.APIKeyUnreadable = true
		}
	}
	return settings, err
}

// Save validates and atomically stores provider configuration.
func (s *SettingsStore) Save(ctx context.Context, input SettingsInput) error {
	if s == nil || s.DB == nil {
		return errors.New("assistant settings database is unavailable")
	}
	presetURL, presetStyle, err := llm.Preset(input.Provider)
	if err != nil {
		return err
	}
	if input.BaseURL == "" {
		input.BaseURL = presetURL
	}
	if input.APIStyle == "" {
		input.APIStyle = presetStyle
	}
	baseURL, err := llm.BaseURL(input.BaseURL)
	if err != nil {
		return err
	}
	if input.APIStyle != llm.ChatCompletions && input.APIStyle != llm.Responses {
		return errors.New("unsupported LLM API style")
	}
	if input.MaxOutputTokens < 256 || input.MaxOutputTokens > 16384 {
		return errors.New("max output tokens must be between 256 and 16384")
	}
	if len(input.APIKey) > 4096 || strings.ContainsAny(input.APIKey, "\r\n") {
		return errors.New("invalid LLM API key")
	}
	if input.Enabled && strings.TrimSpace(input.Model) == "" {
		return errors.New("model is required when the assistant is enabled")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin assistant settings update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var encrypted, keyHint string
	err = tx.QueryRowContext(ctx, `SELECT llm_api_key_enc, llm_api_key_hint FROM agent_settings WHERE id = 1`).Scan(&encrypted, &keyHint)
	if err != nil {
		return fmt.Errorf("read assistant credential: %w", err)
	}
	if input.ClearAPIKey {
		encrypted, keyHint = "", ""
	} else if input.APIKey != "" {
		encrypted, err = s.Box.Encrypt(input.APIKey)
		if err != nil {
			return fmt.Errorf("encrypt LLM API key: %w", err)
		}
		keyHint = keyHintFor(input.APIKey)
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_settings SET enabled = ?, provider_preset = ?, base_url = ?,
		api_style = ?, model = ?, llm_api_key_enc = ?, llm_api_key_hint = ?,
		max_output_tokens = ?, document_processing = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = 1`,
		input.Enabled, input.Provider, baseURL, input.APIStyle, strings.TrimSpace(input.Model), encrypted, keyHint, input.MaxOutputTokens, input.DocumentProcessing)
	if err != nil {
		return fmt.Errorf("save assistant settings: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit assistant settings: %w", err)
	}
	return nil
}

func keyHintFor(key string) string {
	runes := []rune(key)
	if len(runes) > 4 {
		runes = runes[len(runes)-4:]
	}
	return "••••" + string(runes)
}

// StreamChat uses the saved key without exposing it through the settings API.
func (s *SettingsStore) StreamChat(ctx context.Context, req llm.Request, referer string, client *http.Client, emit func(llm.Event) error) error {
	return s.streamChat(ctx, req, referer, client, emit, true)
}

// TestChat checks the configured provider without requiring the assistant to be enabled.
func (s *SettingsStore) TestChat(ctx context.Context, req llm.Request, referer string, client *http.Client, emit func(llm.Event) error) error {
	return s.streamChat(ctx, req, referer, client, emit, false)
}

func (s *SettingsStore) streamChat(ctx context.Context, req llm.Request, referer string, client *http.Client, emit func(llm.Event) error, requireEnabled bool) error {
	if client == nil {
		client = s.HTTP
	}
	settings, encrypted, err := s.load(ctx)
	if err != nil {
		return err
	}
	if requireEnabled && !settings.Enabled {
		return errors.New("assistant is disabled")
	}
	key := ""
	if encrypted != "" {
		key, err = s.Box.Decrypt(encrypted)
		if err != nil {
			return fmt.Errorf("decrypt LLM API key: %w", err)
		}
	}
	req.Model = settings.Model
	if req.MaxTokens <= 0 || req.MaxTokens > settings.MaxOutputTokens {
		req.MaxTokens = settings.MaxOutputTokens
	}
	return (&llm.Client{Provider: settings.Provider, BaseURL: settings.BaseURL, APIStyle: settings.APIStyle,
		APIKey: key, Referer: referer, HTTP: client, IdleTimeout: s.StreamIdleTimeout}).StreamChat(ctx, req, emit)
}
