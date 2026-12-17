package vat

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing/invoicingtest"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
)

func auditCount(t *testing.T, sqlDB *sql.DB, action string) int {
	t.Helper()
	var n int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func filingOf(t *testing.T, sqlDB *sql.DB, code string) Filing {
	t.Helper()
	f, err := LoadFiling(context.Background(), sqlDB, code)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func pdfReceipt(name string) *files.Upload {
	return &files.Upload{Filename: name, Reader: strings.NewReader("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n" + name)}
}

func TestSubmissionAndAcceptanceAreSeparateEvidencedSteps(t *testing.T) {
	sqlDB := setupVATDB(t, "monthly")
	ctx := context.Background()
	store := files.NewStore(t.TempDir())
	user, err := auth.CreateUser(ctx, sqlDB, "member@example.test", "Member", "sufficiently long password", "member")
	if err != nil {
		t.Fatal(err)
	}
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-15", Lines: []invoicing.SalesLineInput{line("Dev", 100_00, 2550)}})
	jan := mustReturn(t, sqlDB, "2026-01")
	if jan.Filing.Stage != StageComputed || jan.NextStep() != StepConfirm {
		t.Fatalf("before confirmation: %s %s", jan.Filing.Stage, jan.NextStep())
	}
	if _, err = SubmitReturn(ctx, sqlDB, store, SubmissionInput{Period: "2026-01", Channel: ChannelOmaVero, SubmittedOn: "2026-02-10", VeroReference: "X"}); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("submission before confirmation: %v", err)
	}
	confirmed(t, sqlDB, jan)
	jan = mustReturn(t, sqlDB, "2026-01")
	f := jan.Filing
	if f.Stage != StageConfirmed || f.ActiveLabel != "R0" || !f.CanSubmit || f.OutstandingCents != 25_50 ||
		f.SettlementState != SettleUnpaid || jan.NextStep() != StepSubmit {
		t.Fatalf("after confirmation: %+v next %s", f, jan.NextStep())
	}

	base := SubmissionInput{Period: "2026-01", Channel: ChannelOmaVero, SubmittedOn: "2026-02-10", UserID: &user}
	for name, tc := range map[string]struct {
		mutate func(*SubmissionInput)
		want   error
	}{
		"no reference or receipt": {func(*SubmissionInput) {}, ErrEvidenceRequired},
		"blank reference":         {func(in *SubmissionInput) { in.VeroReference = "  " }, ErrEvidenceRequired},
		"unknown channel":         {func(in *SubmissionInput) { in.Channel, in.VeroReference = "api", "X" }, ErrInvalidChannel},
		"before period end":       {func(in *SubmissionInput) { in.SubmittedOn, in.VeroReference = "2026-01-30", "X" }, ErrInvalidFilingDate},
		"in the future":           {func(in *SubmissionInput) { in.SubmittedOn, in.VeroReference = "2999-01-01", "X" }, ErrInvalidFilingDate},
		"invalid clock":           {func(in *SubmissionInput) { in.SubmittedTime = "25:00" }, ErrInvalidFilingDate},
		"unknown revision":        {func(in *SubmissionInput) { in.Revision, in.VeroReference = 7, "X" }, ErrRevisionNotFound},
	} {
		in := base
		tc.mutate(&in)
		if _, err = SubmitReturn(ctx, sqlDB, store, in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if _, err = AcceptReturn(ctx, sqlDB, store, AcceptanceInput{Period: "2026-01", AcceptedOn: "2026-02-11", Reference: "OK"}); !errors.Is(err, ErrNotSubmitted) {
		t.Fatalf("acceptance before submission: %v", err)
	}
	if auditCount(t, sqlDB, "vat_return_submitted") != 0 {
		t.Fatal("refused submissions were audited")
	}

	in := base
	in.SubmittedTime = "13:45"
	in.VeroReference = "VERO-2026-01-123"
	sub, err := SubmitReturn(ctx, sqlDB, store, in)
	if err != nil || sub.VeroReference != in.VeroReference || sub.Channel != ChannelOmaVero || sub.SubmittedBy == nil || *sub.SubmittedBy != user ||
		sub.SubmittedAt != "2026-02-10T13:45:00+02:00" || sub.Accepted {
		t.Fatalf("submission = %+v, %v", sub, err)
	}
	if again, againErr := SubmitReturn(ctx, sqlDB, store, in); againErr != nil || again.ID != sub.ID {
		t.Fatalf("identical repeat = %+v, %v", again, againErr)
	}
	in.VeroReference = "OTHER"
	if _, err = SubmitReturn(ctx, sqlDB, store, in); !errors.Is(err, ErrAlreadySubmitted) {
		t.Fatalf("second submission: %v", err)
	}
	if f = filingOf(t, sqlDB, "2026-01"); f.Stage != StageSubmitted || f.CanSubmit || !f.CanAccept {
		t.Fatalf("after submission: %+v", f)
	}

	acc := AcceptanceInput{Period: "2026-01", AcceptedOn: "2026-02-15", UserID: &user}
	if _, err = AcceptReturn(ctx, sqlDB, store, acc); !errors.Is(err, ErrEvidenceRequired) {
		t.Fatalf("acceptance without evidence: %v", err)
	}
	acc.Reference = "OK"
	acc.AcceptedOn = "2026-02-09"
	if _, err = AcceptReturn(ctx, sqlDB, store, acc); !errors.Is(err, ErrInvalidFilingDate) {
		t.Fatalf("acceptance before submission date: %v", err)
	}
	acc.Reference, acc.AcceptedOn, acc.Receipt = "", "2026-02-15", pdfReceipt("vero-receipt.pdf")
	sub, err = AcceptReturn(ctx, sqlDB, store, acc)
	if err != nil || !sub.Accepted || sub.AcceptanceReceipt == nil || len(sub.AcceptanceReceipt.SHA256) != 64 || sub.AcceptanceReceipt.Size == 0 {
		t.Fatalf("acceptance = %+v, %v", sub, err)
	}
	if _, err = AcceptReturn(ctx, sqlDB, store, AcceptanceInput{Period: "2026-01", AcceptedOn: "2026-02-16", Reference: "AGAIN"}); !errors.Is(err, ErrAlreadyAccepted) {
		t.Fatalf("second acceptance: %v", err)
	}
	if f = filingOf(t, sqlDB, "2026-01"); f.Stage != StageAccepted || f.CanAccept {
		t.Fatalf("after acceptance: %+v", f)
	}
	for _, stmt := range []string{
		`UPDATE vat_return_submissions SET vero_reference = 'edited'`,
		`UPDATE vat_return_submissions SET accepted_on = '2026-02-20'`,
		`DELETE FROM vat_return_submissions`,
		`DELETE FROM vouchers WHERE id = (SELECT acceptance_voucher_id FROM vat_return_submissions)`,
	} {
		if _, err = sqlDB.Exec(stmt); err == nil {
			t.Errorf("%s accepted", stmt)
		}
	}
	var detail string
	if err = sqlDB.QueryRow(`SELECT detail FROM audit_log WHERE action = 'vat_return_accepted'`).Scan(&detail); err != nil ||
		!strings.Contains(detail, "sha256=") || !strings.Contains(detail, "R0") {
		t.Fatalf("acceptance audit = %q, %v", detail, err)
	}
	if auditCount(t, sqlDB, "vat_period_filed") != 1 || auditCount(t, sqlDB, "vat_return_submitted") != 1 || auditCount(t, sqlDB, "vat_return_accepted") != 1 {
		t.Fatal("each transition must be audited once")
	}
}

func TestReplacementOfRecordedJanuaryReturn(t *testing.T) {
	sqlDB := setupVATDB(t, "monthly")
	ctx := context.Background()
	store := files.NewStore(t.TempDir())
	admin, err := auth.CreateUser(ctx, sqlDB, "admin@example.test", "Admin", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-15", Lines: []invoicing.SalesLineInput{line("Dev", 100_00, 2550)}})
	r0 := confirmed(t, sqlDB, mustReturn(t, sqlDB, "2026-01"))
	if _, err = SubmitReturn(ctx, sqlDB, store, SubmissionInput{Period: "2026-01", Channel: ChannelOmaVero, SubmittedOn: "2026-02-10", VeroReference: "R0-REF", UserID: &admin}); err != nil {
		t.Fatal(err)
	}
	if _, err = AcceptReturn(ctx, sqlDB, store, AcceptanceInput{Period: "2026-01", AcceptedOn: "2026-02-12", Reference: "R0-OK", UserID: &admin}); err != nil {
		t.Fatal(err)
	}

	// A confirmed return is never edited: every edit path is refused.
	jan := mustReturn(t, sqlDB, "2026-01")
	if _, err = ConfirmReturn(ctx, sqlDB, jan.Period, &admin, strings.Repeat("0", 64)); !errors.Is(err, ErrReturnLocked) {
		t.Fatalf("editing confirmed return: %v", err)
	}
	if _, err = CorrectReturn(ctx, sqlDB, jan.Period, &admin, "Missed invoice", jan.InputDigest); !errors.Is(err, ErrReopenRequired) {
		t.Fatalf("correction without reopen: %v", err)
	}
	draft, err := invoicing.CreateSalesDraft(ctx, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-20", DueDate: "2026-01-20",
		ContactID: &testCustomerID, CustomerName: "Asiakas Oy", Lines: []invoicing.SalesLineInput{line("Late", 40_00, 2550)}}, nil)
	if err == nil {
		_, err = invoicing.FinaliseSalesInvoice(ctx, sqlDB, draft, nil)
	}
	if !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("posting into the locked period: %v", err)
	}

	// A reopen without changes locks the same revision again.
	if err = ReopenFiledPeriod(ctx, sqlDB, "2026-01", &admin, "Check figures"); err != nil {
		t.Fatal(err)
	}
	reopened := mustReturn(t, sqlDB, "2026-01")
	if reopened.Filing.Stage != StageReopened || reopened.Filing.ReopenReason != "Check figures" || reopened.NextStep() != StepRelock ||
		!reopened.CanConfirm || reopened.Filing.CanCorrect {
		t.Fatalf("reopened unchanged: %+v next %s", reopened.Filing, reopened.NextStep())
	}
	if _, err = CorrectReturn(ctx, sqlDB, reopened.Period, &admin, "Nothing", reopened.InputDigest); !errors.Is(err, ErrNoCorrection) {
		t.Fatalf("empty correction: %v", err)
	}
	if _, err = SubmitReturn(ctx, sqlDB, store, SubmissionInput{Period: "2026-01", Channel: ChannelOmaVero, SubmittedOn: "2026-02-10", VeroReference: "R0-REF"}); !errors.Is(err, ErrReturnReopened) {
		t.Fatalf("evidence while reopened: %v", err)
	}
	if relocked, relockErr := ConfirmReturn(ctx, sqlDB, reopened.Period, &admin, reopened.InputDigest); relockErr != nil || relocked.ID != r0.ID {
		t.Fatalf("relock = %+v, %v", relocked, relockErr)
	}
	if f := filingOf(t, sqlDB, "2026-01"); f.Stage != StageAccepted || len(f.Revisions) != 1 {
		t.Fatalf("after relock: %+v", f)
	}

	// The controlled path: reopen, post the explicit correction, confirm R1.
	if err = ReopenFiledPeriod(ctx, sqlDB, "2026-01", &admin, "Missed invoice"); err != nil {
		t.Fatal(err)
	}
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-20", Lines: []invoicing.SalesLineInput{line("Late", 40_00, 2550)}})
	live := mustReturn(t, sqlDB, "2026-01")
	if !live.Filing.CanCorrect || live.CanConfirm || live.NextStep() != StepCorrect || len(live.Filing.PendingAddedEvents) != 1 {
		t.Fatalf("reopened changed: %+v next %s", live.Filing, live.NextStep())
	}
	if _, err = ConfirmReturn(ctx, sqlDB, live.Period, &admin, live.InputDigest); !errors.Is(err, ErrCorrectionRequired) {
		t.Fatalf("changed figures without a correction: %v", err)
	}
	if _, err = CorrectReturn(ctx, sqlDB, live.Period, &admin, " ", live.InputDigest); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("correction without reason: %v", err)
	}
	r1, err := CorrectReturn(ctx, sqlDB, live.Period, &admin, "Invoice of 20 January was missing", live.InputDigest)
	if err != nil || r1.Revision != 2 || r1.FieldCents()["301"] != 35_70 {
		t.Fatalf("R1 = %+v, %v", r1, err)
	}

	f := filingOf(t, sqlDB, "2026-01")
	if len(f.Revisions) != 2 || f.ActiveLabel != "R1" || f.Stage != StageConfirmed || !f.CanSubmit {
		t.Fatalf("filing after R1: %+v", f)
	}
	old, cur := f.Revisions[0], f.Revisions[1]
	if old.Label != "R0" || !old.Superseded || old.Stage != StageAccepted || old.Fields["301"] != 25_50 || old.Submission.VeroReference != "R0-REF" ||
		old.InputDigest != r0.InputDigest {
		t.Fatalf("R0 changed: %+v", old)
	}
	c := cur.Correction
	if !cur.Active || c == nil || c.PreviousLabel != "R0" || c.Reason != "Invoice of 20 January was missing" || c.DeltaPayableCents != 10_20 ||
		len(c.AddedEvents) != 1 || c.Legacy {
		t.Fatalf("R1 correction = %+v", c)
	}
	delta := map[string]int64{}
	for _, d := range c.Delta {
		delta[d.Field] = d.DeltaCents
	}
	if len(delta) != 2 || delta["301"] != 10_20 || delta["308"] != 10_20 {
		t.Fatalf("delta = %+v", c.Delta)
	}
	if f.PayableCents != 35_70 || f.OutstandingCents != 35_70 {
		t.Fatalf("payable of the active revision = %d outstanding %d", f.PayableCents, f.OutstandingCents)
	}
	if _, err = SubmitReturn(ctx, sqlDB, store, SubmissionInput{Period: "2026-01", Revision: 1, Channel: ChannelPaper, SubmittedOn: "2026-02-20", VeroReference: "X"}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("R0 evidence overwritten: %v", err)
	}
	if _, err = SubmitReturn(ctx, sqlDB, store, SubmissionInput{Period: "2026-01", Channel: ChannelOmaVero, SubmittedOn: todayDate(), VeroReference: "R1-REF"}); err != nil {
		t.Fatal(err)
	}
	if _, err = sqlDB.Exec(`UPDATE vat_return_corrections SET reason = 'x'`); err == nil {
		t.Fatal("correction edited")
	}
	csv, err := ExportRevisionCSV(filingOf(t, sqlDB, "2026-01").FindRevision(2), "en")
	if err != nil || !strings.Contains(string(csv), "not_a_submission_file") || !strings.Contains(string(csv), "R1,delta,308,tax_payable") ||
		!strings.Contains(string(csv), "R1,submission,,vero_reference,,R1-REF") {
		t.Fatalf("summary = %s, %v", csv, err)
	}
	var detail string
	if err = sqlDB.QueryRow(`SELECT detail FROM audit_log WHERE action = 'vat_return_corrected'`).Scan(&detail); err != nil ||
		!strings.Contains(detail, "R1 replaces R0") || !strings.Contains(detail, "Invoice of 20 January was missing") {
		t.Fatalf("correction audit = %q, %v", detail, err)
	}
	if auditCount(t, sqlDB, "vat_period_reopened") != 2 || auditCount(t, sqlDB, "vat_period_filed") != 3 || auditCount(t, sqlDB, "vat_return_corrected") != 1 {
		t.Fatal("missing transition audits")
	}

	// Facts never leave a revision silently.
	if _, missing := addedEvents([]EventLine{{ID: 1}, {ID: 2}}, []EventLine{{ID: 2}, {ID: 3}}); len(missing) != 1 || missing[0] != 1 {
		t.Fatalf("missing = %v", missing)
	}
}

func TestVATTransfersClearControlsOnceAndOnlyBookReplacementDelta(t *testing.T) {
	db := setupVATDB(t, "monthly")
	ctx := t.Context()
	admin, err := auth.CreateUser(ctx, db, "admin@example.test", "Admin", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	purchase := func(net int64) int64 {
		t.Helper()
		id, postErr := invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
			SupplierName: "Supplier", Date: "2026-01-15", DueDate: "2026-01-30",
			Lines: []invoicing.PurchaseLineInput{{Description: "Equipment", AccountID: mustAccount(t, db, "6200"),
				QtyMilli: 1000, UnitPriceCents: net, VATRateBP: 2550}},
		})
		if postErr != nil {
			t.Fatal(postErr)
		}
		return id
	}
	checkControls := func(outstanding int64) {
		t.Helper()
		var input, payable int64
		if err := db.QueryRow(`SELECT
			SUM(CASE WHEN a.code='1918' THEN p.debit_cents-p.credit_cents ELSE 0 END),
			SUM(CASE WHEN a.code='2960' THEN p.credit_cents-p.debit_cents ELSE 0 END)
			FROM postings p JOIN accounts a ON a.id=p.account_id`).Scan(&input, &payable); err != nil {
			t.Fatal(err)
		}
		if input != 0 || payable != outstanding || filingOf(t, db, "2026-01").OutstandingCents != outstanding {
			t.Fatalf("input=%d payable=%d; want 0 and %d", input, payable, outstanding)
		}
	}
	checkTransfer := func(sn *Snapshot, delta int64) {
		t.Helper()
		var inputCredit, payableDebit int64
		if err := db.QueryRow(`SELECT
			SUM(CASE WHEN a.code='1918' THEN p.credit_cents-p.debit_cents END),
			SUM(CASE WHEN a.code='2960' THEN p.debit_cents-p.credit_cents END)
			FROM journal_entries j JOIN postings p ON p.entry_id=j.id JOIN accounts a ON a.id=p.account_id
			WHERE j.id=? AND j.source_type='vat_transfer' AND j.source_id=? AND j.date='2026-01-31'`,
			sn.TransferEntryID, sn.ID).Scan(&inputCredit, &payableDebit); err != nil {
			t.Fatal(err)
		}
		if inputCredit != delta || payableDebit != delta {
			t.Fatalf("transfer 1918 credit=%d 2960 debit=%d; want %d", inputCredit, payableDebit, delta)
		}
		live := mustReturn(t, db, sn.Period)
		if live.InputDigest != sn.InputDigest || len(live.Variances) != 0 || live.Reconciliation.LedgerSettlement != 0 ||
			live.Filing.Active().TransferEntryID != sn.TransferEntryID || confirmed(t, db, live).ID != sn.ID {
			t.Fatalf("transfer changed reviewed inputs: %+v", live)
		}
	}
	settle := func(kind string, amount int64) {
		t.Helper()
		if _, _, err := RecordSettlement(ctx, db, SettlementInput{Period: "2026-01", Date: "2026-02-15",
			Kind: kind, AmountCents: amount, BankReference: "Vero", UserID: &admin}); err != nil {
			t.Fatal(err)
		}
		checkControls(0)
	}
	reopen := func() {
		t.Helper()
		if err := ReopenFiledPeriod(ctx, db, "2026-01", &admin, "Review purchase"); err != nil {
			t.Fatal(err)
		}
	}
	correct := func(reason string) *Snapshot {
		t.Helper()
		live := mustReturn(t, db, "2026-01")
		sn, err := CorrectReturn(ctx, db, live.Period, &admin, reason, live.InputDigest)
		if err != nil {
			t.Fatal(err)
		}
		return sn
	}

	purchase(100_00)
	feb := mustReturn(t, db, "2026-02")
	r0 := confirmed(t, db, mustReturn(t, db, "2026-01"))
	checkTransfer(r0, 25_50)
	checkControls(-25_50)
	if _, err := ledger.ReverseEntryDB(ctx, db, r0.TransferEntryID, "2026-02-15", &admin, "generic"); !errors.Is(err, ledger.ErrManagedSource) {
		t.Fatalf("generic transfer reversal: %v", err)
	}
	settle(SettlementRefund, 25_50)
	reopen()
	if relocked := confirmed(t, db, mustReturn(t, db, "2026-01")); relocked.TransferEntryID != r0.TransferEntryID {
		t.Fatal("relocking duplicated the transfer")
	}
	reopen()
	added := purchase(40_00)
	r1 := correct("Missing purchase")
	checkTransfer(r1, 10_20)
	checkControls(-10_20)
	settle(SettlementRefund, 10_20)
	reopen()
	if _, err := invoicing.ReversePurchaseInvoice(ctx, db, added, "2026-01-29", &admin, "Duplicate purchase"); err != nil {
		t.Fatal(err)
	}
	r2 := correct("Duplicate purchase")
	checkTransfer(r2, -10_20)
	checkControls(10_20)
	settle(SettlementPayment, 10_20)
	f := filingOf(t, db, "2026-01")
	if f.ActiveLabel != "R2" || f.Revisions[0].Fields["307"] != 25_50 || f.Revisions[1].Fields["307"] != 35_70 ||
		f.Active().Fields["307"] != 25_50 || auditCount(t, db, "vat_transfer_posted") != 3 {
		t.Fatalf("replacement history: %+v", f)
	}
	if after := mustReturn(t, db, "2026-02"); !after.IsNil || after.InputDigest != feb.InputDigest || len(after.Variances) != 0 {
		t.Fatalf("transfers or settlements changed February: %+v", after)
	}
}

func TestVATTransferForPreUpgradeSnapshotRequiresControlledReopen(t *testing.T) {
	db := setupVATDB(t, "monthly")
	ctx := t.Context()
	admin, err := auth.CreateUser(ctx, db, "admin@example.test", "Admin", "sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = invoicingtest.PostPurchase(t, db, invoicing.PurchaseInvoiceInput{
		SupplierName: "Supplier", Date: "2026-01-10", DueDate: "2026-01-24",
		Lines: []invoicing.PurchaseLineInput{{Description: "Supplies", AccountID: mustAccount(t, db, "6200"),
			QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
	}); err != nil {
		t.Fatal(err)
	}
	// Reproduce a P0.6 local confirmation: unchanged snapshot and locks, no transfer.
	jan := mustReturn(t, db, "2026-01")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	original, err := insertSnapshot(ctx, tx, jan, &admin, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err = ledger.LockPeriod(ctx, tx, "2026-01", ledger.LockVATFiling, "2026-01", "", &admin); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO deadlines (kind, period, due_date, status, done_at)
		VALUES ('vat', '2026-01', '2026-03-12', 'done', ?)`, original.ConfirmedAt); err != nil {
		t.Fatal(err)
	}
	if err = ledger.WriteAudit(ctx, tx, &admin, "vat_period_filed", "vat_return_snapshots", &original.ID, original.Period); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	jan = mustReturn(t, db, original.Period)
	if jan.NextStep() != StepReviewTransfer || jan.Filing.CanSettle || confirmed(t, db, jan).TransferEntryID != 0 {
		t.Fatal("existing confirmation must not post into locked books")
	}
	refund := SettlementInput{Period: original.Period, Date: "2026-02-12", AmountCents: 25_50, UserID: &admin}
	if _, _, err = RecordSettlement(ctx, db, refund); !errors.Is(err, ErrTransferPending) {
		t.Fatalf("untransferred refund: %v", err)
	}
	if err = ReopenFiledPeriod(ctx, db, original.Period, &admin, "Checked old VAT controls"); err != nil {
		t.Fatal(err)
	}
	sn := confirmed(t, db, mustReturn(t, db, original.Period))
	if sn.ID != original.ID || sn.InputDigest != original.InputDigest || sn.TransferEntryID == 0 || auditCount(t, db, "vat_transfer_posted") != 1 {
		t.Fatalf("reconfirmation did not transfer exactly once: %+v", sn)
	}
	if _, f, settleErr := RecordSettlement(ctx, db, refund); settleErr != nil || f.OutstandingCents != 0 || f.TransferPending {
		t.Fatalf("settlement after reconfirmation: %+v, %v", f, settleErr)
	}
}

func TestVATPaymentInstructionsUseSeparateVerifiedDetails(t *testing.T) {
	database := setupVATDB(t, "monthly")
	ctx := context.Background()
	issueSale(t, database, invoicing.SalesInvoiceInput{Date: "2026-01-15", Lines: []invoicing.SalesLineInput{line("Dev", 100_00, 2550)}})
	confirmed(t, database, mustReturn(t, database, "2026-01"))
	store := files.NewStore(t.TempDir())
	submit := func(period, date string) {
		t.Helper()
		if _, err := SubmitReturn(ctx, database, store, SubmissionInput{
			Period: period, Channel: ChannelOmaVero, SubmittedOn: date, VeroReference: "SUBMISSION-ID",
		}); err != nil {
			t.Fatal(err)
		}
	}
	submit("2026-01", "2026-02-10")
	before := mustReturn(t, database, "2026-01")
	if before.PaymentInstruction != nil || before.Filing.OutstandingCents <= 0 {
		t.Fatalf("payable without known beneficiary: %+v", before.PaymentInstruction)
	}

	comp, err := invoicing.LoadCompanyProfile(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	comp.IBAN = "FI2112345600000785"
	comp.VATPayment = payment.AuthorityDetails{IBAN: "FI7944052020036082", Reference: "RF54 1234", Source: "MyTax checked 2026-02-10"}
	if err = invoicing.UpdateCompanyProfile(ctx, database, comp, nil); !errors.Is(err, payment.ErrAuthorityDetails) {
		t.Fatalf("missing beneficiary: %v", err)
	}
	comp.VATPayment.Beneficiary = "Verohallinto (test fixture)"
	if err = invoicing.UpdateCompanyProfile(ctx, database, comp, nil); err != nil {
		t.Fatal(err)
	}
	payable := mustReturn(t, database, "2026-01")
	if p := payable.PaymentInstruction; p == nil || p.Beneficiary != comp.VATPayment.Beneficiary ||
		p.IBAN != comp.VATPayment.IBAN || p.Reference != "RF541234" || p.Source != comp.VATPayment.Source ||
		payable.InputDigest != before.InputDigest {
		t.Fatalf("payment instruction = %+v, filing digest changed = %t", p, payable.InputDigest != before.InputDigest)
	}

	expense := mustAccount(t, database, "6200")
	if _, err = invoicingtest.PostPurchase(t, database, invoicing.PurchaseInvoiceInput{
		SupplierName: "Supplier", Date: "2026-02-05", DueDate: "2026-02-19",
		Lines: []invoicing.PurchaseLineInput{{Description: "Laptop", AccountID: expense, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}},
	}); err != nil {
		t.Fatal(err)
	}
	confirmed(t, database, mustReturn(t, database, "2026-02"))
	submit("2026-02", "2026-03-10")
	if refund := mustReturn(t, database, "2026-02"); refund.Filing.OutstandingCents >= 0 || refund.PaymentInstruction != nil {
		t.Fatalf("refund produced payment instructions: %+v", refund.PaymentInstruction)
	}
}

func TestSettlementPaymentsRefundsAndLocks(t *testing.T) {
	sqlDB := setupVATDB(t, "monthly")
	ctx := context.Background()
	user, err := auth.CreateUser(ctx, sqlDB, "member@example.test", "Member", "sufficiently long password", "member")
	if err != nil {
		t.Fatal(err)
	}
	issueSale(t, sqlDB, invoicing.SalesInvoiceInput{Date: "2026-01-15", Lines: []invoicing.SalesLineInput{line("Dev", 100_00, 2550)}})
	if _, _, err = RecordSettlement(ctx, sqlDB, SettlementInput{Period: "2026-01", Date: "2026-02-12", AmountCents: 1}); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("settlement before confirmation: %v", err)
	}
	confirmed(t, sqlDB, mustReturn(t, sqlDB, "2026-01"))

	pay := SettlementInput{Period: "2026-01", Date: "2026-02-12", AmountCents: 10_00, BankReference: "RF123", UserID: &user}
	for name, tc := range map[string]struct {
		mutate func(*SettlementInput)
		want   error
	}{
		"over the balance": {func(in *SettlementInput) { in.AmountCents = 25_51 }, ErrOverSettlement},
		"refund while due": {func(in *SettlementInput) { in.Kind = SettlementRefund }, ErrSettlementKind},
		"inside period":    {func(in *SettlementInput) { in.Date = "2026-01-31" }, ErrInvalidFilingDate},
		"in the future":    {func(in *SettlementInput) { in.Date = "2999-01-01" }, ErrInvalidFilingDate},
		"VAT account":      {func(in *SettlementInput) { in.AccountCode = "2960" }, ErrSettlementAccount},
		"stale revision":   {func(in *SettlementInput) { in.Revision = 2 }, ErrStaleRevision},
	} {
		in := pay
		tc.mutate(&in)
		if _, _, err = RecordSettlement(ctx, sqlDB, in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}

	st, f, err := RecordSettlement(ctx, sqlDB, pay)
	if err != nil || st.Kind != SettlementPayment || st.SignedCents != 10_00 || f.OutstandingCents != 15_50 || f.SettlementState != SettlePartiallyPaid {
		t.Fatalf("partial payment = %+v %+v, %v", st, f, err)
	}
	var source string
	var debit2960, credit1910 int64
	if err = sqlDB.QueryRow(`SELECT j.source_type,
		(SELECT p.debit_cents FROM postings p JOIN accounts a ON a.id = p.account_id WHERE p.entry_id = j.id AND a.code = '2960'),
		(SELECT p.credit_cents FROM postings p JOIN accounts a ON a.id = p.account_id WHERE p.entry_id = j.id AND a.code = '1910')
		FROM journal_entries j WHERE j.id = ?`, st.EntryID).Scan(&source, &debit2960, &credit1910); err != nil ||
		source != ledger.SourceVATSettlement || debit2960 != 10_00 || credit1910 != 10_00 {
		t.Fatalf("payment entry = %s %d %d, %v", source, debit2960, credit1910, err)
	}

	// The rest is matched to an imported bank row: its date and amount are used.
	res, err := sqlDB.Exec(`INSERT INTO bank_transactions (date, amount_cents, description, reference, imported_at) VALUES ('2026-02-13', -1550, 'Verohallinto', 'RF999', '2026-02-14')`)
	if err != nil {
		t.Fatal(err)
	}
	txnID, _ := res.LastInsertId()
	cands, err := SettlementCandidates(ctx, sqlDB, f, "2026-01-31")
	if err != nil || len(cands) != 1 || cands[0].ID != txnID {
		t.Fatalf("candidates = %+v, %v", cands, err)
	}
	matched, f, err := RecordSettlement(ctx, sqlDB, SettlementInput{Period: "2026-01", BankTransactionID: &txnID, UserID: &user})
	if err != nil || matched.AmountCents != 15_50 || matched.Date != "2026-02-13" || matched.BankReference != "RF999" ||
		f.OutstandingCents != 0 || f.SettlementState != SettleSettled {
		t.Fatalf("matched payment = %+v %+v, %v", matched, f, err)
	}
	var matchedType string
	var matchedEntry int64
	if err = sqlDB.QueryRow(`SELECT matched_type, journal_entry_id FROM bank_transactions WHERE id = ?`, txnID).Scan(&matchedType, &matchedEntry); err != nil ||
		matchedType != "journal_entry" || matchedEntry != matched.EntryID {
		t.Fatalf("bank row = %s %d, %v", matchedType, matchedEntry, err)
	}
	if _, _, err = RecordSettlement(ctx, sqlDB, pay); !errors.Is(err, ErrNothingOutstanding) {
		t.Fatalf("payment after settled: %v", err)
	}
	if _, err = sqlDB.Exec(`UPDATE vat_settlements SET amount_cents = 1`); err == nil {
		t.Fatal("settlement edited")
	}

	// Settlement postings never change the following return's fields.
	feb := mustReturn(t, sqlDB, "2026-02")
	if !feb.IsNil || len(feb.Variances) != 0 || len(fields(feb)) != 0 {
		t.Fatalf("February = nil %t variances %+v fields %v", feb.IsNil, feb.Variances, fields(feb))
	}

	// Reversal restores the balance and the bank queue.
	if _, _, err = ReverseSettlement(ctx, sqlDB, "2026-01", matched.ID, "", "", &user); !errors.Is(err, ledger.ErrReasonRequired) {
		t.Fatalf("reversal without reason: %v", err)
	}
	if _, f, err = ReverseSettlement(ctx, sqlDB, "2026-01", matched.ID, "", "Wrong bank row", &user); err != nil || f.OutstandingCents != 15_50 {
		t.Fatalf("reversal = %+v, %v", f, err)
	}
	if err = sqlDB.QueryRow(`SELECT matched_type FROM bank_transactions WHERE id = ?`, txnID).Scan(&matchedType); err != nil || matchedType != "" {
		t.Fatalf("bank row after reversal = %q, %v", matchedType, err)
	}
	if _, _, err = ReverseSettlement(ctx, sqlDB, "2026-01", matched.ID, "", "Again", &user); !errors.Is(err, ErrSettlementReversed) {
		t.Fatalf("second reversal: %v", err)
	}

	// A locked month refuses settlement postings and reversals.
	confirmed(t, sqlDB, mustReturn(t, sqlDB, "2026-02"))
	locked := pay
	locked.Date, locked.AmountCents = "2026-02-20", 5_00
	if _, _, err = RecordSettlement(ctx, sqlDB, locked); !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("settlement into locked February: %v", err)
	}
	if _, _, err = ReverseSettlement(ctx, sqlDB, "2026-01", st.ID, "", "Locked", &user); !errors.Is(err, ledger.ErrPeriodLocked) {
		t.Fatalf("reversal in locked February: %v", err)
	}
	locked.Date = "2026-03-02"
	if _, f, err = RecordSettlement(ctx, sqlDB, locked); err != nil || f.OutstandingCents != 10_50 {
		t.Fatalf("settlement in open March = %+v, %v", f, err)
	}

	// A refundable return takes refunds with the opposite sign.
	exp := mustAccount(t, sqlDB, "6200")
	if _, err = invoicingtest.PostPurchase(t, sqlDB, invoicing.PurchaseInvoiceInput{SupplierName: "Supplier", Date: "2026-03-05", DueDate: "2026-03-19",
		Lines: []invoicing.PurchaseLineInput{{Description: "Laptop", AccountID: exp, QtyMilli: 1000, UnitPriceCents: 100_00, VATRateBP: 2550}}}); err != nil {
		t.Fatal(err)
	}
	mar := mustReturn(t, sqlDB, "2026-03")
	confirmed(t, sqlDB, mar)
	if f = filingOf(t, sqlDB, "2026-03"); f.OutstandingCents != -25_50 || f.SettlementState != SettleRefundDue || f.SettlementKind() != SettlementRefund {
		t.Fatalf("March = %+v", f)
	}
	refund := SettlementInput{Period: "2026-03", Kind: SettlementPayment, Date: "2026-04-20", AmountCents: 25_50, UserID: &user}
	if _, _, err = RecordSettlement(ctx, sqlDB, refund); !errors.Is(err, ErrSettlementKind) {
		t.Fatalf("payment while refund due: %v", err)
	}
	refund.Kind = ""
	got, f, err := RecordSettlement(ctx, sqlDB, refund)
	if err != nil || got.Kind != SettlementRefund || got.SignedCents != -25_50 || f.OutstandingCents != 0 || f.SettlementState != SettleSettled {
		t.Fatalf("refund = %+v %+v, %v", got, f, err)
	}
	var debit1910, credit2960 int64
	if err = sqlDB.QueryRow(`SELECT
		(SELECT p.debit_cents FROM postings p JOIN accounts a ON a.id = p.account_id WHERE p.entry_id = ? AND a.code = '1910'),
		(SELECT p.credit_cents FROM postings p JOIN accounts a ON a.id = p.account_id WHERE p.entry_id = ? AND a.code = '2960')`,
		got.EntryID, got.EntryID).Scan(&debit1910, &credit2960); err != nil || debit1910 != 25_50 || credit2960 != 25_50 {
		t.Fatalf("refund entry = %d %d, %v", debit1910, credit2960, err)
	}
	if auditCount(t, sqlDB, "vat_settlement_recorded") != 4 || auditCount(t, sqlDB, "vat_settlement_reversed") != 1 ||
		auditCount(t, sqlDB, "bank_txn_matched") != 1 || auditCount(t, sqlDB, "bank_txn_unmatched") != 1 {
		t.Fatal("missing settlement audits")
	}
	if _, err = ledger.ReverseEntryDB(ctx, sqlDB, got.EntryID, "", nil, "generic"); !errors.Is(err, ledger.ErrManagedSource) {
		t.Fatalf("generic reversal of a settlement entry: %v", err)
	}
}
