package bank

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

type allocFixture struct {
	t   *testing.T
	ctx context.Context
	db  *sql.DB
}

func newAllocFixture(t *testing.T) allocFixture {
	return allocFixture{t: t, ctx: context.Background(), db: setupTestDB(t)}
}

// sale issues a sales invoice of netCents at 25.5 % VAT and returns its ID and gross.
func (f allocFixture) sale(netCents int64) (int64, int64) {
	f.t.Helper()
	id, err := invoicing.CreateSalesDraft(f.ctx, f.db, invoicing.SalesInvoiceInput{
		ContactID: &testCustomerID, CustomerName: "Asiakas Oy", Date: "2026-04-10", DueDate: "2026-04-24", VATTreatment: "domestic",
		Lines: []invoicing.SalesLineInput{{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: netCents, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err = invoicing.FinaliseSalesInvoice(f.ctx, f.db, id, nil); err != nil {
		f.t.Fatal(err)
	}
	inv, err := invoicing.GetSalesInvoice(f.ctx, f.db, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return id, inv.TotalGrossCents
}

func (f allocFixture) purchase(netCents int64) (int64, int64) {
	f.t.Helper()
	acc, err := ledger.GetAccountByCode(f.ctx, f.db, "6100")
	if err != nil {
		f.t.Fatal(err)
	}
	id, err := invoicingtest.PostPurchase(f.t, f.db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Cloud Oy", InvoiceRef: "CLD-1", Date: "2026-04-10", DueDate: "2026-04-24", VATTreatment: "domestic",
		Lines: []invoicing.PurchaseLineInput{{Description: "Hosting", AccountID: acc.ID, QtyMilli: 1000, UnitPriceCents: netCents, VATRateBP: 2550}},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	inv, err := invoicing.GetPurchaseInvoice(f.ctx, f.db, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return id, inv.TotalGrossCents
}

func (f allocFixture) bankRow(date string, amount int64, desc string) int64 {
	f.t.Helper()
	res, err := f.db.Exec(`INSERT INTO bank_transactions (date, amount_cents, description, imported_at) VALUES (?, ?, ?, '2026-04-30T00:00:00Z')`, date, amount, desc)
	if err != nil {
		f.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (f allocFixture) account(code string) int64 {
	f.t.Helper()
	a, err := ledger.GetAccountByCode(f.ctx, f.db, code)
	if err != nil {
		f.t.Fatal(err)
	}
	return a.ID
}

func (f allocFixture) allocate(txn int64, req AllocationRequest) invoicing.Allocation {
	f.t.Helper()
	a, err := AllocateTxn(f.ctx, f.db, txn, req, nil)
	if err != nil {
		f.t.Fatalf("allocate txn %d: %v", txn, err)
	}
	return a
}

func (f allocFixture) salesState(id int64) (string, int64) {
	f.t.Helper()
	inv, err := invoicing.GetSalesInvoice(f.ctx, f.db, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return inv.DisplayStatus(), inv.OutstandingGrossCents()
}

func (f allocFixture) purchaseState(id int64) (string, int64) {
	f.t.Helper()
	inv, err := invoicing.GetPurchaseInvoice(f.ctx, f.db, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return inv.DisplayStatus(), inv.OutstandingCents()
}

func (f allocFixture) txn(id int64) BankTransaction {
	f.t.Helper()
	txn, err := getTxnInTx(f.ctx, f.db, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return txn
}

// reconciled asserts that the as-of AR/AP item lists equal their control accounts.
func (f allocFixture) reconciled(asOf string, wantAR, wantAP int64) {
	f.t.Helper()
	o, err := reports.OpenItemsAsOf(f.ctx, f.db, asOf)
	if err != nil {
		f.t.Fatal(err)
	}
	if !o.Reconciled() || o.ReceivablesCents != wantAR || o.PayablesCents != wantAP {
		f.t.Fatalf("open items at %s: AR %d/%d (want %d), AP %d/%d (want %d)", asOf,
			o.ReceivablesCents, o.ControlARCents, wantAR, o.PayablesCents, o.ControlAPCents, wantAP)
	}
}

func (f allocFixture) bankLedger() int64 {
	f.t.Helper()
	s, err := GetReconcileStatus(f.ctx, f.db)
	if err != nil {
		f.t.Fatal(err)
	}
	return s.Ledger1910Cents
}

func TestTwoInstalmentsCompleteInvoiceAndUndoRestoresOutstanding(t *testing.T) {
	f := newAllocFixture(t)
	inv, gross := f.sale(100000) // 1255.00
	first := f.bankRow("2026-04-15", 50000, "Asiakas Oy instalment 1")
	second := f.bankRow("2026-04-20", gross-50000, "Asiakas Oy instalment 2")
	f.reconciled("2026-04-30", gross, 0)

	for _, bad := range []int64{0, -100} {
		if _, err := AllocateTxn(f.ctx, f.db, first, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: bad}}}, nil); !errors.Is(err, invoicing.ErrAllocationInvalid) {
			t.Fatalf("amount %d: %v", bad, err)
		}
	}
	if _, err := AllocateTxn(f.ctx, f.db, first, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: 50001}}}, nil); !errors.Is(err, invoicing.ErrOverAllocation) {
		t.Fatalf("more than the bank row: %v", err)
	}

	a1 := f.allocate(first, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: 50000}}})
	if st, left := f.salesState(inv); st != "partially_paid" || left != gross-50000 {
		t.Fatalf("after instalment 1: %s %d", st, left)
	}
	if txn := f.txn(first); txn.MatchedType != "journal_entry" || txn.JournalEntryID == nil || *txn.JournalEntryID != a1.JournalEntryID {
		t.Fatalf("first row: %+v", txn)
	}
	f.reconciled("2026-04-15", gross-50000, 0)
	f.reconciled("2026-04-14", gross, 0)

	// The invoice now has less outstanding than the second row: over-allocation is refused.
	if _, err := AllocateTxn(f.ctx, f.db, second, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: gross}}}, nil); !errors.Is(err, invoicing.ErrOverAllocation) {
		t.Fatalf("over outstanding: %v", err)
	}
	a2 := f.allocate(second, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: gross - 50000}}})
	if st, left := f.salesState(inv); st != "paid" || left != 0 {
		t.Fatalf("after instalment 2: %s %d", st, left)
	}
	f.reconciled("2026-04-30", 0, 0)
	if f.bankLedger() != gross {
		t.Fatalf("1910 = %d, want %d (one bank leg per row)", f.bankLedger(), gross)
	}
	if _, err := AllocateTxn(f.ctx, f.db, second, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: 1}}}, nil); !errors.Is(err, ErrTxnAlreadyMatched) {
		t.Fatalf("allocating a fully applied row: %v", err)
	}

	// Undo is audited, reverses through the payment undo path and reopens the invoice.
	if _, err := UndoAllocation(f.ctx, f.db, a1.ID, "", nil, " "); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("undo without reason: %v", err)
	}
	undone, err := UndoAllocation(f.ctx, f.db, a1.ID, "2026-04-25", nil, "instalment belonged to another customer")
	if err != nil {
		t.Fatal(err)
	}
	if undone.Active() || undone.UndoReason == "" || undone.ReversalEntryID == nil {
		t.Fatalf("undone allocation: %+v", undone)
	}
	if st, left := f.salesState(inv); st != "partially_paid" || left != 50000 {
		t.Fatalf("after undo: %s %d", st, left)
	}
	if txn := f.txn(first); txn.MatchedType != "" || txn.JournalEntryID != nil || txn.AllocatedCents != 0 {
		t.Fatalf("first row after undo: %+v", txn)
	}
	f.reconciled("2026-04-24", 0, 0) // history before the undo date is unchanged
	f.reconciled("2026-04-25", 50000, 0)
	if _, err := UndoAllocation(f.ctx, f.db, a1.ID, "", nil, "again"); !errors.Is(err, invoicing.ErrAllocationUndone) {
		t.Fatalf("second undo: %v", err)
	}
	var kept, audits int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM payments WHERE allocation_id = ? AND reversal_entry_id IS NOT NULL`, a1.ID).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("undone payment row kept: %d %v", kept, err)
	}
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action IN ('payment_allocation_undone', 'sales_payment_undone', 'bank_txn_unallocated')`).Scan(&audits); err != nil || audits != 3 {
		t.Fatalf("undo audit rows: %d %v", audits, err)
	}

	// The generic payment undo by entry routes to the same workflow.
	if _, err := UndoPayment(f.ctx, f.db, a2.JournalEntryID, "", nil, "wrong invoice"); err != nil {
		t.Fatal(err)
	}
	if st, left := f.salesState(inv); st != "sent" || left != gross {
		t.Fatalf("after undoing both: %s %d", st, left)
	}
	f.reconciled("2026-04-30", gross, 0)
	if f.bankLedger() != 0 {
		t.Fatalf("1910 after undo = %d", f.bankLedger())
	}
	// The row can be allocated again from scratch.
	f.allocate(first, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: 50000}}})
	f.reconciled("2026-04-30", gross-50000, 0)
}

func TestOneBankLineSplitAcrossInvoicesAndRemainderStaysOpen(t *testing.T) {
	f := newAllocFixture(t)
	a, grossA := f.sale(10000)
	b, grossB := f.sale(20000)
	c, grossC := f.sale(30000)
	row := f.bankRow("2026-04-20", grossA+grossB+5000, "Asiakas Oy batch")

	// One row split: A fully, B partly; the rest stays unapplied on the row.
	f.allocate(row, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: a, AmountCents: grossA}, {InvoiceID: b, AmountCents: grossB - 1000}}})
	if st, _ := f.salesState(a); st != "paid" {
		t.Fatalf("A: %s", st)
	}
	if st, left := f.salesState(b); st != "partially_paid" || left != 1000 {
		t.Fatalf("B: %s %d", st, left)
	}
	txn := f.txn(row)
	if !txn.PartiallyAllocated() || txn.RemainingCents() != 6000 {
		t.Fatalf("row after split: %+v remaining %d", txn, txn.RemainingCents())
	}
	unmatched, err := CountUnmatchedTransactions(f.ctx, f.db)
	if err != nil || unmatched != 1 {
		t.Fatalf("partly allocated row must stay in the queue: %d %v", unmatched, err)
	}
	// Other workflows cannot post the bank leg again.
	if _, err := MatchToInvoice(f.ctx, f.db, row, "sales_invoice", c, nil); !errors.Is(err, ErrTxnAllocated) {
		t.Fatalf("match on partly allocated row: %v", err)
	}
	if err := IgnoreTxn(f.ctx, f.db, row, "noise", nil); !errors.Is(err, ErrTxnAllocated) {
		t.Fatalf("ignore on partly allocated row: %v", err)
	}
	if _, err := AllocateTxn(f.ctx, f.db, row, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: c, AmountCents: 6001}}}, nil); !errors.Is(err, invoicing.ErrOverAllocation) {
		t.Fatalf("over the remainder: %v", err)
	}
	// Grouped: finish B and part of C with the remainder.
	f.allocate(row, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: b, AmountCents: 1000}, {InvoiceID: c, AmountCents: 5000}}})
	if st, left := f.salesState(c); st != "partially_paid" || left != grossC-5000 {
		t.Fatalf("C: %s %d", st, left)
	}
	if txn = f.txn(row); txn.MatchedType != "journal_entry" || txn.RemainingCents() != 0 {
		t.Fatalf("row fully applied: %+v", txn)
	}
	f.reconciled("2026-04-30", grossC-5000, 0)
	if f.bankLedger() != grossA+grossB+5000 {
		t.Fatalf("1910 = %d", f.bankLedger())
	}
}

func TestGroupedPaymentOfSeveralInvoicesLessFee(t *testing.T) {
	f := newAllocFixture(t)
	a, grossA := f.sale(10000)
	b, grossB := f.sale(20000)
	fee := int64(250)
	row := f.bankRow("2026-04-20", grossA+grossB-fee, "Collected batch less fee")
	both := []invoicing.AllocationInvoice{{InvoiceID: a, AmountCents: grossA}, {InvoiceID: b, AmountCents: grossB}}
	// Without classifying the fee the invoices exceed the cash.
	if _, err := AllocateTxn(f.ctx, f.db, row, AllocationRequest{Invoices: both}, nil); !errors.Is(err, invoicing.ErrOverAllocation) {
		t.Fatalf("unclassified fee: %v", err)
	}
	// A residual cannot go to a control or bank account.
	bad := AllocationRequest{Invoices: both, Residuals: []invoicing.AllocationResidual{{Kind: "bank_fee", AmountCents: fee, AccountID: f.account("1700")}}}
	if _, err := AllocateTxn(f.ctx, f.db, row, bad, nil); !errors.Is(err, ledger.ErrAccountRole) {
		t.Fatalf("fee on 1700: %v", err)
	}
	req := AllocationRequest{Invoices: both, Residuals: []invoicing.AllocationResidual{{Kind: "bank_fee", AmountCents: fee, AccountID: f.account("6300")}}}
	preview, err := PreviewAllocation(f.ctx, f.db, row, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if preview.BankAmountCents != grossA+grossB-fee || preview.RemainingCents != 0 || len(preview.Postings) != 4 {
		t.Fatalf("preview: %+v", preview)
	}
	if st, _ := f.salesState(a); st != "sent" {
		t.Fatalf("preview wrote: %s", st)
	}
	alloc := f.allocate(row, req)
	for _, id := range []int64{a, b} {
		if st, left := f.salesState(id); st != "paid" || left != 0 {
			t.Fatalf("invoice %d: %s %d", id, st, left)
		}
	}
	entry, err := ledger.GetEntry(f.ctx, f.db, alloc.JournalEntryID)
	if err != nil {
		t.Fatal(err)
	}
	var bank, ar, fees int64
	for _, p := range entry.Postings {
		switch p.AccountCode {
		case "1910":
			bank += p.DebitCents - p.CreditCents
		case "1700":
			ar += p.CreditCents - p.DebitCents
		case "6300":
			fees += p.DebitCents - p.CreditCents
		}
	}
	if bank != grossA+grossB-fee || ar != grossA+grossB || fees != fee || entry.SourceType != ledger.SourcePaymentAllocation {
		t.Fatalf("entry: bank %d ar %d fee %d source %s", bank, ar, fees, entry.SourceType)
	}
	f.reconciled("2026-04-30", 0, 0)
	// Undo reopens both invoices and the fee is reversed with them.
	if _, err := UndoAllocation(f.ctx, f.db, alloc.ID, "", nil, "batch misread"); err != nil {
		t.Fatal(err)
	}
	f.reconciled("2026-04-30", grossA+grossB, 0)
	if f.bankLedger() != 0 {
		t.Fatalf("1910 after undo: %d", f.bankLedger())
	}
}

func TestOverpaymentInterestAndWriteOff(t *testing.T) {
	f := newAllocFixture(t)
	inv, gross := f.sale(10000)
	row := f.bankRow("2026-04-20", gross+300, "Paid with late interest")
	// Extra cash is classified as interest income (negative residual).
	f.allocate(row, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: gross}},
		Residuals: []invoicing.AllocationResidual{{Kind: "interest", AmountCents: -300, AccountID: f.account("9000")}}})
	if st, _ := f.salesState(inv); st != "paid" {
		t.Fatalf("status %s", st)
	}

	// Manual partial payment, then write off the rest with a reason, never silently.
	other, grossO := f.sale(20000)
	if _, err := invoicing.RecordManualPayment(f.ctx, f.db, invoicing.AllocationInput{Direction: "sales", Date: "2026-04-21",
		Invoices: []invoicing.AllocationInvoice{{InvoiceID: other, AmountCents: grossO - 500}}}, nil); err != nil {
		t.Fatal(err)
	}
	writeOff := invoicing.AllocationInput{Direction: "sales", Date: "2026-04-22",
		Invoices:  []invoicing.AllocationInvoice{{InvoiceID: other, AmountCents: 500}},
		Residuals: []invoicing.AllocationResidual{{Kind: "write_off", AmountCents: 500, AccountID: f.account("6000")}}}
	if _, err := invoicing.RecordManualPayment(f.ctx, f.db, writeOff, nil); !errors.Is(err, invoicing.ErrAllocationInvalid) {
		t.Fatalf("write-off without reason: %v", err)
	}
	writeOff.Residuals[0].Reason = "customer bankrupt"
	if _, err := invoicing.RecordManualPayment(f.ctx, f.db, writeOff, nil); err != nil {
		t.Fatal(err)
	}
	if st, left := f.salesState(other); st != "paid" || left != 0 {
		t.Fatalf("written off: %s %d", st, left)
	}
	var reason string
	if err := f.db.QueryRow(`SELECT detail FROM audit_log WHERE action = 'invoice_written_off'`).Scan(&reason); err != nil || reason == "" {
		t.Fatalf("write-off audit: %q %v", reason, err)
	}
	f.reconciled("2026-04-30", 0, 0)
	if f.bankLedger() != gross+300+grossO-500 {
		t.Fatalf("1910 = %d", f.bankLedger())
	}
}

func TestSupplierPaymentsSymmetric(t *testing.T) {
	f := newAllocFixture(t)
	p, gross := f.purchase(10000) // 125.50
	f.reconciled("2026-04-30", 0, gross)
	if _, err := AllocateTxn(f.ctx, f.db, f.bankRow("2026-04-15", 5000, "refund?"), AllocationRequest{
		Invoices: []invoicing.AllocationInvoice{{InvoiceID: p, AmountCents: 5000}}}, nil); !errors.Is(err, invoicing.ErrPurchaseInvoiceNotFound) && !errors.Is(err, invoicing.ErrSalesInvoiceNotFound) && !errors.Is(err, invoicing.ErrInvalidStatusTransition) {
		t.Fatalf("incoming row against a purchase: %v", err)
	}
	first := f.bankRow("2026-04-16", -5000, "Cloud Oy part 1")
	a1 := f.allocate(first, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: p, AmountCents: 5000}}})
	if st, left := f.purchaseState(p); st != "partially_paid" || left != gross-5000 {
		t.Fatalf("after part 1: %s %d", st, left)
	}
	f.reconciled("2026-04-30", 0, gross-5000)
	// The second payment also carries a 2.00 bank fee paid on top.
	second := f.bankRow("2026-04-20", -(gross - 5000 + 200), "Cloud Oy part 2 + fee")
	if _, err := AllocateTxn(f.ctx, f.db, second, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: p, AmountCents: gross}}}, nil); !errors.Is(err, invoicing.ErrOverAllocation) {
		t.Fatalf("over outstanding: %v", err)
	}
	f.allocate(second, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: p, AmountCents: gross - 5000}},
		Residuals: []invoicing.AllocationResidual{{Kind: "bank_fee", AmountCents: -200, AccountID: f.account("6300")}}})
	if st, left := f.purchaseState(p); st != "paid" || left != 0 {
		t.Fatalf("after part 2: %s %d", st, left)
	}
	f.reconciled("2026-04-30", 0, 0)
	if f.bankLedger() != -(gross + 200) {
		t.Fatalf("1910 = %d", f.bankLedger())
	}
	if _, err := invoicing.ReversePurchaseInvoice(f.ctx, f.db, p, "", nil, "x"); !errors.Is(err, invoicing.ErrInvalidStatusTransition) {
		t.Fatalf("reverse a paid purchase: %v", err)
	}
	if _, err := UndoPayment(f.ctx, f.db, a1.JournalEntryID, "", nil, "duplicate"); err != nil {
		t.Fatal(err)
	}
	if st, left := f.purchaseState(p); st != "partially_paid" || left != 5000 {
		t.Fatalf("after undo: %s %d", st, left)
	}
	f.reconciled("2026-04-30", 0, 5000)
	if _, err := invoicing.ReversePurchaseInvoice(f.ctx, f.db, p, "", nil, "x"); !errors.Is(err, invoicing.ErrInvalidStatusTransition) {
		t.Fatalf("reverse a partly paid purchase: %v", err)
	}
}

func TestPrepostedPaymentLinksWithoutSecondBankLeg(t *testing.T) {
	f := newAllocFixture(t)
	inv, gross := f.sale(10000)
	manual, err := invoicing.RecordManualPayment(f.ctx, f.db, invoicing.AllocationInput{Direction: "sales", Date: "2026-04-18",
		Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: 4000}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	row := f.bankRow("2026-04-19", 4000, "Asiakas Oy")
	view, err := GetTxnAllocations(f.ctx, f.db, row)
	if err != nil || len(view.Preposted) != 1 || view.Preposted[0].EntryID != manual.JournalEntryID {
		t.Fatalf("preposted candidates: %+v %v", view.Preposted, err)
	}
	if err = LinkPrepostedPayment(f.ctx, f.db, row, manual.JournalEntryID, nil); err != nil {
		t.Fatal(err)
	}
	if f.bankLedger() != 4000 {
		t.Fatalf("1910 = %d, want a single bank leg", f.bankLedger())
	}
	if txn := f.txn(row); txn.MatchedType != "journal_entry" || txn.RemainingCents() != 0 {
		t.Fatalf("linked row: %+v", txn)
	}
	if err = LinkPrepostedPayment(f.ctx, f.db, row, manual.JournalEntryID, nil); !errors.Is(err, ErrTxnAlreadyMatched) {
		t.Fatalf("link twice: %v", err)
	}

	// A legacy full payment booked by hand links the same way.
	other, grossO := f.sale(20000)
	entry, err := invoicing.MarkSalesInvoicePaid(f.ctx, f.db, other, "2026-04-20", nil)
	if err != nil {
		t.Fatal(err)
	}
	row2 := f.bankRow("2026-04-21", grossO, "Asiakas Oy full")
	if err = LinkPrepostedPayment(f.ctx, f.db, row2, entry, nil); err != nil {
		t.Fatal(err)
	}
	if f.bankLedger() != 4000+grossO {
		t.Fatalf("1910 = %d", f.bankLedger())
	}
	// Undo through the payment path returns the row to the queue.
	if _, err = UndoPayment(f.ctx, f.db, entry, "", nil, "wrong customer"); err != nil {
		t.Fatal(err)
	}
	if txn := f.txn(row2); txn.MatchedType != "" || txn.JournalEntryID != nil {
		t.Fatalf("row after legacy undo: %+v", txn)
	}
	f.reconciled("2026-04-30", gross-4000+grossO, 0)
}

func TestAmbiguousSameAmountStaysForUserChoice(t *testing.T) {
	f := newAllocFixture(t)
	a, gross := f.sale(10000)
	b, _ := f.sale(10000)
	row := f.bankRow("2026-04-20", gross, "Payment")
	sugs, err := SuggestMatches(f.ctx, f.db, f.txn(row))
	if err != nil || len(sugs) != 2 || sugs[0].Score != sugs[1].Score {
		t.Fatalf("ambiguous suggestions: %+v %v", sugs, err)
	}
	if (sugs[0].ID != a || sugs[1].ID != b) && (sugs[0].ID != b || sugs[1].ID != a) {
		t.Fatalf("suggested ids: %+v", sugs)
	}
	// After a partial allocation the remainder is proposed against exact outstanding only.
	f.allocate(row, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: a, AmountCents: gross - 100}}})
	if sugs, err = SuggestMatches(f.ctx, f.db, f.txn(row)); err != nil || len(sugs) != 1 || sugs[0].ID != a || !sugs[0].Partial || sugs[0].AmountCents != 100 {
		t.Fatalf("remainder suggestions: %+v %v", sugs, err)
	}
}

func TestCreditAfterPartialPaymentCappedAndRemainderEntry(t *testing.T) {
	f := newAllocFixture(t)
	inv, gross := f.sale(10000)
	row := f.bankRow("2026-04-20", gross+1000, "Paid with surplus")
	f.allocate(row, AllocationRequest{Invoices: []invoicing.AllocationInvoice{{InvoiceID: inv, AmountCents: gross - 2000}}})
	if _, err := invoicing.IssueCreditNote(f.ctx, f.db, inv, invoicing.CreditNoteInput{Date: "2026-04-21", Reason: "cancel", Scope: invoicing.CreditScopeFull}, nil); !errors.Is(err, invoicing.ErrCreditExceedsRemaining) {
		t.Fatalf("full credit after part payment: %v", err)
	}
	// Remainder of a partly allocated row is classified by the direct-entry workflow as an undoable residual.
	entry, err := CreateEntryForTxn(f.ctx, f.db, row, f.account("2010"), "customer prepayment", nil)
	if err != nil {
		t.Fatal(err)
	}
	if txn := f.txn(row); txn.MatchedType != "journal_entry" || txn.RemainingCents() != 0 {
		t.Fatalf("row after remainder entry: %+v", txn)
	}
	if f.bankLedger() != gross+1000 {
		t.Fatalf("1910 = %d", f.bankLedger())
	}
	if _, err = UndoPayment(f.ctx, f.db, entry, "", nil, "wrong account"); err != nil {
		t.Fatal(err)
	}
	if txn := f.txn(row); !txn.PartiallyAllocated() || txn.RemainingCents() != 3000 {
		t.Fatalf("row after undoing remainder: %+v", txn)
	}
	f.reconciled("2026-04-30", 2000, 0)
}
