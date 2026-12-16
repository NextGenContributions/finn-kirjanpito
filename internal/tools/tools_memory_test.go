package tools_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

func TestMemoryToolsAreAgentOnly(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec(`INSERT INTO users (id,email,name,password_hash,role,created_at) VALUES (1,'a@example.test','A','x','member','2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	cc := tools.CallContext{User: auth.User{ID: 1}, Scope: "write", Actor: ledger.AuditActor{Source: "agent"}, Memory: agent.NewMemoryStore(dir, database)}
	registry := tools.NewRegistry()
	result := registry.Execute(context.Background(), cc, "memory_update", json.RawMessage(`{"mode":"append","text":"preference"}`))
	if result.IsError {
		t.Fatalf("update memory: %+v", result)
	}
	result = registry.Execute(context.Background(), cc, "memory_read", json.RawMessage(`{}`))
	if result.IsError || result.Data.(map[string]any)["content"] != "preference" {
		t.Fatalf("read memory: %+v", result)
	}
	cc.Actor.Source = "mcp"
	if result = registry.Execute(context.Background(), cc, "memory_read", json.RawMessage(`{}`)); !result.IsError || result.ErrorCode != "not_exposed" {
		t.Fatalf("MCP read: %+v", result)
	}
	for _, tool := range registry.List(cc) {
		if tool.Name == "memory_read" || tool.Name == "memory_update" {
			t.Fatalf("memory tool exposed to MCP: %s", tool.Name)
		}
	}
}
