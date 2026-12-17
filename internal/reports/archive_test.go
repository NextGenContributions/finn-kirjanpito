package reports

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

const archiveHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type archiveFixture struct {
	db       *sql.DB
	dataDir  string
	store    *files.Store
	admin    int64
	member   int64
	journal  files.Voucher
	document files.Voucher
	receipt  files.Voucher
	other    files.Voucher
	original map[int64][]byte
}

func archiveExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// setupArchiveFixture populates FY 2026 (2026-04-01 – 2027-03-31) with one
// record of every archived category and records of other years.
func setupArchiveFixture(t *testing.T) archiveFixture {
	t.Helper()
	dataDir := t.TempDir()
	sqlDB := setupReportsDB(t)
	f := archiveFixture{db: sqlDB, dataDir: dataDir, store: files.NewStore(dataDir), admin: 1, member: 2, original: map[int64][]byte{}}
	archiveExec(t, sqlDB, `
		UPDATE company SET fy_start_month = 4;
		INSERT INTO users (id, email, name, password_hash, role, created_at) VALUES
			(1, 'admin@example.com', 'Admin', 'x', 'admin', '2026-01-01'), (2, 'member@example.com', 'Member', 'x', 'member', '2026-01-01');
		INSERT INTO contacts (id, type, name, created_at) VALUES (2, 'supplier', 'Toimittaja Oy', '2026-01-01'), (3, 'customer', 'Unrelated Oy', '2026-01-01');
		INSERT INTO journal_entries (id, number, date, period, description, source_type, source_id, created_by, created_at) VALUES
			(9, 9, '2026-03-15', '2026-03', 'Prior year', 'manual', NULL, 1, '2026-03-15'),
			(10, 10, '2026-04-01', '2026-04', 'Opening', 'opening', NULL, 1, '2026-04-01'),
			(11, 11, '2026-05-10', '2026-05', 'Sale 1001', 'sales_invoice', 1, 1, '2026-05-10'),
			(12, 12, '2026-06-01', '2026-06', 'Credit H1', 'sales_credit_note', 1, 1, '2026-06-01'),
			(13, 13, '2026-07-01', '2026-07', 'Purchase P-1', 'purchase_invoice', 1, 1, '2026-07-01'),
			(14, 14, '2026-08-01', '2026-08', 'Manual', 'manual', NULL, 1, '2026-08-01'),
			(16, 16, '2027-03-31', '2027-03', 'Closing', 'manual', NULL, 1, '2027-03-31'),
			(17, 17, '2027-04-02', '2027-04', 'Next year', 'manual', NULL, 1, '2027-04-02');
		INSERT INTO postings (entry_id, account_id, debit_cents, credit_cents, description)
		SELECT j.id, a.id, CASE a.code WHEN '1910' THEN 1000 ELSE 0 END, CASE a.code WHEN '2080' THEN 1000 ELSE 0 END, 'Line'
		FROM journal_entries j CROSS JOIN accounts a WHERE a.code IN ('1910', '2080') ORDER BY j.id, a.code;
		INSERT INTO opening_balances (id, status, cutover_date, payload_json, payload_sha256, journal_entry_id, created_at, updated_at)
			VALUES (1, 'posted', '2026-04-01', '{"cutover":"2026-04-01"}', 'p', 10, '2026-04-01', '2026-04-01');
		INSERT INTO year_closings (year, journal_entry_id, closed_at, closed_by, start_date, end_date)
			VALUES (2026, 16, '2027-04-10', 1, '2026-04-01', '2027-03-31');
		INSERT INTO sales_invoices (id, number, contact_id, customer_name, date, due_date, status, journal_entry_id, created_at) VALUES
			(1, '1001', 1, 'Asiakas Oy', '2026-05-10', '2026-05-24', 'draft', 11, '2026-05-10'),
			(2, '0900', 3, 'Unrelated Oy', '2026-02-10', '2026-02-24', 'draft', NULL, '2026-02-10');
		INSERT INTO sales_invoice_lines (id, invoice_id, description, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents)
			VALUES (1, 1, 'Consulting', 1000, 1000, 2550, 1000, 255, 1255);
		UPDATE sales_invoices SET status = 'sent';
		INSERT INTO sales_credit_notes (id, number, invoice_id, date, vat_date, purpose, scope, reason, total_net_cents, total_vat_cents,
			total_gross_cents, journal_entry_id, created_by, created_at)
			VALUES (1, 'H1', 1, '2026-06-01', '2026-06-01', 'commercial', 'partial', 'Discount', -100, -25, -125, 12, 1, '2026-06-01');
		INSERT INTO sales_credit_note_lines (credit_note_id, invoice_line_id, description, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents)
			VALUES (1, 1, 'Discount', 0, -100, 2550, -100, -25, -125);
		INSERT INTO issued_documents (doc_type, doc_id, number, snapshot_json, snapshot_sha256, render_version, wording_version, content_type, content, content_sha256, frozen_at)
			VALUES ('sales_invoice', 1, '1001', '{"number":"1001"}', ?1, 'r1', 'w1', 'text/html; charset=utf-8', CAST('<html>Lasku 1001</html>' AS BLOB), ?1, '2026-05-10'),
			       ('sales_credit_note', 1, 'H1', '{"number":"H1"}', ?1, 'r1', 'w1', 'text/html; charset=utf-8', CAST('<html>Hyvitys H1</html>' AS BLOB), ?1, '2026-06-01');
		INSERT INTO document_deliveries (doc_type, doc_id, delivered_on, method, recipient, recorded_at) VALUES ('sales_invoice', 1, '2026-05-10', 'email', 'a@example.com', '2026-05-10');
		INSERT INTO purchase_invoices (id, supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment, status, journal_entry_id, created_at)
			VALUES (1, 'Toimittaja Oy', 2, 'P-1', '2026-07-01', '2026-07-15', 'domestic', 'unpaid', 13, '2026-07-01');
		INSERT INTO purchase_invoice_lines (invoice_id, description, account_id, qty_milli, unit_price_cents, vat_rate_bp, net_cents, vat_cents, gross_cents)
			SELECT 1, 'Laptop', id, 1000, 1000, 2550, 1000, 255, 1255 FROM accounts WHERE code = '1910';
		INSERT INTO purchase_drafts (id, owner_id, status, invoice_id, journal_entry_id, posted_at, input_digest) VALUES (1, 1, 'posted', 1, 13, '2026-07-01', 'd');
		INSERT INTO vat_return_snapshots (id, period, revision, period_kind, period_start, period_end, calc_start, calc_end, due_date, rule_version,
			input_digest, is_nil, output_vat_cents, deductible_vat_cents, net_payable_cents, ledger_output_cents, ledger_input_cents, event_count,
			legacy_document_count, boxes_json, events_json, reconciliation_json, confirmed_by, confirmed_at) VALUES
			(1, '2026-04', 1, 'monthly', '2026-04-01', '2026-04-30', '2026-04-01', '2026-04-30', '2026-06-12', 'v1', ?1, 1, 0, 0, 0, 0, 0, 0, 0, '{"301":0}', '[]', '{}', 1, '2026-05-01'),
			(2, '2026-04', 2, 'monthly', '2026-04-01', '2026-04-30', '2026-04-01', '2026-04-30', '2026-06-12', 'v1', ?1, 1, 0, 0, 0, 0, 0, 0, 0, '{"301":0}', '[]', '{}', 1, '2026-05-20'),
			(3, '2026-03', 1, 'monthly', '2026-03-01', '2026-03-31', '2026-03-01', '2026-03-31', '2026-05-12', 'v1', ?1, 1, 0, 0, 0, 0, 0, 0, 0, '{}', '[]', '{}', 1, '2026-04-01');
		INSERT INTO vat_return_corrections (snapshot_id, previous_snapshot_id, period, reason, delta_json, delta_payable_cents, created_at)
			VALUES (2, 1, '2026-04', 'Late purchase', '{"fields":[]}', 0, '2026-05-20');
		INSERT INTO vat_settlements (period, snapshot_id, kind, date, amount_cents, account_id, created_at)
			SELECT '2026-04', 2, 'payment', '2026-06-10', 100, id, '2026-06-10' FROM accounts WHERE code = '1910';
		INSERT INTO eu_sales_list_revisions (id, period, revision, mode, reason, input_digest, snapshot_json, delta_json, confirmed_at)
			VALUES (1, '2026-05', 1, 'original', '', ?1, '{"rows":[]}', '{}', '2026-06-01'),
			       (2, '2026-03', 1, 'original', '', ?1, '{}', '{}', '2026-04-01');
		INSERT INTO eu_sales_list_evidence (revision_id, stage, channel, evidence_date, reference, note, recorded_at)
			VALUES (1, 'submitted', 'omavero', '2026-06-01', 'EU-1', '', '2026-06-01');
		INSERT INTO year_end_notes (year, accounting_principles, updated_at) VALUES (2026, 'Small company rules', '2027-04-20');
		INSERT INTO year_end_attestations (year, gate, reason, basis, attested_by, attested_at) VALUES (2026, 'bank', 'No bank account yet', 'b', 1, '2027-04-20');
		INSERT INTO income_tax_postings (fy_year, posting_date, digest, workpaper_json, taxable_cents, tax_cents, loss_used_cents, loss_created_cents, posted_at)
			VALUES (2026, '2027-03-31', 'w', '{}', 0, 0, 0, 0, '2027-04-15');
		INSERT INTO audit_log (at, user_id, action, entity, entity_id, detail, actor_source, conversation_id) VALUES
			('2026-05-10T10:00:00Z', 1, 'sales_invoice_finalised', 'sales_invoices', 1, 'Invoice 1001', 'web', ''),
			('2026-05-10T10:00:00Z', 1, 'assistant_chat', 'agent_conversations', 1, 'secret assistant talk', 'agent', 'conv-1'),
			('2026-02-10T10:00:00Z', 1, 'sales_invoice_finalised', 'sales_invoices', 2, 'Invoice 0900', 'web', '');
	`, archiveHash)
	if _, err := ledger.ReverseEntryDB(t.Context(), sqlDB, 14, "2026-08-02", &f.admin, "Wrong account"); err != nil {
		t.Fatal(err)
	}
	save := func(entry *int64, name string, year int) files.Voucher {
		t.Helper()
		content := []byte("%PDF-1.4\n" + name)
		v, err := files.SaveVoucher(t.Context(), sqlDB, f.store, entry, &f.admin, bytes.NewReader(content), name, year)
		if err != nil {
			t.Fatal(err)
		}
		f.original[v.ID] = content
		return v
	}
	manual, prior := int64(14), int64(9)
	f.journal = save(&manual, "receipt, manual.pdf", 2026)
	f.document = save(nil, "supplier invoice.pdf", 2026)
	f.receipt = save(nil, "vero receipt.pdf", 2026)
	f.other = save(&prior, "prior year.pdf", 2026)
	archiveExec(t, sqlDB, `UPDATE purchase_invoices SET voucher_id = ? WHERE id = 1`, f.document.ID)
	archiveExec(t, sqlDB, `INSERT INTO purchase_documents (voucher_id, draft_id, verified_by, verified_at) VALUES (?, 1, 1, '2026-07-01')`, f.document.ID)
	archiveExec(t, sqlDB, `INSERT INTO vat_return_submissions (snapshot_id, period, channel, submitted_at, vero_reference, receipt_voucher_id, recorded_at)
		VALUES (2, '2026-04', 'omavero', '2026-05-21', 'VERO-1', ?, '2026-05-02')`, f.receipt.ID)
	for i, csvFile := range []struct{ name, start, end, date string }{
		{"tiliote-2026.csv", "2026-05-01", "2026-05-31", "2026-05-15"},
		{"tiliote-2025.csv", "2025-05-01", "2025-05-31", "2025-05-15"},
	} {
		id := int64(i + 1)
		content := "date;amount\n" + csvFile.date + ";10,00\n"
		_, err := f.store.SaveStatement(strings.NewReader(content), csvFile.name, 2026, 0, func(m files.Meta) error {
			_, err := sqlDB.ExecContext(t.Context(), `INSERT INTO bank_imports (id, filename, row_count, imported_at, file_path, sha256, size_bytes, period_start, period_end)
				VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?)`, id, m.Filename, csvFile.date, m.RelPath, m.SHA256, m.Size, csvFile.start, csvFile.end)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			f.original[-1] = []byte(content)
		}
		archiveExec(t, sqlDB, `INSERT INTO bank_transactions (import_id, date, amount_cents, description, imported_at) VALUES (?, ?, 1000, 'Payment', ?)`,
			id, csvFile.date, csvFile.date)
	}
	archiveExec(t, sqlDB, `
		INSERT INTO fiscal_year_seals (id, year, start_date, end_date, closing_entry_id, sealed_at, sealed_by)
			VALUES (1, 2026, '2026-04-01', '2027-03-31', 16, '2027-05-01', 1);
		INSERT INTO statement_versions (id, year, version, seal_id, start_date, end_date, ledger_digest, statements_hash, comparatives_hash,
			notes_hash, review_digest, signoff_hash, pack_hash, pack_json, preparer, signatories, board_approved_on, created_by, created_at)
			VALUES (1, 2026, 1, 1, '2026-04-01', '2027-03-31', 'l', 's', 'c', 'n', 'r', 'o', 'p', '{"statements":"sealed"}', 'Admin', 'Board', '2027-05-01', 1, '2027-05-01');
		INSERT INTO statement_adoptions (version_id, adopted_on, recorded_at) VALUES (1, '2027-06-01', '2027-06-01');
		INSERT INTO statutory_filing_events (year, kind, stage, version_id, evidence_date, recorded_at) VALUES (2026, 'prh', 'prepared', 1, '2027-06-02', '2027-06-02');
	`)
	return f
}

func writeTestArchive(t *testing.T, f archiveFixture, year int, now time.Time) ([]byte, YearArchiveResult) {
	t.Helper()
	var buf bytes.Buffer
	res, err := WriteYearArchive(t.Context(), f.db, f.store, &buf, year, now)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), res
}

func archiveMembers(t *testing.T, data []byte) ([]string, map[string][]byte) {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	out := map[string][]byte{}
	for _, file := range z.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, file.Name)
		out[file.Name] = content
	}
	return names, out
}

// rewriteArchive copies an archive, letting edit change or drop members.
func rewriteArchive(t *testing.T, data []byte, edit func(name string, content []byte) ([]byte, bool)) []byte {
	t.Helper()
	names, members := archiveMembers(t, data)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, name := range names {
		content, keep := edit(name, members[name])
		if !keep {
			continue
		}
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func verifyBytes(data []byte) ArchiveReport {
	return VerifyYearArchive(bytes.NewReader(data), int64(len(data)))
}

func wantProblem(t *testing.T, r ArchiveReport, kind, path string) {
	t.Helper()
	for _, p := range r.Problems {
		if p.Kind == kind && (path == "" || p.Path == path) {
			return
		}
	}
	t.Fatalf("want %s problem for %q, got:\n%s", kind, path, r)
}

func TestYearArchiveContainsEveryCategoryAndVerifies(t *testing.T) {
	f := setupArchiveFixture(t)
	data, res := writeTestArchive(t, f, 2026, time.Date(2027, 7, 1, 12, 0, 0, 0, time.UTC))
	report := verifyBytes(data)
	if !report.OK() || report.ArchiveChecksum != res.Manifest.ArchiveChecksum || report.FinancialYear.EndDate != "2027-03-31" {
		t.Fatalf("archive does not verify:\n%s", report)
	}
	if len(res.Manifest.Warnings) != 0 || res.Size != int64(len(data)) || res.SHA256 != sha256Hex(data) {
		t.Fatalf("result: warnings %v size %d", res.Manifest.Warnings, res.Size)
	}
	names, members := archiveMembers(t, data)
	if names[len(names)-2] != archiveSumsName || names[len(names)-1] != archiveManifestName {
		t.Fatalf("control files must come last: %v", names)
	}
	for _, want := range []string{
		"README.txt", "company.json", "contacts.csv", "ledger/journal.csv", "ledger/journal_entries.csv", "ledger/general_ledger.csv",
		"ledger/chart_of_accounts.csv", "ledger/private_balance_specification.csv", "ledger/year_closings.csv", "ledger/opening_balances/1.json",
		"sales/invoices.csv", "sales/credit_notes.csv", "sales/issued/sales_invoice-1.json", "sales/issued/sales_invoice-1.html",
		"sales/issued/sales_credit_note-1.html", "purchases/invoices.csv", "purchases/documents.csv", "attachments/attachments.csv",
		"vat/returns.csv", "vat/returns/1.json", "vat/submissions.csv", "vat/corrections.csv", "vat/eu_sales_list.csv",
		"vat/eu_sales_list/1.json", "year_end/statement_versions.csv", "year_end/statements/v1.json", "year_end/notes.csv",
		"year_end/filings.csv", "tax/income_tax_postings.csv", "tax/income_tax/1.json", "ledger/income_tax_workpapers.csv",
		"bank/statements.csv", "bank/transactions.csv", "audit/audit_log.csv",
	} {
		if _, ok := members[want]; !ok {
			t.Errorf("missing member %s", want)
		}
	}
	wantCounts := map[string]int64{
		"journal_entries": 7, "postings": 14, "contacts": 2, "sales_invoices": 1, "sales_credit_notes": 1, "issued_documents": 2,
		"purchase_invoices": 1, "purchase_documents": 1, "attachments": 3, "attachment_files": 3, "vat_returns": 2,
		"vat_submissions": 1, "vat_corrections": 1, "vat_settlements": 1, "eu_sales_list_revisions": 1, "statement_versions": 1,
		"filing_events": 1, "income_tax_postings": 1, "bank_statements": 1, "bank_statement_files": 1, "bank_transactions": 1,
		"year_closings": 1, "opening_balances": 1,
	}
	for key, want := range wantCounts {
		if got := res.Manifest.Counts[key]; got.Count != want {
			t.Errorf("count %s = %d, want %d", key, got.Count, want)
		}
	}
	for _, v := range []files.Voucher{f.journal, f.document, f.receipt} {
		var found bool
		for name, content := range members {
			if strings.HasPrefix(name, "attachments/files/") && bytes.Equal(content, f.original[v.ID]) {
				sum := sha256.Sum256(content)
				found = hex.EncodeToString(sum[:]) == v.SHA256
			}
		}
		if !found {
			t.Errorf("attachment %d (%s) bytes missing or not matching its hash", v.ID, v.Filename)
		}
	}
	if !bytes.Contains(members["attachments/attachments.csv"], []byte("purchase_document;purchase_invoice")) ||
		bytes.Contains(members["attachments/attachments.csv"], []byte("prior year.pdf")) {
		t.Fatalf("attachment index:\n%s", members["attachments/attachments.csv"])
	}
	var bankFile bool
	for name, content := range members {
		bankFile = bankFile || strings.HasPrefix(name, "bank/files/") && bytes.Equal(content, f.original[-1])
	}
	if !bankFile {
		t.Fatal("bank statement original missing")
	}
	entries := string(members["ledger/journal_entries.csv"])
	for _, role := range []string{",opening,", ",closing,", ",reversal,"} {
		if !strings.Contains(entries, role) {
			t.Errorf("journal_entries.csv lacks role %s", role)
		}
	}
	for name, content := range members {
		for _, foreign := range []string{"Unrelated Oy", "Prior year", "Next year", "secret assistant talk", "conv-1", "tiliote-2025", "0900"} {
			if bytes.Contains(content, []byte(foreign)) {
				t.Errorf("%s contains data of another year or assistant data: %q", name, foreign)
			}
		}
	}
	if !bytes.Contains(members["audit/audit_log.csv"], []byte("Invoice 1001")) || !bytes.Contains(members["audit/audit_log.csv"], []byte("entry_reversed")) {
		t.Fatalf("audit trail:\n%s", members["audit/audit_log.csv"])
	}
	readme := string(members["README.txt"])
	for _, want := range []string{"sha256sum -c SHA256SUMS", "archive_checksum", "generated_at", "KPL 2:10", "2033-12-31", "2037-03-31", "Report Oy"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README lacks %q", want)
		}
	}
	// SHA256SUMS works with sha256sum -c.
	for _, line := range strings.Split(strings.TrimSpace(string(members[archiveSumsName])), "\n") {
		hash, name, ok := strings.Cut(line, "  ")
		if !ok || sha256Hex(members[name]) != hash {
			t.Fatalf("SHA256SUMS line %q does not match", line)
		}
	}
	if sha256Hex(members[archiveSumsName]) != res.Manifest.ArchiveChecksum {
		t.Fatal("archive checksum is not the SHA-256 of SHA256SUMS")
	}
}

func TestYearArchiveIsReproducible(t *testing.T) {
	f := setupArchiveFixture(t)
	first, a := writeTestArchive(t, f, 2026, time.Date(2027, 7, 1, 12, 0, 0, 0, time.UTC))
	second, b := writeTestArchive(t, f, 2026, time.Date(2028, 1, 2, 3, 4, 5, 0, time.UTC))
	if a.Manifest.ArchiveChecksum != b.Manifest.ArchiveChecksum || a.Manifest.GeneratedAt.Equal(b.Manifest.GeneratedAt) {
		t.Fatalf("checksums %s / %s", a.Manifest.ArchiveChecksum, b.Manifest.ArchiveChecksum)
	}
	namesA, membersA := archiveMembers(t, first)
	namesB, membersB := archiveMembers(t, second)
	if strings.Join(namesA, "\n") != strings.Join(namesB, "\n") {
		t.Fatal("member order differs")
	}
	for _, name := range namesA {
		if name != archiveManifestName && !bytes.Equal(membersA[name], membersB[name]) {
			t.Errorf("%s differs between runs", name)
		}
	}
	// A change to the books changes the checksum.
	archiveExec(t, f.db, `UPDATE contacts SET email = 'new@example.com' WHERE id = 2`)
	_, c := writeTestArchive(t, f, 2026, time.Date(2027, 7, 1, 12, 0, 0, 0, time.UTC))
	if c.Manifest.ArchiveChecksum == a.Manifest.ArchiveChecksum {
		t.Fatal("changed books kept the same checksum")
	}
}

type stopArchiveWriter struct{}

func (stopArchiveWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestArchiveCSVStreamsBeforeReadingAllRows(t *testing.T) {
	b := yearArchiveBuilder{ctx: t.Context(), zip: zip.NewWriter(stopArchiveWriter{})}
	n := 0
	err := b.addCSV("", "journal.csv", "description", func(c *booksCSV) error {
		for i := range 5001 {
			n++
			h := sha256.Sum256([]byte(decimal(int64(i))))
			if err := c.row(hex.EncodeToString(h[:])); err != nil {
				return err
			}
		}
		return nil
	})
	if !errors.Is(err, io.ErrClosedPipe) || n == 0 || n >= 5001 {
		t.Fatalf("destination failure after %d rows: %v; expected failure during streaming", n, err)
	}
}

func TestArchiveVerificationBoundsExpandedMembersAndCSVRecords(t *testing.T) {
	for _, tc := range []struct {
		name, data, detail string
		method             uint16
		rows               *int64
	}{
		{"data.txt", strings.Repeat("ordinary repeated export row\n", 12_000), "compression ratio", zip.Deflate, nil},
		{"data.csv", "header\n\"" + strings.Repeat("multiline CSV field\n", 60_000) + "\"\n", "CSV record too large", zip.Store, new(int64(1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := []YearArchiveFile{{Path: tc.name, Size: int64(len(tc.data)), SHA256: sha256Hex([]byte(tc.data)), Rows: tc.rows}}
			sums := archiveSumsBytes(files)
			manifest, err := json.Marshal(YearArchiveManifest{
				Format: YearArchiveFormat, FormatVersion: YearArchiveFormatVersion, Files: files, ArchiveChecksum: sha256Hex(sums),
			})
			if err != nil {
				t.Fatal(err)
			}
			var data bytes.Buffer
			z := zip.NewWriter(&data)
			w, err := z.CreateHeader(&zip.FileHeader{Name: tc.name, Method: tc.method})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(w, tc.data); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string][]byte{archiveManifestName: manifest, archiveSumsName: sums} {
				if err := writeArchiveBytes(z, name, content, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			r := verifyBytes(data.Bytes())
			wantProblem(t, r, ArchiveProblemUnreadable, tc.name)
			if !strings.Contains(r.String(), tc.detail) {
				t.Fatalf("expected clear limit message: %s", r)
			}
		})
	}
}

func TestNonCalendarArchiveIncludesOverlappingVATAndAuditWorkflows(t *testing.T) {
	ctx, db := t.Context(), setupReportsDB(t)
	admin := scheduleAdmin(t, db)
	archiveExec(t, db, `UPDATE company SET fy_start_month=5`)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	issue := func() int64 {
		t.Helper()
		id, err := invoicing.CreateSalesDraft(ctx, db, invoicing.SalesInvoiceInput{
			ContactID: &testCustomerID, Date: "2025-08-01", DueDate: "2025-08-15",
			Lines: []invoicing.SalesLineInput{{Description: "Consulting", QtyMilli: 1000, UnitPriceCents: 10_000, VATRateBP: 2550}},
		}, admin)
		must(err)
		_, err = invoicing.FinaliseSalesInvoice(ctx, db, id, admin)
		must(err)
		return id
	}
	_, err := invoicing.IssueCreditNote(ctx, db, issue(), invoicing.CreditNoteInput{Date: "2025-08-02", Reason: "Cancelled order"}, admin)
	must(err)
	_, err = invoicing.RecordManualPayment(ctx, db, invoicing.AllocationInput{
		Direction: "sales", Date: "2025-08-03", Invoices: []invoicing.AllocationInvoice{{InvoiceID: issue(), AmountCents: 12_550}},
	}, admin)
	must(err)
	_, cost := schedulePosting(t, db, admin, "2025-07-01", "6100", "1910", 10_000)
	accrual, err := ledger.CreateAccrual(ctx, db, ledger.AccrualInput{
		SourceKind: ledger.SourceManual, SourceLine: cost, Template: ledger.PrepaidExpense, StartDate: "2025-07-01", EndDate: "2025-08-31",
	}, admin)
	must(err)
	_, err = ledger.RunAccrual(ctx, db, accrual, "2025-08-31", admin)
	must(err)
	for _, dispose := range []bool{true, false} {
		_, posting := schedulePosting(t, db, admin, "2025-09-01", "1250", "1910", 20_000)
		id, assetErr := CreateAsset(ctx, db, AssetInput{
			Name: "Laptop", AcquiredDate: "2025-09-01", CostCents: 20_000, UsefulLifeYears: 4, AccountID: accountID(t, db, "1250"),
			AcquisitionPostingID: posting,
		}, admin)
		must(assetErr)
		if dispose {
			_, disposalErr := DisposeAsset(ctx, db, DisposalInput{AssetID: id, Date: "2026-01-15", Reference: "Scrapped"}, admin)
			must(disposalErr)
		}
	}
	_, err = PostYearEndDepreciation(ctx, db, 2025, admin)
	must(err)
	_, err = AddIncomeTaxAdjustment(ctx, db, 2025, IncomeTaxAdjustmentInput{Category: "fines_penalties", BaseCents: 100}, admin)
	must(err)
	for _, code := range []string{"2025-Q1", "2025-Q2", "2025-Q3", "2025-Q4", "2026-Q1", "2026-Q2", "2026-Q3"} {
		p, parseErr := vat.ParsePeriod(ctx, db, code)
		must(parseErr)
		r, computeErr := vat.ComputeReturn(ctx, db, p, time.Now())
		must(computeErr)
		_, confirmErr := vat.ConfirmReturn(ctx, db, p, admin, r.InputDigest)
		must(confirmErr)
	}
	recordIncomeTax(t, db, 2025, admin)
	_, err = PostYearEndClosing(ctx, db, 2025, admin)
	must(err)
	must(LockYear(ctx, db, 2025, admin, readySeal(t, db, 2025, admin, SealInput{})))
	must(RecordAdoption(ctx, db, AdoptionInput{Year: 2025, AdoptedOn: "2026-06-02", UserID: admin}))
	store := files.NewStore(t.TempDir())
	must(RecordStatutoryFiling(ctx, db, store, FilingInput{
		Year: 2025, Kind: FilingKindPRH, Stage: FilingSubmitted, Channel: "ytj", Date: "2026-06-03", Reference: "PRH-123", UserID: admin,
	}))
	data, res := writeTestArchive(t, archiveFixture{db: db, store: store}, 2025, time.Now())
	_, members := archiveMembers(t, data)
	returns := string(members["vat/returns.csv"])
	if !strings.Contains(returns, "2025-Q2") || !strings.Contains(returns, "2026-Q2") ||
		strings.Contains(returns, "2025-Q1") || strings.Contains(returns, "2026-Q3") || res.Manifest.Counts["vat_returns"].Count != 5 {
		t.Fatalf("wrong VAT overlap:\n%s", returns)
	}
	audit := string(members["audit/audit_log.csv"])
	for _, pair := range []string{
		"credit_note_issued,sales_credit_notes", "payment_allocated,payment_allocations", "accrual_created,accrual_schedules",
		"asset_disposed,assets", "yearend_depreciation_posted,asset_depreciations", "income_tax_adjustment_added,income_tax_adjustments",
		"yearend_filing_submitted,statutory_filing_events", "period_locked,period_lock_reasons",
	} {
		if !strings.Contains(audit, pair) {
			t.Errorf("archive lacks %s", pair)
		}
	}
}

func TestYearArchiveDetectsTampering(t *testing.T) {
	f := setupArchiveFixture(t)
	data, _ := writeTestArchive(t, f, 2026, time.Now())
	_, members := archiveMembers(t, data)
	var attachment string
	for name := range members {
		if strings.HasPrefix(name, "attachments/files/") {
			attachment = name
		}
	}

	tampered := rewriteArchive(t, data, func(name string, c []byte) ([]byte, bool) {
		if name == attachment {
			c = append([]byte(nil), c...)
			c[len(c)-1] ^= 1
		}
		return c, true
	})
	wantProblem(t, verifyBytes(tampered), ArchiveProblemModified, attachment)

	missing := rewriteArchive(t, data, func(name string, c []byte) ([]byte, bool) { return c, name != "ledger/journal.csv" })
	wantProblem(t, verifyBytes(missing), ArchiveProblemMissing, "ledger/journal.csv")

	extra := rewriteArchive(t, data, func(name string, c []byte) ([]byte, bool) {
		if name == "README.txt" {
			return c, true
		}
		return c, true
	})
	extra = appendArchiveMember(t, extra, "attachments/files/smuggled.pdf", []byte("x"))
	wantProblem(t, verifyBytes(extra), ArchiveProblemUnexpected, "attachments/files/smuggled.pdf")

	// Rewriting a file and its hashes is caught by the row counts and checksum.
	recount := rewriteArchive(t, data, func(name string, c []byte) ([]byte, bool) {
		if name == archiveManifestName {
			var m YearArchiveManifest
			if err := json.Unmarshal(c, &m); err != nil {
				t.Fatal(err)
			}
			m.Counts["journal_entries"] = YearArchiveCount{Count: 99, File: "ledger/journal_entries.csv"}
			m.ArchiveChecksum = archiveHash
			c, _ = json.Marshal(m)
		}
		return c, true
	})
	report := verifyBytes(recount)
	wantProblem(t, report, ArchiveProblemCount, "ledger/journal_entries.csv")
	wantProblem(t, report, ArchiveProblemChecksum, archiveSumsName)

	// A byte flipped in the raw ZIP is reported, not a crash.
	raw := append([]byte(nil), data...)
	raw[len(raw)/3] ^= 0xff
	if verifyBytes(raw).OK() {
		t.Fatal("flipped ZIP byte not detected")
	}

	future := rewriteArchive(t, data, func(name string, c []byte) ([]byte, bool) {
		if name == archiveManifestName {
			c = bytes.Replace(c, []byte(`"format_version": 1`), []byte(`"format_version": 99`), 1)
		}
		return c, true
	})
	wantProblem(t, verifyBytes(future), ArchiveProblemVersion, "")
}

func appendArchiveMember(t *testing.T, data []byte, name string, content []byte) []byte {
	t.Helper()
	names, members := archiveMembers(t, data)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, n := range append(names, name) {
		c := members[n]
		if n == name {
			c = content
		}
		w, err := z.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(c)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestYearArchiveEmptyYearIsValid(t *testing.T) {
	f := setupArchiveFixture(t)
	data, res := writeTestArchive(t, f, 2030, time.Now())
	report := verifyBytes(data)
	if !report.OK() || res.Manifest.FinancialYear.StartDate != "2030-04-01" {
		t.Fatalf("empty year:\n%s", report)
	}
	for key, c := range res.Manifest.Counts {
		if key != "accounts" && c.Count != 0 {
			t.Errorf("empty year count %s = %d", key, c.Count)
		}
	}
	if _, members := archiveMembers(t, data); !strings.Contains(string(members[archiveReadmeName]), "2030") {
		t.Fatal("README missing")
	}
	if _, err := WriteYearArchive(t.Context(), f.db, f.store, io.Discard, 1800, time.Now()); !errors.Is(err, ErrArchiveYear) {
		t.Fatalf("invalid year: %v", err)
	}
}

func TestYearArchiveListsMissingOriginal(t *testing.T) {
	f := setupArchiveFixture(t)
	path, err := f.store.ResolvePath(f.receipt.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("%PDF-1.4\nchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, res := writeTestArchive(t, f, 2026, time.Now())
	if !verifyBytes(data).OK() || len(res.Manifest.Warnings) != 1 || !strings.Contains(res.Manifest.Warnings[0], "vero receipt.pdf") ||
		res.Manifest.Counts["attachments"].Count != 3 || res.Manifest.Counts["attachment_files"].Count != 2 {
		t.Fatalf("missing original: %+v %v", res.Manifest.Counts, res.Manifest.Warnings)
	}
	if _, members := archiveMembers(t, data); !bytes.Contains(members["attachments/attachments.csv"], []byte("missing_or_changed")) {
		t.Fatal("attachment status not recorded")
	}
}

func TestYearArchiveRecordsDeleteNeedsAdminReasonAndAudit(t *testing.T) {
	f := setupArchiveFixture(t)
	now := time.Date(2027, 7, 1, 12, 0, 0, 0, time.UTC)
	rec, err := CreateYearArchive(t.Context(), f.db, f.store, f.dataDir, 2026, &f.admin, now)
	if err != nil {
		t.Fatal(err)
	}
	if rec.CreatedByName != "Admin" || rec.SizeBytes == 0 || len(rec.SHA256) != 64 || rec.Counts["journal_entries"].Count != 7 {
		t.Fatalf("record: %+v", rec)
	}
	list, err := ListYearArchives(t.Context(), f.db, 2026)
	if err != nil || len(list) != 1 || list[0].ID != rec.ID {
		t.Fatalf("list: %v %v", list, err)
	}
	if other, _ := ListYearArchives(t.Context(), f.db, 2025); len(other) != 0 {
		t.Fatal("archive listed under another year")
	}
	report, err := VerifyStoredYearArchive(f.dataDir, rec)
	if err != nil || !report.OK() {
		t.Fatalf("stored verify: %v\n%s", err, report)
	}
	file, err := OpenYearArchive(f.dataDir, rec)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()

	if err = DeleteYearArchive(t.Context(), f.db, f.dataDir, rec.ID, &f.admin, "  ", now); !errors.Is(err, ErrArchiveDeleteReason) {
		t.Fatalf("no reason: %v", err)
	}
	if err = DeleteYearArchive(t.Context(), f.db, f.dataDir, rec.ID, &f.member, "cleanup", now); !errors.Is(err, ErrArchiveAdminOnly) {
		t.Fatalf("member: %v", err)
	}
	if err = DeleteYearArchive(t.Context(), f.db, f.dataDir, rec.ID, &f.admin, "Superseded by a newer archive", now); err != nil {
		t.Fatal(err)
	}
	deleted, err := GetYearArchive(t.Context(), f.db, rec.ID)
	if err != nil || !deleted.Deleted() || deleted.DeleteReason != "Superseded by a newer archive" || deleted.DeletedByName != "Admin" ||
		deleted.ArchiveChecksum != rec.ArchiveChecksum {
		t.Fatalf("soft delete: %+v %v", deleted, err)
	}
	if _, err := os.Stat(filepath.Join(ArchivesDir(f.dataDir), rec.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive file kept: %v", err)
	}
	var details string
	if err := f.db.QueryRow(`SELECT group_concat(action || ': ' || detail, ' | ') FROM audit_log WHERE entity = 'year_archives' AND entity_id = ?`, rec.ID).Scan(&details); err != nil ||
		!strings.Contains(details, "year_archive_created") || !strings.Contains(details, "year_archive_deleted") ||
		!strings.Contains(details, "Reason: Superseded by a newer archive") || !strings.Contains(details, "within the statutory retention period") {
		t.Fatalf("audit: %s %v", details, err)
	}
	if err := DeleteYearArchive(t.Context(), f.db, f.dataDir, rec.ID, &f.admin, "again", now); !errors.Is(err, ErrArchiveNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := f.db.Exec(`DELETE FROM year_archives WHERE id = ?`, rec.ID); err == nil {
		t.Fatal("archive record hard-deleted")
	}
	if _, err := f.db.Exec(`UPDATE year_archives SET delete_reason = 'rewritten' WHERE id = ?`, rec.ID); err == nil {
		t.Fatal("deleted archive record changed")
	}
}

func TestStoredYearArchiveDetectsReplacedFile(t *testing.T) {
	f := setupArchiveFixture(t)
	rec, err := CreateYearArchive(t.Context(), f.db, f.store, f.dataDir, 2026, &f.admin, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A consistent archive of different books replaces the stored one.
	archiveExec(t, f.db, `UPDATE contacts SET email = 'forged@example.com' WHERE id = 2`)
	forged, _ := writeTestArchive(t, f, 2026, time.Now())
	if err = os.WriteFile(filepath.Join(ArchivesDir(f.dataDir), rec.Path), forged, 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := VerifyStoredYearArchive(f.dataDir, rec)
	if err != nil {
		t.Fatal(err)
	}
	wantProblem(t, report, ArchiveProblemStoredSum, "")
	wantProblem(t, report, ArchiveProblemStoredBytes, "")
	if _, err := OpenYearArchive(f.dataDir, rec); !errors.Is(err, ErrArchiveChanged) {
		t.Fatalf("download of changed archive: %v", err)
	}
	if err := os.Remove(filepath.Join(ArchivesDir(f.dataDir), rec.Path)); err != nil {
		t.Fatal(err)
	}
	if report, _ := VerifyStoredYearArchive(f.dataDir, rec); report.OK() {
		t.Fatal("missing stored archive verified")
	}
}
