package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

func TestArchiveVerifyCommand(t *testing.T) {
	dir := t.TempDir()
	sqlDB, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err = sqlDB.Exec(`INSERT INTO company (id, name, business_id, vat_period, created_at) VALUES (1, 'CLI Oy', '1234567-8', 'monthly', '2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := reports.WriteYearArchive(t.Context(), sqlDB, files.NewStore(dir), &buf, 2026, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "archive.zip")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := runArchiveVerify(args, &out, &errOut)
		return code, out.String() + errOut.String()
	}
	if code, out := run("-checksum", res.Manifest.ArchiveChecksum, path); code != 0 || !strings.Contains(out, "Result: OK") {
		t.Fatalf("valid archive: %d %s", code, out)
	}
	if code, out := run("-checksum", strings.Repeat("0", 64), path); code != 1 || !strings.Contains(out, "stored_checksum_mismatch") {
		t.Fatalf("checksum mismatch: %d %s", code, out)
	}
	if code, out := run("-json", path); code != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("json: %d %s", code, out)
	}
	if err := os.WriteFile(path, buf.Bytes()[:buf.Len()/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := run(path); code != 1 || !strings.Contains(out, "FAILED") {
		t.Fatalf("damaged archive: %d %s", code, out)
	}
	if code, _ := run(); code != 2 {
		t.Fatal("missing argument accepted")
	}
}
