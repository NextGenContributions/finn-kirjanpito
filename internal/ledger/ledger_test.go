package ledger

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
)

func TestLedgerValidationReversalLocksAndTrialBalance(t *testing.T) {
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	ctx := context.Background()

	bank, err := GetAccountByCode(ctx, sqlDB, "1910")
	if err != nil {
		t.Fatalf("get 1910: %v", err)
	}
	sales, err := GetAccountByCode(ctx, sqlDB, "4000")
	if err != nil {
		t.Fatalf("get 4000: %v", err)
	}
	equity, err := GetAccountByCode(ctx, sqlDB, "2010")
	if err != nil {
		t.Fatalf("get 2010: %v", err)
	}

	// Unbalanced entry refused.
	_, err = CreateEntry(ctx, sqlDB, EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-03-10",
		Description:      "Unbalanced",
		Lines: []PostingInput{
			{AccountID: bank.ID, DebitCents: 10000},
			{AccountID: sales.ID, CreditCents: 9900},
		},
	})
	if !errors.Is(err, ErrUnbalanced) {
		t.Fatalf("unbalanced err = %v, want ErrUnbalanced", err)
	}

	// Too few lines refused.
	_, err = CreateEntry(ctx, sqlDB, EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-03-10",
		Description:      "Single line",
		Lines: []PostingInput{
			{AccountID: bank.ID, DebitCents: 10000},
		},
	})
	if !errors.Is(err, ErrTooFewLines) {
		t.Fatalf("single line err = %v, want ErrTooFewLines", err)
	}

	// Both sides positive or both zero refused.
	_, err = CreateEntry(ctx, sqlDB, EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-03-10",
		Description:      "Two-sided line",
		Lines: []PostingInput{
			{AccountID: bank.ID, DebitCents: 10000, CreditCents: 5000},
			{AccountID: sales.ID, CreditCents: 5000},
		},
	})
	if !errors.Is(err, ErrInvalidPostingSide) {
		t.Fatalf("two-sided err = %v, want ErrInvalidPostingSide", err)
	}

	unsupported := EntryInput{Date: "2026-03-10", Description: "Missing support", Lines: []PostingInput{
		{AccountID: bank.ID, DebitCents: 100}, {AccountID: equity.ID, CreditCents: 100},
	}}
	for _, source := range []string{"", SourceManual, SourcePurchaseInvoice} {
		unsupported.SourceType = source
		if _, err = CreateEntry(ctx, sqlDB, unsupported); !errors.Is(err, ErrSupportRequired) {
			t.Fatalf("missing %s support: %v", source, err)
		}
	}
	unsupported.SourceType = SourceManual
	unsupported.Store = files.NewStore(t.TempDir())
	unsupported.SupportFile = &files.Upload{Filename: "invalid.png", Reader: strings.NewReader("not a receipt")}
	if _, err = CreateEntry(ctx, sqlDB, unsupported); !errors.Is(err, files.ErrUnsupportedType) {
		t.Fatal(err)
	}

	// Valid entry succeeds and writes audit log.
	entryID, err := CreateEntry(ctx, sqlDB, EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-03-10",
		Description:      "Share capital deposit",
		SourceType:       "manual",
		Lines: []PostingInput{
			{AccountID: bank.ID, DebitCents: 2500_00},
			{AccountID: equity.ID, CreditCents: 2500_00},
		},
	})
	if err != nil {
		t.Fatalf("CreateEntry valid: %v", err)
	}

	detail, err := GetEntry(ctx, sqlDB, entryID)
	if err != nil {
		t.Fatalf("GetEntry: %v", err)
	}
	if detail.Number != 1 || detail.TotalCents != 2500_00 || len(detail.Postings) != 2 || detail.SupportReference != "Test archive #1" {
		t.Fatalf("unexpected entry detail: %+v", detail)
	}
	if exp := ExplainEntry(detail.Entry, detail.Postings, "en"); !strings.Contains(exp, "1910") || !strings.Contains(exp, "2010") {
		t.Fatalf("unexpected EN explanation: %q", exp)
	}
	if expFI := ExplainEntry(detail.Entry, detail.Postings, "fi"); !strings.Contains(expFI, "Debet") || !strings.Contains(expFI, "Kredit") {
		t.Fatalf("unexpected FI explanation: %q", expFI)
	}

	// Trial balance balances.
	tb, err := TrialBalance(ctx, sqlDB, "2026-01-01", "2026-12-31")
	if err != nil {
		t.Fatalf("TrialBalance: %v", err)
	}
	if !tb.Balanced || tb.TotalDebitCents != 2500_00 || tb.TotalCreditCents != 2500_00 {
		t.Fatalf("unexpected trial balance: %+v", tb)
	}

	// Reversal swaps debit/credit and blocks double-reversal.
	revID, err := ReverseEntryDB(ctx, sqlDB, entryID, "2026-03-11", nil, "Correction")
	if err != nil {
		t.Fatalf("ReverseEntryDB: %v", err)
	}
	revDetail, err := GetEntry(ctx, sqlDB, revID)
	if err != nil {
		t.Fatalf("GetEntry rev: %v", err)
	}
	if revDetail.Reverses == nil || *revDetail.Reverses != entryID {
		t.Fatalf("expected reverses=%d, got %v", entryID, revDetail.Reverses)
	}
	origDetail, err := GetEntry(ctx, sqlDB, entryID)
	if err != nil {
		t.Fatalf("GetEntry original after reversal: %v", err)
	}
	if origDetail.ReversedBy == nil || *origDetail.ReversedBy != revID {
		t.Fatalf("expected original reversed_by=%d, got %v", revID, origDetail.ReversedBy)
	}
	if _, revErr := ReverseEntryDB(ctx, sqlDB, entryID, "2026-03-12", nil, "Second reversal"); !errors.Is(revErr, ErrAlreadyReversed) {
		t.Fatalf("double reversal err = %v, want ErrAlreadyReversed", revErr)
	}

	// Period lock blocks posting and reversing into locked period.
	if lockErr := LockPeriod(ctx, sqlDB, "2026-02", LockManual, "", "test lock", nil); lockErr != nil {
		t.Fatalf("LockPeriod: %v", lockErr)
	}
	_, err = CreateEntry(ctx, sqlDB, EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-02-15",
		Description:      "Locked month post",
		Lines: []PostingInput{
			{AccountID: bank.ID, DebitCents: 1000},
			{AccountID: sales.ID, CreditCents: 1000},
		},
	})
	if !errors.Is(err, ErrPeriodLocked) {
		t.Fatalf("locked post err = %v, want ErrPeriodLocked", err)
	}

	// Audit log contains entries.
	audits, err := ListAuditLog(ctx, sqlDB, 20)
	if err != nil || len(audits) < 3 {
		t.Fatalf("expected audit log entries, got len=%d err=%v", len(audits), err)
	}
}

func TestPostedEntryAndPostingRowsAreImmutableInDatabase(t *testing.T) {
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	ctx := context.Background()
	bank, err := GetAccountByCode(ctx, sqlDB, "1910")
	if err != nil {
		t.Fatal(err)
	}
	equity, err := GetAccountByCode(ctx, sqlDB, "2010")
	if err != nil {
		t.Fatal(err)
	}
	entryID, err := CreateEntry(ctx, sqlDB, EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-03-10",
		Description:      "Share capital",
		Lines: []PostingInput{
			{AccountID: bank.ID, DebitCents: 1000},
			{AccountID: equity.ID, CreditCents: 1000},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var postingID int64
	if err := sqlDB.QueryRow(`SELECT id FROM postings WHERE entry_id = ? ORDER BY id LIMIT 1`, entryID).Scan(&postingID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		sql  string
		args []any
	}{
		{"posting update", `UPDATE postings SET debit_cents = 999 WHERE id = ?`, []any{postingID}},
		{"posting delete", `DELETE FROM postings WHERE id = ?`, []any{postingID}},
		{"entry update", `UPDATE journal_entries SET description = 'edited' WHERE id = ?`, []any{entryID}},
		{"entry delete", `DELETE FROM journal_entries WHERE id = ?`, []any{entryID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sqlDB.ExecContext(ctx, tc.sql, tc.args...); err == nil {
				t.Fatal("mutation unexpectedly succeeded")
			}
		})
	}
}

func TestAccountsCreateAndArchiveRules(t *testing.T) {
	sqlDB, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()
	ctx := context.Background()

	// Refuses archiving system account 1910.
	bank, err := GetAccountByCode(ctx, sqlDB, "1910")
	if err != nil {
		t.Fatalf("get 1910: %v", err)
	}
	if archErr := ArchiveAccount(ctx, sqlDB, bank.ID, true, nil); !errors.Is(archErr, ErrSystemAccount) {
		t.Fatalf("archive system account err = %v, want ErrSystemAccount", archErr)
	}

	// Create custom account, post non-zero balance, verify archive refused, zero out, verify archive allowed.
	customID, err := CreateAccount(ctx, sqlDB, CreateAccountInput{
		Code:   "6750",
		NameFI: "Testikulu",
		NameEN: "Test expense",
		Type:   "expense",
	}, nil)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	entryID, err := CreateEntry(ctx, sqlDB, EntryInput{
		SupportReference: "Test archive #1",
		Date:             "2026-04-01",
		Description:      "Test custom expense",
		Lines: []PostingInput{
			{AccountID: customID, DebitCents: 5000},
			{AccountID: bank.ID, CreditCents: 5000},
		},
	})
	if err != nil {
		t.Fatalf("CreateEntry custom: %v", err)
	}

	if err := ArchiveAccount(ctx, sqlDB, customID, true, nil); !errors.Is(err, ErrAccountNonZeroBalance) {
		t.Fatalf("archive non-zero account err = %v, want ErrAccountNonZeroBalance", err)
	}

	if _, err := ReverseEntryDB(ctx, sqlDB, entryID, "2026-04-02", nil, "Zero out"); err != nil {
		t.Fatalf("ReverseEntryDB: %v", err)
	}
	if err := ArchiveAccount(ctx, sqlDB, customID, true, nil); err != nil {
		t.Fatalf("archive zeroed account err = %v, want nil", err)
	}
}
