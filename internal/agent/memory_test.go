package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
)

func TestMemoryUpdatesAndAudit(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, execErr := database.Exec(`INSERT INTO users (id,email,name,password_hash,role,created_at) VALUES (1,'a@example.test','A','x','admin','2026-01-01')`); execErr != nil {
		t.Fatal(execErr)
	}
	s := NewMemoryStore(dir, database)
	if got, readErr := s.Read(1); readErr != nil || got != "" {
		t.Fatalf("initial memory = %q, %v", got, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "memory")); !os.IsNotExist(statErr) {
		t.Fatalf("read should not create directory: %v", statErr)
	}
	ctx := context.Background()
	for _, update := range []struct {
		mode, text, old, new, want string
	}{
		{"overwrite", "secret preference", "", "", "secret preference"},
		{"append", "second", "", "", "secret preference\nsecond"},
		{"replace", "", "second", "third", "secret preference\nthird"},
		{"remove", "", "third", "", "secret preference\n"},
	} {
		if _, updateErr := s.Update(ctx, 1, update.mode, update.text, update.old, update.new); updateErr != nil {
			t.Fatal(updateErr)
		}
		if got, readErr := s.Read(1); readErr != nil || got != update.want {
			t.Fatalf("%s = %q, %v; want %q", update.mode, got, readErr, update.want)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "memory", "user_1.md"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("memory permissions: %v, %v", info, err)
	}
	var leaked int
	if err := database.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE detail LIKE '%secret preference%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("audit leaked content: %d, %v", leaked, err)
	}
	for _, tc := range []struct{ mode, text, old string }{
		{"overwrite", strings.Repeat("ä", 2049), ""},
		{"replace", "", "missing"},
		{"remove", "", ""},
		{"unknown", "", ""},
	} {
		if _, err := s.Update(ctx, 1, tc.mode, tc.text, tc.old, ""); err == nil {
			t.Fatalf("expected error for %s", tc.mode)
		}
	}
	if _, err := s.Update(ctx, 1, "overwrite", "x x", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, 1, "replace", "", "x", "y"); err == nil {
		t.Fatal("ambiguous replacement accepted")
	}
}

func TestMemoryConcurrentAppend(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, execErr := database.Exec(`INSERT INTO users (id,email,name,password_hash,role,created_at) VALUES (1,'a@example.test','A','x','member','2026-01-01')`); execErr != nil {
		t.Fatal(execErr)
	}
	s := NewMemoryStore(dir, database)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, updateErr := s.Update(context.Background(), 1, "append", "x", "", ""); updateErr != nil {
				t.Error(updateErr)
			}
		})
	}
	wg.Wait()
	got, err := s.Read(1)
	if err != nil || len(strings.Split(got, "\n")) != 20 {
		t.Fatalf("lost concurrent updates: %q, %v", got, err)
	}
}
