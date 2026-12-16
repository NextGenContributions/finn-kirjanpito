package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
)

func TestAutoTitleSuccessFallbackAndManualGuard(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{
			{text: "The VAT return is ready."}, {text: "Title: \"# Q1 VAT review.\""},
		})
		if _, err := a.Store.DB.Exec(`UPDATE agent_conversations SET title_manual = 0, title_auto_generated = 0 WHERE id = ?`, conversation); err != nil {
			t.Fatal(err)
		}
		var events []Event
		if err := a.Turn(context.Background(), 1, conversation, "Review VAT for Q1", nil, func(event Event) {
			events = append(events, event)
		}); err != nil {
			t.Fatal(err)
		}
		var title string
		var generated bool
		if err := a.Store.DB.QueryRow(`SELECT title, title_auto_generated FROM agent_conversations WHERE id = ?`, conversation).
			Scan(&title, &generated); err != nil {
			t.Fatal(err)
		}
		if title != "Q1 VAT review" || !generated || eventIndex(events, "message_done") < 0 ||
			eventIndex(events, "title_updated") < eventIndex(events, "message_done") ||
			eventIndex(events, "done") < eventIndex(events, "title_updated") {
			t.Fatalf("auto-title order/title: %q generated=%v events=%v", title, generated, eventTypes(events))
		}
	})
	t.Run("failure uses fallback", func(t *testing.T) {
		a, conversation, _ := testAgent(t, llm.ChatCompletions, []fakeReply{{text: "Answer"}, {fail: true}})
		if _, err := a.Store.DB.Exec(`UPDATE agent_conversations SET title_manual = 0, title_auto_generated = 0 WHERE id = ?`, conversation); err != nil {
			t.Fatal(err)
		}
		var events []Event
		if err := a.Turn(context.Background(), 1, conversation, "How do I file VAT?", nil, func(event Event) {
			events = append(events, event)
		}); err != nil {
			t.Fatal(err)
		}
		var title string
		var generated bool
		if err := a.Store.DB.QueryRow(`SELECT title, title_auto_generated FROM agent_conversations WHERE id = ?`, conversation).
			Scan(&title, &generated); err != nil {
			t.Fatal(err)
		}
		if title != "How do I file VAT?" || !generated || eventIndex(events, "title_updated") < 0 {
			t.Fatalf("fallback title %q generated=%v events=%v", title, generated, eventTypes(events))
		}
	})
	t.Run("manual title preserved", func(t *testing.T) {
		a, conversation, _ := testAgent(t, llm.ChatCompletions, nil)
		title, applied := a.autoTitle(context.Background(), 1, conversation, "New user message", "Answer")
		if applied || title != "" {
			t.Fatalf("manual title result %q applied=%v", title, applied)
		}
		var stored string
		if err := a.Store.DB.QueryRow(`SELECT title FROM agent_conversations WHERE id = ?`, conversation).Scan(&stored); err != nil ||
			stored != "Agent test" {
			t.Fatalf("manual title was changed: %q %v", stored, err)
		}
	})
}

func TestFallbackTitleTruncatesAtWordBoundary(t *testing.T) {
	input := "# VAT report\n  for the year " + strings.Repeat("extra ", 20)
	got := FallbackTitle(input)
	if len([]rune(got)) > 48 || !strings.HasSuffix(got, "…") || strings.ContainsAny(got, "\n#*") {
		t.Fatalf("fallback title not cleaned/truncated: %q", got)
	}
	if got := sanitizeTitle("Otsikko: «**Q1 VAT review.**»\nsecond line"); got != "Q1 VAT review" {
		t.Fatalf("sanitized title %q", got)
	}
}

func eventIndex(events []Event, eventType string) int {
	for i, event := range events {
		if event.Type == eventType {
			return i
		}
	}
	return -1
}
