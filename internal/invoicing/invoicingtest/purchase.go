// Package invoicingtest builds supported purchases for integration tests.
package invoicingtest

import (
	"crypto/rand"
	"database/sql"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
)

// VerifiedDraft stages and verifies an original through the normal workflow.
func VerifiedDraft(t *testing.T, db *sql.DB, store *files.Store, owner int64) invoicing.PurchaseEvidence {
	t.Helper()
	ctx := t.Context()
	id, err := invoicing.StagePurchase(ctx, db, store, 0, owner, []files.Upload{{Filename: "invoice.pdf", Reader: strings.NewReader("%PDF-1.4\n" + rand.Text())}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := invoicing.GetPurchaseDraft(ctx, db, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err = invoicing.ReviewPurchaseDocument(ctx, db, store, id, d.Documents[0].ID, owner, false); err != nil {
		t.Fatal(err)
	}
	d, err = invoicing.GetPurchaseDraft(ctx, db, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	return d.PurchaseEvidence
}

// PostPurchase supplies a verified original for an accounting fixture.
func PostPurchase(t *testing.T, db *sql.DB, in invoicing.PurchaseInvoiceInput) (int64, error) {
	t.Helper()
	var owner int64
	if err := db.QueryRow(`INSERT INTO users(email,name,password_hash,role,created_at) VALUES (?,'Reviewer','x','member',CURRENT_TIMESTAMP) RETURNING id`, rand.Text()+"@example.test").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	in.Store = files.NewStore(t.TempDir())
	in.PurchaseEvidence = VerifiedDraft(t, db, in.Store, owner)
	return invoicing.CreatePurchaseInvoice(t.Context(), db, in, &owner)
}
