package bank

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// testCustomerID is the customer contact (with an address) seeded by setupTestDB.
var testCustomerID int64 = 1

func setupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	_, err = sqlDB.Exec(`
		INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, address, created_at, onboarded_at)
		VALUES (1, 'Test Oy', '1234567-1', 'FI12345671', 1, 'quarterly', 1, 'Testikatu 1, 00100 Helsinki', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO contacts (id, type, name, address, created_at) VALUES (1, 'customer', 'Asiakas Oy', 'Asiakaskatu 2, 00200 Helsinki', '2026-01-01T00:00:00Z');
	`)
	if err != nil {
		t.Fatalf("insert company: %v", err)
	}
	return sqlDB
}

func TestParseCSVVariants(t *testing.T) {
	t.Run("semicolon decimal comma UTF-8 BOM and bad row", func(t *testing.T) {
		csvData := "\xEF\xBB\xBFdate;amount;description;reference\n" +
			"2026-04-25;1 255,00;Asiakas Oy payment;2026-0001\n" +
			"26.04.2026;-42,50;Bank fee;\n" +
			"bad-date;abc;;REF-BAD\n"

		res, err := ParseCSV([]byte(csvData))
		if err != nil {
			t.Fatalf("ParseCSV failed: %v", err)
		}
		if res.Delimiter != ';' {
			t.Fatalf("delimiter = %q, want ';'", res.Delimiter)
		}
		if len(res.Rows) != 3 {
			t.Fatalf("total rows = %d, want 3", len(res.Rows))
		}
		if len(res.ValidRows) != 2 || res.ErrorCount != 1 {
			t.Fatalf("valid=%d errors=%d, want 2 and 1", len(res.ValidRows), res.ErrorCount)
		}
		if res.ValidRows[0].AmountCents != 125500 || res.ValidRows[0].Reference != "2026-0001" {
			t.Fatalf("unexpected row 0: %+v", res.ValidRows[0])
		}
		if res.ValidRows[1].Date != "2026-04-26" || res.ValidRows[1].AmountCents != -4250 {
			t.Fatalf("unexpected row 1: %+v", res.ValidRows[1])
		}
		if res.Rows[2].Error == "" {
			t.Fatal("expected per-row error on row 2")
		}
	})

	t.Run("comma decimal dot without reference column", func(t *testing.T) {
		csvData := "Date,Description,Amount\n2026-05-01,\"Cloud, Inc\",-125.50\n"
		res, err := ParseCSV([]byte(csvData))
		if err != nil {
			t.Fatalf("ParseCSV failed: %v", err)
		}
		if res.Delimiter != ',' || len(res.ValidRows) != 1 {
			t.Fatalf("unexpected parse result: %+v", res)
		}
		if res.ValidRows[0].AmountCents != -12550 || res.ValidRows[0].Description != "Cloud, Inc" {
			t.Fatalf("unexpected row: %+v", res.ValidRows[0])
		}
	})

	t.Run("missing required header rejected", func(t *testing.T) {
		_, err := ParseCSV([]byte("date;amount\n2026-05-01;10.00\n"))
		if !errors.Is(err, ErrInvalidCSVHeader) {
			t.Fatalf("err = %v, want ErrInvalidCSVHeader", err)
		}
	})
}

func importAprilFixture(t *testing.T, database *sql.DB, raw string, opening, closing int64) BankImport {
	t.Helper()
	ctx := context.Background()
	in := StatementInput{Filename: "april.csv", IBAN: "FI2112345600000785", PeriodStart: "2026-04-01", PeriodEnd: "2026-04-30", Opening: &opening, Closing: &closing}
	p, err := PreviewStatement(ctx, database, []byte(raw), in)
	if err != nil {
		t.Fatal(err)
	}
	i, err := CommitStatement(ctx, database, files.NewStore(t.TempDir()), []byte(raw), in, p.Digest, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestImportedReferenceIdentifiesOneSalesInvoice(t *testing.T) {
	ctx := context.Background()
	database := setupTestDB(t)
	issue := func(name, reference string) int64 {
		t.Helper()
		id, err := invoicing.CreateSalesDraft(ctx, database, invoicing.SalesInvoiceInput{
			CustomerName: name, Date: "2026-04-15", PaymentReference: reference,
			Lines: []invoicing.SalesLineInput{{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = invoicing.FinaliseSalesInvoice(ctx, database, id, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	other := issue("Same amount", "")
	target := issue("Correct customer", "00012 34561")
	creditID := issue("Credited customer", "")
	credit, err := invoicing.IssueCreditNote(ctx, database, creditID, invoicing.CreditNoteInput{Date: "2026-04-18", Reason: "Cancelled"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoicing.GetSalesInvoice(ctx, database, target)
	if err != nil {
		t.Fatal(err)
	}
	rf := strings.ToLower(inv.RFReference[:4] + " " + inv.RFReference[4:])
	csv := "date;amount;description;reference\n" +
		"2026-04-19;125,50;No buyer info;" + rf + "\n" +
		"2026-04-20;125,50;Credit is not a receivable;" + credit.PaymentReference + "\n" +
		"2026-04-21;125,49;Short payment;1234561\n"
	if i := importAprilFixture(t, database, csv, 0, 37649); i.RowCount != 3 {
		t.Fatalf("import: %+v", i)
	}
	paddedDomestic := BankTransaction{AmountCents: 12550, Reference: "00 000 000 000 001 234 561"}
	if matches, matchErr := SuggestMatches(ctx, database, paddedDomestic); matchErr != nil || len(matches) != 1 || matches[0].ID != target {
		t.Fatalf("padded domestic suggestions = %+v, %v", matches, matchErr)
	}
	rows, err := ListTransactions(ctx, database, "unmatched")
	if err != nil || len(rows) != 3 {
		t.Fatalf("transactions = %+v, %v", rows, err)
	}
	for _, row := range rows {
		if row.Date == "2026-04-21" {
			// A verified reference with a short amount proposes a partial allocation, never an exact match.
			if len(row.Suggestions) != 1 || row.Suggestions[0].ID != target || !row.Suggestions[0].Partial || row.Suggestions[0].AmountCents != 12549 {
				t.Fatalf("short payment suggestions: %+v", row.Suggestions)
			}
			if _, err = MatchToInvoice(ctx, database, row.ID, "sales_invoice", target, nil); !errors.Is(err, ErrMatchMismatch) {
				t.Fatalf("short payment matched in full: %v", err)
			}
			continue
		}
		if row.Date != "2026-04-19" {
			if len(row.Suggestions) != 0 {
				t.Fatalf("unexpected match for %s: %+v", row.Description, row.Suggestions)
			}
			continue
		}
		if len(row.Suggestions) != 1 || row.Suggestions[0].ID != target {
			t.Fatalf("RF suggestions = %+v", row.Suggestions)
		}
		if _, err = MatchToInvoice(ctx, database, row.ID, "sales_invoice", other, nil); !errors.Is(err, ErrMatchReference) {
			t.Fatalf("wrong invoice match: %v", err)
		}
		if _, err = MatchToInvoice(ctx, database, row.ID, "sales_invoice", target, nil); err != nil {
			t.Fatal(err)
		}
	}
	inv, err = invoicing.GetSalesInvoice(ctx, database, target)
	if err != nil || inv.Status != "paid" {
		t.Fatalf("invoice status = %q, %v", inv.Status, err)
	}
}

func TestImportSuggestMatchCreateEntryIgnoreAndBalanceWarning(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupTestDB(t)

	// Create and finalise a sales invoice for 1255.00 EUR.
	salesID, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{
		ContactID:    &testCustomerID,
		CustomerName: "Asiakas Oy",
		Date:         "2026-04-15",
		DueDate:      "2026-04-29",
		VATTreatment: "domestic",
		Lines: []invoicing.SalesLineInput{
			{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 100000, VATRateBP: 2550},
		},
	}, nil)
	if err != nil {
		t.Fatalf("CreateSalesDraft: %v", err)
	}
	invNum, err := invoicing.FinaliseSalesInvoice(ctx, sqlDB, salesID, nil)
	if err != nil {
		t.Fatalf("FinaliseSalesInvoice: %v", err)
	}

	// Create an unpaid purchase invoice for 125.50 EUR.
	acc6100, err := ledger.GetAccountByCode(ctx, sqlDB, "6100")
	if err != nil {
		t.Fatalf("get 6100: %v", err)
	}
	purchID, err := invoicingtest.PostPurchase(t, sqlDB, invoicing.PurchaseInvoiceInput{
		SupplierName: "Cloud Oy",
		InvoiceRef:   "CLD-99",
		Date:         "2026-04-18",
		DueDate:      "2026-05-02",
		VATTreatment: "domestic",
		Lines: []invoicing.PurchaseLineInput{
			{Description: "Hosting", AccountID: acc6100.ID, QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550},
		},
	})
	if err != nil {
		t.Fatalf("CreatePurchaseInvoice: %v", err)
	}

	// Import CSV with 4 rows: incoming customer payment, outgoing purchase payment, owner contribution, ignored row.
	csvData := strings.Join([]string{
		"date;amount;description;reference",
		"2026-04-25;1255,00;Asiakas Oy;" + invNum,
		"2026-04-26;-125,50;Cloud Oy CLD-99;CLD-99",
		"2026-04-27;5000,00;Owner capital injection;",
		"2026-04-28;-10,00;Duplicate pending auth;",
	}, "\n")
	if i := importAprilFixture(t, sqlDB, csvData, 1000, 612950); i.RowCount != 4 {
		t.Fatalf("import: %+v", i)
	}

	// Before matching, 1910 is 0 while statement closing is 6129.50 -> mismatch warning.
	status, err := GetReconcileStatus(ctx, sqlDB)
	if err != nil {
		t.Fatalf("GetReconcileStatus: %v", err)
	}
	if !status.Mismatch || status.Ledger1910Cents != 0 {
		t.Fatalf("expected mismatch before reconciling: %+v", status)
	}

	txns, err := ListTransactions(ctx, sqlDB, "unmatched")
	if err != nil || len(txns) != 4 {
		t.Fatalf("ListTransactions len=%d err=%v", len(txns), err)
	}

	// Find rows by amount and test suggestions.
	var salesTxnID, purchTxnID, ownerTxnID, ignoreTxnID int64
	for _, tv := range txns {
		switch tv.AmountCents {
		case 125500:
			salesTxnID = tv.ID
			if len(tv.Suggestions) != 1 || tv.Suggestions[0].Kind != "sales_invoice" || tv.Suggestions[0].ID != salesID {
				t.Fatalf("expected sales suggestion, got %+v", tv.Suggestions)
			}
		case -12550:
			purchTxnID = tv.ID
			if len(tv.Suggestions) != 1 || tv.Suggestions[0].Kind != "purchase_invoice" || tv.Suggestions[0].ID != purchID {
				t.Fatalf("expected purchase suggestion, got %+v", tv.Suggestions)
			}
		case 500000:
			ownerTxnID = tv.ID
		case -1000:
			ignoreTxnID = tv.ID
		}
	}

	// Match incoming -> sales invoice (calls MarkPaid + links payment.bank_txn_id).
	if _, matchErr := MatchToInvoice(ctx, sqlDB, salesTxnID, "sales_invoice", salesID, nil); matchErr != nil {
		t.Fatalf("MatchToInvoice sales: %v", matchErr)
	}
	var linkedBankTxnID sql.NullInt64
	if scanErr := sqlDB.QueryRow(`SELECT bank_txn_id FROM payments WHERE kind = 'sales' AND invoice_id = ?`, salesID).Scan(&linkedBankTxnID); scanErr != nil || !linkedBankTxnID.Valid || linkedBankTxnID.Int64 != salesTxnID {
		t.Fatalf("payment bank_txn_id = %+v, want %d (err=%v)", linkedBankTxnID, salesTxnID, scanErr)
	}

	// Match outgoing -> purchase invoice.
	if _, matchErr := MatchToInvoice(ctx, sqlDB, purchTxnID, "purchase_invoice", purchID, nil); matchErr != nil {
		t.Fatalf("MatchToInvoice purchase: %v", matchErr)
	}

	// Create entry for owner contribution against 2080 equity.
	acc2080, err := ledger.GetAccountByCode(ctx, sqlDB, "2080")
	if err != nil {
		t.Fatalf("get 2080: %v", err)
	}
	if _, ceErr := CreateEntryForTxn(ctx, sqlDB, ownerTxnID, acc2080.ID, "Owner equity contribution", nil); ceErr != nil {
		t.Fatalf("CreateEntryForTxn owner: %v", ceErr)
	}

	// Ignore requires non-empty reason.
	if igErr := IgnoreTxn(ctx, sqlDB, ignoreTxnID, "   ", nil); !errors.Is(igErr, ErrIgnoreReasonRequired) {
		t.Fatalf("IgnoreTxn blank reason err = %v, want ErrIgnoreReasonRequired", igErr)
	}
	if igErr := IgnoreTxn(ctx, sqlDB, ignoreTxnID, "Pending hold reversed by bank", nil); igErr != nil {
		t.Fatalf("IgnoreTxn: %v", igErr)
	}

	var matchedType, desc string
	var jeID sql.NullInt64
	if scanErr := sqlDB.QueryRow(`SELECT matched_type, description, journal_entry_id FROM bank_transactions WHERE id = ?`, ignoreTxnID).Scan(&matchedType, &desc, &jeID); scanErr != nil {
		t.Fatalf("query ignored txn: %v", scanErr)
	}
	if matchedType != "ignored" || jeID.Valid || !strings.Contains(desc, "Pending hold reversed by bank") {
		t.Fatalf("unexpected ignored row: matchedType=%q jeID=%+v desc=%q", matchedType, jeID, desc)
	}

	// Unmatched list should now be empty, and 1910 balance should equal statement closing 6129.50!
	unmatched, err := ListTransactions(ctx, sqlDB, "unmatched")
	if err != nil || len(unmatched) != 0 {
		t.Fatalf("unmatched len=%d err=%v, want 0", len(unmatched), err)
	}
	status, err = GetReconcileStatus(ctx, sqlDB)
	if err != nil {
		t.Fatalf("GetReconcileStatus after: %v", err)
	}
	if status.Mismatch || status.Ledger1910Cents != 612950 {
		t.Fatalf("expected balanced 1910 = 612950, got %+v", status)
	}
}

func TestGenericPaymentReversalRefusedAndPaymentUndoKeepsStatusConsistent(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupTestDB(t)
	salesID, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{
		ContactID: &testCustomerID, CustomerName: "Asiakas Oy", Date: "2026-04-15", DueDate: "2026-04-29", VATTreatment: "domestic",
		Lines: []invoicing.SalesLineInput{{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 100000, VATRateBP: 2550}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	invNum, err := invoicing.FinaliseSalesInvoice(ctx, sqlDB, salesID, nil)
	if err != nil {
		t.Fatal(err)
	}
	importAprilFixture(t, sqlDB, "date;amount;description;reference\n2026-04-25;1255,00;Asiakas Oy;"+invNum+"\n2026-04-27;5000,00;Owner capital;\n", 0, 625500)
	txns, err := ListTransactions(ctx, sqlDB, "unmatched")
	if err != nil || len(txns) != 2 {
		t.Fatalf("unmatched rows = %d, %v", len(txns), err)
	}
	var payTxn, ownerTxn int64
	for _, tv := range txns {
		if tv.AmountCents == 125500 {
			payTxn = tv.ID
		} else {
			ownerTxn = tv.ID
		}
	}
	payEntry, err := MatchToInvoice(ctx, sqlDB, payTxn, "sales_invoice", salesID, nil)
	if err != nil {
		t.Fatal(err)
	}
	acc2010, err := ledger.GetAccountByCode(ctx, sqlDB, "2010")
	if err != nil {
		t.Fatal(err)
	}
	ownerEntry, err := CreateEntryForTxn(ctx, sqlDB, ownerTxn, acc2010.ID, "Share capital", nil)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoicing.GetSalesInvoice(ctx, sqlDB, salesID)
	if err != nil || inv.JournalEntryID == nil {
		t.Fatalf("sales invoice: %+v, %v", inv, err)
	}

	// The generic reversal (web journal and journal_entry_reverse tool) refuses
	// managed entries and names the workflow that keeps status rows consistent.
	for entry, workflow := range map[int64]string{payEntry: ledger.WorkflowPaymentUndo, ownerEntry: ledger.WorkflowPaymentUndo, *inv.JournalEntryID: ledger.WorkflowCreditNote} {
		tx, txErr := sqlDB.BeginTx(ctx, nil)
		if txErr != nil {
			t.Fatal(txErr)
		}
		_, revErr := tax.ReverseEntry(ctx, tx, entry, "2026-04-30", nil, "generic")
		_ = tx.Rollback()
		var mse *ledger.ManagedSourceError
		if !errors.As(revErr, &mse) || mse.Workflow != workflow || !strings.Contains(revErr.Error(), ledger.WorkflowDescription(workflow)) {
			t.Fatalf("generic reversal of entry %d: %v, want %s", entry, revErr, workflow)
		}
	}

	if _, undoPaymentErr := UndoPayment(ctx, sqlDB, payEntry, "2026-04-25", nil, " "); !errors.Is(undoPaymentErr, ledger.ErrReasonRequired) {
		t.Fatalf("undo without reason: %v", undoPaymentErr)
	}
	revID, err := UndoPayment(ctx, sqlDB, payEntry, "2026-04-25", nil, "paid by another customer")
	if err != nil {
		t.Fatal(err)
	}
	var status, matched string
	var reversal sql.NullInt64
	var linkedEntry sql.NullInt64
	if err := sqlDB.QueryRow(`SELECT s.status, p.reversal_entry_id, b.matched_type, b.journal_entry_id
		FROM sales_invoices s JOIN payments p ON p.invoice_id = s.id AND p.kind = 'sales'
		JOIN bank_transactions b ON b.id = ? WHERE s.id = ?`, payTxn, salesID).Scan(&status, &reversal, &matched, &linkedEntry); err != nil {
		t.Fatal(err)
	}
	if status != "sent" || reversal.Int64 != revID || matched != "" || linkedEntry.Valid {
		t.Fatalf("after undo: status=%q reversal=%v matched=%q entry=%v", status, reversal, matched, linkedEntry)
	}
	if _, err := UndoPayment(ctx, sqlDB, payEntry, "2026-04-25", nil, "again"); err == nil {
		t.Fatal("payment undone twice")
	}
	if _, err := MatchToInvoice(ctx, sqlDB, payTxn, "sales_invoice", salesID, nil); err != nil {
		t.Fatalf("re-match after undo: %v", err)
	}

	if _, err := UndoPayment(ctx, sqlDB, ownerEntry, "2026-04-27", nil, "wrong account"); err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.QueryRow(`SELECT matched_type FROM bank_transactions WHERE id = ?`, ownerTxn).Scan(&matched); err != nil || matched != "" {
		t.Fatalf("bank entry row after undo: %q, %v", matched, err)
	}
	if _, err := UndoPayment(ctx, sqlDB, *inv.JournalEntryID, "2026-04-30", nil, "not a payment"); !errors.Is(err, ErrNotPaymentEntry) {
		t.Fatalf("undo of invoice entry: %v", err)
	}
}
