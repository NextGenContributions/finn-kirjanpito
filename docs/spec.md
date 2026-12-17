# Product & engineering spec — finn-kirjanpito v1.0.0

This is the build spec for the first release. It is written for the implementing agent.
Read `docs/research/01`–`06` first: they contain the legal facts the numbers depend on.

## 1. What we are building

A self-hosted, bilingual (English / Finnish) bookkeeping web app for a **two-person Finnish
Osakeyhtiö**. The founders are not accountants. The product's job is to make the legally
required bookkeeping (double-entry ledger, VAT, year-end statements, deadlines) easy enough
to do without an accounting firm, and to *teach* while doing it.

Non-goals for v1.0.0: payroll, e-invoicing (Finvoice/Peppol), bank API integrations, iXBRL
filing, multi-company, invoicing PDF e-mail delivery, mobile apps.

## 2. Hard constraints

- **Go** (stdlib-first), **SQLite** via `modernc.org/sqlite` (pure Go, no CGO — keep the
  binary static and the build simple). Only other dependency allowed: `golang.org/x/crypto`
  for bcrypt. Nothing else without a written reason in the PR/commit.
- Single binary, everything embedded with `embed.FS` (templates, CSS, JS, migrations,
  help articles). `go build -o finn-kirjanpito ./cmd/finn-kirjanpito` must produce a binary
  that runs with only `DATA_DIR` set.
- Server-rendered HTML (`html/template`), plain CSS, minimal vanilla JS. No npm, no build step,
  no frontend framework. Must work without JS for reading; usability with JS on.
- Works at 360 px width and on desktop. Accessible: labels, focus styles, contrast.
- All user-visible strings bilingual EN/FI. Language toggle in the header; default `fi` if
  `Accept-Language` starts with `fi`, else `en`. Persist in cookie `lang`. **No hard-coded
  English strings inside templates** — every string comes from the i18n catalogue. A test must
  fail if a translation key is missing from either language.
- Money in integer cents (int64). Never float. Dates as `YYYY-MM-DD` strings in SQLite, parsed
  as `time.Time`. Store timestamps in UTC.
- Finnish is the language of the statutory output (income statement, balance sheet, notes,
  invoice); the English view is a translation shown side by side or toggled.

## 3. Repository layout (suggested; adjust only with reason)

```
cmd/finn-kirjanpito/main.go
internal/config/        env: DATA_DIR, PORT (default 8080), BASE_URL, COOKIE_SECURE
internal/db/            open sqlite, WAL, migrate from embedded migrations
internal/db/migrations/ 0001_init.sql, 0002_seed_accounts.sql, ...
internal/auth/          users, sessions (signed cookie), bcrypt, CSRF
internal/ledger/        accounts, journal entries, postings, reversal, period lock, audit log
internal/invoicing/     sales invoices, purchase invoices, payments, numbering
internal/bank/          CSV import, reconciliation
internal/vat/           VAT computation, VAT return report, VAT periods
internal/tax/           rate table with "as of" dates (2026 values), deadline calculator
internal/reports/       trial balance, income statement (PMA), balance sheet, year end
internal/files/         attachment storage under DATA_DIR/files, sha256
internal/i18n/          en/fi catalogues + T()
internal/web/           handlers, middleware, templates/, static/, help/
scripts/bump-version.sh
Dockerfile  docker-compose.yml  Makefile  .github/workflows/
docs/ (research, architecture, runbook, spec)
```

## 4. Data model (minimum)

`users(id, email, name, password_hash, role, created_at)`
`company(id=1, name, business_id, vat_number, vat_registered, vat_period, fy_start_month,
address, email, iban, created_at, onboarded_at)` — single company per install.

`accounts(id, code UNIQUE, name_fi, name_en, type, is_vat_account, is_bank, is_system, archived)`
type ∈ asset | liability | equity | income | expense.

`journal_entries(id, number, date, description, memo, source_type, source_id, created_by,
created_at, reversed_by, reverses, locked, period)` — `period` = `YYYY-MM`.
`postings(id, entry_id, account_id, debit_cents, credit_cents, description)` — one side must be
0; entry must balance; enforce in code and with a check that sum(debit)=sum(credit) per entry.
**No UPDATE/DELETE on postings or posted entries.** Corrections = new entry with `reverses`
set, and an explicit reversal handler.

`vouchers(id, journal_entry_id, filename, mime, sha256, size, path, uploaded_by, uploaded_at)`
`audit_log(id, at, user_id, action, entity, entity_id, detail)`

`contacts(id, type customer|supplier, name, business_id, vat_number, email, address, iban)`

`sales_invoices(id, number UNIQUE, contact_id, date, due_date, status draft|sent|paid|credited,
notes, vat_treatment, total_net_cents, total_vat_cents, total_gross_cents, journal_entry_id,
created_at)` and `sales_invoice_lines(id, invoice_id, description, qty_milli, unit_price_cents,
vat_rate_bp, net_cents, vat_cents, gross_cents)`. Migration 0013 adds `vat_date`, `vat_scenario`,
`price_basis` and per-line `vat_code` / `exempt_grounds`; purchase lines add `deductible_pct_bp`,
`deductible_vat_cents` and `nonrecoverable_vat_cents`. Posting writes signed `tax_events`
(output / input / reverse_output / reverse_input) that the VAT return reads by tax date.
Credits and reversals negate the original cents at the original rates on the adjustment
date. No history is backfilled: invoices without events retain their original status-based
calculation. Review and resave older drafts before issuing them. Rate history starts on
2013-01-01; the user selects the applicable product family.
Migration 0015 adds `supply_date`, `issued_at` and `credit_status none|partial|full` to sales
invoices; the append-only `issued_documents(doc_type, doc_id, number, snapshot_json,
snapshot_sha256, render_version, wording_version, content, content_sha256, frozen_at)`;
`sales_credit_notes(number UNIQUE, invoice_id, date, vat_date, purpose commercial|error_correction,
scope full|partial, reason, totals, journal_entry_id, legacy_reversal)` with
`sales_credit_note_lines` (negative amounts at the original line's rate and code, bounded by a
trigger to what remains of the line); and append-only `document_deliveries`. Issued invoices,
their lines and credit notes are immutable. Existing invoices get no invented snapshots.
Invoice number: `YYYY-NNNN`, allocated server-side at finalisation; gap-free; never reused.
Credit note number: `YYYY-CNNNN` (year of the credit note date), its own gap-free sequence.

`purchase_invoices(id, supplier_name, contact_id, invoice_ref, date, due_date, vat_treatment
domestic|reverse_charge|eu_b2b|exempt (coarse; the typed scenario is in vat_scenario), status unpaid|paid, total_net_cents, total_vat_cents,
total_gross_cents, journal_entry_id, created_at)` + lines + attachment.

`payments(id, kind sales|purchase, invoice_id, date, amount_cents, bank_txn_id, journal_entry_id)`

`bank_transactions(id, date, amount_cents, description, reference, matched_type, matched_id,
journal_entry_id, imported_at)` — CSV columns accepted: `date,amount,description[,reference]`,
comma or semicolon delimiter, amounts with `,` or `.` decimal, negative = outgoing.

`assets(id, name, acquired_date, cost_cents, useful_life_years, salvage_cents, account_id,
depreciation_account_id, disposed_date)` — straight-line planned depreciation for year end.

`period_lock_reasons(period, reason vat_filing|year_close|manual, ref, note, locked_*, released_*,
release_reason)` — independent, append-only lock reasons per month; releasing one never releases
another. A year seal or manual lock refuses every posting; a filed VAT return refuses only
VAT-affecting postings (VAT accounts, tax events, invoice sources), so VAT-neutral year-end
adjustments still post until the year is sealed. A posted closing (`year_closings` with its FY
bounds) refuses result-affecting postings in its year. `fiscal_year_seals(year, start/end,
closing_entry_id | dormant_attestation, sealed_*, reopened_*, reopen_reason)` records seals.
The generic admin unlock releases only manual locks (with a reason); filed VAT returns and sealed
years are reopened only by their admin-and-reason workflow on the VAT return or year-end page.

`deadlines(id, kind, period, due_date, status open|done, done_at)` — generated deterministically.

`filing_status` is derived from the done VAT deadline, its filed/reopened audit rows and the
active `vat_filing` reasons.

## 5. Core flows (all must work end to end in the browser)

### 5.1 First run
If no users exist → `/setup`: create admin user (email, name, password ≥ 12 chars, confirm) →
company wizard (name, business ID, VAT number, "registered for VAT?" checkbox, VAT period
monthly/quarterly/annual with the turnover rule explained, financial year start month, bank
account name). Then seed the chart of accounts (`docs/research/05`), VAT accounts, bank account
1910, and the onboarding checklist. Redirect to `/` (dashboard).

### 5.2 Dashboard
Shows: onboarding checklist with progress (create company ✓, add first customer, send first
invoice, record first purchase, upload a receipt, file first VAT return...); cards: cash at
bank, revenue YTD, expenses YTD, profit YTD, VAT due (next deadline + amount); "Next deadlines"
list with countdown and red overdue state; "Needs attention" list (invoices unpaid past due,
purchases missing receipts, unreconciled bank rows, periods with no VAT return marked filed,
approaching audit limits 100k/200k/3 staff, micro limits). Each item links to the action.

### 5.3 Sales invoice
Create (contact or free-text name, date, due date, lines: description, qty, unit price, VAT
rate select filtered by the tax point; per-line VAT code; net or VAT-inclusive prices). Live totals. Save as
draft → "Issue" validates the legally required seller/buyer/date/VAT fields (a missing or
malformed field blocks issue with a field-specific error and consumes no number), assigns the
number, posts ledger entry (debit 1700 receivable, credit 4000 revenue, credit 2960 VAT),
freezes the issued snapshot and rendered copy with its hash, and creates an audit log row.
Printable invoice page (print CSS) renders only from the frozen copy, with all legally required
fields and the scenario's VAT wording; the archived copy is downloadable. Deliveries (email,
post, e-invoice, …) are recorded separately; issued ≠ delivered. "Mark paid" → posts bank
receipt entry (debit 1910, credit 1700) for the outstanding amount and creates a payment.
"Credit note" → a separately numbered linked credit document (full, or partial by quantity or
amount per line; never beyond what remains; duplicate submissions refused) at the original
rates with its own date and tax point. The original becomes partially credited / credited.
A commercial credit is reported in its own (open) period even when the original's period is
filed; an error correction of a filed period is refused and points to a replacement return.

### 5.4 Purchase invoice / expense
Enter supplier, invoice dates, reference and optional tax point. Use net or gross prices.
Domestic lines preserve supplier VAT even without a deduction. Exempt lines require
`exempt_grounds`; out-of-scope lines are separate. EU goods, EU services and non-EU
services use separate reverse-charge codes: credit 2800 net and 2960 assessed VAT,
debit 1918 only for the deductible share and add the remainder to cost. Reverse charge
outside VAT liability is refused for accountant review. The web form sets a common
deductible percentage; tools also support per-line overrides. Upload receipt (PDF/JPG/PNG ≤ 10 MB, stored under
DATA_DIR/files/<yyyy>/<sha256>.<ext>, served through an authenticated handler — never a public
static path). Missing receipt → row flagged amber in lists and dashboard. "Mark paid" posts
bank payment entry.

Purchases → Import invoice (P1.10) reads the text layer of an uploaded PDF locally and
deterministically (no OCR, no network, no model) and stages it on a purchase draft with proposed
supplier, business ID, invoice number, invoice and due dates, currency, net/VAT/gross totals,
VAT rate, IBAN and reference, each with confidence, source snippet and page/line location
(`purchase_imports`, `purchase_import_fields`, `purchase_import_edits`, migration
`0029_purchase_import.sql`). Scanned, encrypted or unreadable files propose nothing and say so.
Totals that do not reconcile are flagged, never corrected. The review screen requires
low-confidence proposals to be confirmed or corrected and supplier, invoice date, gross and EUR
currency to be filled; each change is recorded with its source (extracted, manual, AI-assisted).
Possible duplicates (same supplier and invoice number, same supplier/date/gross, or same invoice
number and gross) need a reason; re-uploading the same file is refused. Posting stays the P0.5
evidence workflow and must match the reviewed supplier, invoice number, dates and gross. MCP:
`purchase_import_extract`, `purchase_import_commit` (draft only).

### 5.5 Journal (manual + list)
List entries by date desc with filters (period, account, text). Entry detail shows postings,
source, attachments, and a plain-language explanation ("Debit 1910 Bank, credit 4000 Sales —
this records..."). Manual entry form: date, description, ≥ 2 lines choosing account + debit or
credit; client-side live balance; server refuses unbalanced; attaching a voucher optional but
warned. "Reverse" button on an unlocked manual entry creates the mirror entry linked to it, once.
Entries from sales/purchase invoices, payments, bank rows, depreciation and closings refuse the
generic reversal and point to their own workflow (credit note, purchase reversal, payment undo,
depreciation reversal, closing reopen) so status rows stay consistent.
Classify VAT-account lines on entry or in the journal detail (tool: `journal_vat_classify`).
Unclassified lines are shown on the return and block marking it filed. Payment, refund or
transfer lines marked `settlement` do not create tax events.

### 5.6 Bank import & reconciliation
Upload CSV → preview → import → list unmatched rows. For each row suggest matches: invoices of
the same amount in the direction of the money, or postings. One click "Match to invoice" (posts
or links payment), or "Create entry" choosing an account (e.g. expense, owner contribution
2080/ equity, tax payment). Reconciled rows disappear from the attention list. Bank balance
shown = 1910 balance; statement closing balance entered per import is compared and a mismatch
is shown.

### 5.7 VAT return
`/vat` lists periods per configured VAT period (monthly / quarterly / annual) for the current
and previous calendar year. Each period shows: sales net by rate, output VAT, purchases net
(domestic + reverse charge separately), input VAT, reverse-charge purchases, VAT payable or
refundable. Due date per the rules (12th of the 2nd month after the period, weekend/holiday
moves to next business day; annual = end of Feb). "Mark as filed" locks the period. A nil
period says "No activity — still file a nil return" and can also be marked filed. Export CSV
per period, and a "filing guide" box listing the MyTax boxes (sales 25.5 %, 13.5 %, 10 %,
0 %; reverse-charge; VAT deductible).

### 5.8 Reports
Trial balance (accounts with debit/credit totals and balance; clicking an amount drills to
entries). Income statement in the PMA small-company layout (Finnish headings with English
help text). Balance sheet in the PMA layout. Monthly P&L table for the year. All exportable to
CSV and printable.

### 5.9 Year end
`/year-end/:year` with a checklist in order: (1) every purchase has a receipt, (2) bank
reconciled, (3) VAT filed for all periods, (4) accrual entries if any, (5) depreciation — list
assets and post straight-line entries (create the asset register here), (6) closing entry —
zero P&L to 2080/2090 with retained earnings carried from the prior year, (7) preview the
statements + notes, (8) "seal the year" — requires the posted closing (repeating the close is a
no-op) or, for a year with nothing to close, a dormant-year attestation. After the seal, all 12
months refuse postings. Admins can reopen the seal or the closing separately, with a reason.
A printable/PDF-via-print statements pack page with the notes list from `docs/research/05`,
the mandatory sentence "This is general information, not tax advice", and a "what happens
next" box: 6B + statements to Vero by <date> (4 months after FY end), PRH by <date>
(8 months after FY end, free, via ytj.fi online service; iXBRL voluntary for small
companies).

### 5.10 Deadlines
Generated for the installed company: all VAT periods from registration/current FY, corporate
tax return date, PRH financial statement date, EU sales list reminder if any EU B2B sales.
Calendar view grouped by month + list with status. Overdue items red everywhere.

### 5.11 Help centre & in-app guidance
`/help` index of articles stored as embedded markdown (files under `internal/web/help/{en,fi}/`):
- getting-started (what the law requires of an Oy, first 30 days)
- double-entry-in-plain-words (debit/credit, T-account, why an entry has two sides)
- vat-basics (rates 25.5/13.5/10/0, registration threshold 20 000 €, periods, deadlines)
- reverse-charge (foreign SaaS, how to record it, what the VAT return shows)
- receipts-and-retention (what a voucher is, 6 years / 10 years, what to photograph)
- invoicing-rules (mandatory invoice fields, numbering)
- year-end (statements, 6B in 4 months, PRH in 8 months, audit limits)
- deadlines-and-penalties (the table from research 04: €3/day...)
- start-here-for-founders (banks, YEL/TyEL, prepayments; when to call an accountant)
Each page has a "Sources" section linking to the law/authority pages from research 06.
In-app: every form has a short "Why we ask" help text; glossary page Finnish↔English
(liikevaihto = net turnover, tosite = voucher, ...). Help links (`?` icon) next to VAT rate,
reverse charge, closing entry.

## 6. Security & operations

- Sessions: random 32-byte token in an HttpOnly, SameSite=Lax cookie; store hash in DB;
  expire after 30 days idle. `Secure` when `COOKIE_SECURE=true`. Login rate limit (5 attempts
  per 15 min per IP+email). Passwords bcrypt cost 12; min 12 chars. CSRF token on every
  mutating form (per-session, constant-time compare).
- Middleware: security headers (CSP `default-src 'self'`; no inline scripts — use a single
  local JS file; X-Content-Type-Options, Referrer-Policy, X-Frame-Options DENY), request log,
  recover panic.
- No secrets in the repo. `.env.example` only.
- Backup: `GET /settings/backup` (admin) → consistent SQLite copy (`.backup` or savepoint copy)
  + zip of files; also a daily automatic copy to `DATA_DIR/backups/` keeping 14, plus
  `GET /healthz` returning `ok` and DB status. Document restore in the runbook.
- Graceful shutdown on SIGINT/SIGTERM. Logs to stdout (log/slog), no PII in access logs
  beyond method/path/status.
- Docker: multi-stage build (`golang:1.27` builder → `gcr.io/distroless/static-debian12:nonroot`
  or `scratch` with CA certs if needed), non-root user, `/data` volume, `EXPOSE 8080`,
  `HEALTHCHECK` against `/healthz`, `-ldflags "-s -w -X main.version=$(VERSION)"`.
  `docker-compose.yml` with volume and env. Multi-arch (amd64 + arm64) via buildx in CI.
- Retention: `/settings/retention` lists financial years with "vouchers may be deleted after
  <year+6>" and "statements after <year+10>" computed per KPL 2:10.

## 7. Quality bar

- `go test ./...` green; unit tests for: VAT computation and rounding (incl. reverse charge),
  invoice numbering, journal imbalance refusal, account posting rules, deadline calculation
  (weekend/holiday move, quarterly/annual, 4-month and 8-month rules), reversal integrity,
  period lock, i18n key completeness, money parsing/formatting.
- At least one end-to-end HTTP test (`httptest`) covering: setup → add customer → create and
  finalise invoice → ledger entry exists and balances → VAT report shows the VAT → mark paid.
- `golangci-lint run` clean with the repo `.golangci.yml` (enable staticcheck, govet, errcheck,
  ineffassign, revive subset — keep it tractable).
- `make test`, `make lint`, `make build`, `make run`, `make docker`.
- README: what it is, screenshots/feature list, quick start (docker run), first-run walkthrough,
  self-hosting notes, backups, versioning/releases, disclaimer. `docs/runbook.md`: deploy,
  update (`docker compose pull`), backup/restore, reset admin password (CLI subcommand
  `reset-password`), troubleshooting.
- `docs/architecture.md`: short, with a mermaid diagram of modules and the posting flow,
  plus an ADR list (`docs/adr/0001-go-sqlite-ssr.md` etc.).

## 8. Versioning & automation

- `VERSION` file at repo root, plain semver `1.0.0` (no `v`). `main.version` injected at build
  time; shown in the footer.
- `scripts/bump-version.sh patch|minor|major` — reads VERSION, bumps, writes it, inserts a
  CHANGELOG.md section (`## [x.y.z] - YYYY-MM-DD` with a line "Dependency and security
  updates"), commits `chore(release): vX.Y.Z`, creates annotated tag `vX.Y.Z`.
- `.github/workflows/ci.yml`: on push/PR — go vet, golangci-lint, `go test -race ./...`,
  build, docker build (no push).
- `.github/workflows/release.yml`: on tag `v*` — build & push multi-arch image to
  `ghcr.io/nextgencontributions/finn-kirjanpito` with tags `latest`, `vX.Y.Z`, `X.Y`;
  create a GitHub Release with the CHANGELOG section.
- `.github/workflows/weekly-bump.yml`: schedule `cron: '0 4 * * 1'` + `workflow_dispatch`
  with input `bump` (patch default / minor). Runs tests (dependency updates via
  `go get -u ./... && go mod tidy`), bump script, pushes commit+tag, and **builds/pushes the
  image in the same workflow** (do not rely on GITHUB_TOKEN tag push triggering another
  workflow — it won't). Permissions: `contents: write`, `packages: write`.
- Initial release: tag `v1.0.0` on the first commit that passes CI, pushed by us.

## 9. Delivery order for the implementing agent

1. Scaffold: go.mod, config, db+migrations, i18n, templates, auth, setup, layout/CSS.
2. Ledger + chart of accounts + sales invoices + purchases + VAT report.
3. Bank import, reports, year end, deadlines, help centre, settings/backup/retention.
4. Tests, lint, Dockerfile, compose, CI + release workflows, README/runbook/architecture.
Report per round: files touched, `go test ./...` output, `golangci-lint run` output, and any
`denied_actions`.
