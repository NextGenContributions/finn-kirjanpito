package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Credit note scopes and purposes.
const (
	CreditScopeFull    = "full"
	CreditScopePartial = "partial"
	// CreditPurposeCommercial is a later commercial change (return, discount,
	// cancellation): reported in the credit note's own tax period.
	CreditPurposeCommercial = "commercial"
	// CreditPurposeErrorCorrection corrects an erroneous original: reported in
	// the original's tax period, which must still be open.
	CreditPurposeErrorCorrection = "error_correction"
)

var (
	// ErrCreditNoteNotFound indicates no credit note matched the ID.
	ErrCreditNoteNotFound = errors.New("credit note not found")
	// ErrInvalidCreditNote indicates malformed credit note input.
	ErrInvalidCreditNote = errors.New("invalid credit note")
	// ErrCreditReasonRequired indicates a credit note without a reason.
	ErrCreditReasonRequired = errors.New("a credit note requires a reason")
	// ErrCreditExceedsRemaining indicates a credit larger than what remains creditable.
	ErrCreditExceedsRemaining = errors.New("credit exceeds the remaining creditable amount")
	// ErrNothingToCredit indicates an invoice with nothing left to credit.
	ErrNothingToCredit = errors.New("nothing remains to be credited on this invoice")
	// ErrCreditStale indicates the invoice was credited after the caller loaded it.
	ErrCreditStale = errors.New("the invoice was credited meanwhile; reload the remaining amounts and retry")
	// ErrCreditDateLocked indicates a credit note dated in a locked period.
	ErrCreditDateLocked = errors.New("the credit note date or tax point is in a locked period; date a commercial credit in an open period " +
		"(it is reported in its own period and the original stays untouched), or correct an error in the confirmed period with a replacement VAT return")
	// ErrReplacementReturnRequired indicates an error correction of an original whose VAT period is filed.
	ErrReplacementReturnRequired = errors.New("the original invoice's VAT return is confirmed: an error correction belongs to that period " +
		"and requires a replacement VAT return (controlled reopen of the confirmed return and a correction revision); a commercial credit can instead be dated in an open period")
	// ErrPartialCreditLegacy indicates a partial credit of an invoice issued before line tax facts.
	ErrPartialCreditLegacy = errors.New("invoices issued before line tax facts can only be credited in full")
)

// CreditNoteLineInput credits one original line, either by a returned
// quantity at the original unit price or by a gross amount (price reduction)
// split at the original rate. Both are positive magnitudes.
type CreditNoteLineInput struct {
	InvoiceLineID int64
	QtyMilli      int64
	GrossCents    int64
}

// CreditNoteInput describes a credit note against an issued sales invoice.
type CreditNoteInput struct {
	// Date is the credit note date; empty means today.
	Date string
	// VATDate is the credit's tax point; empty means Date for a commercial
	// credit and the original tax point for an error correction.
	VATDate string
	Reason  string
	// Scope is full (credit everything that remains) or partial (Lines).
	Scope string
	// Purpose is commercial (default) or error_correction.
	Purpose string
	Lines   []CreditNoteLineInput
	// ExpectedRemainingGrossCents guards against double submission: when set,
	// it must equal the invoice's remaining creditable gross.
	ExpectedRemainingGrossCents *int64
}

// CreditNote is a stored sales_credit_notes row.
type CreditNote struct {
	ID              int64  `json:"id"`
	Number          string `json:"number"`
	InvoiceID       int64  `json:"invoice_id"`
	InvoiceNumber   string `json:"invoice_number"`
	InvoiceDate     string `json:"invoice_date"`
	CustomerName    string `json:"customer_name"`
	Date            string `json:"date"`
	VATDate         string `json:"vat_date"`
	Purpose         string `json:"purpose"`
	Scope           string `json:"scope"`
	Reason          string `json:"reason"`
	TotalNetCents   int64  `json:"total_net_cents"`
	TotalVATCents   int64  `json:"total_vat_cents"`
	TotalGrossCents int64  `json:"total_gross_cents"`
	JournalEntryID  int64  `json:"journal_entry_id"`
	LegacyReversal  bool   `json:"legacy_reversal"`
	CreatedBy       *int64 `json:"created_by,omitempty"`
	CreatedAt       string `json:"created_at"`
	Deliveries      int    `json:"deliveries"`

	PaymentReference string `json:"payment_reference,omitempty"`
	RFReference      string `json:"rf_reference,omitempty"`
}

// Delivered reports whether at least one delivery was recorded.
func (c CreditNote) Delivered() bool { return c.Deliveries > 0 }

// CreditNoteLine is a stored sales_credit_note_lines row (amounts are negative).
type CreditNoteLine struct {
	ID             int64       `json:"id"`
	CreditNoteID   int64       `json:"credit_note_id"`
	InvoiceLineID  int64       `json:"invoice_line_id"`
	Description    string      `json:"description"`
	QtyMilli       int64       `json:"qty_milli"`
	UnitPriceCents int64       `json:"unit_price_cents"`
	VATRateBP      int         `json:"vat_rate_bp"`
	VATCode        tax.VATCode `json:"vat_code"`
	ExemptGrounds  string      `json:"exempt_grounds,omitempty"`
	NetCents       int64       `json:"net_cents"`
	VATCents       int64       `json:"vat_cents"`
	GrossCents     int64       `json:"gross_cents"`
}

// CreditNoteDetail pairs a credit note with its lines.
type CreditNoteDetail struct {
	CreditNote
	Lines []CreditNoteLine
}

// CreditableLine is an original invoice line with what remains creditable.
type CreditableLine struct {
	SalesLine
	RemainingQtyMilli   int64 `json:"remaining_qty_milli"`
	RemainingNetCents   int64 `json:"remaining_net_cents"`
	RemainingVATCents   int64 `json:"remaining_vat_cents"`
	RemainingGrossCents int64 `json:"remaining_gross_cents"`
}

// Credited reports whether nothing of the line's value remains.
func (l CreditableLine) Credited() bool { return l.RemainingGrossCents == 0 }

// CreditableLines returns the invoice lines with their remaining creditable
// quantity and amounts (original line plus all credit note lines).
func CreditableLines(ctx context.Context, q ledger.Querier, invoiceID int64) ([]CreditableLine, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT l.id, l.invoice_id, l.description, l.qty_milli, l.unit_price_cents, l.vat_rate_bp, l.vat_code,
		        l.exempt_grounds, l.net_cents, l.vat_cents, l.gross_cents,
		        l.qty_milli + COALESCE(SUM(c.qty_milli), 0), l.net_cents + COALESCE(SUM(c.net_cents), 0),
		        l.vat_cents + COALESCE(SUM(c.vat_cents), 0), l.gross_cents + COALESCE(SUM(c.gross_cents), 0)
		 FROM sales_invoice_lines l
		 LEFT JOIN sales_credit_note_lines c ON c.invoice_line_id = l.id
		 WHERE l.invoice_id = ?
		 GROUP BY l.id ORDER BY l.id`, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("query creditable lines: %w", err)
	}
	defer rows.Close()
	var out []CreditableLine
	for rows.Next() {
		var l CreditableLine
		if scanErr := rows.Scan(&l.ID, &l.InvoiceID, &l.Description, &l.QtyMilli, &l.UnitPriceCents, &l.VATRateBP, &l.VATCode,
			&l.ExemptGrounds, &l.NetCents, &l.VATCents, &l.GrossCents,
			&l.RemainingQtyMilli, &l.RemainingNetCents, &l.RemainingVATCents, &l.RemainingGrossCents); scanErr != nil {
			return nil, fmt.Errorf("scan creditable line: %w", scanErr)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate creditable lines: %w", err)
	}
	return out, nil
}

// RemainingGrossCents sums the remaining creditable gross of lines.
func RemainingGrossCents(lines []CreditableLine) int64 {
	var total int64
	for _, l := range lines {
		total += l.RemainingGrossCents
	}
	return total
}

// creditLine computes the credited (positive) quantity and amounts for one line request.
func creditLine(l CreditableLine, basis string, in CreditNoteLineInput) (qty, net, vat, gross int64, err error) {
	switch {
	case in.QtyMilli < 0 || in.GrossCents < 0 || (in.QtyMilli > 0) == (in.GrossCents > 0):
		return 0, 0, 0, 0, fmt.Errorf("%w: line %d needs either a quantity or an amount to credit", ErrInvalidCreditNote, l.ID)
	case in.QtyMilli > 0:
		if in.QtyMilli > l.RemainingQtyMilli {
			return 0, 0, 0, 0, fmt.Errorf("%w: line %d quantity %d exceeds remaining %d (milli)", ErrCreditExceedsRemaining, l.ID, in.QtyMilli, l.RemainingQtyMilli)
		}
		if in.QtyMilli == l.RemainingQtyMilli {
			// The last units take the exact remainder, so rounding never leaves cents behind.
			return in.QtyMilli, l.RemainingNetCents, l.RemainingVATCents, l.RemainingGrossCents, nil
		}
		net, vat, gross, err = calcLineBasis(basis, in.QtyMilli, l.UnitPriceCents, l.VATRateBP)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		qty = in.QtyMilli
	default:
		if in.GrossCents > l.RemainingGrossCents {
			return 0, 0, 0, 0, fmt.Errorf("%w: line %d credit %d cents exceeds remaining %d cents", ErrCreditExceedsRemaining, l.ID, in.GrossCents, l.RemainingGrossCents)
		}
		if in.GrossCents == l.RemainingGrossCents {
			return 0, l.RemainingNetCents, l.RemainingVATCents, l.RemainingGrossCents, nil
		}
		gross = in.GrossCents
		vat = halfUpDiv(gross*int64(l.VATRateBP), 10000+int64(l.VATRateBP))
		net = gross - vat
	}
	if gross > l.RemainingGrossCents || net > l.RemainingNetCents || vat > l.RemainingVATCents {
		return 0, 0, 0, 0, fmt.Errorf("%w: line %d credit %d cents exceeds remaining %d cents", ErrCreditExceedsRemaining, l.ID, gross, l.RemainingGrossCents)
	}
	return qty, net, vat, gross, nil
}

// planCreditLines turns the request into credit note lines (negative amounts).
func planCreditLines(remaining []CreditableLine, basis string, in CreditNoteInput) ([]CreditNoteLine, error) {
	byID := map[int64]CreditableLine{}
	for _, l := range remaining {
		byID[l.ID] = l
	}
	var out []CreditNoteLine
	add := func(l CreditableLine, qty, net, vat, gross int64) {
		unit := l.UnitPriceCents
		if qty == 0 {
			// A price reduction prints its own amount in the line's price basis.
			unit = -net
			if basis == PriceBasisGross {
				unit = -gross
			}
		}
		out = append(out, CreditNoteLine{
			InvoiceLineID: l.ID, Description: l.Description, QtyMilli: -qty, UnitPriceCents: unit,
			VATRateBP: l.VATRateBP, VATCode: l.VATCode, ExemptGrounds: l.ExemptGrounds,
			NetCents: -net, VATCents: -vat, GrossCents: -gross,
		})
	}
	if in.Scope == CreditScopeFull {
		if len(in.Lines) > 0 {
			return nil, fmt.Errorf("%w: a full credit takes no line selection", ErrInvalidCreditNote)
		}
		for _, l := range remaining {
			if l.RemainingGrossCents > 0 {
				add(l, l.RemainingQtyMilli, l.RemainingNetCents, l.RemainingVATCents, l.RemainingGrossCents)
			}
		}
		return out, nil
	}
	if len(in.Lines) == 0 {
		return nil, fmt.Errorf("%w: choose at least one line to credit", ErrInvalidCreditNote)
	}
	seen := map[int64]bool{}
	for _, li := range in.Lines {
		l, ok := byID[li.InvoiceLineID]
		if !ok {
			return nil, fmt.Errorf("%w: line %d is not on this invoice", ErrInvalidCreditNote, li.InvoiceLineID)
		}
		if seen[l.ID] {
			return nil, fmt.Errorf("%w: line %d is listed twice", ErrInvalidCreditNote, l.ID)
		}
		seen[l.ID] = true
		qty, net, vat, gross, err := creditLine(l, basis, li)
		if err != nil {
			return nil, err
		}
		if gross == 0 && net == 0 && vat == 0 {
			return nil, fmt.Errorf("%w: line %d credit rounds to zero", ErrInvalidCreditNote, l.ID)
		}
		add(l, qty, net, vat, gross)
	}
	return out, nil
}

// IssueCreditNote issues a numbered credit note (YYYY-CNNNN, own sequence)
// linked to an issued sales invoice. The original invoice, its lines, its
// journal entry and its frozen copy are never rewritten: the credit posts its
// own entry (Dr income, Dr 2960, Cr 1700) dated on the credit note, with tax
// events at the original line rates and treatments dated on the credit's tax
// point. The original's status becomes credited when nothing remains, else its
// credit status becomes partial.
//
// A commercial credit can be dated in any open period even when the original's
// period is filed or locked. An error correction stays in the original's VAT
// period and is refused with ErrReplacementReturnRequired once that period is
// filed. A credit dated in a locked period returns ErrCreditDateLocked.
func IssueCreditNote(ctx context.Context, db *sql.DB, invoiceID int64, in CreditNoteInput, userID *int64) (CreditNoteDetail, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return CreditNoteDetail{}, fmt.Errorf("begin credit note: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	note, err := issueCreditNote(ctx, tx, invoiceID, in, userID)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return CreditNoteDetail{}, fmt.Errorf("commit credit note: %w", err)
	}
	return note, nil
}

func normalizeCreditInput(in CreditNoteInput, inv SalesInvoiceDetail, legacy bool) (CreditNoteInput, error) {
	in.Date, in.VATDate = strings.TrimSpace(in.Date), strings.TrimSpace(in.VATDate)
	in.Reason, in.Scope, in.Purpose = strings.TrimSpace(in.Reason), strings.TrimSpace(in.Scope), strings.TrimSpace(in.Purpose)
	if in.Reason == "" {
		return in, ErrCreditReasonRequired
	}
	if in.Scope == "" {
		in.Scope = CreditScopeFull
		if len(in.Lines) > 0 {
			in.Scope = CreditScopePartial
		}
	}
	if in.Scope != CreditScopeFull && in.Scope != CreditScopePartial {
		return in, fmt.Errorf("%w: scope %q", ErrInvalidCreditNote, in.Scope)
	}
	if in.Purpose == "" {
		in.Purpose = CreditPurposeCommercial
	}
	if in.Purpose != CreditPurposeCommercial && in.Purpose != CreditPurposeErrorCorrection {
		return in, fmt.Errorf("%w: purpose %q", ErrInvalidCreditNote, in.Purpose)
	}
	if in.Date == "" {
		in.Date = time.Now().Format(time.DateOnly)
	}
	if !validDate(in.Date) {
		return in, ledger.ErrInvalidDate
	}
	if in.Date < inv.Date {
		return in, fmt.Errorf("%w: credit note date %s precedes the invoice date %s", ErrInvalidCreditNote, in.Date, inv.Date)
	}
	if legacy {
		// A legacy credit reverses the original entry on the credit note date.
		if in.Scope != CreditScopeFull {
			return in, ErrPartialCreditLegacy
		}
		if in.VATDate != "" && in.VATDate != in.Date {
			return in, fmt.Errorf("%w: a credit of an invoice issued before line tax facts uses the credit note date as its tax point", ErrInvalidCreditNote)
		}
		in.VATDate = in.Date
	}
	if in.VATDate == "" {
		in.VATDate = in.Date
		if in.Purpose == CreditPurposeErrorCorrection {
			in.VATDate = inv.VATDate
		}
	}
	return in, nil
}

// checkCreditTaxPoint applies the liability window, the original tax point
// and, for error corrections, the original's VAT period and filing state.
func checkCreditTaxPoint(ctx context.Context, tx *sql.Tx, inv SalesInvoiceDetail, in CreditNoteInput, lines []CreditNoteLine) error {
	cal, err := tax.LoadCalendar(ctx, tx)
	if err != nil {
		return err
	}
	needsLiability := false
	for _, l := range lines {
		switch l.VATCode {
		case tax.CodeNotVATLiable, tax.CodeExempt, tax.CodeOutOfScope:
		default:
			needsLiability = true
		}
	}
	if err = cal.CheckTaxDate(in.VATDate, needsLiability); err != nil {
		return err
	}
	if in.VATDate < inv.VATDate {
		return fmt.Errorf("%w: credit tax point %s precedes the invoice tax point %s", ErrInvalidVATDate, in.VATDate, inv.VATDate)
	}
	if in.Purpose != CreditPurposeErrorCorrection {
		return nil
	}
	origDate, _ := time.Parse(time.DateOnly, inv.VATDate)
	creditDate, _ := time.Parse(time.DateOnly, in.VATDate)
	period, err := tax.PeriodForDate(cal.VATPeriod, origDate)
	if err != nil {
		return err
	}
	for _, month := range period.Months {
		locks, lockErr := ledger.ActiveLocks(ctx, tx, month)
		if lockErr != nil {
			return lockErr
		}
		for _, l := range locks {
			if l.Reason == ledger.LockVATFiling {
				return fmt.Errorf("%w (period %s)", ErrReplacementReturnRequired, period.Code)
			}
		}
	}
	if same, _ := tax.PeriodForDate(cal.VATPeriod, creditDate); same.Code != period.Code {
		return fmt.Errorf("%w: an error correction keeps the original VAT period %s; tax point %s is outside it", ErrInvalidVATDate, period.Code, in.VATDate)
	}
	return nil
}

// wrapCreditLock adds the credit workflow guidance to a lock refusal.
func wrapCreditLock(err error) error {
	if errors.Is(err, ledger.ErrPeriodLocked) {
		return fmt.Errorf("%w: %w", ErrCreditDateLocked, err)
	}
	return err
}

func issueCreditNote(ctx context.Context, tx *sql.Tx, invoiceID int64, in CreditNoteInput, userID *int64) (CreditNoteDetail, error) {
	inv, err := getSalesInvoiceInTx(ctx, tx, invoiceID)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	switch {
	case inv.Opening():
		return CreditNoteDetail{}, ledger.ErrOpeningItem
	case inv.Status == "credited":
		return CreditNoteDetail{}, fmt.Errorf("%w: invoice %s is already fully credited", ErrInvalidStatusTransition, inv.Number)
	case inv.Status == "paid":
		return CreditNoteDetail{}, fmt.Errorf("%w: invoice %s is paid; undo the payment before crediting it (refunds are not supported)", ErrInvalidStatusTransition, inv.Number)
	case inv.Status != "sent" || inv.JournalEntryID == nil:
		return CreditNoteDetail{}, fmt.Errorf("%w: only issued invoices can be credited", ErrInvalidStatusTransition)
	}
	var events []ledger.TaxEvent
	if !inv.Legacy() {
		if events, err = ledger.ListTaxEvents(ctx, tx, ledger.TaxSourceSalesInvoice, invoiceID); err != nil {
			return CreditNoteDetail{}, err
		}
	}
	legacy := len(events) == 0
	in, err = normalizeCreditInput(in, inv, legacy)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	remaining, err := CreditableLines(ctx, tx, invoiceID)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	remainingGross := RemainingGrossCents(remaining)
	if in.ExpectedRemainingGrossCents != nil && *in.ExpectedRemainingGrossCents != remainingGross {
		return CreditNoteDetail{}, fmt.Errorf("%w: expected %d cents remaining, %d remain", ErrCreditStale, *in.ExpectedRemainingGrossCents, remainingGross)
	}
	if remainingGross <= 0 {
		return CreditNoteDetail{}, ErrNothingToCredit
	}
	lines, err := planCreditLines(remaining, inv.PriceBasis, in)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	if len(lines) == 0 {
		return CreditNoteDetail{}, ErrNothingToCredit
	}
	if linkErr := ledger.CheckAssetSourceCorrection(ctx, tx, *inv.JournalEntryID); linkErr != nil {
		return CreditNoteDetail{}, linkErr
	}
	for _, line := range lines {
		if linkErr := ledger.CheckAccrualSourceCorrection(ctx, tx, *inv.JournalEntryID, line.InvoiceLineID); linkErr != nil {
			return CreditNoteDetail{}, linkErr
		}
	}
	if inv.PaidCents > 0 {
		var credit int64
		for _, l := range lines {
			credit += l.GrossCents
		}
		if credit < 0 {
			credit = -credit
		}
		if credit > inv.OutstandingGrossCents() {
			return CreditNoteDetail{}, fmt.Errorf("%w: %d cents are already paid, so at most %d cents can be credited; undo a payment allocation first (refunds are not supported)",
				ErrCreditExceedsRemaining, inv.PaidCents, inv.OutstandingGrossCents())
		}
	}
	if !legacy {
		// The legacy reversal applies its own tax date check.
		if err = checkCreditTaxPoint(ctx, tx, inv, in, lines); err != nil {
			return CreditNoteDetail{}, err
		}
	}
	if _, lockErr := ledger.CheckPostingDate(ctx, tx, in.Date, ledger.Impact{VAT: true, Result: true}); lockErr != nil {
		return CreditNoteDetail{}, wrapCreditLock(lockErr)
	}
	if in.VATDate != in.Date {
		if _, lockErr := ledger.CheckPostingDate(ctx, tx, in.VATDate, ledger.Impact{VAT: true}); lockErr != nil {
			return CreditNoteDetail{}, wrapCreditLock(lockErr)
		}
	}

	var net, vat, gross int64
	for _, l := range lines {
		net, vat, gross = net+l.NetCents, vat+l.VATCents, gross+l.GrossCents
	}
	comp, err := LoadCompanyProfile(ctx, tx)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	year, _ := time.Parse(time.DateOnly, in.Date)
	number, err := AllocateCreditNoteNumber(ctx, tx, year.Year())
	if err != nil {
		return CreditNoteDetail{}, err
	}
	note := CreditNoteDetail{CreditNote: CreditNote{
		Number: number, InvoiceID: inv.ID, InvoiceNumber: inv.Number, InvoiceDate: inv.Date, CustomerName: inv.CustomerName,
		Date: in.Date, VATDate: in.VATDate, Purpose: in.Purpose, Scope: in.Scope, Reason: in.Reason,
		TotalNetCents: net, TotalVATCents: vat, TotalGrossCents: gross, LegacyReversal: legacy, CreatedBy: userID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}, Lines: lines}

	origDoc, origErr := GetIssuedDocument(ctx, tx, DocTypeSalesInvoice, inv.ID)
	if origErr != nil && !errors.Is(origErr, ErrNoIssuedDocument) {
		return CreditNoteDetail{}, origErr
	}
	var orig *IssuedDocument
	if origErr == nil {
		orig = &origDoc
	}
	snap, err := buildCreditSnapshot(inv, orig, comp, note, remainingGross)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	legacyCredit := inv.Legacy() && note.LegacyReversal && orig == nil
	if err = validateSnapshot(snap, legacyCredit); err != nil {
		return CreditNoteDetail{}, err
	}

	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) + 1 FROM sales_credit_notes`).Scan(&note.ID); err != nil {
		return CreditNoteDetail{}, fmt.Errorf("allocate credit note id: %w", err)
	}
	if legacy {
		note.JournalEntryID, err = tax.ReverseManagedEntry(ctx, tx, *inv.JournalEntryID, in.Date, userID,
			fmt.Sprintf("Credit note %s for invoice %s — %s", number, inv.Number, in.Reason), ledger.SourceSalesInvoice)
		if errors.Is(err, ledger.ErrPeriodLocked) {
			// The legacy path reverses the original entry, which changes its own period.
			return CreditNoteDetail{}, fmt.Errorf("%w: %w", ErrReplacementReturnRequired, err)
		}
	} else {
		note.JournalEntryID, err = postCreditNote(ctx, tx, inv, note, events, userID)
		err = wrapCreditLock(err)
	}
	if err != nil {
		return CreditNoteDetail{}, err
	}

	legacyFlag := 0
	if legacy {
		legacyFlag = 1
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO sales_credit_notes (id, number, invoice_id, date, vat_date, purpose, scope, reason,
			total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, legacy_reversal, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		note.ID, note.Number, note.InvoiceID, note.Date, note.VATDate, note.Purpose, note.Scope, note.Reason,
		note.TotalNetCents, note.TotalVATCents, note.TotalGrossCents, note.JournalEntryID, legacyFlag, userID, note.CreatedAt); err != nil {
		return CreditNoteDetail{}, fmt.Errorf("insert credit note: %w", err)
	}
	for i := range note.Lines {
		l := &note.Lines[i]
		l.CreditNoteID = note.ID
		res, insErr := tx.ExecContext(ctx,
			`INSERT INTO sales_credit_note_lines (credit_note_id, invoice_line_id, description, qty_milli, unit_price_cents,
				vat_rate_bp, vat_code, exempt_grounds, net_cents, vat_cents, gross_cents)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			l.CreditNoteID, l.InvoiceLineID, l.Description, l.QtyMilli, l.UnitPriceCents,
			l.VATRateBP, l.VATCode, l.ExemptGrounds, l.NetCents, l.VATCents, l.GrossCents)
		if insErr != nil {
			if strings.Contains(insErr.Error(), "exceeds the remaining") {
				return CreditNoteDetail{}, fmt.Errorf("%w (line %d)", ErrCreditExceedsRemaining, l.InvoiceLineID)
			}
			return CreditNoteDetail{}, fmt.Errorf("insert credit note line: %w", insErr)
		}
		if l.ID, err = res.LastInsertId(); err != nil {
			return CreditNoteDetail{}, fmt.Errorf("credit note line id: %w", err)
		}
		snap.Lines[i].LineID = l.ID
	}
	ref, err := assignPaymentReference(ctx, tx, comp.PaymentReferenceBase, "", nil, &note.ID)
	if err != nil {
		return CreditNoteDetail{}, err
	}
	note.PaymentReference, note.RFReference = ref.Reference, ref.RFReference
	snap.Payment = &ref
	if _, err = freezeDocument(ctx, tx, snap, note.ID, userID, legacyCredit); err != nil {
		return CreditNoteDetail{}, err
	}

	status, creditStatus := "sent", CreditScopePartial
	if remainingGross+gross == 0 {
		status, creditStatus = "credited", CreditScopeFull
	} else if inv.PaidCents > 0 && inv.OutstandingGrossCents()+gross == 0 {
		// Credit notes are negative: this one settles what the payments left.
		status = "paid"
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sales_invoices SET status = ?, credit_status = ? WHERE id = ?`, status, creditStatus, inv.ID); err != nil {
		return CreditNoteDetail{}, fmt.Errorf("update credited invoice: %w", err)
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "sales_invoice_credited", "sales_invoices", &inv.ID,
		fmt.Sprintf("%s by %s (%s, %s): %s", inv.Number, number, in.Scope, in.Purpose, in.Reason)); err != nil {
		return CreditNoteDetail{}, err
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "credit_note_issued", "sales_credit_notes", &note.ID,
		fmt.Sprintf("%s for %s, gross %d", number, inv.Number, gross)); err != nil {
		return CreditNoteDetail{}, err
	}
	return note, nil
}

// postCreditNote posts Dr income (net per line account), Dr 2960 (VAT) and
// Cr 1700 (gross), with one signed tax event per credited line adjusting the
// original line's event at its original rate and treatment.
func postCreditNote(ctx context.Context, tx *sql.Tx, inv SalesInvoiceDetail, note CreditNoteDetail, events []ledger.TaxEvent, userID *int64) (int64, error) {
	original := map[int64]ledger.TaxEvent{}
	for _, ev := range events {
		if ev.AdjustmentOf == nil && ev.Role == ledger.TaxRoleOutput {
			original[ev.LineID] = ev
		}
	}
	lineAccounts := make(map[int64]int64, len(inv.Lines))
	for _, l := range inv.Lines {
		lineAccounts[l.ID] = l.AccountID
	}
	debits := map[int64]int64{}
	var vatTotal int64
	taxEvents := make([]ledger.TaxEventInput, 0, len(note.Lines))
	for _, l := range note.Lines {
		ev, ok := original[l.InvoiceLineID]
		if !ok {
			return 0, fmt.Errorf("%w: no original tax event for line %d", ledger.ErrInvalidTaxEvent, l.InvoiceLineID)
		}
		acc, err := salesLineAccount(ctx, tx, lineAccounts[l.InvoiceLineID], l.VATCode)
		if err != nil {
			return 0, err
		}
		debits[acc.ID] -= l.NetCents
		vatTotal -= l.VATCents
		origID := ev.ID
		taxEvents = append(taxEvents, ledger.TaxEventInput{
			SourceType: ledger.TaxSourceSalesInvoice, SourceID: inv.ID, LineID: l.InvoiceLineID,
			Role: ev.Role, Treatment: ev.Treatment, Jurisdiction: ev.Jurisdiction, RateBP: ev.RateBP,
			TaxDate: note.VATDate, BaseCents: l.NetCents, VATCents: l.VATCents, Adjusts: &origID,
		})
	}
	acc1700, err := ledger.RequirePostingAccount(ctx, tx, "1700")
	if err != nil {
		return 0, err
	}
	var postings []ledger.PostingInput
	for _, id := range sortedAccountIDs(debits) {
		if debits[id] <= 0 {
			continue
		}
		postings = append(postings, ledger.PostingInput{AccountID: id, DebitCents: debits[id], Description: note.Number})
	}
	if vatTotal > 0 {
		acc2960, accErr := ledger.RequirePostingAccount(ctx, tx, "2960")
		if accErr != nil {
			return 0, accErr
		}
		postings = append(postings, ledger.PostingInput{AccountID: acc2960.ID, DebitCents: vatTotal, Description: note.Number})
	}
	postings = append(postings, ledger.PostingInput{AccountID: acc1700.ID, CreditCents: -note.TotalGrossCents, Description: note.Number + " " + inv.CustomerName})
	srcID := note.ID
	return ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        note.Date,
		Description: fmt.Sprintf("Credit note %s for invoice %s — %s", note.Number, inv.Number, inv.CustomerName),
		Memo:        note.Reason,
		SourceType:  ledger.SourceSalesCreditNote,
		SourceID:    &srcID,
		CreatedBy:   userID,
		Lines:       postings,
		TaxEvents:   taxEvents,
	})
}

// buildCreditSnapshot freezes the credit note: seller as of now, buyer from the
// original's frozen copy (or the current contact for invoices issued before
// snapshots), original scenario, rates, treatments and legal wording.
func buildCreditSnapshot(inv SalesInvoiceDetail, orig *IssuedDocument, comp CompanyProfile, note CreditNoteDetail, remainingBefore int64) (DocumentSnapshot, error) {
	s := DocumentSnapshot{
		SchemaVersion: SnapshotSchemaVersion, DocType: DocTypeSalesCreditNote,
		RenderVersion: RenderVersion, WordingVersion: WordingVersion, Lang: DocumentLang, Currency: DocumentCurrency,
		Number: note.Number, Date: note.Date, SupplyDate: supplyDateOf(inv.SupplyDate, inv.VATDate), TaxPoint: note.VATDate,
		PriceBasis: inv.PriceBasis, VATScenario: inv.VATScenario, VATScopeReason: inv.VATScopeReason,
		SellerVATLiable: inv.VATScopeReason == "", Seller: sellerSnapshot(comp), FrozenAt: note.CreatedAt,
		TotalNetCents: note.TotalNetCents, TotalVATCents: note.TotalVATCents, TotalGrossCents: note.TotalGrossCents,
		Credit: &CreditReference{
			InvoiceID: inv.ID, Number: inv.Number, Date: inv.Date, TaxPoint: inv.VATDate,
			Reason: note.Reason, Purpose: note.Purpose, Scope: note.Scope,
			OriginalGross: inv.TotalGrossCents, RemainingBefore: remainingBefore,
		},
	}
	if inv.Legacy() && inv.VATScopeReason == "" {
		s.SellerVATLiable = inv.TotalVATCents > 0 || comp.Calendar().VATLiable(inv.Date)
		if !s.SellerVATLiable {
			s.VATScopeReason = "not_registered"
		}
	}
	if orig != nil {
		o, err := orig.Snapshot()
		if err != nil {
			return DocumentSnapshot{}, err
		}
		s.Buyer, s.BuyerSource = o.Buyer, BuyerFromOriginalSnapshot
		s.SupplyDate = o.SupplyDate
		s.Credit.OriginalFrozen, s.Credit.OriginalSHA256 = true, orig.SnapshotSHA256
	} else {
		s.Buyer, s.BuyerSource = buyerSnapshot(inv.CustomerName, inv.Contact)
		if inv.Contact != nil {
			s.BuyerSource = BuyerFromCurrentContact
		}
	}
	units := make(map[int64]string, len(inv.Lines))
	for _, l := range inv.Lines {
		units[l.ID] = l.Unit
	}
	for _, l := range note.Lines {
		s.Lines = append(s.Lines, LineSnapshot{
			LineID: l.ID, InvoiceLineID: l.InvoiceLineID, Description: l.Description, QtyMilli: l.QtyMilli,
			Unit:           units[l.InvoiceLineID],
			UnitPriceCents: l.UnitPriceCents, VATRateBP: l.VATRateBP, VATCode: string(l.VATCode), ExemptGrounds: l.ExemptGrounds,
			NetCents: l.NetCents, VATCents: l.VATCents, GrossCents: l.GrossCents,
		})
	}
	s.VATBreakdown = breakdownOf(s.Lines)
	if inv.Legacy() {
		inv.VATScopeReason = s.VATScopeReason
		s.LegalNotes = legacyLegalNotes(inv, s.SellerVATLiable)
	} else {
		s.LegalNotes = legalNotesFor(s.Lines, s.VATScopeReason)
	}
	return s, nil
}

const creditNoteColumns = `c.id, c.number, c.invoice_id, COALESCE(s.number, ''), s.date, s.customer_name, c.date, c.vat_date,
	c.purpose, c.scope, c.reason, c.total_net_cents, c.total_vat_cents, c.total_gross_cents, c.journal_entry_id,
	c.legacy_reversal, c.created_by, c.created_at,
	(SELECT COUNT(*) FROM document_deliveries dd WHERE dd.doc_type = 'sales_credit_note' AND dd.doc_id = c.id),
	COALESCE((SELECT r.reference FROM sales_payment_references r WHERE r.credit_note_id = c.id), ''),
	COALESCE((SELECT r.rf_reference FROM sales_payment_references r WHERE r.credit_note_id = c.id), '')`

func scanCreditNote(scan func(...any) error, c *CreditNote) error {
	var legacy int
	var by sql.NullInt64
	if err := scan(&c.ID, &c.Number, &c.InvoiceID, &c.InvoiceNumber, &c.InvoiceDate, &c.CustomerName, &c.Date, &c.VATDate,
		&c.Purpose, &c.Scope, &c.Reason, &c.TotalNetCents, &c.TotalVATCents, &c.TotalGrossCents, &c.JournalEntryID,
		&legacy, &by, &c.CreatedAt, &c.Deliveries, &c.PaymentReference, &c.RFReference); err != nil {
		return err
	}
	c.LegacyReversal = legacy == 1
	if by.Valid {
		v := by.Int64
		c.CreatedBy = &v
	}
	return nil
}

// ListCreditNotes lists credit notes newest first; invoiceID > 0 limits them to one invoice.
func ListCreditNotes(ctx context.Context, q ledger.Querier, invoiceID int64) ([]CreditNote, error) {
	query := `SELECT ` + creditNoteColumns + ` FROM sales_credit_notes c JOIN sales_invoices s ON s.id = c.invoice_id`
	var args []any
	if invoiceID > 0 {
		query += ` WHERE c.invoice_id = ?`
		args = append(args, invoiceID)
	}
	query += ` ORDER BY c.date DESC, c.id DESC`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list credit notes: %w", err)
	}
	defer rows.Close()
	var out []CreditNote
	for rows.Next() {
		var c CreditNote
		if scanErr := scanCreditNote(rows.Scan, &c); scanErr != nil {
			return nil, fmt.Errorf("scan credit note: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate credit notes: %w", err)
	}
	return out, nil
}

// GetCreditNote loads a credit note with its lines.
func GetCreditNote(ctx context.Context, q ledger.Querier, id int64) (CreditNoteDetail, error) {
	var d CreditNoteDetail
	err := scanCreditNote(q.QueryRowContext(ctx, `SELECT `+creditNoteColumns+`
		FROM sales_credit_notes c JOIN sales_invoices s ON s.id = c.invoice_id WHERE c.id = ?`, id).Scan, &d.CreditNote)
	if errors.Is(err, sql.ErrNoRows) {
		return CreditNoteDetail{}, ErrCreditNoteNotFound
	}
	if err != nil {
		return CreditNoteDetail{}, fmt.Errorf("get credit note %d: %w", id, err)
	}
	rows, err := q.QueryContext(ctx,
		`SELECT id, credit_note_id, invoice_line_id, description, qty_milli, unit_price_cents, vat_rate_bp, vat_code,
		        exempt_grounds, net_cents, vat_cents, gross_cents
		 FROM sales_credit_note_lines WHERE credit_note_id = ? ORDER BY id`, id)
	if err != nil {
		return CreditNoteDetail{}, fmt.Errorf("query credit note lines: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var l CreditNoteLine
		if scanErr := rows.Scan(&l.ID, &l.CreditNoteID, &l.InvoiceLineID, &l.Description, &l.QtyMilli, &l.UnitPriceCents,
			&l.VATRateBP, &l.VATCode, &l.ExemptGrounds, &l.NetCents, &l.VATCents, &l.GrossCents); scanErr != nil {
			return CreditNoteDetail{}, fmt.Errorf("scan credit note line: %w", scanErr)
		}
		d.Lines = append(d.Lines, l)
	}
	if err := rows.Err(); err != nil {
		return CreditNoteDetail{}, fmt.Errorf("iterate credit note lines: %w", err)
	}
	return d, nil
}
