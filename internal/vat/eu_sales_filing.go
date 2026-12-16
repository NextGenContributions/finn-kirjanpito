package vat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

const (
	EUSalesOriginal    = "original"
	EUSalesReplacement = "replacement"
)

var ErrEUSalesEvidenceLength = errors.New("EU sales evidence reference or note is too long")

type EUSalesSnapshot struct {
	Period      Period         `json:"period"`
	BusinessID  string         `json:"business_id"`
	RuleVersion string         `json:"rule_version"`
	Figures     EUSalesFigures `json:"figures"`
}

type EUSalesRevision struct {
	EUSalesSnapshot
	ID          int64            `json:"id"`
	Revision    int              `json:"revision"`
	Mode        string           `json:"mode"`
	ReplacesID  *int64           `json:"replaces_id,omitempty"`
	Reason      string           `json:"reason,omitempty"`
	InputDigest string           `json:"input_digest"`
	Changes     []EUSalesChange  `json:"changes,omitempty"`
	ConfirmedBy *int64           `json:"confirmed_by,omitempty"`
	ConfirmedAt string           `json:"confirmed_at"`
	Submission  *EUSalesEvidence `json:"submission,omitempty"`
	Acceptance  *EUSalesEvidence `json:"acceptance,omitempty"`
}

func (r EUSalesRevision) Stage() string {
	switch {
	case r.Acceptance != nil:
		return StageAccepted
	case r.Submission != nil:
		return StageSubmitted
	default:
		return StageConfirmed
	}
}

func (r EUSalesRevision) Label() string {
	if r.Revision == 0 {
		return ""
	}
	return RevisionLabel(r.Revision)
}

type EUSalesEvidence struct {
	Channel    string `json:"channel,omitempty"`
	Date       string `json:"date"`
	Reference  string `json:"reference,omitempty"`
	VoucherID  *int64 `json:"voucher_id,omitempty"`
	Note       string `json:"note,omitempty"`
	RecordedBy *int64 `json:"recorded_by,omitempty"`
	RecordedAt string `json:"recorded_at"`
}

func (s EUSalesList) snapshot() EUSalesSnapshot {
	return EUSalesSnapshot{Period: s.Period, BusinessID: s.BusinessID, RuleVersion: s.RuleVersion, Figures: s.Figures}
}

func (s EUSalesList) lastSubmitted() *EUSalesRevision {
	for i := range s.Revisions {
		if s.Revisions[i].Submission != nil {
			return &s.Revisions[i]
		}
	}
	return nil
}

func loadEUSalesRevisions(ctx context.Context, q ledger.Querier, code string) ([]EUSalesRevision, error) {
	rows, err := q.QueryContext(ctx, `SELECT r.id, r.revision, r.mode, r.replaces_id, r.reason, r.input_digest,
		r.snapshot_json, r.delta_json, r.confirmed_by, r.confirmed_at,
		s.evidence_date, s.channel, s.reference, s.voucher_id, s.note, s.recorded_by, s.recorded_at,
		a.evidence_date, a.reference, a.voucher_id, a.note, a.recorded_by, a.recorded_at
		FROM eu_sales_list_revisions r
		LEFT JOIN eu_sales_list_evidence s ON s.revision_id = r.id AND s.stage = 'submitted'
		LEFT JOIN eu_sales_list_evidence a ON a.revision_id = r.id AND a.stage = 'accepted'
		WHERE r.period = ? ORDER BY r.revision DESC`, code)
	if err != nil {
		return nil, fmt.Errorf("query EU sales list revisions: %w", err)
	}
	defer rows.Close()
	revisions := []EUSalesRevision{}
	for rows.Next() {
		var r EUSalesRevision
		var snapshot, delta []byte
		var s, a nullableEUSalesEvidence
		if err := rows.Scan(&r.ID, &r.Revision, &r.Mode, &r.ReplacesID, &r.Reason, &r.InputDigest,
			&snapshot, &delta, &r.ConfirmedBy, &r.ConfirmedAt,
			&s.date, &s.channel, &s.reference, &s.voucher, &s.note, &s.actor, &s.recorded,
			&a.date, &a.reference, &a.voucher, &a.note, &a.actor, &a.recorded); err != nil {
			return nil, fmt.Errorf("scan EU sales list revision: %w", err)
		}
		if err := json.Unmarshal(snapshot, &r.EUSalesSnapshot); err != nil {
			return nil, fmt.Errorf("decode EU sales list snapshot: %w", err)
		}
		if err := json.Unmarshal(delta, &r.Changes); err != nil {
			return nil, fmt.Errorf("decode EU sales list delta: %w", err)
		}
		r.Submission, r.Acceptance = s.evidence(), a.evidence()
		revisions = append(revisions, r)
	}
	return revisions, rows.Err()
}

type nullableEUSalesEvidence struct {
	date, channel, reference, note, recorded sql.NullString
	voucher, actor                           *int64
}

func (n nullableEUSalesEvidence) evidence() *EUSalesEvidence {
	if !n.date.Valid {
		return nil
	}
	return &EUSalesEvidence{
		Date: n.date.String, Channel: n.channel.String, Reference: n.reference.String, VoucherID: n.voucher,
		Note: n.note.String, RecordedBy: n.actor, RecordedAt: n.recorded.String,
	}
}

type EUSalesConfirmInput struct {
	Period      string
	InputDigest string
	Revision    int
	Reason      string
	Replacement bool
	UserID      *int64
}

// ConfirmEUSalesList freezes the reviewed calculation (or a full replacement
// and per-buyer delta). It neither submits anything nor locks the VAT books.
func ConfirmEUSalesList(ctx context.Context, db *sql.DB, in EUSalesConfirmInput) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin EU sales list confirmation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	s, err := ComputeEUSalesList(ctx, tx, in.Period, now)
	if err != nil {
		return err
	}
	switch {
	case len(s.Figures.Issues) != 0:
		return ErrEUSalesBlocked
	case s.Period.EndDate >= now.Format(time.DateOnly):
		return ErrEUSalesOpen
	case in.InputDigest != s.InputDigest || s.Revision != in.Revision:
		return ErrEUSalesStale
	}
	r := EUSalesRevision{Revision: s.Revision + 1, Mode: EUSalesOriginal, ConfirmedAt: now.Format(time.RFC3339)}
	if in.Replacement {
		if !s.CanCorrect {
			return ErrEUSalesChange
		}
		r.Reason = strings.TrimSpace(in.Reason)
		if r.Reason == "" || utf8.RuneCountInString(r.Reason) > 1000 {
			return ledger.ErrReasonRequired
		}
		r.Mode, r.ReplacesID, r.Changes = EUSalesReplacement, &s.lastSubmitted().ID, s.Pending
	} else if !s.CanConfirm {
		if len(s.Figures.Rows) == 0 {
			return ErrEUSalesNoSales
		}
		return ErrEUSalesStale
	}
	if err := insertEUSalesRevision(ctx, tx, in, s, r); err != nil {
		return err
	}
	// Preserve any prior local reminder or submitted status. Corrections do
	// not restart the original statutory deadline.
	if _, err := tx.ExecContext(ctx, `INSERT INTO deadlines (kind, period, due_date, status)
		VALUES ('eu_sales', ?, ?, 'open') ON CONFLICT(kind, period) DO NOTHING`, s.Period.Code, s.Period.DueDate); err != nil {
		return fmt.Errorf("save EU sales deadline: %w", err)
	}
	return tx.Commit()
}

func insertEUSalesRevision(ctx context.Context, tx *sql.Tx, in EUSalesConfirmInput, s EUSalesList, r EUSalesRevision) error {
	snapshot, err := json.Marshal(s.snapshot())
	if err != nil {
		return err
	}
	delta, err := json.Marshal(r.Changes)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO eu_sales_list_revisions
		(period, revision, mode, replaces_id, reason, input_digest, snapshot_json, delta_json, confirmed_by, confirmed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Period.Code, r.Revision, r.Mode, r.ReplacesID, r.Reason, s.InputDigest, snapshot, delta, in.UserID, r.ConfirmedAt)
	if err != nil {
		return fmt.Errorf("insert EU sales list revision: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	return ledger.WriteAudit(ctx, tx, in.UserID, "eu_sales_list_confirmed", "eu_sales_list_revisions", &id,
		fmt.Sprintf("%s %s %s %s; %s", s.Period.Code, r.Label(), r.Mode, s.InputDigest, r.Reason))
}

type EUSalesEvidenceInput struct {
	Period    string
	Revision  int
	Accept    bool
	Date      string
	Channel   string
	Reference string
	Note      string
	Receipt   *files.Upload
	UserID    *int64
}

// RecordEUSalesEvidence records manual submission or independent acceptance
// against the exact frozen revision, never against a live recalculation.
func RecordEUSalesEvidence(ctx context.Context, db *sql.DB, store *files.Store, in EUSalesEvidenceInput) error {
	now := time.Now().UTC()
	p, err := euSalesPeriod(in.Period, now)
	if err != nil {
		return err
	}
	in.Reference, in.Note = strings.TrimSpace(in.Reference), strings.TrimSpace(in.Note)
	if in.Reference == "" && in.Receipt == nil {
		return ErrEvidenceRequired
	}
	if utf8.RuneCountInString(in.Reference) > 200 || utf8.RuneCountInString(in.Note) > 1000 {
		return ErrEUSalesEvidenceLength
	}
	if !validDate(in.Date) || in.Date < p.EndDate || in.Date > now.Format(time.DateOnly) {
		return ErrInvalidFilingDate
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin EU sales evidence: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	revisions, err := loadEUSalesRevisions(ctx, tx, p.Code)
	if err != nil {
		return err
	}
	if len(revisions) == 0 || revisions[0].Revision != in.Revision {
		return ErrEUSalesStale
	}
	r := revisions[0]
	stage, previous, duplicate := StageSubmitted, r.Submission, ErrAlreadySubmitted
	if in.Accept {
		if r.Submission == nil {
			return ErrNotSubmitted
		}
		if in.Date < r.Submission.Date {
			return ErrInvalidFilingDate
		}
		in.Channel = ""
		stage, previous, duplicate = StageAccepted, r.Acceptance, ErrAlreadyAccepted
	} else {
		if !validChannel(in.Channel) {
			return ErrInvalidChannel
		}
		if prior := (EUSalesList{Revisions: revisions}).lastSubmitted(); prior != nil && in.Date < prior.Submission.Date {
			return ErrInvalidFilingDate
		}
	}
	if previous != nil {
		if previous.VoucherID == nil && in.Receipt == nil && previous.Date == in.Date &&
			previous.Channel == in.Channel && previous.Reference == in.Reference && previous.Note == in.Note {
			return nil
		}
		return duplicate
	}
	voucher, discard, err := saveReceipt(ctx, tx, store, in.Receipt, in.UserID)
	if err != nil {
		return err
	}
	defer func() { discard() }()
	var voucherID *int64
	if voucher != nil {
		voucherID = &voucher.ID
	}
	recorded := now.Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx, `INSERT INTO eu_sales_list_evidence
		(revision_id, stage, channel, evidence_date, reference, voucher_id, note, recorded_by, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, stage, in.Channel, in.Date, in.Reference, voucherID, in.Note, in.UserID, recorded); err != nil {
		return fmt.Errorf("insert EU sales list evidence: %w", err)
	}
	if !in.Accept {
		if _, err := tx.ExecContext(ctx, `UPDATE deadlines SET status = 'done', done_at = COALESCE(done_at, ?)
			WHERE kind = 'eu_sales' AND period = ?`, recorded, p.Code); err != nil {
			return fmt.Errorf("complete EU sales deadline: %w", err)
		}
	}
	if err := ledger.WriteAudit(ctx, tx, in.UserID, "eu_sales_list_"+stage, "eu_sales_list_revisions", &r.ID,
		fmt.Sprintf("%s %s on %s; Vero reference %q%s", p.Code, r.Label(), in.Date, in.Reference, receiptDetail(voucher))); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit EU sales list evidence: %w", err)
	}
	discard = func() {}
	return nil
}

// EUSalesReconciliation compares monthly list figures aggregated across the
// statutory VAT return period (including calendar quarters or years) to the
// independently mapped return boxes 311 and 312.
type EUSalesReconciliation struct {
	ListTotals EUSalesAmounts `json:"list_totals"`
	Return     EUSalesAmounts `json:"vat_return_totals"`
	Difference EUSalesAmounts `json:"list_minus_vat_return"`
	IssueCount int            `json:"issues"`
}

func (r EUSalesReconciliation) Matches() bool {
	return r.IssueCount == 0 && r.Difference == (EUSalesAmounts{})
}

func (r EUSalesReconciliation) HasActivity() bool {
	return !r.Matches() || r.Return != (EUSalesAmounts{})
}

func (s *ReturnSummary) reconcileEUSales(ctx context.Context, q ledger.Querier) error {
	fig, err := collectEUSales(ctx, q, s.Period.StartDate, s.Period.EndDate)
	if err != nil {
		return err
	}
	r := EUSalesReconciliation{ListTotals: fig.Totals, IssueCount: len(fig.Issues)}
	r.Return.add(s.Box(BoxEUGoodsSales).Cents, s.Box(BoxEUServicesSales).Cents)
	r.Difference = r.ListTotals.difference(r.Return)
	s.EUSalesReconciliation = r
	return nil
}
