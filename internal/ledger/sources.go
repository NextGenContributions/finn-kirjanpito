package ledger

import (
	"context"
	"errors"
	"fmt"
)

// Journal source types. Entries from managed sources carry status rows
// elsewhere (invoices, payments, bank matches, asset depreciation, closings)
// and are corrected only through their own workflow.
const (
	SourceManual       = "manual"
	SourceReversal     = "reversal"
	SourceSalesInvoice = "sales_invoice"
	// SourceSalesCreditNote entries have source_id = sales_credit_notes.id.
	SourceSalesCreditNote = "sales_credit_note"
	SourceSalesPayment    = "sales_payment"
	SourcePurchaseInvoice = "purchase_invoice"
	SourcePurchasePayment = "purchase_payment"
	SourceBankEntry       = "bank_entry"
	// SourcePaymentAllocation entries have source_id = payment_allocations.id:
	// one settlement of open invoices, possibly partial, grouped or with residuals.
	SourcePaymentAllocation = "payment_allocation"
	SourceDepreciation      = "depreciation"
	SourceAccrual           = "accrual_schedule"
	SourceAssetDisposal     = "asset_disposal"
	SourceYearClosing       = "year_closing"
	// SourceIncomeTax entries have source_id = income_tax_postings.id: the
	// VAT-neutral corporate income tax entry of a recorded workpaper.
	SourceIncomeTax = "income_tax"
	// SourceVATTransfer entries have source_id = vat_return_snapshots.id.
	SourceVATTransfer = "vat_transfer"
	// SourceVATSettlement entries have source_id = vat_settlements.id: a VAT
	// payment to or refund from Vero between 2960 and a bank account.
	SourceVATSettlement = "vat_settlement"
)

// Correction workflows that own the reversal of managed entries.
const (
	WorkflowCreditNote           = "credit_note"
	WorkflowCreditNoteFinal      = "credit_note_final"
	WorkflowPurchaseReversal     = "purchase_reversal"
	WorkflowPaymentUndo          = "payment_undo"
	WorkflowDepreciationReversal = "depreciation_reversal"
	WorkflowAccrualSchedule      = "accrual_schedule"
	WorkflowAssetDisposal        = "asset_disposal"
	WorkflowClosingReopen        = "closing_reopen"
	WorkflowIncomeTax            = "income_tax"
	WorkflowVATReopen            = "vat_reopen"
	WorkflowVATSettlementReverse = "vat_settlement_reverse"
)

// ErrManagedSource indicates a generic reversal of an entry owned by a source workflow.
var ErrManagedSource = errors.New("journal entry is owned by a source workflow")

var ErrAssetSourceLinked = errors.New("journal entry is linked to an asset acquisition or disposal")
var ErrAssetYearFrozen = errors.New("the asset register is frozen for a posted or sealed year")

// CheckAssetRegisterDate prevents backdated register changes from changing a
// posted schedule, including changes through the opening-balances workflow.
func CheckAssetRegisterDate(ctx context.Context, q Querier, date string) error {
	var frozen bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM asset_depreciation_batches WHERE end_date>=? UNION ALL
		SELECT 1 FROM fiscal_year_seals WHERE reopened_at IS NULL AND end_date>=?)`, date, date).Scan(&frozen); err != nil {
		return err
	}
	if frozen {
		return ErrAssetYearFrozen
	}
	return nil
}

// CheckAssetSourceCorrection protects the acquisition or proceeds behind a
// register entry when the source transaction is reversed or credited.
func CheckAssetSourceCorrection(ctx context.Context, q Querier, entryID int64) error {
	var linked bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM postings p LEFT JOIN assets a ON a.acquisition_posting_id=p.id
		LEFT JOIN asset_disposals d ON d.proceeds_posting_id=p.id WHERE p.entry_id=? AND (a.id IS NOT NULL OR d.asset_id IS NOT NULL))`,
		entryID).Scan(&linked); err != nil {
		return err
	}
	if linked {
		return ErrAssetSourceLinked
	}
	return nil
}

// ManagedWorkflow returns the correction workflow that owns entries of
// sourceType, or "" when the generic reversal applies.
func ManagedWorkflow(sourceType string) string {
	switch sourceType {
	case SourceSalesInvoice:
		return WorkflowCreditNote
	case SourceSalesCreditNote:
		return WorkflowCreditNoteFinal
	case SourcePurchaseInvoice:
		return WorkflowPurchaseReversal
	case SourceSalesPayment, SourcePurchasePayment, SourceBankEntry, SourcePaymentAllocation:
		return WorkflowPaymentUndo
	case SourceDepreciation:
		return WorkflowDepreciationReversal
	case SourceAccrual:
		return WorkflowAccrualSchedule
	case SourceAssetDisposal:
		return WorkflowAssetDisposal
	case SourceYearClosing:
		return WorkflowClosingReopen
	case SourceIncomeTax:
		return WorkflowIncomeTax
	case SourceVATTransfer:
		return WorkflowVATReopen
	case SourceVATSettlement:
		return WorkflowVATSettlementReverse
	case SourceOpening:
		return WorkflowOpeningReplace
	}
	return ""
}

// WorkflowDescription names the correction path in English for tool and log messages.
func WorkflowDescription(workflow string) string {
	switch workflow {
	case WorkflowCreditNote:
		return "a credit note on the sales invoice (sales invoice page, tool sales_invoice_credit)"
	case WorkflowCreditNoteFinal:
		return "a new sales invoice: an issued credit note is final and is never reversed"
	case WorkflowPurchaseReversal:
		return "the purchase invoice reversal (purchase invoice page, tool purchase_invoice_reverse)"
	case WorkflowPaymentUndo:
		return "the payment undo / bank unmatch with a reason (Undo payment on the journal entry or bank allocation page, tool payment_undo)"
	case WorkflowDepreciationReversal:
		return "the year-end depreciation reversal (year-end page; reopen a posted closing first)"
	case WorkflowAccrualSchedule:
		return "the accrual schedule (cancel unposted periods; correct booked periods separately with evidence)"
	case WorkflowAssetDisposal:
		return "a separately documented asset disposal correction; disposal entries cannot be generically reversed"
	case WorkflowClosingReopen:
		return "a controlled reopen of the year-end closing (administrator with a reason, year-end page)"
	case WorkflowIncomeTax:
		return "the income tax workpaper reversal with a reason (Year end > Income tax, tool income_tax_post with action reverse)"
	case WorkflowVATReopen:
		return "a controlled reopen of the confirmed VAT return (administrator with a reason, VAT return page)"
	case WorkflowVATSettlementReverse:
		return "the VAT settlement reversal with a reason (VAT return page, tool vat_settlement with action reverse)"
	case WorkflowOpeningReplace:
		return "a replacement of the opening balances with a reason while the cutover month is unlocked (Opening balances page, tool opening_balance_create with action replace); after a VAT or year lock an admin must first reopen it"
	}
	return workflow
}

// ManagedSourceError names the workflow that must correct a managed entry.
type ManagedSourceError struct {
	EntryID    int64
	Number     int64
	SourceType string
	SourceID   *int64
	Workflow   string
}

func (e *ManagedSourceError) Error() string {
	return fmt.Sprintf("%s: entry #%d was created by %s; correct it with %s",
		ErrManagedSource, e.Number, e.SourceType, WorkflowDescription(e.Workflow))
}

// Unwrap lets errors.Is(err, ErrManagedSource) match.
func (e *ManagedSourceError) Unwrap() error { return ErrManagedSource }

func isInvoiceSource(sourceType string) bool {
	return sourceType == SourceSalesInvoice || sourceType == SourcePurchaseInvoice || sourceType == SourceSalesCreditNote
}

// entryOwner follows reversal links to the entry whose source governs corrections.
func entryOwner(ctx context.Context, q Querier, e Entry) (Entry, error) {
	for range 16 {
		if e.SourceType != SourceReversal || e.Reverses == nil {
			return e, nil
		}
		orig, err := getEntryRow(ctx, q, *e.Reverses)
		if err != nil {
			return Entry{}, err
		}
		e = orig
	}
	return e, nil
}

// entryImpact reports what reversing entryID would change.
func entryImpact(ctx context.Context, q Querier, entryID int64, ownerSource string) (Impact, error) {
	var vatAccount, result, events bool
	err := q.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM postings p JOIN accounts a ON a.id = p.account_id WHERE p.entry_id = ? AND `+VATAccountsSQL+`),
		EXISTS(SELECT 1 FROM postings p JOIN accounts a ON a.id = p.account_id
		       WHERE p.entry_id = ? AND (a.type IN ('income', 'expense') OR a.role = 'result')),
		EXISTS(SELECT 1 FROM tax_events WHERE journal_entry_id = ?)`,
		entryID, entryID, entryID).Scan(&vatAccount, &result, &events)
	if err != nil {
		return Impact{}, fmt.Errorf("load entry impact %d: %w", entryID, err)
	}
	return Impact{VAT: vatAccount || events || isInvoiceSource(ownerSource), Result: result}, nil
}

// CheckGenericReversal returns a ManagedSourceError when a source workflow owns entryID.
func CheckGenericReversal(ctx context.Context, q Querier, entryID int64) error {
	e, err := getEntryRow(ctx, q, entryID)
	if err != nil {
		return err
	}
	owner, err := entryOwner(ctx, q, e)
	if err != nil {
		return err
	}
	if workflow := ManagedWorkflow(owner.SourceType); workflow != "" {
		return &ManagedSourceError{EntryID: e.ID, Number: e.Number, SourceType: owner.SourceType, SourceID: owner.SourceID, Workflow: workflow}
	}
	return nil
}
