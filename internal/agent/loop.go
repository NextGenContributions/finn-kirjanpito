package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

// Event is a transport-independent representation of an agent SSE event.
type Event struct {
	Type           string         `json:"-"`
	ConversationID string         `json:"conversation_id,omitempty"`
	MessageID      int64          `json:"message_id,omitempty"`
	Delta          string         `json:"delta,omitempty"`
	CallID         string         `json:"call_id,omitempty"`
	Name           string         `json:"name,omitempty"`
	ArgsSummary    string         `json:"args_summary,omitempty"`
	IsError        bool           `json:"is_error"`
	Summary        string         `json:"summary,omitempty"`
	Link           string         `json:"link,omitempty"`
	Token          string         `json:"token,omitempty"`
	ToolName       string         `json:"tool_name,omitempty"`
	Details        map[string]any `json:"details,omitempty"`
	ExpiresAt      string         `json:"expires_at,omitempty"`
	Resources      []string       `json:"resources,omitempty"`
	EntityURL      string         `json:"entity_url,omitempty"`
	Code           string         `json:"code,omitempty"`
	Message        string         `json:"message,omitempty"`
	StoppedReason  string         `json:"stopped_reason,omitempty"`
}

// Agent runs conversations using the shared registry. Scope must be "read" or
// "write"; browser sessions normally use "write" subject to the user's role.
type Agent struct {
	Store       *Store
	Settings    *SettingsStore
	Memory      *MemoryStore
	Registry    *tools.Registry
	Attachments *AttachmentStore
	Tools       tools.CallContext
	HTTP        *http.Client
	Referer     string
}

// New constructs an agent with the supplied stores and registry.
func New(store *Store, settings *SettingsStore, memory *MemoryStore, registry *tools.Registry) *Agent {
	return &Agent{Store: store, Settings: settings, Memory: memory, Registry: registry,
		Tools: tools.CallContext{Scope: "write", Lang: "en"}}
}

func (a *Agent) context(ctx context.Context, userID int64, conversation string) (tools.CallContext, error) {
	if a == nil || a.Store == nil || a.Store.DB == nil || a.Settings == nil || a.Memory == nil || a.Registry == nil {
		return tools.CallContext{}, errors.New("agent dependencies are unavailable")
	}
	if _, err := a.Store.GetConversation(ctx, userID, conversation); err != nil {
		return tools.CallContext{}, err
	}
	var user auth.User
	err := a.Store.DB.QueryRowContext(ctx, `SELECT id, email, name, role FROM users WHERE id = ?`, userID).
		Scan(&user.ID, &user.Email, &user.Name, &user.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return tools.CallContext{}, ErrNotFound
	}
	if err != nil {
		return tools.CallContext{}, fmt.Errorf("load agent user: %w", err)
	}
	cc := a.Tools
	cc.DB, cc.User, cc.Memory = a.Store.DB, user, a.Memory
	cc.Actor = ledger.AuditActor{Source: "agent", ConversationID: conversation}
	cc.Confirmed = false
	if cc.Scope != "read" && cc.Scope != "write" {
		return tools.CallContext{}, errors.New("invalid agent tool scope")
	}
	if cc.Lang == "" {
		cc.Lang = "en"
	}
	return cc, nil
}

// Turn persists a user message and runs the agent until completion or confirmation.
func (a *Agent) Turn(ctx context.Context, userID int64, conversationID, userMessage string, pageContext *PageContext, emit func(Event)) error {
	return a.TurnWithAttachments(ctx, userID, conversationID, userMessage, pageContext, nil, emit)
}

// TurnWithAttachments persists the message and its attachments before running the agent.
func (a *Agent) TurnWithAttachments(ctx context.Context, userID int64, conversationID, userMessage string, pageContext *PageContext, ids []string, emit func(Event)) error {
	if emit == nil || strings.TrimSpace(userMessage) == "" {
		return ErrInvalidInput
	}
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cc, err := a.context(ctx, userID, conversationID)
	if err != nil {
		return err
	}
	page, err := json.Marshal(pageContext)
	if err != nil {
		return err
	}
	if len(ids) > 0 && a.Attachments == nil {
		return errors.New("attachment store is unavailable")
	}
	if _, err = a.Store.AddUserMessageWithAttachments(ctx, userID, Message{Conversation: conversationID, Role: "user", Content: userMessage, PageContext: page}, ids); err != nil {
		return err
	}
	return a.run(ctx, cc, conversationID, pageContext, false, emit)
}

// ConfirmForUser additionally binds confirmation to the authenticated user and conversation.
func (a *Agent) ConfirmForUser(ctx context.Context, userID int64, conversationID, token string, emit func(Event)) error {
	if userID <= 0 || conversationID == "" {
		return ErrInvalidInput
	}
	return a.confirm(ctx, userID, conversationID, token, emit)
}

func (a *Agent) confirm(ctx context.Context, userID int64, conversationID, token string, emit func(Event)) error {
	if a == nil || a.Store == nil || a.Store.DB == nil || token == "" || emit == nil {
		return ErrInvalidInput
	}
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	var pending PendingConfirmation
	var args string
	err := a.Store.DB.QueryRowContext(ctx, `SELECT user_id, conversation_id, tool_call_id, tool_name, args_json
		FROM agent_pending_confirmations WHERE token = ?`, hashHex(token)).
		Scan(&pending.UserID, &pending.ConversationID, &pending.ToolCallID, &pending.ToolName, &args)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidConfirm
	}
	if err != nil {
		return fmt.Errorf("load confirmation: %w", err)
	}
	if userID != 0 && (userID != pending.UserID || conversationID != pending.ConversationID) {
		return ErrInvalidConfirm
	}
	cc, err := a.context(ctx, pending.UserID, pending.ConversationID)
	if err != nil {
		return err
	}
	messages, err := a.Store.ListMessages(ctx, pending.UserID, pending.ConversationID)
	if err != nil {
		return err
	}
	matches := false
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			if call.ID == pending.ToolCallID && call.Name == pending.ToolName && string(call.Args) == args &&
				call.Status == "awaiting_confirmation" {
				matches = true
			}
		}
	}
	if !matches {
		return ErrInvalidConfirm
	}
	tool, ok := a.Registry.Lookup(pending.ToolName)
	if !ok || (tool.Mode != tools.ModeDestructive && tool.Mode != tools.ModeWrite) {
		return ErrInvalidConfirm
	}
	if tool.Mode == tools.ModeDestructive {
		check := a.Registry.Execute(ctx, cc, pending.ToolName, json.RawMessage(args))
		if check.ConfirmRequired == nil {
			return ErrInvalidConfirm
		}
	}
	pending, err = a.Store.ConsumeConfirmation(ctx, token, pending.UserID, pending.ConversationID, pending.ToolName, json.RawMessage(args))
	if err != nil {
		return err
	}
	cc.Confirmed = true
	result := a.Registry.Execute(ctx, cc, pending.ToolName, pending.Args)
	raw, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode confirmed result: %w", err)
	}
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer persistCancel()
	status := "succeeded"
	if result.IsError || result.ConfirmRequired != nil {
		status = "failed"
	}
	if err = a.Store.FinishConfirmation(persistCtx, pending, status, raw, result); err != nil {
		return err
	}
	_, err = a.Store.AddMessage(persistCtx, cc.User.ID, Message{Conversation: pending.ConversationID, Role: "user",
		Content: fmt.Sprintf("[User confirmed and executed %s: %s]", pending.ToolName, raw)})
	if err != nil {
		return err
	}
	emitResult(emit, pending.ToolCallID, pending.ToolName, result)
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.run(ctx, cc, pending.ConversationID, nil, true, emit)
}

type streamedCall struct {
	id, name string
	args     strings.Builder
	ended    bool
}

func (a *Agent) run(ctx context.Context, cc tools.CallContext, conversation string, page *PageContext, followup bool, emit func(Event)) (runErr error) {
	pageJSON, err := json.Marshal(page)
	if err != nil {
		return fmt.Errorf("encode page context for tools: %w", err)
	}
	cc.PageContext = pageJSON
	defer func() {
		if runErr != nil {
			code := "provider_error"
			var provider *llm.ProviderError
			switch {
			case errors.Is(runErr, context.Canceled):
				emit(Event{Type: "done", StoppedReason: "cancelled"})
				return
			case errors.Is(runErr, context.DeadlineExceeded):
				code = "timeout"
			case errors.As(runErr, &provider):
				code = provider.Code
			}
			emit(Event{Type: "error", Code: code, Message: runErr.Error()})
		}
	}()
	settings, err := a.Settings.Load(ctx)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return errors.New("assistant is disabled")
	}
	var maxIterations int
	if err = a.Store.DB.QueryRowContext(ctx, `SELECT max_tool_iterations FROM agent_settings WHERE id = 1`).Scan(&maxIterations); err != nil {
		return fmt.Errorf("load iteration limit: %w", err)
	}
	if followup {
		maxIterations = 0
	}
	system, err := BuildSystemPrompt(ctx, a.Store.DB, a.Memory, cc.User, cc.Lang, page, time.Now())
	if err != nil {
		return err
	}
	webObserved := false
	for iteration := 0; ; iteration++ {
		messages, summary, err := a.history(ctx, cc.User.ID, conversation, settings.APIStyle)
		if err != nil {
			return err
		}
		var available []tools.Tool
		if !followup {
			available = a.Registry.List(cc)
		}
		if err = a.loadAttachments(ctx, cc.User.ID, messages); err != nil {
			return err
		}
		req, err := buildRequest(settings.APIStyle, system, summary, messages, available)
		if err != nil {
			return err
		}
		assistant, err := a.Store.AddMessage(ctx, cc.User.ID, Message{Conversation: conversation, Role: "assistant"})
		if err != nil {
			return err
		}
		emit(Event{Type: "message_start", ConversationID: conversation, MessageID: assistant.ID})
		var text strings.Builder
		calls := map[int]*streamedCall{}
		streamErr := a.Settings.StreamChat(ctx, req, a.Referer, a.HTTP, func(e llm.Event) error {
			switch e.Type {
			case "text_delta":
				text.WriteString(e.Text)
				emit(Event{Type: "text_delta", Delta: e.Text})
			case "tool_call_start":
				calls[e.Index] = &streamedCall{id: e.CallID, name: e.Name}
			case "tool_call_args":
				if calls[e.Index] == nil {
					return errors.New("tool arguments without call")
				}
				calls[e.Index].args.WriteString(e.Text)
			case "tool_call_end":
				if calls[e.Index] == nil {
					return errors.New("tool end without call")
				}
				calls[e.Index].ended = true
			}
			return ctx.Err()
		})
		assistant.Content = text.String()
		if streamErr == nil {
			indices := make([]int, 0, len(calls))
			for index := range calls {
				indices = append(indices, index)
			}
			sort.Ints(indices)
			ids := make(map[string]bool, len(indices))
			for _, index := range indices {
				call := calls[index]
				if call.id == "" || call.name == "" || !call.ended || ids[call.id] {
					streamErr = errors.New("incomplete tool call")
					break
				}
				ids[call.id] = true
				args := []byte(call.args.String())
				if !json.Valid(args) {
					args, _ = json.Marshal(call.args.String())
				}
				assistant.ToolCalls = append(assistant.ToolCalls, ToolCallRecord{ID: call.id, Name: call.name, Args: args, Status: "pending"})
			}
		}
		if streamErr != nil {
			assistant.ToolCalls = nil
		}
		// Preserve already streamed text even when the provider or caller stops.
		persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = a.updateAssistant(persistCtx, assistant)
		persistCancel()
		if err != nil {
			return err
		}
		if streamErr != nil {
			return streamErr
		}
		if len(assistant.ToolCalls) == 0 {
			emit(Event{Type: "done", StoppedReason: "stop"})
			return nil
		}
		completed := false
		defer func(message Message) {
			if runErr != nil && !completed {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				if cleanupErr := a.closeUnfinishedCalls(cleanupCtx, cc.User.ID, message); cleanupErr != nil {
					runErr = errors.Join(runErr, cleanupErr)
				}
			}
		}(assistant)
		stop := ""
		var confirmation *Event
		if iteration >= maxIterations {
			stop = "max_iterations"
		}
		for i := range assistant.ToolCalls {
			call := &assistant.ToolCalls[i]
			if stop != "" {
				if err = a.persistSkipped(ctx, cc.User.ID, conversation, *call); err != nil {
					return err
				}
				call.Status = "cancelled"
				continue
			}
			emit(Event{Type: "tool_start", CallID: call.ID, Name: call.Name, ArgsSummary: string(call.Args)})
			cc.RequireWriteConfirmation = webObserved
			result := a.Registry.Execute(ctx, cc, call.Name, call.Args)
			if call.Name == "web_search" || call.Name == "web_scrape" {
				webObserved = true
			}
			raw, encodeErr := json.Marshal(result)
			if encodeErr != nil {
				return fmt.Errorf("encode tool result: %w", encodeErr)
			}
			call.Result, call.Status = raw, "succeeded"
			if result.IsError {
				call.Status = "failed"
			}
			content := string(raw)
			var token string
			var expires string
			if result.ConfirmRequired != nil {
				call.Status = "awaiting_confirmation"
				details, marshalErr := json.Marshal(result.ConfirmRequired.Details)
				if marshalErr != nil {
					return marshalErr
				}
				token, err = a.Store.CreateConfirmation(ctx, PendingConfirmation{UserID: cc.User.ID, ConversationID: conversation,
					ToolCallID: call.ID, ToolName: call.Name, Args: call.Args, Summary: result.ConfirmRequired.Summary, Details: details}, 15*time.Minute)
				if err != nil {
					return err
				}
				err = a.Store.DB.QueryRowContext(ctx, `SELECT expires_at FROM agent_pending_confirmations WHERE token = ?`, hashHex(token)).Scan(&expires)
				if err != nil {
					return err
				}
				receipt, marshalErr := json.Marshal(map[string]string{"status": "awaiting_user_confirmation", "summary": result.ConfirmRequired.Summary})
				if marshalErr != nil {
					return marshalErr
				}
				content, stop = string(receipt), "confirm_pending"
			}
			persistCtx := ctx
			persistCancel := func() {}
			if ctx.Err() != nil {
				persistCtx, persistCancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			}
			_, err = a.Store.AddMessage(persistCtx, cc.User.ID, Message{Conversation: conversation, Role: "tool", Content: content,
				ToolCallID: call.ID, ToolName: call.Name, ToolArgs: call.Args, ToolResult: raw,
				ToolStatus: call.Status, ToolIsError: result.IsError, ToolSummary: result.Summary, ToolLink: result.Link})
			persistCancel()
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			if token != "" {
				confirmation = &Event{Type: "confirm_required", Token: token, ToolName: call.Name, Summary: result.ConfirmRequired.Summary,
					Details: result.ConfirmRequired.Details, ExpiresAt: expires}
			} else {
				emitResult(emit, call.ID, call.Name, result)
			}
		}
		if err = a.updateAssistant(ctx, assistant); err != nil {
			return err
		}
		completed = true
		if confirmation != nil {
			emit(*confirmation)
		}
		if stop != "" {
			emit(Event{Type: "done", StoppedReason: stop})
			return nil
		}
	}
}

// closeUnfinishedCalls keeps later requests valid even when a turn is interrupted.
func (a *Agent) closeUnfinishedCalls(ctx context.Context, userID int64, message Message) error {
	for i := range message.ToolCalls {
		call := &message.ToolCalls[i]
		var status, result string
		err := a.Store.DB.QueryRowContext(ctx, `SELECT tool_status, tool_result_json FROM agent_messages
			WHERE conversation_id = ? AND role = 'tool' AND tool_call_id = ? AND id > ? ORDER BY id LIMIT 1`,
			message.Conversation, call.ID, message.ID).Scan(&status, &result)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if err = a.persistSkipped(ctx, userID, message.Conversation, *call); err != nil {
				return err
			}
			call.Status = "cancelled"
		case err != nil:
			return err
		default:
			call.Status = status
			call.Result = json.RawMessage(result)
		}
	}
	return a.updateAssistant(ctx, message)
}

func (a *Agent) updateAssistant(ctx context.Context, m Message) error {
	calls, err := json.Marshal(m.ToolCalls)
	if err != nil {
		return err
	}
	if m.ToolCalls == nil {
		calls = []byte("[]")
	}
	_, err = a.Store.DB.ExecContext(ctx, `UPDATE agent_messages SET content = ?, tool_calls_json = ? WHERE id = ? AND conversation_id = ?`,
		m.Content, string(calls), m.ID, m.Conversation)
	if err != nil {
		return fmt.Errorf("update assistant message: %w", err)
	}
	_, err = a.Store.DB.ExecContext(ctx, `UPDATE agent_conversations SET last_message_preview = ? WHERE id = ?
		AND NOT EXISTS (SELECT 1 FROM agent_messages WHERE conversation_id = ? AND id > ?)`,
		truncateRunes(strings.TrimSpace(m.Content), previewRunes), m.Conversation, m.Conversation, m.ID)
	return err
}

func (a *Agent) persistSkipped(ctx context.Context, userID int64, conversation string, call ToolCallRecord) error {
	raw := json.RawMessage(`{"status":"cancelled"}`)
	_, err := a.Store.AddMessage(ctx, userID, Message{Conversation: conversation, Role: "tool", Content: string(raw),
		ToolCallID: call.ID, ToolName: call.Name, ToolArgs: call.Args, ToolResult: raw, ToolStatus: "cancelled"})
	return err
}

func emitResult(emit func(Event), id, name string, result tools.ToolResult) {
	emit(Event{Type: "tool_result", CallID: id, Name: name, IsError: result.IsError, Summary: result.Summary, Link: result.Link})
	if !result.IsError && result.ConfirmRequired == nil && len(result.DirtyKeys) > 0 {
		emit(Event{Type: "page_dirty", Resources: result.DirtyKeys, EntityURL: result.Link})
	}
}
