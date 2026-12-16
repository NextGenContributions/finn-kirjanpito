package i18n

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestCatalogueParity(t *testing.T) {
	for k, v := range enMessages {
		if strings.TrimSpace(v) == "" {
			t.Errorf("enMessages[%q] is empty", k)
		}
		if _, ok := fiMessages[k]; !ok {
			t.Errorf("key %q present in enMessages but missing from fiMessages", k)
		}
	}
	for k, v := range fiMessages {
		if strings.TrimSpace(v) == "" {
			t.Errorf("fiMessages[%q] is empty", k)
		}
		if _, ok := enMessages[k]; !ok {
			t.Errorf("key %q present in fiMessages but missing from enMessages", k)
		}
	}
}

func TestChatUXV13TranslationKeyParity(t *testing.T) {
	keys := []string{
		"assistant.working", "assistant.tool_used_one", "assistant.tool_used_many",
		"assistant.tool_running_suffix", "assistant.tool_failed_suffix", "assistant.tool_args_label",
		"assistant.tool_result_label", "assistant.tool_cancelled", "assistant.turn_aborted",
		"assistant.turn_max_iterations", "assistant.stream_stalled", "assistant.stream_interrupted",
		"assistant.stream_timeout", "assistant.copy", "assistant.copied", "assistant.jump_latest",
		"assistant.shortcut_hint", "assistant.resize_hint", "assistant.empty_subtitle",
		"assistant.prompt_example_1", "assistant.prompt_example_2", "assistant.prompt_example_3",
		"assistant.loading", "assistant.remove_attachment", "assistant.dismiss",
	}
	for _, key := range keys {
		if !HasKey(LangEN, key) || !HasKey(LangFI, key) {
			t.Errorf("translation key %q is missing from one or both catalogues", key)
		}
	}
}

func TestDetectLang(t *testing.T) {
	t.Run("accept-language fi defaults to fi", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Language", "fi-FI,fi;q=0.9,en;q=0.8")
		if got := DetectLang(req); got != LangFI {
			t.Fatalf("DetectLang = %q, want %q", got, LangFI)
		}
	})

	t.Run("accept-language en defaults to en", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		if got := DetectLang(req); got != LangEN {
			t.Fatalf("DetectLang = %q, want %q", got, LangEN)
		}
	})

	t.Run("cookie overrides accept-language", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Language", "fi-FI")
		req.AddCookie(&http.Cookie{Name: CookieName, Value: "en"})
		if got := DetectLang(req); got != LangEN {
			t.Fatalf("DetectLang = %q, want %q", got, LangEN)
		}
	})
}

func TestTemplateKeysExist(t *testing.T) {
	tmplDir := filepath.Join("..", "web", "templates")
	entries, err := os.ReadDir(tmplDir)
	if err != nil {
		t.Fatalf("read templates dir: %v", err)
	}

	re := regexp.MustCompile(`\{\{[^}]*\bT\s+(?:\$?\.[A-Za-z0-9_]+|"(?:en|fi)")\s+"([^"]+)"`)
	foundAny := false
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".html") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(tmplDir, e.Name()))
		if err != nil {
			t.Fatalf("read template %s: %v", e.Name(), err)
		}
		matches := re.FindAllStringSubmatch(string(raw), -1)
		for _, m := range matches {
			foundAny = true
			key := m[1]
			if !HasKey(LangEN, key) {
				t.Errorf("template %s references key %q missing from enMessages", e.Name(), key)
			}
			if !HasKey(LangFI, key) {
				t.Errorf("template %s references key %q missing from fiMessages", e.Name(), key)
			}
		}
	}
	if !foundAny {
		t.Fatal("expected to find at least one T call in templates")
	}
}
