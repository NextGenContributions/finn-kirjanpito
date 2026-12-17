package web

import (
	"errors"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

// lockErrKey names the lock reason that refused a write, or "" when err is
// not a lock error.
func lockErrKey(err error) string {
	if !errors.Is(err, ledger.ErrPeriodLocked) {
		return ""
	}
	le, ok := ledger.AsLockError(err)
	if !ok {
		return "journal.err_locked"
	}
	switch le.Primary().Reason {
	case ledger.LockYearClose:
		return "journal.err_locked_year"
	case ledger.LockManual:
		return "journal.err_locked_manual"
	case ledger.LockClosingEntry:
		return "journal.err_year_closed"
	case ledger.LockVATFiling:
		return "journal.err_locked_vat"
	}
	return "journal.err_locked"
}

// managedErrKey names the source workflow that must correct a managed entry,
// or "" when err is not a managed-source refusal.
func managedErrKey(err error) string {
	var mse *ledger.ManagedSourceError
	if !errors.As(err, &mse) {
		return ""
	}
	return workflowErrKey(mse.Workflow)
}

func workflowErrKey(workflow string) string {
	switch workflow {
	case ledger.WorkflowCreditNote:
		return "journal.err_managed_credit_note"
	case ledger.WorkflowCreditNoteFinal:
		return "journal.err_managed_credit_note_final"
	case ledger.WorkflowPurchaseReversal:
		return "journal.err_managed_purchase_reversal"
	case ledger.WorkflowPaymentUndo:
		return "journal.err_managed_payment_undo"
	case ledger.WorkflowDepreciationReversal:
		return "journal.err_managed_depreciation"
	case ledger.WorkflowAccrualSchedule:
		return "schedules.managed_accrual"
	case ledger.WorkflowAssetDisposal:
		return "schedules.managed_disposal"
	case ledger.WorkflowClosingReopen:
		return "journal.err_managed_closing"
	case ledger.WorkflowIncomeTax:
		return "incometax.managed"
	case ledger.WorkflowVATReopen:
		return "journal.err_managed_vat"
	case ledger.WorkflowVATSettlementReverse:
		return "journal.err_managed_vat_settlement"
	case ledger.WorkflowOpeningReplace:
		return "journal.err_managed_opening"
	}
	return "journal.err_managed"
}

// controlErrKey maps lock, reopen, managed-source and year-end invariant
// errors to messages; "" means none of them applies.
func controlErrKey(err error) string {
	if k := lockErrKey(err); k != "" {
		return k
	}
	if k := managedErrKey(err); k != "" {
		return k
	}
	switch {
	case errors.Is(err, ledger.ErrAccrualPending):
		return "schedules.source_pending"
	case errors.Is(err, ledger.ErrAssetSourceLinked):
		return "schedules.source_asset"
	case errors.Is(err, reports.ErrDepreciationOrder):
		return "schedules.order"
	case errors.Is(err, reports.ErrYearSchedulesPending):
		return "schedules.close_pending"
	case errors.Is(err, ledger.ErrAssetYearFrozen):
		return "schedules.frozen"
	case errors.Is(err, ledger.ErrControlledReopenRequired):
		return "settings.err_unlock_controlled"
	case errors.Is(err, ledger.ErrReasonRequired):
		return "common.err_reason_required"
	case errors.Is(err, ledger.ErrAdminRequired):
		return "common.err_admin_required"
	case errors.Is(err, reports.ErrClosingRequired):
		return "yearend.err_closing_required"
	case errors.Is(err, reports.ErrClosingStale):
		return "yearend.err_closing_stale"
	case errors.Is(err, reports.ErrPriorPLOpen):
		return "yearend.gd_closing_prior_open"
	case errors.Is(err, reports.ErrDormantAttestationRequired):
		return "yearend.err_dormant_required"
	case errors.Is(err, reports.ErrNothingToClose):
		return "yearend.err_nothing_to_close"
	case errors.Is(err, reports.ErrNotClosed):
		return "yearend.err_not_closed"
	case errors.Is(err, reports.ErrYearNotSealed):
		return "yearend.err_not_sealed"
	case errors.Is(err, reports.ErrLaterYearClosed):
		return "yearend.err_later_closed"
	}
	return ""
}
