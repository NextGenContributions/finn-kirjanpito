package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// LockReason identifies why a month refuses postings. Reasons are independent:
// adding or releasing one never adds or releases another.
type LockReason string

const (
	// LockVATFiling is added when a VAT return is marked filed. It refuses
	// postings that could change VAT but admits VAT-neutral adjustments until
	// the financial year is sealed.
	LockVATFiling LockReason = "vat_filing"
	// LockYearClose is added when a financial year is sealed and refuses everything.
	LockYearClose LockReason = "year_close"
	// LockManual is an administrator's lock and refuses everything.
	LockManual LockReason = "manual"
	// LockClosingEntry is derived from year_closings, not stored: a posted
	// closing refuses result-affecting postings in its year until reopened.
	LockClosingEntry LockReason = "closing_entry"
)

// CurrentYearResultAccount is the equity account the closing entry fills; a
// later posting to it would invalidate the closing just like a P&L posting.
const CurrentYearResultAccount = "2090"

var (
	// ErrPeriodLocked is returned when a lock reason blocks a posting date.
	ErrPeriodLocked = errors.New("accounting period is locked")
	// ErrControlledReopenRequired indicates a lock that only its own reopen workflow may release.
	ErrControlledReopenRequired = errors.New("this lock can only be released through its controlled reopen workflow")
	// ErrReasonRequired indicates a lock change without a written reason.
	ErrReasonRequired = errors.New("a written reason is required")
	// ErrAdminRequired indicates an action reserved for administrators.
	ErrAdminRequired = errors.New("administrator role is required")
	// ErrInvalidPeriod indicates a malformed YYYY-MM period.
	ErrInvalidPeriod = errors.New("invalid period (expected YYYY-MM)")
)

// Impact describes what a posting can change. The zero value touches only
// balance-sheet accounts outside VAT.
type Impact struct {
	// VAT is set for VAT accounts, VAT classifications, tax events and invoice sources.
	VAT bool
	// Result is set for income and expense accounts and the current-year result account.
	Result bool
}

// ImpactAny is the conservative impact used when the posting is unknown.
var ImpactAny = Impact{VAT: true, Result: true}

// ActiveLock is one reason that currently applies to a month.
type ActiveLock struct {
	Period string     `json:"period"`
	Reason LockReason `json:"reason"`
	Ref    string     `json:"ref"`
}

func (l ActiveLock) String() string {
	if l.Ref == "" {
		return string(l.Reason)
	}
	return string(l.Reason) + " " + l.Ref
}

// LockError reports every reason that blocks a date.
type LockError struct {
	Date    string
	Period  string
	Reasons []ActiveLock
}

func (e *LockError) Error() string {
	parts := make([]string, len(e.Reasons))
	for i, r := range e.Reasons {
		parts[i] = r.String()
	}
	return fmt.Sprintf("%s: %s (%s)", ErrPeriodLocked, e.Period, strings.Join(parts, ", "))
}

// Unwrap lets errors.Is(err, ErrPeriodLocked) match.
func (e *LockError) Unwrap() error { return ErrPeriodLocked }

// Primary returns the most restrictive blocking reason.
func (e *LockError) Primary() ActiveLock {
	if len(e.Reasons) == 0 {
		return ActiveLock{Period: e.Period}
	}
	return e.Reasons[0]
}

// Has reports whether reason is among the blocking reasons.
func (e *LockError) Has(reason LockReason) bool {
	for _, r := range e.Reasons {
		if r.Reason == reason {
			return true
		}
	}
	return false
}

// AsLockError returns the LockError wrapped in err, if any.
func AsLockError(err error) (*LockError, bool) {
	var le *LockError
	ok := errors.As(err, &le)
	return le, ok
}

// ControlledReopenError explains which workflow must release a lock.
type ControlledReopenError struct {
	Period  string
	Reasons []ActiveLock
}

func (e *ControlledReopenError) Error() string {
	parts := make([]string, len(e.Reasons))
	for i, r := range e.Reasons {
		switch r.Reason {
		case LockVATFiling:
			parts[i] = fmt.Sprintf("VAT return %s is confirmed and locked: an admin must reopen it from the VAT return page with a reason", r.Ref)
		case LockYearClose:
			parts[i] = fmt.Sprintf("financial year %s is sealed: an admin must reopen it from the year-end page with a reason", r.Ref)
		default:
			parts[i] = r.String()
		}
	}
	return fmt.Sprintf("%s: %s — %s", ErrControlledReopenRequired, e.Period, strings.Join(parts, "; "))
}

// Unwrap lets errors.Is(err, ErrControlledReopenRequired) match.
func (e *ControlledReopenError) Unwrap() error { return ErrControlledReopenRequired }

func reasonRank(r LockReason) int {
	switch r {
	case LockYearClose:
		return 0
	case LockManual:
		return 1
	case LockClosingEntry:
		return 2
	default:
		return 3
	}
}

// PeriodLock is one active or released lock reason.
type PeriodLock struct {
	ID             int64      `json:"id"`
	Period         string     `json:"period"`
	Reason         LockReason `json:"reason"`
	Ref            string     `json:"ref"`
	Note           string     `json:"note"`
	LockedAt       string     `json:"locked_at"`
	LockedBy       *int64     `json:"locked_by"`
	LockedByName   string     `json:"locked_by_name"`
	ReleasedAt     string     `json:"released_at,omitempty"`
	ReleasedBy     *int64     `json:"released_by,omitempty"`
	ReleasedByName string     `json:"released_by_name,omitempty"`
	ReleaseReason  string     `json:"release_reason,omitempty"`
}

// RequireAdmin returns ErrAdminRequired unless userID belongs to an administrator.
func RequireAdmin(ctx context.Context, q Querier, userID *int64) error {
	if userID == nil {
		return ErrAdminRequired
	}
	var role string
	err := q.QueryRowContext(ctx, `SELECT role FROM users WHERE id = ?`, *userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) || err == nil && role != "admin" {
		return ErrAdminRequired
	}
	if err != nil {
		return fmt.Errorf("check admin role: %w", err)
	}
	return nil
}

func parsePeriod(period string) (time.Time, error) {
	t, err := time.Parse("2006-01", strings.TrimSpace(period))
	if err != nil || len(strings.TrimSpace(period)) != 7 {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidPeriod, period)
	}
	return t, nil
}

// ActiveLocks returns the reasons that currently lock period (YYYY-MM).
func ActiveLocks(ctx context.Context, q Querier, period string) ([]ActiveLock, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT period, reason, ref FROM period_lock_reasons
		 WHERE period = ? AND released_at IS NULL ORDER BY id`, period)
	if err != nil {
		return nil, fmt.Errorf("check period locks %s: %w", period, err)
	}
	defer rows.Close()
	var out []ActiveLock
	for rows.Next() {
		var l ActiveLock
		if err := rows.Scan(&l.Period, &l.Reason, &l.Ref); err != nil {
			return nil, fmt.Errorf("scan period lock: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate period locks: %w", err)
	}
	sortLocks(out)
	return out, nil
}

func sortLocks(locks []ActiveLock) {
	sort.SliceStable(locks, func(i, j int) bool { return reasonRank(locks[i].Reason) < reasonRank(locks[j].Reason) })
}

// IsPeriodLocked reports whether any reason currently locks a YYYY-MM period.
func IsPeriodLocked(ctx context.Context, q Querier, period string) (bool, error) {
	locks, err := ActiveLocks(ctx, q, period)
	return len(locks) > 0, err
}

// ClosedYearCovering returns the financial year whose posted closing covers date, or "".
func ClosedYearCovering(ctx context.Context, q Querier, date string) (string, error) {
	var year int
	err := q.QueryRowContext(ctx,
		`SELECT year FROM year_closings WHERE start_date != '' AND ? BETWEEN start_date AND end_date ORDER BY year LIMIT 1`,
		date).Scan(&year)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("check year closing for %s: %w", date, err)
	}
	return fmt.Sprint(year), nil
}

// CheckPostingDate is the one lock check behind every write: journal posting,
// reversal, depreciation, closing, VAT classification and tool calls. A year
// seal or manual lock refuses everything; a filed VAT return refuses only
// VAT-affecting postings; a posted closing refuses result-affecting postings
// in its financial year. It returns the YYYY-MM period of date.
func CheckPostingDate(ctx context.Context, q Querier, date string, impact Impact) (string, error) {
	period, _, err := checkPostingDate(ctx, q, date, impact)
	return period, err
}

// EnsureDateUnlocked validates dateStr (YYYY-MM-DD) and returns a LockError
// naming every reason that locks it for an arbitrary posting.
func EnsureDateUnlocked(ctx context.Context, q Querier, dateStr string) (string, error) {
	return CheckPostingDate(ctx, q, dateStr, ImpactAny)
}

// checkPostingDate also returns the VAT filing locks that a VAT-neutral posting passes.
func checkPostingDate(ctx context.Context, q Querier, date string, impact Impact) (string, []ActiveLock, error) {
	date = strings.TrimSpace(date)
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return "", nil, ErrInvalidDate
	}
	period := t.Format("2006-01")
	locks, err := ActiveLocks(ctx, q, period)
	if err != nil {
		return "", nil, err
	}
	var blocking, waived []ActiveLock
	for _, l := range locks {
		if l.Reason == LockVATFiling && !impact.VAT {
			waived = append(waived, l)
			continue
		}
		blocking = append(blocking, l)
	}
	if impact.Result {
		year, closedErr := ClosedYearCovering(ctx, q, date)
		if closedErr != nil {
			return "", nil, closedErr
		}
		if year != "" {
			blocking = append(blocking, ActiveLock{Period: period, Reason: LockClosingEntry, Ref: year})
		}
	}
	if len(blocking) > 0 {
		sortLocks(blocking)
		return "", nil, &LockError{Date: date, Period: period, Reasons: blocking}
	}
	return period, waived, nil
}

// LockPeriod adds reason to a YYYY-MM period inside the caller's transaction and
// audits it. It is idempotent per (period, reason, ref) and leaves other reasons alone.
func LockPeriod(ctx context.Context, q Querier, period string, reason LockReason, ref, note string, userID *int64) error {
	if _, err := parsePeriod(period); err != nil {
		return err
	}
	switch reason {
	case LockVATFiling, LockYearClose, LockManual:
	default:
		return fmt.Errorf("unknown lock reason %q", reason)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := q.ExecContext(ctx,
		`INSERT INTO period_lock_reasons (period, reason, ref, note, locked_at, locked_by)
		 SELECT ?, ?, ?, ?, ?, ?
		 WHERE NOT EXISTS (SELECT 1 FROM period_lock_reasons
		                   WHERE period = ? AND reason = ? AND ref = ? AND released_at IS NULL)`,
		period, reason, ref, strings.TrimSpace(note), now, userID, period, reason, ref)
	if err != nil {
		return fmt.Errorf("lock period %s: %w", period, err)
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		detail := fmt.Sprintf("%s (%s)", period, ActiveLock{Reason: reason, Ref: ref})
		if n := strings.TrimSpace(note); n != "" {
			detail += " — " + n
		}
		if err := WriteAudit(ctx, q, userID, "period_locked", "period_lock_reasons", nil, detail); err != nil {
			return err
		}
	}
	return nil
}

// LockPeriodManual adds an administrator's manual lock with a written reason.
func LockPeriodManual(ctx context.Context, db *sql.DB, period string, userID *int64, note string) error {
	if _, err := parsePeriod(period); err != nil {
		return err
	}
	if strings.TrimSpace(note) == "" {
		return ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin manual lock: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := RequireAdmin(ctx, tx, userID); err != nil {
		return err
	}
	if err := LockPeriod(ctx, tx, strings.TrimSpace(period), LockManual, "", note, userID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit manual lock: %w", err)
	}
	return nil
}

// ReleaseLocks releases reason for ref on every month it covers, inside the
// caller's transaction. Only that reason's controlled reopen workflow calls it;
// other reasons on the same months stay active. It returns the released count.
func ReleaseLocks(ctx context.Context, q Querier, reason LockReason, ref string, userID *int64, releaseReason string) (int, error) {
	if reason != LockVATFiling && reason != LockYearClose {
		return 0, fmt.Errorf("lock reason %q has no controlled release", reason)
	}
	releaseReason = strings.TrimSpace(releaseReason)
	if releaseReason == "" {
		return 0, ErrReasonRequired
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := q.ExecContext(ctx,
		`UPDATE period_lock_reasons SET released_at = ?, released_by = ?, release_reason = ?
		 WHERE reason = ? AND ref = ? AND released_at IS NULL`,
		now, userID, releaseReason, reason, ref)
	if err != nil {
		return 0, fmt.Errorf("release %s %s: %w", reason, ref, err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		detail := fmt.Sprintf("%s: %d month(s) — %s", ActiveLock{Reason: reason, Ref: ref}, n, releaseReason)
		if err := WriteAudit(ctx, q, userID, "period_lock_released", "period_lock_reasons", nil, detail); err != nil {
			return 0, err
		}
	}
	return int(n), nil
}

// vatCodesForMonth lists the VAT period codes that can cover a month.
func vatCodesForMonth(t time.Time) []string {
	return []string{
		t.Format("2006-01"),
		fmt.Sprintf("%04d-Q%d", t.Year(), (int(t.Month())+2)/3),
		fmt.Sprintf("%04d", t.Year()),
	}
}

// filedVATCodes returns which of codes have a done VAT deadline.
func filedVATCodes(ctx context.Context, q Querier, codes []string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT period FROM deadlines WHERE kind = 'vat' AND status = 'done' AND period IN (?, ?, ?)`,
		codes[0], codes[1], codes[2])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var code string
		if scanErr := rows.Scan(&code); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, code)
	}
	return out, rows.Err()
}

// controlledLocks returns the reasons on period that the generic unlock must
// not release: VAT filings, year seals and their underlying records.
func controlledLocks(ctx context.Context, q Querier, period string, t time.Time, active []ActiveLock) ([]ActiveLock, error) {
	var out []ActiveLock
	seen := map[ActiveLock]bool{}
	add := func(l ActiveLock) {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	for _, l := range active {
		// An orphan VAT reason (imported without a filed return) is not a filing record.
		if l.Reason == LockYearClose || l.Reason == LockVATFiling && l.Ref != "" {
			add(l)
		}
	}
	filed, err := filedVATCodes(ctx, q, vatCodesForMonth(t))
	if err != nil {
		return nil, fmt.Errorf("check VAT filings for %s: %w", period, err)
	}
	for _, code := range filed {
		add(ActiveLock{Period: period, Reason: LockVATFiling, Ref: code})
	}
	first := t.Format(time.DateOnly)
	var year int
	err = q.QueryRowContext(ctx,
		`SELECT year FROM fiscal_year_seals WHERE reopened_at IS NULL AND ? BETWEEN start_date AND end_date LIMIT 1`,
		first).Scan(&year)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("check year seal for %s: %w", period, err)
	}
	if err == nil {
		add(ActiveLock{Period: period, Reason: LockYearClose, Ref: fmt.Sprint(year)})
	}
	sortLocks(out)
	return out, nil
}

// UnlockPeriod is the generic administrator unlock. It releases only a manual
// lock (and an orphan VAT reason left by legacy data), with a written reason,
// and refuses when a filed VAT return or a sealed year covers the month: those
// need their own controlled reopen workflow.
func UnlockPeriod(ctx context.Context, db *sql.DB, period string, userID *int64, reason string) error {
	t, err := parsePeriod(period)
	if err != nil {
		return err
	}
	period = strings.TrimSpace(period)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin unlock period: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if requireAdminErr := RequireAdmin(ctx, tx, userID); requireAdminErr != nil {
		return requireAdminErr
	}
	active, err := ActiveLocks(ctx, tx, period)
	if err != nil {
		return err
	}
	controlled, err := controlledLocks(ctx, tx, period, t, active)
	if err != nil {
		return err
	}
	if len(controlled) > 0 {
		return &ControlledReopenError{Period: period, Reasons: controlled}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx,
		`UPDATE period_lock_reasons SET released_at = ?, released_by = ?, release_reason = ?
		 WHERE period = ? AND released_at IS NULL AND (reason = 'manual' OR (reason = 'vat_filing' AND ref = ''))`,
		now, userID, reason, period)
	if err != nil {
		return fmt.Errorf("release manual lock %s: %w", period, err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return sql.ErrNoRows
	}
	if err := WriteAudit(ctx, tx, userID, "period_unlocked", "period_lock_reasons", nil, period+" — "+reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit unlock period: %w", err)
	}
	return nil
}

const periodLockSelect = `SELECT p.id, p.period, p.reason, p.ref, p.note, p.locked_at, p.locked_by, COALESCE(u.name, ''),
	COALESCE(p.released_at, ''), p.released_by, COALESCE(r.name, ''), p.release_reason
	FROM period_lock_reasons p
	LEFT JOIN users u ON u.id = p.locked_by
	LEFT JOIN users r ON r.id = p.released_by`

// ListPeriodLocks returns every active lock reason, newest period first; a
// month locked for two reasons appears twice.
func ListPeriodLocks(ctx context.Context, q Querier) ([]PeriodLock, error) {
	return queryPeriodLocks(ctx, q, periodLockSelect+` WHERE p.released_at IS NULL ORDER BY p.period DESC, p.reason, p.id`)
}

// ListReleasedLocks returns released lock reasons, most recently released first.
func ListReleasedLocks(ctx context.Context, q Querier, limit int) ([]PeriodLock, error) {
	if limit <= 0 {
		limit = 50
	}
	return queryPeriodLocks(ctx, q, periodLockSelect+` WHERE p.released_at IS NOT NULL ORDER BY p.released_at DESC, p.id DESC LIMIT ?`, limit)
}

func queryPeriodLocks(ctx context.Context, q Querier, query string, args ...any) ([]PeriodLock, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query period locks: %w", err)
	}
	defer rows.Close()

	var out []PeriodLock
	for rows.Next() {
		var pl PeriodLock
		var lb, rb sql.NullInt64
		if scanErr := rows.Scan(&pl.ID, &pl.Period, &pl.Reason, &pl.Ref, &pl.Note, &pl.LockedAt, &lb, &pl.LockedByName,
			&pl.ReleasedAt, &rb, &pl.ReleasedByName, &pl.ReleaseReason); scanErr != nil {
			return nil, fmt.Errorf("scan period lock: %w", scanErr)
		}
		pl.LockedBy = nullIntPtr(lb)
		pl.ReleasedBy = nullIntPtr(rb)
		out = append(out, pl)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate period locks: %w", err)
	}
	return out, nil
}
