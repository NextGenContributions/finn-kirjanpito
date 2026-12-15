package files

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreSaveAndValidate(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	// Minimal valid PNG header + payload.
	pngPayload := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte("A"), 64)...)
	meta, err := store.Save(bytes.NewReader(pngPayload), "../../weird/receipt.png", 2026, MaxFileSize)
	if err != nil {
		t.Fatalf("Save valid PNG: %v", err)
	}
	if meta.Filename != "receipt.png" {
		t.Fatalf("Filename = %q, want receipt.png", meta.Filename)
	}
	if meta.MIME != "image/png" {
		t.Fatalf("MIME = %q, want image/png", meta.MIME)
	}
	if !strings.HasPrefix(meta.RelPath, "2026/") || !strings.HasSuffix(meta.RelPath, ".png") {
		t.Fatalf("unexpected RelPath: %q", meta.RelPath)
	}
	expectedOnDisk := filepath.Join(dir, "files", filepath.FromSlash(meta.RelPath))
	if _, statErr := os.Stat(expectedOnDisk); statErr != nil {
		t.Fatalf("stored file missing on disk: %v", statErr)
	}

	// Valid PDF.
	pdfPayload := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n")
	pdfMeta, err := store.Save(bytes.NewReader(pdfPayload), "invoice.PDF", 2026, MaxFileSize)
	if err != nil {
		t.Fatalf("Save valid PDF: %v", err)
	}
	if pdfMeta.MIME != "application/pdf" || !strings.HasSuffix(pdfMeta.RelPath, ".pdf") {
		t.Fatalf("unexpected PDF meta: %+v", pdfMeta)
	}

	// Reject HTML disguised as PNG (MIME sniff mismatch).
	htmlDisguised := []byte("<!DOCTYPE html><html><body><script>alert(1)</script></body></html>")
	if _, err := store.Save(bytes.NewReader(htmlDisguised), "fake.png", 2026, MaxFileSize); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("disguised HTML err = %v, want ErrUnsupportedType", err)
	}

	// Reject executable disguised as JPG.
	exeDisguised := append([]byte("MZ"), bytes.Repeat([]byte{0}, 64)...)
	if _, err := store.Save(bytes.NewReader(exeDisguised), "payload.jpg", 2026, MaxFileSize); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("disguised EXE err = %v, want ErrUnsupportedType", err)
	}

	// Reject unsupported extension even with valid PNG bytes.
	if _, err := store.Save(bytes.NewReader(pngPayload), "image.gif", 2026, MaxFileSize); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("unsupported ext err = %v, want ErrUnsupportedType", err)
	}

	// Reject oversize upload (> cap).
	big := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte("B"), 2048)...)
	if _, err := store.Save(bytes.NewReader(big), "big.png", 2026, 1024); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("oversize err = %v, want ErrFileTooLarge", err)
	}

	// Reject path traversal in ResolvePath.
	for _, bad := range []string{"../secret.db", "/etc/passwd", "2026/../../secret", ""} {
		if _, err := store.ResolvePath(bad); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ResolvePath(%q) err = %v, want ErrInvalidPath", bad, err)
		}
	}
}
