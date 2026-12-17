package db

import (
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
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
	if migCount != 34 {
		t.Fatalf("schema_migrations count = %d, want 34", migCount)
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

func TestP17MigrationKeepsExistingPrepaidTaxAccount(t *testing.T) {
	database := databaseBeforeMigration(t, "0027_income_tax.sql")
	if _, err := database.Exec(`INSERT INTO accounts (code,name_fi,name_en,type,pma_group,role)
		VALUES ('1765','Oma verosaaminen','Existing tax receivable','asset','receivables','asset')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var name string
	var postings int
	if err := database.QueryRow(`SELECT name_en,(SELECT COUNT(*) FROM income_tax_postings) FROM accounts WHERE code='1765'`).Scan(&name, &postings); err != nil ||
		name != "Existing tax receivable" || postings != 0 {
		t.Fatalf("migration rewrote the account or invented workpapers: %q %d %v", name, postings, err)
	}
}

func TestP16MigrationPreservesBookedLegacyDepreciation(t *testing.T) {
	database := databaseBeforeMigration(t, "0026_accruals_fixed_assets.sql")
	if _, err := database.Exec(`INSERT INTO accounts (code,name_fi,name_en,type,pma_group,role)
		VALUES ('1980','Oma tili','Existing account','asset','receivables','asset');
		INSERT INTO journal_entries (id,number,date,period,description,source_type,source_id,created_at)
		VALUES (22,1,'2025-12-31','2025-12','Legacy depreciation','depreciation',31,'2025-12-31');
		INSERT INTO postings (entry_id,account_id,debit_cents,credit_cents)
		VALUES (22,(SELECT id FROM accounts WHERE code='1250'),0,999),(22,(SELECT id FROM accounts WHERE code='8000'),999,0);
		INSERT INTO assets (id,name,acquired_date,cost_cents,useful_life_years,account_id,depreciation_account_id,created_at)
		VALUES (31,'Legacy','2025-01-01',5000,5,(SELECT id FROM accounts WHERE code='1250'),
		(SELECT id FROM accounts WHERE code='8000'),'2025-01-01');
		INSERT INTO asset_depreciations (asset_id,fy_year,journal_entry_id,amount_cents) VALUES (31,2025,22,999);
		INSERT INTO audit_log (at,action,entity,entity_id,detail) VALUES ('2025-12-31','legacy','assets',31,'preserve me');
		INSERT INTO period_lock_reasons (period,reason,locked_at) VALUES ('2025-12','manual','2026-01-02');`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var name, lock, detail string
	var amount, credit, batches int64
	var contra sql.NullInt64
	err := database.QueryRow(`SELECT d.amount_cents,d.credit_account_id,
		(SELECT credit_cents FROM postings p JOIN accounts a ON a.id=p.account_id WHERE a.code='1250' AND p.entry_id=22),
		(SELECT name_en FROM accounts WHERE code='1980'),(SELECT reason FROM period_lock_reasons WHERE period='2025-12'),
		(SELECT detail FROM audit_log WHERE action='legacy'),(SELECT COUNT(*) FROM asset_depreciation_batches)
		FROM asset_depreciations d WHERE asset_id=31 AND fy_year=2025 AND journal_entry_id=22`).
		Scan(&amount, &contra, &credit, &name, &lock, &detail, &batches)
	if err != nil || contra.Valid || amount != 999 || credit != 999 || name != "Existing account" ||
		lock != "manual" || detail != "preserve me" || batches != 0 {
		t.Fatalf("migration rewrote history: amount=%d contra=%v credit=%d name=%q lock=%q audit=%q batches=%d: %v",
			amount, contra, credit, name, lock, detail, batches, err)
	}
}

func TestStatementMigrationPreservesLegacyImports(t *testing.T) {
	database := databaseBeforeMigration(t, "0024_bank_statements.sql")
	if _, err := database.Exec(`INSERT INTO bank_imports (id,filename,row_count,statement_closing_cents,imported_at)
		VALUES (1,'legacy.csv',1,12345,'2025-12-31');
		INSERT INTO bank_transactions (import_id,date,amount_cents,description,reference,imported_at)
		VALUES (1,'2025-12-31',345,'Legacy payment','1234561','2025-12-31');
		INSERT INTO audit_log (at,action,entity,entity_id,detail)
		VALUES ('2025-12-31','bank_csv_imported','bank_imports',1,'legacy import')`); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "before-statements.db")
	if err := BackupSnapshot(t.Context(), database, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrity(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var closing, amount int64
	var fabricated bool
	var ref, audit string
	if err := database.QueryRow(`SELECT i.statement_closing_cents,
		(i.sha256 IS NOT NULL OR i.file_path IS NOT NULL OR i.period_end != '' OR i.opening_cents IS NOT NULL),
		t.amount_cents,t.reference,a.detail FROM bank_imports i JOIN bank_transactions t ON t.import_id=i.id
		JOIN audit_log a ON a.entity='bank_imports' AND a.entity_id=i.id WHERE i.id=1 AND t.deleted_at IS NULL`).
		Scan(&closing, &fabricated, &amount, &ref, &audit); err != nil || closing != 12345 || fabricated ||
		amount != 345 || ref != "1234561" || audit != "legacy import" {
		t.Fatalf("legacy data changed: %d %v %d %q %q: %v", closing, fabricated, amount, ref, audit, err)
	}
}

func TestPaymentReferenceMigrationPreservesIssuedInvoices(t *testing.T) {
	database := databaseBeforeMigration(t, "0023_payment_references.sql")
	if _, err := database.Exec(`INSERT INTO company (id, name, business_id, vat_period, iban, created_at)
		VALUES (1, 'Existing Oy', '1234567-1', 'monthly', 'FI2112345600000785', '2025-01-01');
		INSERT INTO sales_invoices (id, number, date, due_date, status, total_gross_cents, created_at)
		VALUES (1, '2025-0001', '2025-12-05', '2025-12-19', 'sent', 100, '2025-12-05')`); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "backup.db")
	if err := BackupSnapshot(t.Context(), database, copyPath); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrity(t.Context(), copyPath); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenPath(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var due string
	var gross int64
	var terms sql.NullInt64
	var refs int
	if err = upgraded.QueryRow(`SELECT due_date, total_gross_cents, payment_terms_days,
		(SELECT COUNT(*) FROM sales_payment_references) FROM sales_invoices WHERE id = 1`).Scan(&due, &gross, &terms, &refs); err != nil ||
		due != "2025-12-19" || gross != 100 || terms.Valid || refs != 0 {
		t.Fatalf("migrated legacy invoice: due %q, gross %d, terms %+v, refs %d, err %v", due, gross, terms, refs, err)
	}
}

func TestAccountDefaultsMigrationKeepsHistoricalReports(t *testing.T) {
	database := databaseBeforeMigration(t, "0022_account_product_defaults.sql")
	if _, err := database.Exec(`
		INSERT INTO accounts (code, name_fi, name_en, type, pma_group) VALUES
		 ('4710','Vanha myynti','Old sales','income',''),
		 ('5800','Vanhat ostot','Old purchases','expense',''),
		 ('1299','Kalusto','Equipment','asset',''),
		 ('4988','Palvelu','Services','income','turnover');
		INSERT INTO journal_entries (id, number, date, period, description, source_type, created_at)
		VALUES (1,1,'2025-01-31','2025-01','Legacy journal','manual','2025-01-31');
		INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents)
		SELECT 1,id,CASE code WHEN '5800' THEN 3000 WHEN '1299' THEN 2000 WHEN '1910' THEN 9000 ELSE 0 END,
			CASE code WHEN '4710' THEN 10000 WHEN '4988' THEN 4000 ELSE 0 END
		FROM accounts WHERE code IN ('4710','5800','1299','1910','4988');`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "before-0022.db")
	if err := BackupSnapshot(ctx, database, path); err != nil {
		t.Fatal(err)
	}
	if err := VerifyIntegrity(ctx, path); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	pl, err := reports.PMAIncomeStatement(ctx, database, "2025-01-01", "2025-12-31")
	if err != nil || pl.TurnoverCents != 14000 || pl.MaterialsCents != 3000 || pl.NetProfitCents != 11000 {
		t.Fatalf("income statement changed after remapping: %+v, %v", pl, err)
	}
	bs, err := reports.PMABalanceSheet(ctx, database, "2025-12-31")
	if err != nil || !bs.Balanced || bs.TotalAssetsCents != 11000 || bs.AssetLines[2].AmountCents != 2000 ||
		bs.CurrentPeriodProfitCents != 11000 {
		t.Fatalf("balance sheet changed after remapping: %+v, %v", bs, err)
	}
	monthly, err := reports.MonthlyPL(ctx, database, 2025, 1)
	if err != nil || monthly.NetProfits[0] != 11000 || monthly.TotalNet != 11000 {
		t.Fatalf("monthly report changed after remapping: %+v, %v", monthly, err)
	}
	for code, want := range map[string]ledger.AccountRole{"4710": ledger.RoleSales, "1299": ledger.RoleFixed, "1918": ledger.RoleVATInput, "2960": ledger.RoleVATOutput} {
		a, err := ledger.GetAccountByCode(ctx, database, code)
		if err != nil || a.Role != want {
			t.Fatalf("account %s role = %q, want %q (%v)", code, a.Role, want, err)
		}
	}
}

func TestCashGroupCorrectionPreservesBankAndCashAccounts(t *testing.T) {
	database := databaseBeforeMigration(t, "0022_account_product_defaults.sql")
	if _, err := database.Exec(`
		INSERT INTO accounts (code,name_fi,name_en,type,is_bank) VALUES
			('1980','Siirtosaamiset','Custom prepayments','asset',0),
			('1992','Talletus','Refundable deposit','asset',0),
			('1993','Pankki','Custom bank','asset',1),
			('1901','Kassa','Petty cash','asset',0),
			('1919','Kassa','Bank-range cash','asset',0)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		code, group string
		role        ledger.AccountRole
	}{
		{"1980", "receivables", ledger.RoleAsset}, {"1992", "receivables", ledger.RoleAsset},
		{"1993", "cash", ledger.RoleBank}, {"1901", "cash", ledger.RoleAsset}, {"1919", "cash", ledger.RoleAsset},
	} {
		a, err := ledger.GetAccountByCode(t.Context(), database, tc.code)
		if err != nil || a.PMAGroup != tc.group || a.Role != tc.role {
			t.Errorf("%s: group=%q role=%q (%v)", tc.code, a.PMAGroup, a.Role, err)
		}
		if tc.role == ledger.RoleAsset && tc.group == "receivables" {
			if err := ledger.CheckCostAccount(a); err != nil {
				t.Errorf("%s is unusable as a purchase account: %v", tc.code, err)
			}
		}
	}
}

func TestPopulatedV150UpgradeAccountingWorkflows(t *testing.T) {
	for _, registered := range []bool{false, true} {
		name := "not registered"
		sales, treatment, vatNumber, rate, output := "4020", "exempt", "", 0, int64(0)
		if registered {
			name, sales, treatment, vatNumber, rate, output = "VAT registered", "4000", "domestic", "FI23456780", 2550, 25_500
		}
		t.Run(name, func(t *testing.T) {
			// This boundary includes both 0011 migrations in the v1.5.0 tag.
			database := databaseBeforeMigration(t, "0012_company_calendar.sql")
			ctx := t.Context()
			const net int64 = 100_000
			for _, step := range []struct {
				sql  string
				args []any
			}{
				{`PRAGMA foreign_keys=ON`, nil},
				{`INSERT INTO users (id,email,name,password_hash,role,created_at)
					VALUES (1,'legacy@example.test','Legacy administrator','fixture','admin','2025-01-01')`, nil},
				{`INSERT INTO company (id,name,business_id,vat_number,vat_registered,vat_period,fy_start_month,address,created_at)
					VALUES (1,'Legacy Oy','2345678-0',?,?,'monthly',1,'Company street 2','2025-01-01')`, []any{vatNumber, registered}},
				{`INSERT INTO contacts (id,type,name,address,created_at)
					VALUES (1,'customer','Legacy Buyer','Customer street 1','2025-03-01')`, nil},
				{`INSERT INTO accounts (code,name_fi,name_en,type) VALUES ('1980','Siirtosaamiset','Legacy prepayments','asset')`, nil},
				{`INSERT INTO journal_entries (id,number,date,period,description,source_type,source_id,created_by,created_at)
					VALUES (1,1,'2025-12-10','2025-12','Invoice 2025-0001','sales_invoice',1,1,'2025-12-10'),
					       (2,2,'2025-12-01','2025-12','Annual hosting paid upfront','manual',NULL,1,'2025-12-01')`, nil},
				{`INSERT INTO postings (entry_id,account_id,debit_cents,credit_cents)
					SELECT 1,id,CASE WHEN code='1700' THEN ?1 ELSE 0 END,
						CASE WHEN code=?2 THEN ?3 WHEN code='2960' THEN ?4 ELSE 0 END
					FROM accounts WHERE code IN ('1700',?2) OR (code='2960' AND ?4 > 0)`, []any{net + output, sales, net, output}},
				{`INSERT INTO postings (entry_id,account_id,debit_cents,credit_cents)
					SELECT 2,id,CASE WHEN code='6100' THEN 12000 ELSE 0 END,CASE WHEN code='1910' THEN 12000 ELSE 0 END
					FROM accounts WHERE code IN ('6100','1910')`, nil},
				{`INSERT INTO sales_invoices (id,number,contact_id,customer_name,date,due_date,status,vat_treatment,total_net_cents,total_vat_cents,total_gross_cents,journal_entry_id,created_at)
					VALUES (1,'2025-0001',1,'Legacy Buyer','2025-12-10','2025-12-24','sent',?1,?2,?3,?2+?3,1,'2025-12-10')`, []any{treatment, net, output}},
				{`INSERT INTO sales_invoice_lines (invoice_id,description,qty_milli,unit_price_cents,vat_rate_bp,net_cents,vat_cents,gross_cents)
					VALUES (1,'Consulting',1000,?1,?2,?1,?3,?1+?3)`, []any{net, rate, output}},
			} {
				if _, err := database.ExecContext(ctx, step.sql, step.args...); err != nil {
					t.Fatal(err)
				}
			}
			if err := Migrate(database); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
			if registered {
				r, err := vat.ComputeReturn(ctx, database, vat.Period{Code: "2025-12"}, now)
				if err != nil || r.LegacyDocuments != 1 || r.TotalOutputVATCents != output || r.NetPayableCents != output {
					t.Fatalf("migrated VAT return: %+v (%v)", r, err)
				}
			}
			admin := int64(1)
			note, err := invoicing.IssueCreditNote(ctx, database, 1, invoicing.CreditNoteInput{Date: "2026-01-10", Reason: "Cancelled order"}, &admin)
			if err != nil || !note.LegacyReversal || note.TotalGrossCents != -(net+output) {
				t.Fatalf("credit after upgrade: %+v (%v)", note.CreditNote, err)
			}
			doc, err := invoicing.GetIssuedDocument(ctx, database, invoicing.DocTypeSalesCreditNote, note.ID)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := doc.Snapshot()
			if err != nil || snapshot.SellerVATLiable != registered {
				t.Fatalf("credit document VAT state = %v (%v)", snapshot.SellerVATLiable, err)
			}
			var source int64
			if scanErr := database.QueryRow(`SELECT p.id FROM postings p JOIN accounts a ON a.id=p.account_id
				WHERE p.entry_id=2 AND a.code='6100'`).Scan(&source); scanErr != nil {
				t.Fatal(scanErr)
			}
			schedule, err := ledger.CreateAccrual(ctx, database, ledger.AccrualInput{
				SourceKind: ledger.SourceManual, SourceLine: source, Template: ledger.PrepaidExpense,
				StartDate: "2025-12-01", EndDate: "2026-02-28",
			}, &admin)
			if err != nil {
				t.Fatal(err)
			}
			if run, runErr := ledger.RunAccrual(ctx, database, schedule, "2025-12-31", &admin); runErr != nil || len(run.Posted) != 1 {
				t.Fatalf("post first period: %+v (%v)", run, runErr)
			}
			if _, closeErr := reports.PostYearEndClosing(ctx, database, 2025, &admin); closeErr != nil {
				t.Fatal(closeErr)
			}
			rd, err := reports.GetReadiness(ctx, database, 2025, now)
			if err != nil || !rd.Gate(reports.GateClosing).Passed || !rd.Gate(reports.GateBalanceSpec).Passed {
				t.Fatalf("closing and balance specification: %+v / %+v (%v)", rd.Gate(reports.GateClosing), rd.Gate(reports.GateBalanceSpec), err)
			}
			bs, err := reports.PMABalanceSheet(ctx, database, "2025-12-31")
			pl, plErr := reports.PMAIncomeStatement(ctx, database, "2025-01-01", "2025-12-31")
			if err != nil || plErr != nil || !bs.Balanced || pl.NetProfitCents <= 0 || bs.CurrentPeriodProfitCents != pl.NetProfitCents {
				t.Fatalf("migrated books do not tie: BS profit=%d P&L profit=%d (%v / %v)", bs.CurrentPeriodProfitCents, pl.NetProfitCents, err, plErr)
			}
		})
	}
}

func TestEUSalesMigrationDoesNotInventFilingHistory(t *testing.T) {
	database := databaseBeforeMigration(t, "0019_eu_sales_list.sql")
	if _, err := database.Exec(`INSERT INTO deadlines (kind, period, due_date, status, done_at)
		VALUES ('eu_sales', '2026-05', '2026-06-22', 'done', '2026-06-18')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var doneAt string
	var revisions, evidence int
	if err := database.QueryRow(`SELECT done_at, (SELECT COUNT(*) FROM eu_sales_list_revisions),
		(SELECT COUNT(*) FROM eu_sales_list_evidence)
		FROM deadlines WHERE kind = 'eu_sales' AND period = '2026-05' AND status = 'done'`).
		Scan(&doneAt, &revisions, &evidence); err != nil || doneAt != "2026-06-18" || revisions != 0 || evidence != 0 {
		t.Fatalf("legacy deadline %q; %d revisions, %d evidence records; %v", doneAt, revisions, evidence, err)
	}
}

func TestTaxFactsMigrationPreservesPostedAmountsWithoutBackfill(t *testing.T) {
	database := databaseBeforeMigration(t, "0013_tax_facts.sql")
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
		VALUES (1,'Existing Oy','1234567-8',1,'monthly',1,'2024-01-01');
		INSERT INTO sales_invoices (id,date,due_date,status,total_net_cents,total_vat_cents,total_gross_cents,created_at)
		VALUES (1,'2025-12-05','2025-12-19','paid',10000,1400,11400,'2025-12-05');
		INSERT INTO sales_invoice_lines (invoice_id,description,qty_milli,unit_price_cents,vat_rate_bp,net_cents,vat_cents,gross_cents)
		VALUES (1,'Food',1000,10000,1400,10000,1400,11400);
		INSERT INTO purchase_invoices (id,supplier_name,date,due_date,vat_treatment,status,total_net_cents,total_vat_cents,total_gross_cents,created_at)
		VALUES (1,'Supplier','2025-12-06','2025-12-20','domestic','unpaid',2000,510,2510,'2025-12-06');
		INSERT INTO purchase_invoice_lines (invoice_id,description,account_id,qty_milli,unit_price_cents,vat_rate_bp,net_cents,vat_cents,gross_cents)
		VALUES (1,'Work',(SELECT id FROM accounts WHERE code='6100'),1000,2000,2550,2000,510,2510)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := database.QueryRow(`SELECT COUNT(*) FROM tax_events`).Scan(&events); err != nil || events != 0 {
		t.Fatalf("unexpected backfill: %d events, %v", events, err)
	}
	s, err := vat.ComputeReturn(t.Context(), database, vat.Period{Code: "2025-12"}, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || s.LegacyDocuments != 2 || s.TotalOutputVATCents != 1400 || s.TotalInputVATCents != 510 || s.NetPayableCents != 890 {
		t.Fatalf("migrated return: %+v, %v", s, err)
	}
}

func TestIssuanceMigrationBackfillsWithoutInventingSnapshots(t *testing.T) {
	database := databaseBeforeMigration(t, "0015_issuance_credits.sql")
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
		VALUES (1,'Existing Oy','1234567-1',1,'monthly',1,'2024-01-01');
		INSERT INTO sales_invoices (id,number,date,due_date,status,total_net_cents,total_vat_cents,total_gross_cents,created_at) VALUES
			(1,NULL,'2025-12-05','2025-12-19','draft',100,0,100,'2025-12-05'),
			(2,'2025-0001','2025-12-05','2025-12-19','sent',100,0,100,'2025-12-05'),
			(3,'2025-0002','2025-12-06','2025-12-20','credited',100,0,100,'2025-12-06');
		INSERT INTO sales_invoice_lines (invoice_id,description,qty_milli,unit_price_cents,vat_rate_bp,net_cents,vat_cents,gross_cents) VALUES
			(1,'Draft',1000,100,0,100,0,100),(2,'Sent',1000,100,0,100,0,100);
		INSERT INTO audit_log (at,action,entity,entity_id,detail) VALUES ('2025-12-05T10:00:00Z','sales_invoice_finalised','sales_invoices',2,'2025-0001')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Query(`SELECT id, COALESCE(issued_at, ''), credit_status, supply_date FROM sales_invoices ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id int
		var issued, credit, supply string
		if scanErr := rows.Scan(&id, &issued, &credit, &supply); scanErr != nil {
			t.Fatal(scanErr)
		}
		got = append(got, fmt.Sprintf("%d|%s|%s|%s", id, issued, credit, supply))
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"1||none|", "2|2025-12-05T10:00:00Z|none|", "3||full|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("backfill = %v, want %v", got, want)
	}
	var docs int
	if err = database.QueryRow(`SELECT COUNT(*) FROM issued_documents`).Scan(&docs); err != nil || docs != 0 {
		t.Fatalf("legacy invoices got invented snapshots: %d %v", docs, err)
	}
	// Issued rows are immutable apart from lifecycle and credit status; drafts stay editable.
	for _, stmt := range []string{
		`UPDATE sales_invoices SET customer_name = 'Changed' WHERE id = 2`,
		`UPDATE sales_invoices SET status = 'draft' WHERE id = 2`,
		`UPDATE sales_invoice_lines SET description = 'Changed' WHERE invoice_id = 2`,
		`INSERT INTO sales_invoice_lines (invoice_id,description,qty_milli,unit_price_cents,vat_rate_bp,net_cents,vat_cents,gross_cents) VALUES (2,'Extra',1000,1,0,1,0,1)`,
		`DELETE FROM sales_invoices WHERE id = 3`,
	} {
		if _, execErr := database.Exec(stmt); execErr == nil || !strings.Contains(execErr.Error(), "immutable") {
			t.Errorf("%s: %v", stmt, execErr)
		}
	}
	for _, stmt := range []string{
		`UPDATE sales_invoices SET status = 'paid' WHERE id = 2`,
		`UPDATE sales_invoices SET credit_status = 'partial' WHERE id = 2`,
		`UPDATE sales_invoices SET customer_name = 'Changed' WHERE id = 1`,
		`UPDATE sales_invoice_lines SET description = 'Changed' WHERE invoice_id = 1`,
	} {
		if _, execErr := database.Exec(stmt); execErr != nil {
			t.Errorf("%s: %v", stmt, execErr)
		}
	}
}

func TestLegacyNonVATCompanyCanIssueCreditAfterUpgrade(t *testing.T) {
	database := databaseBeforeMigration(t, "0012_company_calendar.sql")
	if _, err := database.Exec(`
		INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
			VALUES (1,'Legacy Oy','2345678-0',0,'monthly',1,'2025-01-01');
		INSERT INTO journal_entries (id,number,date,period,description,source_type,source_id,created_at)
			VALUES (1,1,'2025-12-10','2025-12','Invoice 2025-0001','sales_invoice',1,'2025-12-10');
		INSERT INTO postings (entry_id,account_id,debit_cents,credit_cents)
			SELECT 1,id,CASE WHEN code='1700' THEN 50000 ELSE 0 END,CASE WHEN code='4020' THEN 50000 ELSE 0 END
			FROM accounts WHERE code IN ('1700','4020');
		INSERT INTO sales_invoices (id,number,customer_name,date,due_date,status,total_net_cents,total_gross_cents,journal_entry_id,created_at)
			VALUES (1,'2025-0001','No address on file','2025-12-10','2025-12-24','sent',50000,50000,1,'2025-12-10');
		INSERT INTO sales_invoice_lines (invoice_id,description,qty_milli,unit_price_cents,vat_rate_bp,net_cents,vat_cents,gross_cents)
			VALUES (1,'Services',1000,50000,0,50000,0,50000)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	note, err := invoicing.IssueCreditNote(ctx, database, 1, invoicing.CreditNoteInput{Date: "2026-01-10", Reason: "Cancelled order"}, nil)
	if err != nil || !note.LegacyReversal || note.TotalGrossCents != -50_000 {
		t.Fatalf("legacy credit = %+v (%v)", note.CreditNote, err)
	}
	doc, err := invoicing.GetIssuedDocument(ctx, database, invoicing.DocTypeSalesCreditNote, note.ID)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := doc.Snapshot()
	if err != nil || snap.SellerVATLiable || snap.VATScopeReason != "not_registered" || snap.Buyer.Address != "" {
		t.Fatalf("legacy credit snapshot has unexpected VAT/address details: %+v (%v)", snap, err)
	}
}

func TestPurchaseEvidenceMigrationPreservesLegacyLinks(t *testing.T) {
	database := databaseBeforeMigration(t, "0016_purchase_evidence.sql")
	if _, err := database.Exec(`INSERT INTO vouchers(id,filename,mime,sha256,size,path,uploaded_at) VALUES
		(1,'receipt.pdf','application/pdf','same',12,'2024/same.pdf','2024-01-01'),
		(2,'copy.pdf','application/pdf','same',12,'2025/same.pdf','2025-01-01');
		INSERT INTO purchase_invoices (id,supplier_name,date,due_date,vat_treatment,status,total_net_cents,total_vat_cents,total_gross_cents,created_at,voucher_id)
		VALUES (1,'Supplier','2025-01-01','2025-01-10','domestic','paid',1000,255,1255,'2025-01-01',2)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var vouchers, verified, link, gross int
	if err := database.QueryRow(`SELECT (SELECT COUNT(*) FROM vouchers),(SELECT COUNT(*) FROM purchase_documents),voucher_id,total_gross_cents FROM purchase_invoices WHERE id=1`).Scan(&vouchers, &verified, &link, &gross); err != nil || vouchers != 2 || verified != 0 || link != 2 || gross != 1255 {
		t.Fatalf("vouchers=%d documents=%d link=%d gross=%d %v", vouchers, verified, link, gross, err)
	}
}

func TestVATFilingMigrationLinksLegacyRevisionsWithTheirReopenReason(t *testing.T) {
	database := databaseBeforeMigration(t, "0018_vat_filing_lifecycle.sql")
	snapshot := func(id, revision int, payable int64, at string) string {
		return fmt.Sprintf(`INSERT INTO vat_return_snapshots (id, period, revision, period_kind, period_start, period_end, calc_start, calc_end,
			due_date, rule_version, input_digest, is_nil, output_vat_cents, deductible_vat_cents, net_payable_cents, ledger_output_cents,
			ledger_input_cents, event_count, legacy_document_count, boxes_json, events_json, reconciliation_json, confirmed_at)
			VALUES (%d, '2026-01', %d, 'monthly', '2026-01-01', '2026-01-31', '2026-01-01', '2026-01-31', '2026-03-12', 'r', '%s', 0,
			%d, 0, %d, %d, 0, 1, 0, '[]', '[]', '{}', '%s');`, id, revision, strings.Repeat("a", 64), payable, payable, payable, at)
	}
	if _, err := database.Exec(snapshot(1, 1, 2550, "2026-02-10T00:00:00Z") +
		`INSERT INTO audit_log (at, action, entity, detail) VALUES ('2026-02-20T00:00:00Z', 'vat_period_reopened', 'period_lock_reasons', '2026-01 — Missed invoice');` +
		snapshot(2, 2, 3570, "2026-02-21T00:00:00Z") +
		`INSERT INTO audit_log (at, action, entity, detail) VALUES ('2026-03-01T00:00:00Z', 'vat_period_reopened', 'period_lock_reasons', '2026-01 — Later reopen');`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	var prev, legacy int
	var reason, delta string
	var payable int64
	if err := database.QueryRow(`SELECT previous_snapshot_id, reason, delta_json, delta_payable_cents, legacy FROM vat_return_corrections WHERE snapshot_id = 2`).
		Scan(&prev, &reason, &delta, &payable, &legacy); err != nil || prev != 1 || reason != "Missed invoice" || delta != "" || payable != 1020 || legacy != 1 {
		t.Fatalf("legacy correction = %d %q %q %d %d, %v", prev, reason, delta, payable, legacy, err)
	}
	for _, stmt := range []string{`UPDATE vat_return_corrections SET reason = 'x'`, `DELETE FROM vat_return_corrections`,
		`INSERT INTO vat_return_submissions (snapshot_id, period, channel, submitted_at, vero_reference, recorded_at) VALUES (2, '2026-01', 'omavero', '2026-02-10', '', 'now')`,
		`INSERT INTO vat_return_submissions (snapshot_id, period, channel, submitted_at, vero_reference, recorded_at) VALUES (1, '2026-01', 'omavero', '2026-02-10', 'REF', 'now')`,
		`INSERT INTO vat_return_submissions (snapshot_id, period, channel, submitted_at, vero_reference, recorded_at) VALUES (2, '2026-02', 'omavero', '2026-02-10', 'REF', 'now')`} {
		if _, err := database.Exec(stmt); err == nil {
			t.Errorf("%s accepted", stmt)
		}
	}
}

func TestLockReasonsMigrationKeepsEveryLegacyReason(t *testing.T) {
	database := databaseBeforeMigration(t, "0014_lock_reasons.sql")
	// Q4 2025 was filed while October and November were open, but December had
	// already been year-locked, so the legacy single row lost its VAT kind.
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
		VALUES (1,'Existing Oy','1234567-8',1,'quarterly',1,'2024-01-01');
		INSERT INTO deadlines (kind,period,due_date,status,done_at) VALUES ('vat','2025-Q4','2026-02-12','done','2026-01-20');
		INSERT INTO audit_log (at,action,entity,detail) VALUES ('2026-01-20T10:00:00Z','vat_period_filed','period_locks','2025-Q4');
		INSERT INTO period_locks (period,kind,locked_at) VALUES
			('2025-10','vat','2026-01-20'),('2025-11','vat','2026-01-20'),('2025-12','yearend','2026-01-10'),
			('2025-01','yearend','2026-01-10'),('2026-03','manual','2026-04-01'),('2026-05','vat','2026-06-01');
		INSERT INTO year_locks (year,locked_at) VALUES (2025,'2026-01-10')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	reasons := func(period string) string {
		var got string
		if err := database.QueryRow(`SELECT COALESCE(group_concat(reason || ':' || ref, ','), '') FROM
			(SELECT reason, ref FROM period_lock_reasons WHERE period = ? AND released_at IS NULL ORDER BY reason)`, period).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for period, want := range map[string]string{
		"2025-12": "vat_filing:2025-Q4,year_close:2025", "2025-10": "vat_filing:2025-Q4,year_close:2025",
		"2025-06": "year_close:2025", "2026-03": "manual:", "2026-05": "vat_filing:",
	} {
		if got := reasons(period); got != want {
			t.Errorf("%s reasons = %q, want %q", period, got, want)
		}
	}
	var seals int
	if err := database.QueryRow(`SELECT COUNT(*) FROM fiscal_year_seals WHERE year = 2025 AND reopened_at IS NULL`).Scan(&seals); err != nil || seals != 1 {
		t.Fatalf("seals = %d, %v", seals, err)
	}
	if _, err := database.Exec(`SELECT 1 FROM period_locks`); err == nil {
		t.Fatal("legacy period_locks table still exists")
	}
	if _, err := database.Exec(`DELETE FROM audit_log`); err == nil {
		t.Fatal("audit_log accepted a delete after migration")
	}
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
