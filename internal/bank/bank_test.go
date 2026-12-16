package bank

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func setupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	_, err = sqlDB.Exec(`
		INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, created_at, onboarded_at)
		VALUES (1, 'Test Oy', '1234567-8', 'FI12345678', 1, 'quarterly', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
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

func TestDuplicateWarningsPropagateQueryErrors(t *testing.T) {
	database := setupTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := MarkDuplicateWarnings(ctx, database, []ParsedRow{{RowNum: 1, Date: "2026-01-01", AmountCents: 100, Description: "test"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("duplicate check error = %v, want context cancellation", err)
	}
}

func TestImportSuggestMatchCreateEntryIgnoreAndBalanceWarning(t *testing.T) {
	ctx := context.Background()
	sqlDB := setupTestDB(t)

	// Create and finalise a sales invoice for 1255.00 EUR.
	salesID, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{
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
	purchID, err := invoicing.CreatePurchaseInvoice(ctx, sqlDB, invoicing.PurchaseInvoiceInput{
		SupplierName: "Cloud Oy",
		InvoiceRef:   "CLD-99",
		Date:         "2026-04-18",
		DueDate:      "2026-05-02",
		VATTreatment: "domestic",
		Lines: []invoicing.PurchaseLineInput{
			{Description: "Hosting", AccountID: acc6100.ID, QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550},
		},
	}, nil)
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
	parsed, err := ParseCSV([]byte(csvData))
	if err != nil {
		t.Fatalf("ParseCSV: %v", err)
	}
	closing := int64(612950) // 1255.00 - 125.50 + 5000.00 = 6129.50 EUR
	_, count, err := ImportRows(ctx, sqlDB, "april.csv", parsed.Rows, &closing, nil)
	if err != nil || count != 4 {
		t.Fatalf("ImportRows count=%d err=%v", count, err)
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
