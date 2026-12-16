package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamingStyles(t *testing.T) {
	tests := []struct{ style, path, stream string }{
		{ChatCompletions, "/v1/chat/completions", `data: {"choices":[{"delta":{"content":"Hello "}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"look","arguments":""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"up","arguments":"{\"q\":1}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}

data: [DONE]

`},
		{Responses, "/v1/responses", `event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"Hello "}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"lookup"}}

data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"q\":1}"}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call"}}

data: {"type":"response.completed","response":{"usage":{"input_tokens":3,"output_tokens":2}}}

`},
	}

	for _, tt := range tests {
		t.Run(tt.style, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.path || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer secret" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("X-Title") != "finn-kirjanpito" || r.Header.Get("HTTP-Referer") != "https://app.test" {
					t.Error("missing OpenRouter headers")
				}
				var payload map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if string(payload["stream"]) != "true" || string(payload["model"]) != `"test-model"` {
					t.Errorf("bad payload: %v", payload)
				}
				if tt.style == Responses && (string(payload["max_output_tokens"]) != "300" || string(payload["instructions"]) != `"system"`) {
					t.Errorf("bad responses payload: %v", payload)
				}
				if tt.style == ChatCompletions && string(payload["max_tokens"]) != "300" {
					t.Errorf("bad chat payload: %v", payload)
				}
				_, _ = fmt.Fprint(w, tt.stream)
			}))
			defer server.Close()
			client := Client{Provider: "openrouter", BaseURL: server.URL, APIStyle: tt.style, APIKey: "secret", Referer: "https://app.test", HTTP: &http.Client{}}
			var events []Event
			err := client.StreamChat(context.Background(), Request{Model: "test-model", MaxTokens: 300, Instructions: "system",
				Messages: json.RawMessage(`[]`), Input: json.RawMessage(`[]`), Tools: json.RawMessage(`[]`)}, func(e Event) error {
				events = append(events, e)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 6 || events[0].Type != "text_delta" || events[0].Text != "Hello " ||
				events[1].Type != "tool_call_start" || events[1].CallID != "call_1" || events[1].Name != "lookup" ||
				events[2].Type != "tool_call_args" || events[2].Text != `{"q":1}` ||
				events[3].Type != "tool_call_end" || events[4].Type != "usage" ||
				events[4].InputTokens != 3 || events[4].OutputTokens != 2 || events[5].Type != "done" {
				t.Fatalf("events: %+v", events)
			}
		})
	}
}

func TestMediaRejectionMapping(t *testing.T) {
	for _, status := range []int{400, 415, 422} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				if status != http.StatusUnsupportedMediaType {
					_, _ = fmt.Fprint(w, `{"error":{"message":"unsupported image"}}`)
				}
			}))
			defer server.Close()
			client := Client{BaseURL: server.URL, APIStyle: ChatCompletions, HTTP: &http.Client{}}
			err := client.StreamChat(context.Background(), Request{Messages: json.RawMessage(`[]`), HasMedia: true}, func(Event) error { return nil })
			var provider *ProviderError
			if !errors.As(err, &provider) || provider.Code != "unsupported_media" || !strings.Contains(provider.Message, "multimodal") {
				t.Fatalf("media rejection: %v", err)
			}
			err = client.StreamChat(context.Background(), Request{Messages: json.RawMessage(`[]`)}, func(Event) error { return nil })
			if !errors.As(err, &provider) || provider.Code != "provider_error" {
				t.Fatalf("non-media rejection: %v", err)
			}
		})
	}
}

func TestRetryAndProviderError(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"message":"bad key super-secret"}}`)
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL, APIStyle: ChatCompletions, APIKey: "super-secret", HTTP: &http.Client{}}
	var events []Event
	err := client.StreamChat(context.Background(), Request{Messages: json.RawMessage(`[]`)}, func(e Event) error {
		events = append(events, e)
		return nil
	})
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Status != 400 || providerErr.Code != "provider_error" ||
		strings.Contains(err.Error(), "super-secret") || !strings.Contains(err.Error(), "[redacted]") || calls.Load() != 2 ||
		len(events) != 2 || events[0].Type != "error" || events[1].Type != "done" {
		t.Fatalf("error %v, events %+v, calls %d", err, events, calls.Load())
	}
}

func TestRateLimitAndIncompleteStream(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	client := Client{BaseURL: server.URL, APIStyle: ChatCompletions, HTTP: &http.Client{}}
	err := client.StreamChat(context.Background(), Request{Messages: json.RawMessage(`[]`)}, func(Event) error { return nil })
	server.Close()
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Code != "rate_limit" || calls.Load() != 2 {
		t.Fatalf("error: %v", err)
	}
	err = parseStream(context.Background(), strings.NewReader("data: {\"choices\":[]}\n\n"), ChatCompletions, "", time.Second, func() {}, func(Event) error { return nil })
	if err == nil {
		t.Fatal("incomplete stream accepted")
	}
}

func TestFinishReasonWithoutDoneMarker(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"complete\"},\"finish_reason\":\"stop\"}]}\n\n")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL, APIStyle: ChatCompletions, HTTP: &http.Client{}}
	var events []Event
	err := client.StreamChat(context.Background(), Request{Messages: json.RawMessage(`[]`)}, func(event Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil || len(events) != 2 || events[0].Type != "text_delta" || events[1].Type != "done" {
		t.Fatalf("finish_reason EOF: error=%v events=%+v", err, events)
	}
}

func TestChunkIdleTimeoutIsTypedAndTerminal(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[]}\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL, APIStyle: ChatCompletions, HTTP: &http.Client{}, IdleTimeout: 25 * time.Millisecond}
	var events []Event
	err := client.StreamChat(context.Background(), Request{Messages: json.RawMessage(`[]`)}, func(event Event) error {
		events = append(events, event)
		return nil
	})
	var provider *ProviderError
	if !errors.As(err, &provider) || provider.Code != "timeout" || !strings.Contains(provider.Message, "stalled") ||
		len(events) != 2 || events[0].Type != "error" || events[1].Type != "done" {
		t.Fatalf("idle timeout: error=%v events=%+v", err, events)
	}
	select {
	case <-started:
	default:
		t.Fatal("provider stream never started")
	}
}

func TestRetrySucceeds(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(status)
					return
				}
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			client := Client{BaseURL: server.URL, APIStyle: ChatCompletions, HTTP: &http.Client{}}
			var events []Event
			err := client.StreamChat(context.Background(), Request{Messages: json.RawMessage(`[]`)}, func(e Event) error {
				events = append(events, e)
				return nil
			})
			if err != nil || calls.Load() != 2 || len(events) != 1 || events[0].Type != "done" {
				t.Fatalf("retry: %v, calls %d, events %+v", err, calls.Load(), events)
			}
		})
	}
}

func TestCancellation(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	client := Client{BaseURL: server.URL, APIStyle: ChatCompletions, HTTP: &http.Client{}}
	err := client.StreamChat(ctx, Request{Messages: json.RawMessage(`[]`)}, func(e Event) error {
		if e.Type == "text_delta" {
			<-started
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestBaseURL(t *testing.T) {
	for _, value := range []string{"http://example.com/v1", "https://user:pass@example.com", "https://example.com?key=secret", "https://127.0.0.1/v1"} {
		if _, err := BaseURL(value); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
	if got, err := BaseURL("https://8.8.8.8"); err != nil || got != "https://8.8.8.8/v1" {
		t.Fatalf("base URL = %q, %v", got, err)
	}
}
