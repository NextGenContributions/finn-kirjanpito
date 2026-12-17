package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// openingFixture: bank 5 000 + receivables 1 200 + VAT receivable none;
// payables 800 + VAT payable 400 + share capital 2 500 + retained 2 500.
func openingFixture() ledger.OpeningInput {
	return ledger.OpeningInput{
		CutoverDate: "2026-01-01",
		SourceNote:  "Previous system balance sheet 31.12.2025",
		Balances: []ledger.OpeningAccountLine{
			{AccountCode: "1910", AmountCents: 5000_00},
			{AccountCode: "1700", AmountCents: 1200_00},
			{AccountCode: "2800", AmountCents: 800_00},
			{AccountCode: "2960", AmountCents: 400_00},
			{AccountCode: "2010", AmountCents: 2500_00},
			{AccountCode: "2080", AmountCents: 2500_00},
		},
		Receivables: []ledger.OpeningReceivable{
			{Customer: "Asiakas Oy", InvoiceNumber: "OLD-101", Date: "2025-12-01", DueDate: "2025-12-31", AmountCents: 700_00},
			{Customer: "Toinen Oy", InvoiceNumber: "OLD-102", Date: "2025-12-15", DueDate: "2026-01-14", AmountCents: 500_00},
		},
		Payables: []ledger.OpeningPayable{
			{Supplier: "Toimittaja Oy", Reference: "S-9", Date: "2025-12-20", DueDate: "2026-01-19", AmountCents: 800_00},
		},
	}
}

func postOpening(t *testing.T, db *sql.DB, in ledger.OpeningInput, replace bool, reason string) (OpeningResult, error) {
	t.Helper()
	p, err := ledger.PreviewOpening(t.Context(), db, in)
	if err != nil {
		t.Fatal(err)
	}
	return PostOpening(t.Context(), db, OpeningRequest{Input: &in, ExpectedDigest: p.Digest, Replace: replace, Reason: reason}, openingAdmin(t, db))
}

func openingAdmin(t *testing.T, db *sql.DB) *int64 {
	t.Helper()
	const email = "opening-admin@example.test"
	var id int64
	err := db.QueryRow(`SELECT id FROM users WHERE email = ?`, email).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		id, err = auth.CreateUser(t.Context(), db, email, "Administrator", "a long test password", "admin")
	}
	if err != nil {
		t.Fatal(err)
	}
	return &id
}

func issueCodes(err error) []string {
	var ve *ledger.OpeningValidationError
	if !errors.As(err, &ve) {
		return nil
	}
	var out []string
	for _, is := range ve.Issues {
		out = append(out, is.Code)
	}
	return out
}

func TestOpeningRefusesUnbalancedAndControlMismatch(t *testing.T) {
	db := setupCompanyDB(t, true)
	cases := map[string]func(*ledger.OpeningInput){
		"unbalanced": func(in *ledger.OpeningInput) { in.Balances[0].AmountCents = 4999_00 },
		"receivables_mismatch": func(in *ledger.OpeningInput) {
			in.Receivables[1].AmountCents = 400_00
		},
		"payables_mismatch": func(in *ledger.OpeningInput) { in.Payables = nil },
	}
	for code, mutate := range cases {
		in := openingFixture()
		mutate(&in)
		_, err := postOpening(t, db, in, false, "")
		if !errors.Is(err, ledger.ErrOpeningInvalid) || !slices.Contains(issueCodes(err), code) {
			t.Fatalf("%s: err = %v, codes %v", code, err, issueCodes(err))
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM journal_entries`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused openings wrote %d entries (%v)", n, err)
	}
}

func TestOpeningPostIsIdempotentAndPaymentsCreateNoRevenue(t *testing.T) {
	db := setupCompanyDB(t, true)
	ctx := context.Background()
	res, err := postOpening(t, db, openingFixture(), false, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ReceivableIDs) != 2 || len(res.PayableIDs) != 1 || res.EntryID == 0 {
		t.Fatalf("result %+v", res)
	}
	again, err := postOpening(t, db, openingFixture(), false, "")
	if err != nil || !again.AlreadyPosted || again.Opening.ID != res.Opening.ID {
		t.Fatalf("repeat post = %+v, %v", again, err)
	}
	var entries, sales int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM journal_entries), (SELECT COUNT(*) FROM sales_invoices)`).Scan(&entries, &sales); err != nil {
		t.Fatal(err)
	}
	if entries != 1 || sales != 2 {
		t.Fatalf("after repeat: %d entries, %d sales invoices", entries, sales)
	}

	if _, err := MarkSalesInvoicePaid(ctx, db, res.ReceivableIDs[0], "2026-01-10", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := MarkPurchasePaid(ctx, db, res.PayableIDs[0], "2026-01-12", nil); err != nil {
		t.Fatal(err)
	}
	var revenue, vatMoves int64
	if err := db.QueryRow(`SELECT
		COALESCE((SELECT SUM(p.credit_cents - p.debit_cents) FROM postings p JOIN accounts a ON a.id = p.account_id WHERE a.type = 'income'), 0),
		COALESCE((SELECT COUNT(*) FROM postings p JOIN accounts a ON a.id = p.account_id JOIN journal_entries j ON j.id = p.entry_id
			WHERE a.is_vat_account = 1 AND j.source_type != 'opening'), 0)`).Scan(&revenue, &vatMoves); err != nil {
		t.Fatal(err)
	}
	if revenue != 0 || vatMoves != 0 {
		t.Fatalf("payments created revenue %d and %d VAT postings", revenue, vatMoves)
	}
	if turnover, err := tax.CalendarTurnover(ctx, db, 2026); err != nil || turnover != 0 {
		t.Fatalf("turnover = %d, %v", turnover, err)
	}
	if _, err := IssueCreditNote(ctx, db, res.ReceivableIDs[1], CreditNoteInput{Reason: "x", Scope: "full"}, nil); !errors.Is(err, ledger.ErrOpeningItem) {
		t.Fatalf("credit opening item: %v", err)
	}
}

func TestOpeningEntryNotReversibleGenerically(t *testing.T) {
	db := setupCompanyDB(t, true)
	res, err := postOpening(t, db, openingFixture(), false, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.ReverseEntryDB(t.Context(), db, res.EntryID, "2026-01-02", nil, "oops"); !errors.Is(err, ledger.ErrManagedSource) {
		t.Fatalf("generic reverse: %v", err)
	}
}

func TestOpeningDraftCorrectionAndReplacement(t *testing.T) {
	db := setupCompanyDB(t, true)
	ctx := context.Background()
	bad := openingFixture()
	bad.Receivables[0].AmountCents = 600_00
	if _, err := SaveOpeningDraft(ctx, db, bad, nil); err != nil {
		t.Fatal(err)
	}
	p, err := ledger.PreviewOpening(ctx, db, bad)
	if err != nil || p.CanPost {
		t.Fatalf("bad draft preview can post: %v", err)
	}
	admin := openingAdmin(t, db)
	if _, err = PostOpening(ctx, db, OpeningRequest{ExpectedDigest: p.Digest}, admin); !errors.Is(err, ledger.ErrOpeningInvalid) {
		t.Fatalf("post bad draft: %v", err)
	}
	if _, err = SaveOpeningDraft(ctx, db, openingFixture(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err = PostOpening(ctx, db, OpeningRequest{ExpectedDigest: p.Digest}, admin); !errors.Is(err, ledger.ErrOpeningStale) {
		t.Fatalf("post with stale digest: %v", err)
	}
	good := ledger.OpeningDigest(openingFixture())
	first, err := PostOpening(ctx, db, OpeningRequest{ExpectedDigest: good}, admin)
	if err != nil {
		t.Fatal(err)
	}

	changed := openingFixture()
	changed.Balances[0].AmountCents = 5100_00
	changed.Balances[5].AmountCents = 2600_00
	member := reviewer(t, db)
	if _, postErr := PostOpening(ctx, db, OpeningRequest{Input: &changed, ExpectedDigest: ledger.OpeningDigest(changed), Replace: true, Reason: "Corrected bank amount"}, &member); !errors.Is(postErr, ledger.ErrAdminRequired) {
		t.Fatalf("member could replace opening: %v", postErr)
	}
	if _, err = postOpening(t, db, changed, false, ""); !errors.Is(err, ledger.ErrOpeningReplaceRequired) {
		t.Fatalf("replace without flag: %v", err)
	}
	if _, err = postOpening(t, db, changed, true, ""); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("replace without reason: %v", err)
	}
	second, err := postOpening(t, db, changed, true, "bank balance was wrong")
	if err != nil || second.ReplacedID == nil || *second.ReplacedID != first.Opening.ID {
		t.Fatalf("replace = %+v, %v", second, err)
	}
	var bank int64
	if err := db.QueryRow(`SELECT SUM(p.debit_cents - p.credit_cents) FROM postings p JOIN accounts a ON a.id = p.account_id WHERE a.code = '1910'`).Scan(&bank); err != nil || bank != 5100_00 {
		t.Fatalf("bank after replace = %d, %v", bank, err)
	}
	var open int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sales_invoices WHERE status = 'sent'`).Scan(&open); err != nil || open != 2 {
		t.Fatalf("open receivables after replace = %d, %v", open, err)
	}

	// After a lock the replacement needs the controlled reopen.
	if err := ledger.LockPeriod(ctx, db, "2026-01", ledger.LockVATFiling, "2026-Q1", "filed", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := postOpening(t, db, openingFixture(), true, "back"); !errors.Is(err, ledger.ErrControlledReopenRequired) {
		t.Fatalf("replace after lock: %v", err)
	}
}

func TestOpeningReplaceRefusedAfterSettlement(t *testing.T) {
	db := setupCompanyDB(t, true)
	res, err := postOpening(t, db, openingFixture(), false, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MarkSalesInvoicePaid(t.Context(), db, res.ReceivableIDs[0], "2026-01-10", nil); err != nil {
		t.Fatal(err)
	}
	changed := openingFixture()
	changed.SourceNote = "Corrected"
	if _, err := postOpening(t, db, changed, true, "fix"); !errors.Is(err, ledger.ErrOpeningSettled) {
		t.Fatalf("replace with settled item: %v", err)
	}
}

func TestOpeningSkipAndNotItemised(t *testing.T) {
	db := setupCompanyDB(t, false)
	ctx := context.Background()
	if _, err := SkipOpening(ctx, db, "2026-01-01", "", nil); !errors.Is(err, ledger.ErrOpeningAttestationRequired) {
		t.Fatalf("skip without attestation: %v", err)
	}
	admin := openingAdmin(t, db)
	o, err := SkipOpening(ctx, db, "2026-01-01", "Founded 2026-01-01, no prior transactions", admin)
	if err != nil || o.Status != ledger.OpeningSkipped {
		t.Fatalf("skip = %+v, %v", o, err)
	}
	again, err := SkipOpening(ctx, db, "2026-01-01", "Founded 2026-01-01, no prior transactions", admin)
	if err != nil || again.ID != o.ID {
		t.Fatalf("repeat skip = %+v, %v", again, err)
	}

	db = setupCompanyDB(t, false)
	in := openingFixture()
	in.Receivables, in.Payables, in.NotItemised = nil, nil, true
	if _, err = postOpening(t, db, in, false, ""); !slices.Contains(issueCodes(err), "attestation_required") {
		t.Fatalf("not itemised without attestation: %v", err)
	}
	in.NotItemisedAttestation = "Previous system lost the ledger detail"
	p, err := ledger.PreviewOpening(ctx, db, in)
	if err != nil || !p.CanPost || !slices.ContainsFunc(p.Warnings, func(is ledger.OpeningIssue) bool { return is.Code == "not_itemised" }) {
		t.Fatalf("not itemised preview %+v, %v", p.Warnings, err)
	}
	res, err := postOpening(t, db, in, false, "")
	if err != nil || len(res.ReceivableIDs) != 0 {
		t.Fatalf("not itemised post = %+v, %v", res, err)
	}
	if _, err := SkipOpening(ctx, db, "2026-01-01", "x", openingAdmin(t, db)); !errors.Is(err, ledger.ErrOpeningActive) {
		t.Fatalf("skip after post: %v", err)
	}
}

func TestParseOpeningCSV(t *testing.T) {
	items, err := ParseOpeningCSV(OpeningCSVReceivables, []byte("\ufeffAsiakas;Laskunumero;Päivä;Eräpäivä;Summa\nAsiakas Oy;OLD-1;1.12.2025;31.12.2025;1 234,50\n"))
	if err != nil || len(items.Receivables) != 1 || items.Receivables[0].AmountCents != 1234_50 || items.Receivables[0].Date != "2025-12-01" {
		t.Fatalf("parse = %+v, %v", items, err)
	}
	if _, err := ParseOpeningCSV(OpeningCSVPayables, []byte("supplier,reference,date,due_date,amount\nX,1,2025-12-01,,abc\n")); !errors.Is(err, ErrOpeningCSV) {
		t.Fatalf("bad amount: %v", err)
	}
}
