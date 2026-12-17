# Year Archive and Verification

**Year End → Year archive** saves a self-contained ZIP of one financial year that you can read and verify without this app. Keep it on storage separate from the app, with its checksum.

## What the archive contains

- Journal, general ledger and trial balance, including reversals, the opening entry and the closing entry
- Chart of accounts with roles and VAT defaults, and the contacts on the year's documents
- Sales invoices and credit notes with their frozen issued copies (JSON data and the issued HTML)
- Purchases with their document links, and the **original attachment files** themselves
- VAT returns with every revision, corrections, settlements and submission evidence; EU sales lists with evidence
- Statement versions, notes, adoption and filing records, income tax workpapers
- Bank statements (the original files) and bank transactions
- The audit trail of the archived records

Assistant conversations and records of other years are not included.

## Verifying

Every file is listed with its SHA-256 in `SHA256SUMS` and in `manifest.json`, together with record counts. The **archive checksum** is the SHA-256 of `SHA256SUMS`. The same books always give the same checksum; only the creation time in the manifest (`generated_at`) changes.

Without the app: extract the ZIP and run `sha256sum -c SHA256SUMS` (macOS: `shasum -a 256 -c SHA256SUMS`). Every line must say OK. Then check that `sha256sum SHA256SUMS` equals the archive checksum shown in the archive list and audit log. Only that last comparison proves nobody rewrote the files and their hashes together.

With the app: **Verify** checks a stored archive, and **Verify file** checks a downloaded or restored copy. On the server, `finn-kirjanpito archive-verify FILE.zip` does the same. Missing, changed or extra files and count mismatches are reported by name. `README.txt` inside the archive describes every file.

## Versions and deletion

An archive is a snapshot. Create a new one after changing the books and keep earlier versions. If an original was missing or changed when the archive was made, it is listed as a warning; restore it from a backup and archive again.

Only an administrator can delete an archive file, and a reason is required. The record, checksum, who and why stay in the list and the audit log.

## How long to keep it (KPL 2:10)

Vouchers (receipts, invoices, bank statements, correspondence about a transaction) must be kept **6 years** from the end of the financial year in which the accounting period ended. Financial statements, the annual report, ledgers, the chart of accounts and the list of ledgers must be kept **10 years** from the end of the financial year. Each archive page shows both dates for its year.

## Sources

- [Accounting Act 1336/1997, Chapter 2 § 10 (Finlex, Finnish)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Finrepo — How long accounting records should be retained](https://finrepo.fi/en/accounting-11-how-long-accounting-records-should-be-retained-for)
