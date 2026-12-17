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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var ErrBooksExportPeriod = errors.New("choose a financial year (1990–2200) or an inclusive, ordered pair of dates (YYYY-MM-DD)")

const booksSeries = "journal"

// BooksExportRequest selects either a financial-year start year or a date range.
type BooksExportRequest struct {
	Year     int    `json:"fy_year"`
	FromDate string `json:"from_date"`
	ToDate   string `json:"to_date"`
}

func (r BooksExportRequest) dates(fyStartMonth int) (time.Time, time.Time, error) {
	if r.Year != 0 {
		if r.Year < 1990 || r.Year > 2200 || r.FromDate != "" || r.ToDate != "" {
			return time.Time{}, time.Time{}, ErrBooksExportPeriod
		}
		from, to := tax.FinancialYearBounds(r.Year, fyStartMonth)
		return from, to, nil
	}
	from, fromErr := time.Parse(time.DateOnly, r.FromDate)
	to, toErr := time.Parse(time.DateOnly, r.ToDate)
	if fromErr != nil || toErr != nil || from.Year() < 1 || to.Before(from) {
		return time.Time{}, time.Time{}, ErrBooksExportPeriod
	}
	return from, to, nil
}

type booksManifest struct {
	FormatVersion int                  `json:"format_version"`
	GeneratedAt   time.Time            `json:"generated_at"`
	MoneyUnit     string               `json:"money_unit"`
	Company       booksCompany         `json:"company"`
	Period        booksPeriod          `json:"period"`
	Files         map[string]booksFile `json:"files"`
}

type booksCompany struct {
	Name      string `json:"name"`
	Business  string `json:"business_id"`
	VATNumber string `json:"vat_number"`
}

type booksPeriod struct {
	FromDate string `json:"from_date"`
	ToDate   string `json:"to_date"`
	Year     int    `json:"fy_year,omitempty"`
}

type booksFile struct {
	SHA256   string `json:"sha256"`
	RowCount int64  `json:"row_count"`
}

// WriteBooksExport writes the ZIP from one database snapshot. Callers must stage
// the output and only release it on success; dst may contain an unfinished ZIP on error.
func WriteBooksExport(ctx context.Context, db *sql.DB, dst io.Writer, request BooksExportRequest, now time.Time) (string, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", fmt.Errorf("begin books export: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	company, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return "", err
	}
	from, to, err := request.dates(company.FYStartMonth)
	if err != nil {
		return "", err
	}
	period := booksPeriod{FromDate: from.Format(time.DateOnly), ToDate: to.Format(time.DateOnly), Year: request.Year}
	members, err := booksMembers(ctx, tx, company, from, to, period)
	if err != nil {
		return "", err
	}

	manifest := booksManifest{
		FormatVersion: 1, GeneratedAt: now.UTC(), MoneyUnit: "EUR_cent",
		Company: booksCompany{Name: company.Name, Business: company.BusinessID, VATNumber: company.VATNumber},
		Period:  period, Files: make(map[string]booksFile),
	}
	z := zip.NewWriter(archiveContextWriter{ctx, dst})
	for _, file := range members {
		entry, createErr := z.Create(file.name)
		if createErr != nil {
			return "", fmt.Errorf("export %s: %w", file.name, createErr)
		}
		info, writeErr := writeBooksCSV(archiveContextWriter{ctx, entry}, file.header, file.write)
		if writeErr != nil {
			return "", fmt.Errorf("export %s: %w", file.name, writeErr)
		}
		manifest.Files[file.name] = info
	}
	w, err := z.Create("manifest.json")
	if err != nil {
		return "", fmt.Errorf("create books manifest: %w", err)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return "", fmt.Errorf("encode books manifest: %w", err)
	}
	if err := z.Close(); err != nil {
		return "", fmt.Errorf("finish books ZIP: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("finish books export snapshot: %w", err)
	}
	return "books-" + period.FromDate + "-" + period.ToDate + ".zip", nil
}

type booksMember struct {
	name   string
	header string
	write  func(*booksCSV) error
}

// booksMembers lists the CSV members of the complete books export, reading
// through q so callers can share one snapshot.
func booksMembers(ctx context.Context, q ledger.Querier, company invoicing.CompanyProfile, from, to time.Time, period booksPeriod) ([]booksMember, error) {
	filter := ledger.EntryFilter{FromDate: period.FromDate, ToDate: period.ToDate}
	balances, err := bookBalances(ctx, q, from.AddDate(0, 0, -1).Format(time.DateOnly), period.ToDate)
	if err != nil {
		return nil, err
	}
	return []booksMember{
		{"journal.csv", "date,voucher_id,voucher_number,voucher_series,source_type,source_id,entry_id,posting_id,account_code,account_name_fi,account_name_en,entry_description,memo,line_description,debit_cents,credit_cents,is_vat_account,vat_classification,vat_rate_bp,vat_note,tax_event_ids,attachment_ids,support_reference,reverses_entry_id,reversed_by_entry_id",
			func(c *booksCSV) error { return writeBooksJournal(ctx, q, c, filter) }},
		{"general_ledger.csv", "account_code,row_type,date,entry_id,voucher_number,posting_id,description,debit_cents,credit_cents,balance_cents",
			func(c *booksCSV) error { return writeBooksLedger(ctx, q, c, filter, balances) }},
		{"trial_balance.csv", "account_code,account_name_fi,account_name_en,account_type,opening_cents,period_debit_cents,period_credit_cents,closing_cents",
			func(c *booksCSV) error { return writeBooksTrialBalance(c, balances) }},
		{"private_balance_specification.csv", balanceSpecHeader,
			func(c *booksCSV) error { return writeBooksBalanceSpecification(ctx, q, c, company, from, to) }},
		{"chart_of_accounts.csv", "account_id,account_code,account_name_fi,account_name_en,account_type,pma_group,is_vat_account,is_bank,is_system,archived,role,default_description,vat_treatment,vat_rate_family",
			func(c *booksCSV) error { return writeBooksChart(ctx, q, c) }},
		{"voucher_index.csv", "voucher_id,voucher_number,voucher_series,date,source_type,source_id,source_document_number,issued_document_sha256,support_reference,attachment_id,attachment_filename,attachment_mime,attachment_size_bytes,attachment_sha256",
			func(c *booksCSV) error { return writeBooksVouchers(ctx, q, c, period) }},
		{"vat_events.csv", "event_id,entry_id,source_type,source_id,line_id,role,treatment,jurisdiction,rate_bp,tax_date,base_cents,vat_cents,deductible_cents,adjustment_of",
			func(c *booksCSV) error { return writeBooksVAT(ctx, q, c, period) }},
		{"accrual_schedules.csv", "schedule_id,template,source_type,source_line_id,source_entry_id,source_date,result_account,clearing_account,total_cents,start_date,end_date,initial_entry_id,cancel_entry_id,cancel_date,cancel_reason,period_start,period_end,period_cents,period_entry_id",
			func(c *booksCSV) error { return writeBooksAccruals(ctx, q, c, period) }},
		{"fixed_assets.csv", "fy_year,asset_id,name,category,method,acquired_date,cost_cents,residual_cents,useful_life_years,cost_account,expense_account,accumulated_account,acquisition_posting_id,opening_date,opening_accumulated_cents,prior_depreciation_cents,year_depreciation_cents,depreciation_entry_id,net_book_value_cents,disposed_date,disposal_entry_id,disposal_proceeds_cents,disposal_carrying_cents,disposal_gain_loss_cents",
			func(c *booksCSV) error { return writeBooksAssets(ctx, q, c, from, to, company.FYStartMonth) }},
		{"income_tax_workpapers.csv", "fy_year,record_id,status,posting_date,journal_entry_id,reversal_entry_id,reverse_reason,digest,line_type,key,base_cents,amount_cents,legal_source,note",
			func(c *booksCSV) error { return writeBooksIncomeTax(ctx, q, c, from, to, company.FYStartMonth) }},
	}, nil
}

func writeBooksBalanceSpecification(ctx context.Context, q ledger.Querier, c *booksCSV, company invoicing.CompanyProfile, from, to time.Time) error {
	year := tax.CurrentFinancialYear(from, company.FYStartMonth)
	start, end := tax.FinancialYearBounds(year, company.FYStartMonth)
	if !from.Equal(start) || !to.Equal(end) {
		year = 0
	}
	first, last := from.Format(time.DateOnly), to.Format(time.DateOnly)
	tb, err := BuildTrialBalance(ctx, q, last)
	if err != nil {
		return err
	}
	bs, err := PMABalanceSheet(ctx, q, last)
	if err != nil {
		return err
	}
	spec, err := buildBalanceSpecification(ctx, q, company, year, first, last, tb, bs)
	if err != nil {
		return err
	}
	return writeBalanceSpecification(c, spec)
}

func writeBooksAccruals(ctx context.Context, q ledger.Querier, c *booksCSV, period booksPeriod) error {
	schedules, err := ledger.ListAccruals(ctx, q, 0, period.FromDate, period.ToDate)
	if err != nil {
		return err
	}
	for _, s := range schedules {
		for _, p := range s.Periods {
			if err := c.row(decimal(s.ID), s.Template, s.SourceKind, decimal(s.SourceLine), decimal(s.SourceEntry), s.SourceDate,
				booksText(s.ResultCode), booksText(s.ClearingCode), decimal(s.AmountCents), s.StartDate, s.EndDate,
				decimal(s.InitialEntry), optionalInt(s.CancelEntry), s.CancelDate, booksText(s.CancelReason),
				p.StartDate, p.EndDate, decimal(p.Cents), optionalInt(p.EntryID)); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeBooksAssets(ctx context.Context, q ledger.Querier, c *booksCSV, from, to time.Time, fyStartMonth int) error {
	last := tax.CurrentFinancialYear(to, fyStartMonth)
	for year := tax.CurrentFinancialYear(from, fyStartMonth); year <= last; year++ {
		start, end := tax.FinancialYearBounds(year, fyStartMonth)
		assets, err := ListAssets(ctx, q, year, start.Format(time.DateOnly), end.Format(time.DateOnly))
		if err != nil {
			return err
		}
		for _, a := range assets {
			if max(a.AcquiredDate, a.OpeningDate) > to.Format(time.DateOnly) || a.AcquiredDate > end.Format(time.DateOnly) ||
				a.OpeningDate > end.Format(time.DateOnly) || a.DisposedDate != "" && a.DisposedDate < maxDate(start, from).Format(time.DateOnly) {
				continue
			}
			if err := c.row(strconv.Itoa(year), decimal(a.ID), booksText(a.Name), booksText(a.Category), a.Method, a.AcquiredDate,
				decimal(a.CostCents), decimal(a.SalvageCents), strconv.Itoa(a.UsefulLifeYears),
				booksText(a.AccountCode), booksText(a.DepAccountCode), booksText(a.AccumulatedCode), optionalInt(nullAssetID(a.AcquisitionPostingID)),
				a.OpeningDate, decimal(a.OpeningAccumulated), decimal(a.PriorDepCents), decimal(a.YearDepCents), optionalInt(a.YearDepEntryID),
				decimal(a.NetBookValueCents), a.DisposedDate, optionalInt(a.DisposalEntryID),
				decimal(a.DisposalProceeds), decimal(a.DisposalCarrying), decimal(a.DisposalGainLoss)); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeBooksIncomeTax lists every recorded income tax workpaper (including
// reversed ones) of the financial years overlapping the export.
func writeBooksIncomeTax(ctx context.Context, q ledger.Querier, c *booksCSV, from, to time.Time, fyStartMonth int) error {
	records, err := ListIncomeTaxRecords(ctx, q, 0)
	if err != nil {
		return err
	}
	first, last := tax.CurrentFinancialYear(from, fyStartMonth), tax.CurrentFinancialYear(to, fyStartMonth)
	for _, r := range records {
		if r.Year < first || r.Year > last || r.Workpaper == nil {
			continue
		}
		status := "recorded"
		if !r.Active() {
			status = "reversed"
		}
		row := func(lineType, key string, base, cents int64, source, note string) error {
			return c.row(strconv.Itoa(r.Year), decimal(r.ID), status, r.PostingDate, optionalInt(r.JournalEntryID), optionalInt(r.ReversalEntryID),
				booksText(r.ReverseReason), r.Digest, lineType, booksText(key), decimal(base), decimal(cents), booksText(source), booksText(note))
		}
		wp := r.Workpaper
		for _, s := range wp.Steps {
			if err := row("step", s.Key, 0, s.AmountCents, "", s.Explanation); err != nil {
				return err
			}
		}
		for _, a := range wp.Adjustments {
			if err := row("adjustment", a.Category, a.BaseCents, a.EffectCents, a.LegalSource, a.Note); err != nil {
				return err
			}
		}
		for _, u := range r.LossUses {
			if err := row("loss_use", strconv.Itoa(u.LossYear), 0, u.Cents, "TVL 119 §", ""); err != nil {
				return err
			}
		}
		for _, l := range wp.Lines {
			if err := row("entry_line", l.AccountCode, 0, l.DebitCents-l.CreditCents, "", ""); err != nil {
				return err
			}
		}
	}
	return nil
}

type booksCSV struct {
	writer *csv.Writer
	count  int64
}

func (c *booksCSV) row(cells ...string) error {
	for _, cell := range cells {
		if !utf8.ValidString(cell) {
			return errors.New("invalid UTF-8 in books data")
		}
	}
	if err := c.writer.Write(cells); err != nil {
		return err
	}
	c.count++
	return nil
}

func writeBooksCSV(entry io.Writer, header string, write func(*booksCSV) error) (booksFile, error) {
	hash := sha256.New()
	c := booksCSV{writer: csv.NewWriter(io.MultiWriter(entry, hash))}
	c.writer.UseCRLF = true
	if err := c.writer.Write(strings.Split(header, ",")); err != nil {
		return booksFile{}, err
	}
	if err := write(&c); err != nil {
		return booksFile{}, err
	}
	c.writer.Flush()
	if err := c.writer.Error(); err != nil {
		return booksFile{}, err
	}
	return booksFile{SHA256: hex.EncodeToString(hash.Sum(nil)), RowCount: c.count}, nil
}

func booksText(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	// Double existing leading apostrophes so decoders can undo spreadsheet escaping.
	if strings.HasPrefix(s, "'") {
		return "'" + s
	}
	return csvsafe.Cell(s)
}

func decimal(n int64) string {
	return strconv.FormatInt(n, 10)
}

func optionalInt(n *int64) string {
	if n == nil {
		return ""
	}
	return decimal(*n)
}

func nullableInt(n sql.NullInt64) string {
	if !n.Valid {
		return ""
	}
	return decimal(n.Int64)
}

func writeBooksJournal(ctx context.Context, q ledger.Querier, c *booksCSV, filter ledger.EntryFilter) error {
	return ledger.WalkBookPostings(ctx, q, filter, false, func(p ledger.BookPosting) error {
		return c.row(p.Date, decimal(p.EntryID), decimal(p.Number), booksSeries, booksText(p.SourceType), optionalInt(p.SourceID),
			decimal(p.EntryID), decimal(p.ID), booksText(p.AccountCode), booksText(p.AccountFI), booksText(p.AccountEN),
			booksText(p.EntryDescription), booksText(p.Memo), booksText(p.Description), decimal(p.DebitCents), decimal(p.CreditCents),
			strconv.FormatBool(p.VATAccount), p.VATClass, nullableInt(p.VATRateBP), booksText(p.VATNote), p.TaxEventIDs, p.AttachmentIDs,
			booksText(p.SupportReference), optionalInt(p.Reverses), optionalInt(p.ReversedBy))
	})
}

func writeBooksQuery(ctx context.Context, q ledger.Querier, query string, args []any, write func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := write(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func writeBooksChart(ctx context.Context, q ledger.Querier, c *booksCSV) error {
	return writeBooksQuery(ctx, q, `
		SELECT a.id, a.code, a.name_fi, a.name_en, a.type, a.pma_group, `+ledger.VATAccountsSQL+`, (a.role = 'bank'), a.is_system, a.archived,
		       a.role, a.default_description, a.default_vat_treatment, a.default_vat_rate_family
		FROM accounts a ORDER BY a.code`, nil, func(rows *sql.Rows) error {
		var a ledger.Account
		if err := rows.Scan(&a.ID, &a.Code, &a.NameFI, &a.NameEN, &a.Type, &a.PMAGroup, &a.IsVATAccount, &a.IsBank, &a.IsSystem, &a.Archived,
			&a.Role, &a.DefaultDescription, &a.Treatment, &a.RateFamily); err != nil {
			return err
		}
		return c.row(decimal(a.ID), booksText(a.Code), booksText(a.NameFI), booksText(a.NameEN), a.Type, booksText(a.PMAGroup),
			strconv.FormatBool(a.IsVATAccount), strconv.FormatBool(a.IsBank), strconv.FormatBool(a.IsSystem), strconv.FormatBool(a.Archived),
			string(a.Role), booksText(a.DefaultDescription), a.Treatment, a.RateFamily)
	})
}

func writeBooksVouchers(ctx context.Context, q ledger.Querier, c *booksCSV, period booksPeriod) error {
	return writeBooksQuery(ctx, q, `
		SELECT j.id, j.number, j.date, j.source_type, j.source_id, COALESCE(s.number, n.number, p.invoice_ref, ''),
		       COALESCE(d.content_sha256, ''), j.support_reference, v.id, COALESCE(v.filename, ''), COALESCE(v.mime, ''), v.size, COALESCE(v.sha256, '')
		FROM journal_entries j
		LEFT JOIN sales_invoices s ON j.source_type = 'sales_invoice' AND s.id = j.source_id
		LEFT JOIN sales_credit_notes n ON j.source_type = 'sales_credit_note' AND n.id = j.source_id
		LEFT JOIN purchase_invoices p ON j.source_type = 'purchase_invoice' AND p.id = j.source_id
		LEFT JOIN issued_documents d ON d.doc_type = j.source_type AND d.doc_id = j.source_id
		LEFT JOIN vouchers v ON v.journal_entry_id = j.id
		WHERE j.date BETWEEN ? AND ? ORDER BY j.date, j.id, v.id`,
		[]any{period.FromDate, period.ToDate}, func(rows *sql.Rows) error {
			var id, number int64
			var source, attachment, size sql.NullInt64
			var date, sourceType, document, issuedHash, support, filename, mimeType, hash string
			if err := rows.Scan(&id, &number, &date, &sourceType, &source, &document, &issuedHash, &support,
				&attachment, &filename, &mimeType, &size, &hash); err != nil {
				return err
			}
			return c.row(decimal(id), decimal(number), booksSeries, date, booksText(sourceType), nullableInt(source), booksText(document),
				booksText(issuedHash), booksText(support), nullableInt(attachment), booksText(filename), booksText(mimeType), nullableInt(size), booksText(hash))
		})
}

func writeBooksVAT(ctx context.Context, q ledger.Querier, c *booksCSV, period booksPeriod) error {
	return writeBooksQuery(ctx, q, `
		SELECT t.id, t.journal_entry_id, t.source_type, t.source_id, t.line_id, t.role, t.treatment, t.jurisdiction,
		       t.rate_bp, t.tax_date, t.base_cents, t.vat_cents, t.deductible_cents, t.adjustment_of
		FROM journal_entries j JOIN tax_events t ON t.journal_entry_id = j.id
		WHERE j.date BETWEEN ? AND ? ORDER BY j.date, j.id, t.id`,
		[]any{period.FromDate, period.ToDate}, func(rows *sql.Rows) error {
			var e ledger.TaxEvent
			var adjustment sql.NullInt64
			if err := rows.Scan(&e.ID, &e.JournalEntryID, &e.SourceType, &e.SourceID, &e.LineID, &e.Role, &e.Treatment, &e.Jurisdiction,
				&e.RateBP, &e.TaxDate, &e.BaseCents, &e.VATCents, &e.DeductibleCents, &adjustment); err != nil {
				return err
			}
			return c.row(decimal(e.ID), decimal(e.JournalEntryID), e.SourceType, decimal(e.SourceID), decimal(e.LineID), e.Role,
				booksText(e.Treatment), e.Jurisdiction, strconv.Itoa(e.RateBP), e.TaxDate, decimal(e.BaseCents), decimal(e.VATCents),
				decimal(e.DeductibleCents), nullableInt(adjustment))
		})
}
