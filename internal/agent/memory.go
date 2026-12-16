// Package agent contains the in-app assistant's persistent state.
package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

const MaxMemoryBytes = 4096

// MemoryStore serializes updates to each user's private assistant memory.
type MemoryStore struct {
	dir   string
	db    *sql.DB
	mu    sync.Mutex
	locks map[int64]*sync.Mutex
}

func NewMemoryStore(dataDir string, db *sql.DB) *MemoryStore {
	return &MemoryStore{dir: filepath.Join(dataDir, "memory"), db: db, locks: make(map[int64]*sync.Mutex)}
}

func (s *MemoryStore) lock(userID int64) func() {
	s.mu.Lock()
	m := s.locks[userID]
	if m == nil {
		m = &sync.Mutex{}
		s.locks[userID] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (s *MemoryStore) path(userID int64) (string, error) {
	if userID <= 0 {
		return "", errors.New("invalid user ID")
	}
	return filepath.Join(s.dir, fmt.Sprintf("user_%d.md", userID)), nil
}

func (s *MemoryStore) read(userID int64) (string, error) {
	path, err := s.path(userID)
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read memory: %w", err)
	}
	if len(content) > MaxMemoryBytes || !utf8.Valid(content) {
		return "", errors.New("stored memory is invalid")
	}
	return string(content), nil
}

func (s *MemoryStore) Read(userID int64) (string, error) {
	defer s.lock(userID)()
	return s.read(userID)
}

// Update changes memory and records the operation without recording its content.
func (s *MemoryStore) Update(ctx context.Context, userID int64, mode, text, oldText, newText string) (int, error) {
	defer s.lock(userID)()
	path, err := s.path(userID)
	if err != nil {
		return 0, err
	}
	content, err := s.read(userID)
	if err != nil {
		return 0, err
	}
	switch mode {
	case "append":
		if content != "" && text != "" {
			content += "\n"
		}
		content += text
	case "overwrite":
		content = text
	case "replace", "remove":
		if oldText == "" || strings.Count(content, oldText) != 1 {
			return 0, errors.New("old text must match exactly once")
		}
		if mode == "remove" {
			newText = ""
		}
		content = strings.Replace(content, oldText, newText, 1)
	default:
		return 0, errors.New("invalid memory update mode")
	}
	if !utf8.ValidString(content) || len(content) > MaxMemoryBytes {
		return 0, errors.New("memory must be valid UTF-8 and at most 4096 bytes; trim old entries")
	}
	if s.db == nil {
		return 0, errors.New("memory audit database is unavailable")
	}
	if mkErr := os.MkdirAll(s.dir, 0o700); mkErr != nil {
		return 0, fmt.Errorf("create memory directory: %w", mkErr)
	}
	f, err := os.CreateTemp(s.dir, ".memory-*")
	if err != nil {
		return 0, fmt.Errorf("create memory file: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.WriteString(content); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, fmt.Errorf("write memory: %w", err)
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return 0, fmt.Errorf("replace memory: %w", err)
	}
	if err = ledger.WriteAudit(ctx, s.db, &userID, "agent_memory_updated", "user_memory", &userID, fmt.Sprintf("mode=%s bytes=%d", mode, len(content))); err != nil {
		return 0, fmt.Errorf("memory saved but audit failed: %w", err)
	}
	return len(content), nil
}
