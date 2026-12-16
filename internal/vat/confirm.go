package vat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var (
	// ErrPeriodNotEnded refuses confirming a period that has not ended yet.
	ErrPeriodNotEnded = fmt.Errorf("%w: the VAT period has not ended", ErrFilingConflict)
	// ErrReturnVariance refuses confirming while the variance list is not empty.
	ErrReturnVariance = errors.New("VAT return has unresolved variances with the ledger; resolve them before confirming")
	// ErrStaleReturn means the figures changed after the user reviewed them.
	ErrStaleReturn = errors.New("VAT return changed since it was reviewed; review it again before confirming")
)

// SnapshotBox is a stored return line.
type SnapshotBox struct {
	Code      string     `json:"code"`
	Field     string     `json:"field,omitempty"`
	Supported bool       `json:"supported"`
	Cents     int64      `json:"cents"`
	BaseCents int64      `json:"base_cents,omitempty"`
	Rates     []RatePart `json:"rates,omitempty"`
}

// Snapshot is an immutable confirmed return (vat_return_snapshots). It keeps
// the figures, the events by tax date and both reconciliation sides.
type Snapshot struct {
	ID                  int64          `json:"id"`
	Period              string         `json:"period"`
	Revision            int            `json:"revision"`
	PeriodKind          string         `json:"period_kind"`
	PeriodStart         string         `json:"period_start"`
	PeriodEnd           string         `json:"period_end"`
	CalcStart           string         `json:"calc_start"`
	CalcEnd             string         `json:"calc_end"`
	DueDate             string         `json:"due_date"`
	RuleVersion         string         `json:"rule_version"`
	InputDigest         string         `json:"input_digest"`
	IsNil               bool           `json:"is_nil"`
	OutputVATCents      int64          `json:"output_vat_cents"`
	DeductibleVATCents  int64          `json:"deductible_vat_cents"`
	NetPayableCents     int64          `json:"net_payable_cents"`
	LedgerOutputCents   int64          `json:"ledger_output_cents"`
	LedgerInputCents    int64          `json:"ledger_input_cents"`
	EventCount          int            `json:"event_count"`
	LegacyDocumentCount int            `json:"legacy_document_count"`
	Boxes               []SnapshotBox  `json:"boxes"`
	Events              []EventLine    `json:"events"`
	Reconciliation      Reconciliation `json:"reconciliation"`
	ConfirmedBy         *int64         `json:"confirmed_by,omitempty"`
	ConfirmedAt         string         `json:"confirmed_at"`
}

// FieldCents returns the confirmed official fields (field number → cents).
func (s Snapshot) FieldCents() map[string]int64 {
	out := make(map[string]int64)
	for _, b := range s.Boxes {
		if b.Field != "" && b.Supported {
			out[b.Field] = b.Cents
		}
	}
	return out
}

func snapshotBoxes(boxes []Box) []SnapshotBox {
	out := make([]SnapshotBox, 0, len(boxes))
	for _, b := range boxes {
		out = append(out, SnapshotBox{Code: b.Code, Field: b.Field, Supported: b.Supported, Cents: b.Cents, BaseCents: b.BaseCents, Rates: b.Rates})
	}
	return out
}

// A reopened period needs a new review even when none of the amounts changed.
func (s *ReturnSummary) revision() int {
	if s.Snapshot == nil {
		return 1
	}
	if s.IsFiled {
		return s.Snapshot.Revision
	}
	return s.Snapshot.Revision + 1
}

func (s *ReturnSummary) digest(ctx context.Context, q ledger.Querier) (string, error) {
	var businessID, vatNumber string
	if err := q.QueryRowContext(ctx, `SELECT business_id, vat_number FROM company WHERE id = 1`).Scan(&businessID, &vatNumber); err != nil {
		return "", fmt.Errorf("load VAT return taxpayer: %w", err)
	}
	payload := struct {
		BusinessID, VATNumber, CalcStart, CalcEnd, Rule string
		Period                                          Period
		Revision                                        int
		Boxes                                           []SnapshotBox
		Events                                          []EventLine
		Legacy                                          []string
		Reconciliation                                  Reconciliation
		Variances                                       []Variance
		IsNil                                           bool
	}{businessID, vatNumber, s.CalcStart, s.CalcEnd, s.RuleVersion, s.Period, s.revision(),
		snapshotBoxes(s.Boxes), s.Events, s.legacyKeys, s.Reconciliation, s.Variances, s.IsNil}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode VAT return for review: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Warning codes. Warnings never block; they explain what to check.
const (
	WarnLegacyPath     = "legacy_path"
	WarnPartialPeriod  = "partial_period"
	WarnHistoricRelief = "historic_relief"
	WarnNonDeductible  = "non_deductible_on_vat_account"
	WarnLegacyMark     = "legacy_mark"
	WarnSnapshotDrift  = "snapshot_drift"
)

// Warning is a non-blocking, clearly labelled note on the return.
type Warning struct {
	Code     string `json:"code"`
	Count    int    `json:"count,omitempty"`
	Cents    int64  `json:"cents,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Revision int    `json:"revision,omitempty"`
}

// Text explains the warning in lang.
func (w Warning) Text(lang string) string {
	key := "vat.warn_" + w.Code
	switch w.Code {
	case WarnLegacyPath:
		return i18n.T(lang, key, w.Count)
	case WarnPartialPeriod:
		return i18n.T(lang, key, w.From, w.To)
	case WarnNonDeductible:
		return i18n.T(lang, key, money.FormatAmount(w.Cents, lang)+" €")
	case WarnSnapshotDrift:
		return i18n.T(lang, key, w.Revision)
	}
	return i18n.T(lang, key)
}

// historicReliefEnd is the last day for which fields 315–317 exist.
const historicReliefEnd = "2024-12-31"

func (s *ReturnSummary) addWarnings(start, end string) {
	if s.UsedLegacyPath {
		s.Warnings = append(s.Warnings, Warning{Code: WarnLegacyPath, Count: s.LegacyDocuments})
	}
	if start != s.Period.StartDate || end != s.Period.EndDate {
		s.Warnings = append(s.Warnings, Warning{Code: WarnPartialPeriod, From: start, To: end})
	}
	if s.Period.EndDate <= historicReliefEnd {
		s.Warnings = append(s.Warnings, Warning{Code: WarnHistoricRelief})
	}
	if c := s.Reconciliation.NonDeductibleOnVATAccounts; c != 0 {
		s.Warnings = append(s.Warnings, Warning{Code: WarnNonDeductible, Cents: c})
	}
	if s.IsFiled && s.Snapshot == nil {
		s.Warnings = append(s.Warnings, Warning{Code: WarnLegacyMark})
	}
	if s.Snapshot != nil && s.Snapshot.InputDigest != s.InputDigest {
		s.Warnings = append(s.Warnings, Warning{Code: WarnSnapshotDrift, Revision: s.Snapshot.Revision})
	}
}

const snapshotColumns = `id, period, revision, period_kind, period_start, period_end, calc_start, calc_end, due_date,
	rule_version, input_digest, is_nil, output_vat_cents, deductible_vat_cents, net_payable_cents,
	ledger_output_cents, ledger_input_cents, event_count, legacy_document_count,
	boxes_json, events_json, reconciliation_json, confirmed_by, confirmed_at`

func scanSnapshot(row interface{ Scan(...any) error }) (*Snapshot, error) {
	var sn Snapshot
	var boxes, events, recon string
	var by sql.NullInt64
	if err := row.Scan(&sn.ID, &sn.Period, &sn.Revision, &sn.PeriodKind, &sn.PeriodStart, &sn.PeriodEnd, &sn.CalcStart, &sn.CalcEnd,
		&sn.DueDate, &sn.RuleVersion, &sn.InputDigest, &sn.IsNil, &sn.OutputVATCents, &sn.DeductibleVATCents, &sn.NetPayableCents,
		&sn.LedgerOutputCents, &sn.LedgerInputCents, &sn.EventCount, &sn.LegacyDocumentCount, &boxes, &events, &recon, &by, &sn.ConfirmedAt); err != nil {
		return nil, err
	}
	if by.Valid {
		sn.ConfirmedBy = &by.Int64
	}
	for _, part := range []struct {
		raw string
		dst any
	}{{boxes, &sn.Boxes}, {events, &sn.Events}, {recon, &sn.Reconciliation}} {
		if err := json.Unmarshal([]byte(part.raw), part.dst); err != nil {
			return nil, fmt.Errorf("decode VAT return snapshot %d: %w", sn.ID, err)
		}
	}
	return &sn, nil
}

// LatestSnapshot returns the newest confirmed revision of period, or nil.
func LatestSnapshot(ctx context.Context, q ledger.Querier, period string) (*Snapshot, error) {
	sn, err := scanSnapshot(q.QueryRowContext(ctx,
		`SELECT `+snapshotColumns+` FROM vat_return_snapshots WHERE period = ? ORDER BY revision DESC LIMIT 1`, period))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load VAT return snapshot: %w", err)
	}
	return sn, nil
}

func insertSnapshot(ctx context.Context, tx *sql.Tx, s ReturnSummary, userID *int64, now time.Time) (*Snapshot, error) {
	events := s.Events
	if events == nil {
		events = []EventLine{}
	}
	var encoded [3][]byte
	for i, v := range []any{snapshotBoxes(s.Boxes), events, s.Reconciliation} {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("encode VAT return snapshot: %w", err)
		}
		encoded[i] = raw
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO vat_return_snapshots (period, revision, period_kind, period_start, period_end,
		calc_start, calc_end, due_date, rule_version, input_digest, is_nil, output_vat_cents, deductible_vat_cents, net_payable_cents,
		ledger_output_cents, ledger_input_cents, event_count, legacy_document_count, boxes_json, events_json, reconciliation_json,
		confirmed_by, confirmed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Period.Code, s.revision(), s.Period.Kind, s.Period.StartDate, s.Period.EndDate, s.CalcStart, s.CalcEnd, s.Period.DueDate,
		s.RuleVersion, s.InputDigest, s.IsNil, s.TotalOutputVATCents, s.TotalInputVATCents, s.NetPayableCents,
		s.Reconciliation.LedgerOutput, s.Reconciliation.LedgerInput, len(s.Events), s.LegacyDocuments,
		string(encoded[0]), string(encoded[1]), string(encoded[2]), userID, now.Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("insert VAT return snapshot: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("VAT return snapshot id: %w", err)
	}
	return scanSnapshot(tx.QueryRowContext(ctx, `SELECT `+snapshotColumns+` FROM vat_return_snapshots WHERE id = ?`, id))
}

// ConfirmReturn confirms a VAT return: it recomputes the return inside one
// transaction, refuses a period outside the company schedule or frequency,
// one that has not ended, one with any variance, or one whose figures differ
// from the required reviewed digest, and then stores the immutable snapshot,
// the filing locks, the deadline and the audit row atomically. Confirming an
// already confirmed period changes nothing and returns its snapshot.
func ConfirmReturn(ctx context.Context, db *sql.DB, period Period, userID *int64, expectedDigest string) (*Snapshot, error) {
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
	if expectedDigest == "" || expectedDigest != s.InputDigest {
		return nil, ErrStaleReturn
	}
	if len(s.Variances) > 0 {
		if s.HasUnclassifiedVAT {
			return nil, fmt.Errorf("%w (%d): %w (%d)", ErrReturnVariance, len(s.Variances), ErrUnclassifiedVAT, len(s.UnclassifiedVATPostings))
		}
		return nil, fmt.Errorf("%w (%d)", ErrReturnVariance, len(s.Variances))
	}
	if s.IsFiled {
		if s.Snapshot.InputDigest != expectedDigest {
			return nil, ErrStaleReturn
		}
		return s.Snapshot, nil
	}
	sn, err := insertSnapshot(ctx, tx, s, userID, now)
	if err != nil {
		return nil, err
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
