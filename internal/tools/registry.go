// Package tools provides a shared, guarded interface to application services.
package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/docs"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/websearch"
)

// ToolMode describes the impact of a tool.
type ToolMode int

const (
	ModeRead ToolMode = iota
	ModeWrite
	ModeDestructive
)

// Exposure determines which front doors may invoke a tool.
type Exposure int

const (
	ExposureBoth Exposure = iota
	ExposureAgentOnly
	ExposureMCPOnly
)

func (e Exposure) allows(source string) bool {
	return e == ExposureBoth || e == ExposureAgentOnly && source == "agent" || e == ExposureMCPOnly && source == "mcp"
}

type ConfirmationPrompt struct {
	Summary string         `json:"summary"`
	Details map[string]any `json:"details,omitempty"`
}

type ToolResult struct {
	Data            any                 `json:"data,omitempty"`
	Summary         string              `json:"summary"`
	Link            string              `json:"link,omitempty"`
	DirtyKeys       []string            `json:"dirty_keys,omitempty"`
	ConfirmRequired *ConfirmationPrompt `json:"confirm_required,omitempty"`
	IsError         bool                `json:"is_error,omitempty"`
	ErrorCode       string              `json:"error_code,omitempty"`
	ErrorHint       string              `json:"error_hint,omitempty"`
}

type CallContext struct {
	DB                       *sql.DB
	FileStore                *files.Store
	DocsIndex                *docs.Index
	DataDir                  string
	User                     auth.User
	Actor                    ledger.AuditActor
	Scope                    string
	Lang                     string
	Confirmed                bool
	RequireWriteConfirmation bool
	PageContext              json.RawMessage
	Memory                   Memory
	WebSearch                *websearch.Service
}

// Memory is the authenticated user's assistant memory store.
type Memory interface {
	Read(userID int64) (string, error)
	Update(ctx context.Context, userID int64, mode, text, oldText, newText string) (int, error)
}

type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	Mode        ToolMode
	Exposure    Exposure
	AdminOnly   bool
	DirtyKeys   []string
	Handler     func(context.Context, CallContext, json.RawMessage) ToolResult
}

// Registry stores the set of available tools.
type Registry struct {
	tools     map[string]Tool
	webSearch *websearch.Service
}

// Lookup returns a tool registration regardless of the caller's permissions.
func (r *Registry) Lookup(name string) (Tool, bool) {
	tool, ok := r.tools[name]
	return tool, ok
}

// NewRegistry constructs a registry of implemented tools.
func NewRegistry(webSearch ...*websearch.Service) *Registry {
	r := &Registry{tools: make(map[string]Tool)}
	if len(webSearch) > 0 {
		r.webSearch = webSearch[0]
	}
	r.registerDocs()
	r.registerAccountsContacts()
	r.registerProducts()
	r.registerReadOnlyAccounting()
	r.registerVATFiling()
	r.registerEUSalesList()
	r.registerInvoicing()
	r.registerPurchaseImport()
	r.registerJournalBank()
	r.registerServiceTools()
	r.registerPageContextTools()
	r.registerYearEnd()
	r.registerOpening()
	r.registerSchedules()
	r.registerIncomeTax()
	r.registerMemory()
	r.registerWebSearch()
	return r
}

// Register adds a tool; duplicate names and incomplete registrations are rejected.
func (r *Registry) Register(tool Tool) error {
	if tool.Name == "" || tool.Handler == nil || !json.Valid(tool.InputSchema) {
		return fmt.Errorf("invalid tool registration")
	}
	if _, exists := r.tools[tool.Name]; exists {
		return fmt.Errorf("duplicate tool %q", tool.Name)
	}
	r.tools[tool.Name] = tool
	return nil
}

// List returns tools visible to a caller.
func (r *Registry) List(cc CallContext) []Tool {
	if cc.WebSearch == nil {
		cc.WebSearch = r.webSearch
	}
	var result []Tool
	for _, tool := range r.tools {
		if !tool.Exposure.allows(cc.Actor.Source) ||
			cc.Scope == "read" && tool.Mode != ModeRead || tool.AdminOnly && cc.User.Role != "admin" ||
			(tool.Name == "memory_read" || tool.Name == "memory_update") && cc.Memory == nil ||
			(tool.Name == "web_search" || tool.Name == "web_scrape") && !webSearchToolVisible(cc, tool.Name) {
			continue
		}
		result = append(result, tool)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// Execute validates and authorizes a call before invoking its handler.
func (r *Registry) Execute(ctx context.Context, cc CallContext, name string, args json.RawMessage) ToolResult {
	tool, ok := r.tools[name]
	if !ok {
		return toolError("unknown_tool", "Unknown tool")
	}
	if !tool.Exposure.allows(cc.Actor.Source) {
		if tool.Exposure == ExposureAgentOnly {
			return toolError("not_exposed", "Tool is available only in Agent mode")
		}
		return toolError("not_exposed", "Tool is available only via MCP")
	}
	if cc.Scope != "write" && (cc.Scope != "read" || tool.Mode != ModeRead) {
		return toolError("insufficient_scope", "A write scope is required")
	}
	if tool.AdminOnly && cc.User.Role != "admin" {
		return toolError("admin_required", "Administrator role is required")
	}
	if err := validateArgs(tool.InputSchema, args); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if cc.WebSearch == nil {
		cc.WebSearch = r.webSearch
	}
	if !cc.Confirmed && tool.Mode == ModeWrite && cc.RequireWriteConfirmation {
		summary := tool.Description + " — " + string(args) + " (review these details before approving)."
		return ToolResult{Summary: summary, ConfirmRequired: &ConfirmationPrompt{Summary: summary, Details: map[string]any{"arguments": json.RawMessage(args)}}}
	}
	if !cc.Confirmed && tool.Mode == ModeDestructive {
		summary := tool.Description + " — " + string(args) + " (review these details before approving)."
		return ToolResult{Summary: summary, ConfirmRequired: &ConfirmationPrompt{Summary: summary, Details: map[string]any{"arguments": json.RawMessage(args)}}}
	}
	timeout := 15 * time.Second
	switch name {
	case "bank_import_commit", "web_scrape":
		timeout = 30 * time.Second
	case "reports_books_export":
		timeout = BooksExportTimeout
	}
	ctx, cancel := context.WithTimeout(ledger.WithAuditActor(ctx, cc.Actor), timeout)
	defer cancel()
	result := tool.Handler(ctx, cc, args)
	if !result.IsError && result.ConfirmRequired == nil && result.DirtyKeys == nil {
		result.DirtyKeys = tool.DirtyKeys
	}
	return result
}

func toolError(code, message string) ToolResult {
	return ToolResult{IsError: true, ErrorCode: code, Summary: message}
}
