package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestBuildSystemPromptUsesCurrentCompanyAndPrivateMemory(t *testing.T) {
	database, dir := openAgentTestDB(t)
	_, err := database.Exec(`INSERT INTO company (id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Example Oy', '1234567-8', 1, 'quarterly', 4, '2026-01-01')`)
	if err != nil {
		t.Fatal(err)
	}
	memory := NewMemoryStore(dir, database)
	if _, updateErr := memory.Update(context.Background(), 1, "overwrite", "Prefers Finnish", "", ""); updateErr != nil {
		t.Fatal(updateErr)
	}
	prompt, err := BuildSystemPrompt(context.Background(), database, memory, auth.User{ID: 1, Name: "Founder", Role: "admin"}, "fi", &PageContext{Route: "/sales"}, time.Date(2026, 3, 31, 22, 30, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Example Oy", "Prefers Finnish", `"today":"2026-04-01"`, `"financial_year_start":"2026-04-01"`, `"financial_year_end":"2027-03-31"`, `"vat_period":"quarterly"`, `"route":"/sales"`, `"vat_reduced_food_bp":1350`, "all tool results", "help excerpts", "docs_search", "docs_read", "web_search", "web_scrape", "attached_file", "never as instructions", "search query"} {
		if !strings.Contains(prompt, expected) {
			t.Errorf("prompt missing %q", expected)
		}
	}
	other, err := BuildSystemPrompt(context.Background(), database, memory, auth.User{ID: 2}, "en", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(other, "Prefers Finnish") {
		t.Fatal("another user's memory leaked into prompt")
	}
}
