package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
)

func TestSettingsEncryptedAndWriteOnly(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	store := SettingsStore{DB: database, Box: settingscrypto.SecretBox{DataDir: dir}}
	ctx := context.Background()
	defaults, err := store.Load(ctx)
	if err != nil || defaults.Enabled || defaults.APIKeySet || defaults.MaxOutputTokens != 4096 || defaults.DocumentProcessing {
		t.Fatalf("defaults: %+v %v", defaults, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-key-value" {
			t.Error("missing key")
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	store.HTTP = testHTTPClient(server.URL)
	input := SettingsInput{Enabled: true, Provider: "custom", BaseURL: "https://api.example.test/v1", APIStyle: llm.ChatCompletions,
		Model: "model", APIKey: "private-key-value", MaxOutputTokens: 4096, DocumentProcessing: true}
	if err = store.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load(ctx)
	if err != nil || !saved.APIKeySet || !saved.DocumentProcessing || strings.Contains(fmt.Sprintf("%+v", saved), input.APIKey) {
		t.Fatalf("settings: %+v %v", saved, err)
	}
	var encrypted string
	if err = database.QueryRow(`SELECT llm_api_key_enc FROM agent_settings WHERE id = 1`).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if encrypted == "" || strings.Contains(encrypted, input.APIKey) {
		t.Fatal("key was not encrypted")
	}
	input.APIKey = ""
	if err = store.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	if err = store.StreamChat(ctx, llm.Request{Messages: json.RawMessage(`[]`)}, "", nil, func(llm.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "private-key-value") {
		t.Fatal("API key appeared in logs")
	}
	input.ClearAPIKey = true
	if err = store.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Load(ctx)
	if err != nil || saved.APIKeySet {
		t.Fatalf("clear: %+v %v", saved, err)
	}
	input.Enabled = false
	input.Provider = "openai"
	input.BaseURL, input.APIStyle = "", ""
	if err = store.Save(ctx, input); err != nil {
		t.Fatal(err)
	}
	saved, err = store.Load(ctx)
	if err != nil || saved.BaseURL != "https://api.openai.com/v1" || saved.APIStyle != llm.Responses {
		t.Fatalf("preset: %+v %v", saved, err)
	}
	if err = store.StreamChat(ctx, llm.Request{}, "", nil, func(llm.Event) error { return nil }); err == nil {
		t.Fatal("disabled assistant streamed")
	}
}
