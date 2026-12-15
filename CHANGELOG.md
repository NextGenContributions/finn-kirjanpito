# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.1.0] - 2026-12-15

### Changed
- Adversarial review fixes: overflow guards on invoice and journal totals, spreadsheet-safe CSV exports, EU B2B customer VAT-number validation, VAT filing state tied to the VAT return, Finnish reverse-charge citation (AVL 9 §) and Finnish statutory print labels.

## [1.0.1] - 2026-12-15

### Changed
- Dependency and security updates

## [1.0.0] - 2026-12-15

### Added
- **First-run setup wizard** (`/setup`): creates the initial admin user (12+ char password, bcrypt), configures the Finnish Osakeyhtiö (name, Business ID, VAT registration, VAT period, financial year start month, bank account), and seeds the Finnish small-company chart of accounts.
- **Dashboard & onboarding checklist** (`/`): live cash at bank, YTD revenue/expenses/profit, next VAT due amount/date, guided onboarding checklist, Next Deadlines with countdown/overdue indicators, Needs Attention alerts (overdue invoices, missing receipts, unreconciled bank rows, unfiled VAT periods, audit and micro-company thresholds).
- **Double-entry immutable ledger** (`/journal`, `/accounts`): sequential journal numbering, balanced postings enforced in Go and SQLite triggers (`BEFORE UPDATE`/`DELETE`), reversal entries (`reverses`), period locks, audit log, and plain-language entry explanations.
- **Sales invoicing & contacts** (`/sales`, `/contacts`): customer/supplier directory, draft editing, server-side gap-free `YYYY-NNNN` numbering on finalisation, 25.5% / 13.5% / 10% / 0% EU reverse-charge / 0% exempt VAT rates, printable statutory Finnish invoice view, payment recording, credit notes, and CSV export.
- **Purchase invoices & receipt storage** (`/purchases`, `/vouchers/{id}`): domestic and foreign reverse-charge (4-leg self-assessment) purchases, MIME-sniffed PDF/JPG/PNG receipt uploads up to 10 MB stored outside `/static/` and served only to authenticated users, missing-receipt warnings, payments, and reversals.
- **Bank CSV import & reconciliation** (`/bank`): UTF-8 BOM and `,`/`;` dialect detection, European decimal parsing, preview with statement closing balance comparison, one-click invoice matching, manual account entry creation, and ignore support.
- **VAT return calculator & MyTax guide** (`/vat`): monthly, quarterly, and annual VAT period summaries with 2026 rates, reverse-charge output/deductible breakout, nil-return support, ledger reconciliation check on accounts `2960`/`1918`, period locking on "Mark as filed", CSV export, and MyTax filing box guide.
- **PMA financial statements & reports** (`/reports`): Trial Balance with drill-down to journal entries, PMA small-company Income Statement (*Tuloslaskelma*) and Balance Sheet (*Tase*) with Finnish primary headings and English help text, 12-month P&L table, and CSV exports.
- **Year-end closing workflow** (`/year-end/{year}`): 8-step guided checklist, fixed asset register with idempotent straight-line depreciation, P&L closing entry to `2090`/`2080`, PMA notes editor, full financial-year period locking, and printable statements pack with Form 6B and PRH filing dates.
- **Compliance deadline calendar** (`/deadlines`): deterministic Finnish VAT, Form 6B, PRH financial statements, and EU sales list deadlines shifted for weekends and Finnish public holidays.
- **Bilingual EN/FI Help Centre & Glossary** (`/help`, `/glossary`): 9 embedded bilingual guides covering Finnish Oy bookkeeping, double-entry, VAT, reverse charge, receipts/retention, invoicing rules, year-end, deadlines/penalties, and founder startup guidance, plus `?` contextual help links and Finnish↔English accounting glossary.
- **Operations, backups & retention** (`/settings`): company settings, second founder user management, password change, period-lock management, audit log viewer, KPL 2:10 retention schedule (6-year vouchers / 10-year statements), daily automatic SQLite `VACUUM INTO` backups (14 retained), on-demand zip backup download, `reset-password` and `healthcheck` CLI subcommands, and distroless multi-arch Docker image.
