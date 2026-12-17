---
name: finn-kirjanpito
description: Operate double-entry bookkeeping, sales/purchase invoicing, Finnish VAT returns, bank reconciliation, and year-end closing for a Finnish Oy via the finn-kirjanpito MCP server.
---

# finn-kirjanpito

## Connecting to finn-kirjanpito (MCP Setup)

In Settings → API Tokens create a **read** token for inspection/reporting or a **write** token for bookkeeping. Copy the token once and store it as a secret, never in a conversation or source control. Configure Hermes Agent in `~/.hermes/config.yaml`:

```yaml
mcp_servers:
  finn_kirjanpito:
    url: "https://books.example.fi/mcp"
    headers:
      Authorization: "Bearer ${FINN_KIRJANPITO_TOKEN}"
```

Call `context_get` with `{}` first in every session to load the company, VAT registration and period, financial year, current date, rates and attention items. Use `tools/list` for the authoritative current input schemas; available tools depend on token scope and user role.

## Finnish Oy Bookkeeping Quick Reference

The app supports a two-founder Finnish limited company (Osakeyhtiö, Oy), FAS/PMA micro-company reporting and an immutable double-entry ledger (KPL 2:5). Amounts are integer euro cents (`12550` = €125.50), quantities integer milli-units (`1000` = 1.000), VAT integer basis points (`2550` = 25.5%, `1350` = 13.5%, `1000` = 10%, `0` = 0%). Rates are resolved by the tax point (`vat_date`, else the invoice date): standard `2400` before 2024-09-01 and `2550` from then; middle `1400` before 2026-01-01 and `1350` from then. Dates use `YYYY-MM-DD`.

| Account | Purpose |
|---|---|
| 1910 | Pankkitili / bank |
| 1700 | Myyntisaamiset / receivables |
| 1918 | Alv-saaminen / VAT receivable |
| 2800 | Ostovelat / payables |
| 2960 | Alv-velka / VAT payable |
| 2010 | Osakepääoma / share capital |
| 2080 | Retained earnings |
| 2090 | Current profit |
| 4000 | Myyntitulot / sales |
| 4010 | EU service sales 0% |
| 6100 | Ohjelmistot ja pilvipalvelut |
| 6300 | Pankkikulut |
| 8000 | Poistot |

Verify rules before acting with `docs_search`, `docs_read`, and `glossary_get`. Verify the current chart with `accounts_list`.

## Standard Workflows (Tool-by-Tool)

1. **Sales and collection:** `contacts_list` or `contact_create` (EU B2B requires a customer VAT number); `sales_invoice_create_draft` with `customer_name`, `date`, `due_date`, `vat_treatment` (`domestic`, `zero_rated_export`, `eu_goods`, `eu_services`, `non_eu_services`, `exempt` + `exempt_grounds`, `out_of_scope`), optional `contact_id`, `vat_date`, `price_basis` (`net`/`gross`), and `lines` containing `description`, `unit_price_cents`, `vat_rate_bp` and optional `qty_milli` / per-line `vat_code`. Unsupported scenarios (construction/scrap reverse charge, imports, margin scheme, cash basis, advances, travel) return `unsupported_vat_treatment`: do not retry with another treatment; refer the user to an accountant. Optional `supply_date` is the date of supply. Review totals with the user; `sales_invoice_finalise` validates the legally required seller, buyer, date and VAT fields (`issue_validation_failed` lists each field in its hint: fix seller data with `company_update`, buyer data with `contact_update`, dates on the draft, then retry; no number is consumed), assigns a gap-free `YYYY-NNNN` number, posts Dr 1700 / Cr 4000 + 2960 and freezes the issued copy (`issued_document` with hashes). Issued is not delivered: after the user sends it, call `sales_document_record_delivery` (`invoice_id` or `credit_note_id`, `delivered_on`, `method`). When paid call `sales_invoice_mark_paid` with `invoice_id`, `pay_date` (and `amount_cents` for a partial payment), or reconcile through bank. Status is derived from payments: `partially_paid` until nothing is outstanding.
   **Credit notes:** `sales_invoice_get` returns `creditable_lines` and `remaining_creditable_gross_cents`. `sales_invoice_credit` (confirmation flow) needs `invoice_id`, `credit_date`, `reason`; optional `scope` (`full` default or `partial` with `lines` of `invoice_line_id` + `qty_milli` or `gross_cents`), `purpose` (`commercial` default: reported in the credit's own period; `error_correction`: reported in the original's VAT period), `vat_date` and `expected_remaining_gross_cents` (pass the value you read to prevent double crediting). It issues a numbered `YYYY-CNNNN` credit note at the original rates and never changes the original. Read them with `sales_credit_notes_list` / `sales_credit_note_get`.
2. **Purchases and foreign SaaS reverse charge:** `purchase_draft_create`, then `purchase_invoice_attach_voucher` with `draft_id` and `attachment_id` or `filename` and `content_base64` (PDF/JPG/PNG). Use `purchase_documents_list` and have the user review each original before confirming `purchase_document_verify` with `draft_id` and `voucher_id`. Review supplier, reference, supply, dates, amounts and VAT eligibility. Confirm `purchase_invoice_create` with `draft_id`, latest `revision`, `supplier_name`, `date`, `due_date`, `vat_treatment` (e.g. `non_eu_services` or `eu_services`) and `lines` with `description`, `account_code: "6100"`, `unit_price_cents`, `vat_rate_bp: 2550` and optional `qty_milli`. For receipts use `price_basis: "gross"` with `expected_total_gross_cents`/`expected_total_vat_cents`; set `deductible_pct_bp` for partial or no recovery.
   **Invoice import (review assistant):** `purchase_import_extract` with `attachment_id` or `filename` + `content_base64` reads the PDF text layer locally (no OCR, no external model) and stages it on a new draft with proposed fields (`value`, `confidence`, `low_confidence`, `snippet`, `location`), `warnings` and `duplicates`. Scanned files return `text_status: "no_text"` and no values: ask the user to read them. Show every field and snippet to the user; never fill gaps or reconcile totals yourself. Save their decision with `purchase_import_commit` (`draft_id`, `revision`, corrected `values`, `confirmed` low-confidence fields they checked, `duplicate_reason` only if they say it is a different invoice); your values are labelled AI-assisted. Then `purchase_document_verify` and `purchase_invoice_create` with exactly the reviewed supplier, invoice number, dates and gross total (`import_mismatch` otherwise). Nothing is posted by the import. Never invent alternative evidence. Manual `journal_entry_create` requires `support_reference` locating the retained document; lines on 1918/2960 need `vat_class` (or classify later with `journal_vat_classify`); unclassified lines block filing.
3. **Bank CSV:** `bank_import_preview` with `csv_content` (UTF-8) or `content_base64` (original bytes), `iban`, `period_start`, `period_end`, `statement_opening_cents` and `statement_closing_cents`. Review mapped rows, skipped lines, duplicate hashes, overlaps and the source balance check. Optionally select `profile_name` or set `save_profile` before previewing. Call `bank_import_commit` with the same arguments and `preview_digest`; set `replace_overlaps` only with explicit user approval of the listed replacement batches. List unmatched rows via `bank_transactions_list`; use `bank_transaction_match_invoice`, `bank_transaction_create_entry` or `bank_transaction_ignore` as appropriate. For partial, split or grouped payments read `bank_transaction_allocations_get` (open invoices with outstanding, verified-reference suggestion, preposted payments), then call `bank_transaction_match_invoice` with `allocations` (`invoice_id`, `amount_cents`) and, when the bank amount differs, `residuals` (`kind` `bank_fee`/`interest`/`rounding`/`fx`/`write_off`/`other`, signed `amount_cents`: positive settles without cash, negative classifies extra cash; `account_code`; `reason`, required for `write_off`). Use `preview: true` first and show the journal lines to the user. Never guess between equal-amount invoices without a reference: ask. Anything not allocated stays open on the row. Link a payment already booked by hand with `link_entry_id` instead of posting it twice. Undo an allocation with `payment_undo` (`allocation_id` or `entry_id`, `reason`) through the confirmation flow; `open_items_get` checks AR/AP items against 1700/2800 at a date. Check the cutoff reconciliation in `bank_status_get`.
4. **VAT:** `vat_periods_list`, then `vat_return_get` with `period`. Show `summary.warnings` and the `boxes` marked `reported` (`mytax_boxes` maps field → cents). A nil return (`no_activity_056`) requires field 056 alone. Follow variance links and classify manual VAT lines with `journal_vat_classify`. A `legacy_mark` is not a confirmed snapshot. When `can_confirm` and the user approves the figures, use the confirmation-token flow for `vat_return_confirm` with `period` and the reviewed `summary.input_digest`. It freezes R0, transfers deductible VAT from 1918 to 2960 once and locks the months (`vat_period_mark_filed` is a deprecated alias). Nothing is sent to Vero.
   **Filing:** Follow `summary.next_step` and `summary.filing`. Pass `period` and `revision` from `summary.filing.active_revision` (1 = R0) for evidence and settlement. `vat_return_export_csv` with `revision` gives a summary, not a submission file. After the user submits externally, record their evidence with `vat_return_submit` (`action: "submit"`, `channel` `omavero`/`file_upload`/`paper`, `date`, optional `submitted_time` HH:MM in Finland, `vero_reference` and/or a receipt via `attachment_id` or `filename` + `content_base64`). Record acceptance separately (`action: "accept"`, `date`, its own reference or receipt). Never invent a reference or infer acceptance.
   **Settlement:** The user pays in their bank using OmaVero payment details. Record each actual payment or refund with `vat_settlement` (`action: "record"`, `date`, `amount_cents` up to the absolute outstanding balance, `bank_reference`, optional `bank_transaction_id` to match an imported row; `action: "reverse"` with `settlement_id` and `reason`). If `transfer_pending`, review pre-upgrade postings before controlled reopen and reconfirmation.
   **Corrections:** Prefer credits/reversals in an open period. Replacing the original period's return needs `vat_return_correct` (`action: "reopen"`, admin, `reason`; post explicit correcting entries; then `action: "confirm"` with `reason` and the new `input_digest`). This freezes the full R1, R2… with the delta and posts only the VAT transfer difference. Relock unchanged figures with `vat_return_confirm`.
5. **Year-end:** `yearend_status_get` with `year`; clear missing receipts, unmatched bank rows and unfiled VAT. Review `yearend_assets_list` and use `yearend_asset_create` if needed. After approval, use the confirmation-token flow for `yearend_post_depreciation`; post accruals with `journal_entry_create`, then approve and `yearend_post_closing` (VAT-neutral, so it works after Q4 VAT is filed; repeating it is a no-op). Save `yearend_notes_save`. Check `yearend_readiness_get`: fix failing gates in the books, and use `yearend_attest` (with the user's reason) only for attestable gates the user has reviewed. Obtain `yearend_statements_pack_get`, review it with the user, then approve `yearend_lock_year` with its `review_digest` as `pack_digest` and the sign-off (`preparer`, `signatories`, `board_approved_on`, auditor fields if audited). It also needs the posted closing, or `dormant_attestation` for a year with nothing to close, and freezes a hashed statement version. After the user files outside the app, record evidence with `yearend_filing_record` (kind `6b` or `prh`; PRH needs `yearend_adoption_record` first). Reading or printing the pack never marks anything filed. Remind the user about Form 6B (four months) and PRH Trade Register filing (eight months; ytj.fi).
6. **Opening balances (tilinavaus):** for a migration or a first year in the app, `opening_balance_get` first. Parse the user's lists with `opening_items_import` (`kind` `receivables`/`payables`/`assets`, `csv`; writes nothing). Call `opening_balance_preview` with `cutover_date`, `source_note` (where the figures come from), `balances` (`account_code`, `amount_cents` in the account's natural sign), `receivables` (`customer`, `invoice_number`, `date`, `due_date`, `amount_cents`), `payables` (`supplier`, `reference`, ...), `assets`, optional prior-year `comparatives` (income/expense totals) and, for a mid-year cutover, `comparative_balances` (the balance sheet at the prior year end, must tie; at a first-day cutover it must equal `balances`) so the first statements have comparatives. Fix every `errors` item (`unbalanced`, `receivables_mismatch`, `payables_mismatch`, `assets_mismatch`, ...): never force the tie with a plug line. After the user approves the preview, use the confirmation-token flow for `opening_balance_create` with the same payload and `preview_digest`. Repeating it is a no-op. Payments of opening items (`sales_invoice_mark_paid`, `purchase_invoice_mark_paid`, bank match) create no revenue or VAT; opening items cannot be credited or reversed. To correct a posted opening use `action: "replace"` with `reason` (`controlled_reopen_required` after a lock). Use `not_itemised` + `not_itemised_attestation` only when the user confirms no itemised lists exist, and repeat the warning. A company with nothing to open uses `action: "skip"` with `attestation`.

## Mandatory Guardrails

- Never edit or delete posted entries: use `journal_entry_reverse` for manual entries, `sales_invoice_credit` for sales invoices, `purchase_invoice_reverse` for purchase invoices and `payment_undo` for payments and bank entries.
- For locks, filing VAT, depreciation, closing, reversal, credit, asset deletion and sensitive company tax/FY changes, call the tool first without a token. Present its `confirmation_required` summary to the human. Only after explicit approval in the current conversation, repeat the identical call with the returned `confirmation_token`. Tokens expire and are single-use; never invent or reuse one.
- Never mark VAT deadlines via `deadline_set_status`; use `vat_return_confirm`. A confirmed return is not submitted until `vat_return_submit` records the user's evidence.
- This is general information, not legal or tax advice. Recommend a Finnish accountant (KLT) for first year-end 6B review, payroll/TyEL, share issues, VAT audits, crypto/investments, or approaching audit limits (€100k balance sheet / €200k turnover / 3 employees). Confirm current legal requirements.

## Example Prompts

- Record this €49.00 GitHub Copilot invoice from 2026-03-05 as reverse-charge SaaS.
- Check our Q1 2026 VAT return and tell me what to enter into MyTax.
- Import this OP bank CSV and match what you can.
- Walk me through our 2026 year-end checklist.
- Draft a domestic invoice for the agreed work and show the totals.
- Find missing purchase receipts and explain what is needed.

## Troubleshooting

| Symptom | Action |
|---|---|
| HTTP 401 | Check Bearer token, expiry and revocation; create a new token if needed. |
| HTTP 403 | Check browser permissions/CSRF or role; use the correct token and user. Tool scope/role failures may instead be returned as MCP `isError`. |
| HTTP 429 | Respect `Retry-After`, then retry; reduce request rate. |
| HTTP 404 | An expired or deleted `Mcp-Session-Id` requires a new `initialize`. |
| `period_locked` | The hint names the reason: a confirmed VAT return refuses only VAT-changing postings (VAT-neutral adjustments stay allowed until the year is sealed); a sealed year or manual lock refuses everything. Post in an open period, or ask an admin to use the reopen workflow (VAT return page or year-end page) with a reason. |
| `year_closed` | The year's closing entry is posted, so P&L postings in it are refused; post in the next year or ask an admin to reopen the closing. |
| `issue_validation_failed` | The hint lists what blocks issue (e.g. `seller.vat_number required`, `buyer.vat_id invalid`). Fix the company, contact or draft and retry; nothing was posted. |
| `credit_exceeds_remaining` / `nothing_to_credit` / `credit_stale` | Re-read `sales_invoice_get` for `creditable_lines` and `remaining_creditable_gross_cents`; never resubmit a stale credit unless the user intends another one. |
| `credit_date_locked` | The credit note date or tax point is in a locked period. Date a commercial credit in an open period; the original and its filed return stay untouched. |
| `replacement_return_required` | An error correction of a confirmed VAT period needs a replacement return (`vat_return_correct`: admin reopen with reason, then a correction revision). For a return/discount/cancellation use `purpose: "commercial"` with an open date instead. |
| `managed_source_entry` | `journal_entry_reverse` only reverses manual entries. Use the source workflow named in the hint: `sales_invoice_credit`, `purchase_invoice_reverse`, `payment_undo`, or the year-end page for depreciation and closings. |
| `controlled_reopen_required` | Confirmed VAT returns and sealed years cannot be unlocked generically; an admin reopens them with a reason (VAT page or `vat_return_correct`, year-end page). |
| `closing_required` / `dormant_attestation_required` | Post `yearend_post_closing` before `yearend_lock_year`; a year with nothing to close needs `dormant_attestation`. |
| `year_not_ready` | The message names the failing readiness gates; fix them (see `fix_url` in `yearend_readiness_get`) or, for attestable gates the user reviewed, `yearend_attest`. |
| `pack_review_required` / `pack_stale` | Get `yearend_statements_pack_get` again, review the new pack with the user and pass its `review_digest`. |
| `statutory_filing_via_year_end` | 6B/PRH deadlines complete only from `yearend_filing_record` submission evidence, never from `deadline_set_status`. |
| `unbalanced_entry` | Ensure debit and credit cents are equal and positive. |
| `eu_vat_number_required` | Select a customer with a valid EU VAT number. |
| `vat_deadline_via_return` | Confirm through `vat_return_confirm`; record the OmaVero submission with `vat_return_submit`. |
| `vat_return_locked` / `vat_reopen_required` / `vat_correction_required` | A confirmed return is never edited. Correct in an open period, or replace the period's own return with `vat_return_correct` (admin reopen with reason, explicit postings, confirm with reason and new `input_digest`). |
| `vat_evidence_required` / `vat_evidence_immutable` / `vat_not_submitted` | Submission and acceptance each need Vero's reference or a receipt; evidence is recorded once; record the submission before the acceptance. |
| `vat_settlement_amount` / `vat_return_reopened` | Read `filing.outstanding_cents`: positive → payment, negative → refund, at most that amount; confirm a reopened return first. |
| `vat_return_variance` | Events and VAT ledger accounts disagree; fix every item in `variances` from `vat_return_get`, then confirm. |
| `vat_return_stale` | The return changed after review; read `vat_return_get` again, show the new fields and pass its `input_digest`. |
| `vat_period_not_ended` | Confirm a return only after its period has ended. |
