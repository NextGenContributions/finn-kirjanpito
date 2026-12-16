package invoicing

import (
	"context"
	"errors"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func issuedInvoiceDocument(t *testing.T, q ledger.Querier, id int64) (IssuedDocument, DocumentSnapshot) {
	t.Helper()
	doc, err := GetIssuedDocument(context.Background(), q, DocTypeSalesInvoice, id)
	if err != nil {
		t.Fatalf("GetIssuedDocument: %v", err)
	}
	snap, err := doc.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return doc, snap
}

func hasFieldError(err error, field, problem string) bool {
	ve, ok := AsIssueValidationError(err)
	if !ok {
		return false
	}
	for _, f := range ve.Fields {
		if f.Field == field && f.Problem == problem {
			return true
		}
	}
	return false
}

func TestIssuedCopyIdenticalAfterBuyerAndSellerEdits(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	cid, err := CreateContact(ctx, sqlDB, ContactInput{Type: "customer", Name: "Alkuperäinen Oy", BusinessID: "2345678-0",
		Email: "ap@alkuperainen.fi", Address: "Vanhakatu 1, 00100 Helsinki"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := issueSale(t, sqlDB, SalesInvoiceInput{ContactID: &cid, CustomerName: "Alkuperäinen Oy", Date: "2026-02-10", SupplyDate: "2026-02-03",
		Lines: []SalesLineInput{{Description: "Työ", QtyMilli: 2000, UnitPriceCents: 300_00, VATRateBP: 2550}}})
	before, snap := issuedInvoiceDocument(t, sqlDB, d.ID)
	if !before.ContentIntact() || !before.Reproducible() {
		t.Fatal("fresh issued copy must be intact and reproducible")
	}
	if snap.Seller.Name != "Test Oy" || snap.Seller.VATNumber != "FI12345671" || snap.Buyer.Name != "Alkuperäinen Oy" ||
		snap.Buyer.Address != "Vanhakatu 1, 00100 Helsinki" || snap.SupplyDate != "2026-02-03" || snap.TaxPoint != "2026-02-10" ||
		snap.Number != d.Number || snap.TotalGrossCents != 753_00 || len(snap.VATBreakdown) != 1 || snap.FrozenAt == "" {
		t.Fatalf("snapshot missing issued facts: %+v", snap)
	}

	if err = UpdateContact(ctx, sqlDB, cid, ContactInput{Type: "customer", Name: "Uusi Nimi Oy", BusinessID: "2345678-0",
		Address: "Uusikatu 9, 33100 Tampere"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = sqlDB.Exec(`UPDATE company SET name = 'Muutettu Oy', address = 'Toinenkatu 2', vat_number = 'FI23456780' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	after, snapAfter := issuedInvoiceDocument(t, sqlDB, d.ID)
	if string(after.Content) != string(before.Content) || after.ContentSHA256 != before.ContentSHA256 ||
		after.SnapshotSHA256 != before.SnapshotSHA256 || snapAfter.Buyer.Name != "Alkuperäinen Oy" || snapAfter.Seller.Name != "Test Oy" {
		t.Fatal("issued copy changed after editing the buyer and the seller")
	}
	if _, err = sqlDB.Exec(`UPDATE issued_documents SET content = 'x' WHERE id = ?`, after.ID); err == nil {
		t.Fatal("issued documents must be immutable")
	}
	if _, err = sqlDB.Exec(`UPDATE sales_invoice_lines SET unit_price_cents = 1 WHERE invoice_id = ?`, d.ID); err == nil {
		t.Fatal("issued invoice lines must be immutable")
	}
}

func TestMissingRequiredIDBlocksIssueWithoutConsumingNumber(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	cid, err := CreateContact(ctx, sqlDB, ContactInput{Type: "customer", Name: "Kotimaa Oy", Address: "Katu 1, 00100 Helsinki"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	draft := func(in SalesInvoiceInput) int64 {
		t.Helper()
		in.DueDate = "2026-03-31"
		id, dErr := CreateSalesDraft(ctx, sqlDB, in, nil)
		if dErr != nil {
			t.Fatalf("CreateSalesDraft: %v", dErr)
		}
		return id
	}
	domestic := draft(SalesInvoiceInput{ContactID: &cid, CustomerName: "Kotimaa Oy", Date: "2026-03-02",
		Lines: []SalesLineInput{{Description: "Työ", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}}})

	if _, err = sqlDB.Exec(`UPDATE company SET vat_number = '' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_, err = FinaliseSalesInvoice(ctx, sqlDB, domestic, nil)
	if !errors.Is(err, ErrIssueValidation) || !hasFieldError(err, "seller.vat_number", "required") {
		t.Fatalf("missing seller VAT number err = %v", err)
	}
	if _, err = sqlDB.Exec(`UPDATE company SET vat_number = 'FI12345678' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err = FinaliseSalesInvoice(ctx, sqlDB, domestic, nil); !hasFieldError(err, "seller.vat_number", "invalid") {
		t.Fatalf("malformed seller VAT number err = %v", err)
	}
	if _, err = sqlDB.Exec(`UPDATE company SET vat_number = 'FI12345671' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}

	// EU B2B: the buyer VAT ID must be present, foreign and well-formed. Legacy
	// contact rows can hold bad values, so they are written directly.
	euID, err := CreateContact(ctx, sqlDB, ContactInput{Type: "customer", Name: "Berlin GmbH", VATNumber: "DE123456789",
		Address: "Unter den Linden 1, 10117 Berlin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	eu := draft(SalesInvoiceInput{ContactID: &euID, CustomerName: "Berlin GmbH", Date: "2026-03-02", VATTreatment: "eu_services",
		Lines: []SalesLineInput{{Description: "Licence", QtyMilli: 1000, UnitPriceCents: 500_00}}})
	for _, tc := range []struct{ vat, problem string }{
		{"DE12", "invalid"},
		{"FI12345671", "domestic"},
	} {
		if _, err = sqlDB.Exec(`UPDATE contacts SET vat_number = ? WHERE id = ?`, tc.vat, euID); err != nil {
			t.Fatal(err)
		}
		if _, err = FinaliseSalesInvoice(ctx, sqlDB, eu, nil); !hasFieldError(err, "buyer.vat_id", tc.problem) {
			t.Fatalf("EU buyer VAT %q err = %v, want buyer.vat_id %s", tc.vat, err, tc.problem)
		}
	}
	var numbered int
	if err = sqlDB.QueryRow(`SELECT COUNT(*) FROM sales_invoices WHERE number IS NOT NULL`).Scan(&numbered); err != nil || numbered != 0 {
		t.Fatalf("blocked issues consumed numbers: %d %v", numbered, err)
	}
	if _, err = sqlDB.Exec(`UPDATE contacts SET vat_number = 'DE123456789' WHERE id = ?`, euID); err != nil {
		t.Fatal(err)
	}
	if _, err = FinaliseSalesInvoice(ctx, sqlDB, eu, nil); err != nil {
		t.Fatalf("valid EU invoice: %v", err)
	}
	got, err := GetSalesInvoice(ctx, sqlDB, eu)
	if err != nil || got.Number != "2026-0001" || got.Delivered() {
		t.Fatalf("first issued number = %v, delivered=%v, err=%v", got.Number, got.Delivered(), err)
	}
}

func creditLineIDs(t *testing.T, d SalesInvoiceDetail) (int64, int64) {
	t.Helper()
	if len(d.Lines) != 2 {
		t.Fatalf("want 2 lines, got %d", len(d.Lines))
	}
	return d.Lines[0].ID, d.Lines[1].ID
}

func TestPartialAndFullCreditsCannotExceedOrRepeat(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2025-12-15", Lines: []SalesLineInput{
		{Description: "Kirja", QtyMilli: 3000, UnitPriceCents: 20_00, VATRateBP: 1000},
		{Description: "Ruoka", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 1400},
	}})
	docBefore, _ := issuedInvoiceDocument(t, sqlDB, d.ID)
	books, food := creditLineIDs(t, d)

	if _, err := IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-01-10", Scope: CreditScopeFull}, nil); !errors.Is(err, ErrCreditReasonRequired) {
		t.Fatalf("credit without reason err = %v", err)
	}
	over := []CreditNoteInput{
		{Lines: []CreditNoteLineInput{{InvoiceLineID: books, QtyMilli: 4000}}},
		{Lines: []CreditNoteLineInput{{InvoiceLineID: food, GrossCents: 114_01}}},
	}
	for _, in := range over {
		in.Date, in.Reason, in.Scope = "2026-01-10", "Too much", CreditScopePartial
		if _, err := IssueCreditNote(ctx, sqlDB, d.ID, in, nil); !errors.Is(err, ErrCreditExceedsRemaining) {
			t.Fatalf("over-credit %+v err = %v", in.Lines, err)
		}
	}

	// Partial: one returned book and a 14.00 price reduction on food, both at
	// the original 2025 rates even though the credit is dated in 2026.
	remaining := int64(3*22_00 + 114_00)
	first, err := IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-01-10", Reason: "Palautus", Scope: CreditScopePartial,
		ExpectedRemainingGrossCents: &remaining, Lines: []CreditNoteLineInput{
			{InvoiceLineID: books, QtyMilli: 1000}, {InvoiceLineID: food, GrossCents: 11_40},
		}}, nil)
	if err != nil {
		t.Fatalf("partial credit: %v", err)
	}
	if first.Number != "2026-C0001" || first.TotalGrossCents != -(22_00+11_40) || first.VATDate != "2026-01-10" ||
		first.Lines[0].VATRateBP != 1000 || first.Lines[1].VATRateBP != 1400 || first.Lines[1].QtyMilli != 0 {
		t.Fatalf("partial credit note = %+v", first)
	}
	inv, err := GetSalesInvoice(ctx, sqlDB, d.ID)
	if err != nil || inv.Status != "sent" || inv.CreditStatus != "partial" || inv.DisplayStatus() != "partially_credited" ||
		inv.OutstandingGrossCents() != remaining-33_40 {
		t.Fatalf("after partial: status=%s credit=%s outstanding=%d err=%v", inv.Status, inv.CreditStatus, inv.OutstandingGrossCents(), err)
	}

	// Resubmitting the same request is refused instead of crediting twice.
	if _, err = IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-01-10", Reason: "Palautus", Scope: CreditScopePartial,
		ExpectedRemainingGrossCents: &remaining, Lines: []CreditNoteLineInput{{InvoiceLineID: books, QtyMilli: 1000}}}, nil); !errors.Is(err, ErrCreditStale) {
		t.Fatalf("double submit err = %v", err)
	}
	if _, err = IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-01-10", Reason: "x", Scope: CreditScopePartial,
		Lines: []CreditNoteLineInput{{InvoiceLineID: books, QtyMilli: 2001}}}, nil); !errors.Is(err, ErrCreditExceedsRemaining) {
		t.Fatalf("credit beyond remaining quantity err = %v", err)
	}
	// The database refuses over-credit and number reuse even if the domain check is bypassed.
	if _, err = sqlDB.Exec(`INSERT INTO sales_credit_note_lines (credit_note_id, invoice_line_id, description, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents)
		VALUES (?, ?, 'Kirja', -3000, 2000, 1000, -6000, -600, -6600)`, first.ID, books); err == nil {
		t.Fatal("trigger allowed crediting a line beyond its remaining amount")
	}
	if _, err = sqlDB.Exec(`INSERT INTO sales_credit_notes (number, invoice_id, date, vat_date, purpose, scope, reason, total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at)
		VALUES ('2026-C0001', ?, '2026-01-11', '2026-01-11', 'commercial', 'partial', 'dup', -1, 0, -1, ?, '2026-01-11T00:00:00Z')`, d.ID, d.JournalEntryID); err == nil {
		t.Fatal("credit note number was reused")
	}

	full, err := IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-01-20", Reason: "Peruttu", Scope: CreditScopeFull}, nil)
	if err != nil {
		t.Fatalf("full credit of remainder: %v", err)
	}
	if full.Number != "2026-C0002" || full.TotalGrossCents != -(remaining-33_40) {
		t.Fatalf("full credit note = %+v", full.CreditNote)
	}
	inv, err = GetSalesInvoice(ctx, sqlDB, d.ID)
	if err != nil || inv.Status != "credited" || inv.CreditStatus != "full" || inv.OutstandingGrossCents() != 0 {
		t.Fatalf("after full: status=%s credit=%s err=%v", inv.Status, inv.CreditStatus, err)
	}
	if _, err = IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-01-21", Reason: "Again", Scope: CreditScopeFull}, nil); err == nil {
		t.Fatal("a fully credited invoice was credited again")
	}
	notes, err := ListCreditNotes(ctx, sqlDB, d.ID)
	if err != nil || len(notes) != 2 {
		t.Fatalf("credit notes = %d, %v", len(notes), err)
	}
	cn, err := GetIssuedDocument(ctx, sqlDB, DocTypeSalesCreditNote, full.ID)
	if err != nil || !cn.ContentIntact() || !cn.Reproducible() {
		t.Fatalf("credit note copy: %v", err)
	}
	if cnSnap, snapErr := cn.Snapshot(); snapErr != nil || !cnSnap.IsCreditNote() || cnSnap.Credit == nil || cnSnap.TotalGrossCents >= 0 {
		t.Fatalf("credit note snapshot = %+v, %v", cnSnap, snapErr)
	}
	docAfter, _ := issuedInvoiceDocument(t, sqlDB, d.ID)
	if docAfter.ContentSHA256 != docBefore.ContentSHA256 {
		t.Fatal("crediting rewrote the original issued copy")
	}
}

func TestLockedJanuaryCommercialCreditVersusReplacementReturn(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	if _, err := sqlDB.Exec(`UPDATE company SET vat_period = 'monthly' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2026-01-15",
		Lines: []SalesLineInput{{Description: "Työ", QtyMilli: 1000, UnitPriceCents: 1000_00, VATRateBP: 2550}}})
	if err := ledger.LockPeriod(ctx, sqlDB, "2026-01", ledger.LockVATFiling, "2026-01", "filed", nil); err != nil {
		t.Fatal(err)
	}
	januaryVAT := func() (int64, int) {
		t.Helper()
		var sum int64
		var n int
		if err := sqlDB.QueryRow(`SELECT COALESCE(SUM(vat_cents),0), COUNT(*) FROM tax_events WHERE tax_date LIKE '2026-01-%'`).Scan(&sum, &n); err != nil {
			t.Fatal(err)
		}
		return sum, n
	}
	janBefore, janEvents := januaryVAT()

	credit := func(in CreditNoteInput) (CreditNoteDetail, error) {
		in.Reason, in.Scope = "Hinnanalennus", CreditScopePartial
		in.Lines = []CreditNoteLineInput{{InvoiceLineID: d.Lines[0].ID, GrossCents: 125_50}}
		return IssueCreditNote(ctx, sqlDB, d.ID, in, nil)
	}
	_, err := credit(CreditNoteInput{Date: "2026-01-31"})
	if !errors.Is(err, ErrCreditDateLocked) || !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("credit dated in locked January err = %v", err)
	}
	_, err = credit(CreditNoteInput{Date: "2026-02-03", Purpose: CreditPurposeErrorCorrection})
	if !errors.Is(err, ErrReplacementReturnRequired) {
		t.Fatalf("error correction of a filed January invoice err = %v", err)
	}

	note, err := credit(CreditNoteInput{Date: "2026-02-03", Purpose: CreditPurposeCommercial})
	if err != nil {
		t.Fatalf("commercial credit in open February: %v", err)
	}
	if note.VATDate != "2026-02-03" || note.Purpose != CreditPurposeCommercial {
		t.Fatalf("commercial credit tax point = %s purpose = %s", note.VATDate, note.Purpose)
	}
	if janAfter, n := januaryVAT(); janAfter != janBefore || n != janEvents {
		t.Fatalf("January tax facts changed: %d/%d -> %d/%d", janBefore, janEvents, janAfter, n)
	}
	events, err := ledger.ListTaxEvents(ctx, sqlDB, ledger.TaxSourceSalesInvoice, d.ID)
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	if adj := events[1]; adj.TaxDate != "2026-02-03" || adj.VATCents != -25_50 || adj.AdjustmentOf == nil || *adj.AdjustmentOf != events[0].ID {
		t.Fatalf("February adjustment event = %+v", adj)
	}
	if locked, lockErr := ledger.IsPeriodLocked(ctx, sqlDB, "2026-01"); lockErr != nil || !locked {
		t.Fatalf("January must stay locked: %v %v", locked, lockErr)
	}
}

func TestErrorCorrectionCreditUsesOriginalOpenPeriod(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2026-03-20",
		Lines: []SalesLineInput{{Description: "Työ", QtyMilli: 1000, UnitPriceCents: 200_00, VATRateBP: 2550}}})
	note, err := IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-03-25", Reason: "Väärä hinta",
		Scope: CreditScopeFull, Purpose: CreditPurposeErrorCorrection}, nil)
	if err != nil {
		t.Fatalf("error correction in open period: %v", err)
	}
	if note.VATDate != "2026-03-20" || note.Date != "2026-03-25" {
		t.Fatalf("error correction dates = %s / %s, want tax point of the original", note.Date, note.VATDate)
	}
}

func TestPaidInvoiceCreditRefused(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2026-03-02",
		Lines: []SalesLineInput{{Description: "Työ", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}}})
	if _, err := MarkSalesInvoicePaid(ctx, sqlDB, d.ID, "2026-03-10", nil); err != nil {
		t.Fatal(err)
	}
	_, err := IssueCreditNote(ctx, sqlDB, d.ID, CreditNoteInput{Date: "2026-03-12", Reason: "x", Scope: CreditScopeFull}, nil)
	if !errors.Is(err, ErrInvalidStatusTransition) {
		t.Fatalf("credit of a paid invoice err = %v", err)
	}
	var notes int
	if err = sqlDB.QueryRow(`SELECT COUNT(*) FROM sales_credit_notes`).Scan(&notes); err != nil || notes != 0 {
		t.Fatalf("notes = %d, %v", notes, err)
	}
}

func TestDeliveryIsRecordedSeparatelyFromIssue(t *testing.T) {
	sqlDB := setupCompanyDB(t, true)
	ctx := context.Background()
	d := issueSale(t, sqlDB, SalesInvoiceInput{Date: "2026-03-02",
		Lines: []SalesLineInput{{Description: "Työ", QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}}})
	if !d.Issued() || d.Delivered() {
		t.Fatalf("issued=%v delivered=%v right after issue", d.Issued(), d.Delivered())
	}
	if _, err := RecordDelivery(ctx, sqlDB, DocTypeSalesInvoice, d.ID, DeliveryInput{DeliveredOn: "2026-03-01", Method: "email"}, nil); err == nil {
		t.Fatal("delivery before the document date accepted")
	}
	if _, err := RecordDelivery(ctx, sqlDB, DocTypeSalesInvoice, d.ID, DeliveryInput{DeliveredOn: "2026-03-03", Method: "email", Recipient: "ap@x.fi"}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := GetSalesInvoice(ctx, sqlDB, d.ID)
	if err != nil || !got.Delivered() || got.Status != "sent" {
		t.Fatalf("after delivery delivered=%v status=%s err=%v", got.Delivered(), got.Status, err)
	}
}

func TestFormatQtyMilliNegative(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{{-1000, "-1"}, {-1500, "-1,5"}, {-500, "-0,5"}, {2250, "2,25"}} {
		if got := FormatQtyMilli(tc.in, "fi"); got != tc.want {
			t.Errorf("FormatQtyMilli(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPartyIDValidators(t *testing.T) {
	for id, want := range map[string]bool{"1234567-1": true, "2345678-0": true, "1234567-8": false, "123456-1": false, "": false} {
		if ValidBusinessID(id) != want {
			t.Errorf("ValidBusinessID(%q) != %v", id, want)
		}
	}
	for _, tc := range []struct {
		vat, bid string
		want     bool
	}{{"FI12345671", "", true}, {"FI 1234 5671", "1234567-1", true}, {"FI12345678", "", false}, {"FI23456780", "1234567-1", false}} {
		if ValidFinnishVATNumber(tc.vat, tc.bid) != tc.want {
			t.Errorf("ValidFinnishVATNumber(%q, %q) != %v", tc.vat, tc.bid, tc.want)
		}
	}
	for _, tc := range []struct {
		vat   string
		goods bool
		want  string
	}{{"DE123456789", false, ""}, {"de 123 456 789", true, ""}, {"", false, VATIDMissing}, {"DE1234", false, VATIDInvalid},
		{"FI12345671", true, VATIDDomestic}, {"US123456789", true, VATIDNotEUCountry}, {"XI123456789", false, VATIDGoodsOnlyXI}} {
		if got := CheckEUVATID(tc.vat, tc.goods); got != tc.want {
			t.Errorf("CheckEUVATID(%q, %v) = %q, want %q", tc.vat, tc.goods, got, tc.want)
		}
	}
}
