package agent

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestBuildTranscriptTurnsGroupsNewAndLegacyCalls(t *testing.T) {
	newParts := []TurnPart{{Type: "text", Iteration: 0, Text: "Checking records."}}
	for iteration := 0; iteration < 3; iteration++ {
		for call := 0; call < 2; call++ {
			index := iteration*2 + call
			status := "succeeded"
			isError := false
			if index == 5 {
				status, isError = "failed", true
			}
			newParts = append(newParts, TurnPart{Type: "tool_call", Iteration: iteration,
				CallID: fmt.Sprintf("new-%d", index), Name: "docs_search", Args: json.RawMessage(`{"query":"VAT"}`),
				ArgsSummary: `"VAT"`, Status: status, IsError: isError, Summary: fmt.Sprintf("result %d", index),
				Result: json.RawMessage(`{"ok":true}`)})
		}
	}
	newParts = append(newParts, TurnPart{Type: "text", Iteration: 3, Text: "Final answer."})
	messages := []Message{
		{ID: 1, Role: "user", Content: "Check VAT", CreatedAt: "t1"},
		{ID: 2, Role: "assistant", Content: "Checking records.\n\nFinal answer.", TurnParts: newParts,
			TurnStatus: "completed", CreatedAt: "t2"},
		{ID: 3, Role: "user", Content: "[User confirmed]", IsInternal: true},
		{ID: 4, Role: "assistant", Content: "", TurnStatus: "completed", CreatedAt: "t4"},
	}
	pending := []PendingConfirmation{{ToolCallID: "new-5", Summary: "Review this"}}
	turns := BuildTranscriptTurns(messages, pending, func(content string) string { return "<p>" + content + "</p>" })
	if len(turns) != 2 || turns[1].Role != "assistant" || len(turns[1].Tools) != 6 ||
		len(turns[1].Confirmations) != 1 || turns[1].Status != "awaiting_confirmation" ||
		turns[1].ContentHTML != "<p>Checking records.\n\nFinal answer.</p>" ||
		turns[1].Tools[5].Status != "failed" || !turns[1].Tools[5].IsError {
		t.Fatalf("new-format projection: %+v", turns)
	}

	legacy := []Message{
		{ID: 10, Role: "user", Content: "Run legacy calls"},
		{ID: 11, Role: "assistant", Content: "First", ToolCalls: []ToolCallRecord{
			{ID: "legacy-1", Name: "context_get", Args: json.RawMessage(`{}`), Status: "pending"},
			{ID: "legacy-2", Name: "docs_search", Args: json.RawMessage(`{"query":"VAT"}`), Status: "pending"},
		}},
		{ID: 12, Role: "tool", ToolCallID: "legacy-1", ToolName: "context_get", ToolArgs: json.RawMessage(`{}`),
			ToolResult: json.RawMessage(`{"ok":true}`), ToolStatus: "succeeded", ToolSummary: "Context loaded"},
		{ID: 13, Role: "tool", ToolCallID: "legacy-2", ToolName: "docs_search", ToolArgs: json.RawMessage(`{"query":"VAT"}`),
			ToolResult: json.RawMessage(`{"error":true}`), ToolStatus: "failed", ToolIsError: true, ToolSummary: "No docs"},
		{ID: 14, Role: "assistant", Content: "Legacy answer"},
		{ID: 15, Role: "assistant", Content: "", TurnStatus: "completed"},
		{ID: 16, Role: "user", Content: "Next"},
	}
	projected := BuildTranscriptTurns(legacy, nil, nil)
	if len(projected) != 3 || len(projected[1].Tools) != 2 ||
		projected[1].Content != "First\n\nLegacy answer" ||
		projected[1].Tools[0].Summary != "Context loaded" ||
		projected[1].Tools[1].Status != "failed" || !projected[1].Tools[1].IsError {
		t.Fatalf("legacy projection: %+v", projected)
	}
}
