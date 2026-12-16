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

1. **Sales and collection:** `contacts_list` or `contact_create` (EU B2B requires a customer VAT number); `sales_invoice_create_draft` with `customer_name`, `date`, `due_date`, `vat_treatment` (`domestic`, `zero_rated_export`, `eu_goods`, `eu_services`, `non_eu_services`, `exempt` + `exempt_grounds`, `out_of_scope`), optional `contact_id`, `vat_date`, `price_basis` (`net`/`gross`), and `lines` containing `description`, `unit_price_cents`, `vat_rate_bp` and optional `qty_milli` / per-line `vat_code`. Unsupported scenarios (construction/scrap reverse charge, imports, margin scheme, cash basis, advances, travel) return `unsupported_vat_treatment`: do not retry with another treatment; refer the user to an accountant. Review totals with the user; `sales_invoice_finalise` assigns a gap-free `YYYY-NNNN` number and posts Dr 1700 / Cr 4000 + 2960. When paid call `sales_invoice_mark_paid` with `invoice_id`, `pay_date`, or reconcile through bank.
2. **Foreign SaaS reverse charge:** `accounts_list`; `purchase_invoice_create` with `supplier_name`, `date`, `due_date`, `vat_treatment: "non_eu_services"` (or `eu_services` / `eu_goods`) and `lines` with `description`, `account_code: "6100"`, `unit_price_cents`, `vat_rate_bp: 2550` (and optional `qty_milli`). The app posts expense and VAT receivable against payable and VAT liability. For receipts use `price_basis: "gross"` with `expected_total_gross_cents`/`expected_total_vat_cents`; set `deductible_pct_bp` for partial or no recovery (non-deductible VAT goes to the expense). Manual `journal_entry_create` lines on 1918/2960 need `vat_class` (or classify later with `journal_vat_classify`); unclassified lines block filing. Attach the receipt immediately with `purchase_invoice_attach_voucher` using `invoice_id`, `filename`, and `content_base64` for PDF/JPG/PNG.
3. **Bank CSV:** `bank_import_preview` with `csv_content`, inspect errors and duplicates; `bank_import_commit` with `csv_content`, optional `statement_closing_cents` and `skip_duplicates`; `bank_transactions_list` with `filter: "unmatched"`. Use `bank_transaction_match_invoice` (`txn_id`, `kind`, `invoice_id`), `bank_transaction_create_entry` (`txn_id`, `account_code`, e.g. `6300`), or `bank_transaction_ignore` (`txn_id`, `reason`). Check `bank_status_get` for `mismatch: false`.
4. **VAT:** `vat_periods_list`, then `vat_return_get` with `period`; review ledger variance and nil returns (nil returns also need filing). Present MyTax amounts. After the user confirms actual filing in MyTax, use the confirmation-token flow for `vat_period_mark_filed`; it locks months and closes the VAT deadline.
5. **Year-end:** `yearend_status_get` with `year`; clear missing receipts, unmatched bank rows and unfiled VAT. Review `yearend_assets_list` and use `yearend_asset_create` if needed. After approval, use the confirmation-token flow for `yearend_post_depreciation`; post accruals with `journal_entry_create`, then approve and `yearend_post_closing` (VAT-neutral, so it works after Q4 VAT is filed; repeating it is a no-op). Save `yearend_notes_save`, obtain `yearend_statements_pack_get`, then approve `yearend_lock_year` (it needs the posted closing, or `dormant_attestation` for a year with nothing to close). Remind the user about Form 6B (four months) and PRH Trade Register filing (eight months; ytj.fi).

## Mandatory Guardrails

- Never edit or delete posted entries: use `journal_entry_reverse` for manual entries, `sales_invoice_credit` for sales invoices, `purchase_invoice_reverse` for purchase invoices and `payment_undo` for payments and bank entries.
- For locks, filing VAT, depreciation, closing, reversal, credit, asset deletion and sensitive company tax/FY changes, call the tool first without a token. Present its `confirmation_required` summary to the human. Only after explicit approval in the current conversation, repeat the identical call with the returned `confirmation_token`. Tokens expire and are single-use; never invent or reuse one.
- Never mark VAT deadlines via `deadline_set_status`; use `vat_period_mark_filed` after actual filing.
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
| `period_locked` | The hint names the reason: a filed VAT return refuses only VAT-changing postings (VAT-neutral adjustments stay allowed until the year is sealed); a sealed year or manual lock refuses everything. Post in an open period, or ask an admin to use the reopen workflow (VAT return page or year-end page) with a reason. |
| `year_closed` | The year's closing entry is posted, so P&L postings in it are refused; post in the next year or ask an admin to reopen the closing. |
| `managed_source_entry` | `journal_entry_reverse` only reverses manual entries. Use the source workflow named in the hint: `sales_invoice_credit`, `purchase_invoice_reverse`, `payment_undo`, or the year-end page for depreciation and closings. |
| `controlled_reopen_required` | Filed VAT returns and sealed years cannot be unlocked generically; an admin reopens them in the web app with a reason. |
| `closing_required` / `dormant_attestation_required` | Post `yearend_post_closing` before `yearend_lock_year`; a year with nothing to close needs `dormant_attestation`. |
| `unbalanced_entry` | Ensure debit and credit cents are equal and positive. |
| `eu_vat_number_required` | Select a customer with a valid EU VAT number. |
| `vat_deadline_via_return` | File through `vat_period_mark_filed` after actual MyTax submission. |
