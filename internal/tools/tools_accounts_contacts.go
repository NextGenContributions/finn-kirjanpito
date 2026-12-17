package tools

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
	"modernc.org/sqlite"
)

func (r *Registry) registerAccountsContacts() {
	const contactFields = `"type":{"type":"string","enum":["customer","supplier"]},"name":{"type":"string","minLength":1,"maxLength":200},"business_id":{"type":"string"},"vat_number":{"type":"string"},"email":{"type":"string"},"address":{"type":"string"},"iban":{"type":"string"}`
	accountFields := `"pma_group":{"type":"string"},"role":{"type":"string","minLength":1},"default_description":{"type":"string"},` + defaultVATProperties
	tools := []Tool{
		{Name: "accounts_list", Description: "List chart of accounts with balances", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"include_archived":{"type":"boolean"},"type":{"type":"string","enum":["asset","liability","equity","income","expense"]}}}`),
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				var a struct {
					IncludeArchived bool   `json:"include_archived"`
					Type            string `json:"type"`
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				accounts, err := ledger.ListAccounts(ctx, cc.DB, a.IncludeArchived)
				if err != nil {
					return domainError(err)
				}
				out := make([]map[string]any, 0, len(accounts))
				for _, account := range accounts {
					if a.Type != "" && a.Type != account.Type {
						continue
					}
					data := accountData(account.Account)
					data["balance_cents"], data["balance_eur"] = account.BalanceCents, money.FormatEUR(account.BalanceCents, cc.Lang)
					out = append(out, data)
				}
				return ToolResult{Data: map[string]any{"accounts": out}, Summary: fmt.Sprintf("Found %d accounts", len(out))}
			}},
		{Name: "account_create", Description: "Create a custom account", Mode: ModeWrite, DirtyKeys: []string{"accounts"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["code","name_fi","name_en","type"],"properties":{"code":{"type":"string","minLength":1},"name_fi":{"type":"string","minLength":1},"name_en":{"type":"string","minLength":1},"type":{"type":"string","enum":["asset","liability","equity","income","expense"]},` + accountFields + `}}`),
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				var a struct {
					Code     string `json:"code"`
					NameFI   string `json:"name_fi"`
					NameEN   string `json:"name_en"`
					Type     string `json:"type"`
					PMAGroup string `json:"pma_group"`
					ledger.AccountSettings
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				id, err := ledger.CreateAccount(ctx, cc.DB, ledger.CreateAccountInput{Code: a.Code, NameFI: a.NameFI, NameEN: a.NameEN, Type: a.Type, PMAGroup: a.PMAGroup, AccountSettings: a.AccountSettings}, &cc.User.ID)
				if err != nil {
					return domainError(err)
				}
				account, err := ledger.GetAccountByID(ctx, cc.DB, id)
				if err != nil {
					return domainError(err)
				}
				return ToolResult{Data: map[string]any{"id": id, "account": accountData(account)}, Summary: "Created account " + a.Code, Link: "/accounts"}
			}},
		{Name: "account_update_settings", Description: "Replace an account's PMA mapping and prospective line defaults; omit defaults to clear them", Mode: ModeWrite, AdminOnly: true, DirtyKeys: []string{"accounts"},
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["account_id","pma_group","role"],"properties":{"account_id":{"type":"integer","minimum":1},` + accountFields + `}}`),
			Handler:     updateAccountSettings},
		{Name: "account_archive", Description: "Archive or restore a custom account", Mode: ModeWrite, DirtyKeys: []string{"accounts"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["account_id","archived"],"properties":{"account_id":{"type":"integer","minimum":1},"archived":{"type":"boolean"}}}`),
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				var a struct {
					ID       int64 `json:"account_id"`
					Archived bool  `json:"archived"`
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				if err := ledger.ArchiveAccount(ctx, cc.DB, a.ID, a.Archived, &cc.User.ID); err != nil {
					return domainError(err)
				}
				return ToolResult{Data: map[string]any{"account_id": a.ID, "archived": a.Archived}, Summary: "Updated account", Link: "/accounts"}
			}},
		{Name: "contacts_list", Description: "List customers and suppliers", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"type":{"type":"string","enum":["all","customer","supplier"]}}}`),
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				var a struct{ Type string }
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				contacts, err := invoicing.ListContacts(ctx, cc.DB, a.Type)
				if err != nil {
					return domainError(err)
				}
				out := make([]map[string]any, 0, len(contacts))
				for _, contact := range contacts {
					out = append(out, contactData(contact))
				}
				return ToolResult{Data: map[string]any{"contacts": out}, Summary: fmt.Sprintf("Found %d contacts", len(out))}
			}},
		{Name: "contact_get", Description: "Get a contact", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["contact_id"],"properties":{"contact_id":{"type":"integer","minimum":1}}}`),
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				var a struct {
					ID int64 `json:"contact_id"`
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				contact, err := invoicing.GetContact(ctx, cc.DB, a.ID)
				if err != nil {
					return domainError(err)
				}
				return ToolResult{Data: map[string]any{"contact": contactData(contact)}, Summary: "Read contact", Link: "/contacts"}
			}},
	}
	for _, update := range []bool{false, true} {
		name, required, extra := "contact_create", `["type","name"]`, ""
		if update {
			name, required, extra = "contact_update", `["contact_id","type","name"]`, `"contact_id":{"type":"integer","minimum":1},`
		}
		tools = append(tools, Tool{
			Name: name, Description: "Save a customer or supplier", Mode: ModeWrite, DirtyKeys: []string{"contacts"},
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":` + required + `,"properties":{` + extra + contactFields + `}}`),
			Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
				var a struct {
					ID         int64  `json:"contact_id"`
					Type       string `json:"type"`
					Name       string `json:"name"`
					BusinessID string `json:"business_id"`
					VATNumber  string `json:"vat_number"`
					Email      string `json:"email"`
					Address    string `json:"address"`
					IBAN       string `json:"iban"`
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					return toolError("invalid_arguments", err.Error())
				}
				input := invoicing.ContactInput{Type: a.Type, Name: a.Name, BusinessID: a.BusinessID, VATNumber: a.VATNumber, Email: a.Email, Address: a.Address, IBAN: a.IBAN}
				var err error
				if update {
					err = invoicing.UpdateContact(ctx, cc.DB, a.ID, input, &cc.User.ID)
				} else {
					a.ID, err = invoicing.CreateContact(ctx, cc.DB, input, &cc.User.ID)
				}
				if err != nil {
					return domainError(err)
				}
				contact, err := invoicing.GetContact(ctx, cc.DB, a.ID)
				if err != nil {
					return domainError(err)
				}
				return ToolResult{Data: map[string]any{"id": a.ID, "contact": contactData(contact)}, Summary: "Saved contact " + contact.Name, Link: "/contacts"}
			},
		})
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func contactData(contact invoicing.Contact) map[string]any {
	return map[string]any{"id": contact.ID, "type": contact.Type, "name": contact.Name, "business_id": contact.BusinessID, "vat_number": contact.VATNumber, "email": contact.Email, "address": contact.Address, "iban": contact.IBAN}
}

func accountData(a ledger.Account) map[string]any {
	return map[string]any{"id": a.ID, "code": a.Code, "name_fi": a.NameFI, "name_en": a.NameEN, "type": a.Type,
		"role": a.Role, "pma_group": a.PMAGroup, "default_description": a.DefaultDescription, "vat_treatment": a.Treatment,
		"vat_rate_family": a.RateFamily, "is_vat_account": a.IsVATAccount, "is_bank": a.IsBank, "is_system": a.IsSystem, "archived": a.Archived}
}

func updateAccountSettings(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID    int64  `json:"account_id"`
		Group string `json:"pma_group"`
		ledger.AccountSettings
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if err := ledger.UpdateAccountSettings(ctx, cc.DB, a.ID, a.Group, a.AccountSettings, &cc.User.ID); err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"account_id": a.ID}, Summary: "Updated account settings", Link: "/accounts"}
}

func domainError(err error) ToolResult {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, driver.ErrBadConn) {
		slog.Error("tool database error", "error", err)
		return toolError("internal_error", "Internal database error")
	}
	result := toolError("domain_error", err.Error())
	switch {
	case errors.Is(err, ledger.ErrInvalidAccrual):
		result.ErrorCode = "invalid_accrual"
	case errors.Is(err, reports.ErrIncomeTaxInvalid), errors.Is(err, tax.ErrCorporateAmount):
		result.ErrorCode = "invalid_income_tax"
	case errors.Is(err, tax.ErrCorpTaxYear):
		result.ErrorCode, result.ErrorHint = "unsupported_tax_year", "The reviewed corporate rate history starts with tax year 2014; prepare earlier years outside the app."
	case errors.Is(err, reports.ErrIncomeTaxStale):
		result.ErrorCode, result.ErrorHint = "income_tax_stale", "The books or workpaper changed. Call income_tax_preview again, review it with the user and pass the new digest."
	case errors.Is(err, reports.ErrIncomeTaxRecorded):
		result.ErrorCode, result.ErrorHint = "income_tax_recorded", "The year's workpaper is recorded and frozen. To change it, reverse it with income_tax_post action reverse and the user's reason."
	case errors.Is(err, reports.ErrIncomeTaxOrder):
		result.ErrorCode, result.ErrorHint = "income_tax_order", "A later year's recorded workpaper depends on this loss pool. Reverse later years first, newest first."
	case errors.Is(err, reports.ErrIncomeTaxUnverified):
		result.ErrorCode, result.ErrorHint = "income_tax_unverified", "Record the workpaper after the financial year has ended and the trial balance balances."
	case errors.Is(err, reports.ErrIncomeTaxNotRecorded), errors.Is(err, reports.ErrIncomeTaxNotFound):
		result.ErrorCode = "not_found"
	case errors.Is(err, ledger.ErrAccrualNotFound), errors.Is(err, reports.ErrAssetNotFound):
		result.ErrorCode = "not_found"
	case errors.Is(err, ledger.ErrAccrualSource), errors.Is(err, ledger.ErrAccrualPending), errors.Is(err, ledger.ErrAssetSourceLinked):
		result.ErrorCode = "schedule_source_conflict"
	case errors.Is(err, ledger.ErrAssetYearFrozen):
		result.ErrorCode = "asset_year_frozen"
	case errors.Is(err, invoicing.ErrDepreciationCalendar):
		result.ErrorCode = "depreciation_calendar_frozen"
	case errors.Is(err, reports.ErrDepreciationOrder):
		result.ErrorCode = "depreciation_order"
	case errors.Is(err, reports.ErrYearSchedulesPending):
		result.ErrorCode = "year_schedules_pending"
	case errors.Is(err, reports.ErrInvalidAsset):
		result.ErrorCode = "invalid_asset"
	case errors.Is(err, invoicing.ErrImportReviewRequired):
		result.ErrorCode, result.ErrorHint = "import_review_required", "Show the user each listed field with its snippet; pass corrected values in values, or list fields the user checked and accepts in confirmed. Supplier, invoice date, gross total and currency need a value."
	case errors.Is(err, invoicing.ErrImportInvalidField):
		result.ErrorCode, result.ErrorHint = "invalid_import_field", "Dates YYYY-MM-DD or D.M.YYYY, amounts in euros (e.g. 125.50), VAT rate a Finnish rate (e.g. 25.5), valid business ID, IBAN and payment reference, due date not before the invoice date."
	case errors.Is(err, invoicing.ErrImportTotals):
		result.ErrorCode, result.ErrorHint = "import_totals_mismatch", "Net + VAT must equal the gross total. Ask the user to read the totals on the original; never adjust a figure to make them agree."
	case errors.Is(err, invoicing.ErrImportCurrency):
		result.ErrorCode = "import_currency"
	case errors.Is(err, invoicing.ErrImportDuplicate):
		result.ErrorCode, result.ErrorHint = "possible_duplicate", "Show the user the listed purchases. Continue only if they confirm it is a different invoice, passing their reason as duplicate_reason."
	case errors.Is(err, invoicing.ErrImportMismatch):
		result.ErrorCode, result.ErrorHint = "import_mismatch", "Post exactly the reviewed supplier, invoice number, dates and gross total (purchase_import_extract with draft_id shows them), or correct the review with purchase_import_commit first."
	case errors.Is(err, invoicing.ErrImportNotFound):
		result.ErrorCode = "not_found"
	case errors.Is(err, invoicing.ErrEvidenceRequired):
		result.ErrorCode, result.ErrorHint = "evidence_required", "Use purchase_invoice_attach_voucher, purchase_document_verify and the reviewed draft_id and revision."
	case errors.Is(err, invoicing.ErrEvidenceOverride):
		result.ErrorCode = "invalid_evidence_override"
	case errors.Is(err, invoicing.ErrEvidenceStale):
		result.ErrorCode = "stale_purchase_draft"
	case errors.Is(err, files.ErrDuplicate):
		result.ErrorCode = "duplicate_evidence"
	case errors.Is(err, files.ErrIntegrity):
		result.ErrorCode = "evidence_integrity"
	case errors.Is(err, ledger.ErrSupportRequired):
		result.ErrorCode = "support_required"
	case errors.Is(err, invoicing.ErrIssueValidation):
		result.ErrorCode, result.ErrorHint = "issue_validation_failed", issueValidationHint(err)
	case errors.Is(err, invoicing.ErrReplacementReturnRequired):
		result.ErrorCode, result.ErrorHint = "replacement_return_required", "The original invoice's VAT return is confirmed (locked). A commercial credit (return, discount, cancellation) can be issued with purpose=commercial dated in an open period. Correcting an error in the original requires a replacement VAT return: an admin reopens the confirmed return with vat_return_correct, then the correction is posted in its period and a correction revision confirmed."
	case errors.Is(err, invoicing.ErrCreditDateLocked):
		result.ErrorCode, result.ErrorHint = "credit_date_locked", "Date the credit note (credit_date and vat_date) in an open period. A commercial credit is reported in its own period and leaves the original invoice and its confirmed return untouched."
	case errors.Is(err, invoicing.ErrCreditExceedsRemaining):
		result.ErrorCode, result.ErrorHint = "credit_exceeds_remaining", "Read creditable_lines with sales_invoice_get and credit at most the remaining quantity or gross per line."
	case errors.Is(err, invoicing.ErrCreditStale):
		result.ErrorCode, result.ErrorHint = "credit_stale", "The invoice was credited meanwhile. Re-read remaining_creditable_gross_cents with sales_invoice_get and retry only if another credit is really intended."
	case errors.Is(err, invoicing.ErrNothingToCredit):
		result.ErrorCode, result.ErrorHint = "nothing_to_credit", "Nothing remains creditable on this invoice."
	case errors.Is(err, invoicing.ErrCreditReasonRequired):
		result.ErrorCode, result.ErrorHint = "reason_required", "Give the reason for the credit; it is printed on the credit note."
	case errors.Is(err, invoicing.ErrPartialCreditLegacy):
		result.ErrorCode, result.ErrorHint = "partial_credit_legacy", "This invoice predates line tax facts; credit it in full (scope=full)."
	case errors.Is(err, invoicing.ErrInvalidCreditNote):
		result.ErrorCode, result.ErrorHint = "invalid_credit_note", "Use scope=full without lines, or scope=partial with lines giving either qty_milli or gross_cents per invoice_line_id; date the credit on or after the invoice."
	case errors.Is(err, invoicing.ErrInvalidDelivery):
		result.ErrorCode, result.ErrorHint = "invalid_delivery", "Record delivery of an issued document with a supported method, dated on or after the document date."
	case errors.Is(err, invoicing.ErrCreditNoteNotFound), errors.Is(err, invoicing.ErrNoIssuedDocument):
		result.ErrorCode = "not_found"
	case errors.Is(err, ledger.ErrOpeningInvalid):
		result.ErrorCode, result.ErrorHint = "opening_invalid", "Fix every listed error (data.errors) and preview again: the balance sheet must tie and itemised receivables, payables and fixed assets must equal their control accounts. A trial-balance-only migration needs not_itemised with the user's attestation."
	case errors.Is(err, ledger.ErrOpeningStale):
		result.ErrorCode, result.ErrorHint = "opening_preview_stale", "Call opening_balance_preview with exactly this payload, show it to the user and pass its digest as preview_digest."
	case errors.Is(err, ledger.ErrOpeningReplaceRequired):
		result.ErrorCode, result.ErrorHint = "opening_replace_required", "Opening balances are already posted. To correct them use action replace with the user's reason; it reverses the posted opening entry and voids its unsettled open items."
	case errors.Is(err, ledger.ErrOpeningSettled):
		result.ErrorCode, result.ErrorHint = "opening_items_settled", "An opening item was paid or an opening asset depreciated. Undo that payment or depreciation first, or correct the difference with a journal entry instead of replacing the opening."
	case errors.Is(err, ledger.ErrOpeningAttestationRequired):
		result.ErrorCode, result.ErrorHint = "attestation_required", "Give the user's attestation in their own words."
	case errors.Is(err, ledger.ErrOpeningActive):
		result.ErrorCode, result.ErrorHint = "opening_already_posted", "Opening balances are posted; correct them with action replace instead of skipping."
	case errors.Is(err, ledger.ErrOpeningNotFound):
		result.ErrorCode, result.ErrorHint = "not_found", "Stage a draft with opening_balance_create action save_draft, or pass the payload."
	case errors.Is(err, ledger.ErrOpeningItem):
		result.ErrorCode, result.ErrorHint = "opening_item", "Opening items carry no revenue, purchase or VAT. Record the payment, write off a bad debt with a journal entry, or correct the opening balances."
	case errors.Is(err, invoicing.ErrOpeningCSV):
		result.ErrorCode, result.ErrorHint = "invalid_csv", "Fix the listed header or rows; nothing was imported."
	case errors.Is(err, ledger.ErrUnbalanced):
		result.ErrorCode, result.ErrorHint = "unbalanced_entry", "Ensure debits equal credits and both totals are positive."
	case errors.Is(err, ledger.ErrPeriodLocked):
		result.ErrorCode, result.ErrorHint = lockErrorCode(err)
	case errors.Is(err, ledger.ErrManagedSource):
		result.ErrorCode, result.ErrorHint = "managed_source_entry", managedSourceHint(err)
	case errors.Is(err, ledger.ErrControlledReopenRequired):
		result.ErrorCode, result.ErrorHint = "controlled_reopen_required", "Confirmed VAT returns and sealed years are not unlocked generically; an admin must use the reopen action on the VAT return or year-end page (or vat_return_correct action reopen), with a reason."
	case errors.Is(err, ledger.ErrReasonRequired):
		result.ErrorCode, result.ErrorHint = "reason_required", "Give a written reason; it is stored in the audit log."
	case errors.Is(err, ledger.ErrAdminRequired):
		result.ErrorCode, result.ErrorHint = "admin_required", "Only an administrator can do this."
	case errors.Is(err, reports.ErrClosingRequired):
		result.ErrorCode, result.ErrorHint = "closing_required", "Post the closing entry with yearend_post_closing before sealing the year."
	case errors.Is(err, reports.ErrClosingStale):
		result.ErrorCode, result.ErrorHint = "closing_stale", "The year's P&L changed after closing; an admin must reopen the closing on the year-end page and close again."
	case errors.Is(err, reports.ErrPriorPLOpen):
		result.ErrorCode, result.ErrorHint = "prior_pl_open", "Close earlier financial years first."
	case errors.Is(err, reports.ErrLaterYearClosed):
		result.ErrorCode, result.ErrorHint = "later_year_closed", "Reopen the later financial year's closing first so its retained-earnings transfer can be recalculated."
	case errors.Is(err, reports.ErrDormantAttestationRequired):
		result.ErrorCode, result.ErrorHint = "dormant_attestation_required", "The year has nothing to close; pass dormant_attestation confirming the company had no business activity, if true."
	case errors.Is(err, reports.ErrNothingToClose):
		result.ErrorCode, result.ErrorHint = "nothing_to_close", "No P&L or prior result to close; seal a dormant year with yearend_lock_year and dormant_attestation."
	case errors.Is(err, invoicing.ErrOverAllocation):
		result.ErrorCode, result.ErrorHint = "over_allocation", "Allocate at most each invoice's outstanding amount, and classify any difference between the invoices and the unapplied bank amount as residuals (see bank_transaction_allocations_get)."
	case errors.Is(err, invoicing.ErrAllocationInvalid):
		result.ErrorCode, result.ErrorHint = "invalid_allocation", "Invoice amounts must be positive and listed once; residuals need a kind, a non-zero amount and an income or expense account; a write-off needs a positive amount and a reason."
	case errors.Is(err, invoicing.ErrAllocationUndone):
		result.ErrorCode, result.ErrorHint = "already_reversed", "The allocation has already been undone."
	case errors.Is(err, invoicing.ErrAllocationNotFound):
		result.ErrorCode = "not_found"
	case errors.Is(err, bank.ErrTxnAllocated):
		result.ErrorCode, result.ErrorHint = "bank_txn_allocated", "The row is partly allocated: allocate its remainder with bank_transaction_match_invoice allocations, classify it with bank_transaction_create_entry, or undo the allocations with payment_undo."
	case errors.Is(err, bank.ErrNotLinkable):
		result.ErrorCode, result.ErrorHint = "not_linkable", "Only an unlinked payment in the row's direction and within its unapplied amount can be linked; see preposted in bank_transaction_allocations_get."
	case errors.Is(err, bank.ErrTxnAlreadyMatched):
		result.ErrorCode, result.ErrorHint = "bank_txn_already_matched", "The row is already reconciled or ignored; undo its payment with payment_undo first."
	case errors.Is(err, bank.ErrMatchReference):
		result.ErrorCode, result.ErrorHint = "reference_mismatch", "The bank reference belongs to another issued document; allocate to that invoice."
	case errors.Is(err, bank.ErrMatchMismatch):
		result.ErrorCode, result.ErrorHint = "amount_mismatch", "Exact matches need equal amounts; use allocations for a partial or grouped payment."
	case errors.Is(err, bank.ErrNotPaymentEntry), errors.Is(err, invoicing.ErrPaymentNotFound):
		result.ErrorCode, result.ErrorHint = "not_a_payment", "payment_undo applies to sales/purchase payment, payment allocation and bank entries only."
	case errors.Is(err, ledger.ErrAlreadyReversed):
		result.ErrorCode, result.ErrorHint = "already_reversed", "The entry has already been reversed."
	case errors.Is(err, invoicing.ErrEUCustomerVATNumberRequired):
		result.ErrorCode, result.ErrorHint = "eu_vat_number_required", "Select a customer with a valid EU VAT number."
	case errors.Is(err, invoicing.ErrInvalidStatusTransition):
		result.ErrorCode, result.ErrorHint = "invalid_status_transition", "Only drafts can be edited; use a credit or reversal for posted invoices."
	case errors.Is(err, tax.ErrVATDeadlineMustBeFiledFromReturn):
		result.ErrorCode, result.ErrorHint = "vat_deadline_via_return", "Confirm the VAT return with vat_return_confirm; it closes the VAT deadline."
	case errors.Is(err, tax.ErrStatutoryDeadlineMustRecordFiling):
		result.ErrorCode, result.ErrorHint = "statutory_filing_via_year_end", "Record the actual 6B or PRH submission evidence with yearend_filing_record; printing or exporting never marks it filed."
	case errors.Is(err, reports.ErrYearNotReady):
		result.ErrorCode, result.ErrorHint = "year_not_ready", "Fix each failing gate from yearend_readiness_get, or record a reasoned yearend_attest where the gate is attestable."
	case errors.Is(err, reports.ErrPackReviewRequired):
		result.ErrorCode, result.ErrorHint = "pack_review_required", "Get yearend_statements_pack_get, review it with the user and pass its review_digest as pack_digest."
	case errors.Is(err, reports.ErrPackStale):
		result.ErrorCode, result.ErrorHint = "pack_stale", "The books, notes or attestations changed since the review; get yearend_statements_pack_get again and review the new pack."
	case errors.Is(err, reports.ErrInvalidSignOff):
		result.ErrorCode, result.ErrorHint = "invalid_sign_off", "Give preparer, signatories and board_approved_on (after the year end, not in the future); auditor_name and auditor_report_on when audited."
	case errors.Is(err, reports.ErrGateNotAttestable):
		result.ErrorCode, result.ErrorHint = "gate_not_attestable", "Only failing attestable gates accept an attestation; fix the others in the books."
	case errors.Is(err, reports.ErrAttestationNotFound), errors.Is(err, reports.ErrNoStatementVersion):
		result.ErrorCode = "not_found"
	case errors.Is(err, ledger.ErrInvalidAccount), errors.Is(err, reports.ErrActorRequired), errors.Is(err, reports.ErrAttestationLength), errors.Is(err, reports.ErrInvalidAdoption),
		errors.Is(err, reports.ErrInvalidFiling):
		result.ErrorCode = "invalid_arguments"
	case errors.Is(err, reports.ErrAdoptionRecorded), errors.Is(err, reports.ErrFilingRecorded):
		result.ErrorCode, result.ErrorHint = "already_recorded", "Evidence is immutable; reopen the year to create a new statement version if the facts changed."
	case errors.Is(err, reports.ErrFilingEvidenceRequired):
		result.ErrorCode, result.ErrorHint = "evidence_required", "Give the authority's reference or attach the receipt."
	case errors.Is(err, reports.ErrFilingOrder):
		result.ErrorCode, result.ErrorHint = "filing_order", "Record the submission before the acceptance."
	case errors.Is(err, reports.ErrAdoptionRequired):
		result.ErrorCode, result.ErrorHint = "adoption_required", "Record the general meeting's adoption with yearend_adoption_record before the PRH filing."
	case errors.Is(err, tax.ErrEUSalesDeadlineMustRecordSubmission):
		result.ErrorCode, result.ErrorHint = "eu_sales_deadline_via_list", "Record actual submission evidence with eu_sales_list_submit to complete the deadline."
	case errors.Is(err, reports.ErrAssetHasDepreciations):
		result.ErrorCode, result.ErrorHint = "asset_has_depreciations", "Record a disposal date instead of deleting a depreciated asset."
	case errors.Is(err, tax.ErrUnsupportedVATTreatment):
		result.ErrorCode, result.ErrorHint = "unsupported_vat_treatment", "This VAT scenario is not supported — handle it with an accountant / manual adjustment. Do not retry with another treatment unless it is factually correct."
	case errors.Is(err, tax.ErrAmbiguousVATTreatment):
		result.ErrorCode, result.ErrorHint = "ambiguous_vat_treatment", "Choose eu_goods or eu_services for EU B2B, or non_eu_services for services from or to outside the EU."
	case errors.Is(err, tax.ErrInvalidVATTreatment):
		result.ErrorCode, result.ErrorHint = "invalid_vat_treatment", "Use a supported vat_treatment or line vat_code."
	case errors.Is(err, tax.ErrExemptGroundsRequired):
		result.ErrorCode, result.ErrorHint = "exempt_grounds_required", "Provide exempt_grounds on each exempt line or on the invoice."
	case errors.Is(err, tax.ErrReverseChargeRateRequired):
		result.ErrorCode, result.ErrorHint = "reverse_charge_rate_required", "Give the Finnish VAT rate (vat_rate_bp) that applies to the reverse-charge purchase."
	case errors.Is(err, tax.ErrUnsupportedVATRate):
		result.ErrorCode, result.ErrorHint = "vat_rate_not_valid_on_tax_date", "Use the VAT rate in force on the tax date (vat_date, else invoice date): 24 % before 2024-09-01, 25.5 % from then; 14 % before 2026-01-01, 13.5 % from then."
	case errors.Is(err, tax.ErrTaxDateOutOfRange), errors.Is(err, invoicing.ErrInvalidVATDate):
		result.ErrorCode, result.ErrorHint = "invalid_vat_date", "The tax date must be on or after the bookkeeping start and inside the VAT liability period when VAT applies. Refer reverse charge outside this period to an accountant."
	case errors.Is(err, invoicing.ErrGrossNetMismatch):
		result.ErrorCode, result.ErrorHint = "gross_net_mismatch", "The expected totals do not match the computed lines; check amounts, price_basis and rates."
	case errors.Is(err, invoicing.ErrDraftNeedsReview):
		result.ErrorCode, result.ErrorHint = "draft_needs_review", "Update the draft with sales_invoice_update_draft (choose VAT treatment) before finalising."
	case errors.Is(err, ledger.ErrArchivedAccount):
		result.ErrorCode, result.ErrorHint = "archived_account", "Choose an active account; archived accounts accept no new postings."
	case errors.Is(err, ledger.ErrAccountRole):
		result.ErrorCode, result.ErrorHint = "invalid_account_role", "Use a sales or revenue account for sales and an expense or eligible asset account for purchases. Managed control accounts require their source workflow."
	case errors.Is(err, ledger.ErrChartMapping):
		result.ErrorCode, result.ErrorHint = "invalid_pma_mapping", "Assign every listed account a compatible posting group and role in Accounts."
	case errors.Is(err, ledger.ErrVATDefault):
		result.ErrorCode, result.ErrorHint = "invalid_vat_default", "Choose domestic and a rate family, or a supported treatment with an appropriate rate family for the direction."
	case errors.Is(err, invoicing.ErrInvalidProduct), errors.Is(err, invoicing.ErrProductInactive), errors.Is(err, invoicing.ErrProductNotFound):
		result.ErrorCode, result.ErrorHint = "invalid_product", "Choose an active product with an eligible account for the invoice direction."
	case errors.Is(err, ledger.ErrVATClassification), errors.Is(err, ledger.ErrAlreadyClassified), errors.Is(err, ledger.ErrManagedVATPosting):
		result.ErrorCode, result.ErrorHint = "invalid_vat_classification", "Classify only manual postings on VAT accounts: output classes on 2960, input classes on 1918; domestic output and all reverse charges need vat_rate_bp."
	case errors.Is(err, vat.ErrUnclassifiedVAT):
		result.ErrorCode, result.ErrorHint = "unclassified_vat_postings", "Classify the listed manual VAT postings with journal_vat_classify before confirming."
	case errors.Is(err, vat.ErrReturnVariance):
		result.ErrorCode, result.ErrorHint = "vat_return_variance", "Read variances from vat_return_get, correct the listed entries or postings until the list is empty, then confirm again."
	case errors.Is(err, vat.ErrStaleReturn):
		result.ErrorCode, result.ErrorHint = "vat_return_stale", "The return changed after review: call vat_return_get again, show the new fields to the user and pass its input_digest."
	case errors.Is(err, vat.ErrPeriodNotEnded):
		result.ErrorCode, result.ErrorHint = "vat_period_not_ended", "A VAT return can be confirmed only after its period has ended."
	case errors.Is(err, vat.ErrReturnLocked):
		result.ErrorCode, result.ErrorHint = "vat_return_locked", "A confirmed return is never edited. Post the correction (reversal, credit or adjustment) in an open period, which belongs to that period's return; only a correction of the period itself needs vat_return_correct (admin reopen with reason, explicit postings, then confirm a correction revision)."
	case errors.Is(err, vat.ErrReopenRequired):
		result.ErrorCode, result.ErrorHint = "vat_reopen_required", "Correcting the confirmed period itself needs the controlled reopen first: vat_return_correct with action reopen (admin, reason). The default is a reversal or credit in an open period."
	case errors.Is(err, vat.ErrCorrectionRequired):
		result.ErrorCode, result.ErrorHint = "vat_correction_required", "The reopened return's figures differ from its confirmed revision: review pending_delta in vat_return_get and confirm the next revision with vat_return_correct (action confirm, reason, input_digest)."
	case errors.Is(err, vat.ErrNoCorrection):
		result.ErrorCode, result.ErrorHint = "vat_no_correction", "Nothing changed versus the confirmed revision; lock the period again with vat_return_confirm and its input_digest."
	case errors.Is(err, vat.ErrNothingToCorrect), errors.Is(err, vat.ErrNotConfirmed), errors.Is(err, vat.ErrNotFiled):
		result.ErrorCode, result.ErrorHint = "vat_return_not_confirmed", "Review the return with vat_return_get and confirm it with vat_return_confirm first."
	case errors.Is(err, vat.ErrSilentPeriodMove):
		result.ErrorCode, result.ErrorHint = "vat_silent_period_move", "Tax events of the confirmed revision left the period. Facts never move between periods silently: restore them, and post an explicit reversal or adjustment instead."
	case errors.Is(err, vat.ErrRevisionNotFound):
		result.ErrorCode, result.ErrorHint = "vat_revision_not_found", "Use a revision number listed in filing.revisions of vat_return_get (1 = R0)."
	case errors.Is(err, vat.ErrStaleRevision):
		result.ErrorCode, result.ErrorHint = "vat_revision_stale", "The active revision changed; read vat_return_get again and use filing.active_revision."
	case errors.Is(err, vat.ErrEvidenceRequired):
		result.ErrorCode, result.ErrorHint = "vat_evidence_required", "Give Vero's reference (vero_reference) or attach the receipt (attachment_id, or filename and content_base64). Never invent a reference."
	case errors.Is(err, vat.ErrInvalidChannel):
		result.ErrorCode, result.ErrorHint = "invalid_arguments", "channel is omavero, file_upload or paper."
	case errors.Is(err, vat.ErrAlreadySubmitted), errors.Is(err, vat.ErrAlreadyAccepted):
		result.ErrorCode, result.ErrorHint = "vat_evidence_immutable", "This revision's evidence is already recorded and immutable; a different submission belongs to a correction revision."
	case errors.Is(err, vat.ErrNotSubmitted):
		result.ErrorCode, result.ErrorHint = "vat_not_submitted", "Record the submission (action submit) before Vero's acceptance (action accept)."
	case errors.Is(err, vat.ErrInvalidFilingDate):
		result.ErrorCode, result.ErrorHint = "vat_invalid_date", "Use YYYY-MM-DD, not in the future: submission on or after the period's last day, acceptance on or after the submission, settlement after the period."
	case errors.Is(err, vat.ErrNothingOutstanding), errors.Is(err, vat.ErrOverSettlement), errors.Is(err, vat.ErrSettlementKind):
		result.ErrorCode, result.ErrorHint = "vat_settlement_amount", "Read filing.outstanding_cents from vat_return_get: positive means pay (kind payment), negative means a refund is due (kind refund); record at most that amount."
	case errors.Is(err, vat.ErrSettlementAccount):
		result.ErrorCode, result.ErrorHint = "vat_settlement_account", "Settle against an active bank account (default 1910)."
	case errors.Is(err, vat.ErrSettlementBankTxn):
		result.ErrorCode, result.ErrorHint = "vat_settlement_bank_txn", "Use an unmatched bank transaction on 1910 with the same direction, amount and date, or omit bank_transaction_id."
	case errors.Is(err, vat.ErrReturnReopened):
		result.ErrorCode, result.ErrorHint = "vat_return_reopened", "The return is reopened for correction; confirm it (vat_return_confirm or vat_return_correct) before recording evidence or settlement."
	case errors.Is(err, vat.ErrTransferPending):
		result.ErrorCode, result.ErrorHint = "vat_transfer_pending", "Review prior VAT postings, then use the controlled reopen and confirm again to transfer VAT to 2960 before settlement."
	case errors.Is(err, vat.ErrSettlementNotFound):
		result.ErrorCode = "not_found"
	case errors.Is(err, vat.ErrSettlementReversed):
		result.ErrorCode, result.ErrorHint = "already_reversed", "The settlement has already been reversed."
	case errors.Is(err, vat.ErrFilingConflict):
		result.ErrorCode, result.ErrorHint = "vat_filing_conflict", "Use a period of the company's VAT frequency; check earlier filing marks, month locks and the audit log on the VAT page."
	case errors.Is(err, files.ErrFileTooLarge), errors.Is(err, files.ErrUnsupportedType):
		result.ErrorCode, result.ErrorHint = "invalid_voucher_file", "Use a PDF, JPG or PNG up to 10 MB."
	}
	return result
}

// lockErrorCode explains the lock reason that blocks a date: a filed VAT
// return, a sealed year, a manual lock or a posted closing.
func lockErrorCode(err error) (string, string) {
	le, ok := ledger.AsLockError(err)
	if !ok {
		return "period_locked", "Post a correction in an open period."
	}
	primary := le.Primary()
	switch primary.Reason {
	case ledger.LockYearClose:
		return "period_locked", fmt.Sprintf("Financial year %s is sealed; nothing can be posted in %s. Post the correction in an open year or have an admin reopen the year with a reason.", primary.Ref, le.Period)
	case ledger.LockManual:
		return "period_locked", fmt.Sprintf("An admin locked %s manually; post in an open period or ask an admin to unlock it with a reason.", le.Period)
	case ledger.LockClosingEntry:
		return "year_closed", fmt.Sprintf("Financial year %s has a posted closing entry, so P&L postings in it are refused; post in the next year or have an admin reopen the closing.", primary.Ref)
	case ledger.LockVATFiling:
		return "period_locked", fmt.Sprintf("VAT return %s is confirmed (locked): postings that change VAT are refused in %s. VAT-neutral adjustments are allowed until the year is sealed; otherwise correct in an open VAT period or have an admin reopen the return.", primary.Ref, le.Period)
	}
	return "period_locked", "Post a correction in an open period."
}

func managedSourceHint(err error) string {
	var mse *ledger.ManagedSourceError
	if errors.As(err, &mse) {
		return "Use " + ledger.WorkflowDescription(mse.Workflow) + " instead of journal_entry_reverse."
	}
	return "Correct this entry through its source workflow instead of journal_entry_reverse."
}
