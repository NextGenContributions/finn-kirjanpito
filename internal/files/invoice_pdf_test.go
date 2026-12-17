package files_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files/pdftest"
)

func TestExtractPDFTextLayer(t *testing.T) {
	lines := []string{"Toimittaja Oy", "Eräpäivä\t15.02.2026", "Yhteensä\t1 240,00 €"}
	for name, opts := range map[string]pdftest.Options{
		"plain":     {},
		"flate":     {Compress: true},
		"tounicode": {Compress: true, CID: true, ToUnicode: true},
	} {
		t.Run(name, func(t *testing.T) {
			got := files.ExtractPDFText(pdftest.TextPDF(opts, lines...))
			if got.Status != files.PDFTextOK || got.Pages != 1 || len(got.Lines) != 3 {
				t.Fatalf("extract: %+v", got)
			}
			want := []string{"Toimittaja Oy", "Eräpäivä 15.02.2026", "Yhteensä 1 240,00 €"}
			for i, l := range got.Lines {
				if l.Text != want[i] || l.Location() != "p1:l"+string(rune('1'+i)) {
					t.Fatalf("line %d: %q at %s", i, l.Text, l.Location())
				}
			}
		})
	}
}

func TestExtractPDFTextFallsBackVisibly(t *testing.T) {
	scanned := files.ExtractPDFText(pdftest.ScannedPDF())
	if scanned.Status != files.PDFNoTextLayer || scanned.Images != 1 || len(scanned.Lines) != 0 {
		t.Fatalf("scanned: %+v", scanned)
	}
	glyphs := files.ExtractPDFText(pdftest.TextPDF(pdftest.Options{CID: true}, "Supplier Oy", "Total 10,00"))
	if glyphs.Status != files.PDFUnreadable || len(glyphs.Lines) != 0 {
		t.Fatalf("identity font without ToUnicode: %+v", glyphs)
	}
	for _, data := range [][]byte{[]byte("not a pdf"), []byte("%PDF-1.4\ngarbage"), {}} {
		if got := files.ExtractPDFText(data); got.Status != files.PDFUnreadable {
			t.Fatalf("corrupt %q: %+v", data, got)
		}
	}
	enc := bytes.Replace(pdftest.TextPDF(pdftest.Options{}, "Supplier Oy", "Total 10,00 EUR"), []byte("/Root 1 0 R"), []byte("/Root 1 0 R /Encrypt 6 0 R"), 1)
	if got := files.ExtractPDFText(enc); got.Status != files.PDFEncrypted {
		t.Fatalf("encrypted: %+v", got)
	}
	// A truncated file must not panic and must not invent text.
	full := pdftest.TextPDF(pdftest.Options{Compress: true}, "Supplier Oy", "Total 10,00 EUR")
	for i := 0; i < len(full); i += 37 {
		got := files.ExtractPDFText(full[:i])
		if got.Status == files.PDFTextOK && !strings.Contains(got.Text(), "Supplier") {
			t.Fatalf("truncated at %d invented text: %q", i, got.Text())
		}
	}
}
