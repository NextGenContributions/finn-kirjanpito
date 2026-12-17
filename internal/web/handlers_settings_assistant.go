package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/websearch"
)

type assistantSettingsView struct {
	baseView
	Memory string
	Bytes  int
	Saved  bool
	LLM    agent.Settings
	Search websearch.Settings
}

func (s *Server) renderAssistantSettings(w http.ResponseWriter, r *http.Request, status int, content, errKey string) {
	view := assistantSettingsView{
		baseView: s.newBaseView(r, "assistant.settings", "settings"),
		Memory:   content,
		Bytes:    len(content),
		Saved:    r.URL.Query().Get("saved") == "1",
	}
	if view.IsAdmin {
		settings, err := s.assistant.Settings.Load(r.Context())
		if err != nil {
			slog.Error("load assistant provider settings", "error", err)
			http.Error(w, i18n.T(view.Lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		search, err := s.webSearchSettings.Load(r.Context())
		if err != nil {
			slog.Error("load assistant web search settings", "error", err)
			http.Error(w, i18n.T(view.Lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		view.LLM, view.Search = settings, search
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(view.Lang, errKey)
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, status, "settings_assistant.html", view)
}

func webSearchProviderOr(provider string) string {
	if provider == "" {
		return websearch.ProviderDuckDuckGo
	}
	return provider
}

func (s *Server) handleAssistantSettingsPost(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAdminUser(r)
	if !ok {
		s.renderForbidden(w, r)
		return
	}
	maxOutput, err := strconv.Atoi(r.FormValue("max_output_tokens"))
	if err != nil {
		maxOutput = 4096
	}
	err = s.assistant.Settings.Save(r.Context(), agent.SettingsInput{
		Enabled:  r.FormValue("enabled") == "1",
		Provider: r.FormValue("provider"), BaseURL: r.FormValue("base_url"),
		APIStyle: r.FormValue("api_style"), Model: r.FormValue("model"),
		APIKey: r.FormValue("api_key"), ClearAPIKey: r.FormValue("clear_api_key") == "1",
		MaxOutputTokens:    maxOutput,
		DocumentProcessing: r.FormValue("document_processing") == "1",
	})
	if err != nil {
		slog.Warn("reject assistant settings", "error", err)
		content, readErr := s.memory.Read(sess.UserID)
		if readErr != nil {
			slog.Error("read assistant memory after settings error", "error", readErr)
			http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
			return
		}
		s.renderAssistantSettings(w, r, http.StatusUnprocessableEntity, content, "assistant.settings_invalid")
		return
	}
	if err := s.webSearchSettings.Save(r.Context(), websearch.SettingsInput{
		Enabled: r.FormValue("web_search_enabled") == "1", Provider: webSearchProviderOr(r.FormValue("search_provider")),
		SearXNGBaseURL: r.FormValue("searxng_base_url"), BraveAPIKey: r.FormValue("brave_api_key"),
		ClearBraveAPIKey: r.FormValue("clear_brave_key") == "1", FirecrawlAPIKey: r.FormValue("firecrawl_api_key"),
		ClearFirecrawlAPIKey: r.FormValue("clear_firecrawl_key") == "1",
	}); err != nil {
		slog.Warn("reject assistant web search settings", "error", err)
		content, readErr := s.memory.Read(sess.UserID)
		if readErr != nil {
			slog.Error("read assistant memory after settings error", "error", readErr)
			http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
			return
		}
		s.renderAssistantSettings(w, r, http.StatusUnprocessableEntity, content, "assistant.settings_invalid")
		return
	}
	detail := "enabled provider_preset base_url api_style model	max_output_tokens document_processing llm_api_key web_search_enabled web_search_provider searxng_base_url brave_api_key firecrawl_api_key (key values redacted)"
	if err := ledger.WriteAudit(r.Context(), s.db, &sess.User.ID, "assistant_settings_updated", "agent_settings", nil, detail); err != nil {
		slog.Error("audit assistant settings", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings/assistant?saved=1", http.StatusSeeOther)
}

func (s *Server) handleAssistantTestLLM(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	request := llm.Request{
		MaxTokens: 32,
		Messages:  json.RawMessage(`[{"role":"user","content":"Reply with OK"}]`),
		Input:     json.RawMessage(`[{"role":"user","content":[{"type":"input_text","text":"Reply with OK"}]}]`),
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	started := time.Now()
	err := s.assistant.Settings.TestChat(ctx, request, r.Host, nil, func(llm.Event) error { return nil })
	latency := time.Since(started).Milliseconds()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		slog.Warn("assistant provider test failed", "error", err)
		status := 0
		var providerErr *llm.ProviderError
		if errors.As(err, &providerErr) {
			status = providerErr.Status
		}
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": false, "message": i18n.T(i18n.DetectLang(r), "assistant.test_failed"),
			"error": err.Error(), "status": status, "latency_ms": latency,
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "message": i18n.T(i18n.DetectLang(r), "assistant.test_success"), "status": http.StatusOK, "latency_ms": latency})
}

func (s *Server) handleAssistantTestWeb(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	var err error
	message := i18n.T(i18n.DetectLang(r), "assistant.test_success")
	if r.URL.Path == "/settings/assistant/test-search" {
		var count int
		count, err = s.assistant.Tools.WebSearch.TestSearch(ctx)
		if err == nil {
			message = fmt.Sprintf("%s (%d)", message, count)
		}
	} else {
		err = s.assistant.Tools.WebSearch.TestScrape(ctx)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		slog.Warn("assistant web provider test failed", "error", err)
		message = i18n.T(i18n.DetectLang(r), "assistant.test_failed")
		var providerErr *websearch.Error
		if errors.As(err, &providerErr) {
			message = providerErr.Hint
		}
		w.WriteHeader(http.StatusBadGateway)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": err == nil, "message": message})
}

func (s *Server) handleAssistantSettingsGet(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	content, err := s.memory.Read(sess.UserID)
	if err != nil {
		slog.Error("read assistant memory", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	s.renderAssistantSettings(w, r, http.StatusOK, content, "")
}

func (s *Server) handleAssistantMemoryPost(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	content := r.FormValue("memory")
	if r.FormValue("clear") == "1" {
		content = ""
	}
	if len(content) > agent.MaxMemoryBytes || !utf8.ValidString(content) {
		s.renderAssistantSettings(w, r, http.StatusUnprocessableEntity, content, "assistant.memory_limit")
		return
	}
	if _, err := s.memory.Update(r.Context(), sess.UserID, "overwrite", content, "", ""); err != nil {
		slog.Error("save assistant memory", "error", err)
		s.renderAssistantSettings(w, r, http.StatusInternalServerError, content, "err.internal")
		return
	}
	http.Redirect(w, r, "/settings/assistant?saved=1", http.StatusSeeOther)
}
