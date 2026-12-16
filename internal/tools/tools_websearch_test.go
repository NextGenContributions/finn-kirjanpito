package tools

import (
	"context"
	"encoding/json"
	"testing"

	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/websearch"
)

func TestWebSearchToolsAgentVisibilityAndDisabledError(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec(`INSERT INTO users (id,email,name,password_hash,role,created_at)
		VALUES (1,'agent@example.test','Agent','x','admin','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO agent_conversations (id,user_id,title,created_at,updated_at)
		VALUES ('agent-web-search',1,'test','now','now')`); err != nil {
		t.Fatal(err)
	}
	store := &websearch.SettingsStore{DB: database, Box: settingscrypto.SecretBox{DataDir: dir}}
	if err := store.Save(context.Background(), websearch.SettingsInput{
		Enabled: true, Provider: websearch.ProviderDuckDuckGo, FirecrawlAPIKey: "firecrawl-key",
	}); err != nil {
		t.Fatal(err)
	}
	service := websearch.NewService(store)
	registry := NewRegistry(service)
	cc := CallContext{
		DB: database, Scope: "read", WebSearch: nil,
		Actor: ledger.AuditActor{Source: "agent", ConversationID: "agent-web-search"},
	}
	visible := make(map[string]bool)
	for _, tool := range registry.List(cc) {
		visible[tool.Name] = true
	}
	if !visible["web_search"] || !visible["web_scrape"] {
		t.Fatalf("enabled agent tools missing: search=%v scrape=%v", visible["web_search"], visible["web_scrape"])
	}
	cc.Actor.Source = "mcp"
	for _, tool := range registry.List(cc) {
		if tool.Name == "web_search" || tool.Name == "web_scrape" {
			t.Fatalf("agent-only tool %q exposed to MCP", tool.Name)
		}
	}

	if err := store.Save(context.Background(), websearch.SettingsInput{
		Enabled: true, Provider: websearch.ProviderDuckDuckGo, ClearFirecrawlAPIKey: true,
	}); err != nil {
		t.Fatal(err)
	}
	cc.Actor.Source = "agent"
	visible = make(map[string]bool)
	for _, tool := range registry.List(cc) {
		visible[tool.Name] = true
	}
	if !visible["web_search"] || visible["web_scrape"] {
		t.Fatalf("tool enablement does not reflect Firecrawl config: %+v", visible)
	}

	if err := store.Save(context.Background(), websearch.SettingsInput{Provider: websearch.ProviderDuckDuckGo}); err != nil {
		t.Fatal(err)
	}
	result := registry.Execute(context.Background(), cc, "web_search", json.RawMessage(`{"query":"query"}`))
	if result.ErrorCode != "search_disabled" || !result.IsError {
		t.Fatalf("disabled provider result = %+v", result)
	}
}
