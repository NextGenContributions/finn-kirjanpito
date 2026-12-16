# Architecture

finn-kirjanpito is a Go application with a server-rendered web UI, embedded templates/static/help,
SQLite storage, and local attachment/memory files. The optional Bookkeeping Assistant connects to
an operator-configured OpenAI-compatible LLM and web-search/scrape providers; the MCP endpoint
exposes guarded tools to authenticated API-token clients.

```mermaid
flowchart LR
  Browser -->|HTML forms, cookie session| Web
  subgraph Web[internal/web]
    MW[middleware: session, CSRF, CSP, log] --> Handlers[handlers]
    Handlers --> Render[html/template + i18n]
  end
  Handlers --> Invoicing[internal/invoicing]
  Handlers --> Ledger[internal/ledger]
  Handlers --> Bank[internal/bank]
  Handlers --> Reports[internal/reports]
  Handlers --> VAT[internal/vat]
  Handlers --> Deadlines[internal/deadlines]
  Invoicing -->|posts| Ledger
  Bank -->|posts| Ledger
  VAT -->|reads postings| Ledger
  Reports -->|reads postings| Ledger
  VAT --> Tax[internal/tax: rates + deadline math]
  Deadlines --> Tax
  Ledger --> DB[(SQLite: data/finn-kirjanpito.db)]
  Invoicing --> DB
  Handlers --> Files[(data/files/attachments)]
  Handlers --> Auth[internal/auth: bcrypt, sessions, CSRF]
  Auth --> DB
  Browser -->|SSE chat| Assistant[internal/agent]
  Assistant --> Tools[internal/tools: validated, scoped tools]
  Tools --> Invoicing
  Tools --> Ledger
  Assistant --> AgentDB[(SQLite: conversations, confirmations)]
  Assistant --> Memory[(data/memory + data/agent_files)]
  Assistant -->|HTTPS| LLM[Configured LLM provider]
  Assistant --> Search[internal/websearch]
  Search -->|HTTPS| Web[Search / scrape providers]
  APIClient -->|Bearer token| MCP[internal/mcp: Streamable HTTP]
  MCP --> Auth
  MCP --> Tools
  MCP --> Docs[Embedded user documentation index]
```

The application does not require the assistant or external providers to run its bookkeeping
features. When enabled, outgoing LLM and search connections are restricted to public IP addresses
at dial time to prevent DNS-rebinding to local or metadata services. See [Self-hosting](self-hosting.md)
for provider configuration, proxy streaming, and secret backup/recovery.

## Posting model

Every business event becomes **one immutable journal entry** with ≥ 2 postings that balance:

```mermaid
flowchart LR
  Invoice[Sales invoice finalise] --> Entry[Journal entry #2026-0001]
  Entry --> P1[Debit 1700 Myyntisaamiset]
  Entry --> P2[Credit 4000 Myyntitulot]
  Entry --> P3[Credit 2960 Alv-velka]
```

- Selling: debit receivable (gross), credit revenue (net), credit VAT payable.
- Buying (domestic): debit expense (net) + debit VAT receivable, credit payable (gross).
- Buying from abroad (reverse charge): debit expense, debit VAT receivable 25.5 %, credit
  payable (net), credit VAT payable 25.5 % — both VAT legs recorded, net effect zero.
- Paying/receiving: debit/credit bank account 1910 against the receivable/payable.
- Corrections: a *reversing entry* with `reverses = <id>`; original rows are never updated
  (SQLite triggers enforce this) and the audit log records who did what.
- Sales credits: a separate, numbered credit note (`sales_credit_notes`, `YYYY-CNNNN`) with
  its own entry (debit income + 2960, credit 1700) and negative tax events at each original
  line's rate and treatment, linked by `adjustment_of`. A trigger keeps the credited lines
  within what remains of each original line; the original invoice is never rewritten.

## Issued documents

Finalising a sales invoice (or issuing a credit note) validates the legally required seller,
buyer, date and VAT fields for the scenario, then freezes a `DocumentSnapshot` (parties, supply
date, tax point, terms, currency, lines, VAT breakdown, wording/render version) and the rendered
HTML with SHA-256 hashes in the append-only `issued_documents` table. Print and download render
only from that row, never from the current company or contact rows. Delivery is recorded
separately in `document_deliveries`; issuing never implies delivery.

## Units

- Money: `int64` euro cents (`internal/money`). Parsing accepts `12,50` and `12.50`.
- Quantities: milli-units (1000 = 1.000).
- VAT rate: integer basis points (2550 = 25.5 %).
- Rounding: VAT is computed per invoice line as `round(net * bp / 10000)` half-up to the cent;
  totals are the sum of rounded line values (never round the sum). Tested explicitly.
- Dates: `YYYY-MM-DD` in SQLite; timestamps UTC RFC3339.

## Periods, locks, deadlines

- `period` = `YYYY-MM`. `period_lock_reasons` stores independent lock reasons per month
  (`vat_filing`, `year_close`, `manual`); `ledger.CheckPostingDate` is the one lock check used
  by posting, reversal, depreciation, closing, VAT classification and tools. A filed VAT return
  admits VAT-neutral postings until the year is sealed; a posted closing refuses P&L postings in
  its year. Only the reason's own reopen workflow (admin + reason + audit) releases it.
- Deadlines are generated from `internal/tax`: VAT due the 12th of the second month after the
  period (→ next business day if weekend/holiday), annual VAT by end of February, corporate tax
  return 4 months after the last day of the accounting period's last month, PRH financial
  statements 8 months after year end, EU sales list by the 20th of the following month.

## Decisions (ADRs)

- **ADR 0001 — Go + SQLite + server-rendered HTML.** One static binary, one file to back up,
  no build toolchain on the host, works on a 1 €-class VPS. The cost is no rich SPA; acceptable
  for a bookkeeping UI built on forms.
- **ADR 0002 — Pure-Go SQLite (`modernc.org/sqlite`).** No CGO means cross-compiling and
  distroless images are trivial; slightly larger binary, ample performance at this scale.
- **ADR 0003 — Immutable ledger.** Posted entries and postings cannot be updated or deleted
  (enforced in code + triggers). This matches KPL 2:5 (corrections by reversal) and makes the
  audit trail truthful by construction.
- **ADR 0004 — Money as integer cents, VAT in basis points.** Avoids float rounding errors that
  would show up in a tax filing.
- **ADR 0005 — i18n by key catalogue, Finnish = statutory output.** All strings live in
  `internal/i18n/{en,fi}.go`; a parity test fails the build on a missing key. Statements and
  invoices are Finnish-first; English is a switchable view.
- **ADR 0006 — Versioning via `VERSION` file + script + GitHub Actions.** SemVer; weekly
  scheduled patch bump with dependency updates, tag, and multi-arch image push in one workflow
  (GITHUB_TOKEN tag pushes don't trigger other workflows).
- **ADR 0007 — Attachments on disk, served through an authenticated handler.** Never a public
  static path; path is derived from sha256; 10 MB cap; type allowlist.
