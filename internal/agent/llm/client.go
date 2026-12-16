// Package llm implements streaming OpenAI-compatible provider clients.
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/netguard"
)

const (
	ChatCompletions = "chat_completions"
	Responses       = "responses"
)

// Preset returns the default endpoint and API style for a provider.
func Preset(name string) (string, string, error) {
	switch name {
	case "openrouter":
		return "https://openrouter.ai/api/v1", ChatCompletions, nil
	case "requesty":
		return "https://router.requesty.ai/v1", ChatCompletions, nil
	case "openai":
		return "https://api.openai.com/v1", Responses, nil
	case "custom":
		return "", ChatCompletions, nil
	default:
		return "", "", errors.New("unsupported LLM provider")
	}
}

// BaseURL validates an endpoint. A bare host is treated as an OpenAI /v1 endpoint.
func BaseURL(raw string) (string, error) {
	return normalizeBaseURL(raw, true)
}

func normalizeBaseURL(raw string, validateHost bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("LLM base URL must be an absolute HTTP(S) URL without credentials, query, or fragment")
	}
	if validateHost {
		if u.Scheme != "https" {
			return "", errors.New("LLM base URL must use HTTPS")
		}
		if ip := net.ParseIP(u.Hostname()); ip != nil && !netguard.IsPublicIP(ip) {
			return "", errors.New("LLM base URL must not use a private or non-public IP address")
		}
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	if u.Path == "" {
		u.Path = "/v1"
	}
	return u.String(), nil
}

// Request contains provider-native message/input and tool arrays.
// JSON values must conform to the selected API style.
type Request struct {
	Model        string
	MaxTokens    int
	Instructions string
	Messages     json.RawMessage
	Input        json.RawMessage
	Tools        json.RawMessage
	HasMedia     bool
}

// Event is the normalized streaming output. Tool argument fragments are ordered per call.
type Event struct {
	Type         string
	Text         string
	CallID       string
	Name         string
	Index        int
	InputTokens  int
	OutputTokens int
	Err          error
}

// ProviderError describes a safe-to-display upstream failure.
type ProviderError struct {
	Code    string
	Status  int
	Message string
	Cause   error
}

func (e *ProviderError) Error() string { return e.Message }
func (e *ProviderError) Unwrap() error { return e.Cause }

// Client holds connection configuration. APIKey must not be logged.
type Client struct {
	Provider    string
	BaseURL     string
	APIStyle    string
	APIKey      string
	Referer     string
	HTTP        *http.Client
	IdleTimeout time.Duration
}

// StreamChat streams events until completion, callback failure, or cancellation.
// Errors are also emitted as an error event unless the callback itself failed.
func (c *Client) StreamChat(ctx context.Context, req Request, emit func(Event) error) error {
	if emit == nil {
		return c.stream(ctx, req, nil)
	}
	done := false
	wrapped := func(event Event) error {
		if event.Type == "done" {
			done = true
		}
		return emit(event)
	}
	err := c.stream(ctx, req, wrapped)
	if err != nil {
		var callbackErr *callbackError
		if emit != nil && !errors.As(err, &callbackErr) {
			_ = wrapped(Event{Type: "error", Err: err})
		}
	}
	if emit != nil && !done {
		_ = wrapped(Event{Type: "done"})
	}
	return err
}

type callbackError struct{ err error }

func (e *callbackError) Error() string { return e.err.Error() }
func (e *callbackError) Unwrap() error { return e.err }

func (c *Client) stream(ctx context.Context, req Request, emit func(Event) error) error {
	if emit == nil {
		return errors.New("LLM event callback is required")
	}
	base, err := normalizeBaseURL(c.BaseURL, c.HTTP == nil)
	if err != nil {
		return err
	}
	payload := map[string]any{"model": req.Model, "stream": true}
	path := "/chat/completions"
	switch c.APIStyle {
	case ChatCompletions:
		payload["messages"], payload["max_tokens"] = req.Messages, req.MaxTokens
		payload["stream_options"] = map[string]bool{"include_usage": true}
	case Responses:
		path = "/responses"
		payload["input"], payload["max_output_tokens"] = req.Input, req.MaxTokens
		if req.Instructions != "" {
			payload["instructions"] = req.Instructions
		}
	default:
		return errors.New("unsupported LLM API style")
	}
	if len(req.Tools) != 0 {
		payload["tools"] = req.Tools
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode LLM request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	httpClient := http.Client{}
	if c.HTTP != nil {
		httpClient = *c.HTTP
	} else {
		httpClient.Transport = &http.Transport{DialContext: netguard.DialContext}
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var res *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		httpReq, requestErr := http.NewRequestWithContext(readCtx, http.MethodPost, base+path, bytes.NewReader(body))
		if requestErr != nil {
			return errors.New("create LLM request failed")
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if c.APIKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
		}
		if c.Provider == "openrouter" {
			httpReq.Header.Set("X-Title", "finn-kirjanpito")
			if c.Referer != "" {
				httpReq.Header.Set("HTTP-Referer", c.Referer)
			}
		}
		res, err = httpClient.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return streamContextError(ctx)
			}
			return &ProviderError{Code: "provider_error", Message: "LLM provider connection failed"}
		}
		if attempt == 0 && (res.StatusCode == 429 || res.StatusCode >= 500) {
			_ = res.Body.Close()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		break
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		data, readErr := io.ReadAll(io.LimitReader(res.Body, 64*1024))
		if readErr != nil {
			return errors.New("read LLM provider error failed")
		}
		err := providerError(res.StatusCode, data, c.APIKey)
		if req.HasMedia && (res.StatusCode == 400 || res.StatusCode == 415 || res.StatusCode == 422) {
			lower := strings.ToLower(string(data))
			mediaRejected := res.StatusCode == http.StatusUnsupportedMediaType
			for _, signal := range []string{"image", "pdf", "file", "media", "multimodal", "vision", "mime", "content type", "unsupported"} {
				if strings.Contains(lower, signal) {
					mediaRejected = true
					break
				}
			}
			if mediaRejected {
				return &ProviderError{Code: "unsupported_media", Status: res.StatusCode, Message: "The provider does not support this attachment. Choose a multimodal model in Settings or provide text details."}
			}
		}
		return err
	}
	idleTimeout := c.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 45 * time.Second
	}
	return parseStream(readCtx, res.Body, c.APIStyle, c.APIKey, idleTimeout, cancelRead, emit)
}

func streamContextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &ProviderError{Code: "timeout", Message: "LLM provider request timed out", Cause: ctx.Err()}
	}
	return ctx.Err()
}

func providerError(status int, data []byte, key string) error {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &envelope)
	message := envelope.Error.Message
	if message == "" {
		message = http.StatusText(status)
		if message == "" {
			message = "stream failed"
		}
	}
	if key != "" {
		message = strings.ReplaceAll(message, key, "[redacted]")
	}
	code := "provider_error"
	if status == http.StatusTooManyRequests {
		code = "rate_limit"
	}
	return &ProviderError{Code: code, Status: status, Message: fmt.Sprintf("LLM provider (%d): %s", status, message)}
}

type toolState struct {
	id, name string
	started  bool
	ended    bool
}

func parseStream(ctx context.Context, body io.Reader, style, key string, idleTimeout time.Duration, cancel context.CancelFunc, emit func(Event) error) error {
	send := func(e Event) error {
		if err := emit(e); err != nil {
			return &callbackError{err}
		}
		return nil
	}
	states := map[int]*toolState{}
	done := false
	sawFinishReason := false
	handle := func(data string) error {
		if data == "[DONE]" {
			done = true
			return nil
		}
		var v struct {
			Type    string          `json:"type"`
			Delta   json.RawMessage `json:"delta"`
			Choices []struct {
				FinishReason *string `json:"finish_reason"`
				Delta        struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage       *usage `json:"usage"`
			OutputIndex int    `json:"output_index"`
			Item        struct {
				Type   string `json:"type"`
				CallID string `json:"call_id"`
				Name   string `json:"name"`
			} `json:"item"`
			Response struct {
				Usage *usage          `json:"usage"`
				Error json.RawMessage `json:"error"`
			} `json:"response"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			return &ProviderError{Code: "provider_error", Message: "Invalid LLM streaming event"}
		}
		if len(v.Error) > 0 && string(v.Error) != "null" {
			return providerError(0, []byte(`{"error":`+string(v.Error)+`}`), key)
		}
		if style == ChatCompletions {
			for _, choice := range v.Choices {
				if choice.Delta.Content != "" {
					if err := send(Event{Type: "text_delta", Text: choice.Delta.Content}); err != nil {
						return err
					}
				}
				for _, call := range choice.Delta.ToolCalls {
					s := states[call.Index]
					if s == nil {
						s = &toolState{}
						states[call.Index] = s
					}
					s.id += call.ID
					s.name += call.Function.Name
					if !s.started && call.Function.Arguments != "" {
						s.started = true
						if err := send(Event{Type: "tool_call_start", Index: call.Index, CallID: s.id, Name: s.name}); err != nil {
							return err
						}
					}
					if call.Function.Arguments != "" {
						if err := send(Event{Type: "tool_call_args", Index: call.Index, CallID: s.id, Text: call.Function.Arguments}); err != nil {
							return err
						}
					}
				}
				if choice.FinishReason != nil {
					sawFinishReason = true
					indices := make([]int, 0, len(states))
					for i := range states {
						indices = append(indices, i)
					}
					sort.Ints(indices)
					for _, i := range indices {
						s := states[i]
						if !s.started {
							s.started = true
							if err := send(Event{Type: "tool_call_start", Index: i, CallID: s.id, Name: s.name}); err != nil {
								return err
							}
						}
						if !s.ended {
							s.ended = true
							if err := send(Event{Type: "tool_call_end", Index: i, CallID: s.id, Name: s.name}); err != nil {
								return err
							}
						}
					}
				}
			}
			if v.Usage != nil {
				return send(v.Usage.event())
			}
			return nil
		}
		switch v.Type {
		case "response.output_text.delta":
			var text string
			if err := json.Unmarshal(v.Delta, &text); err != nil {
				return &ProviderError{Code: "provider_error", Message: "Invalid LLM text delta"}
			}
			return send(Event{Type: "text_delta", Text: text})
		case "response.output_item.added":
			if v.Item.Type == "function_call" {
				states[v.OutputIndex] = &toolState{id: v.Item.CallID, name: v.Item.Name, started: true}
				return send(Event{Type: "tool_call_start", Index: v.OutputIndex, CallID: v.Item.CallID, Name: v.Item.Name})
			}
		case "response.function_call_arguments.delta":
			var text string
			if err := json.Unmarshal(v.Delta, &text); err != nil {
				return &ProviderError{Code: "provider_error", Message: "Invalid LLM function arguments"}
			}
			s := states[v.OutputIndex]
			if s == nil {
				return errors.New("LLM function arguments without call")
			}
			return send(Event{Type: "tool_call_args", Index: v.OutputIndex, CallID: s.id, Text: text})
		case "response.output_item.done":
			if s := states[v.OutputIndex]; s != nil && !s.ended {
				s.ended = true
				return send(Event{Type: "tool_call_end", Index: v.OutputIndex, CallID: s.id, Name: s.name})
			}
		case "response.completed":
			if v.Response.Usage != nil {
				if err := send(v.Response.Usage.event()); err != nil {
					return err
				}
			}
			done = true
		case "response.failed", "response.incomplete", "error":
			return providerError(0, []byte(`{"error":`+string(v.Response.Error)+`}`), key)
		}
		return nil
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), 2*1024*1024)
	var timedOut atomic.Bool
	timer := time.AfterFunc(idleTimeout, func() {
		timedOut.Store(true)
		cancel()
	})
	defer timer.Stop()
	var data []string
	for {
		timer.Reset(idleTimeout)
		scanned := scanner.Scan()
		timer.Stop()
		if !scanned {
			break
		}
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if len(data) != 0 {
				if err := handle(strings.Join(data, "\n")); err != nil {
					return err
				}
				data = nil
			}
			if done {
				break
			}
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := scanner.Err(); err != nil {
		if timedOut.Load() {
			return &ProviderError{Code: "timeout", Message: "LLM provider stalled while streaming"}
		}
		if ctx.Err() != nil {
			return streamContextError(ctx)
		}
		return &ProviderError{Code: "provider_error", Message: "LLM provider stream read failed"}
	}
	if ctx.Err() != nil {
		if timedOut.Load() {
			return &ProviderError{Code: "timeout", Message: "LLM provider stalled while streaming"}
		}
		return streamContextError(ctx)
	}
	if !done && len(data) != 0 {
		if err := handle(strings.Join(data, "\n")); err != nil {
			return err
		}
	}
	if !done && style == ChatCompletions && sawFinishReason {
		done = true
	}
	if !done {
		return &ProviderError{Code: "provider_error", Message: "LLM stream ended before completion"}
	}
	return send(Event{Type: "done"})
}

type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
}

func (u usage) event() Event {
	return Event{Type: "usage", InputTokens: u.PromptTokens + u.InputTokens, OutputTokens: u.CompletionTokens + u.OutputTokens}
}
