package invoicing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

var (
	ErrEvidenceRequired = errors.New("upload and verify each supporting document on a purchase draft before posting")
	ErrEvidenceOverride = errors.New("exception requires a retained bank statement line or internal voucher, reference and written reason, with no VAT deduction")
	ErrEvidenceStale    = errors.New("purchase draft changed or is no longer open; review it again")
)

// PurchaseEvidence binds posting to the reviewed version of an evidence folder.
type PurchaseEvidence struct {
	DraftID           int64  `json:"draft_id"`
	Revision          int64  `json:"revision"`
	OverrideType      string `json:"override_type"`
	OverrideReference string `json:"override_reference"`
	OverrideReason    string `json:"override_reason"`
}

type PurchaseDraft struct {
	PurchaseEvidence
	Status, CreatedAt            string
	DocumentCount, VerifiedCount int
	InvoiceID                    int64
	Digest                       string
	Documents                    []PurchaseDocument
}

type PurchaseDocument struct {
	files.Voucher
	VerifiedBy int64
	VerifiedAt string
}

// PurchaseDrafts lists only the current user's unposted evidence.
func PurchaseDrafts(ctx context.Context, q ledger.Querier, owner int64) ([]PurchaseDraft, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.id,d.status,d.created_at,d.revision,COUNT(p.voucher_id),COUNT(p.verified_at)
		FROM purchase_drafts d LEFT JOIN purchase_documents p ON p.draft_id=d.id AND p.removed_at IS NULL
		WHERE d.owner_id=? AND d.status IN ('draft','staged') GROUP BY d.id ORDER BY d.id DESC`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PurchaseDraft
	for rows.Next() {
		var d PurchaseDraft
		if err := rows.Scan(&d.DraftID, &d.Status, &d.CreatedAt, &d.Revision, &d.DocumentCount, &d.VerifiedCount); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func GetPurchaseDraft(ctx context.Context, q ledger.Querier, id, owner int64) (PurchaseDraft, error) {
	var d PurchaseDraft
	err := q.QueryRowContext(ctx, `SELECT id,status,created_at,revision,COALESCE(invoice_id,0),COALESCE(input_digest,''),
		override_type,override_reference,override_reason FROM purchase_drafts WHERE id=? AND owner_id=?`, id, owner).
		Scan(&d.DraftID, &d.Status, &d.CreatedAt, &d.Revision, &d.InvoiceID, &d.Digest, &d.OverrideType, &d.OverrideReference, &d.OverrideReason)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrPurchaseInvoiceNotFound
	}
	if err != nil {
		return d, err
	}
	d.Documents, err = purchaseDocuments(ctx, q, id)
	d.DocumentCount = len(d.Documents)
	for _, doc := range d.Documents {
		if doc.VerifiedAt != "" {
			d.VerifiedCount++
		}
	}
	return d, err
}

func purchaseDocuments(ctx context.Context, q ledger.Querier, id int64) ([]PurchaseDocument, error) {
	rows, err := q.QueryContext(ctx, `SELECT v.id,v.journal_entry_id,v.filename,v.mime,v.sha256,v.size,v.path,v.uploaded_by,v.uploaded_at,
		COALESCE(p.verified_by,0),COALESCE(p.verified_at,'')
		FROM purchase_documents p JOIN vouchers v ON v.id=p.voucher_id
		WHERE p.draft_id=? AND p.removed_at IS NULL ORDER BY v.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PurchaseDocument
	for rows.Next() {
		var v PurchaseDocument
		if err := rows.Scan(&v.ID, &v.JournalEntryID, &v.Filename, &v.MIME, &v.SHA256, &v.Size, &v.Path, &v.UploadedBy, &v.UploadedAt, &v.VerifiedBy, &v.VerifiedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// StagePurchase creates an evidence folder (id zero) or adds a whole batch to an open one.
func StagePurchase(ctx context.Context, db *sql.DB, store *files.Store, id, owner int64, uploads []files.Upload) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	var saved []files.Voucher
	defer func() {
		discardUncommitted(store, saved)
		_ = tx.Rollback()
	}()
	id, saved, err = stagePurchaseTx(ctx, tx, store, id, owner, uploads)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	saved = nil
	return id, nil
}

func discardUncommitted(store *files.Store, saved []files.Voucher) {
	for _, v := range saved {
		if removeErr := store.DiscardUncommitted(v); removeErr != nil {
			// Filesystem cleanup cannot change the database rollback.
			slog.Error("discard uncommitted receipt", "error", removeErr)
		}
	}
}

// stagePurchaseTx returns the files written so far even on error, so the
// caller can discard them if the transaction does not commit.
func stagePurchaseTx(ctx context.Context, tx *sql.Tx, store *files.Store, id, owner int64, uploads []files.Upload) (int64, []files.Voucher, error) {
	var saved []files.Voucher
	if id == 0 {
		res, execErr := tx.ExecContext(ctx, `INSERT INTO purchase_drafts(owner_id) VALUES (?)`, owner)
		if execErr != nil {
			return 0, saved, execErr
		}
		var err error
		id, err = res.LastInsertId()
		if err != nil {
			return 0, saved, err
		}
		if err := ledger.WriteAudit(ctx, tx, &owner, "purchase_draft_created", "purchase_drafts", &id, ""); err != nil {
			return 0, saved, err
		}
	} else if len(uploads) == 0 {
		return 0, saved, files.ErrEmptyFile
	}
	if len(uploads) > 0 {
		res, execErr := tx.ExecContext(ctx, `UPDATE purchase_drafts SET status='staged',revision=revision+1
			WHERE id=? AND owner_id=? AND status IN ('draft','staged')`, id, owner)
		if execErr != nil {
			return 0, saved, execErr
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return 0, saved, ErrEvidenceStale
		}
	}
	for _, u := range uploads {
		v, saveErr := files.SaveVoucherTx(ctx, tx, store, nil, &owner, u, time.Now().UTC().Year())
		if saveErr != nil {
			return 0, saved, saveErr
		}
		saved = append(saved, v)
		var sameDraft bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM purchase_documents p JOIN vouchers v ON v.id = p.voucher_id
			WHERE p.draft_id = ? AND p.removed_at IS NULL AND v.sha256 = ?)`, id, v.SHA256).Scan(&sameDraft); err != nil {
			return 0, saved, err
		}
		if sameDraft {
			return 0, saved, files.ErrDuplicate
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO purchase_documents(draft_id,voucher_id) VALUES (?,?)`, id, v.ID); err != nil {
			return 0, saved, err
		}
		detail := fmt.Sprintf("voucher #%d sha256=%s", v.ID, v.SHA256)
		if reason := strings.TrimSpace(u.SharedDocumentReason); reason != "" {
			detail += " — shared document: " + reason
		}
		if err := ledger.WriteAudit(ctx, tx, &owner, "purchase_document_staged", "purchase_drafts", &id, detail); err != nil {
			return 0, saved, err
		}
	}
	return id, saved, nil
}

// ReviewPurchaseDocument verifies or permanently retires one staged original.
func ReviewPurchaseDocument(ctx context.Context, db *sql.DB, store *files.Store, id, voucherID, owner int64, remove bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	d, err := GetPurchaseDraft(ctx, tx, id, owner)
	if err != nil {
		return err
	}
	if d.Status != "staged" {
		return ErrEvidenceStale
	}
	for _, v := range d.Documents {
		if v.ID != voucherID {
			continue
		}
		action := "purchase_document_verified"
		status := "staged"
		query := `UPDATE purchase_documents SET verified_by=?,verified_at=CURRENT_TIMESTAMP WHERE voucher_id=?`
		if remove {
			action = "purchase_document_removed"
			query = `UPDATE purchase_documents SET removed_by=?,removed_at=CURRENT_TIMESTAMP WHERE voucher_id=?`
			if len(d.Documents) == 1 {
				status = "draft"
			}
		} else {
			if v.VerifiedBy != 0 {
				return ErrEvidenceStale
			}
			if err := store.Check(v.Voucher); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, query, owner, v.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE purchase_drafts SET status=?,revision=revision+1 WHERE id=?`, status, id); err != nil {
			return err
		}
		if err := ledger.WriteAudit(ctx, tx, &owner, action, "purchase_drafts", &id, fmt.Sprintf("voucher #%d sha256=%s", v.ID, v.SHA256)); err != nil {
			return err
		}
		return tx.Commit()
	}
	return ErrEvidenceStale
}

// ArchivePurchaseDraft soft-deletes an unposted folder, retaining its documents and history.
func ArchivePurchaseDraft(ctx context.Context, db *sql.DB, id, owner int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE purchase_drafts SET status='archived',revision=revision+1
		WHERE id=? AND owner_id=? AND status IN ('draft','staged')`, id, owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrEvidenceStale
	}
	if err := ledger.WriteAudit(ctx, tx, &owner, "purchase_draft_archived", "purchase_drafts", &id, ""); err != nil {
		return err
	}
	return tx.Commit()
}

func reviewEvidence(ctx context.Context, tx *sql.Tx, in PurchaseInvoiceInput, lines []PurchaseLine, owner *int64) (PurchaseDraft, error) {
	if owner == nil || in.DraftID <= 0 {
		return PurchaseDraft{}, ErrEvidenceRequired
	}
	d, err := GetPurchaseDraft(ctx, tx, in.DraftID, *owner)
	if err != nil {
		return d, err
	}
	if d.Status == "archived" || in.Revision != d.Revision {
		return d, ErrEvidenceStale
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return d, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if d.Status == "posted" {
		if d.Digest != digest {
			return d, ErrEvidenceStale
		}
		return d, nil
	}
	d.Digest = digest
	d.OverrideType = strings.TrimSpace(in.OverrideType)
	d.OverrideReference = strings.TrimSpace(in.OverrideReference)
	d.OverrideReason = strings.TrimSpace(in.OverrideReason)
	if d.OverrideType != "" || d.OverrideReference != "" || d.OverrideReason != "" {
		if len(d.Documents) != 0 || (d.OverrideType != "bank_statement" && d.OverrideType != "internal_voucher") || d.OverrideReference == "" || d.OverrideReason == "" {
			return d, ErrEvidenceOverride
		}
		for _, l := range lines {
			if l.DeductibleVATCents != 0 {
				return d, ErrEvidenceOverride
			}
		}
		return d, nil
	}
	if len(d.Documents) == 0 {
		return d, ErrEvidenceRequired
	}
	for _, v := range d.Documents {
		if v.VerifiedBy != *owner || v.UploadedBy == nil || *v.UploadedBy != *owner || v.JournalEntryID != nil {
			return d, ErrEvidenceRequired
		}
		if err := in.Store.Check(v.Voucher); err != nil {
			return d, err
		}
	}
	return d, nil
}

func linkEvidence(ctx context.Context, tx *sql.Tx, d PurchaseDraft, invID, entryID int64, owner *int64) error {
	for _, v := range d.Documents {
		if _, err := tx.ExecContext(ctx, `UPDATE vouchers SET journal_entry_id=? WHERE id=?`, entryID, v.ID); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE purchase_drafts SET status='posted',invoice_id=?,journal_entry_id=?,posted_at=CURRENT_TIMESTAMP,
		input_digest=?,override_type=?,override_reference=?,override_reason=? WHERE id=?`,
		invID, entryID, d.Digest, d.OverrideType, d.OverrideReference, d.OverrideReason, d.DraftID)
	if err != nil {
		return err
	}
	if d.OverrideType != "" {
		if err := ledger.WriteAudit(ctx, tx, owner, "purchase_evidence_override", "purchase_invoices", &invID,
			fmt.Sprintf("%s: %s — %s", d.OverrideType, d.OverrideReference, d.OverrideReason)); err != nil {
			return err
		}
	}
	return ledger.WriteAudit(ctx, tx, owner, "purchase_draft_posted", "purchase_drafts", &d.DraftID,
		fmt.Sprintf("invoice #%d journal #%d revision=%d sha256=%s", invID, entryID, d.Revision, d.Digest))
}
