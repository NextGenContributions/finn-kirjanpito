-- P0.2 lock and correction invariants.
--
-- A month may be locked for several independent reasons at once: a filed VAT
-- return, a sealed financial year and a manual admin lock. Each reason is added
-- and released only by its own workflow; released rows stay as history and are
-- never deleted. The old period_locks table kept one row per month, so a second
-- reason was silently dropped (INSERT OR IGNORE) and one unlock removed both.

CREATE TABLE period_lock_reasons (
    id INTEGER PRIMARY KEY,
    period TEXT NOT NULL CHECK(length(period) = 7 AND substr(period, 5, 1) = '-'),
    reason TEXT NOT NULL CHECK(reason IN ('vat_filing', 'year_close', 'manual')),
    -- VAT period code for vat_filing, financial year for year_close, '' for manual.
    ref TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    locked_at TEXT NOT NULL,
    locked_by INTEGER REFERENCES users(id),
    released_at TEXT,
    released_by INTEGER REFERENCES users(id),
    release_reason TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX idx_period_lock_reasons_active
    ON period_lock_reasons(period, reason, ref) WHERE released_at IS NULL;
CREATE INDEX idx_period_lock_reasons_period ON period_lock_reasons(period);

CREATE TRIGGER period_lock_reasons_no_delete
BEFORE DELETE ON period_lock_reasons
BEGIN
    SELECT RAISE(ABORT, 'lock history is append-only');
END;

CREATE TRIGGER period_lock_reasons_release_only
BEFORE UPDATE ON period_lock_reasons
WHEN OLD.released_at IS NOT NULL
  OR NEW.released_at IS NULL
  OR trim(NEW.release_reason) = ''
  OR NEW.id != OLD.id
  OR NEW.period != OLD.period
  OR NEW.reason != OLD.reason
  OR NEW.ref != OLD.ref
  OR NEW.note != OLD.note
  OR NEW.locked_at != OLD.locked_at
  OR NEW.locked_by IS NOT OLD.locked_by
BEGIN
    SELECT RAISE(ABORT, 'a lock reason can only be released once, with a reason');
END;

-- Financial-year seals keep the FY boundaries that applied when the year was
-- sealed, the closing entry (or a dormant-year attestation) it relied on and
-- the controlled reopen, if any.
CREATE TABLE fiscal_year_seals (
    id INTEGER PRIMARY KEY,
    year INTEGER NOT NULL,
    start_date TEXT NOT NULL,
    end_date TEXT NOT NULL,
    closing_entry_id INTEGER REFERENCES journal_entries(id),
    dormant_attestation TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT '',
    sealed_at TEXT NOT NULL,
    sealed_by INTEGER REFERENCES users(id),
    reopened_at TEXT,
    reopened_by INTEGER REFERENCES users(id),
    reopen_reason TEXT NOT NULL DEFAULT '',
    CHECK(start_date <= end_date)
);

CREATE UNIQUE INDEX idx_fiscal_year_seals_active ON fiscal_year_seals(year) WHERE reopened_at IS NULL;

CREATE TRIGGER fiscal_year_seals_no_delete
BEFORE DELETE ON fiscal_year_seals
BEGIN
    SELECT RAISE(ABORT, 'year seal history is append-only');
END;

CREATE TRIGGER fiscal_year_seals_reopen_only
BEFORE UPDATE ON fiscal_year_seals
WHEN OLD.reopened_at IS NOT NULL
  OR NEW.reopened_at IS NULL
  OR trim(NEW.reopen_reason) = ''
  OR NEW.id != OLD.id
  OR NEW.year != OLD.year
  OR NEW.start_date != OLD.start_date
  OR NEW.end_date != OLD.end_date
  OR NEW.closing_entry_id IS NOT OLD.closing_entry_id
  OR NEW.dormant_attestation != OLD.dormant_attestation
  OR NEW.note != OLD.note
  OR NEW.sealed_at != OLD.sealed_at
  OR NEW.sealed_by IS NOT OLD.sealed_by
BEGIN
    SELECT RAISE(ABORT, 'a year seal can only be reopened once, with a reason');
END;

-- The closing guard needs the FY boundaries of each posted closing.
ALTER TABLE year_closings ADD COLUMN start_date TEXT NOT NULL DEFAULT '';
ALTER TABLE year_closings ADD COLUMN end_date TEXT NOT NULL DEFAULT '';

UPDATE year_closings SET
    start_date = printf('%04d-%02d-01', year, (SELECT COALESCE(MAX(fy_start_month), 1) FROM company)),
    end_date = date(printf('%04d-%02d-01', year, (SELECT COALESCE(MAX(fy_start_month), 1) FROM company)), '+1 year', '-1 day');

-- A payment undo links its reversing entry instead of deleting the payment.
ALTER TABLE payments ADD COLUMN reversal_entry_id INTEGER REFERENCES journal_entries(id);

-- Legacy month locks keep their kind. A VAT lock is linked to the filed VAT
-- deadline that covers the month, if any; an orphan VAT lock keeps an empty
-- reference and is still reported as a history conflict on the return.
INSERT INTO period_lock_reasons (period, reason, ref, note, locked_at, locked_by)
SELECT pl.period, 'vat_filing',
       COALESCE((SELECT d.period FROM deadlines d
                 WHERE d.kind = 'vat' AND d.status = 'done'
                   AND d.period IN (pl.period,
                                    substr(pl.period, 1, 4) || '-Q' || ((CAST(substr(pl.period, 6, 2) AS INTEGER) + 2) / 3),
                                    substr(pl.period, 1, 4))
                 ORDER BY length(d.period) DESC LIMIT 1), ''),
       'imported from period_locks', pl.locked_at, pl.locked_by
FROM period_locks pl WHERE pl.kind = 'vat';

INSERT INTO period_lock_reasons (period, reason, ref, note, locked_at, locked_by)
SELECT period, 'manual', '', 'imported from period_locks', locked_at, locked_by
FROM period_locks WHERE kind = 'manual';

-- Every legacy year lock becomes a seal. Month-only year-end locks without a
-- year_locks row are sealed too, so that a controlled reopen can release them.
INSERT INTO fiscal_year_seals (year, start_date, end_date, closing_entry_id, note, sealed_at, sealed_by)
SELECT yl.year,
       printf('%04d-%02d-01', yl.year, (SELECT COALESCE(MAX(fy_start_month), 1) FROM company)),
       date(printf('%04d-%02d-01', yl.year, (SELECT COALESCE(MAX(fy_start_month), 1) FROM company)), '+1 year', '-1 day'),
       (SELECT yc.journal_entry_id FROM year_closings yc WHERE yc.year = yl.year),
       'imported from year_locks', yl.locked_at, yl.locked_by
FROM year_locks yl;

INSERT INTO fiscal_year_seals (year, start_date, end_date, closing_entry_id, note, sealed_at, sealed_by)
SELECT m.fy,
       printf('%04d-%02d-01', m.fy, (SELECT COALESCE(MAX(fy_start_month), 1) FROM company)),
       date(printf('%04d-%02d-01', m.fy, (SELECT COALESCE(MAX(fy_start_month), 1) FROM company)), '+1 year', '-1 day'),
       (SELECT yc.journal_entry_id FROM year_closings yc WHERE yc.year = m.fy),
       'imported from month-only year-end locks', MIN(m.locked_at), NULL
FROM (SELECT CAST(substr(period, 1, 4) AS INTEGER)
               - (CAST(substr(period, 6, 2) AS INTEGER) < (SELECT COALESCE(MAX(fy_start_month), 1) FROM company)) AS fy,
             locked_at
      FROM period_locks WHERE kind = 'yearend') m
WHERE m.fy NOT IN (SELECT year FROM year_locks)
GROUP BY m.fy;

-- A seal covers all twelve months of its year, including months whose year
-- lock was swallowed by an earlier VAT lock or later deleted by an unlock.
INSERT INTO period_lock_reasons (period, reason, ref, note, locked_at, locked_by)
WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 11)
SELECT strftime('%Y-%m', s.start_date, '+' || n.i || ' months'), 'year_close', CAST(s.year AS TEXT),
       'imported from year locks', s.sealed_at, s.sealed_by
FROM fiscal_year_seals s CROSS JOIN n;

-- Restore VAT reasons lost to INSERT OR IGNORE: the month was year-locked
-- first, then its VAT return was filed and audited.
INSERT INTO period_lock_reasons (period, reason, ref, note, locked_at, locked_by)
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 12),
filed AS (
    SELECT d.period AS code FROM deadlines d
    WHERE d.kind = 'vat' AND d.status = 'done'
      AND EXISTS (SELECT 1 FROM audit_log a WHERE a.action = 'vat_period_filed'
                  AND (a.detail = d.period OR (a.actor_source = 'mcp' AND a.detail LIKE 'MCP: % — ' || d.period)))
),
months AS (
    SELECT f.code,
           CASE WHEN length(f.code) = 4 THEN printf('%s-%02d', f.code, n.i)
                WHEN substr(f.code, 6, 1) IN ('Q', 'q')
                    THEN printf('%s-%02d', substr(f.code, 1, 4), (CAST(substr(f.code, 7, 1) AS INTEGER) - 1) * 3 + n.i)
                ELSE f.code END AS period
    FROM filed f JOIN n
      ON (length(f.code) = 4)
      OR (length(f.code) = 7 AND substr(f.code, 6, 1) IN ('Q', 'q') AND n.i <= 3)
      OR (length(f.code) = 7 AND substr(f.code, 6, 1) NOT IN ('Q', 'q') AND n.i = 1)
)
SELECT m.period, 'vat_filing', m.code, 'restored from filed VAT history', pl.locked_at, pl.locked_by
FROM months m JOIN period_locks pl ON pl.period = m.period AND pl.kind != 'vat';

DROP TABLE period_locks;
DROP TABLE year_locks;

-- The audit trail is append-only. A token deletion may only clear token_id.
CREATE TRIGGER audit_log_no_delete
BEFORE DELETE ON audit_log
BEGIN
    SELECT RAISE(ABORT, 'audit log is append-only');
END;

CREATE TRIGGER audit_log_no_update
BEFORE UPDATE ON audit_log
WHEN NEW.id != OLD.id
  OR NEW.at != OLD.at
  OR NEW.user_id IS NOT OLD.user_id
  OR NEW.action != OLD.action
  OR NEW.entity != OLD.entity
  OR NEW.entity_id IS NOT OLD.entity_id
  OR NEW.detail != OLD.detail
  OR NEW.actor_source != OLD.actor_source
  OR NEW.conversation_id != OLD.conversation_id
  OR (NEW.token_id IS NOT OLD.token_id AND NEW.token_id IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'audit log is append-only');
END;
