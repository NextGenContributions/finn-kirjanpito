-- P1.9 year archives. Each row records one generated offline archive of a
-- financial year: the ZIP stored under DATA_DIR/archives, its byte hash and
-- the independently stored content checksum (manifest archive_checksum).
-- Rows are never deleted: deleting an archive removes the stored ZIP and
-- keeps the record with who, when and why.
CREATE TABLE year_archives (
    id INTEGER PRIMARY KEY,
    fy_year INTEGER NOT NULL CHECK(fy_year BETWEEN 1990 AND 2200),
    start_date TEXT NOT NULL,
    end_date TEXT NOT NULL,
    format_version INTEGER NOT NULL CHECK(format_version >= 1),
    filename TEXT NOT NULL CHECK(trim(filename) <> ''),
    -- Relative to DATA_DIR/archives.
    path TEXT NOT NULL UNIQUE CHECK(trim(path) <> ''),
    size_bytes INTEGER NOT NULL CHECK(size_bytes > 0),
    -- SHA-256 of the ZIP bytes as stored.
    sha256 TEXT NOT NULL CHECK(length(sha256) = 64),
    -- SHA-256 of the SHA256SUMS member: the reproducible content checksum.
    archive_checksum TEXT NOT NULL CHECK(length(archive_checksum) = 64),
    counts_json TEXT NOT NULL,
    warnings_json TEXT NOT NULL DEFAULT '[]',
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    deleted_at TEXT,
    deleted_by INTEGER REFERENCES users(id),
    delete_reason TEXT NOT NULL DEFAULT '',
    CHECK(start_date <= end_date),
    CHECK(deleted_at IS NULL OR trim(delete_reason) <> '')
);

CREATE INDEX year_archives_year ON year_archives(fy_year, id);

CREATE TRIGGER year_archives_no_delete BEFORE DELETE ON year_archives
BEGIN
    SELECT RAISE(ABORT, 'year archive records are kept; use soft delete');
END;

CREATE TRIGGER year_archives_immutable BEFORE UPDATE ON year_archives
WHEN OLD.deleted_at IS NOT NULL
  OR NEW.fy_year IS NOT OLD.fy_year OR NEW.start_date IS NOT OLD.start_date OR NEW.end_date IS NOT OLD.end_date
  OR NEW.format_version IS NOT OLD.format_version OR NEW.filename IS NOT OLD.filename OR NEW.path IS NOT OLD.path
  OR NEW.size_bytes IS NOT OLD.size_bytes OR NEW.sha256 IS NOT OLD.sha256 OR NEW.archive_checksum IS NOT OLD.archive_checksum
  OR NEW.counts_json IS NOT OLD.counts_json OR NEW.warnings_json IS NOT OLD.warnings_json
  OR NEW.created_by IS NOT OLD.created_by OR NEW.created_at IS NOT OLD.created_at
BEGIN
    SELECT RAISE(ABORT, 'year archive records are immutable except for one soft delete');
END;
