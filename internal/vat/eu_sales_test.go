package vat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func euBuyer(t *testing.T, db *sql.DB, vatID string) int64 {
	t.Helper()
	id, err := invoicing.CreateContact(context.Background(), db, invoicing.ContactInput{
		Type: "customer", Name: vatID, VATNumber: vatID, Address: "Customer Street 1",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func euLine(code tax.VATCode, cents int64) invoicing.SalesLineInput {
	l := line(string(code), cents, 0)
	l.VATCode = string(code)
	return l
}

func mustEUList(t *testing.T, db *sql.DB, code string) EUSalesList {
	t.Helper()
	s, err := ComputeEUSalesList(context.Background(), db, code, afterQ2)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEUSalesListSignedMonthlyBuyersReconcileToQuarter(t *testing.T) {
	db := setupVATDB(t, "quarterly")
	ctx := context.Background()
	german := euBuyer(t, db, "de 123.456-789")
	germanAlias := euBuyer(t, db, "DE123456789")
	austrian := euBuyer(t, db, "at u12345678")
	invoice := issueSale(t, db, invoicing.SalesInvoiceInput{ContactID: &german, Date: "2026-05-12",
		Lines: []invoicing.SalesLineInput{euLine(tax.CodeEUGoods, 120_25), euLine(tax.CodeEUServices, 75_10)}})
	issueSale(t, db, invoicing.SalesInvoiceInput{ContactID: &germanAlias, Date: "2026-05-13",
		Lines: []invoicing.SalesLineInput{euLine(tax.CodeEUServices, 24_90)}})
	issueSale(t, db, invoicing.SalesInvoiceInput{ContactID: &austrian, Date: "2026-06-01", VATDate: "2026-05-28",
		Lines: []invoicing.SalesLineInput{euLine(tax.CodeEUGoods, 50_50)}})
	issueSale(t, db, invoicing.SalesInvoiceInput{Date: "2026-05-14", Lines: []invoicing.SalesLineInput{
		line("Private domestic customer", 200_00, 2550), euLine(tax.CodeZeroRatedExport, 999_00),
		euLine(tax.CodeNonEUServices, 888_00), {Description: "Exempt", QtyMilli: 1000, UnitPriceCents: 777_00,
			VATCode: string(tax.CodeExempt), ExemptGrounds: "health_care"},
	}})
	if _, err := invoicing.IssueCreditNote(ctx, db, invoice, invoicing.CreditNoteInput{
		Date: "2026-06-08", Reason: "Goods returned and services refunded",
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE contacts SET vat_number = 'DE999999999' WHERE id = ?`, german); err != nil {
		t.Fatal(err)
	}
	may, june := mustEUList(t, db, "2026-05"), mustEUList(t, db, "2026-06")
	wantMay := []EUSalesRow{
		{"ATU12345678", EUSalesAmounts{50_50, 0, 50_50}},
		{"DE123456789", EUSalesAmounts{120_25, 100_00, 220_25}},
	}
	wantJune := []EUSalesRow{{"DE123456789", EUSalesAmounts{-120_25, -75_10, -195_35}}}
	if !slices.Equal(may.Figures.Rows, wantMay) || !slices.Equal(june.Figures.Rows, wantJune) ||
		may.Figures.Totals != (EUSalesAmounts{170_75, 100_00, 270_75}) ||
		may.VATPeriod != "2026-Q2" || may.Period.DueDate != "2026-06-22" || !may.CanConfirm {
		t.Fatalf("May %+v; June %+v", may, june)
	}
	got := mustReturn(t, db, "2026-Q2").EUSalesReconciliation
	if !got.Matches() || got.Return != (EUSalesAmounts{50_50, 24_90, 75_40}) {
		t.Fatalf("311/312 reconciliation: %+v", got)
	}
	if _, err := ComputeEUSalesList(ctx, db, "2026-Q2", afterQ2); !errors.Is(err, ErrEUSalesPeriod) {
		t.Fatalf("quarter accepted as filing period: %v", err)
	}
	inProgress, err := ComputeEUSalesList(ctx, db, "2026-05", time.Date(2026, time.May, 31, 0, 0, 0, 0, time.UTC))
	if err != nil || inProgress.CanConfirm {
		t.Fatalf("unended month can be confirmed: %+v, %v", inProgress, err)
	}
	if _, execErr := db.Exec(`UPDATE company SET vat_period = 'monthly' WHERE id = 1`); execErr != nil {
		t.Fatal(execErr)
	}
	monthlyVAT := mustEUList(t, db, "2026-05")
	if monthlyVAT.VATPeriod != "2026-05" || !reflect.DeepEqual(monthlyVAT.Figures, may.Figures) {
		t.Fatalf("switching VAT frequency changed the statement: %+v", monthlyVAT)
	}
	lists, err := ListEUSalesLists(ctx, db, afterQ2)
	if err != nil || len(lists) != 2 || lists[0].Period.Code != "2026-06" || lists[1].Period.Code != "2026-05" {
		t.Fatalf("months disappeared after credit/frequency change: %+v, %v", lists, err)
	}
	dates, err := tax.SyncDeadlines(ctx, db, afterQ2)
	if err != nil || !slices.ContainsFunc(dates, func(d tax.Deadline) bool {
		return d.Kind == "eu_sales" && d.Period == "2026-05" && d.DueDate == "2026-06-22" && d.Status == "open"
	}) {
		t.Fatalf("May business-day reminder lost: %+v, %v", dates, err)
	}
	worksheet, err := may.ExportRevision(0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := ExportEUSalesWorksheet(worksheet, "en")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	wantCSV := [][]string{{"ATU12345678", "50.50", "0.00", "50.50"}, {"DE123456789", "120.25", "100.00", "220.25"},
		{"Total", "170.75", "100.00", "270.75"}}
	if err != nil || len(rows) != 6 || !strings.Contains(rows[0][0], "manual entry") || !reflect.DeepEqual(rows[3:], wantCSV) {
		t.Fatalf("worksheet = %q, %v", rows, err)
	}
}

func TestEUSalesListBlocksMalformedAndUnclassifiedFacts(t *testing.T) {
	db := setupVATDB(t, "monthly")
	ctx := context.Background()
	buyer := euBuyer(t, db, "DE12!")
	lines := []invoicing.SalesLineInput{euLine(tax.CodeEUServices, 100_00)}
	id, err := invoicing.CreateSalesDraft(ctx, db, invoicing.SalesInvoiceInput{
		ContactID: &buyer, Date: "2026-03-01", DueDate: "2026-03-15", Lines: lines,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoicing.FinaliseSalesInvoice(ctx, db, id, nil); !errors.Is(err, invoicing.ErrIssueValidation) {
		t.Fatalf("malformed VAT ID accepted at issue: %v", err)
	}
	goodBuyer := euBuyer(t, db, "DE111222333")
	goodID := issueSale(t, db, invoicing.SalesInvoiceInput{ContactID: &goodBuyer, Date: "2026-03-08", Lines: lines})

	// Historical fixture: an invalid frozen VAT ID plus a signed event, and
	// a generic pre-classification invoice without any tax events.
	statements := []string{
		`INSERT INTO sales_invoices (id, customer_name, date, due_date, status, vat_treatment, created_at)
		 VALUES (70, 'Legacy buyer', '2026-03-12', '2026-03-13', 'draft', 'eu_b2b', '2026-03-12')`,
		`INSERT INTO sales_invoice_lines (invoice_id, description, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents)
		 VALUES (70, 'Legacy line', 1000, 345, 0, 345, 0, 345)`,
		`UPDATE sales_invoices SET status = 'sent', number = '2026-0099' WHERE id = 70`,
		`INSERT INTO issued_documents (doc_type, doc_id, number, snapshot_json, snapshot_sha256, render_version,
		 wording_version, content_type, content, content_sha256, frozen_at)
		 SELECT doc_type, 71, '2026-0100', json_set(snapshot_json, '$.buyer.vat_number', 'DEBAD'), snapshot_sha256,
		 render_version, wording_version, content_type, content, content_sha256, frozen_at FROM issued_documents WHERE doc_id = ?`,
		`INSERT INTO tax_events (source_type, source_id, line_id, journal_entry_id, role, treatment, jurisdiction, rate_bp,
		 tax_date, base_cents, vat_cents, deductible_cents, created_at)
		 SELECT source_type, 71, line_id, journal_entry_id, role, treatment, jurisdiction, rate_bp,
		 tax_date, 10001, vat_cents, deductible_cents, created_at FROM tax_events WHERE source_id = ?`,
	}
	for i, stmt := range statements {
		var args []any
		if i >= 3 {
			args = []any{goodID}
		}
		if _, err := db.Exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	s := mustEUList(t, db, "2026-03")
	if len(s.Figures.Rows) != 1 || s.Figures.Rows[0].VATID != "DE111222333" || s.Figures.Totals.TotalCents != 100_00 ||
		len(s.Figures.Issues) != 2 || s.Figures.Issues[0].Problem != invoicing.VATIDInvalid ||
		s.Figures.Issues[1].Problem != "unclassified" || s.CanConfirm {
		t.Fatalf("invalid/legacy fact not excluded and flagged: %+v", s)
	}
	if _, err := s.ExportRevision(0); !errors.Is(err, ErrEUSalesBlocked) {
		t.Fatalf("exporting incomplete data: %v", err)
	}
	if err := ConfirmEUSalesList(ctx, db, EUSalesConfirmInput{Period: s.Period.Code, InputDigest: s.InputDigest}); !errors.Is(err, ErrEUSalesBlocked) {
		t.Fatalf("confirming incomplete data: %v", err)
	}
}

func TestEUSalesListReplacementKeepsOriginalAndEvidence(t *testing.T) {
	db := setupVATDB(t, "quarterly")
	ctx := context.Background()
	code := "2026-01"
	buyer := euBuyer(t, db, "DE123456789")
	original := issueSale(t, db, invoicing.SalesInvoiceInput{ContactID: &buyer, Date: "2026-01-09",
		Lines: []invoicing.SalesLineInput{euLine(tax.CodeEUGoods, 100_00)}})
	if _, err := db.Exec(`INSERT INTO deadlines (kind, period, due_date, status, done_at)
		VALUES ('eu_sales', ?, '2026-02-20', 'done', '2026-02-18')`, code); err != nil {
		t.Fatal(err)
	}
	s := mustEUList(t, db, code)
	if s.Stage != StageLegacyMark || s.CanCorrect {
		t.Fatalf("legacy mark mistaken for evidence: %+v", s)
	}
	confirm := EUSalesConfirmInput{Period: code, InputDigest: s.InputDigest}
	stale := confirm
	stale.InputDigest = strings.Repeat("0", 64)
	if err := ConfirmEUSalesList(ctx, db, stale); !errors.Is(err, ErrEUSalesStale) {
		t.Fatalf("stale digest confirmed: %v", err)
	}
	if err := ConfirmEUSalesList(ctx, db, confirm); err != nil {
		t.Fatal(err)
	}
	store := files.NewStore(t.TempDir())
	sub := EUSalesEvidenceInput{Period: code, Revision: 1, Date: "2026-02-18", Channel: ChannelOmaVero}
	if err := RecordEUSalesEvidence(ctx, db, store, sub); !errors.Is(err, ErrEvidenceRequired) {
		t.Fatalf("empty evidence succeeded: %v", err)
	}
	sub.Reference = "initial-submission"
	if err := RecordEUSalesEvidence(ctx, db, store, sub); err != nil {
		t.Fatal(err)
	}
	if originalList := mustEUList(t, db, code); originalList.Stage != StageSubmitted || originalList.CanCorrect {
		t.Fatalf("submission inferred as acceptance or unchanged correction accepted: %+v", originalList)
	}
	acc := EUSalesEvidenceInput{Period: code, Revision: 1, Date: "2026-02-19", Accept: true, Receipt: pdfReceipt("acceptance.pdf")}
	if err := RecordEUSalesEvidence(ctx, db, store, acc); err != nil {
		t.Fatal(err)
	}
	before := mustEUList(t, db, code)
	r0, err := before.ExportRevision(1)
	if err != nil || r0.Stage() != StageAccepted || r0.Acceptance.VoucherID == nil {
		t.Fatalf("stored acceptance: %+v %v", r0, err)
	}
	originalCSV, err := ExportEUSalesWorksheet(r0, "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, creditErr := invoicing.IssueCreditNote(ctx, db, original, invoicing.CreditNoteInput{
		Date: "2026-02-28", Purpose: invoicing.CreditPurposeErrorCorrection, Reason: "Wrong buyer",
	}, nil); creditErr != nil {
		t.Fatal(creditErr)
	}
	correctBuyer := euBuyer(t, db, "SE123456789001")
	issueSale(t, db, invoicing.SalesInvoiceInput{ContactID: &correctBuyer, Date: "2026-01-09",
		Lines: []invoicing.SalesLineInput{euLine(tax.CodeEUServices, 130_25)}})
	s = mustEUList(t, db, code)
	if !s.CanCorrect || len(s.Pending) != 2 {
		t.Fatalf("missing replacement preview: %+v", s)
	}
	correction := EUSalesConfirmInput{Period: code, Revision: 1, InputDigest: s.InputDigest, Replacement: true}
	if err = ConfirmEUSalesList(ctx, db, correction); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("reason not required: %v", err)
	}
	correction.Reason = "Correct the buyer and supply classification"
	if err = ConfirmEUSalesList(ctx, db, correction); err != nil {
		t.Fatal(err)
	}
	after := mustEUList(t, db, code)
	r1, err := after.ExportRevision(2)
	if err != nil || r1.Mode != EUSalesReplacement || r1.ReplacesID == nil || *r1.ReplacesID != r0.ID ||
		r1.Reason != correction.Reason || r1.Stage() != StageConfirmed ||
		!slices.Equal(r1.Changes, []EUSalesChange{
			{"DE123456789", EUSalesAmounts{}, EUSalesAmounts{-100_00, 0, -100_00}},
			{"SE123456789001", EUSalesAmounts{0, 130_25, 130_25}, EUSalesAmounts{0, 130_25, 130_25}},
		}) {
		t.Fatalf("wrong replacement: %+v %v", r1, err)
	}
	originalAfter, err := after.ExportRevision(1)
	if err != nil || !reflect.DeepEqual(originalAfter, r0) {
		t.Fatalf("original mutated: %+v, %v", originalAfter, err)
	}
	originalReceipt, err := files.GetVoucher(ctx, db, *originalAfter.Acceptance.VoucherID)
	if err != nil {
		t.Fatal(err)
	}
	f, err := store.OpenVerified(originalReceipt.Path, originalReceipt.SHA256, originalReceipt.Size)
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(f)
	if receiptErr := errors.Join(readErr, f.Close()); receiptErr != nil {
		t.Fatal(receiptErr)
	}
	want, err := io.ReadAll(pdfReceipt("acceptance.pdf").Reader)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("replacement did not retain the original acceptance receipt (%v)", err)
	}
	if stored, exportErr := ExportEUSalesWorksheet(originalAfter, "en"); exportErr != nil || !bytes.Equal(stored, originalCSV) {
		t.Fatalf("original worksheet changed: %q, %v", stored, exportErr)
	}
	if _, execErr := db.Exec(`UPDATE eu_sales_list_revisions SET reason = 'edited'`); execErr == nil {
		t.Fatal("revision mutation allowed")
	}
	if _, execErr := db.Exec(`DELETE FROM eu_sales_list_evidence`); execErr == nil {
		t.Fatal("evidence deletion allowed")
	}
	acc.Revision, acc.Reference, acc.Receipt = 2, "accept", nil
	if err = RecordEUSalesEvidence(ctx, db, store, acc); !errors.Is(err, ErrNotSubmitted) {
		t.Fatalf("replacement acceptance before submission: %v", err)
	}
	sub.Revision, sub.Date, sub.Reference = 2, "2026-03-02", "replacement-submission"
	if err = RecordEUSalesEvidence(ctx, db, store, sub); err != nil {
		t.Fatal(err)
	}
	acc.Date = "2026-03-03"
	if err = RecordEUSalesEvidence(ctx, db, store, acc); err != nil {
		t.Fatal(err)
	}
	if s := mustEUList(t, db, code); s.Stage != StageAccepted || s.CanCorrect {
		t.Fatalf("replacement did not complete independently: %+v", s)
	}
	deadlines, err := tax.SyncDeadlines(ctx, db, afterQ2)
	if err != nil || !slices.ContainsFunc(deadlines, func(d tax.Deadline) bool {
		return d.Kind == "eu_sales" && d.Period == code && d.DoneAt == "2026-02-18" &&
			d.Status == "done" && d.FilingStage == StageAccepted
	}) {
		t.Fatalf("missing EU filing status or lost original deadline history: %+v, %v", deadlines, err)
	}
	_, txt, err := ExportEUSalesVSRALVYV(r1, "0000000-0_FK", afterQ2)
	wantFile := "000:VSRALVYV\n198:01072026030000\n010:1234567-1\n052:1\n053:2026\n001:2\n" +
		"102:DE\n103:123456789\n210:0,00\n211:0,00\n212:0,00\n009:1\n" +
		"102:SE\n103:123456789001\n210:0,00\n211:130,25\n212:0,00\n009:2\n" +
		"048:finn-kirjanpito\n014:0000000-0_FK\n999:1\n"
	if err != nil || string(txt) != wantFile {
		t.Fatalf("VSRALVYV = %q, %v", txt, err)
	}
}
