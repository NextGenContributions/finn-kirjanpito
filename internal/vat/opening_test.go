package vat

import (
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestOpeningItemsPaidCreateNoVAT(t *testing.T) {
	db := setupVATDB(t, "monthly")
	in := ledger.OpeningInput{
		CutoverDate: "2026-01-01",
		SourceNote:  "Balance sheet 31.12.2025",
		Balances: []ledger.OpeningAccountLine{
			{AccountCode: "1910", AmountCents: 1000_00},
			{AccountCode: "1700", AmountCents: 1240_00},
			{AccountCode: "2800", AmountCents: 620_00},
			{AccountCode: "2960", AmountCents: 240_00},
			{AccountCode: "2080", AmountCents: 1380_00},
		},
		Receivables: []ledger.OpeningReceivable{{Customer: "Asiakas Oy", InvoiceNumber: "OLD-1", Date: "2025-12-01", AmountCents: 1240_00}},
		Payables:    []ledger.OpeningPayable{{Supplier: "Toimittaja Oy", Reference: "P-1", Date: "2025-12-02", AmountCents: 620_00}},
	}
	admin, err := auth.CreateUser(t.Context(), db, "opening@example.test", "Opening administrator", "a long test password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	res, err := invoicing.PostOpening(t.Context(), db, invoicing.OpeningRequest{Input: &in, ExpectedDigest: ledger.OpeningDigest(in)}, &admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invoicing.MarkSalesInvoicePaid(t.Context(), db, res.ReceivableIDs[0], "2026-01-15", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := invoicing.MarkPurchasePaid(t.Context(), db, res.PayableIDs[0], "2026-01-16", nil); err != nil {
		t.Fatal(err)
	}
	s := mustReturn(t, db, "2026-01")
	sameFields(t, "January", fields(s), map[string]int64{})
	if !s.IsNil || !s.CanConfirm || len(s.Variances) != 0 || s.UsedLegacyPath || s.Reconciliation.LedgerNet != 0 {
		t.Fatalf("January return with opening items: nil=%v confirm=%v variances=%v legacy=%v recon=%+v",
			s.IsNil, s.CanConfirm, s.Variances, s.UsedLegacyPath, s.Reconciliation)
	}
}
