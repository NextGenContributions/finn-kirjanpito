package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestRegistryValidationAuthorizationAndAudit(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	defer database.Close()
	r := NewRegistry()
	calls := 0
	err = r.Register(Tool{
		Name: "test_write", Description: "Confirm the test write", Mode: ModeDestructive, AdminOnly: true,
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["cents","mode","lines"],"properties":{"cents":{"type":"integer","minimum":1},"mode":{"type":"string","enum":["yes","no"]},"lines":{"type":"array","minItems":1,"items":{"type":"object","additionalProperties":false,"required":["value"],"properties":{"value":{"type":"integer"}}}}}}`),
		Handler: func(ctx context.Context, cc CallContext, _ json.RawMessage) ToolResult {
			calls++
			if auditErr := ledger.WriteAudit(ctx, cc.DB, nil, "test", "test", nil, "test"); auditErr != nil {
				t.Fatal(auditErr)
			}
			return ToolResult{Summary: "done"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cc := CallContext{DB: database, Scope: "write", User: auth.User{Role: "admin"}, Actor: ledger.AuditActor{Source: "agent", ConversationID: "conversation"}}
	valid := json.RawMessage(`{"cents":100,"mode":"yes","lines":[{"value":1}]}`)
	for _, invalid := range []string{
		`{"mode":"yes","lines":[{"value":1}]}`,
		`{"cents":100,"mode":"yes","lines":[{"value":1}],"extra":1}`,
		`{"cents":1.5,"mode":"yes","lines":[{"value":1}]}`,
		`{"cents":100,"mode":"maybe","lines":[{"value":1}]}`,
		`{"cents":100,"mode":"yes","lines":[{"value":1,"extra":2}]}`,
	} {
		if got := r.Execute(context.Background(), cc, "test_write", json.RawMessage(invalid)); got.ErrorCode != "invalid_arguments" {
			t.Errorf("input %s: %+v", invalid, got)
		}
	}
	cc.Scope = "read"
	if got := r.Execute(context.Background(), cc, "test_write", valid); got.ErrorCode != "insufficient_scope" {
		t.Fatalf("scope: %+v", got)
	}
	cc.Scope, cc.User.Role = "write", "member"
	if got := r.Execute(context.Background(), cc, "test_write", valid); got.ErrorCode != "admin_required" {
		t.Fatalf("role: %+v", got)
	}
	cc.User.Role = "admin"
	if got := r.Execute(context.Background(), cc, "test_write", valid); got.ConfirmRequired == nil || calls != 0 {
		t.Fatalf("confirmation: %+v calls=%d", got, calls)
	}
	cc.Confirmed = true
	if got := r.Execute(context.Background(), cc, "test_write", valid); got.IsError || calls != 1 {
		t.Fatalf("execution: %+v calls=%d", got, calls)
	}
	var source, conversation string
	if err := database.QueryRow(`SELECT actor_source, conversation_id FROM audit_log WHERE action = 'test'`).Scan(&source, &conversation); err != nil || source != "agent" || conversation != "conversation" {
		t.Fatalf("audit: %s %s %v", source, conversation, err)
	}
}

func TestContactAndAccountTools(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	userID, err := auth.CreateUser(context.Background(), database, "tools@example.com", "Tools", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry()
	cc := CallContext{DB: database, Scope: "write", User: auth.User{ID: userID, Role: "admin"}, Actor: ledger.AuditActor{Source: "agent", ConversationID: "test-conversation"}}
	result := r.Execute(context.Background(), cc, "contact_create", json.RawMessage(`{"type":"customer","name":"Example Oy"}`))
	if result.IsError {
		t.Fatalf("create contact: %+v", result)
	}
	result = r.Execute(context.Background(), cc, "contacts_list", json.RawMessage(`{"type":"customer"}`))
	if result.IsError {
		t.Fatalf("list contacts: %+v", result)
	}
	contacts := result.Data.(map[string]any)["contacts"].([]map[string]any)
	if len(contacts) != 1 || contacts[0]["name"] != "Example Oy" {
		t.Fatalf("contacts: %+v", contacts)
	}
	result = r.Execute(context.Background(), cc, "accounts_list", json.RawMessage(`{"type":"asset"}`))
	if result.IsError || len(result.Data.(map[string]any)["accounts"].([]map[string]any)) == 0 {
		t.Fatalf("accounts: %+v", result)
	}
	var source, conversation string
	if err := database.QueryRow(`SELECT actor_source, conversation_id FROM audit_log WHERE action = 'contact_created'`).Scan(&source, &conversation); err != nil || source != "agent" || conversation != "test-conversation" {
		t.Fatalf("contact audit: %q %q %v", source, conversation, err)
	}
}
