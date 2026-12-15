package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrPeriodLocked is returned when attempting to post or reverse an entry in a locked YYYY-MM period.
var ErrPeriodLocked = errors.New("accounting period is locked")

// PeriodLock represents a row in period_locks.
type PeriodLock struct {
	Period       string
	Kind         string
	LockedAt     string
	LockedBy     *int64
	LockedByName string
}

// IsPeriodLocked reports whether a YYYY-MM period has a lock row.
func IsPeriodLocked(ctx context.Context, q Querier, period string) (bool, error) {
	var exists int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM period_locks WHERE period = ? LIMIT 1`, period).Scan(&exists)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("check period lock %s: %w", period, err)
	}
	return true, nil
}

// EnsureDateUnlocked validates dateStr (YYYY-MM-DD) and returns ErrPeriodLocked if its YYYY-MM period is locked.
func EnsureDateUnlocked(ctx context.Context, q Querier, dateStr string) (string, error) {
	t, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return "", ErrInvalidDate
	}
	period := t.Format("2006-01")
	locked, err := IsPeriodLocked(ctx, q, period)
	if err != nil {
		return "", err
	}
	if locked {
		return "", fmt.Errorf("%w: %s", ErrPeriodLocked, period)
	}
	return period, nil
}

// LockPeriod creates a lock on period (YYYY-MM) if not already locked and writes an audit log entry.
func LockPeriod(ctx context.Context, q Querier, period, kind string, userID *int64) error {
	if _, err := time.Parse("2006-01", period); err != nil {
		return fmt.Errorf("invalid period %q: %w", period, err)
	}
	if kind == "" {
		kind = "vat"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := q.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO period_locks (period, kind, locked_at, locked_by) VALUES (?, ?, ?, ?)`,
		period, kind, now, userID,
	)
	if err != nil {
		return fmt.Errorf("lock period %s: %w", period, err)
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		if err := WriteAudit(ctx, q, userID, "period_locked", "period_locks", nil, period+" ("+kind+")"); err != nil {
			return err
		}
	}
	return nil
}

// ListPeriodLocks returns all locked periods ordered newest first.
func ListPeriodLocks(ctx context.Context, q Querier) ([]PeriodLock, error) {
	rows, err := q.QueryContext(
		ctx,
		`SELECT p.period, p.kind, p.locked_at, p.locked_by, COALESCE(u.name, '')
		 FROM period_locks p
		 LEFT JOIN users u ON u.id = p.locked_by
		 ORDER BY p.period DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("query period locks: %w", err)
	}
	defer rows.Close()

	var out []PeriodLock
	for rows.Next() {
		var pl PeriodLock
		var lb sql.NullInt64
		if scanErr := rows.Scan(&pl.Period, &pl.Kind, &pl.LockedAt, &lb, &pl.LockedByName); scanErr != nil {
			return nil, fmt.Errorf("scan period lock: %w", scanErr)
		}
		if lb.Valid {
			pl.LockedBy = &lb.Int64
		}
		out = append(out, pl)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate period locks: %w", err)
	}
	return out, nil
}

// UnlockPeriod removes a period lock and writes an audit_log entry with the reason.
func UnlockPeriod(ctx context.Context, db *sql.DB, period string, userID *int64, reason string) error {
	if _, err := time.Parse("2006-01", period); err != nil {
		return fmt.Errorf("invalid period %q: %w", period, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin unlock period: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `DELETE FROM period_locks WHERE period = ?`, period)
	if err != nil {
		return fmt.Errorf("delete period lock %s: %w", period, err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	detail := period
	if reason != "" {
		detail += " — " + reason
	}
	if err := WriteAudit(ctx, tx, userID, "period_unlocked", "period_locks", nil, detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit unlock period: %w", err)
	}
	return nil
}
