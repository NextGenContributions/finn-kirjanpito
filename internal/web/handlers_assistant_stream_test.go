package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
)

func TestAssistantStreamAlwaysEndsWithDone(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		cancelReq    bool
		wantTerminal string
		wantCode     string
	}{
		{name: "provider error", err: errors.New("provider failure"), wantTerminal: "turn_error"},
		{name: "turn timeout", err: context.DeadlineExceeded, wantTerminal: "turn_error", wantCode: "timeout"},
		{name: "cancel", err: context.Canceled, cancelReq: true, wantTerminal: "turn_aborted"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			if test.cancelReq {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			}
			req := httptest.NewRequestWithContext(ctx, "POST", "/assistant/api/messages", nil)
			recorder := httptest.NewRecorder()
			_, cancel := context.WithCancel(context.Background())
			streamAssistantEvents(recorder, req, cancel, func(func(agent.Event)) error { return test.err })
			body := recorder.Body.String()
			reason := "error"
			if test.cancelReq {
				reason = "aborted"
			}
			if !strings.Contains(body, "event: "+test.wantTerminal+"\n") ||
				!strings.HasSuffix(strings.TrimSpace(body), `"stopped_reason":"`+reason+`"}`) {
				t.Fatalf("stream did not produce expected terminal frames: %s", body)
			}
			if test.wantCode != "" && !strings.Contains(body, `"code":"`+test.wantCode+`"`) {
				t.Fatalf("stream error code missing %q: %s", test.wantCode, body)
			}
			if !strings.HasSuffix(body, "\n\n") || strings.LastIndex(body, "event: done\n") < strings.Index(body, "event: "+test.wantTerminal+"\n") {
				t.Fatalf("done was not the final frame: %s", body)
			}
		})
	}
}
