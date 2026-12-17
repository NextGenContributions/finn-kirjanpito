package invoicing

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
)

func receipt(body string) files.Upload {
	return files.Upload{Filename: "receipt.pdf", Reader: strings.NewReader("%PDF-1.4\n" + body)}
}

func reviewer(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(`INSERT INTO users(email,name,password_hash,role,created_at) VALUES (?,'Reviewer','x','member',CURRENT_TIMESTAMP) RETURNING id`, rand.Text()+"@example.test").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func postWithReceipt(t *testing.T, db *sql.DB, in PurchaseInvoiceInput) (int64, error) {
	t.Helper()
	ctx := t.Context()
	owner := reviewer(t, db)
	in.Store = files.NewStore(t.TempDir())
	id, err := StagePurchase(ctx, db, in.Store, 0, owner, []files.Upload{receipt(rand.Text())})
	if err != nil {
		t.Fatal(err)
	}
	d, err := GetPurchaseDraft(ctx, db, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err = ReviewPurchaseDocument(ctx, db, in.Store, id, d.Documents[0].ID, owner, false); err != nil {
		t.Fatal(err)
	}
	d, err = GetPurchaseDraft(ctx, db, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	in.PurchaseEvidence = d.PurchaseEvidence
	return CreatePurchaseInvoice(ctx, db, in, &owner)
}

func TestPurchaseEvidenceLifecycle(t *testing.T) {
	ctx := t.Context()
	db := setupCompanyDB(t, true)
	owner, other := reviewer(t, db), reviewer(t, db)
	store := files.NewStore(t.TempDir())
	in := PurchaseInvoiceInput{Store: store, SupplierName: "Vendor", Date: "2026-02-10", DueDate: "2026-02-20", Lines: []PurchaseLineInput{{Description: "Desk", AccountID: accountID(t, db, "6100"), QtyMilli: 1000, UnitPriceCents: 10000, VATRateBP: 2550}}}
	refused := func(want error) {
		t.Helper()
		if _, err := CreatePurchaseInvoice(ctx, db, in, &owner); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
		var n int
		if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM purchase_invoices)+(SELECT COUNT(*) FROM tax_events)+(SELECT COUNT(*) FROM journal_entries)`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("unsupported rows: %d %v", n, err)
		}
	}
	refused(ErrEvidenceRequired)
	if _, err := StagePurchase(ctx, db, store, 0, owner, []files.Upload{receipt("good"), {Filename: "bad.png", Reader: strings.NewReader("not png")}}); !errors.Is(err, files.ErrUnsupportedType) {
		t.Fatal(err)
	}
	id, stageErr := StagePurchase(ctx, db, store, 0, owner, []files.Upload{receipt("good"), receipt("other")})
	if stageErr != nil {
		t.Fatal(stageErr)
	}
	load := func() PurchaseDraft {
		t.Helper()
		d, err := GetPurchaseDraft(ctx, db, id, owner)
		if err != nil {
			t.Fatal(err)
		}
		in.PurchaseEvidence = d.PurchaseEvidence
		return d
	}
	d := load()
	refused(ErrEvidenceRequired)
	if _, err := StagePurchase(ctx, db, store, 0, owner, []files.Upload{receipt("good")}); !errors.Is(err, files.ErrDuplicate) {
		t.Fatal(err)
	}
	if err := ReviewPurchaseDocument(ctx, db, store, id, d.Documents[0].ID, other, false); !errors.Is(err, ErrPurchaseInvoiceNotFound) {
		t.Fatal(err)
	}
	for _, doc := range d.Documents {
		if err := ReviewPurchaseDocument(ctx, db, store, id, doc.ID, owner, false); err != nil {
			t.Fatal(err)
		}
	}
	refused(ErrEvidenceStale)
	d = load()
	path, err := store.ResolvePath(d.Documents[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("%PDF-1.4\nfake"), 0600); err != nil {
		t.Fatal(err)
	}
	refused(files.ErrIntegrity)
	if err = os.WriteFile(path, []byte("%PDF-1.4\ngood"), 0600); err != nil {
		t.Fatal(err)
	}
	invoice, err := CreatePurchaseInvoice(ctx, db, in, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := CreatePurchaseInvoice(ctx, db, in, &owner); err != nil || again != invoice {
		t.Fatalf("retry: %d %v", again, err)
	}
	in.InvoiceRef = "changed"
	if _, err := CreatePurchaseInvoice(ctx, db, in, &owner); !errors.Is(err, ErrEvidenceStale) {
		t.Fatal(err)
	}
	if err := ReviewPurchaseDocument(ctx, db, store, id, d.Documents[0].ID, owner, true); !errors.Is(err, ErrEvidenceStale) {
		t.Fatal(err)
	}
	if _, err := ReversePurchaseInvoice(ctx, db, invoice, "2026-02-15", &owner, "Wrong vendor"); err != nil {
		t.Fatal(err)
	}
	d = load()
	if d.Status != "archived" || len(d.Documents) != 2 {
		t.Fatalf("lost history: %+v", d)
	}
	for _, v := range d.Documents {
		if v.JournalEntryID == nil || v.VerifiedBy != owner || v.VerifiedAt == "" || store.Check(v.Voucher) != nil {
			t.Fatalf("bad link: %+v", v)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_log WHERE action IN ('purchase_document_verified','purchase_draft_posted','purchase_invoice_reversed') AND user_id=?`, owner).Scan(&n); err != nil || n != 4 {
		t.Fatalf("audit rows: %d %v", n, err)
	}
}

func TestPurchaseDocumentReuseAndSharing(t *testing.T) {
	db := setupCompanyDB(t, true)
	ctx := t.Context()
	owner := reviewer(t, db)
	store := files.NewStore(t.TempDir())
	const body = "Consolidated statement for invoices A and B"
	id, err := StagePurchase(ctx, db, store, 0, owner, []files.Upload{receipt(body)})
	if err != nil {
		t.Fatal(err)
	}
	d, err := GetPurchaseDraft(ctx, db, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReviewPurchaseDocument(ctx, db, store, id, d.Documents[0].ID, owner, true); err != nil {
		t.Fatal(err)
	}
	post := func(ref, reason string, cents int64) PurchaseDocument {
		t.Helper()
		u := receipt(body)
		u.SharedDocumentReason = reason
		draftID, err := StagePurchase(ctx, db, store, 0, owner, []files.Upload{u})
		if err != nil {
			t.Fatal(err)
		}
		if reason != "" {
			repeat := receipt(body)
			repeat.SharedDocumentReason = reason
			if _, duplicateErr := StagePurchase(ctx, db, store, draftID, owner, []files.Upload{repeat}); !errors.Is(duplicateErr, files.ErrDuplicate) {
				t.Fatalf("same draft accepted duplicate: %v", duplicateErr)
			}
		}
		draft, err := GetPurchaseDraft(ctx, db, draftID, owner)
		if err != nil || len(draft.Documents) != 1 {
			t.Fatalf("staged documents: %+v (%v)", draft.Documents, err)
		}
		if reviewErr := ReviewPurchaseDocument(ctx, db, store, draftID, draft.Documents[0].ID, owner, false); reviewErr != nil {
			t.Fatal(reviewErr)
		}
		draft, err = GetPurchaseDraft(ctx, db, draftID, owner)
		if err != nil {
			t.Fatal(err)
		}
		if _, postErr := CreatePurchaseInvoice(ctx, db, PurchaseInvoiceInput{
			Store: store, PurchaseEvidence: draft.PurchaseEvidence, SupplierName: "Vendor", InvoiceRef: ref,
			Date: "2026-02-10", DueDate: "2026-02-20", Lines: []PurchaseLineInput{
				{Description: ref, AccountID: accountID(t, db, "6100"), QtyMilli: 1000, UnitPriceCents: cents, VATRateBP: 2550},
			},
		}, &owner); postErr != nil {
			t.Fatal(postErr)
		}
		draft, err = GetPurchaseDraft(ctx, db, draftID, owner)
		if err != nil || draft.Status != "posted" || len(draft.Documents) != 1 || draft.Documents[0].JournalEntryID == nil {
			t.Fatalf("posted draft = %+v (%v)", draft, err)
		}
		return draft.Documents[0]
	}
	a := post("A", "", 10000)
	if _, err := StagePurchase(ctx, db, store, 0, owner, []files.Upload{receipt(body)}); !errors.Is(err, files.ErrDuplicate) {
		t.Fatalf("unexplained duplicate: %v", err)
	}
	const reason = "The consolidated statement also supports invoice B"
	b := post("B", reason, 20000)
	if *a.JournalEntryID == *b.JournalEntryID || a.SHA256 != b.SHA256 || a.Path == b.Path {
		t.Fatalf("expected independent retained originals for the same document: %+v / %+v", a, b)
	}
	var recorded string
	if err := db.QueryRow(`SELECT shared_document_reason FROM vouchers WHERE id = ?`, b.ID).Scan(&recorded); err != nil || recorded != reason {
		t.Fatalf("recorded reason = %q (%v)", recorded, err)
	}
	var audited bool
	if err := db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM audit_log WHERE action = 'purchase_document_staged' AND detail LIKE '%' || ? || '%')`, reason).Scan(&audited); err != nil || !audited {
		t.Fatalf("sharing not audited: %v", err)
	}
	if err := store.Check(d.Documents[0].Voucher); err != nil {
		t.Fatalf("removed original was not retained: %v", err)
	}
}

func TestPurchaseAlternativeEvidence(t *testing.T) {
	db := setupCompanyDB(t, true)
	ctx := t.Context()
	owner := reviewer(t, db)
	id, err := StagePurchase(ctx, db, nil, 0, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := PurchaseInvoiceInput{PurchaseEvidence: PurchaseEvidence{DraftID: id, Revision: 1, OverrideType: "bank_statement", OverrideReference: "February statement row 11", OverrideReason: " "}, SupplierName: "Bank", Date: "2026-02-10", DueDate: "2026-02-10", VATTreatment: "exempt", ExemptGrounds: "financial", Lines: []PurchaseLineInput{{Description: "Bank fee", AccountID: accountID(t, db, "6100"), QtyMilli: 1000, UnitPriceCents: 1000}}}
	if _, err = CreatePurchaseInvoice(ctx, db, in, &owner); !errors.Is(err, ErrEvidenceOverride) {
		t.Fatal(err)
	}
	in.OverrideReason = "Itemised bank fee with no separate invoice"
	in.VATTreatment = "domestic"
	in.Lines[0].VATRateBP = 2550
	if _, err = CreatePurchaseInvoice(ctx, db, in, &owner); !errors.Is(err, ErrEvidenceOverride) {
		t.Fatalf("unsupported VAT deduction: %v", err)
	}
	in.VATTreatment = "exempt"
	in.Lines[0].VATRateBP = 0
	pid, err := CreatePurchaseInvoice(ctx, db, in, &owner)
	if err != nil {
		t.Fatal(err)
	}
	p, err := GetPurchaseInvoice(ctx, db, pid)
	if err != nil || p.MissingReceipt() || p.OverrideReference != in.OverrideReference {
		t.Fatalf("%+v %v", p, err)
	}
	var detail string
	if err := db.QueryRow(`SELECT detail FROM audit_log WHERE action='purchase_evidence_override' AND user_id=? AND entity_id=?`, owner, pid).Scan(&detail); err != nil || !strings.Contains(detail, in.OverrideReason) {
		t.Fatalf("%q %v", detail, err)
	}
}
