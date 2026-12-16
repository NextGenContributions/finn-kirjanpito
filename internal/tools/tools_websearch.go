package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/websearch"
)

func (r *Registry) registerWebSearch() {
	for _, tool := range []Tool{
		{
			Name:        "web_search",
			Description: "Search the public web for relevant pages. Use only when the user explicitly asks for current web information.",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1,"maxLength":500},"max_results":{"type":"integer","minimum":1,"maximum":8}}}`),
			Exposure:    ExposureAgentOnly,
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				if cc.WebSearch == nil {
					return toolError("unavailable", "Web search is unavailable")
				}
				var args struct {
					Query      string `json:"query"`
					MaxResults int    `json:"max_results"`
				}
				if err := json.Unmarshal(raw, &args); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				provider, results, err := cc.WebSearch.Search(ctx, cc.Actor.ConversationID, args.Query, args.MaxResults)
				if err != nil {
					return webSearchError(err)
				}
				return ToolResult{Data: map[string]any{"provider": provider, "results": results}, Summary: fmt.Sprintf("Found %d web pages", len(results))}
			},
		},
		{
			Name:        "web_scrape",
			Description: "Retrieve readable markdown from a URL returned by web_search in this conversation.",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["url"],"properties":{"url":{"type":"string","minLength":1,"maxLength":2048}}}`),
			Exposure:    ExposureAgentOnly,
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				if cc.WebSearch == nil {
					return toolError("unavailable", "Web scrape is unavailable")
				}
				var args struct {
					URL string `json:"url"`
				}
				if err := json.Unmarshal(raw, &args); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				result, err := cc.WebSearch.Scrape(ctx, cc.Actor.ConversationID, args.URL)
				if err != nil {
					return webSearchError(err)
				}
				return ToolResult{Data: result, Summary: "Scraped " + result.Title}
			},
		},
	} {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func webSearchToolVisible(cc CallContext, name string) bool {
	if cc.WebSearch == nil || cc.WebSearch.Settings == nil {
		return false
	}
	settings, err := cc.WebSearch.Settings.Load(context.Background())
	if err != nil || !settings.Enabled {
		return false
	}
	if name == "web_scrape" {
		return settings.FirecrawlKeySet
	}
	return true
}

func webSearchError(err error) ToolResult {
	var typed *websearch.Error
	if errors.As(err, &typed) {
		hint := typed.Hint
		if hint == "" {
			hint = typed.Code
		}
		return ToolResult{IsError: true, ErrorCode: typed.Code, ErrorHint: hint, Summary: strings.TrimSpace(hint)}
	}
	return toolError("web_search_error", "The web operation failed")
}
