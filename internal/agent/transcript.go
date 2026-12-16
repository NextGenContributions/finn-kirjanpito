package agent

import (
	"encoding/json"
	"fmt"
	"strings"
)

type TranscriptTurn struct {
	ID            string                `json:"id"`
	Role          string                `json:"role"`
	MessageID     int64                 `json:"message_id"`
	Content       string                `json:"content"`
	ContentHTML   string                `json:"content_html,omitempty"`
	Attachments   []AttachmentRef       `json:"attachments,omitempty"`
	Tools         []ToolCallView        `json:"tools,omitempty"`
	Confirmations []PendingConfirmation `json:"confirmations,omitempty"`
	Status        string                `json:"status"`
	ErrorCode     string                `json:"error_code,omitempty"`
	ErrorMessage  string                `json:"error_message,omitempty"`
	NoticeCode    string                `json:"notice_code,omitempty"`
	CreatedAt     string                `json:"created_at"`
}

type AttachmentRef struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	MIME     string `json:"mime"`
}

type ToolCallView struct {
	CallID      string          `json:"call_id"`
	Name        string          `json:"name"`
	ArgsSummary string          `json:"args_summary"`
	Args        json.RawMessage `json:"args,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Status      string          `json:"status"`
	IsError     bool            `json:"is_error"`
	Summary     string          `json:"summary,omitempty"`
	Link        string          `json:"link,omitempty"`
}

// BuildTranscriptTurns combines persisted assistant turns and legacy tool rows
// into the user-visible, grouped transcript projection.
func BuildTranscriptTurns(messages []Message, pending []PendingConfirmation, renderHTML func(string) string) []TranscriptTurn {
	turns := make([]TranscriptTurn, 0, len(messages))
	var current *TranscriptTurn
	toolPositions := map[string]map[string]int{}
	flush := func() {
		if current == nil {
			return
		}
		current.Content = strings.TrimSpace(current.Content)
		if current.Content != "" && renderHTML != nil {
			current.ContentHTML = renderHTML(current.Content)
		}
		if current.Status == "" {
			current.Status = "completed"
		}
		if current.Content != "" || len(current.Tools) > 0 || len(current.Confirmations) > 0 ||
			current.Status != "completed" {
			turns = append(turns, *current)
		}
		current = nil
	}
	ensureAssistant := func(m Message) {
		if current != nil {
			return
		}
		current = &TranscriptTurn{ID: fmt.Sprintf("assistant-%d", m.ID), Role: "assistant", MessageID: m.ID,
			Status: "completed", CreatedAt: m.CreatedAt}
		toolPositions[current.ID] = make(map[string]int)
	}

	for _, message := range messages {
		if message.IsInternal {
			continue
		}
		switch message.Role {
		case "user":
			flush()
			turn := TranscriptTurn{ID: fmt.Sprintf("user-%d", message.ID), Role: "user", MessageID: message.ID,
				Content: message.Content, Status: "completed", CreatedAt: message.CreatedAt}
			for _, raw := range message.ContentParts {
				var part struct {
					ID       string `json:"attachment_id"`
					Filename string `json:"filename"`
					MIME     string `json:"mime"`
				}
				if json.Unmarshal(raw, &part) == nil && part.ID != "" {
					turn.Attachments = append(turn.Attachments, AttachmentRef{ID: part.ID, Filename: part.Filename, MIME: part.MIME})
				}
			}
			turns = append(turns, turn)
		case "assistant":
			ensureAssistant(message)
			if message.TurnStatus != "" && message.TurnStatus != "streaming" {
				current.Status = message.TurnStatus
			}
			if message.ErrorCode != "" {
				current.ErrorCode = message.ErrorCode
			}
			if message.ErrorMessage != "" {
				current.ErrorMessage = message.ErrorMessage
			}
			if len(message.TurnParts) > 0 {
				for _, part := range message.TurnParts {
					switch part.Type {
					case "text":
						if strings.TrimSpace(part.Text) != "" {
							if current.Content != "" {
								current.Content += "\n\n"
							}
							current.Content += part.Text
						}
					case "tool_call":
						view := ToolCallView{CallID: part.CallID, Name: part.Name, ArgsSummary: part.ArgsSummary,
							Args: part.Args, Result: part.Result, Status: part.Status, IsError: part.IsError,
							Summary: part.Summary, Link: part.Link}
						toolPositions[current.ID][part.CallID] = len(current.Tools)
						current.Tools = append(current.Tools, view)
					case "notice":
						current.NoticeCode = part.NoticeCode
					}
				}
			} else {
				if strings.TrimSpace(message.Content) != "" {
					if current.Content != "" {
						current.Content += "\n\n"
					}
					current.Content += message.Content
				}
				for _, call := range message.ToolCalls {
					view := ToolCallView{CallID: call.ID, Name: call.Name, Args: call.Args,
						ArgsSummary: SummarizeToolArgs(call.Name, call.Args), Result: call.Result,
						Status: call.Status, IsError: call.Status == "failed"}
					toolPositions[current.ID][call.ID] = len(current.Tools)
					current.Tools = append(current.Tools, view)
				}
			}
		case "tool":
			ensureAssistant(message)
			if index, ok := toolPositions[current.ID][message.ToolCallID]; ok {
				call := &current.Tools[index]
				call.Status, call.Result, call.IsError = message.ToolStatus, message.ToolResult, message.ToolIsError
				call.Summary, call.Link = message.ToolSummary, message.ToolLink
				if call.ArgsSummary == "" {
					call.ArgsSummary = SummarizeToolArgs(message.ToolName, message.ToolArgs)
				}
				if len(call.Args) == 0 {
					call.Args = message.ToolArgs
				}
			} else {
				current.Tools = append(current.Tools, ToolCallView{CallID: message.ToolCallID, Name: message.ToolName,
					ArgsSummary: SummarizeToolArgs(message.ToolName, message.ToolArgs), Args: message.ToolArgs,
					Result: message.ToolResult, Status: message.ToolStatus, IsError: message.ToolIsError,
					Summary: message.ToolSummary, Link: message.ToolLink})
				toolPositions[current.ID][message.ToolCallID] = len(current.Tools) - 1
			}
		}
	}
	flush()

	for _, confirmation := range pending {
		attached := false
		for i := range turns {
			for _, tool := range turns[i].Tools {
				if tool.CallID == confirmation.ToolCallID {
					turns[i].Confirmations = append(turns[i].Confirmations, confirmation)
					turns[i].Status = "awaiting_confirmation"
					attached = true
					break
				}
			}
			if attached {
				break
			}
		}
		if !attached {
			for i := len(turns) - 1; i >= 0; i-- {
				if turns[i].Role == "assistant" {
					turns[i].Confirmations = append(turns[i].Confirmations, confirmation)
					turns[i].Status = "awaiting_confirmation"
					break
				}
			}
		}
	}
	return turns
}
