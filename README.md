# finn-kirjanpito

Self-hosted, bilingual (**English / Finnish**) double-entry bookkeeping for a **small Finnish Osakeyhtiö (Oy)**—built to guide non-accountant founders through Finnish bookkeeping, VAT, financial statements, and statutory deadlines without hiring a monthly accounting retainer.

> **Disclaimer:** This entire project is **vibe coded** and provided **as is**, with no warranty of any kind, express or implied. It is a bookkeeping tool and general information, **not legal, tax or accounting advice**. You use it at your own risk: you are **solely responsible** for the understanding, completeness, accuracy and legality of your own bookkeeping, VAT returns, financial statements and filings, and for checking them against the current rules on [vero.fi](https://www.vero.fi/en/) and [prh.fi](https://www.prh.fi/en/) (sources are collected in [`docs/research/`](docs/research/06-sources.md)). The authors and contributors are **not liable for any errors, omissions, losses, penalties, interest, damages or other problems** arising from the use of, or reliance on, this software or its documentation. If you are unsure about a treatment, consult a qualified accountant.

---

## Who it is for — and why it exists

Most Finnish accounting tools assume you already speak Finnish accounting (*kirjanpito*, *tilinpäätös*, *ennakonpidätys*) or pay an agency to operate the software for you. For a small Oy with modest transaction volume, a monthly retainer can cost €1,000–€2,000/year before any revenue arrives.

`finn-kirjanpito` takes a different approach: **guiding, not just recording**:

- **Teaches as you work:** Every form explains *why* a field is asked, links (`?`) open concise bilingual guides, and journal entries show plain-language debit/credit explanations.
- **Finnish where the law requires, English where you work:** Statutory outputs (PMA Income Statement, Balance Sheet, invoices) use official Finnish headings with English translations/explanations alongside.
- **Guardrails against common startup mistakes:** Immutable ledger entries (corrections via linked reversals per KPL 2:5), missing-receipt alerts, a dedicated 4-leg foreign reverse-charge purchase flow (for AWS, GitHub, OpenAI, etc.), period locks after filing VAT, and a Finnish holiday-aware deadline calendar.

---

## Features

- **First-run wizard & Finnish chart of accounts** — Sets up the initial admin user, company details, VAT registration/period, and seeds a Finnish small-company chart of accounts.
- **Dashboard & onboarding checklist** — Cash at bank (`1910`), YTD revenue/expenses/profit, next VAT due, step-by-step onboarding progress, **Next Deadlines** countdown (red when overdue), and **Needs Attention** alerts (unpaid past-due invoices, missing receipts, unreconciled bank rows, unfiled VAT periods, audit and micro-company threshold warnings).
- **Double-entry immutable ledger** — Balanced journal entries enforced in Go and SQLite triggers (`BEFORE UPDATE`/`BEFORE DELETE`), sequential numbering, reversal entries (`reverses`), period locks, audit log, and plain-language entry explanations.
- **Sales invoicing & contacts** — Customer/supplier directory, draft editing, gap-free `YYYY-NNNN` numbering allocated server-side at finalisation, Finnish VAT rates resolved by tax point (`24%`→`25.5%` on 1 Sep 2024, `14%`→`13.5%` on 1 Jan 2026, `10%`), typed VAT codes (domestic, zero-rated export, EU goods/services, non-EU services, exempt with grounds, out of scope; unsupported scenarios refused), VAT-inclusive input, printable statutory Finnish invoice view, payment recording, credit notes, and CSV export.
- **Purchase invoices & receipts** — Domestic, EU goods/services and non-EU services reverse-charge purchases with partial or no VAT recovery, PDF/JPG/PNG receipt uploads (≤ 10 MB, MIME-sniffed, SHA-256 addressed on disk, served only to authenticated users), missing-receipt highlighting, payments, and reversals.
- **Bank CSV import & reconciliation** — Previews comma, semicolon or tab CSV with UTF-8/Latin-1 and reusable column mappings per IBAN. Retains the original, flags skipped lines, blocks duplicate files and checks statement balances against ledger account `1910` at cutoff.
- **VAT return calculator & MyTax guide** — Monthly, quarterly, and annual VAT summaries, reverse-charge output & deductible breakout, nil-return support, ledger cross-check against accounts `2960`/`1918`, period locking on "Mark as filed", CSV export, and a MyTax (*OmaVero*) box-by-box guide.
- **PMA financial statements & reports** — Trial Balance with drill-down to journal entries, PMA small-company Income Statement (*Tuloslaskelma*) and Balance Sheet (*Tase*), 12-month P&L table, and CSV exports.
- **8-step Year-End closing** — Pre-close checks, fixed asset register with idempotent straight-line depreciation, P&L closing entry (`2090`/`2080`), PMA notes editor, full-year period lock, and a printable statements pack with Form 6B and PRH filing dates.
- **Compliance deadline calendar** — Deterministic VAT, Form 6B, PRH financial statements, and EU sales list dates shifted for weekends and Finnish public holidays.
- **Built-in Help Centre & Glossary** — 9 bilingual EN/FI articles plus a Finnish↔English accounting glossary.
- **Dark mode** — Light, dark, and system themes, with per-user preference and a pre-paint theme initialization to avoid flashes.
- **Bookkeeping Assistant (v1.2.0)** — Optional, administrator-configured chat with tool-assisted bookkeeping, per-user conversations and memory, attachment handling, explicit confirmation tokens, and in-chat page refresh.
- **Help and documentation search** — Assistant tools search and read the embedded help, glossary, guides, and approved research documents.
- **MCP server and API tokens (v1.2.0)** — Authenticated `/mcp` endpoint for external clients; create scoped, revocable read/write bearer tokens under Settings → API Tokens.
- **Companion agent skill** — Import [`skills/finn-kirjanpito/SKILL.md`](skills/finn-kirjanpito/SKILL.md) into a compatible agent for MCP setup and guarded workflows.
- **Operations, backups & retention** — Daily automatic SQLite `VACUUM INTO` backups (14 kept), admin `.zip` backup download (DB + receipts), KPL 2:10 retention schedule (`+6y` vouchers / `+10y` statements), `reset-password` and `healthcheck` CLI subcommands.
- **Maintenance guide** — [`docs/maintenance-compliance.md`](docs/maintenance-compliance.md) explains how to verify statutory changes, update rates and references, and extend regression tests.
- **Kitsas parity analysis** — [`docs/design/parity-with-kitsas.md`](docs/design/parity-with-kitsas.md) compares this app with Kitsas/Kitupiikki domain by domain, lists the remaining compliance gaps ranked by risk, and gives a prioritised roadmap.

---

## Quick start (Docker Compose)

Three commands to get a local instance running:

```bash
mkdir -p data && sudo chown -R 65532:65532 data
curl -fsSLO https://raw.githubusercontent.com/nextgencontributions/finn-kirjanpito/main/docker-compose.yml
docker compose up -d
```

Then open [http://localhost:8080](http://localhost:8080) (health check: `curl -fsS http://localhost:8080/healthz`).

> **Note:** The container runs as non-root (`uid 65532`) from `gcr.io/distroless/static-debian12:nonroot`. For internet-facing deployments, put it behind HTTPS (e.g. Caddy) and set `COOKIE_SECURE=true` and `BASE_URL=https://...` — see [docs/self-hosting.md](docs/self-hosting.md).

---

## First-run wizard & what you see

1. **Setup (`/setup`)**: On a fresh database, visiting `/` redirects to `/setup`. Create the first admin user (minimum 12-character password) and enter your Oy details: company name, Business ID (*Y-tunnus*), VAT registration toggle, VAT number, VAT period (monthly, quarterly if turnover ≤ €100,000, or annual if ≤ €30,000), financial year start month, bank name, IBAN, email, and address.
2. **Dashboard (`/`)**: After setup, you land on the dashboard showing five KPI cards (Cash at bank, Revenue YTD, Expenses YTD, Profit YTD, Next VAT due), your **Onboarding checklist**, **Next deadlines**, **Needs attention** alerts, and quick links to founder guides.
3. **Day-to-day flow**:
   - Create contacts under **Contacts**, send invoices under **Sales** (save draft → **Finalise** to assign `YYYY-NNNN` → **Print** → **Mark paid**).
   - Record expenses and foreign SaaS subscriptions under **Purchases**, attaching a PDF/JPG/PNG receipt on creation.
   - In online banking, export the account's statement period as EUR CSV. Under **Bank**, enter the statement's IBAN, start/end dates and opening/closing balances. Review the mapping and any skipped lines before confirming. TITO and camt.053 XML are not yet supported.
   - Review **VAT** after each period, file in **OmaVero**, then click **Mark as filed** to lock the period.
   - Track **Trial Balance**, **Income Statement**, **Balance Sheet**, and **Monthly P&L** under **Reports**, and run the 8-step **Year End** checklist before filing Form 6B and PRH statements.

---

## Configuration

All configuration is via environment variables (see [`.env.example`](.env.example)):

| Variable | Required | Default | Description |
|---|---|---|---|
| `DATA_DIR` | **Yes** | — | Directory for `finn-kirjanpito.db`, uploaded receipts (`files/`), and daily snapshots (`backups/`). In Docker, defaults to `/data`. |
| `PORT` | No | `8080` | HTTP listen port (`1`–`65535`). |
| `BASE_URL` | No | — | Public base URL (e.g. `https://books.example.fi`). |
| `COOKIE_SECURE` | No | `false` | Set `true` when served behind HTTPS so session cookies carry the `Secure` attribute. Keep `false` on plain HTTP `localhost`. |
| `SETTINGS_ENCRYPTION_KEY` | No | Generated `DATA_DIR/secret.key` | Optional stable encryption key for stored LLM and web-search credentials. Supply 32 bytes as 64 hex characters or standard base64; keep it outside backups and source control. |

---

## Self-hosting, HTTPS & backups

- **TLS / Reverse proxy (Caddy example) & hardening**: [docs/self-hosting.md](docs/self-hosting.md)
- **Deploy, updates (`docker compose pull`), backups, restore, `reset-password` CLI & troubleshooting**: [docs/runbook.md](docs/runbook.md)
- **Assistant setup, MCP tokens, proxy streaming, and assistant-data recovery**: [docs/self-hosting.md](docs/self-hosting.md) and [docs/runbook.md](docs/runbook.md)

---

## Compliance coverage (what the app does vs. what you still file)

`finn-kirjanpito` prepares your books, calculations, and statutory documents, **but does not submit filings directly to Finnish authorities**:

| Obligation | What `finn-kirjanpito` does | What you still do externally |
|---|---|---|
| **Double-entry bookkeeping & vouchers** (KPL) | Immutable double-entry ledger, sequential numbering, reversal corrections, authenticated voucher archive, KPL 2:10 retention dates | Keep bank/contracts safe and ensure every business transaction has a voucher |
| **VAT returns & EU sales list** (ALV) | Computes VAT boxes (25.5%, 13.5%, 10%, 0%, reverse charge), flags nil returns, reconciles `2960`/`1918`, exports CSV, tracks deadlines | File & pay in **MyTax (OmaVero)** by the 12th of the 2nd month (EU sales list by the 20th), then click **Mark as filed** |
| **Corporate income tax (Form 6B)** | Generates PMA Income Statement, Balance Sheet, Trial Balance, Year-End pack, and tracks the 4-month deadline | Request tax prepayments (*ennakkovero*) and submit **Form 6B** + statements in **MyTax (OmaVero)** |
| **Trade Register financial statements** (PRH) | Generates Finnish PMA statements + notes pack and tracks the 8-month deadline | Board signs the statements; file in **[ytj.fi](https://www.ytj.fi/)** within 8 months of FY end |
| **Payroll & pension insurance** | Records salary/tax/TyEL ledger postings manually and reminds of 5-day reporting | Arrange **YEL**/**TyEL** insurance, run payroll externally, report wages to the **Incomes Register (*Tulorekisteri*)** within 5 days of payday, pay employer contributions by the 12th |

---

> ### When to call an accountant
>
> `finn-kirjanpito` handles day-to-day invoicing, expenses, reverse-charge SaaS, bank reconciliation, VAT calculations, and year-end drafts. Plan to buy a few hours of an accountant's time when:
> - reviewing your **first year-end financial statements and Form 6B**;
> - running your **first payroll** (TyEL, withholding, Incomes Register);
> - crossing or approaching **statutory audit limits** (exceeding >1 of: €100k balance sheet total, €200k turnover, 3 average staff in two consecutive years);
> - handling **share issues, ownership changes, acquisitions, investments, crypto, EU OSS distance sales, or a Vero tax audit letter**.

---

## Repository layout

```text
cmd/finn-kirjanpito/        Binary entrypoint, graceful shutdown, healthcheck & reset-password CLI
internal/
  auth/                     Users, bcrypt (cost 12), hashed sessions, CSRF, login rate limiter
  bank/                     CSV dialect parser, statement balance check, invoice/entry matching
  config/                   Environment variable loading & validation
  db/                       Pure-Go SQLite connection (WAL), embedded migrations, VACUUM INTO backups
  files/                    SHA-256 attachment store with MIME sniffing & 10 MB limit
  i18n/                     Bilingual EN/FI catalogues + template helper T()
  invoicing/                Contacts, gap-free YYYY-NNNN numbering, sales & purchase invoicing
  ledger/                   Accounts, balanced postings, reversals, period locks, audit log
  money/                    Exact int64 euro-cent parsing & formatting
  reports/                  Trial balance, PMA Income Statement & Balance Sheet, monthly P&L, year-end
  tax/                      2026 Finnish rates/thresholds, Easter & public holidays, deadline math
  vat/                      Monthly/quarterly/annual VAT return computation & ledger reconciliation
  web/                      HTTP server, middleware, embedded templates/, static/, help/{en,fi}/, E2E tests
scripts/bump-version.sh     SemVer bump + CHANGELOG + git commit & tag script
.github/workflows/          CI, weekly dependency/patch release, and tag release workflows
docs/                       Spec, architecture, runbook, self-hosting, release process, research, ADRs
skills/finn-kirjanpito/     Companion agent skill for MCP onboarding and safe workflows
```

---

## Development & testing

Requires Go 1.26+ (tested with Go 1.27.5), `golangci-lint` v2.11.4, and Docker (optional, for container builds).

```bash
make build          # Build static binary (CGO_ENABLED=0) with version ldflag
make run            # Build and run locally with DATA_DIR=./tmp-data PORT=8080
make test           # Run full unit + HTTP E2E test suite with -race -count=1
make vet            # Run go vet ./...
make lint           # Run golangci-lint (GOTOOLCHAIN=go1.26.1)
make check          # Run vet + lint + test
make release-check  # Pre-release verification (alias for check)
make docker         # Build local Docker image from VERSION
make bump-patch     # Bump patch version, update CHANGELOG.md, commit & tag
make bump-minor     # Bump minor version, update CHANGELOG.md, commit & tag
make bump-major     # Bump major version, update CHANGELOG.md, commit & tag
```

---

## Versioning & releases

- Single source of truth: [`VERSION`](VERSION) (plain SemVer, e.g. `1.0.0`). `main.version` is embedded at build time and shown in the footer.
- Every Monday at `04:00 UTC`, [`.github/workflows/weekly-bump.yml`](.github/workflows/weekly-bump.yml) updates Go dependencies, runs `go test -race -count=1 ./...`, bumps the patch version via [`scripts/bump-version.sh`](scripts/bump-version.sh), pushes the commit and tag, and builds/pushes the multi-arch (`linux/amd64`, `linux/arm64`) container image to `ghcr.io/nextgencontributions/finn-kirjanpito` (`latest`, `vX.Y.Z`, `X.Y`) plus a GitHub Release.
- See [docs/release-process.md](docs/release-process.md) and [CHANGELOG.md](CHANGELOG.md) for full details.

---

## Documentation index

- **Product & Architecture**
  - [Product & Engineering Spec](docs/spec.md)
  - [Architecture](docs/architecture.md)
- **Operations & Releases**
  - [Runbook](docs/runbook.md)
  - [Self-Hosting & HTTPS](docs/self-hosting.md)
  - [Release Process](docs/release-process.md)
  - [Changelog](CHANGELOG.md)
- **Legal & Domain Research**
  - [01 — Legal Framework (KPL, PMA, OYL, Audit Limits)](docs/research/01-legal-framework.md)
  - [02 — Taxes, VAT Rates & Compliance Calendar](docs/research/02-taxes-and-deadlines.md)
  - [03 — Startup Practice in Finland](docs/research/03-startup-practice.md)
  - [04 — Risks, Pitfalls & When to Call an Accountant](docs/research/04-risks-and-pitfalls.md)
  - [05 — Chart of Accounts & PMA Statements](docs/research/05-chart-of-accounts-and-statements.md)
  - [06 — Primary Legal & Authority Sources](docs/research/06-sources.md)
- **Architecture Decision Records (ADRs)**
  - [ADR 0001 — Go + SQLite + Server-Rendered HTML](docs/adr/0001-go-sqlite-server-rendered.md)
  - [ADR 0002 — Pure-Go SQLite](docs/adr/0002-pure-go-sqlite.md)
  - [ADR 0003 — Immutable Ledger](docs/adr/0003-immutable-ledger.md)
  - [ADR 0004 — Integer Money & Basis-Point VAT](docs/adr/0004-integer-money.md)
  - [ADR 0005 — Bilingual Key Catalogue & Finnish Statutory Output](docs/adr/0005-i18n-key-catalogue.md)
  - [ADR 0006 — Versioning & Weekly Automated Releases](docs/adr/0006-versioning.md)
  - [ADR 0007 — Attachments on Disk Behind Authenticated Handler](docs/adr/0007-attachments-on-disk.md)

## License

[GPL-3.0-or-later](LICENSE) — free software; you may redistribute and/or modify it under the GNU General Public License v3 or later. See [NOTICE](NOTICE) for attribution to Kitsas (formerly Kitupiikki, © Arto Hyvättinen and Kitsas Oy, GPL-3.0-or-later), the Section 7 modified-version/name terms, and the fact that this is a modified/derived work not supported or endorsed by Kitsas Oy.
