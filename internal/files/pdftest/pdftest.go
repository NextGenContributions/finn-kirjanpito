// Package pdftest builds small, valid PDF fixtures for text-layer tests.
package pdftest

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"sort"
	"strings"
)

// Options controls how TextPDF encodes the page content.
type Options struct {
	// Compress stores the content stream with FlateDecode.
	Compress bool
	// CID uses an Identity-H Type0 font with 2-byte codes; ToUnicode adds the CMap.
	CID       bool
	ToUnicode bool
}

// TextPDF returns a one-page PDF whose text layer holds lines top to bottom.
// A tab inside a line places the following text in a separate column run.
func TextPDF(opts Options, lines ...string) []byte {
	codes := map[rune]int{}
	var runes []rune
	for _, l := range lines {
		for _, r := range l {
			if _, ok := codes[r]; !ok && r != '\t' {
				codes[r] = len(runes) + 1
				runes = append(runes, r)
			}
		}
	}
	var content bytes.Buffer
	y := 800
	for _, l := range lines {
		for col, part := range strings.Split(l, "\t") {
			if part == "" {
				continue
			}
			fmt.Fprintf(&content, "BT /F1 10 Tf %d %d Td ", 50+col*250, y)
			if opts.CID {
				content.WriteByte('<')
				for _, r := range part {
					fmt.Fprintf(&content, "%04X", codes[r])
				}
				content.WriteString("> Tj ET\n")
			} else {
				fmt.Fprintf(&content, "(%s) Tj ET\n", winAnsi(part))
			}
		}
		y -= 14
	}
	font := `<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>`
	var extra []string
	if opts.CID {
		font = `<< /Type /Font /Subtype /Type0 /BaseFont /Arial /Encoding /Identity-H /DescendantFonts [7 0 R]`
		if opts.ToUnicode {
			font += ` /ToUnicode 8 0 R`
		}
		font += ` >>`
		extra = append(extra, `<< /Type /Font /Subtype /CIDFontType2 /BaseFont /Arial /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> >>`)
		var cmap bytes.Buffer
		cmap.WriteString("/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n1 begincodespacerange <0000> <FFFF> endcodespacerange\n")
		sorted := append([]rune(nil), runes...)
		sort.Slice(sorted, func(i, j int) bool { return codes[sorted[i]] < codes[sorted[j]] })
		fmt.Fprintf(&cmap, "%d beginbfchar\n", len(sorted))
		for _, r := range sorted {
			fmt.Fprintf(&cmap, "<%04X> <%04X>\n", codes[r], r)
		}
		cmap.WriteString("endbfchar\nendcmap CMapName currentdict /CMap defineresource pop end end\n")
		extra = append(extra, stream("", cmap.Bytes()))
	}
	filter, data := "", content.Bytes()
	if opts.Compress {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		_, _ = w.Write(data)
		_ = w.Close()
		filter, data = "/Filter /FlateDecode ", z.Bytes()
	}
	objs := []string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
		`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>`,
		stream(filter, data),
		font,
		`<< /Producer (pdftest) >>`,
	}
	return assemble(append(objs, extra...))
}

// ScannedPDF returns a one-page PDF that only paints an image (no text layer).
func ScannedPDF() []byte {
	img := bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x10, 0x4A}, 64)
	return assemble([]string{
		`<< /Type /Catalog /Pages 2 0 R >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
		`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /XObject << /Im1 5 0 R >> >> /Contents 4 0 R >>`,
		stream("", []byte("q 495 0 0 742 50 50 cm /Im1 Do Q\n")),
		stream("/Type /XObject /Subtype /Image /Width 8 /Height 8 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode ", img),
	})
}

func stream(dict string, data []byte) string {
	return fmt.Sprintf("<< %s/Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

func assemble(objs []string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

func winAnsi(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '(' || r == ')' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '€':
			b.WriteString(`\200`)
		case r < 0x80:
			b.WriteRune(r)
		case r <= 0xFF:
			fmt.Fprintf(&b, `\%03o`, r)
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}
