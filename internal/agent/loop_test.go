package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

type fakeReply struct {
	name, args, text string
	fail             bool
}

type testRedirectTransport struct {
	target *url.URL
}

func (t testRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rewritten := req.Clone(req.Context())
	targetURL := *req.URL
	targetURL.Scheme = t.target.Scheme
	targetURL.Host = t.target.Host
	rewritten.URL = &targetURL
	rewritten.Host = t.target.Host
	return http.DefaultTransport.RoundTrip(rewritten)
}

func testHTTPClient(target string) *http.Client {
	parsed, err := url.Parse(target)
	if err != nil {
		panic(err)
	}
	return &http.Client{Transport: testRedirectTransport{target: parsed}}
}

func testAgent(t *testing.T, style string, replies []fakeReply) (*Agent, string, *[]map[string]json.RawMessage) {
	t.Helper()
	database, dir := openAgentTestDB(t)
	_, err := database.Exec(`INSERT INTO company (id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Example Oy', '1234567-8', 1, 'quarterly', 1, '2026-01-01')`)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	requests := &[]map[string]json.RawMessage{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]json.RawMessage
		if decodeErr := json.NewDecoder(r.Body).Decode(&payload); decodeErr != nil {
			t.Error(decodeErr)
			return
		}
		mu.Lock()
		index := len(*requests)
		*requests = append(*requests, payload)
		mu.Unlock()
		if index >= len(replies) {
			t.Errorf("unexpected request %d", index)
			http.Error(w, "unexpected", 400)
			return
		}
		reply := replies[index]
		if reply.fail {
			http.Error(w, "provider unavailable", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if style == llm.ChatCompletions {
			if reply.name == "" {
				data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": reply.text}, "finish_reason": "stop"}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
			} else {
				call := map[string]any{"index": 0, "id": fmt.Sprintf("call_%d", index), "function": map[string]any{"name": reply.name, "arguments": reply.args}}
				data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{call}}, "finish_reason": "tool_calls"}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
			}
		} else if reply.name == "" {
			data, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "delta": reply.text})
			fmt.Fprintf(w, "data: %s\n\ndata: {\"type\":\"response.completed\"}\n\n", data)
		} else {
			data, _ := json.Marshal(map[string]any{"type": "response.output_item.added", "output_index": 0,
				"item": map[string]any{"type": "function_call", "call_id": fmt.Sprintf("call_%d", index), "name": reply.name}})
			args, _ := json.Marshal(map[string]any{"type": "response.function_call_arguments.delta", "output_index": 0, "delta": reply.args})
			fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0}\n\ndata: {\"type\":\"response.completed\"}\n\n", data, args)
		}
	}))
	t.Cleanup(server.Close)
	_, err = database.Exec(`UPDATE agent_settings SET enabled = 1, provider_preset = 'custom', base_url = ?, api_style = ?, model = 'fake'`, "https://api.example.test/v1", style)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(database)
	conversation, err := store.CreateConversation(context.Background(), 1, "Agent test")
	if err != nil {
		t.Fatal(err)
	}
	a := New(store, &SettingsStore{DB: database}, NewMemoryStore(dir, database), tools.NewRegistry())
	a.Settings.HTTP = testHTTPClient(server.URL)
	return a, conversation.ID, requests
}

func eventTypes(events []Event) []string {
	out := make([]string, len(events))
	for i := range events {
		out[i] = events[i].Type
	}
	return out
}

func TestAgentTurnsBothStyles(t *testing.T) {
	for _, style := range []string{llm.ChatCompletions, llm.Responses} {
		t.Run(style, func(t *testing.T) {
			a, conversation, requests := testAgent(t, style, []fakeReply{
				{name: "context_get", args: "{}"}, {name: "sales_invoices_list", args: "{}"}, {text: "All done."},
			})
			var events []Event
			if err := a.Turn(context.Background(), 1, conversation, "Show invoices", &PageContext{Route: "/sales"}, func(e Event) { events = append(events, e) }); err != nil {
				t.Fatal(err)
			}
			want := []string{"turn_start", "tool_start", "tool_result", "tool_start", "tool_result", "text_delta", "message_done", "done"}
			if !reflect.DeepEqual(eventTypes(events), want) {
				t.Fatalf("events: %+v", events)
			}
			messages, err := a.Store.ListMessages(context.Background(), 1, conversation)
			if err != nil || len(messages) != 2 || messages[1].ToolCalls[0].Status != "succeeded" ||
				messages[1].ToolCalls[1].Status != "succeeded" || messages[1].Content != "All done." ||
				len(messages[1].TurnParts) != 3 {
				t.Fatalf("messages: %+v; %v", messages, err)
			}
			key := "messages"
			if style == llm.Responses {
				key = "input"
			}
			last := string((*requests)[2][key])
			if !strings.Contains(last, "call_0") || !strings.Contains(last, "call_1") || !strings.Contains(last, "sales_invoices_list") {
				t.Fatalf("missing paired calls in request: %s", last)
			}
			if style == llm.Responses && !strings.Contains(last, "function_call_output") {
				t.Fatalf("missing responses output: %s", last)
			}
		})
	}
}

func TestAgentAttachmentForwarding(t *testing.T) {
	for _, style := range []string{llm.ChatCompletions, llm.Responses} {
		t.Run(style, func(t *testing.T) {
			a, conversation, requests := testAgent(t, style, []fakeReply{{text: "Read."}})
			a.Attachments = NewAttachmentStore(t.TempDir(), a.Store.DB)
			ctx := context.Background()
			files := []struct{ name, content string }{
				{"receipt.png", "\x89PNG\r\n\x1a\nimage-data"},
				{"invoice.pdf", "%PDF-1.4\ninvoice"},
				{"note.txt", "invoice details"},
			}
			var ids []string
			for _, file := range files {
				item, err := a.Attachments.Save(ctx, 1, conversation, nil, strings.NewReader(file.content), file.name)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, item.ID)
			}
			if err := a.TurnWithAttachments(ctx, 1, conversation, "Read", nil, ids, func(Event) {}); err != nil {
				t.Fatal(err)
			}
			key, imageType, fileType := "messages", `"image_url"`, `"file"`
			if style == llm.Responses {
				key, imageType, fileType = "input", `"input_image"`, `"input_file"`
			}
			payload := string((*requests)[0][key])
			for _, want := range []string{imageType, fileType, "data:image/png;base64,", "data:application/pdf;base64,", "invoice details", ids[0]} {
				if !strings.Contains(payload, want) {
					t.Fatalf("missing %q in provider payload: %s", want, payload)
				}
			}
			messages, err := a.Store.ListMessages(ctx, 1, conversation)
			if err != nil || len(messages[0].ContentParts) != 3 {
				t.Fatalf("persisted parts: %+v %v", messages, err)
			}
			for _, id := range ids {
				var linked int64
				if err := a.Store.DB.QueryRow(`SELECT message_id FROM agent_attachments WHERE id=?`, id).Scan(&linked); err != nil || linked != messages[0].ID {
					t.Fatalf("attachment link: %d %v", linked, err)
				}
			}
			if err := a.Attachments.DeleteFromLibrary(ctx, 1, ids[0]); err != nil {
				t.Fatal(err)
			}
			if _, f, err := a.Attachments.OpenAttachment(ctx, 1, ids[0]); err != nil {
				t.Fatal(err)
			} else {
				_ = f.Close()
			}
		})
	}
}

func TestAttachmentTurnLimitsAndOwnership(t *testing.T) {
	a, conversation, _ := testAgent(t, llm.ChatCompletions, nil)
	a.Attachments = NewAttachmentStore(t.TempDir(), a.Store.DB)
	ctx := context.Background()
	item, err := a.Attachments.Save(ctx, 1, conversation, nil, strings.NewReader("text"), "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.Attachments.Save(ctx, 2, "", nil, strings.NewReader("private"), "private.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]string{{item.ID, item.ID}, {"not-owned"}, {other.ID}, {"1", "2", "3", "4", "5", "6"}} {
		if turnErr := a.TurnWithAttachments(ctx, 1, conversation, "test", nil, ids, func(Event) {}); turnErr == nil {
			t.Fatalf("accepted invalid attachments: %v", ids)
		}
	}
	if _, updateErr := a.Store.DB.Exec(`UPDATE agent_attachments SET size = ? WHERE id = ?`, 20<<20+1, item.ID); updateErr != nil {
		t.Fatal(updateErr)
	}
	if turnErr := a.TurnWithAttachments(ctx, 1, conversation, "test", nil, []string{item.ID}, func(Event) {}); !errors.Is(turnErr, ErrAttachmentTooLarge) {
		t.Fatalf("size limit: %v", turnErr)
	}
	messages, err := a.Store.ListMessages(ctx, 1, conversation)
	if err != nil || len(messages) != 0 {
		t.Fatalf("invalid turns persisted: %v %v", messages, err)
	}
}

func TestAgentTextAndCancellation(t *testing.T) {
	a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{{text: "Hello"}})
	var events []Event
	if err := a.Turn(context.Background(), 1, conversation, "Hi", nil, func(e Event) { events = append(events, e) }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(eventTypes(events), []string{"turn_start", "text_delta", "message_done", "done"}) || events[1].Delta != "Hello" {
		t.Fatalf("events: %+v", events)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.Turn(ctx, 1, conversation, "cancel", nil, func(Event) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestAgentProviderErrorPersistsErrorTurnAndTerminalEvents(t *testing.T) {
	a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{{fail: true}})
	var events []Event
	err := a.Turn(context.Background(), 1, conversation, "Fail safely", nil, func(event Event) {
		events = append(events, event)
	})
	var provider *llm.ProviderError
	if !errors.As(err, &provider) || !reflect.DeepEqual(eventTypes(events), []string{"turn_start", "turn_error", "done"}) ||
		events[1].Code != "provider_error" || events[len(events)-1].StoppedReason != "error" {
		t.Fatalf("provider error contract: err=%v events=%+v", err, events)
	}
	messages, listErr := a.Store.ListMessages(context.Background(), 1, conversation)
	if listErr != nil || len(messages) != 2 || messages[1].TurnStatus != "error" || messages[1].ErrorCode != "provider_error" {
		t.Fatalf("error turn persistence: %+v %v", messages, listErr)
	}
}

func TestAgentCancellationPersistsPartialStreamAndToolPairs(t *testing.T) {
	t.Run("stream", func(t *testing.T) {
		a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{{text: "Partial"}})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var events []Event
		err := a.Turn(ctx, 1, conversation, "Hi", nil, func(e Event) {
			events = append(events, e)
			if e.Type == "text_delta" {
				cancel()
			}
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
		messages, err := a.Store.ListMessages(context.Background(), 1, conversation)
		if err != nil || len(messages) != 2 || messages[1].Content != "Partial" {
			t.Fatalf("messages: %+v %v", messages, err)
		}
		if !reflect.DeepEqual(eventTypes(events[len(events)-2:]), []string{"turn_aborted", "done"}) {
			t.Fatalf("cancellation terminal events: %+v", events)
		}
	})
	t.Run("tool", func(t *testing.T) {
		a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{{name: "cancel_test", args: "{}"}})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := a.Registry.Register(tools.Tool{Name: "cancel_test", InputSchema: json.RawMessage(`{"type":"object"}`),
			Handler: func(context.Context, tools.CallContext, json.RawMessage) tools.ToolResult {
				cancel()
				return tools.ToolResult{IsError: true, Summary: "cancelled"}
			}})
		if err != nil {
			t.Fatal(err)
		}
		err = a.Turn(ctx, 1, conversation, "Hi", nil, func(Event) {})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
		messages, err := a.Store.ListMessages(context.Background(), 1, conversation)
		if err != nil || len(messages) != 2 || messages[1].ToolCalls[0].ID != "call_0" ||
			messages[1].ToolCalls[0].Status != "failed" || messages[1].TurnStatus != "aborted" {
			t.Fatalf("messages: %+v %v", messages, err)
		}
	})
}

func vatConfirmationAgent(t *testing.T) (*Agent, string, *[]map[string]json.RawMessage) {
	t.Helper()
	replies := []fakeReply{{name: "vat_return_confirm"}, {text: "Filed."}}
	a, conversation, requests := testAgent(t, llm.ChatCompletions, replies)
	s, err := vat.ComputeReturn(t.Context(), a.Store.DB, vat.Period{Code: "2026-Q1"}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	replies[0].args = fmt.Sprintf(`{"period":"2026-Q1","input_digest":%q}`, s.InputDigest)
	return a, conversation, requests
}

func TestAgentConfirmation(t *testing.T) {
	a, conversation, requests := vatConfirmationAgent(t)
	var events []Event
	emit := func(e Event) { events = append(events, e) }
	if err := a.Turn(context.Background(), 1, conversation, "File VAT", nil, emit); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(eventTypes(events), []string{"turn_start", "tool_start", "confirm_required", "message_done", "done"}) {
		t.Fatalf("events: %+v", events)
	}
	token := events[2].Token
	locks, err := ledger.ListPeriodLocks(context.Background(), a.Store.DB)
	if err != nil || len(locks) != 0 {
		t.Fatalf("unconfirmed locks: %+v %v", locks, err)
	}
	if err = a.ConfirmForUser(context.Background(), 2, conversation, token, emit); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("wrong user: %v", err)
	}
	if err = a.ConfirmForUser(context.Background(), 1, conversation+"-other", token, emit); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("wrong conversation: %v", err)
	}
	events = nil
	if err = a.ConfirmForUser(context.Background(), 1, conversation, token, emit); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(eventTypes(events), []string{"tool_result", "page_dirty", "text_delta", "message_done", "done"}) {
		t.Fatalf("confirmed events: %+v", events)
	}
	locks, err = ledger.ListPeriodLocks(context.Background(), a.Store.DB)
	if err != nil || len(locks) != 3 {
		t.Fatalf("locks: %+v %v", locks, err)
	}
	var source, conv string
	var userID int
	if auditErr := a.Store.DB.QueryRow(`SELECT actor_source, conversation_id, user_id FROM audit_log WHERE action = 'vat_period_filed'`).Scan(&source, &conv, &userID); auditErr != nil || source != "agent" || conv != conversation || userID != 1 {
		t.Fatalf("audit: %s %s %d %v", source, conv, userID, auditErr)
	}
	if err = a.ConfirmForUser(context.Background(), 1, conversation, token, emit); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("reused token: %v", err)
	}
	request := string((*requests)[1]["messages"])
	if !strings.Contains(request, "User confirmed and executed") || !strings.Contains(request, "tool_call_id") {
		t.Fatalf("confirmation history: %s", request)
	}
}

func TestAgentConfirmsSensitiveWrite(t *testing.T) {
	a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{
		{name: "company_update", args: `{"name":"Example Oy","business_id":"1234567-8","vat_period":"monthly"}`}, {text: "Updated."},
	})
	var token string
	if err := a.Turn(context.Background(), 1, conversation, "Change VAT period", nil, func(e Event) {
		if e.Type == "confirm_required" {
			token = e.Token
		}
	}); err != nil || token == "" {
		t.Fatalf("confirmation: %q %v", token, err)
	}
	var period string
	if err := a.Store.DB.QueryRow(`SELECT vat_period FROM company WHERE id=1`).Scan(&period); err != nil || period != "quarterly" {
		t.Fatalf("changed without approval: %q %v", period, err)
	}
	if err := a.ConfirmForUser(context.Background(), 1, conversation, token, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.DB.QueryRow(`SELECT vat_period FROM company WHERE id=1`).Scan(&period); err != nil || period != "monthly" {
		t.Fatalf("confirmation did not update company: %q %v", period, err)
	}
	if err := a.ConfirmForUser(context.Background(), 1, conversation, token, func(Event) {}); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("replayed confirmation: %v", err)
	}
}

func TestAgentInvalidConfirmations(t *testing.T) {
	for _, kind := range []string{"expired", "mismatched", "wrong_tool"} {
		t.Run(kind, func(t *testing.T) {
			a, conversation, _ := vatConfirmationAgent(t)
			var token string
			if err := a.Turn(context.Background(), 1, conversation, "File", nil, func(e Event) {
				if e.Type == "confirm_required" {
					token = e.Token
				}
			}); err != nil {
				t.Fatal(err)
			}
			query := `UPDATE agent_pending_confirmations SET expires_at = '2000-01-01T00:00:00Z' WHERE token = ?`
			switch kind {
			case "mismatched":
				query = `UPDATE agent_pending_confirmations SET args_json = '{"period":"2026-Q2"}' WHERE token = ?`
			case "wrong_tool":
				query = `UPDATE agent_pending_confirmations SET tool_name = 'yearend_lock_year' WHERE token = ?`
			}
			if _, err := a.Store.DB.Exec(query, hashHex(token)); err != nil {
				t.Fatal(err)
			}
			if err := a.ConfirmForUser(context.Background(), 1, conversation, token, func(Event) {}); !errors.Is(err, ErrInvalidConfirm) {
				t.Fatalf("invalid token: %v", err)
			}
		})
	}
}

func TestAgentEnforcesScopeAndRole(t *testing.T) {
	tests := []struct {
		name, tool, args, scope string
		userID                  int64
	}{
		{"scope", "vat_period_mark_filed", `{"period":"2026-Q1"}`, "read", 1},
		{"role", "audit_log_list", `{}`, "write", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{{name: tt.tool, args: tt.args}, {text: "Denied"}})
			if tt.userID == 2 {
				c, err := a.Store.CreateConversation(context.Background(), 2, "Agent test")
				if err != nil {
					t.Fatal(err)
				}
				conversation = c.ID
			}
			a.Tools.Scope = tt.scope
			var events []Event
			err := a.Turn(context.Background(), tt.userID, conversation, "Go", nil, func(e Event) { events = append(events, e) })
			if err != nil {
				t.Fatal(err)
			}
			if len(events) < 3 || events[2].Type != "tool_result" || !events[2].IsError {
				t.Fatalf("authorization events: %+v", events)
			}
		})
	}
}

func TestAgentIterationLimit(t *testing.T) {
	a, conversation, requests := testAgent(t, llm.ChatCompletions, []fakeReply{
		{name: "context_get", args: "{}"}, {name: "sales_invoices_list", args: "{}"}, {text: "Summary"},
	})
	if _, err := a.Store.DB.Exec(`UPDATE agent_settings SET max_tool_iterations = 1`); err != nil {
		t.Fatal(err)
	}
	var events []Event
	if err := a.Turn(context.Background(), 1, conversation, "Go", nil, func(e Event) { events = append(events, e) }); err != nil {
		t.Fatal(err)
	}
	if events[len(events)-1].StoppedReason != "max_iterations" {
		t.Fatalf("events: %+v", events)
	}
	messages, err := a.Store.ListMessages(context.Background(), 1, conversation)
	if err != nil || len(messages) != 2 || messages[1].TurnStatus != "max_iterations" ||
		messages[1].ToolCalls[1].Status != "cancelled" || messages[1].Content != "Summary" {
		t.Fatalf("paired history: %+v %v", messages, err)
	}
	if len(*requests) != 3 || string((*requests)[2]["max_tokens"]) != "1024" || len((*requests)[2]["tools"]) != 0 ||
		eventIndex(events, "message_done") < 0 || events[eventIndex(events, "message_done")].NoticeCode != "max_iterations" {
		t.Fatalf("max_iterations synthesis request/events: requests=%+v events=%+v", *requests, events)
	}
}

func TestHistorySummarizationPreservesToolPairs(t *testing.T) {
	a, conversation, requests := testAgent(t, llm.ChatCompletions, []fakeReply{{text: "Earlier summary"}, {text: "Answer"}})
	for i := range 25 {
		m := Message{Conversation: conversation, Role: "user", Content: fmt.Sprint(i)}
		if i == 14 {
			m.Role = "assistant"
			m.ToolCalls = []ToolCallRecord{{ID: "pair", Name: "context_get", Args: json.RawMessage(`{}`), Status: "succeeded"}}
		}
		if i == 15 {
			m.Role, m.ToolCallID, m.Content = "tool", "pair", `{}`
		}
		if _, err := a.Store.AddMessage(context.Background(), 1, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Turn(context.Background(), 1, conversation, "Next", nil, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	if string((*requests)[0]["max_tokens"]) != "500" {
		t.Fatalf("summary token limit: %s", (*requests)[0]["max_tokens"])
	}
	var summary string
	if err := a.Store.DB.QueryRow(`SELECT summary FROM agent_conversations WHERE id = ?`, conversation).Scan(&summary); err != nil || summary != "Earlier summary" {
		t.Fatalf("summary: %q %v", summary, err)
	}
	content := string((*requests)[1]["messages"])
	if strings.Contains(content, `"tool_call_id":"pair"`) != strings.Contains(content, `"id":"pair"`) {
		t.Fatalf("split tool pair: %s", content)
	}
}

func TestHistorySummaryFailureFallback(t *testing.T) {
	a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{{fail: true}})
	for range 25 {
		if _, err := a.Store.AddMessage(context.Background(), 1, Message{Conversation: conversation, Role: "user", Content: "old"}); err != nil {
			t.Fatal(err)
		}
	}
	messages, _, err := a.history(context.Background(), 1, conversation, llm.ChatCompletions)
	if err != nil || len(messages) != 10 {
		t.Fatalf("fallback messages %d: %v", len(messages), err)
	}
	all, err := a.Store.ListMessages(context.Background(), 1, conversation)
	if err != nil || len(all) != 25 {
		t.Fatalf("raw history %d: %v", len(all), err)
	}
}

func TestConfirmationExpiryClock(t *testing.T) {
	a, conversation, _ := testAgent(t, llm.ChatCompletions, nil)
	token, err := a.Store.CreateConfirmation(context.Background(), PendingConfirmation{UserID: 1, ConversationID: conversation, ToolCallID: "x", ToolName: "context_get", Args: json.RawMessage(`{}`)}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	a.Store.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if err := a.ConfirmForUser(context.Background(), 1, conversation, token, func(Event) {}); !errors.Is(err, ErrInvalidConfirm) {
		t.Fatalf("expired: %v", err)
	}
}
