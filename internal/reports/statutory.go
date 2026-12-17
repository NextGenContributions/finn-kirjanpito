package reports

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Statutory handoffs after the close. Each has its own state; the app never
// transmits anything and never infers a filing from printing or exporting.
const (
	FilingKind6B  = "6b"
	FilingKindPRH = "prh"
)

// Filing states and evidence stages.
const (
	FilingPending   = "pending"
	FilingPrepared  = "prepared"
	FilingSubmitted = "submitted"
	FilingAccepted  = "accepted"
)

var (
	// ErrInvalidFiling indicates an unknown kind, stage or channel, or an invalid date.
	ErrInvalidFiling = errors.New("invalid statutory filing record: check kind, stage, channel and date")
	// ErrFilingEvidenceRequired indicates a submission or acceptance without reference or receipt.
	ErrFilingEvidenceRequired = errors.New("record the authority's reference or attach the receipt")
	// ErrFilingOrder indicates acceptance before submission.
	ErrFilingOrder = errors.New("record the submission before its acceptance")
	// ErrFilingRecorded indicates different evidence for this stage already exists.
	ErrFilingRecorded = errors.New("this filing stage is already recorded for the statement version")
	// ErrAdoptionRequired indicates a PRH filing before the general meeting adopted the statements.
	ErrAdoptionRequired = errors.New("record the general meeting's adoption before the PRH filing")
)

// FilingEvent is one immutable evidence record.
type FilingEvent struct {
	ID         int64  `json:"id"`
	Stage      string `json:"stage"`
	Version    int    `json:"version"`
	Channel    string `json:"channel"`
	Date       string `json:"date"`
	Reference  string `json:"reference"`
	VoucherID  *int64 `json:"voucher_id"`
	Note       string `json:"note"`
	RecordedBy string `json:"recorded_by"`
	RecordedAt string `json:"recorded_at"`
}

// StatutoryFiling is the state of one handoff (6B or PRH) of a year.
type StatutoryFiling struct {
	Kind    string `json:"kind"`
	Year    int    `json:"year"`
	State   string `json:"state"`
	DueDate string `json:"due_date"`
	Overdue bool   `json:"overdue"`
	// Version is the active statement version the state refers to; 0 when the year is not sealed.
	Version int           `json:"version"`
	Events  []FilingEvent `json:"events"`
	// EarlierVersionSubmitted is set when a superseded version was already
	// submitted: the authority holds figures that differ from the active version.
	EarlierVersionSubmitted bool `json:"earlier_version_submitted"`
	// Blocker explains why the next stage cannot be recorded yet.
	Blocker string `json:"blocker,omitempty"`
}

// FilingInput records one evidence stage of a 6B or PRH handoff.
type FilingInput struct {
	Year      int
	Kind      string
	Stage     string
	Channel   string
	Date      string
	Reference string
	Note      string
	Receipt   *files.Upload
	UserID    *int64
}

func filingDueDate(kind string, fyEnd time.Time) string {
	if kind == FilingKindPRH {
		return tax.PRHDueDate(fyEnd).Format(time.DateOnly)
	}
	return tax.Form6BDueDate(fyEnd).Format(time.DateOnly)
}

func validFilingChannel(kind, channel string) bool {
	switch channel {
	case "omavero", "paper":
		return true
	case "ytj":
		return kind == FilingKindPRH
	}
	return false
}

// GetStatutoryFilings returns the 6B and PRH states of fyYear.
func GetStatutoryFilings(ctx context.Context, q ledger.Querier, fyYear int, now time.Time) ([]StatutoryFiling, error) {
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return nil, err
	}
	_, fyEnd := tax.FinancialYearBounds(fyYear, cal.FYStartMonth)
	active, err := GetActiveStatementVersion(ctx, q, fyYear)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT e.id, e.kind, e.stage, v.version, v.superseded_at IS NOT NULL, e.channel,
		e.evidence_date, e.reference, e.voucher_id, e.note, COALESCE(u.name, ''), e.recorded_at
		FROM statutory_filing_events e
		JOIN statement_versions v ON v.id = e.version_id
		LEFT JOIN users u ON u.id = e.recorded_by
		WHERE e.year = ? ORDER BY e.id`, fyYear)
	if err != nil {
		return nil, fmt.Errorf("load statutory filings: %w", err)
	}
	defer rows.Close()
	today := now.UTC().Format(time.DateOnly)
	out := []StatutoryFiling{
		{Kind: FilingKind6B, Year: fyYear, State: FilingPending, DueDate: filingDueDate(FilingKind6B, fyEnd), Events: []FilingEvent{}},
		{Kind: FilingKindPRH, Year: fyYear, State: FilingPending, DueDate: filingDueDate(FilingKindPRH, fyEnd), Events: []FilingEvent{}},
	}
	rank := map[string]int{FilingPending: 0, FilingPrepared: 1, FilingSubmitted: 2, FilingAccepted: 3}
	for rows.Next() {
		var e FilingEvent
		var kind string
		var superseded bool
		if err := rows.Scan(&e.ID, &kind, &e.Stage, &e.Version, &superseded, &e.Channel, &e.Date, &e.Reference,
			&e.VoucherID, &e.Note, &e.RecordedBy, &e.RecordedAt); err != nil {
			return nil, fmt.Errorf("scan statutory filing: %w", err)
		}
		f := &out[0]
		if kind == FilingKindPRH {
			f = &out[1]
		}
		f.Events = append(f.Events, e)
		if superseded {
			if e.Stage != FilingPrepared {
				f.EarlierVersionSubmitted = true
			}
			continue
		}
		if rank[e.Stage] > rank[f.State] {
			f.State = e.Stage
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate statutory filings: %w", err)
	}
	for i := range out {
		f := &out[i]
		if active != nil {
			f.Version = active.Version
		}
		f.Overdue = f.State != FilingSubmitted && f.State != FilingAccepted && f.DueDate < today
		switch {
		case active == nil:
			f.Blocker = ErrNoStatementVersion.Error()
		case f.Kind == FilingKindPRH && active.Adoption == nil:
			f.Blocker = ErrAdoptionRequired.Error()
		}
	}
	return out, nil
}

// RecordStatutoryFiling records one immutable evidence stage of the 6B or PRH
// handoff against the active sealed statement version. Prepared means the
// return or filing package is ready; submitted needs the channel, date and
// the authority's reference or receipt and completes the deadline; accepted
// needs separate evidence after the submission. Repeating identical evidence
// is a no-op.
func RecordStatutoryFiling(ctx context.Context, db *sql.DB, store *files.Store, in FilingInput) error {
	in.Kind, in.Stage = strings.TrimSpace(in.Kind), strings.TrimSpace(in.Stage)
	in.Channel, in.Date = strings.TrimSpace(in.Channel), strings.TrimSpace(in.Date)
	in.Reference, in.Note = strings.TrimSpace(in.Reference), strings.TrimSpace(in.Note)
	if in.UserID == nil {
		return ErrActorRequired
	}
	if in.Kind != FilingKind6B && in.Kind != FilingKindPRH {
		return ErrInvalidFiling
	}
	switch in.Stage {
	case FilingPrepared, FilingAccepted:
		if in.Channel != "" {
			return ErrInvalidFiling
		}
	case FilingSubmitted:
		if !validFilingChannel(in.Kind, in.Channel) {
			return ErrInvalidFiling
		}
	default:
		return ErrInvalidFiling
	}
	if utf8.RuneCountInString(in.Reference) > 200 || utf8.RuneCountInString(in.Note) > 1000 {
		return ErrInvalidFiling
	}
	if in.Stage != FilingPrepared && in.Reference == "" && in.Receipt == nil {
		return ErrFilingEvidenceRequired
	}
	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	if !validDate(in.Date) || in.Date > today {
		return ErrInvalidFiling
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin statutory filing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, in.UserID); roleErr != nil {
		return roleErr
	}
	v, err := GetActiveStatementVersion(ctx, tx, in.Year)
	if err != nil {
		return err
	}
	if v == nil {
		return ErrNoStatementVersion
	}
	if in.Date < v.FYEndDate {
		return ErrInvalidFiling
	}
	if in.Kind == FilingKindPRH {
		if v.Adoption == nil {
			return ErrAdoptionRequired
		}
		if in.Stage != FilingPrepared && in.Date < v.Adoption.AdoptedOn {
			return ErrInvalidFiling
		}
	}
	existing, err := loadFilingEvents(ctx, tx, v.ID, in.Kind)
	if err != nil {
		return err
	}
	if prev, ok := existing[in.Stage]; ok {
		if prev.VoucherID == nil && in.Receipt == nil && prev.Channel == in.Channel && prev.Date == in.Date &&
			prev.Reference == in.Reference && prev.Note == in.Note {
			return tx.Commit()
		}
		return ErrFilingRecorded
	}
	if in.Stage == FilingAccepted {
		sub, ok := existing[FilingSubmitted]
		if !ok {
			return ErrFilingOrder
		}
		if in.Date < sub.Date {
			return ErrInvalidFiling
		}
	}
	var voucher *files.Voucher
	committed := false
	if in.Receipt != nil {
		saved, saveErr := files.SaveVoucherTx(ctx, tx, store, nil, in.UserID, *in.Receipt, now.Year())
		if saveErr != nil {
			return saveErr
		}
		voucher = &saved
		defer func() {
			if !committed {
				if removeErr := store.DiscardUncommitted(saved); removeErr != nil {
					slog.Error("discard uncommitted filing receipt", "error", removeErr)
				}
			}
		}()
	}
	var voucherID *int64
	if voucher != nil {
		voucherID = &voucher.ID
	}
	recorded := now.Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `INSERT INTO statutory_filing_events
		(year, kind, stage, version_id, channel, evidence_date, reference, voucher_id, note, recorded_by, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Year, in.Kind, in.Stage, v.ID, in.Channel, in.Date, in.Reference, voucherID, in.Note, in.UserID, recorded)
	if err != nil {
		return fmt.Errorf("insert statutory filing: %w", err)
	}
	id, _ := res.LastInsertId()
	if in.Stage == FilingSubmitted {
		fyEnd, _ := time.Parse(time.DateOnly, v.FYEndDate)
		if _, err = tx.ExecContext(ctx, `INSERT INTO deadlines (kind, period, due_date, status, done_at)
			VALUES (?, ?, ?, 'done', ?)
			ON CONFLICT(kind, period) DO UPDATE SET status = 'done', done_at = COALESCE(deadlines.done_at, excluded.done_at)`,
			in.Kind, fmt.Sprintf("%04d", in.Year), filingDueDate(in.Kind, fyEnd), recorded); err != nil {
			return fmt.Errorf("complete %s deadline: %w", in.Kind, err)
		}
	}
	detail := fmt.Sprintf("FY %d %s %s v%d on %s; reference %q", in.Year, strings.ToUpper(in.Kind), in.Stage, v.Version, in.Date, in.Reference)
	if voucher != nil {
		detail += fmt.Sprintf("; receipt voucher #%d sha256=%s", voucher.ID, voucher.SHA256)
	}
	if err = ledger.WriteAudit(ctx, tx, in.UserID, "yearend_filing_"+in.Stage, "statutory_filing_events", &id, detail); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit statutory filing: %w", err)
	}
	committed = true
	return nil
}

// loadFilingEvents returns a version's recorded events of one kind by stage.
func loadFilingEvents(ctx context.Context, tx *sql.Tx, versionID int64, kind string) (map[string]FilingEvent, error) {
	rows, err := tx.QueryContext(ctx, `SELECT stage, channel, evidence_date, reference, voucher_id, note
		FROM statutory_filing_events WHERE version_id = ? AND kind = ?`, versionID, kind)
	if err != nil {
		return nil, fmt.Errorf("load filing events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	existing := map[string]FilingEvent{}
	for rows.Next() {
		var e FilingEvent
		if err = rows.Scan(&e.Stage, &e.Channel, &e.Date, &e.Reference, &e.VoucherID, &e.Note); err != nil {
			return nil, fmt.Errorf("scan filing event: %w", err)
		}
		existing[e.Stage] = e
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("load filing events: %w", err)
	}
	return existing, nil
}
