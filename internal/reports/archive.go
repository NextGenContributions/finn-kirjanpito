package reports

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// ErrArchiveYear rejects a financial year outside the supported range.
var ErrArchiveYear = errors.New("choose a financial year between 1990 and 2200")

// errArchiveSourceChanged means an original changed while the archive was written.
var errArchiveSourceChanged = errors.New("an original file changed while the archive was being written; try again")

// YearArchiveResult describes a written archive.
type YearArchiveResult struct {
	Filename string
	SHA256   string
	Size     int64
	Manifest YearArchiveManifest
}

type yearArchiveBuilder struct {
	ctx      context.Context
	q        ledger.Querier
	store    *files.Store
	args     []any
	zip      *zip.Writer
	modified time.Time
	members  []YearArchiveFile
	counts   map[string]YearArchiveCount
	warnings []string
}

// Selections shared by several archive members. Parameters: ?1 first day,
// ?2 last day of the financial year, ?3 its starting year.
const (
	archiveEntriesSQL   = `SELECT id FROM journal_entries WHERE date BETWEEN ?1 AND ?2`
	archiveSalesSQL     = `SELECT id FROM sales_invoices WHERE status <> 'draft' AND date BETWEEN ?1 AND ?2`
	archiveCreditsSQL   = `SELECT id FROM sales_credit_notes WHERE date BETWEEN ?1 AND ?2`
	archivePurchasesSQL = `SELECT id FROM purchase_invoices WHERE date BETWEEN ?1 AND ?2`
	archiveDraftsSQL    = `SELECT id FROM purchase_drafts WHERE invoice_id IN (` + archivePurchasesSQL + `)`
	archiveVATSQL       = `SELECT id FROM vat_return_snapshots WHERE period_start <= ?2 AND period_end >= ?1`
	archiveEUSQL        = `SELECT id FROM eu_sales_list_revisions WHERE period BETWEEN substr(?1, 1, 7) AND substr(?2, 1, 7)`
	archiveOpeningSQL   = `SELECT id FROM opening_balances WHERE status <> 'draft' AND (cutover_date BETWEEN ?1 AND ?2
		OR journal_entry_id IN (` + archiveEntriesSQL + `))`
	archiveBankSQL = `SELECT id FROM bank_imports WHERE (period_start <> '' AND period_start <= ?2 AND period_end >= ?1)
		OR id IN (SELECT import_id FROM bank_transactions WHERE import_id IS NOT NULL AND date BETWEEN ?1 AND ?2)`
	archiveLocksSQL = `SELECT id, period, reason, ref FROM period_lock_reasons WHERE period BETWEEN substr(?1, 1, 7) AND substr(?2, 1, 7)`
	// Audit entries about archived records. Token and assistant conversation
	// identifiers are deliberately not exported. Lock audit rows without IDs
	// encode the affected month or lock reference at the start of their detail.
	archiveLockDetail = `CASE WHEN a.actor_source = 'mcp' AND instr(a.detail, ' — ') > 0 AND substr(a.detail, 1, 5) = 'MCP: '
		THEN substr(a.detail, instr(a.detail, ' — ') + 3) ELSE a.detail END`
	archiveAuditWhere = `(a.entity IN ('journal_entries', 'postings') AND a.entity_id IN (` + archiveEntriesSQL + `)
		OR a.entity = 'postings' AND a.entity_id IN (SELECT id FROM postings WHERE entry_id IN (` + archiveEntriesSQL + `))
		OR a.entity = 'sales_invoices' AND a.entity_id IN (` + archiveSalesSQL + `)
		OR a.entity = 'sales_credit_notes' AND a.entity_id IN (` + archiveCreditsSQL + `)
		OR a.entity = 'payment_allocations' AND a.entity_id IN (
			SELECT id FROM payment_allocations WHERE date BETWEEN ?1 AND ?2 OR reversal_entry_id IN (` + archiveEntriesSQL + `))
		OR a.entity = 'purchase_invoices' AND a.entity_id IN (` + archivePurchasesSQL + `)
		OR a.entity = 'purchase_drafts' AND a.entity_id IN (` + archiveDraftsSQL + `)
		OR a.entity = 'vat_return_snapshots' AND a.entity_id IN (` + archiveVATSQL + `)
		OR a.entity = 'vat_return_submissions' AND a.entity_id IN (SELECT id FROM vat_return_submissions WHERE snapshot_id IN (` + archiveVATSQL + `))
		OR a.entity = 'vat_return_corrections' AND a.entity_id IN (` + archiveVATSQL + `)
		OR a.entity = 'vat_settlements' AND a.entity_id IN (SELECT id FROM vat_settlements WHERE snapshot_id IN (` + archiveVATSQL + `))
		OR a.entity = 'eu_sales_list_revisions' AND a.entity_id IN (` + archiveEUSQL + `)
		OR a.entity = 'fiscal_year_seals' AND a.entity_id IN (SELECT id FROM fiscal_year_seals WHERE year = ?3)
		OR a.entity = 'statement_versions' AND a.entity_id IN (SELECT id FROM statement_versions WHERE year = ?3)
		OR a.entity IN ('year_closings', 'year_end_notes') AND a.entity_id = ?3
		OR a.entity = 'year_end_attestations' AND a.entity_id IN (SELECT id FROM year_end_attestations WHERE year = ?3)
		OR a.entity = 'income_tax_postings' AND a.entity_id IN (SELECT id FROM income_tax_postings WHERE fy_year = ?3)
		OR a.entity = 'income_tax_adjustments' AND a.entity_id IN (SELECT id FROM income_tax_adjustments WHERE fy_year = ?3)
		OR a.entity = 'statutory_filing_events' AND a.entity_id IN (SELECT id FROM statutory_filing_events WHERE year = ?3)
		OR a.entity = 'accrual_schedules' AND a.entity_id IN (SELECT id FROM accrual_schedules
			WHERE (start_date <= ?2 AND end_date >= ?1) OR source_entry_id IN (` + archiveEntriesSQL + `)
				OR initial_entry_id IN (` + archiveEntriesSQL + `) OR cancel_entry_id IN (` + archiveEntriesSQL + `))
		OR a.entity = 'assets' AND a.entity_id IN (SELECT id FROM assets WHERE acquired_date <= ?2
			AND (disposed_date IS NULL OR disposed_date = '' OR disposed_date >= ?1))
		OR a.entity = 'asset_depreciations' AND a.entity_id IN (` + archiveEntriesSQL + `)
		OR a.entity = 'period_lock_reasons' AND EXISTS (SELECT 1 FROM (` + archiveLocksSQL + `) l
			WHERE a.entity_id = l.id OR (a.entity_id IS NULL AND (
				(a.action IN ('period_locked', 'period_unlocked') AND substr(` + archiveLockDetail + `, 1, 7) = l.period)
				OR (a.action = 'period_lock_released' AND instr(` + archiveLockDetail + `, l.reason ||
					CASE WHEN l.ref = '' THEN '' ELSE ' ' || l.ref END || ': ') = 1)
				OR (a.action = 'vat_period_reopened' AND l.reason = 'vat_filing' AND instr(` + archiveLockDetail + `, l.ref || ' — ') = 1))))
		OR a.entity = 'opening_balances' AND a.entity_id IN (` + archiveOpeningSQL + `)
		OR a.entity = 'bank_imports' AND a.entity_id IN (` + archiveBankSQL + `))`
)

// WriteYearArchive writes the offline archive of one financial year to dst
// from one read snapshot. Originals are read from store and must match their
// recorded hashes; missing or changed originals are listed as warnings.
// Callers must stage dst and discard it on error.
func WriteYearArchive(ctx context.Context, db *sql.DB, store *files.Store, dst io.Writer, year int, now time.Time) (YearArchiveResult, error) {
	if year < 1990 || year > 2200 {
		return YearArchiveResult{}, ErrArchiveYear
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return YearArchiveResult{}, fmt.Errorf("begin year archive: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	company, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return YearArchiveResult{}, err
	}
	start, end := tax.FinancialYearBounds(year, company.FYStartMonth)
	first, last := start.Format(time.DateOnly), end.Format(time.DateOnly)
	counter := &byteCounter{}
	zipHash := sha256.New()
	z := zip.NewWriter(archiveContextWriter{ctx, io.MultiWriter(dst, zipHash, counter)})
	modified := time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, time.UTC)
	b := &yearArchiveBuilder{ctx: ctx, q: tx, store: store, args: []any{first, last, year},
		zip: z, modified: modified, counts: map[string]YearArchiveCount{}}
	if err = b.collect(company, start, end, year); err != nil {
		return YearArchiveResult{}, err
	}
	retention := ComputeRetentionDates(year, company.FYStartMonth)
	manifest := YearArchiveManifest{
		Format: YearArchiveFormat, FormatVersion: YearArchiveFormatVersion, GeneratedAt: now.UTC().Truncate(time.Second),
		VolatileFields: archiveVolatileFields, MoneyUnit: "EUR_cent",
		Company:       booksCompany{Name: company.Name, Business: company.BusinessID, VATNumber: company.VATNumber},
		FinancialYear: YearArchivePeriod{Year: year, StartDate: first, EndDate: last},
		Retention: YearArchiveRetention{VouchersUntil: retention.VouchersDeletableAfter, StatementsUntil: retention.StatementsDeletableDate,
			Rule: archiveRetentionRule},
		Counts: b.counts, Warnings: b.warnings, ChecksumAlgorithm: archiveChecksumAlgo,
	}
	if manifest.Warnings == nil {
		manifest.Warnings = []string{}
	}
	if err = b.add(archiveReadmeName, []byte(archiveReadme(manifest))); err != nil {
		return YearArchiveResult{}, err
	}
	sort.Slice(b.members, func(i, j int) bool { return b.members[i].Path < b.members[j].Path })
	manifest.Files = b.members
	sums := archiveSumsBytes(manifest.Files)
	manifest.ArchiveChecksum = sha256Hex(sums)
	if err = writeArchiveBytes(z, archiveSumsName, sums, modified); err != nil {
		return YearArchiveResult{}, err
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return YearArchiveResult{}, fmt.Errorf("encode archive manifest: %w", err)
	}
	if err := writeArchiveBytes(z, archiveManifestName, append(encoded, '\n'), modified); err != nil {
		return YearArchiveResult{}, err
	}
	if err := z.Close(); err != nil {
		return YearArchiveResult{}, fmt.Errorf("finish year archive: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return YearArchiveResult{}, fmt.Errorf("finish year archive snapshot: %w", err)
	}
	return YearArchiveResult{
		Filename: fmt.Sprintf("year-archive-%d-%s.zip", year, manifest.ArchiveChecksum[:12]),
		SHA256:   hex.EncodeToString(zipHash.Sum(nil)), Size: counter.n, Manifest: manifest,
	}, nil
}

func writeArchiveBytes(z *zip.Writer, name string, data []byte, modified time.Time) error {
	w, err := createArchiveMember(z, name, modified)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func createArchiveMember(z *zip.Writer, name string, modified time.Time) (io.Writer, error) {
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified}
	h.SetMode(0o644)
	return z.CreateHeader(h)
}

type archiveContextWriter struct {
	ctx context.Context
	dst io.Writer
}

func (w archiveContextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.dst.Write(p)
}

func (b *yearArchiveBuilder) writeEntry(path string, write func(io.Writer) (*int64, error)) error {
	w, err := createArchiveMember(b.zip, path, b.modified)
	if err != nil {
		return fmt.Errorf("archive %s: %w", path, err)
	}
	h := sha256.New()
	size := &byteCounter{}
	rows, err := write(archiveContextWriter{b.ctx, io.MultiWriter(w, h, size)})
	if err != nil {
		return fmt.Errorf("archive %s: %w", path, err)
	}
	b.members = append(b.members, YearArchiveFile{Path: path, SHA256: hex.EncodeToString(h.Sum(nil)), Size: size.n, Rows: rows})
	return nil
}

func (b *yearArchiveBuilder) add(p string, data []byte) error {
	return b.writeEntry(p, func(w io.Writer) (*int64, error) {
		_, err := w.Write(data)
		return nil, err
	})
}

func (b *yearArchiveBuilder) addStored(path, relPath, digest string, size int64) error {
	if err := b.writeEntry(path, func(w io.Writer) (*int64, error) {
		f, err := b.store.Open(relPath)
		if err != nil {
			return nil, errArchiveSourceChanged
		}
		defer f.Close()
		_, err = io.Copy(w, io.LimitReader(f, size+1))
		return nil, err
	}); err != nil {
		return err
	}
	written := b.members[len(b.members)-1]
	if written.Size != size || written.SHA256 != digest {
		return fmt.Errorf("archive %s: %w", path, errArchiveSourceChanged)
	}
	return nil
}

func (b *yearArchiveBuilder) warn(format string, args ...any) {
	b.warnings = append(b.warnings, fmt.Sprintf(format, args...))
}

// addCSV writes a CSV member, optionally recording its row count under key.
func (b *yearArchiveBuilder) addCSV(key, p, header string, write func(*booksCSV) error) error {
	return b.writeCSV(key, p, func(c *booksCSV) error {
		if err := c.writer.Write(strings.Split(header, ",")); err != nil {
			return err
		}
		return write(c)
	})
}

func (b *yearArchiveBuilder) writeCSV(key, p string, write func(*booksCSV) error) error {
	return b.writeEntry(p, func(dst io.Writer) (*int64, error) {
		c := booksCSV{writer: csv.NewWriter(dst)}
		c.writer.UseCRLF = true
		if err := write(&c); err != nil {
			return nil, err
		}
		c.writer.Flush()
		if err := c.writer.Error(); err != nil {
			return nil, err
		}
		if key != "" {
			b.counts[key] = YearArchiveCount{Count: c.count, File: p}
		}
		return &c.count, nil
	})
}

// addQueryCSV writes every row of query with its column names as the header.
func (b *yearArchiveBuilder) addQueryCSV(key, p, query string) error {
	return b.addQueryCSVExtra(key, p, query, nil, nil)
}

// addQueryCSVExtra appends computed columns derived from each row's values.
func (b *yearArchiveBuilder) addQueryCSVExtra(key, p, query string, extraHeader []string, extra func([]any) []string) error {
	return b.writeCSV(key, p, func(c *booksCSV) error {
		rows, err := b.q.QueryContext(b.ctx, query, b.args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			return err
		}
		if headerErr := c.writer.Write(append(cols, extraHeader...)); headerErr != nil {
			return headerErr
		}
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		cells := make([]string, len(cols), len(cols)+len(extraHeader))
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			for i, v := range values {
				cells[i] = archiveCell(v)
			}
			row := cells
			if extra != nil {
				row = append(row, extra(values)...)
			}
			if err := c.row(row...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

func archiveCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case []byte:
		return booksText(string(x))
	case string:
		return booksText(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	default:
		return booksText(fmt.Sprint(x))
	}
}

// eachRow runs query with the archive parameters.
func (b *yearArchiveBuilder) eachRow(query string, scan func(*sql.Rows) error) error {
	return writeBooksQuery(b.ctx, b.q, query, b.args, scan)
}

func (b *yearArchiveBuilder) collect(company invoicing.CompanyProfile, start, end time.Time, year int) error {
	companyJSON, err := json.MarshalIndent(struct {
		Name          string `json:"name"`
		BusinessID    string `json:"business_id"`
		VATNumber     string `json:"vat_number"`
		VATRegistered bool   `json:"vat_registered"`
		VATPeriod     string `json:"vat_period"`
		FYStartMonth  int    `json:"fy_start_month"`
		Address       string `json:"address"`
		FYYear        int    `json:"fy_year"`
		StartDate     string `json:"start_date"`
		EndDate       string `json:"end_date"`
	}{company.Name, company.BusinessID, company.VATNumber, company.VATRegistered, company.VATPeriod, company.FYStartMonth,
		company.Address, year, start.Format(time.DateOnly), end.Format(time.DateOnly)}, "", "  ")
	if err != nil {
		return err
	}
	if err := b.add("company.json", append(companyJSON, '\n')); err != nil {
		return err
	}
	for _, step := range []func() error{
		func() error { return b.collectLedger(company, start, end, year) },
		b.collectSales, b.collectPurchases, b.collectAttachments, b.collectVAT, b.collectYearEnd, b.collectBank, b.collectAudit,
	} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func (b *yearArchiveBuilder) collectLedger(company invoicing.CompanyProfile, start, end time.Time, year int) error {
	period := booksPeriod{FromDate: start.Format(time.DateOnly), ToDate: end.Format(time.DateOnly), Year: year}
	members, err := booksMembers(b.ctx, b.q, company, start, end, period)
	if err != nil {
		return err
	}
	keys := map[string]string{"journal.csv": "postings", "chart_of_accounts.csv": "accounts", "vat_events.csv": "tax_events"}
	for _, m := range members {
		if err := b.addCSV(keys[m.name], "ledger/"+m.name, m.header, m.write); err != nil {
			return err
		}
	}
	if err := b.addQueryCSV("journal_entries", "ledger/journal_entries.csv", `
		SELECT j.id AS entry_id, j.number AS voucher_number, j.date, j.period, j.description, j.memo, j.source_type, j.source_id,
		       CASE WHEN EXISTS (SELECT 1 FROM year_closings c WHERE c.journal_entry_id = j.id) THEN 'closing'
		            WHEN j.source_type = 'opening' THEN 'opening'
		            WHEN j.reverses IS NOT NULL THEN 'reversal' ELSE 'entry' END AS role,
		       j.reverses AS reverses_entry_id, j.reversed_by AS reversed_by_entry_id, j.locked, j.support_reference,
		       (SELECT COALESCE(SUM(p.debit_cents), 0) FROM postings p WHERE p.entry_id = j.id) AS debit_cents,
		       (SELECT COALESCE(SUM(p.credit_cents), 0) FROM postings p WHERE p.entry_id = j.id) AS credit_cents,
		       j.created_by, COALESCE(u.email, '') AS created_by_email, j.created_at
		FROM journal_entries j LEFT JOIN users u ON u.id = j.created_by
		WHERE j.date BETWEEN ?1 AND ?2 ORDER BY j.date, j.id`); err != nil {
		return err
	}
	if err := b.addQueryCSV("year_closings", "ledger/year_closings.csv", `
		SELECT year AS fy_year, start_date, end_date, journal_entry_id, closed_at, closed_by FROM year_closings WHERE year = ?3`); err != nil {
		return err
	}
	if err := b.addQueryCSV("opening_balances", "ledger/opening_balances.csv", `
		SELECT id AS opening_id, status, cutover_date, payload_sha256, not_itemised, attestation, source_note, journal_entry_id,
		       reversal_entry_id, replaces_id, superseded_by, superseded_reason, created_by, created_at, posted_by, posted_at,
		       'ledger/opening_balances/' || id || '.json' AS payload_path
		FROM opening_balances WHERE id IN (`+archiveOpeningSQL+`) ORDER BY id`); err != nil {
		return err
	}
	return b.eachRow(`SELECT id, payload_json FROM opening_balances WHERE id IN (`+archiveOpeningSQL+`) ORDER BY id`, func(rows *sql.Rows) error {
		var id int64
		var payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return err
		}
		return b.add(fmt.Sprintf("ledger/opening_balances/%d.json", id), []byte(payload))
	})
}

func (b *yearArchiveBuilder) collectSales() error {
	for _, q := range []struct{ key, path, sql string }{
		{"contacts", "contacts.csv", `
			SELECT id AS contact_id, type, name, business_id, vat_number, email, address, iban, created_at FROM contacts
			WHERE id IN (SELECT contact_id FROM sales_invoices WHERE id IN (` + archiveSalesSQL + `)
			             UNION SELECT i.contact_id FROM sales_invoices i JOIN sales_credit_notes n ON n.invoice_id = i.id WHERE n.id IN (` + archiveCreditsSQL + `)
			             UNION SELECT contact_id FROM purchase_invoices WHERE id IN (` + archivePurchasesSQL + `))
			ORDER BY id`},
		{"sales_invoices", "sales/invoices.csv", `
			SELECT id AS invoice_id, number, contact_id, customer_name, date, supply_date, vat_date, due_date, status, credit_status,
			       vat_treatment, vat_scenario, vat_scope_reason, price_basis, total_net_cents, total_vat_cents, total_gross_cents,
			       journal_entry_id, issued_at, opening_id, opening_ref, payment_terms_days, payment_reference_override, notes, created_at
			FROM sales_invoices WHERE id IN (` + archiveSalesSQL + `) ORDER BY date, id`},
		{"", "sales/invoice_lines.csv", `
			SELECT l.invoice_id, l.id AS line_id, l.description, l.qty_milli, l.unit, l.unit_price_cents, l.vat_rate_bp, l.vat_code,
			       l.exempt_grounds, a.code AS account_code, l.net_cents, l.vat_cents, l.gross_cents
			FROM sales_invoice_lines l LEFT JOIN accounts a ON a.id = l.account_id
			WHERE l.invoice_id IN (` + archiveSalesSQL + `) ORDER BY l.invoice_id, l.id`},
		{"sales_credit_notes", "sales/credit_notes.csv", `
			SELECT id AS credit_note_id, number, invoice_id, date, vat_date, purpose, scope, reason, total_net_cents, total_vat_cents,
			       total_gross_cents, journal_entry_id, legacy_reversal, created_by, created_at
			FROM sales_credit_notes WHERE id IN (` + archiveCreditsSQL + `) ORDER BY date, id`},
		{"", "sales/credit_note_lines.csv", `
			SELECT credit_note_id, id AS line_id, invoice_line_id, description, qty_milli, unit_price_cents, vat_rate_bp, vat_code,
			       exempt_grounds, net_cents, vat_cents, gross_cents
			FROM sales_credit_note_lines WHERE credit_note_id IN (` + archiveCreditsSQL + `) ORDER BY credit_note_id, id`},
		{"", "sales/deliveries.csv", `
			SELECT id AS delivery_id, doc_type, doc_id, delivered_on, method, recipient, note, recorded_at, recorded_by
			FROM document_deliveries
			WHERE (doc_type = 'sales_invoice' AND doc_id IN (` + archiveSalesSQL + `))
			   OR (doc_type = 'sales_credit_note' AND doc_id IN (` + archiveCreditsSQL + `))
			ORDER BY id`},
		{"issued_documents", "sales/issued_documents.csv", `
			SELECT doc_type, doc_id, number, snapshot_sha256, render_version, wording_version, content_type, content_sha256,
			       frozen_at, frozen_by,
			       'sales/issued/' || doc_type || '-' || doc_id || '.json' AS snapshot_path,
			       'sales/issued/' || doc_type || '-' || doc_id || CASE WHEN content_type LIKE 'text/html%' THEN '.html' ELSE '.bin' END AS content_path
			FROM issued_documents
			WHERE (doc_type = 'sales_invoice' AND doc_id IN (` + archiveSalesSQL + `))
			   OR (doc_type = 'sales_credit_note' AND doc_id IN (` + archiveCreditsSQL + `))
			ORDER BY doc_type, doc_id`},
	} {
		if err := b.addQueryCSV(q.key, q.path, q.sql); err != nil {
			return err
		}
	}
	return b.eachRow(`
		SELECT doc_type, doc_id, content_type, snapshot_json, content FROM issued_documents
		WHERE (doc_type = 'sales_invoice' AND doc_id IN (`+archiveSalesSQL+`))
		   OR (doc_type = 'sales_credit_note' AND doc_id IN (`+archiveCreditsSQL+`))
		ORDER BY doc_type, doc_id`, func(rows *sql.Rows) error {
		var docType, contentType, snapshot string
		var id int64
		var content []byte
		if err := rows.Scan(&docType, &id, &contentType, &snapshot, &content); err != nil {
			return err
		}
		base := fmt.Sprintf("sales/issued/%s-%d", docType, id)
		ext := ".bin"
		if strings.HasPrefix(contentType, "text/html") {
			ext = ".html"
		}
		if err := b.add(base+".json", []byte(snapshot)); err != nil {
			return err
		}
		return b.add(base+ext, content)
	})
}

func (b *yearArchiveBuilder) collectPurchases() error {
	for _, q := range []struct{ key, path, sql string }{
		{"purchase_invoices", "purchases/invoices.csv", `
			SELECT id AS purchase_id, supplier_name, contact_id, invoice_ref, date, vat_date, due_date, vat_treatment, vat_scenario,
			       price_basis, status, total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, voucher_id, opening_id, created_at
			FROM purchase_invoices WHERE id IN (` + archivePurchasesSQL + `) ORDER BY date, id`},
		{"", "purchases/invoice_lines.csv", `
			SELECT l.invoice_id AS purchase_id, l.id AS line_id, l.description, l.qty_milli, l.unit, l.unit_price_cents, l.vat_rate_bp,
			       l.vat_code, l.exempt_grounds, a.code AS account_code, l.net_cents, l.vat_cents, l.gross_cents, l.deductible_pct_bp,
			       l.deductible_vat_cents, l.nonrecoverable_vat_cents
			FROM purchase_invoice_lines l LEFT JOIN accounts a ON a.id = l.account_id
			WHERE l.invoice_id IN (` + archivePurchasesSQL + `) ORDER BY l.invoice_id, l.id`},
		{"purchase_documents", "purchases/documents.csv", `
			SELECT d.voucher_id AS attachment_id, d.draft_id, r.invoice_id AS purchase_id, r.journal_entry_id, r.override_type,
			       r.override_reference, r.override_reason, d.created_at, d.verified_by, d.verified_at, d.removed_by, d.removed_at
			FROM purchase_documents d JOIN purchase_drafts r ON r.id = d.draft_id
			WHERE d.draft_id IN (` + archiveDraftsSQL + `) ORDER BY d.draft_id, d.voucher_id`},
	} {
		if err := b.addQueryCSV(q.key, q.path, q.sql); err != nil {
			return err
		}
	}
	return nil
}

const archiveAttachmentLinksSQL = `WITH links(voucher_id, role) AS (
		SELECT v.id, 'journal_entry' FROM vouchers v WHERE v.journal_entry_id IN (` + archiveEntriesSQL + `)
		UNION SELECT voucher_id, 'purchase_invoice' FROM purchase_invoices WHERE voucher_id IS NOT NULL AND id IN (` + archivePurchasesSQL + `)
		UNION SELECT voucher_id, 'purchase_document' FROM purchase_documents WHERE draft_id IN (` + archiveDraftsSQL + `)
		UNION SELECT receipt_voucher_id, 'vat_submission' FROM vat_return_submissions
			WHERE receipt_voucher_id IS NOT NULL AND snapshot_id IN (` + archiveVATSQL + `)
		UNION SELECT acceptance_voucher_id, 'vat_acceptance' FROM vat_return_submissions
			WHERE acceptance_voucher_id IS NOT NULL AND snapshot_id IN (` + archiveVATSQL + `)
		UNION SELECT voucher_id, 'eu_sales_list_evidence' FROM eu_sales_list_evidence
			WHERE voucher_id IS NOT NULL AND revision_id IN (` + archiveEUSQL + `)
		UNION SELECT voucher_id, 'statutory_filing' FROM statutory_filing_events WHERE voucher_id IS NOT NULL AND year = ?3)
	SELECT v.id, v.journal_entry_id, v.filename, v.mime, v.size, v.sha256, v.path, v.uploaded_by, v.uploaded_at, v.shared_document_reason,
	       (SELECT group_concat(role, ';') FROM (SELECT role FROM links l WHERE l.voucher_id = v.id ORDER BY role))
	FROM vouchers v WHERE v.id IN (SELECT voucher_id FROM links) ORDER BY v.id`

func (b *yearArchiveBuilder) collectAttachments() error {
	type attachment struct {
		files.Voucher
		roles, archivePath, status string
		sharedReason               string
	}
	var list []attachment
	if err := b.eachRow(archiveAttachmentLinksSQL, func(rows *sql.Rows) error {
		var a attachment
		var entry, uploader sql.NullInt64
		if err := rows.Scan(&a.ID, &entry, &a.Filename, &a.MIME, &a.Size, &a.SHA256, &a.Path, &uploader, &a.UploadedAt, &a.sharedReason, &a.roles); err != nil {
			return err
		}
		if entry.Valid {
			a.JournalEntryID = &entry.Int64
		}
		if uploader.Valid {
			a.UploadedBy = &uploader.Int64
		}
		list = append(list, a)
		return nil
	}); err != nil {
		return fmt.Errorf("archive attachments: %w", err)
	}
	var included int64
	for i := range list {
		a := &list[i]
		if b.storedIntact(a.Path, a.SHA256, a.Size) {
			a.archivePath = fmt.Sprintf("attachments/files/%d-%s", a.ID, archiveSafeName(a.Filename))
			a.status = "included"
			if err := b.addStored(a.archivePath, a.Path, a.SHA256, a.Size); err != nil {
				return err
			}
			included++
			continue
		}
		a.status = "missing_or_changed"
		b.warn("attachment %d (%s) is missing or does not match its recorded SHA-256; restore it from a backup", a.ID, a.Filename)
	}
	b.counts["attachment_files"] = YearArchiveCount{Count: included, Dir: "attachments/files/"}
	return b.addCSV("attachments", "attachments/attachments.csv",
		"attachment_id,journal_entry_id,linked_as,filename,mime,size_bytes,sha256,uploaded_by,uploaded_at,status,archive_path,shared_document_reason",
		func(c *booksCSV) error {
			for _, a := range list {
				if err := c.row(decimal(a.ID), optionalInt(a.JournalEntryID), a.roles, booksText(a.Filename), booksText(a.MIME),
					decimal(a.Size), a.SHA256, optionalInt(a.UploadedBy), a.UploadedAt, a.status, a.archivePath, booksText(a.sharedReason)); err != nil {
					return err
				}
			}
			return nil
		})
}

func (b *yearArchiveBuilder) storedIntact(relPath, hash string, size int64) bool {
	if b.store == nil || relPath == "" {
		return false
	}
	f, err := b.store.OpenVerified(relPath, hash, size)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func (b *yearArchiveBuilder) collectVAT() error {
	for _, q := range []struct{ key, path, sql string }{
		{"vat_returns", "vat/returns.csv", `
			SELECT id AS snapshot_id, period, revision, period_kind, period_start, period_end, calc_start, calc_end, due_date,
			       rule_version, input_digest, is_nil, output_vat_cents, deductible_vat_cents, net_payable_cents, ledger_output_cents,
			       ledger_input_cents, event_count, legacy_document_count, confirmed_by, confirmed_at,
			       'vat/returns/' || id || '.json' AS detail_path
			FROM vat_return_snapshots WHERE id IN (` + archiveVATSQL + `) ORDER BY period_start, revision`},
		{"vat_submissions", "vat/submissions.csv", `
			SELECT id AS submission_id, snapshot_id, period, channel, submitted_at, vero_reference, receipt_voucher_id, note, submitted_by,
			       recorded_at, accepted_on, acceptance_reference, acceptance_voucher_id, acceptance_note, accepted_by, accepted_recorded_at
			FROM vat_return_submissions WHERE snapshot_id IN (` + archiveVATSQL + `) ORDER BY snapshot_id`},
		{"vat_corrections", "vat/corrections.csv", `
			SELECT snapshot_id, previous_snapshot_id, period, reason, delta_payable_cents, legacy, delta_json, created_by, created_at
			FROM vat_return_corrections WHERE snapshot_id IN (` + archiveVATSQL + `) ORDER BY snapshot_id`},
		{"vat_settlements", "vat/settlements.csv", `
			SELECT id AS settlement_id, period, snapshot_id, kind, date, amount_cents, bank_reference, account_id, journal_entry_id,
			       bank_transaction_id, note, created_by, created_at, reversed_at, reversed_by, reversal_entry_id, reversal_reason
			FROM vat_settlements WHERE snapshot_id IN (` + archiveVATSQL + `) ORDER BY id`},
		{"eu_sales_list_revisions", "vat/eu_sales_list.csv", `
			SELECT id AS revision_id, period, revision, mode, replaces_id, reason, input_digest, confirmed_by, confirmed_at,
			       'vat/eu_sales_list/' || id || '.json' AS detail_path
			FROM eu_sales_list_revisions WHERE id IN (` + archiveEUSQL + `) ORDER BY period, revision`},
		{"", "vat/eu_sales_list_evidence.csv", `
			SELECT revision_id, stage, channel, evidence_date, reference, voucher_id, note, recorded_by, recorded_at
			FROM eu_sales_list_evidence WHERE revision_id IN (` + archiveEUSQL + `) ORDER BY revision_id, stage`},
	} {
		if err := b.addQueryCSV(q.key, q.path, q.sql); err != nil {
			return err
		}
	}
	if err := b.eachRow(`SELECT id, period, revision, boxes_json, events_json, reconciliation_json FROM vat_return_snapshots
		WHERE id IN (`+archiveVATSQL+`) ORDER BY id`, func(rows *sql.Rows) error {
		var id int64
		var revision int
		var period, boxes, events, reconciliation string
		if err := rows.Scan(&id, &period, &revision, &boxes, &events, &reconciliation); err != nil {
			return err
		}
		return b.addJSON(fmt.Sprintf("vat/returns/%d.json", id), map[string]any{
			"snapshot_id": id, "period": period, "revision": revision,
			"boxes": rawJSON(boxes), "events": rawJSON(events), "reconciliation": rawJSON(reconciliation),
		})
	}); err != nil {
		return err
	}
	return b.eachRow(`SELECT id, period, revision, snapshot_json, delta_json FROM eu_sales_list_revisions
		WHERE id IN (`+archiveEUSQL+`) ORDER BY id`, func(rows *sql.Rows) error {
		var id int64
		var revision int
		var period, snapshot, delta string
		if err := rows.Scan(&id, &period, &revision, &snapshot, &delta); err != nil {
			return err
		}
		return b.addJSON(fmt.Sprintf("vat/eu_sales_list/%d.json", id), map[string]any{
			"revision_id": id, "period": period, "revision": revision, "snapshot": rawJSON(snapshot), "delta": rawJSON(delta),
		})
	})
}

// rawJSON keeps stored JSON as-is, or as a string when it is not valid JSON.
func rawJSON(s string) any {
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	return s
}

func (b *yearArchiveBuilder) addJSON(p string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("archive %s: %w", p, err)
	}
	return b.add(p, append(data, '\n'))
}

func (b *yearArchiveBuilder) collectYearEnd() error {
	for _, q := range []struct{ key, path, sql string }{
		{"", "year_end/seals.csv", `
			SELECT id AS seal_id, year AS fy_year, start_date, end_date, closing_entry_id, dormant_attestation, note, sealed_at, sealed_by,
			       reopened_at, reopened_by, reopen_reason
			FROM fiscal_year_seals WHERE year = ?3 ORDER BY id`},
		{"statement_versions", "year_end/statement_versions.csv", `
			SELECT id AS version_id, year AS fy_year, version, seal_id, start_date, end_date, ledger_digest, statements_hash,
			       comparatives_hash, notes_hash, review_digest, signoff_hash, pack_hash, preparer, signatories, board_approved_on,
			       audited, auditor_name, auditor_report_on, created_by, created_at, superseded_at, superseded_by, supersede_reason,
			       'year_end/statements/v' || version || '.json' AS pack_path
			FROM statement_versions WHERE year = ?3 ORDER BY version`},
		{"", "year_end/adoptions.csv", `
			SELECT a.version_id, v.version, a.adopted_on, a.note, a.recorded_by, a.recorded_at
			FROM statement_adoptions a JOIN statement_versions v ON v.id = a.version_id WHERE v.year = ?3 ORDER BY v.version`},
		{"filing_events", "year_end/filings.csv", `
			SELECT id AS event_id, year AS fy_year, kind, stage, version_id, channel, evidence_date, reference, voucher_id, note,
			       recorded_by, recorded_at
			FROM statutory_filing_events WHERE year = ?3 ORDER BY id`},
		{"", "year_end/notes.csv", `
			SELECT year AS fy_year, accounting_principles, commitments, related_party_notes, auditor_note, employee_avg, updated_at
			FROM year_end_notes WHERE year = ?3`},
		{"", "year_end/attestations.csv", `
			SELECT id AS attestation_id, year AS fy_year, gate, reason, basis, attested_by, attested_at, revoked_at, revoked_by, revoke_reason
			FROM year_end_attestations WHERE year = ?3 ORDER BY id`},
		{"income_tax_postings", "tax/income_tax_postings.csv", `
			SELECT id AS record_id, fy_year, posting_date, journal_entry_id, digest, taxable_cents, tax_cents, loss_used_cents,
			       loss_created_cents, posted_by, posted_at, reversal_entry_id, reversed_by, reversed_at, reverse_reason,
			       'tax/income_tax/' || id || '.json' AS workpaper_path
			FROM income_tax_postings WHERE fy_year = ?3 ORDER BY id`},
	} {
		if err := b.addQueryCSV(q.key, q.path, q.sql); err != nil {
			return err
		}
	}
	if err := b.eachRow(`SELECT version, pack_json FROM statement_versions WHERE year = ?3 ORDER BY version`, func(rows *sql.Rows) error {
		var version int
		var pack string
		if err := rows.Scan(&version, &pack); err != nil {
			return err
		}
		return b.add(fmt.Sprintf("year_end/statements/v%d.json", version), []byte(pack))
	}); err != nil {
		return err
	}
	return b.eachRow(`SELECT id, workpaper_json FROM income_tax_postings WHERE fy_year = ?3 ORDER BY id`, func(rows *sql.Rows) error {
		var id int64
		var workpaper string
		if err := rows.Scan(&id, &workpaper); err != nil {
			return err
		}
		return b.add(fmt.Sprintf("tax/income_tax/%d.json", id), []byte(workpaper))
	})
}

func (b *yearArchiveBuilder) collectBank() error {
	type statement struct {
		id                     int64
		filename, path, digest string
		size                   int64
		archivePath, status    string
	}
	var list []statement
	if err := b.eachRow(`SELECT id, filename, COALESCE(file_path, ''), COALESCE(sha256, ''), COALESCE(size_bytes, 0)
		FROM bank_imports WHERE id IN (`+archiveBankSQL+`) ORDER BY id`, func(rows *sql.Rows) error {
		var s statement
		if err := rows.Scan(&s.id, &s.filename, &s.path, &s.digest, &s.size); err != nil {
			return err
		}
		list = append(list, s)
		return nil
	}); err != nil {
		return fmt.Errorf("archive bank statements: %w", err)
	}
	var included int64
	byID := make(map[int64]*statement, len(list))
	for i := range list {
		s := &list[i]
		byID[s.id] = s
		switch {
		case s.path == "":
			s.status = "not_retained"
		case b.storedIntact(s.path, s.digest, s.size):
			s.status = "included"
			s.archivePath = fmt.Sprintf("bank/files/%d-%s", s.id, archiveSafeName(s.filename))
			if err := b.addStored(s.archivePath, s.path, s.digest, s.size); err != nil {
				return err
			}
			included++
		default:
			s.status = "missing_or_changed"
			b.warn("bank statement %d (%s) is missing or does not match its recorded SHA-256; restore it from a backup", s.id, s.filename)
		}
	}
	b.counts["bank_statement_files"] = YearArchiveCount{Count: included, Dir: "bank/files/"}
	if err := b.addQueryCSVExtra("bank_statements", "bank/statements.csv", `
		SELECT id AS statement_id, filename, iban, period_start, period_end, row_count, opening_cents, movement_cents,
		       statement_closing_cents AS closing_cents, source_difference_cents, csv_format, sha256, size_bytes,
		       imported_by, imported_at, deleted_at, deleted_by, deletion_reason,
		       explained_at, explained_by, explanation, explained_ledger_cents
		FROM bank_imports WHERE id IN (`+archiveBankSQL+`) ORDER BY id`, []string{"file_status", "archive_path"}, func(row []any) []string {
		id, _ := row[0].(int64)
		if s := byID[id]; s != nil {
			return []string{s.status, s.archivePath}
		}
		return []string{"", ""}
	}); err != nil {
		return err
	}
	return b.addQueryCSV("bank_transactions", "bank/transactions.csv", `
		SELECT id AS transaction_id, import_id AS statement_id, source_line, date, amount_cents, counterparty, description, message,
		       reference, archived_reference, matched_type, matched_id, journal_entry_id, imported_at, deleted_at
		FROM bank_transactions WHERE date BETWEEN ?1 AND ?2 ORDER BY date, id`)
}

func (b *yearArchiveBuilder) collectAudit() error {
	if err := b.addQueryCSV("audit_entries", "audit/audit_log.csv", `
		SELECT a.id AS audit_id, a.at, a.user_id, COALESCE(u.email, '') AS user_email, a.actor_source, a.action, a.entity, a.entity_id, a.detail
		FROM audit_log a LEFT JOIN users u ON u.id = a.user_id WHERE `+archiveAuditWhere+` ORDER BY a.id`); err != nil {
		return err
	}
	return b.addQueryCSV("", "audit/users.csv", `
		SELECT u.id AS user_id, u.name, u.email, u.role FROM users u
		WHERE u.id IN (SELECT a.user_id FROM audit_log a WHERE `+archiveAuditWhere+`)
		   OR u.id IN (SELECT created_by FROM journal_entries WHERE date BETWEEN ?1 AND ?2)
		ORDER BY u.id`)
}

// archiveSafeName keeps a recognisable, portable file name.
func archiveSafeName(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 80 {
			break
		}
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		return "file"
	}
	return out
}
