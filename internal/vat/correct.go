package vat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// CorrectReturn creates the next revision (R1, R2, ...) of a confirmed VAT
// return. The original's own period must have been reopened through the
// controlled workflow and corrected by explicit postings in it; the new
// revision carries the full revised figures, the reason and the delta versus
// the revision it replaces, and locks the period again. Earlier revisions
// and their evidence stay immutable and visible. Corrections booked in an
// open period instead (the default) belong to that period's own return.
func CorrectReturn(ctx context.Context, db *sql.DB, period Period, userID *int64, reason, expectedDigest string) (*Snapshot, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, ledger.ErrReasonRequired
	}
	return confirmRevision(ctx, db, period, userID, expectedDigest, reason)
}

// sameFigures reports whether the recomputed return equals a stored revision.
func sameFigures(sn *Snapshot, s ReturnSummary) bool {
	if sn.IsNil != s.IsNil {
		return false
	}
	events, stored := s.Events, sn.Events
	if events == nil {
		events = []EventLine{}
	}
	if stored == nil {
		stored = []EventLine{}
	}
	boxes := sn.Boxes
	if boxes == nil {
		boxes = []SnapshotBox{}
	}
	for _, pair := range [][2]any{{snapshotBoxes(s.Boxes), boxes}, {events, stored}} {
		a, errA := json.Marshal(pair[0])
		b, errB := json.Marshal(pair[1])
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

func confirmRevision(ctx context.Context, db *sql.DB, period Period, userID *int64, expectedDigest, reason string) (*Snapshot, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin confirm vat return: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cal, err := tax.LoadCalendar(ctx, tx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	canonical, err := cal.ParsePeriod(period.Code, now)
	if err != nil {
		// Wrong frequency, before the VAT start or not yet started.
		return nil, fmt.Errorf("%w: %w", ErrFilingConflict, err)
	}
	if period.Kind != "" && period.Kind != canonical.Kind {
		return nil, fmt.Errorf("%w: %s is not a %s period", ErrFilingConflict, period.Code, cal.VATPeriod)
	}
	if canonical.EndDate >= now.Format(time.DateOnly) {
		return nil, ErrPeriodNotEnded
	}
	period = canonical
	s, err := compute(ctx, tx, cal, period, now)
	if err != nil {
		return nil, err
	}
	if s.HistoryConflict || cal.OverlapsFiling(period) || (s.IsFiled && s.Snapshot == nil) {
		return nil, ErrFilingConflict
	}
	correcting := reason != ""
	switch {
	case correcting && s.Snapshot == nil:
		return nil, ErrNothingToCorrect
	case correcting && s.IsFiled:
		return nil, ErrReopenRequired
	case expectedDigest == "":
		return nil, ErrStaleReturn
	case s.IsFiled:
		if expectedDigest == s.Snapshot.InputDigest && expectedDigest == s.InputDigest {
			return s.Snapshot, nil
		}
		return nil, ErrReturnLocked
	case expectedDigest != s.InputDigest:
		return nil, ErrStaleReturn
	}
	if len(s.Variances) > 0 {
		if s.HasUnclassifiedVAT {
			return nil, fmt.Errorf("%w (%d): %w (%d)", ErrReturnVariance, len(s.Variances), ErrUnclassifiedVAT, len(s.UnclassifiedVATPostings))
		}
		return nil, fmt.Errorf("%w (%d)", ErrReturnVariance, len(s.Variances))
	}

	sn := s.Snapshot
	var added []EventRef
	switch {
	case sn != nil && sameFigures(sn, s):
		if correcting {
			return nil, ErrNoCorrection
		}
		// A reopen without any change: lock the period again, no revision.
	case sn != nil && !correcting:
		return nil, ErrCorrectionRequired
	default:
		var missing []int64
		if sn != nil {
			if added, missing = addedEvents(sn.Events, s.Events); len(missing) > 0 {
				return nil, fmt.Errorf("%w: events %v", ErrSilentPeriodMove, missing)
			}
		}
		prev := sn
		if sn, err = insertSnapshot(ctx, tx, s, userID, now); err != nil {
			return nil, err
		}
		if correcting {
			if err := insertCorrection(ctx, tx, prev, sn, added, reason, userID, now); err != nil {
				return nil, err
			}
		}
	}
	// Upgrades never write into locked books. If a pre-0018 revision needs a
	// transfer, book it separately on reviewed relock, before any new delta.
	if s.Filing.TransferPending {
		if err := postTransfer(ctx, tx, nil, s.Snapshot, userID); err != nil {
			return nil, err
		}
	}
	if sn != s.Snapshot {
		if err := postTransfer(ctx, tx, s.Snapshot, sn, userID); err != nil {
			return nil, err
		}
	}
	for _, m := range period.Months {
		if err := ledger.LockPeriod(ctx, tx, m, ledger.LockVATFiling, period.Code, "", userID); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO deadlines (kind, period, due_date, status, done_at)
		 VALUES ('vat', ?, ?, 'done', ?)
		 ON CONFLICT(kind, period) DO UPDATE SET status = 'done', done_at = COALESCE(deadlines.done_at, excluded.done_at)`,
		period.Code, period.DueDate, now.Format(time.RFC3339),
	); err != nil {
		return nil, fmt.Errorf("mark vat deadline done: %w", err)
	}
	// filingStatus matches the audit detail on the period code exactly.
	if err := ledger.WriteAudit(ctx, tx, userID, "vat_period_filed", "vat_return_snapshots", &sn.ID, period.Code); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit confirm vat return: %w", err)
	}
	return sn, nil
}

// Output VAT is already on 2960. Clear only the other controls' reconciled
// tax movements, not their opening balances or any payments. For a replacement
// the previous transfer stays in the ledger, so only the change is due.
func postTransfer(ctx context.Context, tx *sql.Tx, prev, cur *Snapshot, userID *int64) error {
	debits := make(map[int64]int64)
	accumulate := func(sn *Snapshot, sign int64) {
		for _, a := range sn.Reconciliation.Accounts {
			if a.Code == "2960" {
				continue
			}
			if a.Side == SideOutput {
				debits[a.ID] += sign * a.Tax
			} else {
				debits[a.ID] -= sign * a.Tax
			}
		}
	}
	accumulate(cur, 1)
	if prev != nil {
		accumulate(prev, -1)
	}
	desc := fmt.Sprintf("VAT transfer %s %s", cur.Period, RevisionLabel(cur.Revision))
	var lines []ledger.PostingInput
	add := func(id, debit int64) {
		if debit != 0 {
			lines = append(lines, ledger.PostingInput{AccountID: id, Description: desc,
				DebitCents: max(0, debit), CreditCents: max(0, -debit)})
		}
	}
	var balance int64
	for _, id := range slices.Sorted(maps.Keys(debits)) {
		add(id, debits[id])
		balance -= debits[id]
	}
	if len(lines) == 0 {
		return nil
	}
	if balance != 0 {
		payable, err := ledger.RequirePostingAccount(ctx, tx, "2960")
		if err != nil {
			return err
		}
		add(payable.ID, balance)
	}
	id, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date: cur.CalcEnd, Description: desc, SourceType: ledger.SourceVATTransfer,
		SourceID: &cur.ID, CreatedBy: userID, SupportReference: cur.InputDigest, Lines: lines,
	})
	if err != nil {
		return fmt.Errorf("post VAT transfer: %w", err)
	}
	cur.TransferEntryID = id
	return ledger.WriteAudit(ctx, tx, userID, "vat_transfer_posted", "vat_return_snapshots", &cur.ID,
		fmt.Sprintf("%s; 2960 debit %+d cents; entry %d", desc, balance, id))
}

func insertCorrection(ctx context.Context, tx *sql.Tx, prev, cur *Snapshot, added []EventRef, reason string, userID *int64, now time.Time) error {
	if added == nil {
		added = []EventRef{}
	}
	delta := correctionDelta{Fields: fieldDelta(prev, cur), AddedEvents: added}
	if delta.Fields == nil {
		delta.Fields = []FieldDelta{}
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		return fmt.Errorf("encode VAT return correction: %w", err)
	}
	payable := cur.NetPayableCents - prev.NetPayableCents
	if _, err := tx.ExecContext(ctx, `INSERT INTO vat_return_corrections (snapshot_id, previous_snapshot_id, period, reason,
		delta_json, delta_payable_cents, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		cur.ID, prev.ID, cur.Period, reason, string(raw), payable, userID, now.Format(time.RFC3339)); err != nil {
		return fmt.Errorf("insert VAT return correction: %w", err)
	}
	changed := make([]string, 0, len(delta.Fields))
	for _, d := range delta.Fields {
		changed = append(changed, fmt.Sprintf("%s %+d", d.Field, d.DeltaCents))
	}
	detail := fmt.Sprintf("%s %s replaces %s — %s; 308 delta %s €; fields [%s]; %d added events",
		cur.Period, RevisionLabel(cur.Revision), RevisionLabel(prev.Revision), reason,
		money.FormatAmount(payable, "en"), strings.Join(changed, ", "), len(added))
	return ledger.WriteAudit(ctx, tx, userID, "vat_return_corrected", "vat_return_corrections", &cur.ID, detail)
}

// previewCorrection shows, for a reopened period, what a correction revision
// would change and whether it may be created.
func (s *ReturnSummary) previewCorrection() {
	f := &s.Filing
	if s.Snapshot == nil || s.IsFiled {
		return
	}
	pending := &Snapshot{IsNil: s.IsNil, Boxes: snapshotBoxes(s.Boxes)}
	f.PendingDelta = fieldDelta(s.Snapshot, pending)
	f.PendingAddedEvents, f.MovedEventIDs = addedEvents(s.Snapshot.Events, s.Events)
	same := sameFigures(s.Snapshot, *s)
	ready := s.Status == StatusReady
	s.CanConfirm = ready && same
	f.CanCorrect = ready && !same && len(f.MovedEventIDs) == 0
}
