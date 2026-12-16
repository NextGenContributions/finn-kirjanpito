package vat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Lifecycle stages. A return is computed, then confirmed locally (frozen and
// locked here; nothing is sent to Vero), then submitted manually to Vero,
// then accepted (recorded) by Vero. Payment or refund is tracked separately.
const (
	StageComputed   = "computed"
	StageConfirmed  = tax.FilingStageConfirmed
	StageSubmitted  = tax.FilingStageSubmitted
	StageAccepted   = tax.FilingStageAccepted
	StageReopened   = "reopened"
	StageLegacyMark = tax.FilingStageLegacyMark
)

// Submission channels. None of them is an API: the user submits outside the
// app and records the evidence here.
const (
	ChannelOmaVero    = "omavero"
	ChannelFileUpload = "file_upload"
	ChannelPaper      = "paper"
)

// Channels lists the submission channels in display order.
var Channels = []string{ChannelOmaVero, ChannelFileUpload, ChannelPaper}

// Settlement kinds: a payment to Vero or a refund from Vero.
const (
	SettlementPayment = "payment"
	SettlementRefund  = "refund"
)

// Settlement states of a period.
const (
	SettleNotConfirmed      = "not_confirmed"
	SettleNothingDue        = "nothing_due"
	SettleUnpaid            = "unpaid"
	SettlePartiallyPaid     = "partially_paid"
	SettleRefundDue         = "refund_due"
	SettlePartiallyRefunded = "partially_refunded"
	SettleSettled           = "settled"
)

var (
	// ErrNotConfirmed refuses filing steps for a period without a confirmed revision.
	ErrNotConfirmed = errors.New("VAT return has no confirmed revision; review and confirm it first")
	// ErrRevisionNotFound refuses a step for a revision the period does not have.
	ErrRevisionNotFound = errors.New("VAT return revision not found")
	// ErrStaleRevision means the caller acted on a revision that is no longer active.
	ErrStaleRevision = errors.New("VAT return revision is not the active revision; reload the return")
	// ErrEvidenceRequired refuses a submission or acceptance without Vero's reference or a receipt.
	ErrEvidenceRequired = errors.New("record Vero's reference or attach the receipt")
	// ErrInvalidChannel refuses an unknown submission channel.
	ErrInvalidChannel = errors.New("submission channel must be omavero, file_upload or paper")
	// ErrAlreadySubmitted refuses a second, different submission record for a revision.
	ErrAlreadySubmitted = errors.New("this revision already has submission evidence; it is immutable")
	// ErrNotSubmitted refuses acceptance before submission evidence exists.
	ErrNotSubmitted = errors.New("record the submission before Vero's acceptance")
	// ErrAlreadyAccepted refuses a second, different acceptance record.
	ErrAlreadyAccepted = errors.New("this revision already has acceptance evidence; it is immutable")
	// ErrInvalidFilingDate refuses dates in the future, before the period ended or out of order.
	ErrInvalidFilingDate = errors.New("invalid date for this VAT filing step")
)

// RevisionLabel names a stored revision: revision 1 is the original R0.
func RevisionLabel(revision int) string {
	return fmt.Sprintf("R%d", revision-1)
}

// FieldDelta is one changed return line between two revisions.
type FieldDelta struct {
	Field         string `json:"field"`
	Code          string `json:"code,omitempty"`
	PreviousCents int64  `json:"previous_cents"`
	CurrentCents  int64  `json:"current_cents"`
	DeltaCents    int64  `json:"delta_cents"`
}

// Format renders field 056 as a flag, not as euro cents.
func (d FieldDelta) Format(value int64, lang string) string {
	if d.Field == NilField {
		return fmt.Sprint(value)
	}
	return money.FormatEUR(value, lang)
}

// EventRef is a tax event a replacement revision contains and its
// predecessor did not, so that moved or added facts are explicit.
type EventRef struct {
	ID          int64    `json:"id"`
	SourceType  string   `json:"source_type"`
	SourceID    int64    `json:"source_id"`
	EntryID     int64    `json:"journal_entry_id"`
	EntryNumber int64    `json:"journal_entry_number"`
	TaxDate     string   `json:"tax_date"`
	VATCents    int64    `json:"vat_cents"`
	BaseCents   int64    `json:"base_cents"`
	Fields      []string `json:"fields"`
	Link        string   `json:"link"`
}

type correctionDelta struct {
	Fields      []FieldDelta `json:"fields"`
	AddedEvents []EventRef   `json:"added_events"`
}

// Correction links a replacement revision to the revision it replaces.
type Correction struct {
	PreviousSnapshotID int64        `json:"previous_snapshot_id"`
	PreviousRevision   int          `json:"previous_revision"`
	PreviousLabel      string       `json:"previous_label"`
	Reason             string       `json:"reason"`
	Delta              []FieldDelta `json:"delta"`
	AddedEvents        []EventRef   `json:"added_events"`
	DeltaPayableCents  int64        `json:"delta_payable_cents"`
	// Legacy marks a revision confirmed before replacement tracking; its
	// delta is recomputed from the two snapshots.
	Legacy    bool   `json:"legacy"`
	CreatedBy *int64 `json:"created_by,omitempty"`
	CreatedAt string `json:"created_at"`
}

// Receipt is a retained evidence file (a voucher row in the file store).
type Receipt struct {
	VoucherID int64  `json:"voucher_id"`
	Filename  string `json:"filename"`
	MIME      string `json:"mime"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Link      string `json:"link"`
}

// Submission is the manual submission evidence of one revision and, once
// recorded as a separate step, Vero's acceptance.
type Submission struct {
	ID                  int64    `json:"id"`
	SnapshotID          int64    `json:"snapshot_id"`
	Channel             string   `json:"channel"`
	SubmittedAt         string   `json:"submitted_at"`
	VeroReference       string   `json:"vero_reference"`
	Receipt             *Receipt `json:"receipt,omitempty"`
	Note                string   `json:"note,omitempty"`
	SubmittedBy         *int64   `json:"submitted_by,omitempty"`
	SubmittedByName     string   `json:"submitted_by_name,omitempty"`
	RecordedAt          string   `json:"recorded_at"`
	Accepted            bool     `json:"accepted"`
	AcceptedOn          string   `json:"accepted_on,omitempty"`
	AcceptanceReference string   `json:"acceptance_reference,omitempty"`
	AcceptanceReceipt   *Receipt `json:"acceptance_receipt,omitempty"`
	AcceptanceNote      string   `json:"acceptance_note,omitempty"`
	AcceptedBy          *int64   `json:"accepted_by,omitempty"`
	AcceptedByName      string   `json:"accepted_by_name,omitempty"`
	AcceptedRecordedAt  string   `json:"accepted_recorded_at,omitempty"`
}

// Revision is one immutable confirmed revision of a period with its lifecycle.
type Revision struct {
	SnapshotID      int64            `json:"snapshot_id"`
	Revision        int              `json:"revision"`
	Label           string           `json:"label"`
	Stage           string           `json:"stage"`
	Active          bool             `json:"active"`
	Superseded      bool             `json:"superseded"`
	ConfirmedAt     string           `json:"confirmed_at"`
	ConfirmedBy     *int64           `json:"confirmed_by,omitempty"`
	InputDigest     string           `json:"input_digest"`
	TransferEntryID int64            `json:"transfer_entry_id,omitempty"`
	NetPayableCents int64            `json:"net_payable_cents"`
	IsNil           bool             `json:"is_nil"`
	Fields          map[string]int64 `json:"fields"`
	Correction      *Correction      `json:"correction,omitempty"`
	Submission      *Submission      `json:"submission,omitempty"`
	snapshot        *Snapshot
}

// Snapshot returns the stored snapshot of the revision.
func (r Revision) Snapshot() *Snapshot { return r.snapshot }

// Settlement is one VAT payment to or refund from Vero, linked to the
// revision that was active when it was recorded.
type Settlement struct {
	ID                int64  `json:"id"`
	SnapshotID        int64  `json:"snapshot_id"`
	Revision          int    `json:"revision"`
	Label             string `json:"label"`
	Kind              string `json:"kind"`
	Date              string `json:"date"`
	AmountCents       int64  `json:"amount_cents"`
	SignedCents       int64  `json:"signed_cents"`
	BankReference     string `json:"bank_reference,omitempty"`
	AccountID         int64  `json:"account_id"`
	AccountCode       string `json:"account_code"`
	EntryID           int64  `json:"journal_entry_id"`
	EntryNumber       int64  `json:"journal_entry_number"`
	BankTransactionID *int64 `json:"bank_transaction_id,omitempty"`
	Note              string `json:"note,omitempty"`
	CreatedBy         *int64 `json:"created_by,omitempty"`
	CreatedAt         string `json:"created_at"`
	Reversed          bool   `json:"reversed"`
	ReversedAt        string `json:"reversed_at,omitempty"`
	ReversalEntryID   *int64 `json:"reversal_entry_id,omitempty"`
	ReversalReason    string `json:"reversal_reason,omitempty"`
}

// Filing is the persisted lifecycle of one period: every revision, the
// active one, its submission and acceptance evidence and the settlement.
type Filing struct {
	Stage          string       `json:"stage"`
	ActiveRevision int          `json:"active_revision"`
	ActiveLabel    string       `json:"active_label,omitempty"`
	Revisions      []Revision   `json:"revisions"`
	Settlements    []Settlement `json:"settlements"`
	// PayableCents is field 308 of the active revision (negative = refundable).
	PayableCents int64 `json:"payable_cents"`
	// SettledCents is payments minus refunds that are not reversed.
	SettledCents int64 `json:"settled_cents"`
	// OutstandingCents = PayableCents − SettledCents: >0 still to pay, <0 still to be refunded.
	OutstandingCents int64  `json:"outstanding_cents"`
	SettlementState  string `json:"settlement_state"`
	TransferPending  bool   `json:"transfer_pending"`
	// ReopenReason is the reason of the open controlled reopen, if any.
	ReopenReason string `json:"reopen_reason,omitempty"`
	// PendingDelta and PendingAddedEvents preview a correction revision of a
	// reopened period; MovedEventIDs are events of the active revision that
	// left the period and block it.
	PendingDelta       []FieldDelta `json:"pending_delta,omitempty"`
	PendingAddedEvents []EventRef   `json:"pending_added_events,omitempty"`
	MovedEventIDs      []int64      `json:"moved_event_ids,omitempty"`
	CanSubmit          bool         `json:"can_submit"`
	CanAccept          bool         `json:"can_accept"`
	CanCorrect         bool         `json:"can_correct"`
	CanSettle          bool         `json:"can_settle"`
}

// Active returns the active revision, if any.
func (f Filing) Active() *Revision {
	for i := range f.Revisions {
		if f.Revisions[i].Active {
			return &f.Revisions[i]
		}
	}
	return nil
}

// Submitted is based on evidence, never on the local lock or the deadline.
func (f Filing) Submitted() bool {
	r := f.Active()
	return r != nil && r.Submission != nil
}

// FindRevision returns revision n (1 = R0), if stored.
func (f Filing) FindRevision(n int) *Revision {
	for i := range f.Revisions {
		if f.Revisions[i].Revision == n {
			return &f.Revisions[i]
		}
	}
	return nil
}

// SettlementKind is the kind a new settlement must have: payment while an
// amount is payable, refund while an amount is refundable.
func (f Filing) SettlementKind() string {
	if f.OutstandingCents < 0 {
		return SettlementRefund
	}
	return SettlementPayment
}

// OutstandingAbsCents is the unsigned outstanding amount.
func (f Filing) OutstandingAbsCents() int64 {
	if f.OutstandingCents < 0 {
		return -f.OutstandingCents
	}
	return f.OutstandingCents
}

func listSnapshots(ctx context.Context, q ledger.Querier, period string) ([]*Snapshot, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+snapshotColumns+` FROM vat_return_snapshots WHERE period = ? ORDER BY revision`, period)
	if err != nil {
		return nil, fmt.Errorf("list VAT return snapshots: %w", err)
	}
	defer rows.Close()
	var out []*Snapshot
	for rows.Next() {
		sn, err := scanSnapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

func loadCorrections(ctx context.Context, q ledger.Querier, period string) (map[int64]*Correction, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.snapshot_id, c.previous_snapshot_id, p.revision, c.reason, c.delta_json,
		c.delta_payable_cents, c.legacy, c.created_by, c.created_at
		FROM vat_return_corrections c JOIN vat_return_snapshots p ON p.id = c.previous_snapshot_id
		WHERE c.period = ?`, period)
	if err != nil {
		return nil, fmt.Errorf("load VAT return corrections: %w", err)
	}
	defer rows.Close()
	out := make(map[int64]*Correction)
	for rows.Next() {
		var id int64
		var raw string
		var by sql.NullInt64
		c := &Correction{}
		if err := rows.Scan(&id, &c.PreviousSnapshotID, &c.PreviousRevision, &c.Reason, &raw, &c.DeltaPayableCents, &c.Legacy, &by, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan VAT return correction: %w", err)
		}
		if by.Valid {
			c.CreatedBy = &by.Int64
		}
		c.PreviousLabel = RevisionLabel(c.PreviousRevision)
		if raw != "" {
			var d correctionDelta
			if err := json.Unmarshal([]byte(raw), &d); err != nil {
				return nil, fmt.Errorf("decode VAT return correction %d: %w", id, err)
			}
			c.Delta, c.AddedEvents = d.Fields, d.AddedEvents
		}
		out[id] = c
	}
	return out, rows.Err()
}

func receipt(id sql.NullInt64, name, mime, sum sql.NullString, size sql.NullInt64) *Receipt {
	if !id.Valid {
		return nil
	}
	return &Receipt{VoucherID: id.Int64, Filename: name.String, MIME: mime.String, SHA256: sum.String, Size: size.Int64,
		Link: fmt.Sprintf("/vouchers/%d", id.Int64)}
}

func loadSubmissions(ctx context.Context, q ledger.Querier, period string) (map[int64]*Submission, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.id, s.snapshot_id, s.channel, s.submitted_at, s.vero_reference, s.note,
		s.submitted_by, COALESCE(su.name, ''), s.recorded_at,
		COALESCE(s.accepted_on, ''), s.acceptance_reference, s.acceptance_note, s.accepted_by, COALESCE(au.name, ''),
		COALESCE(s.accepted_recorded_at, ''),
		r.id, r.filename, r.mime, r.sha256, r.size, a.id, a.filename, a.mime, a.sha256, a.size
		FROM vat_return_submissions s
		LEFT JOIN users su ON su.id = s.submitted_by
		LEFT JOIN users au ON au.id = s.accepted_by
		LEFT JOIN vouchers r ON r.id = s.receipt_voucher_id
		LEFT JOIN vouchers a ON a.id = s.acceptance_voucher_id
		WHERE s.period = ?`, period)
	if err != nil {
		return nil, fmt.Errorf("load VAT return submissions: %w", err)
	}
	defer rows.Close()
	out := make(map[int64]*Submission)
	for rows.Next() {
		var sub Submission
		var by, acceptedBy, rID, rSize, aID, aSize sql.NullInt64
		var rName, rMIME, rSum, aName, aMIME, aSum sql.NullString
		if err := rows.Scan(&sub.ID, &sub.SnapshotID, &sub.Channel, &sub.SubmittedAt, &sub.VeroReference, &sub.Note,
			&by, &sub.SubmittedByName, &sub.RecordedAt, &sub.AcceptedOn, &sub.AcceptanceReference, &sub.AcceptanceNote,
			&acceptedBy, &sub.AcceptedByName, &sub.AcceptedRecordedAt,
			&rID, &rName, &rMIME, &rSum, &rSize, &aID, &aName, &aMIME, &aSum, &aSize); err != nil {
			return nil, fmt.Errorf("scan VAT return submission: %w", err)
		}
		if by.Valid {
			sub.SubmittedBy = &by.Int64
		}
		if acceptedBy.Valid {
			sub.AcceptedBy = &acceptedBy.Int64
		}
		sub.Accepted = sub.AcceptedOn != ""
		sub.Receipt = receipt(rID, rName, rMIME, rSum, rSize)
		sub.AcceptanceReceipt = receipt(aID, aName, aMIME, aSum, aSize)
		out[sub.SnapshotID] = &sub
	}
	return out, rows.Err()
}

func loadSettlements(ctx context.Context, q ledger.Querier, period string) ([]Settlement, error) {
	rows, err := q.QueryContext(ctx, `SELECT st.id, st.snapshot_id, sn.revision, st.kind, st.date, st.amount_cents, st.bank_reference,
		st.account_id, a.code, COALESCE(st.journal_entry_id, 0), COALESCE(j.number, 0), st.bank_transaction_id, st.note,
		st.created_by, st.created_at, COALESCE(st.reversed_at, ''), st.reversal_entry_id, st.reversal_reason
		FROM vat_settlements st
		JOIN vat_return_snapshots sn ON sn.id = st.snapshot_id
		JOIN accounts a ON a.id = st.account_id
		LEFT JOIN journal_entries j ON j.id = st.journal_entry_id
		WHERE st.period = ? ORDER BY st.date, st.id`, period)
	if err != nil {
		return nil, fmt.Errorf("load VAT settlements: %w", err)
	}
	defer rows.Close()
	var out []Settlement
	for rows.Next() {
		var st Settlement
		var bankTxn, by, revEntry sql.NullInt64
		if err := rows.Scan(&st.ID, &st.SnapshotID, &st.Revision, &st.Kind, &st.Date, &st.AmountCents, &st.BankReference,
			&st.AccountID, &st.AccountCode, &st.EntryID, &st.EntryNumber, &bankTxn, &st.Note, &by, &st.CreatedAt,
			&st.ReversedAt, &revEntry, &st.ReversalReason); err != nil {
			return nil, fmt.Errorf("scan VAT settlement: %w", err)
		}
		if bankTxn.Valid {
			st.BankTransactionID = &bankTxn.Int64
		}
		if by.Valid {
			st.CreatedBy = &by.Int64
		}
		if revEntry.Valid {
			st.ReversalEntryID = &revEntry.Int64
		}
		st.Label = RevisionLabel(st.Revision)
		st.Reversed = st.ReversedAt != ""
		st.SignedCents = signedSettlement(st.Kind, st.AmountCents)
		out = append(out, st)
	}
	return out, rows.Err()
}

// A payment reduces what is owed to Vero; a refund received reduces what Vero owes.
func signedSettlement(kind string, amount int64) int64 {
	if kind == SettlementRefund {
		return -amount
	}
	return amount
}

// reopenReason returns the reason of the latest controlled reopen of code.
func reopenReason(ctx context.Context, q ledger.Querier, code string) (string, error) {
	var reason string
	err := q.QueryRowContext(ctx, `SELECT release_reason FROM period_lock_reasons
		WHERE reason = 'vat_filing' AND ref = ? AND released_at IS NOT NULL
		ORDER BY id DESC LIMIT 1`, code).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load VAT reopen reason: %w", err)
	}
	return reason, nil
}

// fieldDelta compares the reported fields and the nil flag of two revisions.
func fieldDelta(prev, cur *Snapshot) []FieldDelta {
	codes := make(map[string]string)
	for _, sn := range []*Snapshot{prev, cur} {
		for _, b := range sn.Boxes {
			if b.Field != "" && b.Supported {
				codes[b.Field] = b.Code
			}
		}
	}
	before, after := prev.FieldCents(), cur.FieldCents()
	var out []FieldDelta
	for field, code := range codes {
		if d := after[field] - before[field]; d != 0 {
			out = append(out, FieldDelta{Field: field, Code: code, PreviousCents: before[field], CurrentCents: after[field], DeltaCents: d})
		}
	}
	if prev.IsNil != cur.IsNil {
		flag := func(b bool) int64 {
			if b {
				return 1
			}
			return 0
		}
		out = append(out, FieldDelta{Field: NilField, Code: "no_activity", PreviousCents: flag(prev.IsNil), CurrentCents: flag(cur.IsNil),
			DeltaCents: flag(cur.IsNil) - flag(prev.IsNil)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}

// addedEvents lists events of cur that prev did not contain; missing lists
// events of prev that are no longer in the period.
func addedEvents(prev []EventLine, cur []EventLine) (added []EventRef, missing []int64) {
	seen := make(map[int64]bool, len(prev))
	for _, e := range prev {
		seen[e.ID] = true
	}
	now := make(map[int64]bool, len(cur))
	for _, e := range cur {
		now[e.ID] = true
		if !seen[e.ID] {
			added = append(added, EventRef{ID: e.ID, SourceType: e.SourceType, SourceID: e.SourceID, EntryID: e.EntryID,
				EntryNumber: e.EntryNumber, TaxDate: e.TaxDate, VATCents: e.VATCents, BaseCents: e.BaseCents, Fields: e.Fields, Link: e.Link})
		}
	}
	for _, e := range prev {
		if !now[e.ID] {
			missing = append(missing, e.ID)
		}
	}
	return added, missing
}

// loadFiling fills s.Filing from the persisted lifecycle records.
func (s *ReturnSummary) loadFiling(ctx context.Context, q ledger.Querier) error {
	f := Filing{Stage: StageComputed, SettlementState: SettleNotConfirmed, Revisions: []Revision{}, Settlements: []Settlement{}}
	snapshots, err := listSnapshots(ctx, q, s.Period.Code)
	if err != nil {
		return err
	}
	corrections, err := loadCorrections(ctx, q, s.Period.Code)
	if err != nil {
		return err
	}
	submissions, err := loadSubmissions(ctx, q, s.Period.Code)
	if err != nil {
		return err
	}
	var transferred bool
	for i, sn := range snapshots {
		transferred = transferred || sn.TransferEntryID != 0
		r := Revision{SnapshotID: sn.ID, Revision: sn.Revision, Label: RevisionLabel(sn.Revision), Stage: StageConfirmed,
			Active: i == len(snapshots)-1, Superseded: i < len(snapshots)-1, ConfirmedAt: sn.ConfirmedAt, ConfirmedBy: sn.ConfirmedBy,
			InputDigest: sn.InputDigest, TransferEntryID: sn.TransferEntryID, NetPayableCents: sn.NetPayableCents, IsNil: sn.IsNil, Fields: sn.FieldCents(),
			Correction: corrections[sn.ID], Submission: submissions[sn.ID], snapshot: sn}
		if r.Correction != nil && r.Correction.Legacy && i > 0 {
			r.Correction.Delta = fieldDelta(snapshots[i-1], sn)
			r.Correction.AddedEvents, _ = addedEvents(snapshots[i-1].Events, sn.Events)
		}
		switch {
		case r.Submission != nil && r.Submission.Accepted:
			r.Stage = StageAccepted
		case r.Submission != nil:
			r.Stage = StageSubmitted
		}
		f.Revisions = append(f.Revisions, r)
	}
	if f.Settlements, err = loadSettlements(ctx, q, s.Period.Code); err != nil {
		return err
	}
	if f.Settlements == nil {
		f.Settlements = []Settlement{}
	}
	active := f.Active()
	switch {
	case s.IsFiled && active == nil:
		f.Stage = StageLegacyMark
	case active == nil:
	case !s.IsFiled:
		f.Stage = StageReopened
		if f.ReopenReason, err = reopenReason(ctx, q, s.Period.Code); err != nil {
			return err
		}
		if f.ReopenReason == "" {
			s.HistoryConflict = true
		}
	default:
		f.Stage = active.Stage
	}
	if active != nil {
		s.Snapshot = active.snapshot
		f.ActiveRevision, f.ActiveLabel, f.PayableCents = active.Revision, active.Label, active.NetPayableCents
		f.TransferPending = !transferred && slices.ContainsFunc(active.snapshot.Reconciliation.Accounts, func(a AccountMovement) bool {
			return a.Code != "2960" && a.Tax != 0
		})
		var settled bool
		for _, st := range f.Settlements {
			if !st.Reversed {
				f.SettledCents += st.SignedCents
				settled = true
			}
		}
		f.OutstandingCents = f.PayableCents - f.SettledCents
		switch {
		case f.OutstandingCents > 0 && f.SettledCents > 0:
			f.SettlementState = SettlePartiallyPaid
		case f.OutstandingCents > 0:
			f.SettlementState = SettleUnpaid
		case f.OutstandingCents < 0 && f.SettledCents < 0:
			f.SettlementState = SettlePartiallyRefunded
		case f.OutstandingCents < 0:
			f.SettlementState = SettleRefundDue
		case settled || f.PayableCents != 0:
			f.SettlementState = SettleSettled
		default:
			f.SettlementState = SettleNothingDue
		}
		locked := s.IsFiled && !s.HistoryConflict
		f.CanSubmit = locked && active.Submission == nil
		f.CanAccept = locked && active.Submission != nil && !active.Submission.Accepted
		f.CanSettle = locked && !f.TransferPending && f.OutstandingCents != 0
	}
	s.Filing = f
	return nil
}

// LoadFiling reads the persisted lifecycle of a confirmed period by code,
// even when the company's frequency has changed since it was confirmed.
func LoadFiling(ctx context.Context, q ledger.Querier, code string) (Filing, error) {
	q, closeRead, err := readSnapshot(ctx, q)
	if err != nil {
		return Filing{}, err
	}
	defer closeRead()
	s, err := filingTx(ctx, q, code)
	return s.Filing, err
}

// filingTx loads a confirmed period and its lifecycle in a single read or write transaction.
func filingTx(ctx context.Context, q ledger.Querier, code string) (ReturnSummary, error) {
	period, err := confirmedPeriod(ctx, q, code)
	if err != nil {
		return ReturnSummary{}, err
	}
	s := ReturnSummary{Period: period}
	if s.IsFiled, s.HistoryConflict, err = filingStatus(ctx, q, period); err != nil {
		return ReturnSummary{}, err
	}
	if err := s.loadFiling(ctx, q); err != nil {
		return ReturnSummary{}, err
	}
	return s, nil
}

// RevisionFilename names the downloadable summary of a revision.
func RevisionFilename(code string, revision int) string {
	return fmt.Sprintf("vat-%s-%s-summary.csv", code, RevisionLabel(revision))
}

// confirmedPeriod rebuilds the period of the latest confirmed revision of code.
func confirmedPeriod(ctx context.Context, q ledger.Querier, code string) (Period, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	sn, err := LatestSnapshot(ctx, q, code)
	if err != nil {
		return Period{}, err
	}
	if sn == nil {
		return Period{}, ErrNotConfirmed
	}
	start, err := time.Parse(time.DateOnly, sn.PeriodStart)
	if err != nil {
		return Period{}, fmt.Errorf("VAT return snapshot %d start: %w", sn.ID, err)
	}
	p, err := tax.PeriodForDate(sn.PeriodKind, start)
	if err != nil {
		return Period{}, err
	}
	if p.Code != sn.Period {
		return Period{}, fmt.Errorf("%w: snapshot %d period %s", ErrFilingConflict, sn.ID, sn.Period)
	}
	p.DueDate = sn.DueDate
	return p, nil
}

func todayDate() string { return time.Now().UTC().Format(time.DateOnly) }

func validDate(d string) bool {
	_, err := time.Parse(time.DateOnly, d)
	return err == nil
}

func validChannel(c string) bool { return slices.Contains(Channels, c) }

// Next steps of the lifecycle, shared by the web page and the tools.
const (
	StepResolveConflict  = "resolve_conflict"
	StepLegacyMark       = "legacy_mark"
	StepWaitPeriodEnd    = "wait_period_end"
	StepFixVariances     = "fix_variances"
	StepConfirm          = "confirm"
	StepRelock           = "relock"
	StepCorrect          = "correct"
	StepMovedEvents      = "moved_events"
	StepReviewTransfer   = "review_transfer"
	StepSubmit           = "submit"
	StepPay              = "pay"
	StepAwaitRefund      = "await_refund"
	StepRecordAcceptance = "record_acceptance"
	StepDone             = "done"
)

// NextStep is the single next action of the return's lifecycle.
func (s *ReturnSummary) NextStep() string {
	f := s.Filing
	switch {
	case s.Status == StatusConflict:
		return StepResolveConflict
	case s.Status == StatusLegacyMark:
		return StepLegacyMark
	case s.Status == StatusInProgress:
		return StepWaitPeriodEnd
	case s.Status == StatusBlocked:
		return StepFixVariances
	case s.Snapshot == nil:
		return StepConfirm
	case !s.IsFiled && f.CanCorrect:
		return StepCorrect
	case !s.IsFiled && s.CanConfirm:
		return StepRelock
	case !s.IsFiled:
		return StepMovedEvents
	case f.TransferPending:
		return StepReviewTransfer
	}
	active := f.Active()
	switch {
	case active == nil || active.Submission == nil:
		return StepSubmit
	case f.OutstandingCents > 0:
		return StepPay
	case f.OutstandingCents < 0:
		return StepAwaitRefund
	case !active.Submission.Accepted:
		return StepRecordAcceptance
	}
	return StepDone
}
