# Year archive (format v1)

**Year End → Year archive** (`/year-end/{year}/archives`) creates a
self-contained ZIP of one financial year, stores it under
`DATA_DIR/archives/<year>/` and records it in `year_archives` (migration
`0028_year_archives.sql`) with its size, ZIP SHA-256, archive checksum, record
counts, creator and time. Any signed-in user can create, download (authenticated
route, re-hashed before sending) and verify archives. Only an administrator can
delete an archive file, with a reason. Deletion removes the ZIP and keeps the row
with `deleted_at`, `deleted_by` and `delete_reason`. It also writes a
`year_archive_deleted` audit entry. Triggers forbid deleting or editing rows.

The archive covers what the books contain for the financial year
(`fy_start_month`, including non-calendar years). It excludes assistant
conversations, assistant uploads, API tokens, and records of other years.

## Members

| Path | Contents |
|---|---|
| `README.txt` | Plain-text guide: contents, offline verification, reproducibility, retention (KPL 2:10) with this year's dates |
| `company.json` | Company identifiers, VAT settings and financial-year bounds |
| `contacts.csv` | Contacts on this year's sales invoices, credit notes and purchases |
| `ledger/*.csv` | The [complete books export](books-export.md) CSVs for the year, plus `journal_entries.csv` (role `entry`, `reversal`, `opening`, `closing`), `year_closings.csv` and `opening_balances.csv` (+ `opening_balances/<id>.json` payloads) |
| `sales/` | Issued invoices and lines, credit notes and lines, deliveries, `issued_documents.csv` and the frozen copies `issued/<doc_type>-<id>.json` (stored snapshot bytes) and `.html` (stored issued document bytes) |
| `purchases/` | Purchase invoices and lines, `documents.csv` (evidence links, verification, removal) |
| `attachments/` | `attachments.csv` (every linked original: journal entry, purchase, VAT and EU evidence, statutory filing evidence; SHA-256 and status) and `files/<id>-<name>`: the original bytes |
| `vat/` | `returns.csv` + `returns/<snapshot_id>.json` (boxes, events, reconciliation) for every revision; `submissions.csv`, `corrections.csv`, `settlements.csv`; `eu_sales_list.csv` + `eu_sales_list/<revision_id>.json`, `eu_sales_list_evidence.csv` |
| `year_end/` | `statement_versions.csv` + `statements/v<N>.json` (the sealed `pack_json`), `seals.csv`, `adoptions.csv`, `filings.csv`, `notes.csv`, `attestations.csv` |
| `tax/` | `income_tax_postings.csv` + `income_tax/<id>.json` workpapers |
| `bank/` | `statements.csv` (imports overlapping the year, including deleted batches), `transactions.csv`, `files/<id>-<name>` original statement files |
| `audit/` | `audit_log.csv` (entries about archived records, without token and conversation identifiers) and `users.csv` |
| `SHA256SUMS` | `sha256sum`-compatible list of every member above |
| `manifest.json` | See below |

CSV conventions are those of the books export: UTF-8, RFC 4180, CRLF, header
row, integer cents, one extra leading apostrophe on formula-like free text.

VAT periods are selected by `period_start` and EU sales lists by month within
the year. Bank statements are selected by period overlap or by a transaction
dated in the year. Vouchers are selected by any link from an archived record.

## Manifest and checksum

`manifest.json` has `format` (`finn-kirjanpito-year-archive`),
`format_version`, `generated_at`, `volatile_fields` (`["generated_at"]`),
`money_unit`, `company`, `financial_year`, `retention`, `files` (path, sha256,
size, and `rows` for CSVs), `counts` (`count` plus the CSV `file` or folder
`dir` that holds the records), `warnings`, `checksum_algorithm` and
`archive_checksum`.

`archive_checksum` is the SHA-256 of the exact `SHA256SUMS` bytes. Members are
sorted by path, followed by `SHA256SUMS` and `manifest.json`. ZIP timestamps are
fixed to the financial-year end. The same books yield the same members, order
and checksum. Only `generated_at` and the ZIP container bytes differ. The
checksum is also stored in `year_archives` and the creation audit entry, so a
copy can be compared with an independent record.

Originals are re-hashed before inclusion and again while being written. A
missing or changed original is listed with status `missing_or_changed` and a
manifest warning instead of being copied. A change during writing aborts the
archive.

## Verification

`finn-kirjanpito archive-verify [-checksum HEX] [-json] FILE.zip` (offline, no
database) and the **Verify** / **Verify file** web actions report:

`missing`, `modified` (hash or size), `unexpected` and `duplicate` members,
`count_mismatch` (CSV rows vs manifest, counts vs files or folders),
`sums_mismatch`, `checksum_mismatch`, `manifest_invalid`,
`unsupported_version`, and for stored archives `stored_checksum_mismatch` and
`stored_file_changed`. The exit code is 0 when clean, 1 with problems and 2 on
usage errors.

Verifiers accept every format version up to their own, so an older archive
stays verifiable after upgrades. A newer version is reported instead of being
partly checked. Without the app, use `sha256sum -c SHA256SUMS` and compare
`sha256sum SHA256SUMS` with the recorded checksum (see `README.txt`).

## Limitations

- Archives are snapshots, not live records. Create a new version after changes.
- `DATA_DIR/archives` is not part of the Settings → Backup ZIP. Download
  archives and keep them off-host, or include the folder in your own backups.
- Creation and download run inside the web request. Very large years are
  limited by the server's 30-second write timeout. Uploads for verification are
  limited to 1 GB.
- There is no signature or timestamping service: integrity relies on keeping
  the archive checksum somewhere independent of the archive.
