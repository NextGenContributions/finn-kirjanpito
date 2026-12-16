package vat

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

// SubmissionInput is the manual submission evidence of one revision. The
// app never sends anything to Vero: the user submits in OmaVero, by file
// upload or on paper and records what Vero gave back.
type SubmissionInput struct {
	Period string
	// Revision is the stored revision number (1 = R0); 0 means the active one.
	Revision      int
	Channel       string
	SubmittedOn   string
	SubmittedTime string // Optional HH:MM on the Finnish receipt.
	VeroReference string
	Receipt       *files.Upload
	Note          string
	UserID        *int64
}

// AcceptanceInput is Vero's acceptance (processing) evidence of a submitted revision.
type AcceptanceInput struct {
	Period     string
	Revision   int
	AcceptedOn string
	Reference  string
	Receipt    *files.Upload
	Note       string
	UserID     *int64
}

func pickRevision(s ReturnSummary, n int) (*Revision, error) {
	if s.HistoryConflict {
		return nil, ErrFilingConflict
	}
	if !s.IsFiled {
		return nil, ErrReturnReopened
	}
	r := s.Filing.Active()
	if n != 0 {
		r = s.Filing.FindRevision(n)
	}
	if r == nil {
		return nil, ErrRevisionNotFound
	}
	if !r.Active {
		return nil, ErrStaleRevision
	}
	return r, nil
}

func submissionTimestamp(date, clock string) (string, error) {
	if !validDate(date) || date > todayDate() {
		return "", fmt.Errorf("%w: submitted_on %q", ErrInvalidFilingDate, date)
	}
	if clock == "" {
		return date, nil
	}
	location, err := time.LoadLocation("Europe/Helsinki")
	if err != nil {
		return "", fmt.Errorf("load submission time zone: %w", err)
	}
	const layout = "2006-01-02 15:04"
	value := date + " " + clock
	at, err := time.ParseInLocation(layout, value, location)
	if err != nil || at.Format(layout) != value || at.After(time.Now()) {
		return "", fmt.Errorf("%w: submitted_at %q", ErrInvalidFilingDate, value)
	}
	return at.Format(time.RFC3339), nil
}

// saveReceipt stores an optional receipt in the file store inside tx. The
// returned cleanup removes a newly stored file unless the caller commits.
func saveReceipt(ctx context.Context, tx *sql.Tx, store *files.Store, upload *files.Upload, userID *int64) (*files.Voucher, func(), error) {
	noop := func() {}
	if upload == nil {
		return nil, noop, nil
	}
	v, err := files.SaveVoucherTx(ctx, tx, store, nil, userID, *upload, time.Now().UTC().Year())
	if err != nil {
		return nil, noop, err
	}
	return &v, func() {
		if removeErr := store.DiscardUncommitted(v); removeErr != nil {
			slog.Error("discard uncommitted VAT receipt", "error", removeErr)
		}
	}, nil
}

func receiptDetail(v *files.Voucher) string {
	if v == nil {
		return ""
	}
	return fmt.Sprintf("; receipt voucher #%d %s sha256=%s size=%d", v.ID, v.Filename, v.SHA256, v.Size)
}

// SubmitReturn records that a confirmed revision was submitted to Vero. It
// needs Vero's reference or a receipt, a channel and a submission date on or
// after the period's last day and not in the future. Evidence is immutable;
// repeating the identical record returns it unchanged.
func SubmitReturn(ctx context.Context, db *sql.DB, store *files.Store, in SubmissionInput) (*Submission, error) {
	in.Channel, in.SubmittedOn = strings.TrimSpace(in.Channel), strings.TrimSpace(in.SubmittedOn)
	in.VeroReference, in.Note = strings.TrimSpace(in.VeroReference), strings.TrimSpace(in.Note)
	if !validChannel(in.Channel) {
		return nil, ErrInvalidChannel
	}
	submittedAt, err := submissionTimestamp(in.SubmittedOn, strings.TrimSpace(in.SubmittedTime))
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin record VAT submission: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	s, err := filingTx(ctx, tx, in.Period)
	if err != nil {
		return nil, err
	}
	rev, err := pickRevision(s, in.Revision)
	if err != nil {
		return nil, err
	}
	if in.VeroReference == "" && in.Receipt == nil {
		return nil, ErrEvidenceRequired
	}
	if sub := rev.Submission; sub != nil {
		if in.Receipt == nil && sub.Receipt == nil && sub.Channel == in.Channel && sub.SubmittedAt == submittedAt &&
			sub.VeroReference == in.VeroReference && sub.Note == in.Note {
			return sub, nil
		}
		return nil, ErrAlreadySubmitted
	}
	if in.SubmittedOn < s.Period.EndDate {
		return nil, fmt.Errorf("%w: submitted_on %s must be between %s and today", ErrInvalidFilingDate, in.SubmittedOn, s.Period.EndDate)
	}
	v, discard, err := saveReceipt(ctx, tx, store, in.Receipt, in.UserID)
	if err != nil {
		return nil, err
	}
	defer func() { discard() }()
	var voucherID *int64
	if v != nil {
		voucherID = &v.ID
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `INSERT INTO vat_return_submissions (snapshot_id, period, channel, submitted_at, vero_reference,
		receipt_voucher_id, note, submitted_by, recorded_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rev.SnapshotID, s.Period.Code, in.Channel, submittedAt, in.VeroReference, voucherID, in.Note, in.UserID, now)
	if err != nil {
		return nil, fmt.Errorf("insert VAT submission: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("VAT submission id: %w", err)
	}
	detail := fmt.Sprintf("%s %s submitted via %s on %s; Vero reference %q%s", s.Period.Code, rev.Label, in.Channel, submittedAt,
		in.VeroReference, receiptDetail(v))
	if err = ledger.WriteAudit(ctx, tx, in.UserID, "vat_return_submitted", "vat_return_submissions", &id, detail); err != nil {
		return nil, err
	}
	after, err := filingTx(ctx, tx, s.Period.Code)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit VAT submission: %w", err)
	}
	discard = func() {}
	return after.Filing.FindRevision(rev.Revision).Submission, nil
}

// AcceptReturn records, as a separate step after submission, that Vero has
// accepted (processed) a submitted revision. It needs its own evidence:
// Vero's reference or a receipt. Acceptance is never inferred.
func AcceptReturn(ctx context.Context, db *sql.DB, store *files.Store, in AcceptanceInput) (*Submission, error) {
	in.AcceptedOn, in.Reference, in.Note = strings.TrimSpace(in.AcceptedOn), strings.TrimSpace(in.Reference), strings.TrimSpace(in.Note)
	if !validDate(in.AcceptedOn) {
		return nil, fmt.Errorf("%w: accepted_on %q", ErrInvalidFilingDate, in.AcceptedOn)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin record VAT acceptance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	s, err := filingTx(ctx, tx, in.Period)
	if err != nil {
		return nil, err
	}
	rev, err := pickRevision(s, in.Revision)
	if err != nil {
		return nil, err
	}
	sub := rev.Submission
	switch {
	case sub == nil:
		return nil, ErrNotSubmitted
	case in.Reference == "" && in.Receipt == nil:
		return nil, ErrEvidenceRequired
	case sub.Accepted && in.Receipt == nil && sub.AcceptanceReceipt == nil && sub.AcceptedOn == in.AcceptedOn &&
		sub.AcceptanceReference == in.Reference && sub.AcceptanceNote == in.Note:
		return sub, nil
	case sub.Accepted:
		return nil, ErrAlreadyAccepted
	case in.AcceptedOn < sub.SubmittedAt[:10] || in.AcceptedOn > todayDate():
		return nil, fmt.Errorf("%w: accepted_on %s must be between the submission date %s and today", ErrInvalidFilingDate, in.AcceptedOn, sub.SubmittedAt[:10])
	}
	v, discard, err := saveReceipt(ctx, tx, store, in.Receipt, in.UserID)
	if err != nil {
		return nil, err
	}
	defer func() { discard() }()
	var voucherID *int64
	if v != nil {
		voucherID = &v.ID
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `UPDATE vat_return_submissions SET accepted_on = ?, acceptance_reference = ?,
		acceptance_voucher_id = ?, acceptance_note = ?, accepted_by = ?, accepted_recorded_at = ?
		WHERE id = ? AND accepted_on IS NULL`, in.AcceptedOn, in.Reference, voucherID, in.Note, in.UserID, now, sub.ID)
	if err != nil {
		return nil, fmt.Errorf("record VAT acceptance: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrAlreadyAccepted
	}
	detail := fmt.Sprintf("%s %s accepted by Vero on %s; reference %q%s", s.Period.Code, rev.Label, in.AcceptedOn, in.Reference, receiptDetail(v))
	if err = ledger.WriteAudit(ctx, tx, in.UserID, "vat_return_accepted", "vat_return_submissions", &sub.ID, detail); err != nil {
		return nil, err
	}
	after, err := filingTx(ctx, tx, s.Period.Code)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit VAT acceptance: %w", err)
	}
	discard = func() {}
	return after.Filing.FindRevision(rev.Revision).Submission, nil
}
