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

// OpeningRequest posts the staged draft (Input nil) or the given payload.
// ExpectedDigest is the digest of the reviewed preview.
type OpeningRequest struct {
	Input          *ledger.OpeningInput
	ExpectedDigest string
	// Replace confirms that a different posted opening is reversed and replaced.
	Replace bool
	Reason  string
}

// OpeningResult describes a posting.
type OpeningResult struct {
	Opening ledger.Opening `json:"opening"`
	EntryID int64          `json:"entry_id"`
	// AlreadyPosted: the same payload was posted before; nothing was written.
	AlreadyPosted bool `json:"already_posted"`
	// ReplacedID is the opening this posting replaced, if any.
	ReplacedID     *int64  `json:"replaced_id,omitempty"`
	ReversalID     *int64  `json:"reversal_entry_id,omitempty"`
	ReceivableIDs  []int64 `json:"receivable_invoice_ids"`
	PayableIDs     []int64 `json:"payable_invoice_ids"`
	AssetIDs       []int64 `json:"asset_ids"`
	ReceivableSumC int64   `json:"receivables_cents"`
	PayableSumC    int64   `json:"payables_cents"`
}

// OpeningItem is one open item created by an opening.
type OpeningItem struct {
	Kind        string `json:"kind"`
	ID          int64  `json:"id"`
	Party       string `json:"party"`
	Reference   string `json:"reference"`
	Date        string `json:"date"`
	DueDate     string `json:"due_date"`
	AmountCents int64  `json:"amount_cents"`
	Status      string `json:"status"`
}

// Open reports whether the item is still unsettled.
func (i OpeningItem) Open() bool { return i.Status == "sent" || i.Status == "unpaid" }

// ListOpeningItems returns the open items created by opening id.
func ListOpeningItems(ctx context.Context, q ledger.Querier, openingID int64) ([]OpeningItem, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT 'receivable', id, customer_name, opening_ref, date, due_date, total_gross_cents, status FROM sales_invoices WHERE opening_id = ?
		UNION ALL
		SELECT 'payable', id, supplier_name, invoice_ref, date, due_date, total_gross_cents, status FROM purchase_invoices WHERE opening_id = ?
		ORDER BY 1 DESC, 5, 2`, openingID, openingID)
	if err != nil {
		return nil, fmt.Errorf("list opening items: %w", err)
	}
	defer rows.Close()
	out := []OpeningItem{}
	for rows.Next() {
		var it OpeningItem
		if err := rows.Scan(&it.Kind, &it.ID, &it.Party, &it.Reference, &it.Date, &it.DueDate, &it.AmountCents, &it.Status); err != nil {
			return nil, fmt.Errorf("scan opening item: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// PostOpening validates and posts opening balances in one transaction: one
// balanced entry dated the cutover (source opening), the itemised
// receivables and payables as open invoice rows marked opening, and the
// fixed assets in the register. Repeating the posted payload is a no-op; a
// different payload replaces the posted opening only with Replace and a
// reason while the cutover month is unlocked.
func PostOpening(ctx context.Context, db *sql.DB, req OpeningRequest, userID *int64) (OpeningResult, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return OpeningResult{}, fmt.Errorf("begin opening: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return OpeningResult{}, roleErr
	}

	var in ledger.OpeningInput
	if req.Input != nil {
		in = *req.Input
	} else {
		draft, draftErr := ledger.DraftOpening(ctx, tx)
		if draftErr != nil {
			return OpeningResult{}, draftErr
		}
		if draft == nil {
			return OpeningResult{}, ledger.ErrOpeningNotFound
		}
		in = draft.Input
	}
	p, err := ledger.PreviewOpening(ctx, tx, in)
	if err != nil {
		return OpeningResult{}, err
	}
	if p.AlreadyPosted {
		res := OpeningResult{Opening: *p.Active, AlreadyPosted: true}
		if p.Active.JournalEntryID != nil {
			res.EntryID = *p.Active.JournalEntryID
		}
		return res, nil
	}
	if strings.TrimSpace(req.ExpectedDigest) != p.Digest {
		return OpeningResult{}, ledger.ErrOpeningStale
	}
	// A locked posted opening is reported as needing the controlled reopen,
	// before the payload's own period_locked validation error.
	if p.Active != nil && p.Active.Status == ledger.OpeningPosted {
		if err = checkOpeningReplaceLock(ctx, tx, p.Active.CutoverDate); err != nil {
			return OpeningResult{}, err
		}
	}
	if err = p.ValidationError(); err != nil {
		return OpeningResult{}, err
	}
	if len(p.Input.Assets) > 0 {
		if freezeErr := ledger.CheckAssetRegisterDate(ctx, tx, p.Input.CutoverDate); freezeErr != nil {
			return OpeningResult{}, freezeErr
		}
	}
	reason := strings.TrimSpace(req.Reason)
	active := p.Active
	if active != nil && active.Status == ledger.OpeningPosted {
		if !req.Replace {
			return OpeningResult{}, ledger.ErrOpeningReplaceRequired
		}
		if reason == "" {
			return OpeningResult{}, ledger.ErrReasonRequired
		}
	}

	id, err := ledger.SaveOpeningDraft(ctx, tx, p.Input, userID)
	if err != nil {
		return OpeningResult{}, err
	}
	res := OpeningResult{ReceivableIDs: []int64{}, PayableIDs: []int64{}, AssetIDs: []int64{}}
	if active != nil {
		next := id
		supersedeReason := fmt.Sprintf("superseded by opening balances #%d", id)
		if active.Status == ledger.OpeningPosted {
			revID, retireErr := retireOpening(ctx, tx, *active, reason, userID)
			if retireErr != nil {
				return OpeningResult{}, retireErr
			}
			res.ReplacedID, res.ReversalID = &active.ID, &revID
			supersedeReason = reason
		}
		if err = ledger.SupersedeOpening(ctx, tx, active.ID, &next, res.ReversalID, supersedeReason); err != nil {
			return OpeningResult{}, err
		}
		// A replacement re-opens items of a period that may have been
		// reported meanwhile: it needs the whole cutover month unlocked.
		if res.ReplacedID != nil {
			if err = checkOpeningReplaceLock(ctx, tx, p.Input.CutoverDate); err != nil {
				return OpeningResult{}, err
			}
		}
	}

	srcID := id
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:             p.Input.CutoverDate,
		Description:      "Opening balances at " + p.Input.CutoverDate,
		Memo:             fmt.Sprintf("Opening balances #%d, payload %s", id, p.Digest[:12]),
		SourceType:       ledger.SourceOpening,
		SourceID:         &srcID,
		CreatedBy:        userID,
		SupportReference: p.Input.SourceNote,
		Lines:            ledger.OpeningEntryLines(p),
	})
	if err != nil {
		return OpeningResult{}, err
	}
	if err = ledger.MarkOpeningPosted(ctx, tx, id, entryID, res.ReplacedID, userID); err != nil {
		return OpeningResult{}, err
	}
	res.EntryID = entryID
	if err = createOpeningItems(ctx, tx, id, entryID, p.Input, &res); err != nil {
		return OpeningResult{}, err
	}
	action, detail := "opening_posted", fmt.Sprintf("#%d at %s, entry %d, %d receivables, %d payables, %d assets, payload %s",
		id, p.Input.CutoverDate, entryID, len(res.ReceivableIDs), len(res.PayableIDs), len(res.AssetIDs), p.Digest)
	if res.ReplacedID != nil {
		action, detail = "opening_replaced", fmt.Sprintf("%s, replaces #%d — %s", detail, *res.ReplacedID, reason)
	}
	if p.Input.NotItemised {
		detail += " — NOT ITEMISED: " + p.Input.NotItemisedAttestation
	}
	if err = ledger.WriteAudit(ctx, tx, userID, action, "opening_balances", &id, detail); err != nil {
		return OpeningResult{}, err
	}
	o, err := ledger.GetOpening(ctx, tx, id)
	if err != nil {
		return OpeningResult{}, err
	}
	res.Opening = o
	if err := tx.Commit(); err != nil {
		return OpeningResult{}, fmt.Errorf("commit opening: %w", err)
	}
	return res, nil
}

func checkOpeningReplaceLock(ctx context.Context, tx *sql.Tx, date string) error {
	_, err := ledger.CheckPostingDate(ctx, tx, date, ledger.ImpactAny)
	if le, ok := ledger.AsLockError(err); ok {
		return &ledger.ControlledReopenError{Period: le.Period, Reasons: le.Reasons}
	}
	return err
}

// retireOpening reverses a posted opening's entry on its cutover date, voids
// its unsettled open items and removes its undepreciated assets.
func retireOpening(ctx context.Context, tx *sql.Tx, old ledger.Opening, reason string, userID *int64) (int64, error) {
	if err := checkOpeningReplaceLock(ctx, tx, old.CutoverDate); err != nil {
		return 0, err
	}
	var settled int64
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM sales_invoices s WHERE opening_id = ? AND (status != 'sent' OR EXISTS (
			SELECT 1 FROM payments p WHERE p.kind = 'sales' AND p.invoice_id = s.id AND p.reversal_entry_id IS NULL))) +
		(SELECT COUNT(*) FROM purchase_invoices i WHERE opening_id = ? AND (status != 'unpaid' OR EXISTS (
			SELECT 1 FROM payments p WHERE p.kind = 'purchase' AND p.invoice_id = i.id AND p.reversal_entry_id IS NULL))) +
		(SELECT COUNT(*) FROM assets a WHERE a.opening_id=? AND (a.disposed_date IS NOT NULL OR EXISTS
			(SELECT 1 FROM asset_depreciations d WHERE d.asset_id=a.id) OR EXISTS
			(SELECT 1 FROM asset_depreciation_batches b WHERE b.end_date>=?)))`,
		old.ID, old.ID, old.ID, old.CutoverDate).Scan(&settled); err != nil {
		return 0, fmt.Errorf("check settled opening items: %w", err)
	}
	if settled > 0 {
		return 0, fmt.Errorf("%w (%d items)", ledger.ErrOpeningSettled, settled)
	}
	if old.JournalEntryID == nil {
		return 0, ledger.ErrOpeningNotFound
	}
	revID, err := tax.ReverseManagedEntry(ctx, tx, *old.JournalEntryID, old.CutoverDate, userID,
		fmt.Sprintf("Replace opening balances #%d: %s", old.ID, reason), ledger.SourceOpening)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sales_invoices SET status = 'credited' WHERE opening_id = ?`, old.ID); err != nil {
		return 0, fmt.Errorf("void opening receivables: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE purchase_invoices SET status = 'reversed' WHERE opening_id = ?`, old.ID); err != nil {
		return 0, fmt.Errorf("void opening payables: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM assets WHERE opening_id = ?`, old.ID); err != nil {
		return 0, fmt.Errorf("remove opening assets: %w", err)
	}
	return revID, nil
}

func createOpeningItems(ctx context.Context, tx *sql.Tx, openingID, entryID int64, in ledger.OpeningInput, res *OpeningResult) error {
	now := time.Now().UTC().Format(time.RFC3339)
	contact := func(kind, name string) (*int64, error) {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM contacts WHERE type = ? AND lower(trim(name)) = lower(?) ORDER BY id LIMIT 1`, kind, name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("match opening contact: %w", err)
		}
		return &id, nil
	}
	for _, r := range in.Receivables {
		cid, err := contact("customer", r.Customer)
		if err != nil {
			return err
		}
		out, err := tx.ExecContext(ctx, `INSERT INTO sales_invoices (number, contact_id, customer_name, date, due_date, status, notes,
			vat_treatment, total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at, opening_id, opening_ref)
			VALUES (NULL, ?, ?, ?, ?, 'sent', ?, 'domestic', ?, 0, ?, ?, ?, ?, ?)`,
			cid, r.Customer, r.Date, r.DueDate, "Opening balance item; issued before the cutover outside this app",
			r.AmountCents, r.AmountCents, entryID, now, openingID, r.InvoiceNumber)
		if err != nil {
			return fmt.Errorf("insert opening receivable %s: %w", r.InvoiceNumber, err)
		}
		id, err := out.LastInsertId()
		if err != nil {
			return err
		}
		res.ReceivableIDs = append(res.ReceivableIDs, id)
		res.ReceivableSumC += r.AmountCents
	}
	for _, py := range in.Payables {
		cid, err := contact("supplier", py.Supplier)
		if err != nil {
			return err
		}
		out, err := tx.ExecContext(ctx, `INSERT INTO purchase_invoices (supplier_name, contact_id, invoice_ref, date, due_date,
			vat_treatment, status, total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id, created_at, opening_id)
			VALUES (?, ?, ?, ?, ?, 'domestic', 'unpaid', ?, 0, ?, ?, ?, ?)`,
			py.Supplier, cid, py.Reference, py.Date, py.DueDate, py.AmountCents, py.AmountCents, entryID, now, openingID)
		if err != nil {
			return fmt.Errorf("insert opening payable %s: %w", py.Reference, err)
		}
		id, err := out.LastInsertId()
		if err != nil {
			return err
		}
		res.PayableIDs = append(res.PayableIDs, id)
		res.PayableSumC += py.AmountCents
	}
	for _, a := range in.Assets {
		acc, err := ledger.GetAccountByCode(ctx, tx, a.AccountCode)
		if err != nil {
			return err
		}
		dep, err := ledger.GetAccountByCode(ctx, tx, a.DepreciationAccountCode)
		if err != nil {
			return err
		}
		out, err := tx.ExecContext(ctx, `INSERT INTO assets (name, acquired_date, cost_cents, useful_life_years, salvage_cents,
			account_id, depreciation_account_id, created_at, opening_id, opening_accumulated_cents) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Name, a.AcquiredDate, a.CostCents, a.UsefulLifeYears, a.SalvageCents, acc.ID, dep.ID, now, openingID, a.AccumulatedCents)
		if err != nil {
			return fmt.Errorf("insert opening asset %s: %w", a.Name, err)
		}
		id, err := out.LastInsertId()
		if err != nil {
			return err
		}
		res.AssetIDs = append(res.AssetIDs, id)
	}
	return nil
}

// SkipOpening records that a dormant or newly founded company has no
// opening balances to bring in, with the preparer's attestation. Posting
// opening balances later supersedes the skip.
func SkipOpening(ctx context.Context, db *sql.DB, cutover, attestation string, userID *int64) (ledger.Opening, error) {
	attestation = strings.TrimSpace(attestation)
	if attestation == "" {
		return ledger.Opening{}, ledger.ErrOpeningAttestationRequired
	}
	cutover = strings.TrimSpace(cutover)
	if _, err := time.Parse(time.DateOnly, cutover); err != nil {
		return ledger.Opening{}, ledger.ErrInvalidDate
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ledger.Opening{}, fmt.Errorf("begin opening skip: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return ledger.Opening{}, roleErr
	}
	active, err := ledger.ActiveOpening(ctx, tx)
	if err != nil {
		return ledger.Opening{}, err
	}
	if active != nil {
		if active.Status == ledger.OpeningSkipped {
			return *active, nil
		}
		return ledger.Opening{}, ledger.ErrOpeningActive
	}
	id, err := ledger.InsertOpeningSkip(ctx, tx, cutover, attestation, userID)
	if err != nil {
		return ledger.Opening{}, err
	}
	if err = ledger.WriteAudit(ctx, tx, userID, "opening_skipped", "opening_balances", &id, cutover+" — "+attestation); err != nil {
		return ledger.Opening{}, err
	}
	o, err := ledger.GetOpening(ctx, tx, id)
	if err != nil {
		return ledger.Opening{}, err
	}
	if err := tx.Commit(); err != nil {
		return ledger.Opening{}, fmt.Errorf("commit opening skip: %w", err)
	}
	return o, nil
}

// SaveOpeningDraft stages in as the draft.
func SaveOpeningDraft(ctx context.Context, db *sql.DB, in ledger.OpeningInput, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin opening draft: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := ledger.SaveOpeningDraft(ctx, tx, in, userID)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}
