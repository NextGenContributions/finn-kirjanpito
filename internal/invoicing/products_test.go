package invoicing

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestProductDefaultsAreProspectiveAcrossVATBoundary(t *testing.T) {
	db := setupCompanyDB(t, true)
	ctx := t.Context()
	saleID, err := ledger.CreateAccount(ctx, db, ledger.CreateAccountInput{
		Code: "8501", NameFI: "Työ", NameEN: "Work", Type: "income", PMAGroup: "turnover",
		AccountSettings: ledger.AccountSettings{Role: ledger.RoleSales, DefaultDescription: "Old account text",
			VATDefault: ledger.VATDefault{Treatment: "domestic", RateFamily: "standard"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	costID := accountID(t, db, "6100")
	in := ProductInput{Name: "Design", Description: "Old line text", SaleAccountID: &saleID,
		PurchaseAccountID: &costID, Unit: "h", UnitPriceCents: 10_000, Active: true}
	p, err := SaveProduct(ctx, db, 0, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	newDraft := func(date string) SalesInvoiceDetail {
		t.Helper()
		id, createErr := CreateSalesDraft(ctx, db, SalesInvoiceInput{
			CustomerName: "Buyer", Date: date, DueDate: "2026-03-01",
			Lines: []SalesLineInput{{ProductID: p.ID, QtyMilli: 1000}},
		}, nil)
		if createErr != nil {
			t.Fatal(createErr)
		}
		d, loadErr := GetSalesInvoice(ctx, db, id)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		return d
	}
	before := newDraft("2024-08-31")
	after := newDraft("2024-09-01")
	if before.Lines[0].VATRateBP != 2400 || after.Lines[0].VATRateBP != 2550 || after.Lines[0].AccountID != saleID ||
		after.Lines[0].Unit != "h" || after.Lines[0].UnitPriceCents != 10_000 {
		t.Fatalf("product lines before=%+v after=%+v", before.Lines[0], after.Lines[0])
	}
	issued := issueSale(t, db, SalesInvoiceInput{Date: "2024-09-02", Lines: []SalesLineInput{{ProductID: p.ID, QtyMilli: 1000}}})
	frozen, err := GetIssuedDocument(ctx, db, DocTypeSalesInvoice, issued.ID)
	if err != nil {
		t.Fatal(err)
	}
	settings := ledger.AccountSettings{Role: ledger.RoleSales, DefaultDescription: "New account text",
		VATDefault: ledger.VATDefault{Treatment: "domestic", RateFamily: "middle"}}
	if updateErr := ledger.UpdateAccountSettings(ctx, db, saleID, "turnover", settings, openingAdmin(t, db)); updateErr != nil {
		t.Fatal(updateErr)
	}
	in.Description, in.Unit, in.UnitPriceCents = "New line text", "day", 20_000
	if _, saveErr := SaveProduct(ctx, db, p.ID, in, nil); saveErr != nil {
		t.Fatal(saveErr)
	}
	current := newDraft("2024-09-01")
	if l := current.Lines[0]; l.Description != "New line text" || l.Unit != "day" || l.VATRateBP != 1400 || l.UnitPriceCents != 20_000 {
		t.Fatalf("new line did not copy updated defaults: %+v", l)
	}
	saved, err := GetSalesInvoice(ctx, db, after.ID)
	if err != nil || len(saved.Lines) != 1 || saved.Lines[0] != after.Lines[0] {
		t.Fatalf("existing draft changed: %+v, %v", saved.Lines, err)
	}
	if _, issueErr := FinaliseSalesInvoice(ctx, db, after.ID, nil); issueErr != nil {
		t.Fatalf("defaults change invalidated a valid stored draft: %v", issueErr)
	}
	unchanged, err := GetIssuedDocument(ctx, db, DocTypeSalesInvoice, issued.ID)
	if err != nil || !bytes.Equal(unchanged.Content, frozen.Content) || !bytes.Equal(unchanged.SnapshotJSON, frozen.SnapshotJSON) {
		t.Fatalf("issued document was modified: %v", err)
	}
	if got := postingSums(t, db, *issued.JournalEntryID)["8501"]; got != [2]int64{0, 10_000} {
		t.Fatalf("product revenue not posted to its account: %v", got)
	}
	note, err := IssueCreditNote(ctx, db, issued.ID, CreditNoteInput{Date: "2024-09-03", Reason: "Returned", Scope: CreditScopeFull}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := postingSums(t, db, note.JournalEntryID)["8501"]; got != [2]int64{10_000, 0} {
		t.Fatalf("credit did not use original account: %v", got)
	}

	in.VATDefault = ledger.VATDefault{Treatment: "domestic", RateFamily: "middle"}
	if _, saveErr := SaveProduct(ctx, db, p.ID, in, nil); saveErr != nil {
		t.Fatal(saveErr)
	}
	purchase := PurchaseInvoiceInput{SupplierName: "Vendor", Date: "2026-01-03", DueDate: "2026-01-21",
		Lines: []PurchaseLineInput{{ProductID: p.ID, QtyMilli: 1000}}, PriceBasis: PriceBasisGross}
	id, err := postWithReceipt(t, db, purchase)
	if err != nil {
		t.Fatal(err)
	}
	got, err := GetPurchaseInvoice(ctx, db, id)
	if err != nil || len(got.Lines) != 1 || got.Lines[0].AccountID != costID || got.Lines[0].VATRateBP != 1350 ||
		got.Lines[0].Unit != "day" || got.Lines[0].UnitPriceCents != 22_700 || got.Lines[0].NetCents != 20_000 {
		t.Fatalf("product purchase: %+v, %v", got.Lines, err)
	}
	in.Active = false
	if _, archiveErr := SaveProduct(ctx, db, p.ID, in, nil); archiveErr != nil {
		t.Fatal(archiveErr)
	}
	if _, createErr := CreateSalesDraft(ctx, db, SalesInvoiceInput{CustomerName: "Buyer", Date: "2026-01-03", DueDate: "2026-01-21",
		Lines: []SalesLineInput{{ProductID: p.ID, QtyMilli: 1000}}}, nil); !errors.Is(createErr, ErrProductInactive) {
		t.Fatalf("archived product accepted: %v", createErr)
	}
}
