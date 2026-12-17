# Complete books export (format v1)

In **Reports → Export complete books**, choose a financial year by its starting
year or enter both dates. Dates include both endpoints. A financial year uses
the company's configured starting month. The equivalent authenticated MCP read
tool is `reports_books_export`: pass `{"fy_year":2026}` or
`{"from_date":"2026-04-01","to_date":"2027-03-31"}`. The optional `format`
is `zip`. Decode the tool's `content_base64` using standard base64 and save
it as `filename`. For large books, prefer the web download, which stages the ZIP
on disk instead of returning it inline.

The ZIP is for offline reconciliation, archiving, retention and handoff to an
accountant. It is a consistent snapshot of the posted books at generation time,
not a signed or immutable record, a statutory filing, or a full backup. Keep
actual receipts, invoices and other originals separately and verify them against
the attachment index; the ZIP contains references and stored hashes, not the
originals or a fresh verification of their bytes. Store the ZIP securely and
keep earlier copies rather than replacing them when exporting again.
For a self-contained copy of a financial year that includes the original
attachments and bank statement files, use the [year archive](year-archive.md).

| Member | Contents |
|---|---|
| `journal.csv` | Every posting, ordered by booking date, voucher ID, then posting ID. Includes reversal links, bilingual account names, recorded VAT classification and links to tax events and attachments. `voucher_id` equals `entry_id`: the journal has one global series, `journal`. The semicolon-separated ID lists are in ascending ID order. |
| `general_ledger.csv` | One block per account, ordered by account code. An opening row precedes postings in journal order, and a closing row follows them. The posting IDs join to the journal. |
| `trial_balance.csv` | One row per ledger account with opening balance, period debit/credit totals and closing balance. The export independently compares each running ledger closing and period movement with the database trial balance. |
| `chart_of_accounts.csv` | Full chart at export time, including unused and archived accounts, account type, PMA group and bank, system and VAT flags. |
| `voucher_index.csv` | One row per attachment, or one row with empty attachment fields for a voucher without files. Includes any recorded external support reference, source document number and frozen issued-document hash where available. `attachment_id` is the application's file-voucher ID. |
| `vat_events.csv` | Signed tax facts linked by entry and event ID, including tax dates, basis-point rates and adjustment links. Manual events use the posting ID as `line_id`; on managed invoices it identifies the source line, not a ledger posting. An empty classification or event list means none was recorded, not necessarily zero-rated or exempt. |
| `income_tax_workpapers.csv` | Every recorded income tax workpaper (including reversed ones) of the financial years overlapping the period: its steps, adjustments with base, effect and legal source, loss uses and tax entry lines, with the record, entry, reversal and digest IDs. It never indicates a 6B filing. |
| `manifest.json` | Format version, company name/Business ID/VAT number, period, UTC `generated_at`, monetary unit and each CSV's SHA-256 and data row count (excluding the header). Hash the exact uncompressed CSV bytes; the manifest does not hash itself. |

The CSVs use UTF-8, comma separators, a header, RFC 4180 quoting and CRLF line
endings. Amounts in `*_cents` columns are signed base-10 integer euro cents.
Balances follow the existing trial balance convention: debit minus credit for
assets and expenses, credit minus debit otherwise. Opening balances include
all posted history strictly before the first date; closing balances include
the last date. No implicit year-end transfers are applied. Accounts with prior
activity are retained even if the selected period has no movement. Thus an
empty period has zero journal, voucher and tax-event rows but still contains the
chart and any carry-forward ledger/trial balance rows.

For spreadsheet safety, free-text values that start with an apostrophe or look
like formulas receive a leading apostrophe. When importing into software,
remove exactly one leading apostrophe from escaped free-text values. Embedded
line endings are normalized to CRLF.
