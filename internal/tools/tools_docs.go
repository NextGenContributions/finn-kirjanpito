package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func (r *Registry) registerDocs() {
	for _, tool := range []Tool{
		{
			Name: "docs_search", Description: "Search embedded help articles and documentation",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1},"lang":{"type":"string","enum":["en","fi"]},"scope":{"type":"string","enum":["all","help","research","docs"]},"limit":{"type":"integer","minimum":1,"maximum":15}}}`),
			Handler: func(_ context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				if cc.DocsIndex == nil {
					return toolError("unavailable", "Documentation index is unavailable")
				}
				var a struct {
					Query, Lang, Scope string
					Limit              int
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				if a.Lang == "" {
					a.Lang = cc.Lang
				}
				results := cc.DocsIndex.Search(a.Query, a.Lang, a.Scope, a.Limit)
				return ToolResult{Data: map[string]any{"results": results}, Summary: fmt.Sprintf("Found %d documents", len(results))}
			},
		},
		{
			Name: "docs_read", Description: "Read a line range from an embedded document",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1},"start_line":{"type":"integer","minimum":1},"end_line":{"type":"integer","minimum":1}}}`),
			Handler: func(_ context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				if cc.DocsIndex == nil {
					return toolError("unavailable", "Documentation index is unavailable")
				}
				var a struct {
					Path  string `json:"path"`
					Start int    `json:"start_line"`
					End   int    `json:"end_line"`
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				result, err := cc.DocsIndex.Read(a.Path, a.Start, a.End)
				if err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				return ToolResult{Data: result, Summary: "Read " + a.Path, Link: result.HelpURL}
			},
		},
		{
			Name: "glossary_get", Description: "Read the bilingual bookkeeping glossary",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"lang":{"type":"string","enum":["en","fi"]},"term":{"type":"string"}}}`),
			Handler: func(_ context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				if cc.DocsIndex == nil {
					return toolError("unavailable", "Documentation index is unavailable")
				}
				var a struct{ Lang, Term string }
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				if a.Lang == "" {
					a.Lang = cc.Lang
				}
				if a.Lang != "fi" {
					a.Lang = "en"
				}
				doc, err := cc.DocsIndex.Read("help/"+a.Lang+"/glossary.md", 0, 0)
				if err != nil {
					return toolError("unavailable", err.Error())
				}
				data := map[string]any{"lang": a.Lang, "content": doc.Content}
				if a.Term != "" {
					var matches []string
					for _, line := range strings.Split(doc.Content, "\n") {
						if strings.Contains(strings.ToLower(line), strings.ToLower(a.Term)) {
							matches = append(matches, line)
						}
					}
					data["matches"] = matches
				}
				return ToolResult{Data: data, Summary: "Read glossary", Link: doc.HelpURL}
			},
		},
	} {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}
