package web

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
)

func TestFragmentPageContextPreservesUnicodeAndEntitySummary(t *testing.T) {
	srv, _ := newTestServer(t)
	entityID := int64(42)
	summary := "Tilinpäätös € – Å Oy"
	view := salesDetailView{baseView: baseView{
		PageContext: agent.PageContext{
			Route: "/sales/42", Title: "Myyntilasku", Resource: "sales",
			EntityID: &entityID, Summary: summary,
		},
	}}
	req := httptest.NewRequest("GET", "/sales/42", nil)
	req.Header.Set("X-FK-Fragment", "main")
	res := httptest.NewRecorder()
	srv.render(res, req, 200, "sales_detail.html", view)
	header := res.Header().Get("X-FK-Page-Context")
	if header == "" || strings.ContainsAny(header, "äö€") {
		t.Fatalf("page-context header is not ASCII-safe: %q", header)
	}
	encoded, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		t.Fatalf("decode page-context header: %v", err)
	}
	var got agent.PageContext
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("decode page-context JSON: %v", err)
	}
	if got.Summary != summary || got.EntityID == nil || *got.EntityID != entityID {
		t.Fatalf("fragment context = %+v; want summary %q and entity %d", got, summary, entityID)
	}
}

func TestPageContextSummaryTruncatesByRunes(t *testing.T) {
	summary := strings.Repeat("€", 301)
	view := baseView{PageContext: agent.PageContext{Summary: summary}}
	setPageContextSummary(&view, summary)
	if got := []rune(view.PageContext.Summary); len(got) != 300 || string(got) != strings.Repeat("€", 300) {
		t.Fatalf("summary rune truncation produced %d runes: %q", len(got), view.PageContext.Summary)
	}
}
