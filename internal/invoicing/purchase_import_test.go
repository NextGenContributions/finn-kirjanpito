package invoicing

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files/pdftest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
)

var testOwnCompany = ImportOwnCompany{Name: "Test Oy", BusinessID: "1234567-1"}

func testInvoiceLines(t *testing.T, number, gross string) []string {
	t.Helper()
	ref, err := payment.DomesticReference("1234")
	if err != nil {
		t.Fatal(err)
	}
	return []string{
		"Esimerkki Tarvike Oy",
		"Y-tunnus 2345678-0",
		"LASKU",
		"Laskun numero\t" + number,
		"Laskun päivämäärä\t15.01.2026",
		"Eräpäivä\t29.01.2026",
		"Asiakas",
		"Test Oy",
		"Testikatu 1, 00100 Helsinki",
		"Kuvaus\tYhteensä",
		"Toimistotarvikkeet\t" + gross + " €",
		"Veroton yhteensä\t100,00 €",
		"ALV 25,5 %\t25,50 €",
		"Maksettava yhteensä\t" + gross + " €",
		"IBAN\tFI21 1234 5600 0007 85",
		"Viitenumero\t" + ref,
	}
}

func TestExtractInvoiceFieldsFromTextLayer(t *testing.T) {
	ref, _ := payment.DomesticReference("1234")
	text := files.ExtractPDFText(pdftest.TextPDF(pdftest.Options{Compress: true}, testInvoiceLines(t, "2026-117", "125,50")...))
	ext := ExtractInvoiceFields(text, testOwnCompany)
	want := map[string]string{
		ImportSupplierName: "Esimerkki Tarvike Oy", ImportBusinessID: "2345678-0", ImportInvoiceNumber: "2026-117",
		ImportInvoiceDate: "2026-01-15", ImportDueDate: "2026-01-29", ImportCurrency: "EUR",
		ImportNetTotal: "100.00", ImportVATTotal: "25.50", ImportGrossTotal: "125.50", ImportVATRate: "25.5",
		ImportIBAN: "FI2112345600000785", ImportReference: ref,
	}
	for _, name := range ImportFieldNames {
		got := ext.Fields[name]
		if got.Value != want[name] || got.Confidence < ImportLowConfidence || got.Snippet == "" || !strings.HasPrefix(got.Location, "p1:l") {
			t.Errorf("%s: %+v, want %q", name, got, want[name])
		}
	}
	if !strings.Contains(ext.Fields[ImportGrossTotal].Snippet, "Maksettava yhteensä 125,50") || len(ext.Warnings) != 0 {
		t.Fatalf("gross source or warnings: %+v %v", ext.Fields[ImportGrossTotal], ext.Warnings)
	}

	// Totals that do not reconcile are flagged, never corrected.
	bad := ExtractInvoiceFields(files.ExtractPDFText(pdftest.TextPDF(pdftest.Options{}, testInvoiceLines(t, "2026-118", "130,00")...)), testOwnCompany)
	if !slices.Contains(bad.Warnings, WarnTotalsMismatch) || bad.Fields[ImportGrossTotal].Value != "130.00" {
		t.Fatalf("mismatch: %v %+v", bad.Warnings, bad.Fields[ImportGrossTotal])
	}
	for _, f := range []string{ImportNetTotal, ImportVATTotal, ImportGrossTotal} {
		if bad.Fields[f].Confidence >= ImportLowConfidence {
			t.Fatalf("%s not lowered: %+v", f, bad.Fields[f])
		}
	}

	// A scanned original proposes nothing, in particular no numbers.
	scanned := ExtractInvoiceFields(files.ExtractPDFText(pdftest.ScannedPDF()), testOwnCompany)
	if scanned.TextStatus != files.PDFNoTextLayer || len(scanned.Fields) != 0 {
		t.Fatalf("scanned: %+v", scanned)
	}
}

func TestExtractInvoiceFieldsEnglishAndAmbiguous(t *testing.T) {
	text := files.ExtractPDFText(pdftest.TextPDF(pdftest.Options{},
		"Invoice", "Cloudy Ltd", "Bill to: Test Oy", "Invoice no: INV-0042", "Date: 03/04/2026",
		"Subtotal 200.00", "VAT 25.5% 51.00", "Total due EUR 251.00"))
	ext := ExtractInvoiceFields(text, testOwnCompany)
	if ext.Fields[ImportInvoiceNumber].Value != "INV-0042" || ext.Fields[ImportGrossTotal].Value != "251.00" || ext.Fields[ImportSupplierName].Value != "Cloudy Ltd" {
		t.Fatalf("english: %+v", ext.Fields)
	}
	if d := ext.Fields[ImportInvoiceDate]; d.Value != "2026-04-03" || d.Confidence >= ImportLowConfidence || !slices.Contains(ext.Warnings, WarnAmbiguousDate) {
		t.Fatalf("ambiguous date must be low confidence: %+v %v", d, ext.Warnings)
	}
}

func importFixture(t *testing.T, lines ...string) files.Upload {
	t.Helper()
	return files.Upload{Filename: "invoice.pdf", Reader: strings.NewReader(string(pdftest.TextPDF(pdftest.Options{Compress: true}, lines...)))}
}

func TestPurchaseImportReviewDuplicateAndPosting(t *testing.T) {
	ctx := t.Context()
	db := setupCompanyDB(t, true)
	store := files.NewStore(t.TempDir())
	owner := reviewer(t, db)
	expense, err := ledger.GetAccountByCode(ctx, db, "5000")
	if err != nil {
		t.Fatal(err)
	}
	lines := testInvoiceLines(t, "2026-117", "125,50")
	draftID, err := ImportPurchaseInvoice(ctx, db, store, owner, importFixture(t, lines...))
	if err != nil {
		t.Fatal(err)
	}
	var invoices, entries int
	count := func() {
		t.Helper()
		if scanErr := db.QueryRow(`SELECT (SELECT COUNT(*) FROM purchase_invoices),(SELECT COUNT(*) FROM journal_entries)`).Scan(&invoices, &entries); scanErr != nil {
			t.Fatal(scanErr)
		}
	}
	count()
	if invoices != 0 || entries != 0 {
		t.Fatalf("import must not post: %d %d", invoices, entries)
	}
	imp, err := GetPurchaseImport(ctx, db, draftID, owner)
	if err != nil || imp.ReviewStatus != "pending" || imp.DraftStatus != "staged" || imp.Value(ImportGrossTotal) != "125.50" || imp.Field(ImportGrossTotal).Source != "" {
		t.Fatalf("stored import: %+v %v", imp, err)
	}

	// Same file again: refused and pointed to the existing draft.
	var dupErr *ImportFileDuplicateError
	if _, err = ImportPurchaseInvoice(ctx, db, store, owner, importFixture(t, lines...)); !errors.As(err, &dupErr) || dupErr.DraftID != draftID || !errors.Is(err, files.ErrDuplicate) {
		t.Fatalf("re-upload: %v", err)
	}

	d, err := GetPurchaseDraft(ctx, db, draftID, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err = ReviewPurchaseDocument(ctx, db, store, draftID, d.Documents[0].ID, owner, false); err != nil {
		t.Fatal(err)
	}
	post := func(gross int64, invoiceRef string) (int64, error) {
		d, draftErr := GetPurchaseDraft(ctx, db, draftID, owner)
		if draftErr != nil {
			t.Fatal(draftErr)
		}
		return CreatePurchaseInvoice(ctx, db, PurchaseInvoiceInput{PurchaseEvidence: d.PurchaseEvidence, Store: store,
			SupplierName: "Esimerkki Tarvike Oy", InvoiceRef: invoiceRef, Date: "2026-01-15", DueDate: "2026-01-29", VATTreatment: "domestic",
			Lines: []PurchaseLineInput{{Description: "Toimistotarvikkeet", AccountID: expense.ID, QtyMilli: 1000, UnitPriceCents: gross, VATRateBP: 2550}}}, &owner)
	}
	if _, err = post(10000, "2026-117"); !errors.Is(err, ErrImportReviewRequired) {
		t.Fatalf("post before review: %v", err)
	}

	imp, err = GetPurchaseImport(ctx, db, draftID, owner)
	if err != nil {
		t.Fatal(err)
	}
	imp, err = ReviewPurchaseImport(ctx, db, owner, ImportReviewInput{DraftID: draftID, Revision: imp.Revision,
		Values: map[string]string{ImportSupplierName: " Esimerkki  Tarvike Oy ", ImportDueDate: "29.1.2026"}})
	if err != nil {
		t.Fatal(err)
	}
	if !imp.Reviewed() || imp.Field(ImportSupplierName).Source != "extracted" || imp.Field(ImportGrossTotal).Source != "extracted" || len(imp.Edits) != 0 {
		t.Fatalf("accepted review: %+v", imp)
	}
	if _, err = post(10100, "2026-117"); !errors.Is(err, ErrImportMismatch) {
		t.Fatalf("post with different total: %v", err)
	}
	if _, err = post(10000, "2026-999"); !errors.Is(err, ErrImportMismatch) {
		t.Fatalf("post with different invoice number: %v", err)
	}
	invoiceID, err := post(10000, "2026-117")
	if err != nil {
		t.Fatal(err)
	}
	if prov, provErr := PurchaseImportForInvoice(ctx, db, invoiceID); provErr != nil || prov == nil || prov.Value(ImportIBAN) != "FI2112345600000785" {
		t.Fatalf("provenance: %+v %v", prov, provErr)
	}
	if _, err = db.Exec(`UPDATE purchase_import_fields SET value='x' WHERE draft_id=?`, draftID); err == nil {
		t.Fatal("posted provenance changed")
	}
	if _, err = db.Exec(`DELETE FROM purchase_import_fields WHERE draft_id=?`, draftID); err == nil {
		t.Fatal("provenance deleted")
	}

	// A second original of the same supplier invoice is flagged against the posted purchase.
	second := append(slices.Clone(lines), "Kopio")
	dupDraft, err := ImportPurchaseInvoice(ctx, db, store, owner, importFixture(t, second...))
	if err != nil {
		t.Fatal(err)
	}
	imp, err = GetPurchaseImport(ctx, db, dupDraft, owner)
	if err != nil || len(imp.Duplicates) != 1 || imp.Duplicates[0].ID != invoiceID || imp.Duplicates[0].Match != "invoice_number" {
		t.Fatalf("duplicate candidates: %+v %v", imp.Duplicates, err)
	}
	review := ImportReviewInput{DraftID: dupDraft, Revision: imp.Revision}
	if _, err = ReviewPurchaseImport(ctx, db, owner, review); !errors.Is(err, ErrImportDuplicate) {
		t.Fatalf("duplicate without reason: %v", err)
	}
	review.DuplicateReason = "Supplier re-sent the invoice with a corrected delivery"
	review.Values = map[string]string{ImportSupplierName: "Esimerkki Tarvike Oy (Helsinki)"}
	if imp, err = ReviewPurchaseImport(ctx, db, owner, review); err != nil {
		t.Fatal(err)
	}
	if f := imp.Field(ImportSupplierName); f.Source != "manual" || f.ExtractedValue != "Esimerkki Tarvike Oy" || len(imp.Edits) != 1 ||
		imp.Edits[0].OldValue != "Esimerkki Tarvike Oy" || imp.Edits[0].EditedBy != owner || imp.DuplicateReason == "" {
		t.Fatalf("edit provenance: %+v %+v", f, imp.Edits)
	}
	var overrides int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='purchase_import_duplicate_override'`).Scan(&overrides); err != nil || overrides != 1 {
		t.Fatalf("override audit: %d %v", overrides, err)
	}
}

func TestPurchaseImportLowConfidenceAndScanned(t *testing.T) {
	ctx := t.Context()
	db := setupCompanyDB(t, true)
	store := files.NewStore(t.TempDir())
	owner := reviewer(t, db)
	draftID, err := ImportPurchaseInvoice(ctx, db, store, owner, importFixture(t, testInvoiceLines(t, "2026-200", "130,00")...))
	if err != nil {
		t.Fatal(err)
	}
	imp, err := GetPurchaseImport(ctx, db, draftID, owner)
	if err != nil || !slices.Contains(imp.Warnings, WarnTotalsMismatch) || !imp.Field(ImportGrossTotal).Low() {
		t.Fatalf("low confidence: %+v %v", imp, err)
	}
	var fe *ImportFieldError
	_, err = ReviewPurchaseImport(ctx, db, owner, ImportReviewInput{DraftID: draftID, Revision: imp.Revision})
	if !errors.As(err, &fe) || !errors.Is(err, ErrImportReviewRequired) || !slices.Contains(fe.Fields, ImportGrossTotal) {
		t.Fatalf("unconfirmed low confidence: %v", err)
	}
	// Confirming the inconsistent figures is not enough: the totals must reconcile.
	_, err = ReviewPurchaseImport(ctx, db, owner, ImportReviewInput{DraftID: draftID, Revision: imp.Revision,
		Confirmed: []string{ImportNetTotal, ImportVATTotal, ImportGrossTotal}})
	if !errors.Is(err, ErrImportTotals) {
		t.Fatalf("unreconciled totals: %v", err)
	}
	imp, err = ReviewPurchaseImport(ctx, db, owner, ImportReviewInput{DraftID: draftID, Revision: imp.Revision,
		Values: map[string]string{ImportGrossTotal: "125,50"}, Confirmed: []string{ImportNetTotal, ImportVATTotal}})
	if err != nil {
		t.Fatal(err)
	}
	if f := imp.Field(ImportGrossTotal); f.Source != "manual" || f.Value != "125.50" || f.ExtractedValue != "130.00" || f.Snippet == "" {
		t.Fatalf("corrected field: %+v", f)
	}
	if f := imp.Field(ImportNetTotal); f.Source != "extracted" || !f.Confirmed {
		t.Fatalf("confirmed field: %+v", f)
	}

	scanned, err := ImportPurchaseInvoice(ctx, db, store, owner, files.Upload{Filename: "scan.pdf", Reader: strings.NewReader(string(pdftest.ScannedPDF()))})
	if err != nil {
		t.Fatal(err)
	}
	imp, err = GetPurchaseImport(ctx, db, scanned, owner)
	if err != nil || imp.TextStatus != files.PDFNoTextLayer || imp.HasText() {
		t.Fatalf("scanned import: %+v %v", imp, err)
	}
	for _, f := range imp.Fields {
		if f.ExtractedValue != "" || f.Confidence != 0 {
			t.Fatalf("scanned proposed %+v", f)
		}
	}
	_, err = ReviewPurchaseImport(ctx, db, owner, ImportReviewInput{DraftID: scanned, Revision: imp.Revision})
	if !errors.As(err, &fe) || len(fe.Fields) != 4 {
		t.Fatalf("scanned review requires manual entry: %v", err)
	}
	imp, err = ReviewPurchaseImport(ctx, db, owner, ImportReviewInput{DraftID: scanned, Revision: imp.Revision, Values: map[string]string{
		ImportSupplierName: "Paperi Oy", ImportInvoiceDate: "2026-02-01", ImportGrossTotal: "10", ImportCurrency: "eur"}})
	if err != nil || imp.Field(ImportGrossTotal).Source != "manual" || imp.Value(ImportCurrency) != "EUR" || len(imp.Edits) != 4 {
		t.Fatalf("manual entry: %+v %v", imp, err)
	}
}

func TestImportDocumentProcessingOverlaysProviderFields(t *testing.T) {
	ctx := t.Context()
	database := setupCompanyDB(t, true)
	store := files.NewStore(t.TempDir())
	owner := reviewer(t, database)

	propose := func(context context.Context, filename string, data []byte, text files.PDFText) (map[string]string, error) {
		return map[string]string{
			ImportSupplierName: "AI Supplier Oy", ImportBusinessID: "2345678-0",
			ImportInvoiceNumber: "AI-1", ImportInvoiceDate: "2026-01-15", ImportDueDate: "2026-01-29",
			ImportCurrency: "EUR", ImportNetTotal: "100.00", ImportVATTotal: "25.50", ImportGrossTotal: "125.50",
			ImportVATRate: "25.5", ImportIBAN: "FI2112345600000785",
		}, nil
	}
	lines := testInvoiceLines(t, "2026-301", "125,50")
	draftID, err := ImportPurchaseInvoice(ctx, database, store, owner, importFixture(t, lines...), propose)
	if err != nil {
		t.Fatal(err)
	}
	imp, err := GetPurchaseImport(ctx, database, draftID, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !imp.AIExtracted || imp.Field(ImportSupplierName).ExtractedValue != "AI Supplier Oy" ||
		imp.Field(ImportGrossTotal).ExtractedValue != "125.50" {
		t.Fatalf("AI proposal not applied: %+v", imp)
	}
	if imp.Field(ImportSupplierName).Confidence >= ImportLowConfidence {
		t.Fatalf("AI fields must stay low-confidence: %d", imp.Field(ImportSupplierName).Confidence)
	}

	fail := func(context context.Context, filename string, data []byte, text files.PDFText) (map[string]string, error) {
		return nil, errors.New("provider unavailable")
	}
	failedID, err := ImportPurchaseInvoice(ctx, database, store, owner,
		importFixture(t, testInvoiceLines(t, "2026-302", "125,50")...), fail)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := GetPurchaseImport(ctx, database, failedID, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(failed.Warnings, WarnAIExtractionFailed) || failed.Field(ImportSupplierName).ExtractedValue != "Esimerkki Tarvike Oy" {
		t.Fatalf("failure must fall back to local extraction: %+v", failed)
	}
}
