package files

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

// Text-layer outcomes of ExtractPDFText. Only PDFTextOK carries lines; every
// other outcome means the user must enter the purchase by hand (no OCR).
const (
	PDFTextOK      = "text"
	PDFNoTextLayer = "no_text"
	PDFEncrypted   = "encrypted"
	PDFUnreadable  = "unreadable"
)

const (
	pdfMaxStream   = 8 << 20
	pdfMaxDecoded  = 32 << 20
	pdfMaxDepth    = 6
	pdfMaxForms    = 500
	pdfMinTextRune = 12
)

// PDFLine is one reconstructed line of the text layer with its location.
type PDFLine struct {
	Page int
	Line int
	Text string
}

// PDFText is the conservative, deterministic result of reading a PDF's text layer.
type PDFText struct {
	Status string
	Pages  int
	Images int
	Lines  []PDFLine
}

// Location renders the source location of a line, e.g. "p1:l4".
func (l PDFLine) Location() string {
	return "p" + strconv.Itoa(l.Page) + ":l" + strconv.Itoa(l.Line)
}

// ExtractPDFText reads the embedded text layer of a PDF without OCR, network
// access or external tools. Image-only (scanned) documents report
// PDFNoTextLayer; text whose font encoding cannot be decoded reports
// PDFUnreadable rather than guessing.
func ExtractPDFText(data []byte) (out PDFText) {
	defer func() {
		// Hostile or malformed input must never take the request down.
		if recover() != nil {
			out = PDFText{Status: PDFUnreadable}
		}
	}()
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	if !bytes.Contains(head, []byte("%PDF-")) {
		return PDFText{Status: PDFUnreadable}
	}
	d := &pdfDoc{data: data, objs: map[int]*pdfObject{}}
	d.scanObjects()
	if len(d.objs) == 0 {
		return PDFText{Status: PDFUnreadable}
	}
	for _, o := range d.objs {
		if dict, ok := o.value.(pdfDict); ok && dict.name("Subtype") == "Image" {
			d.images++
		}
	}
	if d.encrypted() {
		return PDFText{Status: PDFEncrypted, Images: d.images}
	}
	pages := d.pages()
	var runs [][]pdfRun
	if len(pages) > 0 {
		for _, p := range pages {
			runs = append(runs, d.pageRuns(p))
		}
	} else {
		// No usable page tree: fall back to every content-like stream in file order.
		var all []pdfRun
		for _, num := range d.order {
			o := d.objs[num]
			dict, _ := o.value.(pdfDict)
			if !o.isStream || dict.name("Subtype") == "Image" || dict.name("Type") == "XObject" || dict.name("Type") == "ObjStm" {
				continue
			}
			all = append(all, d.contentRuns(d.decode(o), nil, 0)...)
		}
		runs = append(runs, all)
	}
	out = PDFText{Status: PDFTextOK, Pages: len(runs), Images: d.images}
	var good, bad int
	for i, pageRuns := range runs {
		for n, text := range layoutLines(pageRuns) {
			for _, r := range text {
				switch {
				case r == unicode.ReplacementChar || (unicode.IsControl(r) && r != '\t'):
					bad++
				case unicode.IsLetter(r) || unicode.IsDigit(r):
					good++
				}
			}
			out.Lines = append(out.Lines, PDFLine{Page: i + 1, Line: n + 1, Text: text})
		}
	}
	switch {
	case good+bad == 0 && d.undecodable == 0:
		return PDFText{Status: PDFNoTextLayer, Pages: len(runs), Images: d.images}
	case good < pdfMinTextRune || bad*4 > good || d.undecodable > good:
		return PDFText{Status: PDFUnreadable, Pages: len(runs), Images: d.images}
	}
	return out
}

// Text joins the extracted lines.
func (t PDFText) Text() string {
	var b strings.Builder
	for _, l := range t.Lines {
		b.WriteString(l.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

type pdfName string

type pdfRef int

type pdfDict map[string]any

func (d pdfDict) name(key string) string {
	if n, ok := d[key].(pdfName); ok {
		return string(n)
	}
	return ""
}

type pdfObject struct {
	value    any
	isStream bool
	raw      []byte
	decoded  []byte
	done     bool
}

type pdfDoc struct {
	data        []byte
	objs        map[int]*pdfObject
	order       []int
	images      int
	decodedSize int
	undecodable int
	forms       int
	fonts       map[int]*pdfFont
}

var pdfObjHeader = regexp.MustCompile(`(\d+)\s+(\d+)\s+obj\b`)

func (d *pdfDoc) scanObjects() {
	pos := 0
	for pos < len(d.data) {
		loc := pdfObjHeader.FindSubmatchIndex(d.data[pos:])
		if loc == nil {
			break
		}
		start := pos + loc[1]
		num, err := strconv.Atoi(string(d.data[pos+loc[2] : pos+loc[3]]))
		if err != nil || (pos+loc[0] > 0 && !pdfDelimOrSpace(d.data[pos+loc[0]-1])) {
			pos = start
			continue
		}
		lx := &pdfLexer{b: d.data, i: start}
		value := lx.value(0)
		obj := &pdfObject{value: value}
		end := lx.i
		if dict, ok := value.(pdfDict); ok {
			save := lx.i
			if tok := lx.next(); tok.kind == tokKeyword && tok.s == "stream" {
				s := lx.i
				if s < len(d.data) && d.data[s] == '\r' {
					s++
				}
				if s < len(d.data) && d.data[s] == '\n' {
					s++
				}
				e := -1
				if n, ok := dict["Length"].(float64); ok && n >= 0 && s+int(n) <= len(d.data) {
					after := bytes.TrimLeft(d.data[s+int(n):min(len(d.data), s+int(n)+32)], " \r\n\t\f\x00")
					if bytes.HasPrefix(after, []byte("endstream")) {
						e = s + int(n)
					}
				}
				if e < 0 {
					k := bytes.Index(d.data[s:], []byte("endstream"))
					if k < 0 {
						break
					}
					e = s + k
					for e > s && (d.data[e-1] == '\n' || d.data[e-1] == '\r') {
						e--
					}
				}
				obj.isStream, obj.raw = true, d.data[s:e]
				end = e + len("endstream")
			} else {
				lx.i = save
			}
		}
		if _, seen := d.objs[num]; !seen {
			d.order = append(d.order, num)
		}
		d.objs[num] = obj
		pos = max(end, start)
	}
	// Objects compressed into object streams (PDF 1.5+).
	for _, num := range append([]int(nil), d.order...) {
		o := d.objs[num]
		dict, _ := o.value.(pdfDict)
		if !o.isStream || dict.name("Type") != "ObjStm" {
			continue
		}
		data := d.decode(o)
		n, _ := dict["N"].(float64)
		first, _ := dict["First"].(float64)
		if n <= 0 || n > 100000 || int(first) > len(data) {
			continue
		}
		lx := &pdfLexer{b: data[:int(first)]}
		type entry struct{ num, off int }
		var entries []entry
		for range int(n) {
			a, b := lx.next(), lx.next()
			if a.kind != tokNumber || b.kind != tokNumber {
				break
			}
			entries = append(entries, entry{int(a.n), int(b.n)})
		}
		for _, e := range entries {
			if _, exists := d.objs[e.num]; exists || int(first)+e.off >= len(data) {
				continue
			}
			vlx := &pdfLexer{b: data, i: int(first) + e.off}
			d.objs[e.num] = &pdfObject{value: vlx.value(0)}
			d.order = append(d.order, e.num)
		}
	}
}

func (d *pdfDoc) encrypted() bool {
	for _, o := range d.objs {
		if dict, ok := o.value.(pdfDict); ok && dict.name("Type") == "XRef" {
			if _, ok := dict["Encrypt"]; ok {
				return true
			}
		}
	}
	idx := bytes.LastIndex(d.data, []byte("trailer"))
	if idx < 0 {
		return false
	}
	lx := &pdfLexer{b: d.data, i: idx + len("trailer")}
	if dict, ok := lx.value(0).(pdfDict); ok {
		_, enc := dict["Encrypt"]
		return enc
	}
	return false
}

func (d *pdfDoc) resolve(v any) any {
	for range 8 {
		ref, ok := v.(pdfRef)
		if !ok {
			return v
		}
		o := d.objs[int(ref)]
		if o == nil {
			return nil
		}
		v = o.value
	}
	return v
}

func (d *pdfDoc) dict(v any) pdfDict {
	dict, _ := d.resolve(v).(pdfDict)
	return dict
}

func (d *pdfDoc) decode(o *pdfObject) []byte {
	if o.done {
		return o.decoded
	}
	o.done = true
	dict, _ := o.value.(pdfDict)
	var filters []string
	switch f := d.resolve(dict["Filter"]).(type) {
	case pdfName:
		filters = []string{string(f)}
	case []any:
		for _, x := range f {
			if n, ok := d.resolve(x).(pdfName); ok {
				filters = append(filters, string(n))
			}
		}
	}
	data := o.raw
	for _, f := range filters {
		if f != "FlateDecode" && f != "Fl" {
			return nil
		}
		budget := min(pdfMaxStream, pdfMaxDecoded-d.decodedSize)
		if budget <= 0 {
			return nil
		}
		var out []byte
		if zr, err := zlib.NewReader(bytes.NewReader(data)); err == nil {
			out, _ = io.ReadAll(io.LimitReader(zr, int64(budget)))
		} else {
			out, _ = io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(data)), int64(budget)))
		}
		data = out
	}
	d.decodedSize += len(data)
	o.decoded = data
	return data
}

type pdfPage struct {
	dict      pdfDict
	resources pdfDict
}

func (d *pdfDoc) pages() []pdfPage {
	var root pdfDict
	for _, num := range d.order {
		if dict, ok := d.objs[num].value.(pdfDict); ok && dict.name("Type") == "Catalog" {
			root = dict
		}
	}
	var out []pdfPage
	seen := map[int]bool{}
	var walk func(v any, inherited pdfDict, depth int)
	walk = func(v any, inherited pdfDict, depth int) {
		if ref, ok := v.(pdfRef); ok {
			if seen[int(ref)] {
				return
			}
			seen[int(ref)] = true
		}
		node := d.dict(v)
		if node == nil || depth > 32 || len(out) > 2000 {
			return
		}
		res := inherited
		if r := d.dict(node["Resources"]); r != nil {
			res = r
		}
		if node.name("Type") == "Page" || (node["Kids"] == nil && node["Contents"] != nil) {
			out = append(out, pdfPage{dict: node, resources: res})
			return
		}
		if kids, ok := d.resolve(node["Kids"]).([]any); ok {
			for _, k := range kids {
				walk(k, res, depth+1)
			}
		}
	}
	if root != nil {
		walk(root["Pages"], nil, 0)
	}
	if len(out) == 0 {
		for _, num := range d.order {
			if dict, ok := d.objs[num].value.(pdfDict); ok && dict.name("Type") == "Page" {
				out = append(out, pdfPage{dict: dict, resources: d.dict(dict["Resources"])})
			}
		}
	}
	return out
}

func (d *pdfDoc) pageRuns(p pdfPage) []pdfRun {
	var content []byte
	switch c := d.resolve(p.dict["Contents"]).(type) {
	case []any:
		for _, part := range c {
			if ref, ok := part.(pdfRef); ok && d.objs[int(ref)] != nil {
				content = append(content, d.decode(d.objs[int(ref)])...)
				content = append(content, '\n')
			}
		}
	case pdfDict:
		if ref, ok := p.dict["Contents"].(pdfRef); ok {
			content = d.decode(d.objs[int(ref)])
		}
	}
	return d.contentRuns(content, p.resources, 0)
}

// pdfFont decodes string bytes to Unicode for one font resource.
type pdfFont struct {
	widths   []int
	single   map[uint32]string
	ranges   []pdfRange
	identity bool
}

type pdfRange struct {
	lo, hi uint32
	width  int
	base   []rune
	list   []string
}

func (d *pdfDoc) font(v any) *pdfFont {
	ref, isRef := v.(pdfRef)
	if isRef {
		if f, ok := d.fonts[int(ref)]; ok {
			return f
		}
	}
	f := &pdfFont{}
	dict := d.dict(v)
	if dict != nil {
		if enc := dict.name("Encoding"); enc == "Identity-H" || enc == "Identity-V" {
			f.identity = true
		}
		if tu, ok := dict["ToUnicode"].(pdfRef); ok && d.objs[int(tu)] != nil {
			f.parseCMap(d.decode(d.objs[int(tu)]))
		}
	}
	if isRef {
		if d.fonts == nil {
			d.fonts = map[int]*pdfFont{}
		}
		d.fonts[int(ref)] = f
	}
	return f
}

func pdfCode(b []byte) uint32 {
	var c uint32
	for _, x := range b {
		c = c<<8 | uint32(x)
	}
	return c
}

func utf16BE(b []byte) []rune {
	var u []uint16
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return utf16.Decode(u)
}

func (f *pdfFont) parseCMap(data []byte) {
	f.single = map[uint32]string{}
	lx := &pdfLexer{b: data}
	widthSet := map[int]bool{}
	var operands []pdfToken
	for {
		tok := lx.next()
		if tok.kind == tokEOF {
			break
		}
		if tok.kind != tokKeyword {
			operands = append(operands, tok)
			if len(operands) > 4096 {
				operands = operands[1:]
			}
			continue
		}
		switch tok.s {
		case "endcodespacerange":
			for i := 0; i+1 < len(operands); i += 2 {
				if operands[i].kind == tokString {
					widthSet[len(operands[i].b)] = true
				}
			}
		case "endbfchar":
			for i := 0; i+1 < len(operands); i += 2 {
				if operands[i].kind == tokString && operands[i+1].kind == tokString {
					widthSet[len(operands[i].b)] = true
					f.single[uint32(len(operands[i].b))<<24|pdfCode(operands[i].b)] = string(utf16BE(operands[i+1].b))
				}
			}
		case "endbfrange":
			for i := 0; i+2 < len(operands); {
				lo, hi, dst := operands[i], operands[i+1], operands[i+2]
				if lo.kind != tokString || hi.kind != tokString {
					i++
					continue
				}
				r := pdfRange{lo: pdfCode(lo.b), hi: pdfCode(hi.b), width: len(lo.b)}
				widthSet[len(lo.b)] = true
				switch dst.kind {
				case tokString:
					r.base = utf16BE(dst.b)
					i += 3
				case tokArrayStart:
					j := i + 3
					for ; j < len(operands) && operands[j].kind != tokArrayEnd; j++ {
						r.list = append(r.list, string(utf16BE(operands[j].b)))
					}
					i = j + 1
				default:
					i += 3
					continue
				}
				if r.hi >= r.lo && r.hi-r.lo < 1<<16 {
					f.ranges = append(f.ranges, r)
				}
			}
		}
		operands = operands[:0]
	}
	for w := range widthSet {
		if w >= 1 && w <= 4 {
			f.widths = append(f.widths, w)
		}
	}
	sort.Ints(f.widths)
}

func (f *pdfFont) lookup(code uint32, width int) (string, bool) {
	if s, ok := f.single[uint32(width)<<24|code]; ok {
		return s, true
	}
	for _, r := range f.ranges {
		if r.width != width || code < r.lo || code > r.hi {
			continue
		}
		off := code - r.lo
		if r.list != nil {
			if int(off) < len(r.list) {
				return r.list[off], true
			}
			return "", false
		}
		if len(r.base) == 0 {
			return "", false
		}
		out := append([]rune(nil), r.base...)
		out[len(out)-1] += rune(off)
		return string(out), true
	}
	return "", false
}

// decode returns the Unicode text and the number of undecodable codes.
func (f *pdfFont) decode(b []byte) (string, int) {
	if f == nil || (f.single == nil && !f.identity) {
		if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
			return string(utf16BE(b[2:])), 0
		}
		var s strings.Builder
		for _, c := range b {
			s.WriteRune(winAnsi(c))
		}
		return s.String(), 0
	}
	if f.single == nil {
		// Identity-encoded CID font without a ToUnicode map: glyph IDs, not text.
		return "", max(1, len(b)/2)
	}
	widths := f.widths
	if len(widths) == 0 {
		widths = []int{1}
	}
	var s strings.Builder
	bad := 0
	for i := 0; i < len(b); {
		matched := false
		for _, w := range widths {
			if i+w > len(b) {
				continue
			}
			if text, ok := f.lookup(pdfCode(b[i:i+w]), w); ok {
				s.WriteString(text)
				i += w
				matched = true
				break
			}
		}
		if !matched {
			bad++
			i += widths[0]
		}
	}
	return s.String(), bad
}

var winAnsiHigh = [32]rune{
	'€', 0, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0, 'Ž', 0,
	0, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0, 'ž', 'Ÿ',
}

func winAnsi(c byte) rune {
	switch {
	case c >= 0x80 && c < 0xA0:
		if r := winAnsiHigh[c-0x80]; r != 0 {
			return r
		}
		return ' '
	case c == 0xA0:
		return ' '
	case c < 0x20 && c != '\t':
		return ' '
	}
	return rune(c)
}

// pdfRun is one positioned piece of shown text.
type pdfRun struct {
	x, y, size, end float64
	seq             int
	text            string
}

type pdfMatrix [6]float64

var pdfIdentity = pdfMatrix{1, 0, 0, 1, 0, 0}

func (m pdfMatrix) mul(n pdfMatrix) pdfMatrix {
	return pdfMatrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func pdfNumbers(ops []pdfToken, n int) ([]float64, bool) {
	if len(ops) < n {
		return nil, false
	}
	out := make([]float64, n)
	for i, t := range ops[len(ops)-n:] {
		if t.kind != tokNumber {
			return nil, false
		}
		out[i] = t.n
	}
	return out, true
}

func (d *pdfDoc) contentRuns(content []byte, res pdfDict, depth int) []pdfRun {
	if len(content) == 0 || depth > pdfMaxDepth {
		return nil
	}
	fontsDict := d.dict(res["Font"])
	xobjects := d.dict(res["XObject"])
	var runs []pdfRun
	ctm := pdfIdentity
	var stack []pdfMatrix
	tm, lm := pdfIdentity, pdfIdentity
	var font *pdfFont
	size, leading := 10.0, 0.0
	var ops []pdfToken
	lx := &pdfLexer{b: content}
	show := func(text string) {
		if text == "" {
			return
		}
		m := tm.mul(ctm)
		scale := math.Hypot(m[0], m[1])
		if scale == 0 {
			scale = 1
		}
		eff := size * scale
		if eff <= 0 {
			eff = 10
		}
		w := float64(len([]rune(text))) * size * 0.5
		runs = append(runs, pdfRun{x: m[4], y: m[5], size: eff, end: m[4] + w*scale, seq: len(runs), text: text})
		tm = pdfMatrix{1, 0, 0, 1, w, 0}.mul(tm)
	}
	decode := func(b []byte) string {
		s, bad := font.decode(b)
		d.undecodable += bad
		return s
	}
	for steps := 0; steps < 2_000_000; steps++ {
		tok := lx.next()
		if tok.kind == tokEOF {
			break
		}
		if tok.kind == tokArrayStart {
			ops = append(ops, pdfToken{kind: tokArray, arr: lx.array()})
			continue
		}
		if tok.kind != tokKeyword {
			ops = append(ops, tok)
			if len(ops) > 64 {
				ops = ops[len(ops)-64:]
			}
			continue
		}
		switch tok.s {
		case "q":
			if len(stack) < 64 {
				stack = append(stack, ctm)
			}
		case "Q":
			if n := len(stack); n > 0 {
				ctm, stack = stack[n-1], stack[:n-1]
			}
		case "cm":
			if v, ok := pdfNumbers(ops, 6); ok {
				ctm = pdfMatrix(v).mul(ctm)
			}
		case "BT":
			tm, lm = pdfIdentity, pdfIdentity
		case "Tf":
			if len(ops) >= 2 && ops[len(ops)-2].kind == tokName && ops[len(ops)-1].kind == tokNumber {
				size = ops[len(ops)-1].n
				if fontsDict != nil {
					font = d.font(fontsDict[ops[len(ops)-2].s])
				}
			}
		case "TL":
			if v, ok := pdfNumbers(ops, 1); ok {
				leading = v[0]
			}
		case "Td", "TD":
			if v, ok := pdfNumbers(ops, 2); ok {
				lm = pdfMatrix{1, 0, 0, 1, v[0], v[1]}.mul(lm)
				tm = lm
				if tok.s == "TD" {
					leading = -v[1]
				}
			}
		case "Tm":
			if v, ok := pdfNumbers(ops, 6); ok {
				tm, lm = pdfMatrix(v), pdfMatrix(v)
			}
		case "T*":
			lm = pdfMatrix{1, 0, 0, 1, 0, -leading}.mul(lm)
			tm = lm
		case "Tj", "'", "\"":
			if tok.s != "Tj" {
				lm = pdfMatrix{1, 0, 0, 1, 0, -leading}.mul(lm)
				tm = lm
			}
			if len(ops) > 0 && ops[len(ops)-1].kind == tokString {
				show(decode(ops[len(ops)-1].b))
			}
		case "TJ":
			if len(ops) > 0 && ops[len(ops)-1].kind == tokArray {
				var b strings.Builder
				for _, el := range ops[len(ops)-1].arr {
					switch el.kind {
					case tokString:
						b.WriteString(decode(el.b))
					case tokNumber:
						if el.n < -180 && !strings.HasSuffix(b.String(), " ") {
							b.WriteByte(' ')
						}
					}
				}
				show(b.String())
			}
		case "Do":
			if len(ops) > 0 && ops[len(ops)-1].kind == tokName && xobjects != nil {
				if ref, ok := xobjects[ops[len(ops)-1].s].(pdfRef); ok {
					if o := d.objs[int(ref)]; o != nil && o.isStream {
						if dict, _ := o.value.(pdfDict); dict.name("Subtype") == "Form" && d.forms < pdfMaxForms {
							d.forms++
							sub := d.dict(dict["Resources"])
							if sub == nil {
								sub = res
							}
							formRuns := d.contentRuns(d.decode(o), sub, depth+1)
							for _, r := range formRuns {
								r.x, r.y = r.x*ctm[0]+r.y*ctm[2]+ctm[4], r.x*ctm[1]+r.y*ctm[3]+ctm[5]
								r.seq = len(runs)
								runs = append(runs, r)
							}
						}
					}
				}
			}
		case "BI":
			if k := bytes.Index(content[lx.i:], []byte("EI")); k >= 0 {
				lx.i += k + 2
				d.images++
			} else {
				lx.i = len(content)
			}
		}
		ops = ops[:0]
	}
	return runs
}

// layoutLines groups runs into visual lines (top to bottom, left to right).
func layoutLines(runs []pdfRun) []string {
	if len(runs) == 0 {
		return nil
	}
	sorted := append([]pdfRun(nil), runs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		tol := math.Max(2, math.Min(a.size, b.size)*0.4)
		if math.Abs(a.y-b.y) > tol {
			return a.y > b.y
		}
		return a.seq < b.seq
	})
	type line struct {
		y    float64
		runs []pdfRun
	}
	var lines []line
	for _, r := range sorted {
		n := len(lines)
		if n > 0 && math.Abs(lines[n-1].y-r.y) <= math.Max(2, r.size*0.4) {
			lines[n-1].runs = append(lines[n-1].runs, r)
			continue
		}
		lines = append(lines, line{y: r.y, runs: []pdfRun{r}})
	}
	var out []string
	for _, l := range lines {
		sort.SliceStable(l.runs, func(i, j int) bool {
			if math.Abs(l.runs[i].x-l.runs[j].x) < 0.5 {
				return l.runs[i].seq < l.runs[j].seq
			}
			return l.runs[i].x < l.runs[j].x
		})
		var b strings.Builder
		prevEnd := math.Inf(-1)
		for _, r := range l.runs {
			if b.Len() > 0 && r.x > prevEnd+r.size*0.15 {
				b.WriteByte(' ')
			}
			b.WriteString(r.text)
			prevEnd = math.Max(prevEnd, r.end)
		}
		text := strings.Join(strings.Fields(b.String()), " ")
		if text != "" {
			out = append(out, text)
		}
	}
	return out
}

// Lexer for PDF objects and content streams.

type pdfTokKind int

const (
	tokEOF pdfTokKind = iota
	tokNumber
	tokName
	tokString
	tokKeyword
	tokArrayStart
	tokArrayEnd
	tokDictStart
	tokDictEnd
	tokArray
)

type pdfToken struct {
	kind pdfTokKind
	n    float64
	s    string
	b    []byte
	arr  []pdfToken
}

type pdfLexer struct {
	b []byte
	i int
}

func pdfSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == 0
}

func pdfDelim(c byte) bool {
	return strings.IndexByte("()<>[]{}/%", c) >= 0
}

func pdfDelimOrSpace(c byte) bool { return pdfSpace(c) || pdfDelim(c) }

func (lx *pdfLexer) next() pdfToken {
	for lx.i < len(lx.b) {
		c := lx.b[lx.i]
		if pdfSpace(c) {
			lx.i++
			continue
		}
		if c == '%' {
			for lx.i < len(lx.b) && lx.b[lx.i] != '\n' && lx.b[lx.i] != '\r' {
				lx.i++
			}
			continue
		}
		break
	}
	if lx.i >= len(lx.b) {
		return pdfToken{kind: tokEOF}
	}
	c := lx.b[lx.i]
	switch c {
	case '[':
		lx.i++
		return pdfToken{kind: tokArrayStart}
	case ']':
		lx.i++
		return pdfToken{kind: tokArrayEnd}
	case '<':
		if lx.i+1 < len(lx.b) && lx.b[lx.i+1] == '<' {
			lx.i += 2
			return pdfToken{kind: tokDictStart}
		}
		return lx.hexString()
	case '>':
		lx.i++
		if lx.i < len(lx.b) && lx.b[lx.i] == '>' {
			lx.i++
		}
		return pdfToken{kind: tokDictEnd}
	case '(':
		return lx.literal()
	case '/':
		lx.i++
		start := lx.i
		for lx.i < len(lx.b) && !pdfDelimOrSpace(lx.b[lx.i]) {
			lx.i++
		}
		return pdfToken{kind: tokName, s: pdfNameDecode(lx.b[start:lx.i])}
	case '{', '}', ')':
		lx.i++
		return lx.next()
	}
	start := lx.i
	for lx.i < len(lx.b) && !pdfDelimOrSpace(lx.b[lx.i]) {
		lx.i++
	}
	word := string(lx.b[start:lx.i])
	if n, err := strconv.ParseFloat(word, 64); err == nil && (word[0] == '-' || word[0] == '+' || word[0] == '.' || (word[0] >= '0' && word[0] <= '9')) {
		return pdfToken{kind: tokNumber, n: n, s: word}
	}
	return pdfToken{kind: tokKeyword, s: word}
}

func pdfNameDecode(b []byte) string {
	if !bytes.ContainsRune(b, '#') {
		return string(b)
	}
	var out []byte
	for i := 0; i < len(b); i++ {
		if b[i] == '#' && i+2 < len(b) {
			if v, err := strconv.ParseUint(string(b[i+1:i+3]), 16, 8); err == nil {
				out = append(out, byte(v))
				i += 2
				continue
			}
		}
		out = append(out, b[i])
	}
	return string(out)
}

func (lx *pdfLexer) hexString() pdfToken {
	lx.i++
	var digits []byte
	for lx.i < len(lx.b) && lx.b[lx.i] != '>' {
		c := lx.b[lx.i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			digits = append(digits, c)
		}
		lx.i++
	}
	lx.i++
	if len(digits)%2 == 1 {
		digits = append(digits, '0')
	}
	out := make([]byte, len(digits)/2)
	for i := range out {
		v, _ := strconv.ParseUint(string(digits[2*i:2*i+2]), 16, 8)
		out[i] = byte(v)
	}
	return pdfToken{kind: tokString, b: out}
}

func (lx *pdfLexer) literal() pdfToken {
	lx.i++
	depth := 1
	var out []byte
	for lx.i < len(lx.b) {
		c := lx.b[lx.i]
		lx.i++
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return pdfToken{kind: tokString, b: out}
			}
		case '\\':
			if lx.i >= len(lx.b) {
				continue
			}
			e := lx.b[lx.i]
			lx.i++
			switch e {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '\r':
				if lx.i < len(lx.b) && lx.b[lx.i] == '\n' {
					lx.i++
				}
			case '\n':
			default:
				if e >= '0' && e <= '7' {
					v := int(e - '0')
					for k := 0; k < 2 && lx.i < len(lx.b) && lx.b[lx.i] >= '0' && lx.b[lx.i] <= '7'; k++ {
						v = v*8 + int(lx.b[lx.i]-'0')
						lx.i++
					}
					out = append(out, byte(v))
				} else {
					out = append(out, e)
				}
			}
			continue
		}
		out = append(out, c)
	}
	return pdfToken{kind: tokString, b: out}
}

// array reads tokens up to the matching ']' (content streams only need flat arrays).
func (lx *pdfLexer) array() []pdfToken {
	var out []pdfToken
	for len(out) < 100000 {
		t := lx.next()
		switch t.kind {
		case tokEOF, tokArrayEnd:
			return out
		case tokArrayStart:
			out = append(out, pdfToken{kind: tokArray, arr: lx.array()})
		default:
			out = append(out, t)
		}
	}
	return out
}

// value parses one PDF object value (dictionary, array, reference or scalar).
func (lx *pdfLexer) value(depth int) any {
	if depth > 64 {
		return nil
	}
	t := lx.next()
	switch t.kind {
	case tokDictStart:
		dict := pdfDict{}
		for len(dict) < 10000 {
			k := lx.next()
			if k.kind == tokDictEnd || k.kind == tokEOF {
				break
			}
			if k.kind != tokName {
				continue
			}
			dict[k.s] = lx.value(depth + 1)
		}
		return dict
	case tokArrayStart:
		var arr []any
		for len(arr) < 100000 {
			save := lx.i
			k := lx.next()
			if k.kind == tokArrayEnd || k.kind == tokEOF {
				break
			}
			lx.i = save
			arr = append(arr, lx.value(depth+1))
		}
		if arr == nil {
			arr = []any{}
		}
		return arr
	case tokNumber:
		save := lx.i
		g := lx.next()
		if g.kind == tokNumber {
			if r := lx.next(); r.kind == tokKeyword && r.s == "R" && t.n == math.Trunc(t.n) {
				return pdfRef(int(t.n))
			}
		}
		lx.i = save
		return t.n
	case tokName:
		return pdfName(t.s)
	case tokString:
		return t.b
	case tokKeyword:
		switch t.s {
		case "true":
			return true
		case "false":
			return false
		}
	}
	return nil
}
