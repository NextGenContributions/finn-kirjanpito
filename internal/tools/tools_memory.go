package tools

import (
	"context"
	"encoding/json"
)

func (r *Registry) registerMemory() {
	for _, tool := range []Tool{
		{
			Name: "memory_read", Description: "Read the current user's assistant memory",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
			Exposure:    ExposureAgentOnly,
			Handler: func(_ context.Context, cc CallContext, _ json.RawMessage) ToolResult {
				if cc.Memory == nil {
					return toolError("unavailable", "Assistant memory is unavailable")
				}
				content, err := cc.Memory.Read(cc.User.ID)
				if err != nil {
					return toolError("memory_error", err.Error())
				}
				return ToolResult{Data: map[string]any{"content": content, "bytes": len(content), "max_bytes": 4096}, Summary: "Read assistant memory"}
			},
		},
		{
			Name: "memory_update", Description: "Update the current user's assistant memory",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["mode"],"properties":{"mode":{"type":"string","enum":["append","replace","remove","overwrite"]},"text":{"type":"string"},"old_text":{"type":"string"},"new_text":{"type":"string"}}}`),
			Mode:        ModeWrite, Exposure: ExposureAgentOnly,
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				if cc.Memory == nil {
					return toolError("unavailable", "Assistant memory is unavailable")
				}
				var args struct {
					Mode    string `json:"mode"`
					Text    string `json:"text"`
					OldText string `json:"old_text"`
					NewText string `json:"new_text"`
				}
				if err := json.Unmarshal(raw, &args); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				n, err := cc.Memory.Update(ctx, cc.User.ID, args.Mode, args.Text, args.OldText, args.NewText)
				if err != nil {
					return toolError("memory_error", err.Error())
				}
				return ToolResult{Data: map[string]any{"bytes": n, "max_bytes": 4096}, Summary: "Updated assistant memory"}
			},
		},
	} {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}
