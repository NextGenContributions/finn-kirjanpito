package db

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupSnapshotIntegrityAndZip(t *testing.T) {
	dataDir := t.TempDir()
	sqlDB, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sqlDB.Close()

	// Seed a user + journal entry + receipt file on disk.
	ctx := context.Background()
	if _, execErr := sqlDB.ExecContext(ctx,
		`INSERT INTO journal_entries (number, date, period, description, created_at) VALUES (1, '2026-05-01', '2026-05', 'Backup test', '2026-05-01T10:00:00Z')`,
	); execErr != nil {
		t.Fatalf("insert journal entry: %v", execErr)
	}

	receiptDir := filepath.Join(dataDir, "files", "2026")
	if mkErr := os.MkdirAll(receiptDir, 0o750); mkErr != nil {
		t.Fatalf("mkdir files: %v", mkErr)
	}
	receiptPath := filepath.Join(receiptDir, "abc123.png")
	if wrErr := os.WriteFile(receiptPath, []byte("fake-png-bytes"), 0o640); wrErr != nil {
		t.Fatalf("write receipt: %v", wrErr)
	}
	for _, name := range []string{"memory/user_1.md", "memory/.memory-tmp", "agent_files/1/receipt.pdf", "agent_files/1/.attachment-tmp", "secret.key"} {
		file := filepath.Join(dataDir, name)
		if mkErr := os.MkdirAll(filepath.Dir(file), 0o700); mkErr != nil {
			t.Fatal(mkErr)
		}
		if wrErr := os.WriteFile(file, []byte("test"), 0o600); wrErr != nil {
			t.Fatal(wrErr)
		}
	}

	// 1. Direct snapshot & integrity check.
	snapPath := filepath.Join(t.TempDir(), "snap.db")
	if snapErr := BackupSnapshot(ctx, sqlDB, snapPath); snapErr != nil {
		t.Fatalf("BackupSnapshot: %v", snapErr)
	}
	if intErr := VerifyIntegrity(ctx, snapPath); intErr != nil {
		t.Fatalf("VerifyIntegrity: %v", intErr)
	}

	// 2. WriteBackupZip contains DB, receipt file, and manifest.json, and DB passes integrity_check.
	var zipBuf bytes.Buffer
	if zipErr := WriteBackupZip(ctx, sqlDB, dataDir, "1.0.0", &zipBuf); zipErr != nil {
		t.Fatalf("WriteBackupZip: %v", zipErr)
	}

	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	if err != nil {
		t.Fatalf("open backup zip: %v", err)
	}
	found := map[string]bool{}
	for _, f := range zr.File {
		found[f.Name] = true
		if f.Name == "finn-kirjanpito.db" {
			rc, openErr := f.Open()
			if openErr != nil {
				t.Fatalf("open zip db: %v", openErr)
			}
			extracted := filepath.Join(t.TempDir(), "extracted.db")
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(rc)
			_ = rc.Close()
			if wrErr := os.WriteFile(extracted, buf.Bytes(), 0o600); wrErr != nil {
				t.Fatalf("write extracted db: %v", wrErr)
			}
			if intErr := VerifyIntegrity(ctx, extracted); intErr != nil {
				t.Fatalf("extracted zip db integrity: %v", intErr)
			}
		}
	}
	for _, want := range []string{"finn-kirjanpito.db", "files/2026/abc123.png", "memory/user_1.md", "agent_files/1/receipt.pdf", "manifest.json"} {
		if !found[want] {
			t.Fatalf("zip missing %q; got %+v", want, found)
		}
	}
	for _, excluded := range []string{"secret.key", "memory/.memory-tmp", "agent_files/1/.attachment-tmp"} {
		if found[excluded] {
			t.Fatalf("backup contains excluded file %q", excluded)
		}
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".fk-backup-zip-") {
			t.Fatalf("temporary backup directory was not removed: %s", entry.Name())
		}
	}
}

func TestRunBackupIfDueAndPrune(t *testing.T) {
	dataDir := t.TempDir()
	sqlDB, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sqlDB.Close()

	ctx := context.Background()
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	// No backups yet -> creates first backup.
	created, p1, err := RunBackupIfDue(ctx, sqlDB, dataDir, DefaultBackupInterval, DefaultBackupKeep, t0)
	if err != nil || !created || p1 == "" {
		t.Fatalf("first RunBackupIfDue = (%v, %q, %v), want created=true", created, p1, err)
	}
	if intErr := VerifyIntegrity(ctx, p1); intErr != nil {
		t.Fatalf("VerifyIntegrity(p1): %v", intErr)
	}

	// 12 hours later -> not due yet.
	created, _, err = RunBackupIfDue(ctx, sqlDB, dataDir, DefaultBackupInterval, DefaultBackupKeep, t0.Add(12*time.Hour))
	if err != nil || created {
		t.Fatalf("12h RunBackupIfDue = (%v, %v), want created=false", created, err)
	}

	// Create 16 backups with distinct timestamps and verify PruneBackups keeps newest 14.
	backupsDir := filepath.Join(dataDir, "backups")
	for i := 1; i <= 16; i++ {
		ts := t0.Add(time.Duration(i) * 24 * time.Hour)
		p := filepath.Join(backupsDir, fmt.Sprintf("finn-kirjanpito-%s.db", ts.Format("20060102-150405")))
		if wrErr := os.WriteFile(p, []byte("stub"), 0o600); wrErr != nil {
			t.Fatalf("write stub %d: %v", i, wrErr)
		}
		_ = os.Chtimes(p, ts, ts)
	}
	if pruneErr := PruneBackups(backupsDir, 14); pruneErr != nil {
		t.Fatalf("PruneBackups: %v", pruneErr)
	}
	list, err := ListBackups(backupsDir)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(list) != 14 {
		t.Fatalf("len(list) after prune = %d, want 14", len(list))
	}
}

func TestStartDailyBackupLoop(t *testing.T) {
	dataDir := t.TempDir()
	sqlDB, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sqlDB.Close()

	ctx, cancel := context.WithCancel(context.Background())
	StartDailyBackupLoop(ctx, sqlDB, dataDir)
	cancel()

	list, err := ListBackups(filepath.Join(dataDir, "backups"))
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 startup backup, got %d", len(list))
	}
	if intErr := VerifyIntegrity(context.Background(), list[0].Path); intErr != nil {
		t.Fatalf("VerifyIntegrity: %v", intErr)
	}
}
