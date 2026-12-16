package config

import (
	"strings"
	"testing"
)

func TestLoadFrom(t *testing.T) {
	t.Run("requires DATA_DIR", func(t *testing.T) {
		_, err := LoadFrom(func(string) (string, bool) { return "", false })
		if err == nil {
			t.Fatal("expected error when DATA_DIR is missing")
		}
	})

	t.Run("defaults", func(t *testing.T) {
		env := map[string]string{"DATA_DIR": " /tmp/fk "}
		cfg, err := LoadFrom(func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.DataDir != "/tmp/fk" {
			t.Fatalf("DataDir = %q, want /tmp/fk", cfg.DataDir)
		}
		if cfg.Port != "8080" || cfg.Addr() != ":8080" {
			t.Fatalf("Port = %q, Addr = %q, want 8080 / :8080", cfg.Port, cfg.Addr())
		}
		if cfg.CookieSecure {
			t.Fatal("CookieSecure = true, want false")
		}
	})

	t.Run("custom valid values", func(t *testing.T) {
		env := map[string]string{
			"DATA_DIR":      "/var/lib/fk",
			"PORT":          "9090",
			"BASE_URL":      "https://books.example.com/",
			"COOKIE_SECURE": "true",
		}
		cfg, err := LoadFrom(func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Port != "9090" || cfg.BaseURL != "https://books.example.com" || !cfg.CookieSecure {
			t.Fatalf("unexpected config: %+v", cfg)
		}
	})

	t.Run("rejects invalid port", func(t *testing.T) {
		env := map[string]string{"DATA_DIR": "/tmp/fk", "PORT": "70000"}
		if _, err := LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
			t.Fatal("expected error for invalid port")
		}
	})

	t.Run("rejects invalid cookie secure", func(t *testing.T) {
		env := map[string]string{"DATA_DIR": "/tmp/fk", "COOKIE_SECURE": "maybe"}
		if _, err := LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
			t.Fatal("expected error for invalid COOKIE_SECURE")
		}
	})

	t.Run("validates settings encryption key", func(t *testing.T) {
		env := map[string]string{"DATA_DIR": "/tmp/fk", "SETTINGS_ENCRYPTION_KEY": "too-short"}
		if _, err := LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil ||
			!strings.Contains(err.Error(), "SETTINGS_ENCRYPTION_KEY") {
			t.Fatalf("invalid key error = %v", err)
		}
		env["SETTINGS_ENCRYPTION_KEY"] = strings.Repeat("a", 64)
		if _, err := LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
			t.Fatalf("valid hex key rejected: %v", err)
		}
	})
}
