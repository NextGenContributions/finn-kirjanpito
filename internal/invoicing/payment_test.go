package invoicing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
)

func TestAssignSalesReferencesAcrossYears(t *testing.T) {
	ctx := context.Background()
	database := setupCompanyDB(t, true)
	comp, err := LoadCompanyProfile(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	comp.PaymentReferenceBase = "001"
	comp.DefaultPaymentTermsDays = 10
	if err = UpdateCompanyProfile(ctx, database, comp, nil); err != nil {
		t.Fatal(err)
	}
	base := SalesInvoiceInput{
		CustomerName: "Buyer", Date: "2026-12-31",
		Lines: []SalesLineInput{{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}},
	}
	bad := base
	bad.PaymentReference = "RF97 REF1 234"
	if _, err = CreateSalesDraft(ctx, database, bad, nil); !errors.Is(err, payment.ErrReference) {
		t.Fatalf("invalid draft reference: %v", err)
	}
	create := func(in SalesInvoiceInput) SalesInvoiceDetail {
		t.Helper()
		id, createErr := CreateSalesDraft(ctx, database, in, nil)
		if createErr != nil {
			t.Fatal(createErr)
		}
		d, loadErr := GetSalesInvoice(ctx, database, id)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		if d.PaymentReference != "" {
			t.Fatalf("reference assigned before issue: %q", d.PaymentReference)
		}
		return d
	}
	issue := func(id int64) DocumentSnapshot {
		t.Helper()
		if _, issueErr := FinaliseSalesInvoice(ctx, database, id, nil); issueErr != nil {
			t.Fatal(issueErr)
		}
		doc, loadErr := GetIssuedDocument(ctx, database, DocTypeSalesInvoice, id)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		s, decodeErr := doc.Snapshot()
		if decodeErr != nil || s.Payment == nil || !doc.ContentIntact() || !doc.Reproducible() {
			t.Fatalf("missing or inconsistent frozen payment facts: %+v, %v", s.Payment, decodeErr)
		}
		return s
	}

	reserved, err := payment.DomesticReference("001001")
	if err != nil {
		t.Fatal(err)
	}
	manual := base
	manual.PaymentReference = "00 " + reserved
	d := create(manual)
	if d.DueDate != "2027-01-10" || d.PaymentReferenceOverride != "00"+reserved {
		t.Fatalf("stored draft = %+v", d.SalesInvoice)
	}
	issued := issue(d.ID)
	if issued.Payment.Reference != d.PaymentReferenceOverride || issued.PaymentTermsDays != 10 ||
		issued.Payment.InterestStarts != "2027-01-11" || issued.Payment.InterestRateBP == nil || *issued.Payment.InterestRateBP != 950 {
		t.Fatalf("frozen payment or terms are wrong: %+v, %d days", issued.Payment, issued.PaymentTermsDays)
	}
	first := issue(create(base).ID) // Generated references must skip the reserved first candidate.
	if !strings.HasPrefix(first.Payment.Reference, "001") || payment.ReferenceKey(first.Payment.Reference) == payment.ReferenceKey(issued.Payment.Reference) {
		t.Fatalf("first generated reference = %q, reserved %q", first.Payment.Reference, issued.Payment.Reference)
	}
	base.Date = "2027-01-01"
	base.PaymentTermsDays = new(int) // Due immediately.
	d = create(base)
	second := issue(d.ID)
	if first.Payment.Reference == second.Payment.Reference || second.DueDate != "2027-01-01" || second.PaymentTermsDays != 0 ||
		second.Payment.InterestStarts != "2027-01-02" || second.Payment.InterestRateBP != nil {
		t.Fatalf("new year's payment = %+v, due %s", second.Payment, second.DueDate)
	}
	d, err = GetSalesInvoice(ctx, database, d.ID)
	if err != nil || d.Overdue("2027-01-01") || !d.Overdue("2027-01-02") {
		t.Fatalf("overdue boundary for %+v: %v", d.SalesInvoice, err)
	}

	base.PaymentReference = "rf" + issued.Payment.RFReference[2:4] + " " + issued.Payment.RFReference[4:]
	dup := create(base)
	if _, err = FinaliseSalesInvoice(ctx, database, dup.ID, nil); !errors.Is(err, ErrPaymentReferenceUsed) {
		t.Fatalf("duplicate reference in another format/year: %v", err)
	}
	base.PaymentReference = "RF98 REF1 234"
	if err = UpdateSalesDraft(ctx, database, dup.ID, base, nil); err != nil {
		t.Fatal(err)
	}
	got := issue(dup.ID)
	if got.Number != "2027-0002" || got.Payment.Reference != "RF98REF1234" || got.Payment.RFReference != "RF98REF1234" {
		t.Fatalf("RF round trip or issuance number after refusal: %s %+v", got.Number, got.Payment)
	}
	if _, err = database.Exec(`UPDATE sales_payment_references SET reference = 'RF541234' WHERE invoice_id = ?`, dup.ID); err == nil {
		t.Fatal("issued reference was editable")
	}
}
