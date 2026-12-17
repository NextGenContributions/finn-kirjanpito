package invoicing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Issued document types.
const (
	DocTypeSalesInvoice    = "sales_invoice"
	DocTypeSalesCreditNote = "sales_credit_note"
)

// Versions frozen into every snapshot. Bump RenderVersion when the document
// layout changes and WordingVersion when statutory print texts change; stored
// copies keep the versions they were issued with.
const (
	SnapshotSchemaVersion = 1
	RenderVersion         = "issued-html/1"
	WordingVersion        = "fi-en/2026-12"
	// DocumentLang is the statutory output language (Finnish with English labels).
	DocumentLang = i18n.LangFI
	// DocumentCurrency is the only supported invoicing currency.
	DocumentCurrency = "EUR"
	// SimplifiedInvoiceLimitCents is the gross ceiling (EUR 400) up to which a
	// domestic invoice may omit the buyer's address (simplified invoice). The
	// figure is a reviewed product rule input, not an independently verified
	// statutory constant; review it with the tax release gate.
	SimplifiedInvoiceLimitCents = 400_00
)

var (
	// ErrIssueValidation indicates that legally required document data is missing or malformed.
	ErrIssueValidation = errors.New("required invoice data is missing or invalid")
	// ErrNoIssuedDocument indicates a document issued before snapshots existed, or not issued.
	ErrNoIssuedDocument = errors.New("no frozen issued copy exists for this document")
)

// PartySnapshot is the seller or buyer identity printed on an issued document.
type PartySnapshot struct {
	Name       string `json:"name"`
	BusinessID string `json:"business_id"`
	VATNumber  string `json:"vat_number"`
	Address    string `json:"address"`
	Email      string `json:"email"`
	IBAN       string `json:"iban,omitempty"`
	BankName   string `json:"bank_name,omitempty"`
	ContactID  *int64 `json:"contact_id,omitempty"`

	BIC              string `json:"bic,omitempty"`
	EInvoiceAddress  string `json:"einvoice_address,omitempty"`
	EInvoiceOperator string `json:"einvoice_operator,omitempty"`
}

// LineSnapshot is one printed line with its tax facts.
type LineSnapshot struct {
	LineID int64 `json:"line_id"`
	// InvoiceLineID is the credited original line on a credit note.
	InvoiceLineID  int64  `json:"invoice_line_id,omitempty"`
	Description    string `json:"description"`
	Unit           string `json:"unit,omitempty"`
	QtyMilli       int64  `json:"qty_milli"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	VATRateBP      int    `json:"vat_rate_bp"`
	VATCode        string `json:"vat_code"`
	ExemptGrounds  string `json:"exempt_grounds,omitempty"`
	NetCents       int64  `json:"net_cents"`
	VATCents       int64  `json:"vat_cents"`
	GrossCents     int64  `json:"gross_cents"`
}

// LegalNote is a statutory legend resolved to text at freeze time.
type LegalNote struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

// CreditReference links a credit note to the invoice it credits.
type CreditReference struct {
	InvoiceID       int64  `json:"invoice_id"`
	Number          string `json:"number"`
	Date            string `json:"date"`
	TaxPoint        string `json:"tax_point"`
	Reason          string `json:"reason"`
	Purpose         string `json:"purpose"`
	Scope           string `json:"scope"`
	OriginalFrozen  bool   `json:"original_frozen"`
	OriginalSHA256  string `json:"original_snapshot_sha256,omitempty"`
	OriginalGross   int64  `json:"original_gross_cents"`
	RemainingBefore int64  `json:"remaining_gross_before_cents"`
}

// DocumentSnapshot is the complete frozen fact set of an issued sales invoice
// or credit note. Printing an issued document reads only this snapshot.
type DocumentSnapshot struct {
	SchemaVersion    int               `json:"schema_version"`
	DocType          string            `json:"doc_type"`
	RenderVersion    string            `json:"render_version"`
	WordingVersion   string            `json:"wording_version"`
	Lang             string            `json:"lang"`
	Currency         string            `json:"currency"`
	Number           string            `json:"number"`
	Date             string            `json:"date"`
	DueDate          string            `json:"due_date,omitempty"`
	PaymentTermsDays int               `json:"payment_terms_days"`
	Payment          *DocumentPayment  `json:"payment,omitempty"`
	SupplyDate       string            `json:"supply_date"`
	TaxPoint         string            `json:"tax_point"`
	PriceBasis       string            `json:"price_basis"`
	VATScenario      string            `json:"vat_scenario"`
	VATScopeReason   string            `json:"vat_scope_reason,omitempty"`
	SellerVATLiable  bool              `json:"seller_vat_liable"`
	Seller           PartySnapshot     `json:"seller"`
	Buyer            PartySnapshot     `json:"buyer"`
	BuyerSource      string            `json:"buyer_source"`
	Lines            []LineSnapshot    `json:"lines"`
	VATBreakdown     []VATBreakdownRow `json:"vat_breakdown"`
	TotalNetCents    int64             `json:"total_net_cents"`
	TotalVATCents    int64             `json:"total_vat_cents"`
	TotalGrossCents  int64             `json:"total_gross_cents"`
	LegalNotes       []LegalNote       `json:"legal_notes"`
	Notes            string            `json:"notes,omitempty"`
	Credit           *CreditReference  `json:"credit,omitempty"`
	FrozenAt         string            `json:"frozen_at"`
	// Draft and Reconstructed mark previews built from current records; they are never stored.
	Draft         bool `json:"draft,omitempty"`
	Reconstructed bool `json:"reconstructed,omitempty"`
}

// IsCreditNote reports whether the snapshot is a credit note.
func (s DocumentSnapshot) IsCreditNote() bool { return s.DocType == DocTypeSalesCreditNote }

// Buyer sources recorded in the snapshot.
const (
	BuyerFromContact          = "contact"
	BuyerNameOnly             = "name_only"
	BuyerFromOriginalSnapshot = "original_snapshot"
	BuyerFromCurrentContact   = "current_contact"
)

// FieldError names one missing or malformed field that blocks issue.
type FieldError struct {
	// Field is a dotted name such as seller.vat_number or lines.description.
	Field string `json:"field"`
	// Problem is required, invalid, mismatch, before_date, domestic, goods_only or not_eu.
	Problem string `json:"problem"`
	// Line is the one-based line number for line fields, else 0.
	Line int `json:"line,omitempty"`
}

func (f FieldError) String() string {
	if f.Line > 0 {
		return fmt.Sprintf("%s[%d] %s", f.Field, f.Line, f.Problem)
	}
	return f.Field + " " + f.Problem
}

// IssueValidationError lists every field that blocks issuing a document.
type IssueValidationError struct {
	DocType string
	Fields  []FieldError
}

func (e *IssueValidationError) Error() string {
	parts := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		parts[i] = f.String()
	}
	return fmt.Sprintf("%s: %s", ErrIssueValidation, strings.Join(parts, "; "))
}

// Unwrap lets errors.Is(err, ErrIssueValidation) match.
func (e *IssueValidationError) Unwrap() error { return ErrIssueValidation }

// AsIssueValidationError returns the IssueValidationError wrapped in err, if any.
func AsIssueValidationError(err error) (*IssueValidationError, bool) {
	var ve *IssueValidationError
	ok := errors.As(err, &ve)
	return ve, ok
}

func sellerSnapshot(c CompanyProfile) PartySnapshot {
	return PartySnapshot{
		Name: strings.TrimSpace(c.Name), BusinessID: strings.TrimSpace(c.BusinessID), VATNumber: strings.TrimSpace(c.VATNumber),
		Address: strings.TrimSpace(c.Address), Email: strings.TrimSpace(c.Email), IBAN: strings.TrimSpace(c.IBAN), BankName: strings.TrimSpace(c.BankName),
		BIC: c.BIC, EInvoiceAddress: c.EInvoiceAddress, EInvoiceOperator: c.EInvoiceOperator,
	}
}

func buyerSnapshot(name string, c *Contact) (PartySnapshot, string) {
	p := PartySnapshot{Name: strings.TrimSpace(name)}
	if c == nil {
		return p, BuyerNameOnly
	}
	id := c.ID
	p.BusinessID, p.VATNumber = strings.TrimSpace(c.BusinessID), strings.TrimSpace(c.VATNumber)
	p.Address, p.Email, p.ContactID = strings.TrimSpace(c.Address), strings.TrimSpace(c.Email), &id
	return p, BuyerFromContact
}

func daysBetween(from, to string) int {
	f, err1 := time.Parse(time.DateOnly, from)
	t, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(t.Sub(f).Hours() / 24)
}

// supplyDateOf returns the explicit supply date, else the tax point.
func supplyDateOf(supply, vatDate string) string {
	if s := strings.TrimSpace(supply); s != "" {
		return s
	}
	return vatDate
}

// buildInvoiceSnapshot assembles the issued facts of a sales invoice from its
// stored row and lines, the company profile and the buyer contact.
func buildInvoiceSnapshot(d SalesInvoiceDetail, comp CompanyProfile, contact *Contact, number, frozenAt string) DocumentSnapshot {
	s := DocumentSnapshot{
		SchemaVersion: SnapshotSchemaVersion, DocType: DocTypeSalesInvoice,
		RenderVersion: RenderVersion, WordingVersion: WordingVersion, Lang: DocumentLang, Currency: DocumentCurrency,
		Number: number, Date: d.Date, DueDate: d.DueDate, PaymentTermsDays: daysBetween(d.Date, d.DueDate),
		SupplyDate: supplyDateOf(d.SupplyDate, d.VATDate), TaxPoint: d.VATDate, PriceBasis: d.PriceBasis,
		VATScenario: d.VATScenario, VATScopeReason: d.VATScopeReason, SellerVATLiable: d.VATScopeReason == "",
		Seller: sellerSnapshot(comp), Notes: d.Notes, FrozenAt: frozenAt,
		TotalNetCents: d.TotalNetCents, TotalVATCents: d.TotalVATCents, TotalGrossCents: d.TotalGrossCents,
	}
	s.Buyer, s.BuyerSource = buyerSnapshot(d.CustomerName, contact)
	for _, l := range d.Lines {
		s.Lines = append(s.Lines, LineSnapshot{
			LineID: l.ID, Description: l.Description, Unit: l.Unit, QtyMilli: l.QtyMilli, UnitPriceCents: l.UnitPriceCents,
			VATRateBP: l.VATRateBP, VATCode: string(l.VATCode), ExemptGrounds: l.ExemptGrounds,
			NetCents: l.NetCents, VATCents: l.VATCents, GrossCents: l.GrossCents,
		})
	}
	s.VATBreakdown = breakdownOf(s.Lines)
	s.LegalNotes = legalNotesFor(s.Lines, s.VATScopeReason)
	return s
}

// breakdownOf sums lines per VAT rate, highest rate first.
func breakdownOf(lines []LineSnapshot) []VATBreakdownRow {
	byRate := map[int]*VATBreakdownRow{}
	for _, l := range lines {
		row, ok := byRate[l.VATRateBP]
		if !ok {
			row = &VATBreakdownRow{VATRateBP: l.VATRateBP}
			byRate[l.VATRateBP] = row
		}
		row.NetCents += l.NetCents
		row.VATCents += l.VATCents
		row.GrossCents += l.GrossCents
	}
	rates := make([]int, 0, len(byRate))
	for r := range byRate {
		rates = append(rates, r)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(rates)))
	out := make([]VATBreakdownRow, 0, len(rates))
	for _, r := range rates {
		out = append(out, *byRate[r])
	}
	return out
}

// LegalNoteKey returns the statutory print legend required for a line code, or "".
func LegalNoteKey(code tax.VATCode) string {
	switch code {
	case tax.CodeEUGoods, tax.CodeEUServices, tax.CodeZeroRatedExport, tax.CodeNonEUServices, tax.CodeExempt, tax.CodeOutOfScope:
		return "sales.print_note_" + string(code)
	}
	return ""
}

func scopeNoteKey(scopeReason string) string {
	switch scopeReason {
	case "outside_vat_interval":
		return "sales.outside_vat"
	case "not_registered":
		return "sales.print_non_vat_note"
	}
	return ""
}

// legalNotesFor resolves the legends for the scenario in the document
// language: seller outside VAT liability, then one per line code and one per
// exemption grounds, in line order.
func legalNotesFor(lines []LineSnapshot, scopeReason string) []LegalNote {
	var notes []LegalNote
	seen := map[string]bool{}
	add := func(key, text string) {
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		notes = append(notes, LegalNote{Key: key, Text: text})
	}
	t := func(key string) string { return i18n.T(DocumentLang, key) }
	if k := scopeNoteKey(scopeReason); k != "" {
		add(k, t(k))
	}
	for _, l := range lines {
		if k := LegalNoteKey(tax.VATCode(l.VATCode)); k != "" && i18n.HasKey(DocumentLang, k) {
			add(k, t(k))
		}
	}
	for _, l := range lines {
		if l.ExemptGrounds != "" {
			k := "exempt." + l.ExemptGrounds
			add(k, t("sales.print_exempt_grounds")+": "+t(k))
		}
	}
	return notes
}

func validDate(d string) bool {
	_, err := time.Parse(time.DateOnly, d)
	return err == nil
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// validateSnapshot checks the legally required data for the document's
// scenario: seller identity (VAT number and address when VAT-liable), buyer
// name, a well-formed other-EU VAT ID for intra-EU supplies, buyer address
// for cross-border supplies and full domestic invoices, dates and terms,
// lines, the per-rate breakdown and the statutory legend of every line code.
func validateSnapshot(s DocumentSnapshot, legacyCredit bool) error {
	var fields []FieldError
	add := func(field, problem string, line int) {
		fields = append(fields, FieldError{Field: field, Problem: problem, Line: line})
	}

	if s.Seller.Name == "" {
		add("seller.name", "required", 0)
	}
	bidOK := ValidBusinessID(s.Seller.BusinessID)
	switch {
	case s.Seller.BusinessID == "":
		add("seller.business_id", "required", 0)
	case !bidOK:
		add("seller.business_id", "invalid", 0)
	}
	if s.SellerVATLiable {
		switch {
		case s.Seller.VATNumber == "":
			add("seller.vat_number", "required", 0)
		case !ValidFinnishVATNumber(s.Seller.VATNumber, ""):
			add("seller.vat_number", "invalid", 0)
		case bidOK && !ValidFinnishVATNumber(s.Seller.VATNumber, s.Seller.BusinessID):
			add("seller.vat_number", "mismatch", 0)
		}
		if s.Seller.Address == "" {
			add("seller.address", "required", 0)
		}
	}
	if s.Buyer.Name == "" {
		add("buyer.name", "required", 0)
	}

	var euGoods, euServices, crossBorder bool
	for _, l := range s.Lines {
		switch tax.VATCode(l.VATCode) {
		case tax.CodeEUGoods:
			euGoods, crossBorder = true, true
		case tax.CodeEUServices:
			euServices, crossBorder = true, true
		case tax.CodeNonEUServices, tax.CodeZeroRatedExport:
			crossBorder = true
		}
	}
	if euGoods || euServices {
		if problem := CheckEUVATID(s.Buyer.VATNumber, !euServices); problem != "" {
			add("buyer.vat_id", problem, 0)
		}
	}
	if !legacyCredit && s.Buyer.Address == "" && (crossBorder || (s.SellerVATLiable && abs(s.TotalGrossCents) > SimplifiedInvoiceLimitCents)) {
		add("buyer.address", "required", 0)
	}

	if strings.TrimSpace(s.Number) == "" {
		add("document.number", "required", 0)
	}
	if !validDate(s.Date) {
		add("document.date", "invalid", 0)
	}
	if !s.IsCreditNote() {
		switch {
		case s.DueDate == "":
			add("document.due_date", "required", 0)
		case !validDate(s.DueDate):
			add("document.due_date", "invalid", 0)
		case validDate(s.Date) && s.DueDate < s.Date:
			add("document.due_date", "before_date", 0)
		}
	}
	if !validDate(s.SupplyDate) {
		add("document.supply_date", "invalid", 0)
	}
	if !validDate(s.TaxPoint) {
		add("document.tax_point", "invalid", 0)
	}
	if s.Currency != DocumentCurrency {
		add("document.currency", "invalid", 0)
	}
	if s.IsCreditNote() {
		switch {
		case s.Credit == nil || s.Credit.Number == "" || !validDate(s.Credit.Date):
			add("credit.original", "required", 0)
		case strings.TrimSpace(s.Credit.Reason) == "":
			add("credit.reason", "required", 0)
		}
	}

	if len(s.Lines) == 0 {
		add("lines", "required", 0)
	}
	var net, vat, gross int64
	notes := map[string]bool{}
	for _, n := range s.LegalNotes {
		notes[n.Key] = n.Text != ""
	}
	for i, l := range s.Lines {
		if strings.TrimSpace(l.Description) == "" {
			add("lines.description", "required", i+1)
		}
		code := tax.VATCode(l.VATCode)
		if k := LegalNoteKey(code); k != "" && !notes[k] {
			add("lines.legal_wording", "required", i+1)
		}
		if code == tax.CodeNotVATLiable && !notes[scopeNoteKey(s.VATScopeReason)] {
			add("lines.legal_wording", "required", i+1)
		}
		if code == tax.CodeExempt && (l.ExemptGrounds == "" || !notes["exempt."+l.ExemptGrounds]) {
			add("lines.exempt_grounds", "required", i+1)
		}
		if l.NetCents+l.VATCents != l.GrossCents {
			add("lines.amounts", "mismatch", i+1)
		}
		net, vat, gross = net+l.NetCents, vat+l.VATCents, gross+l.GrossCents
	}
	var bNet, bVAT, bGross int64
	for _, b := range s.VATBreakdown {
		bNet, bVAT, bGross = bNet+b.NetCents, bVAT+b.VATCents, bGross+b.GrossCents
	}
	if net != s.TotalNetCents || vat != s.TotalVATCents || gross != s.TotalGrossCents ||
		bNet != net || bVAT != vat || bGross != gross || len(s.VATBreakdown) == 0 {
		add("vat_breakdown", "mismatch", 0)
	}

	if len(fields) == 0 {
		return nil
	}
	return &IssueValidationError{DocType: s.DocType, Fields: fields}
}

// IssuedDocument is a stored issued_documents row.
type IssuedDocument struct {
	ID             int64
	DocType        string
	DocID          int64
	Number         string
	SnapshotJSON   []byte
	SnapshotSHA256 string
	RenderVersion  string
	WordingVersion string
	ContentType    string
	Content        []byte
	ContentSHA256  string
	FrozenAt       string
	FrozenBy       *int64
}

// Snapshot decodes the frozen fact set.
func (d IssuedDocument) Snapshot() (DocumentSnapshot, error) {
	var s DocumentSnapshot
	if err := json.Unmarshal(d.SnapshotJSON, &s); err != nil {
		return DocumentSnapshot{}, fmt.Errorf("decode issued snapshot %s %d: %w", d.DocType, d.DocID, err)
	}
	return s, nil
}

// ContentIntact reports whether the stored copy still matches its recorded hash.
func (d IssuedDocument) ContentIntact() bool {
	return sha256Hex(d.Content) == d.ContentSHA256 && sha256Hex(d.SnapshotJSON) == d.SnapshotSHA256
}

// Reproducible reports whether re-rendering the frozen snapshot with the
// current renderer yields exactly the stored bytes. A copy issued with an
// older RenderVersion stays authoritative even when this is false.
func (d IssuedDocument) Reproducible() bool {
	s, err := d.Snapshot()
	if err != nil || s.RenderVersion != RenderVersion {
		return false
	}
	content, err := RenderDocument(s)
	return err == nil && sha256Hex(content) == d.ContentSHA256
}

// Body returns the stored document's body markup for embedding in the app's print page.
func (d IssuedDocument) Body() string {
	html := string(d.Content)
	start, end := strings.Index(html, "<body>"), strings.LastIndex(html, "</body>")
	if start < 0 || end < start {
		return ""
	}
	return strings.TrimSpace(html[start+len("<body>") : end])
}

// StyleCSPSource returns the CSP hash source ('sha256-…') of the stored
// copy's embedded <style> block, so the archived document can be served with
// a policy that allows exactly that stylesheet and nothing else.
func (d IssuedDocument) StyleCSPSource() string {
	html := string(d.Content)
	start, end := strings.Index(html, "<style>"), strings.Index(html, "</style>")
	if start < 0 || end < start {
		return "'none'"
	}
	sum := sha256.Sum256([]byte(html[start+len("<style>") : end]))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// freezeDocument validates the snapshot, renders it and stores the snapshot
// and rendered copy with their hashes inside tx.
func freezeDocument(ctx context.Context, tx *sql.Tx, s DocumentSnapshot, docID int64, userID *int64, legacyCredit bool) (IssuedDocument, error) {
	if err := validateSnapshot(s, legacyCredit); err != nil {
		return IssuedDocument{}, err
	}
	snap, err := json.Marshal(s)
	if err != nil {
		return IssuedDocument{}, fmt.Errorf("encode issued snapshot: %w", err)
	}
	content, err := RenderDocument(s)
	if err != nil {
		return IssuedDocument{}, err
	}
	doc := IssuedDocument{
		DocType: s.DocType, DocID: docID, Number: s.Number, SnapshotJSON: snap, SnapshotSHA256: sha256Hex(snap),
		RenderVersion: s.RenderVersion, WordingVersion: s.WordingVersion, ContentType: "text/html; charset=utf-8",
		Content: content, ContentSHA256: sha256Hex(content), FrozenAt: s.FrozenAt, FrozenBy: userID,
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO issued_documents (doc_type, doc_id, number, snapshot_json, snapshot_sha256, render_version,
			wording_version, content_type, content, content_sha256, frozen_at, frozen_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		doc.DocType, doc.DocID, doc.Number, string(doc.SnapshotJSON), doc.SnapshotSHA256, doc.RenderVersion,
		doc.WordingVersion, doc.ContentType, doc.Content, doc.ContentSHA256, doc.FrozenAt, userID)
	if err != nil {
		return IssuedDocument{}, fmt.Errorf("store issued document: %w", err)
	}
	if doc.ID, err = res.LastInsertId(); err != nil {
		return IssuedDocument{}, fmt.Errorf("issued document id: %w", err)
	}
	return doc, nil
}

// GetIssuedDocument loads the frozen copy of an issued document.
func GetIssuedDocument(ctx context.Context, q ledger.Querier, docType string, docID int64) (IssuedDocument, error) {
	var d IssuedDocument
	var snap string
	var by sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT id, doc_type, doc_id, number, snapshot_json, snapshot_sha256, render_version, wording_version,
		        content_type, content, content_sha256, frozen_at, frozen_by
		 FROM issued_documents WHERE doc_type = ? AND doc_id = ?`, docType, docID).Scan(
		&d.ID, &d.DocType, &d.DocID, &d.Number, &snap, &d.SnapshotSHA256, &d.RenderVersion, &d.WordingVersion,
		&d.ContentType, &d.Content, &d.ContentSHA256, &d.FrozenAt, &by)
	if errors.Is(err, sql.ErrNoRows) {
		return IssuedDocument{}, ErrNoIssuedDocument
	}
	if err != nil {
		return IssuedDocument{}, fmt.Errorf("load issued document %s %d: %w", docType, docID, err)
	}
	d.SnapshotJSON = []byte(snap)
	if by.Valid {
		v := by.Int64
		d.FrozenBy = &v
	}
	return d, nil
}

// PreviewInvoiceSnapshot builds a snapshot from current records for a draft
// preview, or for a legacy invoice issued before snapshots existed (marked
// Reconstructed). It is never stored and never replaces a frozen copy.
func PreviewInvoiceSnapshot(ctx context.Context, q ledger.Querier, id int64) (DocumentSnapshot, error) {
	d, err := GetSalesInvoice(ctx, q, id)
	if err != nil {
		return DocumentSnapshot{}, err
	}
	comp, err := LoadCompanyProfile(ctx, q)
	if err != nil {
		return DocumentSnapshot{}, err
	}
	s := buildInvoiceSnapshot(d, comp, d.Contact, d.Number, "")
	s.Draft = d.Status == "draft"
	s.Reconstructed = !s.Draft
	if d.Legacy() {
		s.LegalNotes = legacyLegalNotes(d, comp.VATRegistered)
	}
	return s, nil
}

// legacyLegalNotes reproduces the pre-classification print legends.
func legacyLegalNotes(d SalesInvoiceDetail, vatRegistered bool) []LegalNote {
	t := func(key string) LegalNote { return LegalNote{Key: key, Text: i18n.T(DocumentLang, key)} }
	switch {
	case d.VATScopeReason == "outside_vat_interval":
		return []LegalNote{t("sales.outside_vat")}
	case d.VATScopeReason == "not_registered" || (!vatRegistered && d.TotalVATCents == 0):
		return []LegalNote{t("sales.print_non_vat_note")}
	case d.VATTreatment == "eu_b2b":
		return []LegalNote{t("sales.print_rc_note")}
	case d.VATTreatment == "exempt":
		return []LegalNote{t("sales.print_exempt_note")}
	}
	return nil
}

// DeliveryMethods lists the supported ways a document can be delivered.
var DeliveryMethods = []string{"email", "post", "e_invoice", "hand", "portal", "other"}

// ErrInvalidDelivery indicates a malformed delivery record or a document that is not issued.
var ErrInvalidDelivery = errors.New("invalid delivery record")

// DeliveryInput records how and when an issued document reached the customer.
type DeliveryInput struct {
	DeliveredOn string
	Method      string
	Recipient   string
	Note        string
}

// Delivery is a stored document_deliveries row.
type Delivery struct {
	ID          int64  `json:"id"`
	DocType     string `json:"doc_type"`
	DocID       int64  `json:"doc_id"`
	DeliveredOn string `json:"delivered_on"`
	Method      string `json:"method"`
	Recipient   string `json:"recipient"`
	Note        string `json:"note"`
	RecordedAt  string `json:"recorded_at"`
	RecordedBy  *int64 `json:"recorded_by,omitempty"`
}

// RecordDelivery appends a delivery record for an issued invoice or credit
// note. Issuing never records delivery; only this explicit action does.
func RecordDelivery(ctx context.Context, db *sql.DB, docType string, docID int64, in DeliveryInput, userID *int64) (int64, error) {
	in.DeliveredOn, in.Method = strings.TrimSpace(in.DeliveredOn), strings.TrimSpace(in.Method)
	in.Recipient, in.Note = strings.TrimSpace(in.Recipient), strings.TrimSpace(in.Note)
	if !validDate(in.DeliveredOn) {
		return 0, fmt.Errorf("%w: delivery date", ErrInvalidDelivery)
	}
	valid := false
	for _, m := range DeliveryMethods {
		valid = valid || m == in.Method
	}
	if !valid {
		return 0, fmt.Errorf("%w: method %q", ErrInvalidDelivery, in.Method)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin record delivery: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var number, issuedOn string
	switch docType {
	case DocTypeSalesInvoice:
		var status string
		if scanErr := tx.QueryRowContext(ctx, `SELECT COALESCE(number, ''), status, date FROM sales_invoices WHERE id = ?`, docID).Scan(&number, &status, &issuedOn); scanErr != nil {
			if errors.Is(scanErr, sql.ErrNoRows) {
				return 0, ErrSalesInvoiceNotFound
			}
			return 0, fmt.Errorf("load invoice for delivery: %w", scanErr)
		}
		if status == "draft" {
			return 0, fmt.Errorf("%w: a draft is not issued and cannot be delivered", ErrInvalidStatusTransition)
		}
	case DocTypeSalesCreditNote:
		if scanErr := tx.QueryRowContext(ctx, `SELECT number, date FROM sales_credit_notes WHERE id = ?`, docID).Scan(&number, &issuedOn); scanErr != nil {
			if errors.Is(scanErr, sql.ErrNoRows) {
				return 0, ErrCreditNoteNotFound
			}
			return 0, fmt.Errorf("load credit note for delivery: %w", scanErr)
		}
	default:
		return 0, fmt.Errorf("%w: document type %q", ErrInvalidDelivery, docType)
	}
	if in.DeliveredOn < issuedOn {
		return 0, fmt.Errorf("%w: delivery date is before the document date", ErrInvalidDelivery)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO document_deliveries (doc_type, doc_id, delivered_on, method, recipient, note, recorded_at, recorded_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		docType, docID, in.DeliveredOn, in.Method, in.Recipient, in.Note, time.Now().UTC().Format(time.RFC3339), userID)
	if err != nil {
		return 0, fmt.Errorf("insert delivery: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("delivery id: %w", err)
	}
	entity := "sales_invoices"
	if docType == DocTypeSalesCreditNote {
		entity = "sales_credit_notes"
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "document_delivered", entity, &docID, fmt.Sprintf("%s %s via %s", number, in.DeliveredOn, in.Method)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit record delivery: %w", err)
	}
	return id, nil
}

// ListDeliveries returns the delivery records of a document, oldest first.
func ListDeliveries(ctx context.Context, q ledger.Querier, docType string, docID int64) ([]Delivery, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, doc_type, doc_id, delivered_on, method, recipient, note, recorded_at, recorded_by
		 FROM document_deliveries WHERE doc_type = ? AND doc_id = ? ORDER BY delivered_on, id`, docType, docID)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		var by sql.NullInt64
		if scanErr := rows.Scan(&d.ID, &d.DocType, &d.DocID, &d.DeliveredOn, &d.Method, &d.Recipient, &d.Note, &d.RecordedAt, &by); scanErr != nil {
			return nil, fmt.Errorf("scan delivery: %w", scanErr)
		}
		if by.Valid {
			v := by.Int64
			d.RecordedBy = &v
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deliveries: %w", err)
	}
	return out, nil
}
