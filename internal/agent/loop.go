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
	Type           string          `json:"-"`
	ConversationID string          `json:"conversation_id,omitempty"`
	Title          string          `json:"title,omitempty"`
	TurnID         string          `json:"turn_id,omitempty"`
	UserMessageID  int64           `json:"user_message_id,omitempty"`
	MessageID      int64           `json:"message_id,omitempty"`
	CreatedAt      string          `json:"created_at,omitempty"`
	UpdatedAt      string          `json:"updated_at,omitempty"`
	Delta          string          `json:"delta,omitempty"`
	CallID         string          `json:"call_id,omitempty"`
	Name           string          `json:"name,omitempty"`
	ArgsSummary    string          `json:"args_summary,omitempty"`
	Args           json.RawMessage `json:"args,omitempty"`
	Result         json.RawMessage `json:"result,omitempty"`
	Status         string          `json:"status,omitempty"`
	IsError        bool            `json:"is_error,omitempty"`
	Summary        string          `json:"summary,omitempty"`
	Link           string          `json:"link,omitempty"`
	Token          string          `json:"token,omitempty"`
	ToolName       string          `json:"tool_name,omitempty"`
	Details        map[string]any  `json:"details,omitempty"`
	ExpiresAt      string          `json:"expires_at,omitempty"`
	Resources      []string        `json:"resources,omitempty"`
	EntityURL      string          `json:"entity_url,omitempty"`
	Code           string          `json:"code,omitempty"`
	Message        string          `json:"message,omitempty"`
	Content        string          `json:"content,omitempty"`
	ContentHTML    string          `json:"content_html,omitempty"`
	PartialHTML    string          `json:"partial_content_html,omitempty"`
	NoticeCode     string          `json:"notice_code,omitempty"`
	Retryable      bool            `json:"retryable,omitempty"`
	StoppedReason  string          `json:"stopped_reason,omitempty"`
	Turn           *TranscriptTurn `json:"turn,omitempty"`
}

func (event Event) MarshalJSON() ([]byte, error) {
	type eventJSON Event
	raw, err := json.Marshal(eventJSON(event))
	if err != nil {
		return nil, err
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	switch event.Type {
	case "tool_result":
		payload["is_error"], _ = json.Marshal(event.IsError)
	case "message_done":
		payload["content"], _ = json.Marshal(event.Content)
		payload["content_html"], _ = json.Marshal(event.ContentHTML)
	case "turn_error", "turn_aborted":
		payload["partial_content_html"], _ = json.Marshal(event.PartialHTML)
		if event.Type == "turn_error" {
			payload["retryable"], _ = json.Marshal(event.Retryable)
		}
	}
	return json.Marshal(payload)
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
	turnCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cc, err := a.context(turnCtx, userID, conversationID)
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
	user, err := a.Store.AddUserMessageWithAttachments(turnCtx, userID, Message{Conversation: conversationID, Role: "user", Content: userMessage, PageContext: page}, ids)
	if err != nil {
		return err
	}
	return a.run(turnCtx, cc, conversationID, pageContext, false, user.ID, emit)
}

// RunPersistedTurn runs the agent for a user message already committed by the
// caller, as used by the atomic lazy-conversation creation endpoint.
func (a *Agent) RunPersistedTurn(ctx context.Context, userID int64, conversationID string, userMessageID int64,
	pageContext *PageContext, emit func(Event)) error {
	if emit == nil || userID <= 0 || conversationID == "" || userMessageID <= 0 {
		return ErrInvalidInput
	}
	turnCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cc, err := a.context(turnCtx, userID, conversationID)
	if err != nil {
		return err
	}
	return a.run(turnCtx, cc, conversationID, pageContext, false, userMessageID, emit)
}

// ConfirmForUser additionally binds confirmation to the authenticated user and conversation.
func (a *Agent) ConfirmForUser(ctx context.Context, userID int64, conversationID, token string, emit func(Event)) error {
	if userID <= 0 || conversationID == "" {
		return ErrInvalidInput
	}
	turnCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	return a.confirm(turnCtx, userID, conversationID, token, emit)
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
		Content: fmt.Sprintf("[User confirmed and executed %s: %s]", pending.ToolName, raw), IsInternal: true})
	if err != nil {
		return err
	}
	emitResult(emit, pending.ToolCallID, pending.ToolName, result)
	if err := ctx.Err(); err != nil {
		messages, loadErr := a.Store.ListMessages(persistCtx, pending.UserID, pending.ConversationID)
		if loadErr == nil {
			for i := len(messages) - 1; i >= 0; i-- {
				message := messages[i]
				if message.Role != "assistant" || !hasToolCall(message, pending.ToolCallID) {
					continue
				}
				message.TurnStatus = "aborted"
				if len(message.TurnParts) == 0 {
					_, updateErr := a.Store.DB.ExecContext(persistCtx, `UPDATE agent_messages SET turn_status = 'aborted'
						WHERE id = ? AND conversation_id = ? AND role = 'assistant'`, message.ID, pending.ConversationID)
					if updateErr != nil {
						err = errors.Join(err, updateErr)
					}
				} else {
					updated, updateErr := a.Store.UpdateAssistantTurn(persistCtx, pending.UserID, message)
					if updateErr == nil {
						message = updated
					} else {
						err = errors.Join(err, updateErr)
					}
				}
				emit(Event{Type: "turn_aborted", MessageID: message.ID, Content: message.Content})
				emit(Event{Type: "done", StoppedReason: "aborted"})
				break
			}
		} else {
			err = errors.Join(err, loadErr)
		}
		return err
	}
	return a.run(ctx, cc, pending.ConversationID, nil, true, 0, emit)
}

func hasToolCall(message Message, callID string) bool {
	for _, call := range message.ToolCalls {
		if call.ID == callID {
			return true
		}
	}
	for _, part := range message.TurnParts {
		if part.Type == "tool_call" && part.CallID == callID {
			return true
		}
	}
	return false
}

type streamedCall struct {
	id, name string
	args     strings.Builder
	part     int
	ended    bool
}

func (a *Agent) run(ctx context.Context, cc tools.CallContext, conversation string, page *PageContext, followup bool, userMessageID int64, emit func(Event)) (runErr error) {
	assistant := Message{Conversation: conversation, Role: "assistant", TurnStatus: "streaming"}
	hasAssistant := false
	iterationBase := 0
	if followup {
		if messages, loadErr := a.Store.ListMessages(ctx, cc.User.ID, conversation); loadErr == nil {
			for i := len(messages) - 1; i >= 0; i-- {
				if messages[i].Role != "assistant" {
					continue
				}
				assistant, hasAssistant = messages[i], true
				for _, part := range assistant.TurnParts {
					if part.Iteration >= iterationBase {
						iterationBase = part.Iteration + 1
					}
				}
				break
			}
		} else {
			return loadErr
		}
	}
	ensureAssistant := func() error {
		if hasAssistant {
			return nil
		}
		var err error
		assistant, err = a.Store.AddMessage(ctx, cc.User.ID, assistant)
		if err != nil {
			return err
		}
		hasAssistant = true
		return nil
	}
	saveAssistant := func(status string) error {
		if err := ensureAssistant(); err != nil {
			return err
		}
		assistant.TurnStatus = status
		updated, err := a.Store.UpdateAssistantTurn(ctx, cc.User.ID, assistant)
		if err == nil {
			assistant = updated
		}
		return err
	}
	pageJSON, err := json.Marshal(page)
	if err != nil {
		return fmt.Errorf("encode page context for tools: %w", err)
	}
	cc.PageContext = pageJSON
	defer func() {
		if runErr == nil {
			return
		}
		status := "error"
		code := "provider_error"
		var provider *llm.ProviderError
		switch {
		case errors.Is(runErr, context.Canceled):
			status = "aborted"
			code = "aborted"
		case errors.Is(runErr, context.DeadlineExceeded):
			code = "timeout"
		case errors.As(runErr, &provider):
			code = provider.Code
		case errors.Is(runErr, ErrAssistantDisabled):
			code = "disabled"
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if !hasAssistant {
			assistant, err = a.Store.AddMessage(persistCtx, cc.User.ID, assistant)
			if err == nil {
				hasAssistant = true
			}
		}
		if hasAssistant {
			assistant.Content = contentFromTurnParts(assistant.TurnParts)
			for i := range assistant.TurnParts {
				part := &assistant.TurnParts[i]
				if part.Type == "tool_call" && (part.Status == "running" || part.Status == "pending") {
					part.Status = "cancelled"
					part.Result = json.RawMessage(`{"status":"cancelled"}`)
				}
			}
			assistant.TurnStatus = status
			if status == "error" {
				assistant.ErrorCode = code
				assistant.ErrorMessage = safeTurnError(runErr)
			}
			if _, updateErr := a.Store.UpdateAssistantTurn(persistCtx, cc.User.ID, assistant); updateErr != nil {
				runErr = errors.Join(runErr, updateErr)
			}
		}
		if status == "aborted" {
			emit(Event{Type: "turn_aborted", MessageID: assistant.ID, Content: assistant.Content, CreatedAt: assistant.CreatedAt,
				Turn: projectAssistantTurn(assistant)})
			emit(Event{Type: "done", StoppedReason: "aborted"})
			return
		}
		emit(Event{Type: "turn_error", MessageID: assistant.ID, Code: code, Message: safeTurnError(runErr),
			Content: assistant.Content, CreatedAt: assistant.CreatedAt,
			Retryable: code != "disabled", Turn: projectAssistantTurn(assistant)})
		emit(Event{Type: "done", StoppedReason: "error"})
	}()
	if userMessageID > 0 {
		messages, loadErr := a.Store.ListMessages(ctx, cc.User.ID, conversation)
		if loadErr != nil {
			return loadErr
		}
		var userCreatedAt string
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i].ID == userMessageID {
				userCreatedAt = messages[i].CreatedAt
				break
			}
		}
		turnID, idErr := randomID()
		if idErr != nil {
			return fmt.Errorf("generate turn ID: %w", idErr)
		}
		emit(Event{Type: "turn_start", ConversationID: conversation, TurnID: turnID, UserMessageID: userMessageID,
			CreatedAt: userCreatedAt})
	}
	settings, err := a.Settings.Load(ctx)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return ErrAssistantDisabled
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
	synthesisPending := false
	for iteration := iterationBase; ; iteration++ {
		messages, summary, err := a.history(ctx, cc.User.ID, conversation, settings.APIStyle)
		if err != nil {
			return err
		}
		var available []tools.Tool
		if !followup && !synthesisPending {
			available = a.Registry.List(cc)
		}
		if err = a.loadAttachments(ctx, cc.User.ID, messages); err != nil {
			return err
		}
		requestSystem := system
		if synthesisPending {
			requestSystem += "\nYou have reached the maximum number of tool calls for this turn. Summarize what you found and what remains for the user."
		}
		req, err := buildRequest(settings.APIStyle, requestSystem, summary, messages, available)
		if err != nil {
			return err
		}
		if synthesisPending {
			req.MaxTokens = 1024
		}
		calls := map[int]*streamedCall{}
		streamErr := a.Settings.StreamChat(ctx, req, a.Referer, a.HTTP, func(e llm.Event) error {
			switch e.Type {
			case "text_delta":
				if strings.TrimSpace(e.Text) != "" {
					if ensureErr := ensureAssistant(); ensureErr != nil {
						return ensureErr
					}
					if n := len(assistant.TurnParts); n > 0 && assistant.TurnParts[n-1].Type == "text" &&
						assistant.TurnParts[n-1].Iteration == iteration {
						assistant.TurnParts[n-1].Text += e.Text
					} else {
						assistant.TurnParts = append(assistant.TurnParts, TurnPart{Type: "text", Iteration: iteration, Text: e.Text})
					}
				}
				emit(Event{Type: "text_delta", Delta: e.Text})
			case "tool_call_start":
				if ensureErr := ensureAssistant(); ensureErr != nil {
					return ensureErr
				}
				if _, exists := calls[e.Index]; exists {
					return errors.New("duplicate tool call index")
				}
				calls[e.Index] = &streamedCall{id: e.CallID, name: e.Name, part: len(assistant.TurnParts)}
				assistant.TurnParts = append(assistant.TurnParts, TurnPart{Type: "tool_call", Iteration: iteration,
					CallID: e.CallID, Name: e.Name, Args: json.RawMessage(`{}`), Status: "pending"})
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
				if len(args) == 0 {
					args = []byte("{}")
				} else if !json.Valid(args) {
					args, _ = json.Marshal(call.args.String())
				}
				assistant.TurnParts[call.part].Args = args
				assistant.TurnParts[call.part].ArgsSummary = SummarizeToolArgs(call.name, args)
			}
		}
		if streamErr != nil {
			if synthesisPending && ctx.Err() == nil {
				fallback := maxIterationFallback(cc.Lang)
				if ensureErr := ensureAssistant(); ensureErr != nil {
					return ensureErr
				}
				assistant.TurnParts = withoutCallsForIteration(assistant.TurnParts, iteration)
				assistant.TurnParts = append(assistant.TurnParts, TurnPart{Type: "text", Iteration: iteration, Text: fallback})
				if saveErr := saveAssistant("max_iterations"); saveErr != nil {
					return saveErr
				}
				emit(Event{Type: "text_delta", Delta: fallback})
				return a.finishTurn(ctx, cc, conversation, assistant, "max_iterations", "max_iterations", emit)
			}
			return streamErr
		}
		if synthesisPending {
			if len(calls) > 0 {
				assistant.TurnParts = withoutCallsForIteration(assistant.TurnParts, iteration)
			}
			assistant.Content = contentFromTurnParts(assistant.TurnParts)
			if strings.TrimSpace(assistant.Content) == "" {
				fallback := maxIterationFallback(cc.Lang)
				assistant.TurnParts = append(assistant.TurnParts, TurnPart{Type: "text", Iteration: iteration, Text: fallback})
				emit(Event{Type: "text_delta", Delta: fallback})
			}
			if saveErr := saveAssistant("max_iterations"); saveErr != nil {
				return saveErr
			}
			return a.finishTurn(ctx, cc, conversation, assistant, "max_iterations", "max_iterations", emit)
		}
		assistant.Content = contentFromTurnParts(assistant.TurnParts)
		if len(calls) == 0 {
			if strings.TrimSpace(assistant.Content) == "" {
				return errors.New("LLM returned an empty response")
			}
			if saveErr := saveAssistant("completed"); saveErr != nil {
				return saveErr
			}
			return a.finishTurn(ctx, cc, conversation, assistant, "stop", "", emit)
		}
		if iteration >= maxIterations {
			for _, index := range sortedCallIndices(calls) {
				call := calls[index]
				part := &assistant.TurnParts[call.part]
				part.Status = "cancelled"
				part.Result = json.RawMessage(`{"status":"cancelled"}`)
				part.Summary = "Not run: maximum tool-call limit reached"
				emit(Event{Type: "tool_start", CallID: part.CallID, Name: part.Name,
					ArgsSummary: part.ArgsSummary, Args: part.Args})
				emit(Event{Type: "tool_result", CallID: part.CallID, Name: part.Name, Status: "cancelled",
					Summary: part.Summary, Result: part.Result})
			}
			assistant.TurnParts = append(assistant.TurnParts, TurnPart{Type: "notice", Iteration: iteration, NoticeCode: "max_iterations"})
			if saveErr := saveAssistant("streaming"); saveErr != nil {
				return saveErr
			}
			synthesisPending = true
			continue
		}

		var confirmation *Event
		for _, index := range sortedCallIndices(calls) {
			streamed := calls[index]
			part := &assistant.TurnParts[streamed.part]
			part.Status = "running"
			emit(Event{Type: "tool_start", CallID: part.CallID, Name: part.Name,
				ArgsSummary: SummarizeToolArgs(part.Name, part.Args), Args: part.Args})
			cc.RequireWriteConfirmation = webObserved
			result := a.Registry.Execute(ctx, cc, part.Name, part.Args)
			if part.Name == "web_search" || part.Name == "web_scrape" {
				webObserved = true
			}
			raw, encodeErr := json.Marshal(result)
			if encodeErr != nil {
				return fmt.Errorf("encode tool result: %w", encodeErr)
			}
			part.Result, part.Status = raw, "succeeded"
			if result.IsError {
				part.Status = "failed"
			}
			var token string
			var expires string
			if result.ConfirmRequired != nil {
				part.Status = "awaiting_confirmation"
				details, marshalErr := json.Marshal(result.ConfirmRequired.Details)
				if marshalErr != nil {
					return marshalErr
				}
				token, err = a.Store.CreateConfirmation(ctx, PendingConfirmation{UserID: cc.User.ID, ConversationID: conversation,
					ToolCallID: part.CallID, ToolName: part.Name, Args: part.Args, Summary: result.ConfirmRequired.Summary, Details: details}, 15*time.Minute)
				if err != nil {
					return err
				}
				err = a.Store.DB.QueryRowContext(ctx, `SELECT expires_at FROM agent_pending_confirmations WHERE token = ?`, hashHex(token)).Scan(&expires)
				if err != nil {
					return err
				}
			}
			part.ArgsSummary, part.Summary, part.Link, part.IsError = SummarizeToolArgs(part.Name, part.Args), result.Summary, result.Link, result.IsError
			status := part.Status
			assistantStatus := "streaming"
			if token != "" {
				assistantStatus = "awaiting_confirmation"
			}
			if err = saveAssistant(assistantStatus); err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			if token != "" {
				confirmation = &Event{Type: "confirm_required", Token: token, CallID: part.CallID, ToolName: part.Name, Summary: result.ConfirmRequired.Summary,
					Details: result.ConfirmRequired.Details, ExpiresAt: expires}
			} else {
				emit(Event{Type: "tool_result", CallID: part.CallID, Name: part.Name, Status: status,
					IsError: result.IsError, Summary: result.Summary, Link: result.Link, Result: raw})
				if !result.IsError && len(result.DirtyKeys) > 0 {
					emit(Event{Type: "page_dirty", Resources: result.DirtyKeys, EntityURL: result.Link})
				}
			}
		}
		if confirmation != nil {
			emit(*confirmation)
			return a.finishTurn(ctx, cc, conversation, assistant, "confirm_pending", "", emit)
		}
	}
}

func sortedCallIndices(calls map[int]*streamedCall) []int {
	indices := make([]int, 0, len(calls))
	for index := range calls {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	return indices
}

func withoutCallsForIteration(parts []TurnPart, iteration int) []TurnPart {
	filtered := parts[:0]
	for _, part := range parts {
		if part.Type == "tool_call" && part.Iteration == iteration {
			continue
		}
		filtered = append(filtered, part)
	}
	return filtered
}

func contentFromTurnParts(parts []TurnPart) string {
	var content []string
	for _, part := range parts {
		if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
			content = append(content, part.Text)
		}
	}
	return strings.Join(content, "\n\n")
}

func maxIterationFallback(lang string) string {
	if lang == "fi" {
		return "Saavutin työkalukutsujen rajan. Tässä yhteenveto tähän mennessä; voit pyytää minua jatkamaan."
	}
	return "I reached the tool-call limit. Here is what I found so far; you can ask me to continue."
}

func safeTurnError(err error) string {
	var provider *llm.ProviderError
	if errors.As(err, &provider) {
		return provider.Message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "The assistant turn timed out. Please try again."
	}
	if errors.Is(err, ErrAssistantDisabled) {
		return "The assistant is disabled."
	}
	return "The assistant could not complete this turn. Please try again."
}

func (a *Agent) finishTurn(ctx context.Context, cc tools.CallContext, conversation string, assistant Message,
	reason, notice string, emit func(Event)) error {
	status := "completed"
	switch reason {
	case "confirm_pending":
		status = "awaiting_confirmation"
	case "max_iterations":
		status = "max_iterations"
	}
	assistant.TurnStatus = status
	assistant, err := a.Store.UpdateAssistantTurn(ctx, cc.User.ID, assistant)
	if err != nil {
		return err
	}
	emit(Event{Type: "message_done", ConversationID: conversation, MessageID: assistant.ID,
		StoppedReason: reason, Content: assistant.Content, NoticeCode: notice, CreatedAt: assistant.CreatedAt,
		Turn: projectAssistantTurn(assistant)})
	if reason == "stop" {
		userMessage, err := a.firstUserMessage(ctx, conversation)
		if err == nil && strings.TrimSpace(assistant.Content) != "" {
			titleCh := make(chan struct {
				title   string
				applied bool
			}, 1)
			go func() {
				title, applied := a.autoTitle(ctx, cc.User.ID, conversation, userMessage, assistant.Content)
				titleCh <- struct {
					title   string
					applied bool
				}{title, applied}
			}()
			select {
			case result := <-titleCh:
				if result.applied {
					emit(Event{Type: "title_updated", ConversationID: conversation, Title: result.title})
				}
			case <-time.After(4 * time.Second):
			}
		}
	}
	emit(Event{Type: "done", StoppedReason: reason})
	return nil
}

func projectAssistantTurn(message Message) *TranscriptTurn {
	turns := BuildTranscriptTurns([]Message{message}, nil, nil)
	if len(turns) == 0 {
		return nil
	}
	return &turns[0]
}

func emitResult(emit func(Event), id, name string, result tools.ToolResult) {
	raw, _ := json.Marshal(result)
	status := "succeeded"
	if result.IsError {
		status = "failed"
	}
	emit(Event{Type: "tool_result", CallID: id, Name: name, Status: status,
		IsError: result.IsError, Summary: result.Summary, Link: result.Link, Result: raw})
	if !result.IsError && result.ConfirmRequired == nil && len(result.DirtyKeys) > 0 {
		emit(Event{Type: "page_dirty", Resources: result.DirtyKeys, EntityURL: result.Link})
	}
}
