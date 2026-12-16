package db

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestOpenAndMigrateIdempotent(t *testing.T) {
	dir := t.TempDir()
	sqlDB, err := Open(dir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer sqlDB.Close()

	// Running Migrate again must be a no-op and succeed.
	if migErr := Migrate(sqlDB); migErr != nil {
		t.Fatalf("second Migrate failed: %v", migErr)
	}

	var migCount int
	if scanErr := sqlDB.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&migCount); scanErr != nil {
		t.Fatalf("count migrations: %v", scanErr)
	}
	if migCount != 13 {
		t.Fatalf("schema_migrations count = %d, want 13", migCount)
	}

	var accCount int
	if scanErr := sqlDB.QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&accCount); scanErr != nil {
		t.Fatalf("count accounts: %v", scanErr)
	}
	if accCount < 30 {
		t.Fatalf("seeded accounts count = %d, want >= 30", accCount)
	}

	// Reopen same file path.
	_ = sqlDB.Close()
	sqlDB2, err := OpenPath(filepath.Join(dir, "finn-kirjanpito.db"))
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer sqlDB2.Close()
}

func databaseBeforeMigration(t *testing.T, before string) *sql.DB {
	t.Helper()
	sqlDB, openErr := sql.Open("sqlite", ":memory:")
	if openErr != nil {
		t.Fatal(openErr)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.Exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") && entry.Name() < before {
			versions = append(versions, entry.Name())
		}
	}
	sort.Strings(versions)
	for _, version := range versions {
		raw, err := fs.ReadFile(migrationsFS, "migrations/"+version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sqlDB.Exec(string(raw)); err != nil {
			t.Fatalf("apply %s: %v", version, err)
		}
		if _, err := sqlDB.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, time.Now().UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	return sqlDB
}

func TestCalendarMigrationPreservesLegacyDatesAndHistory(t *testing.T) {
	database := databaseBeforeMigration(t, "0012_company_calendar.sql")
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,vat_start_date,created_at)
		VALUES (1,'Existing Oy','1234567-8',1,'quarterly',1,'2025-08-15','2024-01-01');
		INSERT INTO deadlines (kind,period,due_date,status,done_at) VALUES ('vat','2025-Q3','2025-11-12','done','2025-11-01')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var book, start, end, done string
	if err := database.QueryRow(`SELECT book_start_date,vat_start_date,vat_end_date,done_at
		FROM company CROSS JOIN deadlines WHERE kind='vat' AND status='done'`).Scan(&book, &start, &end, &done); err != nil {
		t.Fatal(err)
	}
	if book != "" || start != "2025-08-15" || end != "" || done != "2025-11-01" {
		t.Fatalf("changed legacy history: %q %q %q %q", book, start, end, done)
	}
}

func TestChatUXV13MigrationBackfillAndCleanup(t *testing.T) {
	sqlDB := databaseBeforeMigration(t, "0010_chat_ux_v13.sql")
	if _, err := sqlDB.Exec(`INSERT INTO users (id,email,name,password_hash,role,created_at)
		VALUES (1,'migration@example.test','Migration','x','admin','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO agent_conversations (id,user_id,title,created_at,updated_at)
		VALUES ('empty',1,'New conversation','now','now'), ('legacy',1,'Q1 VAT review','now','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO agent_messages (conversation_id,role,content,tool_calls_json,created_at)
		VALUES ('legacy','user','[User confirmed and executed test: {}]','[]','now'),
		       ('legacy','assistant','','[]','now'),
		       ('legacy','assistant','Existing answer','','now')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(sqlDB); err != nil {
		t.Fatal(err)
	}
	var emptyCount, manual, auto, internal, orphanCount int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM agent_conversations WHERE id='empty'`).Scan(&emptyCount); err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.QueryRow(`SELECT title_manual, title_auto_generated FROM agent_conversations WHERE id='legacy'`).Scan(&manual, &auto); err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.QueryRow(`SELECT is_internal FROM agent_messages WHERE content LIKE '[User confirmed and executed %]'`).Scan(&internal); err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM agent_messages WHERE role='assistant' AND TRIM(content)=''`).Scan(&orphanCount); err != nil {
		t.Fatal(err)
	}
	if emptyCount != 0 || manual != 1 || auto != 1 || internal != 1 || orphanCount != 0 {
		t.Fatalf("v1.3 migration result: empty=%d manual=%d auto=%d internal=%d orphans=%d",
			emptyCount, manual, auto, internal, orphanCount)
	}
}

func TestForeignKeysAndPostingsConstraints(t *testing.T) {
	sqlDB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer sqlDB.Close()

	var fk int
	if err := sqlDB.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("pragma foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fk)
	}

	// Insert a journal entry to test postings constraints & immutability.
	if _, err := sqlDB.Exec(
		`INSERT INTO journal_entries (number, date, period, description, created_at) VALUES (1, '2026-01-15', '2026-01', 'Test entry', '2026-01-15T10:00:00Z')`,
	); err != nil {
		t.Fatalf("insert journal entry: %v", err)
	}

	var entryID, accBank, accSales int64
	if err := sqlDB.QueryRow(`SELECT id FROM journal_entries WHERE number = 1`).Scan(&entryID); err != nil {
		t.Fatalf("select entry id: %v", err)
	}
	if err := sqlDB.QueryRow(`SELECT id FROM accounts WHERE code = '1910'`).Scan(&accBank); err != nil {
		t.Fatalf("select 1910: %v", err)
	}
	if err := sqlDB.QueryRow(`SELECT id FROM accounts WHERE code = '4000'`).Scan(&accSales); err != nil {
		t.Fatalf("select 4000: %v", err)
	}

	// Both zero must fail.
	if _, err := sqlDB.Exec(
		`INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents) VALUES (?, ?, 0, 0)`,
		entryID, accBank,
	); err == nil {
		t.Fatal("expected postings check constraint to reject debit=0, credit=0")
	}

	// Both positive must fail.
	if _, err := sqlDB.Exec(
		`INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents) VALUES (?, ?, 100, 100)`,
		entryID, accBank,
	); err == nil {
		t.Fatal("expected postings check constraint to reject debit>0, credit>0")
	}

	// Foreign key violation must fail.
	if _, err := sqlDB.Exec(
		`INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents) VALUES (99999, ?, 100, 0)`,
		accBank,
	); err == nil {
		t.Fatal("expected foreign key violation for nonexistent entry_id")
	}

	// Valid postings succeed.
	if _, err := sqlDB.Exec(
		`INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents) VALUES (?, ?, 1000, 0)`,
		entryID, accBank,
	); err != nil {
		t.Fatalf("insert valid debit posting: %v", err)
	}
	if _, err := sqlDB.Exec(
		`INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents) VALUES (?, ?, 0, 1000)`,
		entryID, accSales,
	); err != nil {
		t.Fatalf("insert valid credit posting: %v", err)
	}

	// Immutability triggers on postings.
	if _, err := sqlDB.Exec(`UPDATE postings SET debit_cents = 2000 WHERE entry_id = ?`, entryID); err == nil {
		t.Fatal("expected postings UPDATE trigger to abort")
	}
	if _, err := sqlDB.Exec(`DELETE FROM postings WHERE entry_id = ?`, entryID); err == nil {
		t.Fatal("expected postings DELETE trigger to abort")
	}

	// Immutability triggers on journal_entries.
	if _, err := sqlDB.Exec(`DELETE FROM journal_entries WHERE id = ?`, entryID); err == nil {
		t.Fatal("expected journal_entries DELETE trigger to abort")
	}
	if _, err := sqlDB.Exec(`UPDATE journal_entries SET description = 'Tampered' WHERE id = ?`, entryID); err == nil {
		t.Fatal("expected journal_entries UPDATE trigger to reject description edit")
	}

	// Allowed update: setting locked = 1.
	if _, err := sqlDB.Exec(`UPDATE journal_entries SET locked = 1 WHERE id = ?`, entryID); err != nil {
		t.Fatalf("expected setting locked=1 to succeed: %v", err)
	}
}
