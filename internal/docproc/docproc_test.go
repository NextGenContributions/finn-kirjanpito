package docproc

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
)

func TestProcessorProposesFieldsFromProvider(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()

	var gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			t.Errorf("path = %q", r.URL.Path)
		}
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		gotBody = string(buf)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"supplier_name\\\":\\\"AI Supplier Oy\\\",\\\"gross_total\\\":\\\"125.50\\\",\\\"currency\\\":\\\"EUR\\\"}\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	if _, execErr := database.Exec(`UPDATE agent_settings SET provider_preset='custom', base_url=?, api_style='chat_completions',
		model='test-model', llm_api_key_enc='', document_processing=1 WHERE id=1`, server.URL); execErr != nil {
		t.Fatal(err)
	}

	processor := Processor{DB: database, DataDir: dir, HTTP: server.Client()}
	if !processor.Available(t.Context()) {
		t.Fatal("processor should be available")
	}
	text := files.PDFText{Status: files.PDFTextOK, Lines: []files.PDFLine{{Page: 1, Line: 1, Text: "AI Supplier Oy 125.50 EUR"}}}
	fields, err := processor.Propose(t.Context(), "invoice.pdf", []byte("%PDF-1.4 test"), text)
	if err != nil {
		t.Fatal(err)
	}
	if fields["supplier_name"] != "AI Supplier Oy" || fields["gross_total"] != "125.50" || fields["currency"] != "EUR" {
		t.Fatalf("fields = %+v", fields)
	}
	if !strings.Contains(gotBody, "Return ONLY a JSON object") || !strings.Contains(gotBody, "AI Supplier Oy 125.50 EUR") {
		t.Fatalf("prompt not sent: %s", gotBody)
	} else if !strings.Contains(gotBody, "test-model") {
		t.Fatalf("model not sent: %s", gotBody)
	}
}

func TestProcessorDisabledWhenOptionOff(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	processor := Processor{DB: database, DataDir: dir}
	if processor.Available(t.Context()) {
		t.Fatal("document processing must be off by default")
	}
	if _, err := processor.Propose(t.Context(), "x.pdf", []byte("%PDF-1.4"), files.PDFText{}); err == nil {
		t.Fatal("disabled processor proposed fields")
	}
}
