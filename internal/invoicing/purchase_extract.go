package invoicing

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// ImportExtractorVersion identifies the deterministic rules below; stored with each import.
const ImportExtractorVersion = 1

// WarnAIExtractionFailed reports that document processing was enabled but failed.
const WarnAIExtractionFailed = "ai_extraction_failed"

// ImportLowConfidence is the threshold below which a proposed value must be
// explicitly confirmed or corrected by the reviewer.
const ImportLowConfidence = 70

// Proposed purchase fields, in review order.
const (
	ImportSupplierName  = "supplier_name"
	ImportBusinessID    = "business_id"
	ImportInvoiceNumber = "invoice_number"
	ImportInvoiceDate   = "invoice_date"
	ImportDueDate       = "due_date"
	ImportCurrency      = "currency"
	ImportNetTotal      = "net_total"
	ImportVATTotal      = "vat_total"
	ImportGrossTotal    = "gross_total"
	ImportVATRate       = "vat_rate"
	ImportIBAN          = "iban"
	ImportReference     = "reference"
)

// ImportFieldNames lists every proposed field in review order.
var ImportFieldNames = []string{
	ImportSupplierName, ImportBusinessID, ImportInvoiceNumber, ImportInvoiceDate, ImportDueDate, ImportCurrency,
	ImportNetTotal, ImportVATTotal, ImportGrossTotal, ImportVATRate, ImportIBAN, ImportReference,
}

// importRequired must hold a value before the review can be saved.
var importRequired = []string{ImportSupplierName, ImportInvoiceDate, ImportGrossTotal, ImportCurrency}

// Extraction warnings (also i18n keys under purchases.import_warn_*).
const (
	WarnTotalsMismatch   = "totals_mismatch"
	WarnTotalsIncomplete = "totals_incomplete"
	WarnMultipleVATRates = "multiple_vat_rates"
	WarnVATRateMismatch  = "vat_rate_mismatch"
	WarnForeignCurrency  = "foreign_currency"
	WarnMixedCurrency    = "mixed_currency"
	WarnDueBeforeDate    = "due_before_invoice_date"
	WarnMultipleIBAN     = "multiple_iban"
	WarnAmbiguousDate    = "ambiguous_date"
)

// ImportProposal is one value proposed from the text layer with its source.
type ImportProposal struct {
	Value      string
	Confidence int
	Snippet    string
	Location   string
}

// ImportOwnCompany excludes the buyer's own details from supplier proposals.
type ImportOwnCompany struct {
	Name, BusinessID, IBAN string
}

// InvoiceExtraction is the deterministic reading of one original.
type InvoiceExtraction struct {
	TextStatus string
	Fields     map[string]ImportProposal
	Warnings   []string
}

type importLine struct {
	text, lower, loc string
}

func (l importLine) snippet() string { return clip(l.text, 200) }

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// labelRE matches any alternative as a whole word (Unicode-aware boundaries);
// group 1 ends where the value may start.
func labelRE(alts string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])((?:` + alts + `))(?:[^\p{L}\p{N}]|$)`)
}

var (
	reDueLabel     = labelRE(`eräpäivä|erääntymispäivä|erääntyy|maksettava\s+viimeistään|due\s*date|payment\s*due|date\s*due|due|förfallodag|förfallodatum|fällig\w*`)
	reDateLabelHi  = labelRE(`laskun\s*päivämäärä|laskun\s*päiväys|laskupäivä|laskutuspäivä|laskun\s*pvm|invoice\s*date|date\s*of\s*issue|issue\s*date|fakturadatum|rechnungsdatum`)
	reDateLabel    = labelRE(`päiväys|päivämäärä|pvm|issued(?:\s*on)?|date|datum`)
	reOtherDate    = labelRE(`toimituspäivä|toimitus|delivery\s*date|order\s*date|tilauspäivä|tilattu|period|jakso|ajanjakso|kausi|leveransdatum|printed|tulostettu`)
	reInvoiceNo    = labelRE(`laskun\s*numero|laskunumero|laskun\s*nro|lasku\s*nro|laskunro|lasku\s*n:o|invoice\s*(?:number|no\.?|nr\.?|num\.?|#|id)|fakturanummer|fakturanr\.?|faktura\s*nr\.?|rechnungsnummer|rechnung\s*nr\.?`)
	reInvoiceHead  = regexp.MustCompile(`(?i)^(?:lasku|invoice|faktura|rechnung|tax\s+invoice)\s*#?\s*:?\s*([A-Za-z0-9][\w\-/]*\d[\w\-/]*)\s*$`)
	reToken        = regexp.MustCompile(`^[\s:#.\-–]*([A-Za-z0-9][A-Za-z0-9\-/_.]*)`)
	reRefLabel     = labelRE(`viitenumero|viitenro|viite|reference\s*(?:number|no\.?)?|ref\.?\s*(?:no\.?|nr\.?)|referens(?:nummer)?|betalningsreferens|payment\s*reference|verwendungszweck`)
	reRefExclude   = labelRE(`teidän\s*viitteenne|teidän\s*viite|viitteenne|your\s*ref\w*|asiakkaan\s*viite|customer\s*ref\w*|meidän\s*viite|our\s*ref\w*|tilausviite|order\s*ref\w*|er\s*referens|vår\s*referens`)
	reRefValue     = regexp.MustCompile(`(?i)^[\s:#.\-–]*((?:RF\s*\d{2}(?:\s?[0-9A-Z]{1,4}){1,6})|(?:\d[\d ]{2,30}\d))`)
	reRFAnywhere   = regexp.MustCompile(`\bRF\d{2}(?:\s?[0-9A-Z]{1,4}){1,6}\b`)
	reIBAN         = regexp.MustCompile(`\b[A-Z]{2}\d{2}(?:\s?[A-Z0-9]{4}){2,7}(?:\s?[A-Z0-9]{1,3})?\b`)
	reBusinessID   = regexp.MustCompile(`(?:^|[^\d])(\d{7}-\d)(?:[^\d]|$)`)
	reVATNumberFI  = regexp.MustCompile(`(?i)(?:^|[^\p{L}\d])FI\s?(\d{8})(?:[^\d]|$)`)
	reBizLabel     = labelRE(`y-tunnus|ly-tunnus|y-tun|business\s*id|company\s*id|org\.?\s*nr|organisationsnummer|vat\s*(?:no\.?|number|id|reg\.?\s*no\.?)|alv-nro|alv\s*nro|alv-numero|alv-tunniste|momsreg\w*|ust-idnr\.?`)
	reSupplierLbl  = regexp.MustCompile(`(?i)^\s*(?:toimittaja|myyjä|laskuttaja|lähettäjä|supplier|seller|vendor|from|leverantör|säljare)\s*:?\s+(.{2,})$`)
	reCompanyForm  = regexp.MustCompile(`(?i)^(?:(?:tmi|toiminimi)\s+\S.{1,80}|.{2,80}?[ ,]+(?:oy|oyj|ab|ky|tmi|ay|ltd\.?|limited|inc\.?|llc|gmbh|ag|as|a/s|aps|b\.?v\.?|s\.?a\.?|sas|srl|plc|corp\.?|corporation|oü|ou)\.?)\s*$`)
	reBuyerLabel   = labelRE(`asiakas|asiakkaan|customer|bill\s*to|billed\s*to|laskutetaan|laskutusosoite|vastaanottaja|ostaja|buyer|toimitusosoite|ship\s*to|invoice\s*to|sold\s*to|recipient|kund|köpare|rechnungsempfänger`)
	reDocTitle     = regexp.MustCompile(`(?i)^(?:lasku|invoice|faktura|kuitti|receipt|rechnung|tax\s+invoice|proforma|sivu|page)\b`)
	reNetLabel     = labelRE(`veroton(?:\s*(?:hinta|summa|yhteensä|osuus))?|alv\s*0\s*%|ilman\s*alv|arvonlisäveroton|excl\.?|excluding|exkl\.?|net(?:to)?(?:\s*(?:amount|total|sum))?|subtotal|sub-total|nettosumma|summa\s*ilman\s*alv`)
	reVATLabel     = labelRE(`alv|arvonlisävero|arvonlisäveron?\s*osuus|vat|moms|mwst\.?|ust\.?|tax|veron\s*osuus|vero`)
	reGrossLabel   = labelRE(`maksettava(?:\s*yhteensä)?|yhteensä|loppusumma|summa|total|totalt|grand\s*total|amount\s*due|balance\s*due|total\s*due|att\s*betala|verollinen(?:\s*(?:hinta|summa|yhteensä))?|gesamt\w*|zu\s*zahlen|amount\s*payable|to\s*pay`)
	reStrongGross  = labelRE(`maksettava(?:\s*yhteensä)?|loppusumma|amount\s*due|balance\s*due|total\s*due|grand\s*total|att\s*betala|amount\s*payable|zu\s*zahlen|to\s*pay|total\s*incl\.?(?:uding)?\s*(?:vat|tax)|yhteensä\s*sis\.?\s*alv`)
	reWeakGross    = labelRE(`summa`)
	reInclLabel    = labelRE(`incl\.?|including|inkl\.?|sis\.?|sisältäen|sisältää\s*alv|verollinen(?:\s*(?:hinta|summa|yhteensä))?|inc\.?\s*vat|with\s*vat`)
	reAmount       = regexp.MustCompile(`[-−]?(?:\d{1,3}(?:[ \x{00a0}.,']\d{3})+|\d+)[.,]\d{2}`)
	rePercent      = regexp.MustCompile(`(\d{1,2}(?:[.,]\d{1,2})?)\s*%`)
	reCurrencyCode = regexp.MustCompile(`\b(EUR|USD|GBP|SEK|NOK|DKK|CHF|PLN|JPY|CAD|AUD)\b`)
	reCurrencyLbl  = labelRE(`valuutta|currency|valuta|währung`)
	reDateDMY      = regexp.MustCompile(`(?:^|[^\d.])(\d{1,2})\.(\d{1,2})\.(\d{4}|\d{2})(?:[^\d]|$)`)
	reDateISO      = regexp.MustCompile(`(?:^|[^\d])(\d{4})-(\d{2})-(\d{2})(?:[^\d]|$)`)
	reDateSlash    = regexp.MustCompile(`(?:^|[^\d/])(\d{1,2})/(\d{1,2})/(\d{4})(?:[^\d]|$)`)
	reDateEN1      = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?,?\s+(\d{4})\b`)
	reDateEN2      = regexp.MustCompile(`(?i)\b(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4})\b`)
)

var monthIndex = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

type dateHit struct {
	iso  string
	conf int
	pos  int
}

func isoDate(y, m, d int) (string, bool) {
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if y < 1990 || y > 2200 || t.Day() != d || int(t.Month()) != m {
		return "", false
	}
	return t.Format(time.DateOnly), true
}

func findDates(s string) []dateHit {
	var out []dateHit
	atoi := func(x string) int { n, _ := strconv.Atoi(x); return n }
	for _, m := range reDateDMY.FindAllStringSubmatchIndex(s, -1) {
		y, conf := atoi(s[m[6]:m[7]]), 90
		if m[7]-m[6] == 2 {
			y, conf = 2000+y, 55
		}
		if iso, ok := isoDate(y, atoi(s[m[4]:m[5]]), atoi(s[m[2]:m[3]])); ok {
			out = append(out, dateHit{iso, conf, m[2]})
		}
	}
	for _, m := range reDateISO.FindAllStringSubmatchIndex(s, -1) {
		if iso, ok := isoDate(atoi(s[m[2]:m[3]]), atoi(s[m[4]:m[5]]), atoi(s[m[6]:m[7]])); ok {
			out = append(out, dateHit{iso, 90, m[2]})
		}
	}
	for _, m := range reDateSlash.FindAllStringSubmatchIndex(s, -1) {
		a, b, y := atoi(s[m[2]:m[3]]), atoi(s[m[4]:m[5]]), atoi(s[m[6]:m[7]])
		day, month, conf := a, b, 40
		switch {
		case a > 12 && b <= 12:
			conf = 75
		case b > 12 && a <= 12:
			day, month, conf = b, a, 75
		}
		if iso, ok := isoDate(y, month, day); ok {
			out = append(out, dateHit{iso, conf, m[2]})
		}
	}
	for _, m := range reDateEN1.FindAllStringSubmatchIndex(s, -1) {
		if iso, ok := isoDate(atoi(s[m[6]:m[7]]), monthIndex[strings.ToLower(s[m[4]:m[5]])], atoi(s[m[2]:m[3]])); ok {
			out = append(out, dateHit{iso, 85, m[0]})
		}
	}
	for _, m := range reDateEN2.FindAllStringSubmatchIndex(s, -1) {
		if iso, ok := isoDate(atoi(s[m[6]:m[7]]), monthIndex[strings.ToLower(s[m[2]:m[3]])], atoi(s[m[4]:m[5]])); ok {
			out = append(out, dateHit{iso, 85, m[0]})
		}
	}
	slices.SortStableFunc(out, func(a, b dateHit) int { return a.pos - b.pos })
	return out
}

type amountHit struct {
	cents int64
	pos   int
}

// findAmounts returns money-looking numbers with exactly two decimals,
// excluding percentages and parts of dates.
func findAmounts(s string) []amountHit {
	var out []amountHit
	for _, m := range reAmount.FindAllStringIndex(s, -1) {
		if m[0] > 0 {
			if prev := s[m[0]-1]; prev >= '0' && prev <= '9' || prev == '.' || prev == ',' || prev == '/' {
				continue
			}
		}
		rest := s[m[1]:]
		if len(rest) > 0 && (rest[0] >= '0' && rest[0] <= '9' || (rest[0] == '.' || rest[0] == ',') && len(rest) > 1 && rest[1] >= '0' && rest[1] <= '9') {
			continue
		}
		if strings.HasPrefix(strings.TrimLeft(rest, " \u00a0"), "%") {
			continue
		}
		if c, ok := parseLooseAmount(s[m[0]:m[1]]); ok {
			out = append(out, amountHit{c, m[0]})
		}
	}
	return out
}

func parseLooseAmount(raw string) (int64, bool) {
	neg := strings.HasPrefix(raw, "-") || strings.HasPrefix(raw, "−")
	var digits []byte
	for i := 0; i < len(raw); i++ {
		if raw[i] >= '0' && raw[i] <= '9' {
			digits = append(digits, raw[i])
		}
	}
	if len(digits) < 3 || len(digits) > 15 {
		return 0, false
	}
	n, err := strconv.ParseInt(string(digits), 10, 64)
	if err != nil {
		return 0, false
	}
	if neg {
		n = -n
	}
	return n, true
}

// FormatImportAmount renders cents canonically ("1234.50").
func FormatImportAmount(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// FormatImportRate renders basis points as a plain percentage ("25.5").
func FormatImportRate(bp int) string {
	return strings.TrimSuffix(tax.FormatRatePct(bp), " %")
}

// BusinessIDValid checks the Finnish business ID (Y-tunnus) check digit.
func BusinessIDValid(id string) bool {
	if len(id) != 9 || id[7] != '-' {
		return false
	}
	weights := []int{7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i, w := range weights {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
		sum += int(id[i]-'0') * w
	}
	r := sum % 11
	if r == 1 {
		return false
	}
	check := 0
	if r != 0 {
		check = 11 - r
	}
	return int(id[8]-'0') == check
}

func normName(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 0x7f {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	var words []string
	for _, w := range strings.Fields(b.String()) {
		switch w {
		case "oy", "oyj", "ab", "ky", "tmi", "ay", "ltd", "limited", "inc", "llc", "gmbh", "ag", "as", "aps", "bv", "sa", "sas", "srl", "plc", "corp", "corporation", "ou", "oü", "toiminimi", "the":
			continue
		}
		words = append(words, w)
	}
	return strings.Join(words, " ")
}

type proposer struct {
	lines  []importLine
	fields map[string]ImportProposal
	warn   []string
}

func (p *proposer) set(field, value string, conf int, l importLine, extra ...importLine) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	if cur, ok := p.fields[field]; ok && cur.Confidence >= conf {
		return
	}
	snippet := l.snippet()
	for _, e := range extra {
		snippet += " | " + e.snippet()
	}
	p.fields[field] = ImportProposal{Value: value, Confidence: min(max(conf, 1), 100), Snippet: snippet, Location: l.loc}
}

func (p *proposer) warning(code string) {
	if !slices.Contains(p.warn, code) {
		p.warn = append(p.warn, code)
	}
}

func (p *proposer) adjust(field string, f func(int) int) {
	if v, ok := p.fields[field]; ok {
		v.Confidence = min(max(f(v.Confidence), 1), 100)
		p.fields[field] = v
	}
}

// after returns the text following the first match of re on line i.
func after(re *regexp.Regexp, l importLine) (string, bool) {
	m := re.FindStringSubmatchIndex(l.text)
	if m == nil {
		return "", false
	}
	return l.text[m[3]:], true
}

// ExtractInvoiceFields proposes purchase fields from a text layer. It is
// deterministic, local and never computes a missing amount: totals that do
// not reconcile are flagged and their confidence lowered.
func ExtractInvoiceFields(text files.PDFText, own ImportOwnCompany) InvoiceExtraction {
	out := InvoiceExtraction{TextStatus: text.Status, Fields: map[string]ImportProposal{}}
	if text.Status != files.PDFTextOK {
		return out
	}
	p := &proposer{fields: out.Fields}
	for _, l := range text.Lines {
		p.lines = append(p.lines, importLine{text: l.Text, lower: strings.ToLower(l.Text), loc: l.Location()})
	}
	p.businessID(own)
	p.supplier(own)
	p.invoiceNumber()
	p.dates()
	p.reference()
	p.iban(own)
	p.currency()
	p.totals()
	p.vatRate()
	out.Warnings = p.warn
	return out
}

func (p *proposer) next(i int) (importLine, bool) {
	if i+1 < len(p.lines) {
		return p.lines[i+1], true
	}
	return importLine{}, false
}

func (p *proposer) businessID(own ImportOwnCompany) {
	ownID := strings.TrimSpace(own.BusinessID)
	type hit struct {
		id      string
		labeled bool
		l       importLine
	}
	var hits []hit
	for _, l := range p.lines {
		labeled := reBizLabel.MatchString(l.text)
		for _, m := range reBusinessID.FindAllStringSubmatch(l.text, -1) {
			hits = append(hits, hit{m[1], labeled, l})
		}
		for _, m := range reVATNumberFI.FindAllStringSubmatch(l.text, -1) {
			hits = append(hits, hit{m[1][:7] + "-" + m[1][7:], labeled, l})
		}
	}
	distinct := map[string]bool{}
	var best *hit
	for i := range hits {
		h := hits[i]
		if !BusinessIDValid(h.id) || h.id == ownID {
			continue
		}
		distinct[h.id] = true
		if best == nil || (h.labeled && !best.labeled) {
			best = &hits[i]
		}
	}
	if best == nil {
		return
	}
	conf := 80
	if best.labeled {
		conf = 95
	}
	if len(distinct) > 1 {
		conf = 55
	}
	p.set(ImportBusinessID, best.id, conf, best.l)
}

func (p *proposer) isOwn(text string, own ImportOwnCompany) bool {
	n := normName(own.Name)
	return n != "" && strings.Contains(normName(text), n)
}

func (p *proposer) supplier(own ImportOwnCompany) {
	buyerUntil := -1
	bizLine := -1
	if f, ok := p.fields[ImportBusinessID]; ok {
		for i, l := range p.lines {
			if l.loc == f.Location {
				bizLine = i
			}
		}
	}
	var candidates []int
	for i, l := range p.lines {
		if reBuyerLabel.MatchString(l.text) {
			buyerUntil = i + 4
		}
		if m := reSupplierLbl.FindStringSubmatch(l.text); m != nil && !p.isOwn(m[1], own) {
			p.set(ImportSupplierName, clip(strings.Trim(m[1], " ,;:"), 200), 85, l)
			continue
		}
		if i <= buyerUntil || p.isOwn(l.text, own) {
			continue
		}
		if reCompanyForm.MatchString(l.text) && !reAmount.MatchString(l.text) {
			candidates = append(candidates, i)
		}
	}
	if len(candidates) > 0 {
		i := candidates[0]
		conf := 70
		if bizLine >= 0 && i-bizLine <= 4 && bizLine-i <= 4 {
			conf = 85
		} else if i < 8 {
			conf = 75
		}
		distinct := map[string]bool{}
		for _, c := range candidates {
			distinct[normName(p.lines[c].text)] = true
		}
		if len(distinct) > 1 {
			conf -= 10
		}
		p.set(ImportSupplierName, clip(strings.Trim(p.lines[i].text, " ,;:"), 200), conf, p.lines[i])
		return
	}
	for _, l := range p.lines {
		letters := 0
		for _, r := range l.text {
			if r > 0x40 && (r < 0x5b || r > 0x60 && r < 0x7b || r > 0xbf) {
				letters++
			}
		}
		if letters >= 3 && !reDocTitle.MatchString(l.text) && !p.isOwn(l.text, own) && len(findAmounts(l.text)) == 0 && len(findDates(l.text)) == 0 {
			p.set(ImportSupplierName, clip(strings.Trim(l.text, " ,;:"), 200), 30, l)
			return
		}
	}
}

func invoiceToken(s string) string {
	m := reToken.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	tok := strings.TrimRight(m[1], ".-/")
	if !strings.ContainsAny(tok, "0123456789") || len(tok) > 40 {
		return ""
	}
	return tok
}

func (p *proposer) invoiceNumber() {
	for i, l := range p.lines {
		if rest, ok := after(reInvoiceNo, l); ok {
			if tok := invoiceToken(rest); tok != "" {
				p.set(ImportInvoiceNumber, tok, 90, l)
				return
			}
			if strings.TrimSpace(strings.Trim(rest, ":#. ")) == "" {
				if n, ok := p.next(i); ok {
					if tok := invoiceToken(n.text); tok != "" && len(strings.Fields(n.text)) <= 2 {
						p.set(ImportInvoiceNumber, tok, 65, l, n)
						return
					}
				}
			}
		}
	}
	for _, l := range p.lines {
		if m := reInvoiceHead.FindStringSubmatch(l.text); m != nil {
			p.set(ImportInvoiceNumber, m[1], 60, l)
			return
		}
	}
}

func (p *proposer) labeledDate(i int, l importLine, rest string, conf int, field string) bool {
	if hits := findDates(rest); len(hits) > 0 {
		if hits[0].conf < 70 {
			p.warning(WarnAmbiguousDate)
		}
		p.set(field, hits[0].iso, min(conf, hits[0].conf), l)
		return true
	}
	if n, ok := p.next(i); ok && strings.TrimSpace(strings.Trim(rest, ":.- ")) == "" {
		if hits := findDates(n.text); len(hits) == 1 {
			p.set(field, hits[0].iso, min(conf, hits[0].conf)-20, l, n)
			return true
		}
	}
	return false
}

func (p *proposer) dates() {
	for i, l := range p.lines {
		if rest, ok := after(reDueLabel, l); ok {
			if p.labeledDate(i, l, rest, 90, ImportDueDate) {
				continue
			}
		}
		if reDueLabel.MatchString(l.text) || reOtherDate.MatchString(l.text) {
			continue
		}
		if rest, ok := after(reDateLabelHi, l); ok {
			p.labeledDate(i, l, rest, 92, ImportInvoiceDate)
			continue
		}
		if rest, ok := after(reDateLabel, l); ok {
			p.labeledDate(i, l, rest, 85, ImportInvoiceDate)
		}
	}
	if _, ok := p.fields[ImportInvoiceDate]; !ok {
		for _, l := range p.lines {
			if reDueLabel.MatchString(l.text) || reOtherDate.MatchString(l.text) {
				continue
			}
			if hits := findDates(l.text); len(hits) > 0 {
				p.set(ImportInvoiceDate, hits[0].iso, 40, l)
				break
			}
		}
	}
	date, okDate := p.fields[ImportInvoiceDate]
	due, okDue := p.fields[ImportDueDate]
	if okDate && okDue && due.Value < date.Value {
		p.warning(WarnDueBeforeDate)
		p.adjust(ImportDueDate, func(c int) int { return min(c, 40) })
	}
}

func (p *proposer) reference() {
	for i, l := range p.lines {
		if reRefExclude.MatchString(l.text) {
			continue
		}
		rest, ok := after(reRefLabel, l)
		if !ok {
			continue
		}
		src := l
		var extra []importLine
		if strings.TrimSpace(strings.Trim(rest, ":#.- ")) == "" {
			n, ok := p.next(i)
			if !ok {
				continue
			}
			rest, extra = n.text, []importLine{n}
		}
		m := reRefValue.FindStringSubmatch(rest)
		if m == nil {
			continue
		}
		if ref, err := payment.NormalizeReference(m[1]); err == nil {
			conf := 95
			if len(extra) > 0 {
				conf = 80
			}
			p.set(ImportReference, ref, conf, src, extra...)
			return
		}
		p.set(ImportReference, strings.Join(strings.Fields(m[1]), ""), 30, src, extra...)
	}
	if _, ok := p.fields[ImportReference]; ok {
		return
	}
	for _, l := range p.lines {
		for _, m := range reRFAnywhere.FindAllString(strings.ToUpper(l.text), -1) {
			if ref, err := payment.NormalizeReference(m); err == nil {
				p.set(ImportReference, ref, 75, l)
				return
			}
		}
	}
}

func (p *proposer) iban(own ImportOwnCompany) {
	ownIBAN, _ := payment.NormalizeIBAN(own.IBAN)
	var found []string
	var first importLine
	for _, l := range p.lines {
		for _, m := range reIBAN.FindAllString(strings.ToUpper(l.text), -1) {
			parts := strings.Fields(m)
			for k := len(parts); k >= 1; k-- {
				iban, err := payment.NormalizeIBAN(strings.Join(parts[:k], ""))
				if err != nil {
					continue
				}
				if iban != ownIBAN && !slices.Contains(found, iban) {
					if len(found) == 0 {
						first = l
					}
					found = append(found, iban)
				}
				break
			}
		}
	}
	if len(found) == 0 {
		return
	}
	conf := 95
	if len(found) > 1 {
		conf = 75
		p.warning(WarnMultipleIBAN)
	}
	p.set(ImportIBAN, found[0], conf, first)
}

func (p *proposer) currency() {
	counts := map[string]int{}
	firstLine := map[string]importLine{}
	for _, l := range p.lines {
		var codes []string
		for _, m := range reCurrencyCode.FindAllStringSubmatch(strings.ToUpper(l.text), -1) {
			codes = append(codes, m[1])
		}
		codes = append(codes, slices.Repeat([]string{"EUR"}, strings.Count(l.text, "€"))...)
		codes = append(codes, slices.Repeat([]string{"USD"}, strings.Count(l.text, "$"))...)
		codes = append(codes, slices.Repeat([]string{"GBP"}, strings.Count(l.text, "£"))...)
		for _, c := range codes {
			if _, ok := firstLine[c]; !ok {
				firstLine[c] = l
			}
			counts[c]++
		}
		if rest, ok := after(reCurrencyLbl, l); ok {
			if m := reCurrencyCode.FindStringSubmatch(strings.ToUpper(rest)); m != nil {
				p.set(ImportCurrency, m[1], 95, l)
			}
		}
	}
	best, total := "", 0
	for c, n := range counts {
		total += n
		if n > counts[best] || (n == counts[best] && c < best) {
			best = c
		}
	}
	if best == "" {
		return
	}
	conf := 80
	switch {
	case len(counts) > 1:
		conf = 45
		p.warning(WarnMixedCurrency)
	case total >= 2:
		conf = 90
	}
	p.set(ImportCurrency, best, conf, firstLine[best])
	if v := p.fields[ImportCurrency].Value; v != "EUR" {
		p.warning(WarnForeignCurrency)
	}
}

type totalHit struct {
	cents int64
	conf  int
	idx   int
	l     importLine
	extra []importLine
}

func (p *proposer) totals() {
	var gross, net, vat []totalHit
	classify := func(s string) string {
		hasNet, hasVAT, hasGross, incl := reNetLabel.MatchString(s), reVATLabel.MatchString(s), reGrossLabel.MatchString(s), reInclLabel.MatchString(s)
		switch {
		case hasNet && (!hasGross || !incl):
			return "net"
		case hasVAT && hasGross && incl:
			return "gross"
		case hasVAT:
			return "vat"
		case hasGross:
			return "gross"
		}
		return ""
	}
	for i, l := range p.lines {
		class := classify(l.text)
		if class == "" {
			continue
		}
		amounts := findAmounts(l.text)
		src, extra, penalty := l, []importLine(nil), 0
		if len(amounts) == 0 {
			n, ok := p.next(i)
			if !ok || classify(n.text) != "" {
				continue
			}
			amounts = findAmounts(n.text)
			if len(amounts) != 1 {
				continue
			}
			extra, penalty = []importLine{n}, 15
		}
		if len(amounts) == 0 {
			continue
		}
		h := totalHit{cents: amounts[len(amounts)-1].cents, idx: i, l: src, extra: extra}
		switch class {
		case "gross":
			h.conf = 75
			if reStrongGross.MatchString(l.text) {
				h.conf = 90
			} else if reWeakGross.MatchString(l.text) && !strings.Contains(l.lower, "yhteensä") && !strings.Contains(l.lower, "total") {
				h.conf = 60
			}
			gross = append(gross, totalHit{h.cents, h.conf - penalty, i, src, extra})
		case "net":
			h.conf = 85 - penalty
			net = append(net, h)
		case "vat":
			h.conf = 80 - penalty
			if strings.Contains(l.lower, "yhteensä") || strings.Contains(l.lower, "total") {
				h.conf = 85 - penalty
			}
			vat = append(vat, h)
		}
	}
	pick := func(hits []totalHit) (totalHit, bool) {
		var best totalHit
		ok := false
		for _, h := range hits {
			if !ok || h.conf >= best.conf {
				best, ok = h, true
			}
		}
		return best, ok
	}
	g, okG := pick(gross)
	n, okN := pick(net)
	v, okV := pick(vat)
	if okV {
		amounts := map[int64]bool{}
		for _, h := range vat {
			if h.conf == v.conf {
				amounts[h.cents] = true
			}
		}
		if len(amounts) > 1 {
			v.conf = 50
		}
	}
	for _, x := range []struct {
		field string
		h     totalHit
		ok    bool
	}{{ImportGrossTotal, g, okG}, {ImportNetTotal, n, okN}, {ImportVATTotal, v, okV}} {
		if x.ok && x.h.cents >= 0 {
			p.set(x.field, FormatImportAmount(x.h.cents), x.h.conf, x.h.l, x.h.extra...)
		}
	}
	_, okG = p.fields[ImportGrossTotal]
	_, okN = p.fields[ImportNetTotal]
	_, okV = p.fields[ImportVATTotal]
	switch {
	case okG && okN && okV:
		if n.cents+v.cents == g.cents {
			for _, f := range []string{ImportGrossTotal, ImportNetTotal, ImportVATTotal} {
				p.adjust(f, func(c int) int { return max(c, 95) })
			}
		} else {
			p.warning(WarnTotalsMismatch)
			for _, f := range []string{ImportGrossTotal, ImportNetTotal, ImportVATTotal} {
				p.adjust(f, func(c int) int { return min(c, 40) })
			}
		}
	case okG && okN && n.cents == g.cents:
	case okG && !okN && !okV:
	default:
		p.warning(WarnTotalsIncomplete)
		for _, f := range []string{ImportGrossTotal, ImportNetTotal, ImportVATTotal} {
			p.adjust(f, func(c int) int { return min(c, 60) })
		}
	}
}

func knownRate(bp int) bool {
	for _, r := range tax.AllVATRates() {
		if r.BasisPoints == bp {
			return true
		}
	}
	return false
}

func (p *proposer) vatRate() {
	var rates []int
	var first importLine
	for _, l := range p.lines {
		if !reVATLabel.MatchString(l.text) {
			continue
		}
		for _, m := range rePercent.FindAllStringSubmatch(l.text, -1) {
			c, ok := parseLooseAmount(m[1] + strings.Repeat("0", 2-decimals(m[1])))
			if !ok && !strings.ContainsAny(m[1], ".,") {
				n, err := strconv.Atoi(m[1])
				c, ok = int64(n*100), err == nil
			}
			if !ok {
				continue
			}
			if len(rates) == 0 {
				first = l
			}
			if !slices.Contains(rates, int(c)) {
				rates = append(rates, int(c))
			}
		}
	}
	if len(rates) == 0 {
		return
	}
	conf := 85
	if !knownRate(rates[0]) {
		conf = 40
	}
	if len(rates) > 1 {
		conf = 40
		p.warning(WarnMultipleVATRates)
	}
	p.set(ImportVATRate, FormatImportRate(rates[0]), conf, first)
	net, okN := p.fields[ImportNetTotal]
	vat, okV := p.fields[ImportVATTotal]
	if !okN || !okV || len(rates) > 1 {
		return
	}
	nc, _ := parseLooseAmount(net.Value)
	vc, _ := parseLooseAmount(vat.Value)
	expected := (nc*int64(rates[0]) + 5000) / 10000
	if d := expected - vc; d >= -1 && d <= 1 {
		p.adjust(ImportVATRate, func(c int) int { return max(c, 95) })
		return
	}
	p.warning(WarnVATRateMismatch)
	p.adjust(ImportVATRate, func(c int) int { return min(c, 50) })
}

func decimals(s string) int {
	if i := strings.IndexAny(s, ".,"); i >= 0 {
		return min(len(s)-i-1, 2)
	}
	return 2
}
