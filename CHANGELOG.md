# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.21.1] - 2026-12-21

### Changed
- Dependency and security updates

## [1.21.0] - 2026-12-17

### Added
- **Document processing with the configured provider**: Settings → Assistant → Provider configuration has a "Use this provider for document processing" option (migration `0032_document_processing.sql`). When enabled, Purchases → Import invoice sends the uploaded PDF (and the local text layer when available) to the configured LLM with a strict prompt to return supplier, business ID, invoice number, dates, currency, net/VAT/gross totals, VAT rate, IBAN and reference as JSON. Proposed values are stored as low-confidence review fields (`ai_extracted` on `purchase_imports`, migration `0033_purchase_import_ai.sql`), marked in the review with an AI notice, and never posted automatically. Provider failure falls back to the local text layer with a warning. Scans can be read when the chosen model supports PDF input.

## [1.20.0] - 2026-12-17

### Changed
- Assistant prompt now instructs: when the user asks to change the page they are viewing and `page_context.entity_id` is present, update that draft via `*_update_draft`; on `/new` forms create the draft once and return its link.

## [1.19.0] - 2026-12-17

### Fixed
- Assistant page updates on a `/new` form (e.g. `/sales/new`): the refresh button now follows the `page_dirty` event's entity URL to the draft the assistant created/updated instead of re-fetching the blank form; on other pages it still hot-refreshes the main fragment.

## [1.18.0] - 2026-12-17

### Fixed
- Conversation list titles could be replaced by another conversation's name: `updateConversationTitle` matched the page's `data-conversation-id` container and wrote into the first `strong` it found (another conversation). It now updates only conversation links/buttons whose own id matches.

## [1.17.0] - 2026-12-17

### Changed
- Conversation title is now renamed inline: a pencil button swaps the heading for an input with Save/Cancel in the same place, Enter saves, Escape cancels; the separate title textbox is gone.
- Delete button no longer wraps onto two lines when space is tight.

## [1.16.0] - 2026-12-17

### Fixed
- Fixed `Failed to execute 'insertBefore' on 'Node'` in live chat turns when the first tool call arrives after streamed text had already removed the status node; the tool group now inserts before the text bubble or appends safely.

## [1.15.0] - 2026-12-17

### Fixed
- Chat always scrolls fully to the bottom when a conversation opens and whenever mutations (tool calls, expanded details, streaming text) change the transcript height; a MutationObserver keeps the pinned state in sync.
- Assistant page fills the viewport height so the transcript grows and the composer stays at the bottom.
- Conversations sidebar is collapsible on desktop (toggle "Show/Hide conversations", state remembered) and collapsed by default; mobile keeps the stacked layout.

## [1.14.0] - 2026-12-17

### Fixed
- Chat composer starts at a stable height (5.5rem) instead of growing on the first keystroke, and can be resized vertically by the user.
- Conversation Rename button no longer wraps its label; input and buttons share one row without squeezing.
- Transcripts keep scrolling to the newest content while streaming; only an explicit upward scroll disengages autoscroll, and content growth no longer unpins it.

## [1.13.0] - 2026-12-17

### Changed
- **License: GPL-3.0-or-later** (was MIT). `LICENSE` now carries the GNU GPL v3 text plus the project notice; `NOTICE` and `README.md` credit Kitsas (formerly Kitupiikki, © Arto Hyvättinen and Kitsas Oy, GPL-3.0-or-later) as the reference implementation, mark this as a modified/derived work, and carry over Kitsas' Section 7 terms (marked as modified, no Kitsas Oy support, no use of the Kitsas Oy name). Go dependencies checked: BSD-3-Clause, GPLv3-compatible.

## [1.12.0] - 2026-12-17

### Fixed
- The "Show sidebar" button is hidden while the sidebar is visible and appears only when the sidebar is collapsed in desktop view.

## [1.11.0] - 2026-12-17

### Fixed
- Sale/purchase line table: header row wraps cleanly and the Actions column no longer collides with `Total (incl. VAT)`; Remove button fits inside its cell.
- Collapsed desktop sidebar: the workspace container drops its 1280 px max-width, so content spans the full viewport width.

## [1.10.0] - 2026-12-17

### Fixed
- Chat Copy button falls back to a text-only button where SVG DOM creation is unavailable, keeping the JS test suite green.

## [1.9.0] - 2026-12-17

### Added
- **Collapsible sidebar (desktop)**: a panel button in the sidebar header collapses it and lets the workspace fill the screen; a "Show sidebar" button appears top-left to restore it. State persists per browser (localStorage); mobile drawer behaviour unchanged.

### Fixed
- Chat message **Copy** button is now a styled ghost chip with a copy icon (and "Copied" feedback) instead of a default-looking button.
- Purchase/sales line table: fixed column widths give Quantity and Unit price readable inputs, a narrower VAT rate select, a wider Account select, and enough room for the VAT code, Total and Remove columns.
- Sidebar collapse grid fix keeps the workspace in the second grid column so content doesn't collapse when the sidebar is hidden.

## [1.8.0] - 2026-12-17

### Fixed
- Unified form styling across the app: all text inputs (including inputs without an explicit `type`), selects, textareas, buttons, checkboxes and file pickers now follow the design system; select arrows get proper padding and a custom chevron.
- Chat `Jump to latest` is now a solid, readable chip instead of fully transparent over the transcript.
- Getting started checklist statuses (`Done` / `To do`) use the same pill badge style as Next deadlines.
- Settings: Appearance and Default language moved into their own balanced section with consistent cards and full-size buttons; the VAT payment details from MyTax fieldset is styled like other form sections.
- Purchases list uses fewer columns (date + due date, supplier + reference + VAT treatment merged) and sale/purchase line tables give dropdowns readable width; quantity/unit grouped.

## [1.7.0] - 2026-12-17

### Added
- **Visual redesign**: sidebar shell with grouped navigation, refined light/dark design tokens, stat cards, consistent page headers, status pills, empty states, inline SVG icons, print-safe styling and `docs/design/ui-redesign.md`.
- **Mobile support**: responsive layouts for phones and tablets (drawer navigation, single-column forms, scrollable tables, 44 px targets, safe-area insets) and a mobile bottom-sheet assistant with keyboard-aware composer.
- **License**: MIT (`LICENSE`) plus `NOTICE` crediting Kitsas as design inspiration; no Kitsas source copied.

### Fixed
- Year-end readiness warning rendered `%!s(int=5)` instead of the failing check count.

## [1.6.0] - 2026-12-17

### Changed
- Kitsas-parity compliance program: 20 work packages (P0.1-P0.10, P1.1-P1.10) plus 17 adversarial-review fixes

### Added
- **Purchase review assistant (P1.10)**: Purchases → Import invoice uploads a supplier PDF, reads its text layer locally with fixed rules (no OCR, no network, no model; small built-in PDF reader, no new dependencies) and stages it on an unposted purchase draft with proposed supplier, business ID, invoice number, invoice and due dates, currency, net/VAT/gross totals, VAT rate, IBAN and reference, each with confidence, source snippet and page/line location. Scanned, encrypted or unreadable files say so and propose no numbers. Totals that do not reconcile are flagged, never corrected. The review screen highlights low-confidence fields, which must be corrected or confirmed; every change is recorded with its source (extracted, manual, AI-assisted) and the reviewer. Possible duplicates against existing purchases and open imports need a reason; re-uploading the same file is refused and points to the existing draft or purchase. The reviewed values prefill the purchase form; posting stays the P0.5 evidence workflow and is refused unless it matches the reviewed supplier, invoice number, dates and gross. The purchase page shows the field provenance (migration `0029_purchase_import.sql`). New MCP tools `purchase_import_extract` and `purchase_import_commit` (draft only, confirmation required); `purchase_invoice_get` returns `import`. Help en+fi.
- **Year archive (P1.9)**: Year End → Year archive creates a self-contained, versioned ZIP of a financial year: journal (with reversals, opening and closing), ledgers, chart of accounts with roles, contacts, sales invoices and credit notes with frozen JSON/HTML copies, purchases, the original attachment files, VAT returns and revisions with submission evidence, EU sales lists, statement versions and notes, income tax workpapers, original bank statement files, the related audit trail, `README.txt`, `SHA256SUMS` and `manifest.json` (format version, company IDs, counts, per-file SHA-256, archive checksum). The same books give the same archive checksum; only `generated_at` is volatile. Archives are listed per year with time, size, hashes and creator, downloaded through an authenticated route and verified from the web (stored or uploaded copy) or offline with `finn-kirjanpito archive-verify` (missing, changed, extra files, count and checksum mismatches). Deleting an archive file needs an administrator and a reason; the record is kept and audited (migration `0028_year_archives.sql`). New help article on archiving and KPL 2:10 retention.
- **Payment allocation (P1.5)**: a bank row (Bank → Allocate) or a payment booked by hand can be applied in part to one or more open sales or purchase invoices: several rows per invoice, one row split across invoices, or a grouped batch. Each allocation posts one entry (source `payment_allocation`: bank leg, one 1700/2800 leg per invoice, residual legs) and records the amount per invoice, date, actor and bank row. Over-allocation of an invoice or of the row's unapplied amount and zero/negative amounts are refused; anything not allocated stays open on the row. A difference can be classified as bank fee, interest, rounding, exchange difference, other, or a write-off with a reason, each on a chosen account, never by silently adjusting the invoice. Preview shows the exact journal lines first. A payment already booked by hand can be linked to its bank row without posting the bank leg twice.
- Invoice status is derived from applied payments (`partially_paid`, then `paid`); invoice pages list applied and undone payments with the outstanding amount and take partial manual payments. Undo is an audited action with a reason that reverses the entry through the payment undo workflow, reopens the invoices and returns the amount to the bank row; history is kept. Credits after a partial payment are capped at the outstanding amount, and partly paid purchases cannot be reversed. The year-end bank gate counts only unapplied remainders (migration `0025_payment_allocations.sql`). MCP: `bank_transaction_match_invoice` takes `allocations`, `residuals`, `preview` and `link_entry_id`; `payment_undo` takes `allocation_id`; `sales_invoice_mark_paid` and `purchase_invoice_mark_paid` take `amount_cents`; new `bank_transaction_allocations_get` and `open_items_get` (as-of AR/AP items against 1700/2800).
- **Opening balances (P1.1, tilinavaus)**: Accounts → Opening balances guides a migration or new-year cutover step by step: cutover date, source note, balance-sheet balances (VAT carry, equity, fixed assets), optional mid-year P&L, prior-year comparatives (income statement, plus the prior year-end balance sheet for a mid-year cutover, which must tie), and itemised open receivables, payables and fixed assets (pasted or uploaded CSV, en/fi headers). The preview refuses posting until assets = liabilities + equity (+ year-to-date result) and every itemised list equals its control account, naming each mismatch.
- Posting writes one balanced entry (source `opening`) dated the cutover. Open items become invoice rows marked opening: paying them only clears 1700/2800, with no new revenue, VAT, turnover or EU sales. Reposting the same payload is a no-op. The entry cannot be reversed generically; corrections replace the posted opening with a reason, and are refused after a VAT, year or manual lock until a controlled reopen. A trial-balance-only migration needs a "not itemised" attestation and warns loudly (also at year-end readiness); a new or dormant company records a skip with an attestation. The opening feeds the balance sheet, trial balance and first-year comparatives (for a cutover on the first day or inside the year; a mid-year opening without the prior balance sheet fails the comparatives gate until attested) (migration `0021_opening_balances.sql`). New MCP tools: `opening_balance_get`, `opening_balance_preview`, `opening_balance_create`, `opening_items_import`. Help article en+fi.
- **Year-end close gates (P0.9)**: the Year End page is a staged workflow (Review → Readiness → Statements & notes → Sign-off → Filing). A readiness checklist computed from the books (year ended, balanced TB/BS, current closing, VAT filed and classified, bank, purchase evidence, fixed assets, accruals, tax, comparatives, notes) blocks the seal and names failing gates; attestable gates take a reasoned, audited attestation tied to the current figures. Non-blocking warnings are listed separately.
- Sealing needs the reviewed pack digest and sign-off (preparer, signatories, board approval, auditor), and freezes an immutable, hashed statement version with notes and comparatives (migration `0020_year_end_close.sql`). Notes cannot change while sealed; reopen supersedes the version with a reason.
- Separate 6B and PRH filing states (prepared/submitted/accepted) with evidence, adoption date, deadline completion only from submission evidence, and dashboard reminders. Printing never marks anything filed. New MCP tools: `yearend_readiness_get`, `yearend_attest`, `yearend_adoption_record`, `yearend_filing_record`; `yearend_lock_year` now needs `pack_digest` and sign-off.

## [1.5.0] - 2026-12-16

### Added
- **VAT start date (`AlvAlkaa`)**: the setup wizard now asks for the date the company became VAT-liable / started bookkeeping, and Settings → Company lets you change it. VAT periods that ended before that date are no longer listed as returns, MCP `vat_periods_list` results or deadlines, and 6B/PRH reminders are skipped for financial years that ended before it. Modelled on Kitsas (kitupiikki), which anchors its VAT periods on `AlvAlkaa` rather than a fixed lookback.
- Leaving the field empty keeps the previous behaviour (previous + current calendar year), so existing installations are unchanged until they set it.

## [1.4.0] - 2026-12-16

### Fixed
- **Web scrape / Firecrawl**: Firecrawl retired `/v1/scrape` on 10 Dec 2026 (HTTP 410 `ENDPOINT_REMOVED`), which made every scrape and the Settings test fail even with a valid API key. Scrapes now use `/v2/scrape`, and provider errors (401 invalid key, 402 out of credits, 429 rate limit, 410 retired endpoint) show a clear hint in the Settings test result.

## [1.3.0] - 2026-12-16

### Added
- **Markdown rendering** for assistant replies in both chat surfaces: headings, bold/italic, inline code, fenced blocks, ordered/unordered nested lists, blockquotes, horizontal rules, http(s)-only links and **tables** with alignment (scroll inside their own wrapper). Rendered server-side for history with a shared streaming path, escape-first and XSS-tested, CSP-safe, good at 360 px in both themes.
- **Grouped tool calls**: all actions of one assistant turn collapse into a single compact row ("Assistant is working…" while streaming, "Used N tools" when done) that expands to one-line-per-call rows with per-call args/results; errors show a red marker without expanding; confirmations stay visible inline.
- **Auto-titles** for conversations after the first reply (LLM-generated, truncated-message fallback), never overwriting a manual rename, with live `title_updated` to the sidebar and widget header.
- **Reliable turn lifecycle**: one assistant message per turn with ordered parts, `finish_reason`/EOF tolerance, 45 s chunk idle timeout, max-iteration synthesis, guaranteed terminal events, a client watchdog, Retry that reuses the original user message, and an atomic per-conversation turn claim (409 for concurrent tabs).
- **Shared chat core** (`chat-core.js`) powering the floating widget and `/assistant`: drag direction and viewport clamping fixed, resize with contained children and no horizontal scroll, popovers closing on outside click/Escape, working Library tab, send/stop/refresh/minimize, focusable composer with focus trap, persisted position/size/open state, Enter sends / Shift+Enter newline (IME-safe), stick-to-bottom with a jump-to-latest pill.

### Changed
- Empty conversations are discarded instead of piling up (lazy creation, API rejection, cleanup of abandoned rows).
- `/assistant` and the widget now share one renderer and composer, so behavior cannot drift; SSR and live transcripts are observationally identical.
- "Page has updates — Refresh view" moved into the layout flow above the composer instead of overlapping it.
- Internal confirmation receipts no longer leak into conversation sidebar previews.

## [1.2.0] - 2026-12-16

### Added
- **Dark mode**: light / dark / system preference per user (persisted in the database and a cookie, applied before first paint), print views stay light, WCAG AA colour tokens.
- **Built-in MCP server** at `/mcp` (MCP Streamable HTTP, JSON-RPC 2.0): per-user API tokens with read-only / read-write scope, 61 service-backed tools covering the whole app (company, accounts, contacts, sales and purchase invoices, journal, bank import and reconciliation, VAT returns and filing, reports, year-end, deadlines, docs search, glossary, audit log) plus agent-only memory and web tools; server-issued single-use confirmation tokens for destructive actions; every mutation audited with the acting token and conversation.
- **Companion `skills/finn-kirjanpito/SKILL.md`** — importable by Hermes or any MCP-capable agent: connection setup, Finnish chart of accounts and VAT reference, tool-by-tool workflows, mandatory guardrails, example prompts, troubleshooting.
- **Bookkeeping Assistant**: floating chat widget (draggable, resizable, collapsible) on every page plus a dedicated `/assistant` workspace with conversation history; SSE streaming; tool calls rendered in the transcript; confirmations for irreversible actions; page awareness with a live `page_dirty` refresh of `<main>` (no reload, widget state preserved); attachments forwarded natively to the model and managed in a Library tab; per-user markdown memory editable in Settings.
- **Provider configuration**: OpenAI-compatible chat completions and Responses API, presets for OpenRouter, Requesty.ai and OpenAI, arbitrary base URL; API keys encrypted at rest (AES-256-GCM) and never returned to the browser.
- **Web research tools**: DuckDuckGo (default), SearXNG and Brave Search, with Firecrawl Cloud scraping, HTTPS-only, SSRF guards and a per-conversation URL allowlist; disabled until configured.
- **`docs/maintenance-compliance.md`**: what to re-check as Finnish law and rates change, mapped to the exact code paths and tests, with monitoring sources and a review cadence.
- Adversarial-review hardening: native attachment forwarding and provider MIME errors, MCP confirmation tokens, SSE keepalives beyond the write timeout, unreadable-key recovery after backup restore, prompt-injection gating of write tools after web content, uploads confined to `DATA_DIR`, MCP protocol edge cases (`arguments: null`, batch, version checks, proxy-safe rate limiting), fragment header encoding, catalogue schema conformance and updated operator docs.

### Changed
- Settings gained theme, API tokens, assistant provider/search/scrape configuration and per-user memory.
- Backups now include conversations, assistant attachments and memory (never the encryption key).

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
