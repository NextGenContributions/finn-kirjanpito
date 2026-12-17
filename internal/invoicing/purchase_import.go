package invoicing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
)

var (
	// ErrImportNotFound indicates the draft has no invoice import.
	ErrImportNotFound = errors.New("this purchase draft has no imported invoice")
	// ErrImportReviewRequired indicates fields still need a person's confirmation.
	ErrImportReviewRequired = errors.New("review the imported invoice: confirm or correct every highlighted field and fill supplier, invoice date, total and currency")
	// ErrImportInvalidField indicates a reviewed value has the wrong format.
	ErrImportInvalidField = errors.New("an invoice field has an invalid value")
	// ErrImportTotals indicates net + VAT differs from the gross total.
	ErrImportTotals = errors.New("net + VAT does not equal the gross total; correct the amounts against the original")
	// ErrImportCurrency indicates a non-euro invoice.
	ErrImportCurrency = errors.New("purchases are booked in euro: convert the amounts to EUR and set the currency to EUR")
	// ErrImportDuplicate indicates a possible duplicate without an override reason.
	ErrImportDuplicate = errors.New("this invoice may already be recorded; check the listed purchases or give a reason to continue")
	// ErrImportMismatch indicates the posted purchase differs from the reviewed import.
	ErrImportMismatch = errors.New("the purchase differs from the reviewed invoice import: post the reviewed supplier, invoice number, dates and total, or correct the review first")
)

// ImportFieldError names the fields behind a review or validation failure.
type ImportFieldError struct {
	Err    error
	Fields []string
}

func (e *ImportFieldError) Error() string {
	return fmt.Sprintf("%v: %s", e.Err, strings.Join(e.Fields, ", "))
}

func (e *ImportFieldError) Unwrap() error { return e.Err }

// ImportFileDuplicateError reports that the same original is already on record.
type ImportFileDuplicateError struct {
	VoucherID, DraftID, InvoiceID int64
}

func (e *ImportFileDuplicateError) Error() string {
	switch {
	case e.InvoiceID != 0:
		return fmt.Sprintf("%v: already booked as purchase #%d", files.ErrDuplicate, e.InvoiceID)
	case e.DraftID != 0:
		return fmt.Sprintf("%v: already on purchase draft #%d", files.ErrDuplicate, e.DraftID)
	}
	return fmt.Sprintf("%v: voucher #%d", files.ErrDuplicate, e.VoucherID)
}

func (e *ImportFileDuplicateError) Unwrap() error { return files.ErrDuplicate }

// ImportField is one proposed field with its provenance and review state.
type ImportField struct {
	Field          string `json:"field"`
	ExtractedValue string `json:"extracted_value"`
	Confidence     int    `json:"confidence"`
	Snippet        string `json:"snippet"`
	Location       string `json:"location"`
	// Value and Source are empty until reviewed; Source is extracted, manual or ai_assisted.
	Value     string `json:"value"`
	Source    string `json:"source"`
	Confirmed bool   `json:"confirmed"`
}

// Current is the reviewed value, or the proposal before review.
func (f ImportField) Current() string {
	if f.Source != "" {
		return f.Value
	}
	return f.ExtractedValue
}

// Low reports a proposal the reviewer must explicitly confirm or correct.
func (f ImportField) Low() bool { return f.ExtractedValue != "" && f.Confidence < ImportLowConfidence }

// Required reports whether the field must hold a value.
func (f ImportField) Required() bool { return slices.Contains(importRequired, f.Field) }

// ImportEdit is one recorded reviewer change.
type ImportEdit struct {
	Field    string `json:"field"`
	OldValue string `json:"old_value"`
	NewValue string `json:"new_value"`
	Source   string `json:"source"`
	EditedBy int64  `json:"edited_by"`
	EditedAt string `json:"edited_at"`
}

// ImportDuplicate is an existing purchase or open import that may be the same invoice.
type ImportDuplicate struct {
	Kind         string `json:"kind"` // purchase or draft
	ID           int64  `json:"id"`
	SupplierName string `json:"supplier_name"`
	InvoiceRef   string `json:"invoice_ref"`
	Date         string `json:"date"`
	GrossCents   int64  `json:"gross_cents"`
	Match        string `json:"match"` // invoice_number or date_amount
}

// PurchaseImport is the stored proposal and review of one uploaded original.
type PurchaseImport struct {
	DraftID         int64
	VoucherID       int64
	Filename        string
	TextStatus      string
	ReviewStatus    string
	Warnings        []string
	AIAssisted      bool
	AIExtracted     bool
	DuplicateReason string
	ReviewedBy      int64
	ReviewedAt      string
	CreatedAt       string
	Fields          []ImportField
	Edits           []ImportEdit
	Duplicates      []ImportDuplicate
	// Draft state.
	DraftStatus string
	Revision    int64
	InvoiceID   int64
}

// Field returns the named field.
func (p PurchaseImport) Field(name string) ImportField {
	for _, f := range p.Fields {
		if f.Field == name {
			return f
		}
	}
	return ImportField{Field: name}
}

// Value returns the current value of a field.
func (p PurchaseImport) Value(name string) string { return p.Field(name).Current() }

// Cents parses a current amount field.
func (p PurchaseImport) Cents(name string) (int64, bool) {
	v := p.Value(name)
	if v == "" {
		return 0, false
	}
	c, err := money.ParseEUR(v)
	return c, err == nil
}

// RateBP parses the current VAT rate.
func (p PurchaseImport) RateBP() (int, bool) {
	v := p.Value(ImportVATRate)
	if v == "" {
		return 0, false
	}
	bp, err := parseRateBP(v)
	return bp, err == nil
}

// Reviewed reports whether a person saved the review.
func (p PurchaseImport) Reviewed() bool { return p.ReviewStatus == "reviewed" }

// HasText reports whether the text layer proposed anything.
func (p PurchaseImport) HasText() bool { return p.TextStatus == files.PDFTextOK }

// Open reports whether the review can still change.
func (p PurchaseImport) Open() bool { return p.DraftStatus == "draft" || p.DraftStatus == "staged" }

// ImportOwnCompanyProfile returns the buyer details to exclude from proposals.
func ImportOwnCompanyProfile(ctx context.Context, q ledger.Querier) ImportOwnCompany {
	c, err := LoadCompanyProfile(ctx, q)
	if err != nil {
		return ImportOwnCompany{}
	}
	return ImportOwnCompany{Name: c.Name, BusinessID: c.BusinessID, IBAN: c.IBAN}
}

// DocumentFieldExtractor optionally proposes invoice fields from an uploaded
// original (for example with the configured LLM provider).
type DocumentFieldExtractor func(ctx context.Context, filename string, data []byte, text files.PDFText) (map[string]string, error)

// ImportPurchaseInvoice stages one original on a new purchase draft and stores
// the deterministic text-layer proposal. Nothing is posted. Re-uploading a file
// already on record is refused with the existing draft or purchase.
func ImportPurchaseInvoice(ctx context.Context, db *sql.DB, store *files.Store, owner int64, upload files.Upload, extractors ...DocumentFieldExtractor) (int64, error) {
	if upload.Reader == nil {
		return 0, files.ErrEmptyFile
	}
	data, err := io.ReadAll(io.LimitReader(upload.Reader, files.MaxFileSize+1))
	if err != nil {
		return 0, err
	}
	if int64(len(data)) > files.MaxFileSize {
		return 0, files.ErrFileTooLarge
	}
	if len(data) == 0 {
		return 0, files.ErrEmptyFile
	}
	sum := sha256.Sum256(data)
	if err = importFileDuplicate(ctx, db, hex.EncodeToString(sum[:])); err != nil {
		return 0, err
	}
	text := files.PDFText{Status: files.PDFNoTextLayer}
	if strings.EqualFold(filepath.Ext(upload.Filename), ".pdf") {
		text = files.ExtractPDFText(data)
	}
	ext := ExtractInvoiceFields(text, ImportOwnCompanyProfile(ctx, db))
	aiExtracted := false
	if len(extractors) > 0 && extractors[0] != nil {
		fields, aiErr := extractors[0](ctx, upload.Filename, data, text)
		switch {
		case aiErr != nil:
			ext.Warnings = append(ext.Warnings, WarnAIExtractionFailed)
		case len(fields) > 0:
			aiFields := 0
			for _, name := range ImportFieldNames {
				value := strings.TrimSpace(fields[name])
				if value == "" {
					continue
				}
				ext.Fields[name] = ImportProposal{Value: value, Confidence: 65}
				aiFields++
			}
			if aiFields > 0 {
				aiExtracted = true
			}
		}
	}
	textSum := ""
	if text.Status == files.PDFTextOK {
		s := sha256.Sum256([]byte(text.Text()))
		textSum = hex.EncodeToString(s[:])
	}
	warnings, err := json.Marshal(append([]string{}, ext.Warnings...))
	if err != nil {
		return 0, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	var saved []files.Voucher
	defer func() {
		discardUncommitted(store, saved)
		_ = tx.Rollback()
	}()
	upload.Reader = bytes.NewReader(data)
	id, saved, err := stagePurchaseTx(ctx, tx, store, 0, owner, []files.Upload{upload})
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO purchase_imports(draft_id,voucher_id,text_status,extractor_version,text_sha256,warnings_json,created_by,ai_extracted)
		VALUES (?,?,?,?,?,?,?,?)`, id, saved[0].ID, ext.TextStatus, ImportExtractorVersion, textSum, string(warnings), owner, boolInt(aiExtracted)); err != nil {
		return 0, err
	}
	proposed := 0
	for _, name := range ImportFieldNames {
		f := ext.Fields[name]
		if f.Value != "" {
			proposed++
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO purchase_import_fields(draft_id,field,extracted_value,confidence,snippet,location)
			VALUES (?,?,?,?,?,?)`, id, name, f.Value, f.Confidence, f.Snippet, f.Location); err != nil {
			return 0, err
		}
	}
	if err := ledger.WriteAudit(ctx, tx, &owner, "purchase_import_extracted", "purchase_drafts", &id,
		fmt.Sprintf("voucher #%d text=%s fields=%d extractor=v%d", saved[0].ID, ext.TextStatus, proposed, ImportExtractorVersion)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	saved = nil
	return id, nil
}

func importFileDuplicate(ctx context.Context, q ledger.Querier, hash string) error {
	var e ImportFileDuplicateError
	err := q.QueryRowContext(ctx, `SELECT v.id, COALESCE(p.draft_id,0), COALESCE(d.invoice_id,(SELECT MIN(id) FROM purchase_invoices WHERE voucher_id=v.id),0)
		FROM vouchers v LEFT JOIN purchase_documents p ON p.voucher_id=v.id LEFT JOIN purchase_drafts d ON d.id=p.draft_id
		WHERE v.sha256=? AND p.removed_at IS NULL ORDER BY v.id LIMIT 1`, hash).Scan(&e.VoucherID, &e.DraftID, &e.InvoiceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &e
}

// GetPurchaseImport loads an import on one of the owner's drafts, with duplicate candidates.
func GetPurchaseImport(ctx context.Context, q ledger.Querier, draftID, owner int64) (PurchaseImport, error) {
	d, err := GetPurchaseDraft(ctx, q, draftID, owner)
	if err != nil {
		return PurchaseImport{}, err
	}
	p, err := loadImport(ctx, q, draftID)
	if err != nil {
		return p, err
	}
	p.DraftStatus, p.Revision, p.InvoiceID = d.Status, d.Revision, d.InvoiceID
	p.Duplicates, err = findImportDuplicates(ctx, q, draftID, p.InvoiceID, p.Value)
	return p, err
}

func loadImport(ctx context.Context, q ledger.Querier, draftID int64) (PurchaseImport, error) {
	p := PurchaseImport{DraftID: draftID}
	var warnings string
	var ai int
	err := q.QueryRowContext(ctx, `SELECT i.voucher_id, v.filename, i.text_status, i.review_status, i.warnings_json, i.ai_assisted, i.duplicate_reason,
		COALESCE(i.reviewed_by,0), COALESCE(i.reviewed_at,''), i.created_at, i.ai_extracted
		FROM purchase_imports i JOIN vouchers v ON v.id=i.voucher_id WHERE i.draft_id=?`, draftID).
		Scan(&p.VoucherID, &p.Filename, &p.TextStatus, &p.ReviewStatus, &warnings, &ai, &p.DuplicateReason, &p.ReviewedBy, &p.ReviewedAt, &p.CreatedAt, &p.AIExtracted)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrImportNotFound
	}
	if err != nil {
		return p, err
	}
	p.AIAssisted = ai == 1
	if err = json.Unmarshal([]byte(warnings), &p.Warnings); err != nil {
		return p, err
	}
	rows, err := q.QueryContext(ctx, `SELECT field, extracted_value, confidence, snippet, location, value, source, confirmed
		FROM purchase_import_fields WHERE draft_id=?`, draftID)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	byName := map[string]ImportField{}
	for rows.Next() {
		var f ImportField
		var confirmed int
		if err = rows.Scan(&f.Field, &f.ExtractedValue, &f.Confidence, &f.Snippet, &f.Location, &f.Value, &f.Source, &confirmed); err != nil {
			return p, err
		}
		f.Confirmed = confirmed == 1
		byName[f.Field] = f
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	for _, name := range ImportFieldNames {
		f, ok := byName[name]
		if !ok {
			f = ImportField{Field: name}
		}
		p.Fields = append(p.Fields, f)
	}
	edits, err := q.QueryContext(ctx, `SELECT field, old_value, new_value, source, edited_by, edited_at FROM purchase_import_edits WHERE draft_id=? ORDER BY id`, draftID)
	if err != nil {
		return p, err
	}
	defer edits.Close()
	for edits.Next() {
		var e ImportEdit
		if err := edits.Scan(&e.Field, &e.OldValue, &e.NewValue, &e.Source, &e.EditedBy, &e.EditedAt); err != nil {
			return p, err
		}
		p.Edits = append(p.Edits, e)
	}
	return p, edits.Err()
}

// PurchaseImportForInvoice returns the provenance of a posted purchase, if it was imported.
func PurchaseImportForInvoice(ctx context.Context, q ledger.Querier, invoiceID int64) (*PurchaseImport, error) {
	var draftID int64
	err := q.QueryRowContext(ctx, `SELECT d.id FROM purchase_drafts d JOIN purchase_imports i ON i.draft_id=d.id WHERE d.invoice_id=?`, invoiceID).Scan(&draftID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := loadImport(ctx, q, draftID)
	if err != nil {
		return nil, err
	}
	p.DraftStatus, p.InvoiceID = "posted", invoiceID
	return &p, nil
}

// findImportDuplicates lists purchases (and other open imports) with the same
// supplier and invoice number, the same supplier, date and gross, or the same
// invoice number and gross under a differently spelt supplier.
func findImportDuplicates(ctx context.Context, q ledger.Querier, draftID, ownInvoiceID int64, value func(string) string) ([]ImportDuplicate, error) {
	supplier := normName(value(ImportSupplierName))
	ref := strings.ToLower(strings.TrimSpace(value(ImportInvoiceNumber)))
	date := value(ImportInvoiceDate)
	gross, gerr := money.ParseEUR(value(ImportGrossTotal))
	hasGross := gerr == nil && value(ImportGrossTotal) != ""
	if supplier == "" && ref == "" {
		return nil, nil
	}
	match := func(name, invRef, d string, g int64, gok bool) string {
		sameSupplier := supplier != "" && normName(name) == supplier
		sameRef := ref != "" && strings.ToLower(strings.TrimSpace(invRef)) == ref
		sameAmount := hasGross && gok && g == gross
		switch {
		case sameSupplier && sameRef:
			return "invoice_number"
		case sameSupplier && date != "" && d == date && sameAmount:
			return "date_amount"
		case sameRef && sameAmount:
			return "invoice_number"
		}
		return ""
	}
	var out []ImportDuplicate
	rows, err := q.QueryContext(ctx, `SELECT id, supplier_name, invoice_ref, date, total_gross_cents FROM purchase_invoices
		WHERE status <> 'reversed' AND id <> ? AND (lower(trim(invoice_ref)) = ? OR date = ? OR total_gross_cents = ?) ORDER BY id`,
		ownInvoiceID, ref, date, gross)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d ImportDuplicate
		if err = rows.Scan(&d.ID, &d.SupplierName, &d.InvoiceRef, &d.Date, &d.GrossCents); err != nil {
			return nil, err
		}
		if d.Match = match(d.SupplierName, d.InvoiceRef, d.Date, d.GrossCents, true); d.Match != "" {
			d.Kind = "purchase"
			out = append(out, d)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	others, err := q.QueryContext(ctx, `SELECT f.draft_id, f.field, CASE WHEN f.source <> '' THEN f.value ELSE f.extracted_value END
		FROM purchase_import_fields f JOIN purchase_drafts d ON d.id=f.draft_id
		WHERE d.status IN ('draft','staged') AND f.draft_id <> ? AND f.field IN (?,?,?,?) ORDER BY f.draft_id`,
		draftID, ImportSupplierName, ImportInvoiceNumber, ImportInvoiceDate, ImportGrossTotal)
	if err != nil {
		return nil, err
	}
	defer others.Close()
	values := map[int64]map[string]string{}
	var ids []int64
	for others.Next() {
		var id int64
		var field, v string
		if err := others.Scan(&id, &field, &v); err != nil {
			return nil, err
		}
		if values[id] == nil {
			values[id] = map[string]string{}
			ids = append(ids, id)
		}
		values[id][field] = v
	}
	if err := others.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		v := values[id]
		g, gerr := money.ParseEUR(v[ImportGrossTotal])
		d := ImportDuplicate{Kind: "draft", ID: id, SupplierName: v[ImportSupplierName], InvoiceRef: v[ImportInvoiceNumber], Date: v[ImportInvoiceDate], GrossCents: g}
		if d.Match = match(d.SupplierName, d.InvoiceRef, d.Date, g, gerr == nil); d.Match != "" {
			out = append(out, d)
		}
	}
	return out, nil
}

// ImportReviewInput is a person's review of an imported invoice. Values holds
// the reviewed value per field (omitted fields keep their current value);
// Confirmed lists low-confidence fields accepted unchanged after checking.
type ImportReviewInput struct {
	DraftID         int64             `json:"draft_id"`
	Revision        int64             `json:"revision"`
	Values          map[string]string `json:"values"`
	Confirmed       []string          `json:"confirmed"`
	DuplicateReason string            `json:"duplicate_reason"`
	// AIAssisted marks values supplied through the in-app assistant.
	AIAssisted bool `json:"-"`
}

func parseRateBP(v string) (int, error) {
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "%"))
	c, err := money.ParseEUR(v)
	if err != nil || c < 0 || c > 10000 || !knownRate(int(c)) {
		return 0, ErrImportInvalidField
	}
	return int(c), nil
}

func parseImportDate(v string) (string, error) {
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		return t.Format(time.DateOnly), nil
	}
	if hits := findDates(v); len(hits) == 1 && hits[0].conf >= 70 && strings.TrimSpace(v) != "" {
		return hits[0].iso, nil
	}
	return "", ErrImportInvalidField
}

// NormalizeImportValue validates one reviewed value and returns its canonical form.
func NormalizeImportValue(field, raw string) (string, error) {
	v := strings.Join(strings.Fields(raw), " ")
	if v == "" {
		return "", nil
	}
	switch field {
	case ImportSupplierName:
		if len([]rune(v)) > 200 {
			return "", ErrImportInvalidField
		}
		return v, nil
	case ImportInvoiceNumber:
		if len([]rune(v)) > 100 {
			return "", ErrImportInvalidField
		}
		return v, nil
	case ImportBusinessID:
		c := strings.ToUpper(strings.ReplaceAll(v, " ", ""))
		if len(c) == 10 && strings.HasPrefix(c, "FI") {
			c = c[2:9] + "-" + c[9:]
		}
		if !BusinessIDValid(c) {
			return "", ErrImportInvalidField
		}
		return c, nil
	case ImportInvoiceDate, ImportDueDate:
		return parseImportDate(v)
	case ImportCurrency:
		c := strings.ToUpper(v)
		if c == "€" {
			c = "EUR"
		}
		if len(c) != 3 || strings.Trim(c, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			return "", ErrImportInvalidField
		}
		return c, nil
	case ImportNetTotal, ImportVATTotal, ImportGrossTotal:
		c, err := money.ParseEUR(v)
		if err != nil || c < 0 {
			return "", ErrImportInvalidField
		}
		return FormatImportAmount(c), nil
	case ImportVATRate:
		bp, err := parseRateBP(v)
		if err != nil {
			return "", err
		}
		return FormatImportRate(bp), nil
	case ImportIBAN:
		iban, err := payment.NormalizeIBAN(v)
		if err != nil {
			return "", ErrImportInvalidField
		}
		return iban, nil
	case ImportReference:
		ref, err := payment.NormalizeReference(v)
		if err != nil {
			return "", ErrImportInvalidField
		}
		return ref, nil
	}
	return "", ErrImportInvalidField
}

// ReviewPurchaseImport saves a person's review of the proposal on an open
// draft. It validates every value, requires low-confidence proposals to be
// confirmed or corrected, refuses unreconciled totals and unexplained
// duplicates, records each change with its source and bumps the draft
// revision. It never posts.
func ReviewPurchaseImport(ctx context.Context, db *sql.DB, owner int64, in ImportReviewInput) (PurchaseImport, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return PurchaseImport{}, err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := GetPurchaseImport(ctx, tx, in.DraftID, owner)
	if err != nil {
		return p, err
	}
	if !p.Open() || in.Revision != p.Revision {
		return p, ErrEvidenceStale
	}
	for name := range in.Values {
		if !slices.Contains(ImportFieldNames, name) {
			return p, &ImportFieldError{ErrImportInvalidField, []string{name}}
		}
	}
	next := map[string]string{}
	var invalid, unreviewed, missing []string
	for _, f := range p.Fields {
		raw, given := in.Values[f.Field]
		if !given {
			raw = f.Current()
		}
		v, normErr := NormalizeImportValue(f.Field, raw)
		if normErr != nil {
			invalid = append(invalid, f.Field)
			continue
		}
		next[f.Field] = v
		if f.Low() && v == f.ExtractedValue && (f.Source == "" || !f.Confirmed) && !slices.Contains(in.Confirmed, f.Field) {
			unreviewed = append(unreviewed, f.Field)
		}
		if v == "" && f.Required() {
			missing = append(missing, f.Field)
		}
	}
	if len(invalid) > 0 {
		return p, &ImportFieldError{ErrImportInvalidField, invalid}
	}
	if len(unreviewed) > 0 || len(missing) > 0 {
		return p, &ImportFieldError{ErrImportReviewRequired, append(unreviewed, missing...)}
	}
	if next[ImportCurrency] != "EUR" {
		return p, &ImportFieldError{ErrImportCurrency, []string{ImportCurrency}}
	}
	cents := func(name string) (int64, bool) {
		if next[name] == "" {
			return 0, false
		}
		c, parseErr := money.ParseEUR(next[name])
		return c, parseErr == nil
	}
	gross, _ := cents(ImportGrossTotal)
	net, okN := cents(ImportNetTotal)
	vat, okV := cents(ImportVATTotal)
	if okN && okV && net+vat != gross || okN && !okV && net != gross || !okN && okV && vat > gross {
		return p, &ImportFieldError{ErrImportTotals, []string{ImportNetTotal, ImportVATTotal, ImportGrossTotal}}
	}
	if next[ImportDueDate] != "" && next[ImportDueDate] < next[ImportInvoiceDate] {
		return p, &ImportFieldError{ErrImportInvalidField, []string{ImportDueDate}}
	}
	dups, err := findImportDuplicates(ctx, tx, in.DraftID, 0, func(name string) string { return next[name] })
	if err != nil {
		return p, err
	}
	reason := strings.TrimSpace(in.DuplicateReason)
	if len([]rune(reason)) > 500 {
		return p, &ImportFieldError{ErrImportInvalidField, []string{"duplicate_reason"}}
	}
	if len(dups) > 0 && reason == "" {
		p.Duplicates = dups
		return p, ErrImportDuplicate
	}
	if len(dups) == 0 {
		reason = ""
	}
	editSource := "manual"
	if in.AIAssisted {
		editSource = "ai_assisted"
	}
	changed := 0
	for _, f := range p.Fields {
		v := next[f.Field]
		source := editSource
		if v == f.ExtractedValue && v != "" {
			source = "extracted"
		}
		if v == "" && f.ExtractedValue == "" {
			source = "manual"
		}
		confirmed := f.Low() && v == f.ExtractedValue
		if v != f.Current() {
			changed++
			if _, err := tx.ExecContext(ctx, `INSERT INTO purchase_import_edits(draft_id,field,old_value,new_value,source,edited_by) VALUES (?,?,?,?,?,?)`,
				in.DraftID, f.Field, f.Current(), v, editSource, owner); err != nil {
				return p, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE purchase_import_fields SET value=?, source=?, confirmed=? WHERE draft_id=? AND field=?`,
			v, source, boolInt(confirmed), in.DraftID, f.Field); err != nil {
			return p, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_imports SET review_status='reviewed', reviewed_by=?, reviewed_at=?, duplicate_reason=?,
		ai_assisted=MAX(ai_assisted,?) WHERE draft_id=?`, owner, time.Now().UTC().Format(time.RFC3339), reason, boolInt(in.AIAssisted), in.DraftID); err != nil {
		return p, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_drafts SET revision=revision+1 WHERE id=?`, in.DraftID); err != nil {
		return p, err
	}
	summary := fmt.Sprintf("supplier=%q invoice=%q date=%s gross=%s changed=%d", next[ImportSupplierName], next[ImportInvoiceNumber],
		next[ImportInvoiceDate], next[ImportGrossTotal], changed)
	if in.AIAssisted {
		summary += " ai_assisted"
	}
	if err := ledger.WriteAudit(ctx, tx, &owner, "purchase_import_reviewed", "purchase_drafts", &in.DraftID, summary); err != nil {
		return p, err
	}
	if reason != "" {
		var ids []string
		for _, d := range dups {
			ids = append(ids, d.Kind+" #"+strconv.FormatInt(d.ID, 10))
		}
		if err := ledger.WriteAudit(ctx, tx, &owner, "purchase_import_duplicate_override", "purchase_drafts", &in.DraftID,
			strings.Join(ids, ", ")+": "+reason); err != nil {
			return p, err
		}
	}
	if err := tx.Commit(); err != nil {
		return p, err
	}
	return GetPurchaseImport(ctx, db, in.DraftID, owner)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// checkImportReview binds posting an imported draft to its reviewed values.
func checkImportReview(ctx context.Context, tx *sql.Tx, draftID int64, in PurchaseInvoiceInput, grossCents int64) error {
	p, err := loadImport(ctx, tx, draftID)
	if errors.Is(err, ErrImportNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !p.Reviewed() {
		return ErrImportReviewRequired
	}
	var diff []string
	same := func(a, b string) bool {
		return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
	}
	if !same(in.SupplierName, p.Value(ImportSupplierName)) {
		diff = append(diff, ImportSupplierName)
	}
	if v := p.Value(ImportInvoiceNumber); v != "" && !same(in.InvoiceRef, v) {
		diff = append(diff, ImportInvoiceNumber)
	}
	if in.Date != p.Value(ImportInvoiceDate) {
		diff = append(diff, ImportInvoiceDate)
	}
	if v := p.Value(ImportDueDate); v != "" && in.DueDate != v {
		diff = append(diff, ImportDueDate)
	}
	if g, ok := p.Cents(ImportGrossTotal); !ok || g != grossCents {
		diff = append(diff, ImportGrossTotal)
	}
	if len(diff) > 0 {
		return &ImportFieldError{ErrImportMismatch, diff}
	}
	dups, err := findImportDuplicates(ctx, tx, draftID, 0, p.Value)
	if err != nil {
		return err
	}
	for _, d := range dups {
		if d.Kind == "purchase" && p.DuplicateReason == "" {
			return ErrImportDuplicate
		}
	}
	return nil
}
