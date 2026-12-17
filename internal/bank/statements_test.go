package bank

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestStatementSourceReplayReplacementAndDeletion(t *testing.T) {
	ctx := context.Background()
	database := setupTestDB(t)
	user, err := auth.CreateUser(ctx, database, "bank@example.com", "Bank user", "some secure test password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	store := files.NewStore(t.TempDir())
	opening, closing := int64(10000), int64(12200)
	in := StatementInput{Filename: "my-bank.csv", IBAN: "fi21 1234 5600 0007 85", PeriodStart: "2026-04-01", PeriodEnd: "2026-04-30",
		Opening: &opening, Closing: &closing, SaveProfile: "My bank"}
	raw := []byte("Kirjausp\xe4iv\xe4\tVeloitus\tHyvitys\tMaksaja/saaja\tViesti\tViite\tArkistointitunnus\r\n" +
		"2.4.2026\t\t11,00\tM\xe4ki\tSiirto\tRF18539007547034\tARK1\r\n" +
		"2.4.2026\t\t11,00\tM\xe4ki\tSiirto\tRF18539007547034\tARK1\r\n" +
		"bad\t\tnope\tM\xe4ki\tVirhe\t\t\r\n")
	preview := func(source []byte, options StatementInput) StatementPreview {
		t.Helper()
		p, pErr := PreviewStatement(ctx, database, source, options)
		if pErr != nil {
			t.Fatal(pErr)
		}
		return p
	}
	p := preview(raw, in)
	if p.Parsed.Format.Encoding != "latin-1" || p.Parsed.Format.Delimiter != "\t" ||
		p.Parsed.Format.DateFormat != "dmy" || p.Parsed.Format.Decimal != "," || !p.Parsed.Format.Header ||
		len(p.Parsed.ValidRows) != 2 || len(p.Skipped) != 1 || p.Skipped[0].Line != 4 ||
		p.SourceDifferenceCents != 0 || p.Parsed.ValidRows[0].Counterparty != "Mäki" ||
		p.Parsed.ValidRows[0].Reference != "RF18539007547034" || p.Parsed.ValidRows[0].ArchivedReference != "ARK1" {
		t.Fatalf("unexpected preview: %+v", p)
	}
	changed := in
	changed.PeriodStart = "2026-04-02"
	if _, commitErr := CommitStatement(ctx, database, store, raw, changed, p.Digest, false, &user); !errors.Is(commitErr, ErrStatementStale) {
		t.Fatalf("changed period commit: %v", commitErr)
	}
	statement, err := CommitStatement(ctx, database, store, raw, in, p.Digest, false, &user)
	if err != nil || statement.RowCount != 2 || statement.ImportedBy == nil || *statement.ImportedBy != user ||
		statement.SHA256 != p.SHA256 || statement.SizeBytes != int64(len(raw)) || len(statement.Skipped) != 1 {
		t.Fatalf("commit: %+v, %v", statement, err)
	}
	rows, err := ListTransactions(ctx, database, "all")
	if err != nil || len(rows) != 2 || rows[0].SourceLine == nil || rows[1].SourceLine == nil ||
		*rows[0].SourceLine == *rows[1].SourceLine || rows[0].ArchivedReference != "ARK1" {
		t.Fatalf("genuine identical rows: %+v, %v", rows, err)
	}
	in.Filename = "renamed.csv"
	if dup := preview(raw, in); dup.DuplicateID != statement.ID {
		t.Fatalf("duplicate preview: %+v", dup)
	}
	if _, commitErr := CommitStatement(ctx, database, store, raw, in, p.Digest, false, &user); !errors.Is(commitErr, ErrDuplicateStatement) {
		t.Fatalf("duplicate commit: %v", commitErr)
	}
	updated := append(append([]byte(nil), raw...), '\n')
	in.ProfileName, in.SaveProfile = "My bank", ""
	overlap := preview(updated, in)
	if len(overlap.OverlapIDs) != 1 || overlap.OverlapIDs[0] != statement.ID || !overlap.CanReplace ||
		overlap.Parsed.Format != p.Parsed.Format {
		t.Fatalf("overlap/profile: %+v", overlap)
	}
	other := in
	other.IBAN = "FI5542345670000081"
	if _, previewErr := PreviewStatement(ctx, database, updated, other); !errors.Is(previewErr, ErrStatementProfile) {
		t.Fatalf("profile must be account-specific: %v", previewErr)
	}
	other.ProfileName = ""
	if o := preview(updated, other); len(o.OverlapIDs) != 0 {
		t.Fatalf("different IBAN blocked by overlap: %+v", o)
	}
	if _, commitErr := CommitStatement(ctx, database, store, updated, in, overlap.Digest, false, &user); !errors.Is(commitErr, ErrStatementOverlap) {
		t.Fatalf("unconfirmed overlap: %v", commitErr)
	}
	member, err := auth.CreateUser(ctx, database, "member@example.test", "Bank member", "a long test password", "member")
	if err != nil {
		t.Fatal(err)
	}
	if _, commitErr := CommitStatement(ctx, database, store, updated, in, overlap.Digest, true, &member); !errors.Is(commitErr, ledger.ErrAdminRequired) {
		t.Fatalf("member could delete via replacement: %v", commitErr)
	}
	if deleteErr := DeleteBatch(ctx, database, statement.ID, "Wrong export", &member); !errors.Is(deleteErr, ledger.ErrAdminRequired) {
		t.Fatalf("member could delete a statement: %v", deleteErr)
	}
	partial := in
	partial.PeriodEnd = "2026-04-15"
	if o := preview(updated, partial); o.CanReplace {
		t.Fatalf("partially covered period is replaceable: %+v", o)
	}
	unavailable := files.NewStore(t.TempDir() + "/missing")
	if _, commitErr := CommitStatement(ctx, database, unavailable, updated, in, overlap.Digest, true, &user); commitErr == nil {
		t.Fatal("replacement succeeded without a file store")
	}
	if old, readErr := GetImport(ctx, database, statement.ID); readErr != nil || old.DeletedAt != "" {
		t.Fatalf("failed replacement removed the existing statement: %+v, %v", old, readErr)
	}
	replacement, err := CommitStatement(ctx, database, store, updated, in, overlap.Digest, true, &user)
	if err != nil {
		t.Fatal(err)
	}
	if err := DeleteBatch(ctx, database, replacement.ID, "Wrong export", &user); err != nil {
		t.Fatal(err)
	}
	if n, err := CountUnmatchedTransactions(ctx, database); err != nil || n != 0 {
		t.Fatalf("removed rows in queue: %d, %v", n, err)
	}
	for _, i := range []BankImport{statement, replacement} {
		history, err := GetImport(ctx, database, i.ID)
		if err != nil || history.DeletedAt == "" || history.DeletedBy == nil || *history.DeletedBy != user || history.DeletionReason == "" {
			t.Fatalf("retention history: %+v, %v", history, err)
		}
		file, err := store.OpenVerified(history.FilePath, history.SHA256, history.SizeBytes)
		if err != nil {
			t.Fatal(err)
		}
		got, readErr := io.ReadAll(file)
		_ = file.Close()
		if readErr != nil || (i.ID == statement.ID && string(got) != string(raw)) ||
			(i.ID == replacement.ID && string(got) != string(updated)) {
			t.Fatalf("original file changed: %q, %v", got, readErr)
		}
	}
	var rowsDeleted, audits int
	if err := database.QueryRow(`SELECT (SELECT COUNT(*) FROM bank_transactions WHERE deleted_at IS NOT NULL),
		(SELECT COUNT(*) FROM audit_log WHERE action='bank_batch_deleted' AND user_id=?)`, user).Scan(&rowsDeleted, &audits); err != nil || rowsDeleted != 4 || audits != 2 {
		t.Fatalf("deleted rows/audits: %d/%d, %v", rowsDeleted, audits, err)
	}
	if dup := preview(raw, in); dup.DuplicateID != statement.ID {
		t.Fatalf("removed file was not blocked: %+v", dup)
	}
	if err := IgnoreTxn(ctx, database, rows[0].ID, "should not be possible", &user); !errors.Is(err, ErrTxnNotFound) {
		t.Fatalf("removed transaction was accessible: %v", err)
	}
}

func TestStatementCutoffAndAuditedExplanation(t *testing.T) {
	ctx := context.Background()
	database := setupTestDB(t)
	i := importAprilFixture(t, database, "date;amount;description\n2026-04-25;100,00;Transfer\n", 0, 11000)
	if !i.HasDifference() || !i.SourceMismatch() || *i.SourceDifferenceCents != -1000 || i.LedgerDifferenceCents != -11000 {
		t.Fatalf("initial differences: %+v", i)
	}
	bankAccount, err := ledger.GetAccountByCode(ctx, database, "1910")
	if err != nil {
		t.Fatal(err)
	}
	equity, err := ledger.GetAccountByCode(ctx, database, "2080")
	if err != nil {
		t.Fatal(err)
	}
	post := func(date string, cents int64) {
		t.Helper()
		if _, postErr := ledger.CreateEntry(ctx, database, ledger.EntryInput{Date: date, Description: "Bank transfer",
			SupportReference: "Owner transfer record", Lines: []ledger.PostingInput{
				{AccountID: bankAccount.ID, DebitCents: cents}, {AccountID: equity.ID, CreditCents: cents},
			}}); postErr != nil {
			t.Fatal(postErr)
		}
	}
	post("2026-05-01", 50000)
	status, err := GetReconcileStatus(ctx, database)
	if err != nil || status.Ledger1910Cents != 50000 || status.DiffCents != -11000 || !status.Mismatch {
		t.Fatalf("later activity polluted cutoff: %+v, %v", status, err)
	}
	if explainErr := ExplainDifference(ctx, database, i.ID, 0, "One source movement was missing from the export", nil); explainErr != nil {
		t.Fatal(explainErr)
	}
	if explained, readErr := GetImport(ctx, database, i.ID); readErr != nil || !explained.Explained() || explained.ExplainedAt == "" {
		t.Fatalf("explanation: %+v, %v", explained, readErr)
	}
	post("2026-04-28", 10000)
	if explainErr := ExplainDifference(ctx, database, i.ID, 0, "stale review", nil); !errors.Is(explainErr, ErrStatementStale) {
		t.Fatalf("stale explanation: %v", explainErr)
	}
	if changed, readErr := GetImport(ctx, database, i.ID); readErr != nil || changed.Explained() || changed.LedgerDifferenceCents != -1000 || changed.Explanation == "" {
		t.Fatalf("changed cutoff: %+v, %v", changed, readErr)
	}
	txs, err := ListTransactions(ctx, database, "unmatched")
	if err != nil || len(txs) != 1 {
		t.Fatalf("unmatched: %+v, %v", txs, err)
	}
	if _, postErr := CreateEntryForTxn(ctx, database, txs[0].ID, equity.ID, "Post bank transfer", nil); postErr != nil {
		t.Fatal(postErr)
	}
	admin, err := auth.CreateUser(ctx, database, "bank@example.com", "Bank admin", "a long test password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := DeleteBatch(ctx, database, i.ID, "Should refuse linked rows", &admin); !errors.Is(err, ErrBatchPosted) {
		t.Fatalf("deleting posted batch: %v", err)
	}
}

func TestStatementFormatDetectionAndUnsupportedInputs(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		sep  rune
		date string
		want int64
	}{
		{"2026-04-25;15,20;Transfer\n", ';', "2026-04-25", 1520},
		{"25.04.2026\t-15,20\tFee\n", '\t', "2026-04-25", -1520},
		{"date,amount,description\n04/25/2026,\"15,20\",Transfer\n", ',', "2026-04-25", 1520},
	} {
		p, err := ParseCSV([]byte(tc.raw))
		if err != nil || p.Delimiter != tc.sep || len(p.ValidRows) != 1 || p.ValidRows[0].Date != tc.date ||
			p.ValidRows[0].AmountCents != tc.want {
			t.Errorf("%q parsed as %+v, %v", tc.raw, p, err)
		}
	}
	for raw, expected := range map[string]error{"T10BANKEXPORT": ErrTITOUnsupported, `<?xml version="1.0"?><Document/>`: ErrCAMTUnsupported} {
		if _, err := PreviewStatement(context.Background(), nil, []byte(raw), StatementInput{}); !errors.Is(err, expected) {
			t.Errorf("detection for %q: %v", raw, err)
		}
	}
}
