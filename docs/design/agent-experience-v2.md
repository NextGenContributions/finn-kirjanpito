# Design Specification — finn-kirjanpito v1.2.0 (Dark Mode + MCP + In-App Support Agent)

- **Target version:** `1.2.0` (upgrading from `1.1.0`)
- **Status:** Build-ready design (no implementation code in this change)
- **Scope:**
  - **A.** Dark mode (`light` / `dark` / `system`, flash-free, accessible WCAG AA, print stays light)
  - **B.** Built-in MCP Streamable HTTP server (`POST /mcp`) + shared tool registry covering 100% of accounting operations
  - **C.** Companion Hermes-importable skill (`skills/finn-kirjanpito/SKILL.md`)
  - **D.** In-app support agent (**Bookkeeping Assistant** / **Kirjanpito-avustaja**): persistent widget + `/assistant` full page, server-side LLM loop, live page updates, embedded knowledge search, web search/scrape, multimodal attachments + Library, per-user memory, confirmation guardrails
  - **E.** Finnish compliance maintenance guide (`docs/maintenance-compliance.md`)

---

## 1. Hard Constraints & Architectural Principles

All v1.2.0 work MUST obey the repository's existing constraints (ADRs 0001–0007 and `docs/spec.md`):

1. **Go 1.26 stdlib-first; zero new external dependencies.** Dependencies remain strictly `modernc.org/sqlite` and `golang.org/x/crypto`. Encryption at rest uses Go stdlib `crypto/aes`, `crypto/cipher`, and `crypto/hkdf` (stdlib since Go 1.24). MCP JSON-RPC, OpenAI streaming SSE, DuckDuckGo HTML parsing, and docs search are implemented in pure Go stdlib.
2. **Single static binary with embedded assets.** All templates, static assets, migrations, bilingual help articles, and `docs/` markdown files are embedded via `embed.FS`. No npm, no frontend build step, no external runtime services.
3. **Server-rendered `html/template` + plain CSS + vanilla JS.** All styles stay in `internal/web/static/app.css`. Core UI behavior stays in `internal/web/static/app.js`, with one tiny blocking `<head>` script (`internal/web/static/theme-init.js`, <20 lines) strictly to eliminate dark-mode flash on load.
4. **Strict CSP (`default-src 'self'`).** Existing header (`internal/web/middleware.go`):
   `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`
   - **Zero inline `<script>` tags** and **zero `on*=` attributes**.
   - **Zero `style=""` attributes** in HTML templates or JS-constructed HTML. Dynamic widget geometry (drag position, resize width/height) uses CSS custom properties (`--chat-w`, `--chat-h`, `--chat-right`, `--chat-bottom`) mutated via JS CSSOM (`el.style.setProperty(...)`), which is permitted under `style-src 'self'`.
5. **100% bilingual EN/FI UI.** Every user-visible string (including JS-rendered widget strings via `data-*` attributes or a JSON i18n endpoint/attribute rendered from `internal/i18n`) lives in both `internal/i18n/en.go` and `internal/i18n/fi.go`. `TestCatalogueParity` and `TestTemplateKeysExist` must pass.
6. **Exact units & immutable ledger.** Money is always `int64` euro cents (`internal/money`), quantities are `int64` milli-units (`1000 = 1.000`), VAT rates are `int` basis points (`2550 = 25.5%`), dates are `YYYY-MM-DD`, timestamps are UTC RFC3339. Posted entries are never edited or deleted; corrections use reversing entries. Every write records an `audit_log` row.
7. **All mutable state under `DATA_DIR`.** SQLite DB, `files/`, `backups/`, and new `memory/`, `agent_files/`, and optional `secret.key` all reside inside `DATA_DIR`.
8. **Zero new ports & backwards compatibility.** Everything serves on the existing `PORT` (default `8080`) behind the existing `docker-compose.yml`. Existing tests continue passing; LLM features are disabled by default until configured.

---

## 2. High-Level Architecture

One unified tool registry (`internal/tools`) sits between the domain packages and two front doors: the external MCP server (`internal/mcp`) and the internal support agent (`internal/agent`).

```mermaid
flowchart TB
  Browser["Browser (HTML/CSS/JS + Floating Widget + /assistant)"]
  ExtAgent["External Agent (e.g. Hermes via SKILL.md)"]
  LLM["External LLM Provider (OpenRouter / Requesty / OpenAI / Custom)"]
  Search["Web Search (DDG / SearXNG / Brave) & Firecrawl Cloud"]

  subgraph Binary["Single Binary: finn-kirjanpito (PORT 8080)"]
    Web["internal/web (SSR pages, /theme, /settings/*, /assistant/*)"]
    MCP["internal/mcp (POST /mcp Streamable HTTP, Bearer Auth)"]
    Agent["internal/agent (Server-side loop, SSE, Confirmations, Memory, Attachments)"]
    Tools["internal/tools (Single Tool Registry + JSON Schema Validation + Guardrails)"]
    Docs["internal/docs (Embedded search over help/ + docs/)"]
    WebSearch["internal/websearch (Search + Firecrawl + Anti-SSRF)"]
    Secret["internal/crypto (AES-256-GCM SecretBox)"]
    Domain["Domain Packages: ledger, invoicing, vat, bank, reports, tax, files, auth"]
  end

  subgraph DataDir["DATA_DIR"]
    SQLite[("finn-kirjanpito.db")]
    Vouchers[("files/ (legal vouchers)")]
    AgentFiles[("agent_files/ (chat uploads)")]
    Memory[("memory/user_<id>.md")]
    SecretKey[("secret.key (0600)")]
  end

  Browser -->|Session Cookie + CSRF + SSE| Web
  ExtAgent -->|Authorization: Bearer fk_...| MCP
  Web --> Agent
  Web --> Domain
  MCP --> Tools
  Agent --> Tools
  Agent -->|HTTPS Streaming| LLM
  Tools --> Domain
  Tools --> Docs
  Tools --> WebSearch
  WebSearch -->|HTTPS| Search
  Agent --> Secret
  Domain --> SQLite
  Domain --> Vouchers
  Agent --> SQLite
  Agent --> AgentFiles
  Agent --> Memory
  Secret --> SecretKey
```

### 2.1 Package Layout Changes

| Path | Type | Responsibility |
|---|---|---|
| `docs/embed.go` | New | Tiny `package docs` exporting `//go:embed spec.md architecture.md runbook.md self-hosting.md maintenance-compliance.md research/*.md adr/*.md` (avoids Go `embed` `..` restriction) |
| `docs/maintenance-compliance.md` | New | Finnish compliance update guide (Section E) |
| `skills/finn-kirjanpito/SKILL.md` | New | Hermes-importable companion skill (Section C) |
| `internal/crypto/secretbox.go` | New | AES-256-GCM + HKDF-SHA256 encryption for stored API keys |
| `internal/docs/search.go` | New | Embedded documentation & help article indexer, ranked search, line-range reader |
| `internal/websearch/` | New | `search.go`, `ddg.go`, `searxng.go`, `brave.go`, `firecrawl.go`, `ssrf.go` |
| `internal/tools/` | New | Shared tool registry, JSON Schema validator, all ~52 tool handlers (`registry.go`, `schema.go`, `tools_context.go`, `tools_accounts.go`, `tools_contacts.go`, `tools_sales.go`, `tools_purchases.go`, `tools_journal.go`, `tools_bank.go`, `tools_vat.go`, `tools_reports.go`, `tools_yearend.go`, `tools_deadlines.go`, `tools_docs.go`, `tools_agent.go`) |
| `internal/mcp/` | New | Streamable HTTP handler (`handler.go`, `protocol.go`, `session.go`, `resources.go`) |
| `internal/agent/` | New | Agent loop (`loop.go`), OpenAI-compatible client (`llm.go`), prompt builder (`prompt.go`), conversation store (`store.go`), confirmation manager (`confirm.go`), memory manager (`memory.go`), attachment store (`attachments.go`), settings store (`settings.go`) |
| `internal/auth/tokens.go` | New | Per-user API token generation, SHA-256 hashing, verification, revocation |
| `internal/db/migrations/` | Modified | Add `0005_user_theme.sql`, `0006_api_tokens.sql`, `0007_agent_and_settings.sql` |
| `internal/db/backup.go` | Modified | Include `memory/` and `agent_files/` in `WriteBackupZip` (explicitly exclude `secret.key`) |
| `internal/ledger/audit.go` | Modified | Context-based `AuditActor` enrichment (`actor_source`, `token_id`, `conversation_id`) |
| `internal/tax/deadlines.go` | Modified | Use `ledger.WriteAudit` (or populate actor columns) in `ToggleDeadline` |
| `internal/config/config.go` | Modified | Add optional `SettingsEncryptionKey string` from `SETTINGS_ENCRYPTION_KEY` |
| `internal/web/` | Modified | `server.go`, `middleware.go`, `render.go`, `embed.go`, `handlers_theme.go`, `handlers_tokens.go`, `handlers_assistant.go`, `handlers_settings_assistant.go`, `templates/`, `static/{theme-init.js,app.css,app.js}` |
| `internal/i18n/{en,fi}.go` | Modified | Bilingual keys for theme, tokens, assistant, widget, library, memory, settings |

---

## 3. Database Schema & Migrations

Existing migrations end at `0004_company_lang.sql`. New migrations start at `0005`.

### 3.1 `0005_user_theme.sql`

```sql
-- Per-user theme preference for dark mode
ALTER TABLE users
    ADD COLUMN theme TEXT NOT NULL DEFAULT 'system'
    CHECK(theme IN ('light', 'dark', 'system'));
```

### 3.2 `0006_api_tokens.sql`

```sql
-- Per-user Bearer API tokens for built-in MCP server and audit attribution
CREATE TABLE api_tokens (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_prefix TEXT NOT NULL,
    token_hash TEXT UNIQUE NOT NULL,
    scope TEXT NOT NULL CHECK(scope IN ('read', 'write')),
    last_used_at TEXT,
    expires_at TEXT,
    revoked_at TEXT,
    created_at TEXT NOT NULL
);

CREATE INDEX idx_api_tokens_user_id ON api_tokens(user_id);
CREATE INDEX idx_api_tokens_hash ON api_tokens(token_hash);

-- Enrich audit_log with acting channel, token, and assistant conversation
ALTER TABLE audit_log
    ADD COLUMN actor_source TEXT NOT NULL DEFAULT 'web'
    CHECK(actor_source IN ('web', 'mcp', 'agent', 'cli'));

ALTER TABLE audit_log
    ADD COLUMN token_id INTEGER REFERENCES api_tokens(id) ON DELETE SET NULL;

ALTER TABLE audit_log
    ADD COLUMN conversation_id TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_audit_log_actor ON audit_log(actor_source, token_id);
```

### 3.3 `0007_agent_and_settings.sql`

```sql
-- Singleton configuration for the in-app support agent and web search/scrape
CREATE TABLE agent_settings (
    id INTEGER PRIMARY KEY CHECK(id = 1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0, 1)),
    provider_preset TEXT NOT NULL DEFAULT 'openrouter'
        CHECK(provider_preset IN ('openrouter', 'requesty', 'openai', 'custom')),
    base_url TEXT NOT NULL DEFAULT 'https://openrouter.ai/api/v1',
    api_style TEXT NOT NULL DEFAULT 'chat_completions'
        CHECK(api_style IN ('chat_completions', 'responses')),
    model TEXT NOT NULL DEFAULT '',
    llm_api_key_enc TEXT NOT NULL DEFAULT '',
    llm_api_key_hint TEXT NOT NULL DEFAULT '',
    supports_vision INTEGER NOT NULL DEFAULT 1 CHECK(supports_vision IN (0, 1)),
    supports_pdf INTEGER NOT NULL DEFAULT 1 CHECK(supports_pdf IN (0, 1)),
    max_tool_iterations INTEGER NOT NULL DEFAULT 8 CHECK(max_tool_iterations BETWEEN 1 AND 15),
    max_output_tokens INTEGER NOT NULL DEFAULT 4096 CHECK(max_output_tokens BETWEEN 256 AND 16384),

    web_search_enabled INTEGER NOT NULL DEFAULT 0 CHECK(web_search_enabled IN (0, 1)),
    web_search_provider TEXT NOT NULL DEFAULT 'duckduckgo'
        CHECK(web_search_provider IN ('duckduckgo', 'searxng', 'brave')),
    searxng_base_url TEXT NOT NULL DEFAULT '',
    brave_api_key_enc TEXT NOT NULL DEFAULT '',
    brave_api_key_hint TEXT NOT NULL DEFAULT '',

    firecrawl_api_key_enc TEXT NOT NULL DEFAULT '',
    firecrawl_api_key_hint TEXT NOT NULL DEFAULT '',

    updated_at TEXT NOT NULL,
    updated_by INTEGER REFERENCES users(id)
);

INSERT OR IGNORE INTO agent_settings (id, updated_at)
VALUES (1, '2026-01-01T00:00:00Z');

CREATE TABLE agent_conversations (
    id TEXT PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    summary_upto_msg_id INTEGER,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_agent_conversations_user_updated
    ON agent_conversations(user_id, updated_at DESC);

CREATE TABLE agent_messages (
    id INTEGER PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES agent_conversations(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK(role IN ('user', 'assistant', 'tool')),
    content TEXT NOT NULL DEFAULT '',
    tool_calls_json TEXT NOT NULL DEFAULT '',
    tool_call_id TEXT NOT NULL DEFAULT '',
    tool_name TEXT NOT NULL DEFAULT '',
    tool_is_error INTEGER NOT NULL DEFAULT 0 CHECK(tool_is_error IN (0, 1)),
    tool_summary TEXT NOT NULL DEFAULT '',
    tool_link TEXT NOT NULL DEFAULT '',
    page_context_json TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX idx_agent_messages_conv_id
    ON agent_messages(conversation_id, id ASC);

CREATE TABLE agent_attachments (
    id TEXT PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id TEXT REFERENCES agent_conversations(id) ON DELETE SET NULL,
    message_id INTEGER REFERENCES agent_messages(id) ON DELETE SET NULL,
    filename TEXT NOT NULL,
    mime TEXT NOT NULL,
    sha256 TEXT NOT NULL,
    size INTEGER NOT NULL,
    path TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX idx_agent_attachments_user_created
    ON agent_attachments(user_id, created_at DESC);
CREATE INDEX idx_agent_attachments_msg_id
    ON agent_attachments(message_id);

CREATE TABLE agent_pending_confirmations (
    token TEXT PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES agent_conversations(id) ON DELETE CASCADE,
    tool_call_id TEXT NOT NULL,
    tool_name TEXT NOT NULL,
    args_json TEXT NOT NULL,
    summary TEXT NOT NULL,
    details_json TEXT NOT NULL DEFAULT '{}',
    expires_at TEXT NOT NULL,
    consumed_at TEXT,
    created_at TEXT NOT NULL
);

CREATE INDEX idx_agent_confirmations_conv
    ON agent_pending_confirmations(conversation_id, consumed_at);

CREATE TABLE agent_search_urls (
    conversation_id TEXT NOT NULL REFERENCES agent_conversations(id) ON DELETE CASCADE,
    url TEXT NOT NULL,
    recorded_at TEXT NOT NULL,
    PRIMARY KEY(conversation_id, url)
);
```

### 3.4 Cross-Cutting Server, Audit & Security Infrastructure

#### Audit Attribution via `context.Context` (`internal/ledger/audit.go`)
Add:
```go
type AuditActor struct {
    Source         string // "web", "mcp", "agent", "cli"
    TokenID        *int64
    TokenName      string // included in detail prefix when Source == "mcp"
    ConversationID string
}

func WithAuditActor(ctx context.Context, actor AuditActor) context.Context
func AuditActorFromContext(ctx context.Context) AuditActor
```
- `WriteAudit(ctx, q, userID, action, entity, entityID, detail)` reads `AuditActorFromContext(ctx)` (defaulting `Source` to `"web"` when absent) and inserts into `(at, user_id, action, entity, entity_id, detail, actor_source, token_id, conversation_id)`.
- Because every existing domain package (`ledger`, `invoicing`, `vat`, `bank`, `reports`) already threads `ctx` into `ledger.WriteAudit`, **every mutating MCP and agent tool automatically records the acting user, API token, and conversation without altering domain signatures**.
- Update `tax.ToggleDeadline` (`internal/tax/deadlines.go:400`) to call a shared helper or read `ledger.AuditActorFromContext(ctx)` so deadline toggles also record actor attribution.
- `/settings/audit` (`settings_audit.html`) gains a compact **Source** badge (`Web`, `MCP: <token_name>`, `Assistant`) linking to the conversation if applicable.

#### HTTP Server Timeouts & Middleware (`cmd/finn-kirjanpito/main.go`, `internal/web/middleware.go`)
1. **`statusWriter.Unwrap()`**: Add `func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }` in `internal/web/middleware.go`. Without this, `http.NewResponseController(w)` and `http.Flusher` fail through `requestLogger`.
2. **SSE & Long-Running Request Deadlines**: `main.go` sets `WriteTimeout: 30 * time.Second`. Keep this default for standard HTML routes, and in SSE streaming handlers (`POST /assistant/api/conversations/{id}/messages`, `POST /assistant/api/conversations/{id}/confirm`) call:
   ```go
   rc := http.NewResponseController(w)
   _ = rc.SetWriteDeadline(time.Time{})
   ```
   Enforce turn lifetimes via `context.WithTimeout(r.Context(), 180*time.Second)` and write SSE keepalive comments (`: ping\n\n` + `rc.Flush()`) every 15 seconds so reverse proxies (nginx/Caddy/Traefik) do not close idle streams.
3. **CSRF Bypass for `/mcp`**: In `withSessionAndCSRF` (`internal/web/middleware.go:89`), add `r.URL.Path == "/mcp"` to the early bypass alongside `/healthz` and `/static/`. The `/mcp` handler authenticates **exclusively** via `Authorization: Bearer` (ignoring cookies completely), which eliminates CSRF risk by construction.

#### Encryption at Rest (`internal/crypto/secretbox.go`)
- Protects `llm_api_key_enc`, `brave_api_key_enc`, and `firecrawl_api_key_enc` in SQLite.
- Key sourcing order:
  1. `SETTINGS_ENCRYPTION_KEY` env var (64 hex chars or 44-char base64 encoding 32 bytes).
  2. If unset, read `filepath.Join(cfg.DataDir, "secret.key")` (raw 32 bytes, `0600`). If absent on first write, generate 32 bytes from `crypto/rand`, write atomically (`0600`), and `fsync`.
- Derive domain-separated 32-byte AES-256 key via `crypto/hkdf.Key(sha256.New, masterKey, nil, "finn-kirjanpito-settings-v1", 32)`.
- Encrypt with AES-256-GCM + random 12-byte nonce; store `"v1:" + base64.StdEncoding.EncodeToString(nonce || ciphertext || tag)`.
- **Backup policy (`internal/db/backup.go`)**:
  - `WriteBackupZip` includes `finn-kirjanpito.db`, `files/`, `memory/`, and `agent_files/`.
  - `secret.key` is **explicitly excluded** from backup zips so a downloaded backup archive does not expose third-party LLM/search API keys. Document in `docs/runbook.md` and `/settings/backup` that after restoring to a new host without the original `secret.key`, admins simply re-enter API keys in `/settings/assistant` (decryption failure logs a warning and shows "Key unreadable — please re-enter" rather than crashing).

---

## 4. Feature A — Dark Mode

### 4.1 User Preferences & Persistence
- Valid values: `"system"` (default), `"light"`, `"dark"`.
- **Database**: `users.theme` (column added in `0005_user_theme.sql`).
- **Cookie**: `fk_theme` (`Path=/`, `SameSite=Lax`, `MaxAge=31536000`, `Secure: s.cfg.CookieSecure`, **`HttpOnly: false`** so the tiny `<head>` script can read it before first paint; strictly validated against `light|dark|system`).
- **Sync rules**:
  - Authenticated request: `baseView.Theme` comes from `sess.User.Theme` (loaded in `auth.LookupSession` JOIN on `users`). If `fk_theme` cookie differs from `sess.User.Theme`, response refreshes the cookie.
  - Login (`POST /login`): sets `fk_theme` cookie to the authenticated user's `users.theme`.
  - Pre-login pages (`/login`, `/setup`): `baseView.Theme` reads `fk_theme` cookie (default `"system"`).

### 4.2 Zero-Flash Boot (No FOUC) & Progressive Enhancement
1. **Server-rendered `<html>` attribute** (`internal/web/templates/layout.html`):
   ```html
   <html lang="{{.Lang}}" data-theme="{{.Theme}}">
   <head>
     <meta charset="utf-8">
     <meta name="viewport" content="width=device-width, initial-scale=1">
     <title>{{T .Lang .TitleKey}} — {{T .Lang "app.name"}}</title>
     <script src="/static/theme-init.js"></script>
     <link rel="stylesheet" href="/static/app.css">
     <script src="/static/app.js" defer></script>
   </head>
   ```
2. **Tiny blocking `<head>` script** (`internal/web/static/theme-init.js`, ~15 lines, external file so 100% CSP `script-src 'self'` compliant):
   - Reads `fk_theme` cookie (falls back to `document.documentElement.getAttribute("data-theme") || "system"`).
   - Validates `mode` ∈ `{"light", "dark", "system"}`.
   - Sets `data-theme` to `mode`.
   - Resolves `resolved = (mode === "system") ? (window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light") : mode`.
   - Sets `document.documentElement.setAttribute("data-resolved-theme", resolved)`.
   - Because it executes before `app.css` paints, there is zero flash of light mode on dark screens (even on pre-login or cached pages).
3. **No-JS fallback in `app.css`**:
   - `[data-theme="dark"]` applies dark tokens directly.
   - `@media (prefers-color-scheme: dark) { :root:not([data-theme="light"]) { ... } }` applies dark tokens when JS is disabled and theme is `system`.
   - `[data-resolved-theme="dark"]` applies dark tokens when JS is active, and `app.js` subscribes to `matchMedia('(prefers-color-scheme: dark)').addEventListener('change', ...)` for live OS switching.

### 4.3 Theme Toggle UI & Routes
- **Route**: `POST /theme` (CSRF-protected; works for both authenticated users and pre-login pages).
  - Form/JSON field `theme` ∈ `light | dark | system`, optional `next` redirect URL (validated via existing `safeRedirectTarget`).
  - Always sets `fk_theme` cookie. If authenticated, also executes `UPDATE users SET theme = ? WHERE id = ?`.
  - If request carries `Accept: application/json`, returns `200 OK` `{"theme": "<mode>"}` (used by `app.js` for instant no-reload switching); otherwise returns `303 See Other` to `safeRedirectTarget(r)`.
- **Header control (`layout.html`)**:
  - Compact theme cycle form/button next to the language toggle in `.header-actions` (cycles `system → light → dark → system`), displaying crisp icon/label (`System` / `Light` / `Dark` / `Järjestelmä` / `Vaalea` / `Tumma`) with `aria-label` from i18n.
  - Works without JS via standard form POST; enhanced in `app.js` with `fetch('/theme', { method: 'POST', headers: { 'X-CSRF-Token': ..., 'Accept': 'application/json' }, ... })` to update `data-theme`, `data-resolved-theme`, and button label instantaneously without page reload.
- **Settings (`/settings`)**:
  - Appearance card alongside Language with `<select name="theme">` (`system`, `light`, `dark`) posting to `POST /theme`.

### 4.4 Color Tokens & WCAG AA Contrast Table (`internal/web/static/app.css`)

To keep white text on primary buttons AA-compliant in dark mode while keeping links readable on dark surfaces, split `--primary` (links/accents) from `--primary-btn-bg` (filled buttons):

| CSS Custom Property | Light (`:root`) | Dark (`[data-resolved-theme="dark"]` & dark `@media`) | Dark Contrast Check |
|---|---|---|---|
| `color-scheme` | `light` | `dark` | Native inputs/scrollbars |
| `--bg` | `#f6f7f9` | `#0f172a` | Canvas |
| `--surface` | `#ffffff` | `#1e293b` | Cards, header, nav |
| `--surface-muted` | `#f0f3f7` | `#273449` | Table headers, hints, why-box |
| `--border` | `#d5dce4` | `#3b4a63` | ≥ 3:1 UI borders vs `#0f172a` |
| `--ink` | `#111827` | `#f1f5f9` | **13.1:1** on `--surface` (AAA) |
| `--ink-muted` | `#4b5563` | `#cbd5e1` | **9.5:1** on `--surface` (AAA) |
| `--primary` | `#1d4ed8` | `#60a5fa` | **5.9:1** on `--surface` (AA) |
| `--primary-hover` | `#1e40af` | `#93c5fd` | **8.7:1** on `--surface` (AAA) |
| `--primary-btn-bg` | `#1d4ed8` | `#2563eb` | **5.17:1** with `#ffffff` (AA) |
| `--primary-btn-hover` | `#1e40af` | `#1d4ed8` | **6.7:1** with `#ffffff` (AA) |
| `--primary-ink` | `#ffffff` | `#ffffff` | Button label |
| `--success-bg` | `#ecfdf5` | `#064e3b` | — |
| `--success-border` | `#a7f3d0` | `#10b981` | — |
| `--success-ink` | `#065f46` | `#a7f3d0` | **9.8:1** on `--success-bg` |
| `--warn-bg` | `#fffbeb` | `#451a03` | — |
| `--warn-border` | `#fcd34d` | `#f59e0b` | — |
| `--warn-ink` | `#92400e` | `#fde68a` | **11.4:1** on `--warn-bg` |
| `--error-bg` | `#fef2f2` | `#450a0a` | — |
| `--error-border` | `#fca5a5` | `#ef4444` | — |
| `--error-ink` | `#991b1b` | `#fecaca` | **10.5:1** on `--error-bg` |
| `--shadow` | `0 1px 2px rgba(17,24,39,0.06)` | `0 2px 6px rgba(0,0,0,0.45)` | — |
| `--chat-user-bg` | `#dbeafe` | `#1e3a8a` | **9.1:1** with `--ink` |
| `--chat-assistant-bg` | `#ffffff` | `#1e293b` | **13.1:1** with `--ink` |
| `--chat-tool-bg` | `#f8fafc` | `#0f172a` | **15.8:1** with `--ink` |

### 4.5 Print Views Stay Light
Inside `@media print` in `app.css`:
- Force `:root, [data-theme="dark"], [data-resolved-theme="dark"]` back to the exact light palette (`color-scheme: light`, `--bg: #ffffff`, `--surface: #ffffff`, `--surface-muted: #f0f3f7`, `--border: #d5dce4`, `--ink: #111827`, `--ink-muted: #4b5563`, `--primary: #1d4ed8`).
- Hide `.fk-chat-launcher`, `.fk-chat-widget`, and `.theme-form` via `.no-print`.
- Screen views of `/sales/{id}/print` and `/year-end/{year}/pack` follow the active theme (dark or light), while printing/exporting to PDF always renders clean black-on-white statutory documents.

---

## 5. Feature B — Shared Tool Registry & Built-In MCP Server

### 5.1 Shared Tool Registry (`internal/tools`)

One package (`internal/tools`) defines and executes every accounting capability. Both `internal/mcp` and `internal/agent` consume the exact same `*tools.Registry`.

#### Core Go Types (`internal/tools/registry.go`)
```go
package tools

type ToolMode int
const (
    ModeRead ToolMode = iota
    ModeWrite
    ModeDestructive // requires explicit confirmation
)

type Exposure int
const (
    ExposureBoth Exposure = iota // exposed to both MCP and in-app agent
    ExposureAgentOnly            // memory, web_search, web_scrape, page_context_refresh
)

type ConfirmationPrompt struct {
    Summary string         `json:"summary"`
    Details map[string]any `json:"details,omitempty"`
}

type ToolResult struct {
    Data            any                 `json:"data,omitempty"`
    Summary         string              `json:"summary"`
    Link            string              `json:"link,omitempty"`
    DirtyKeys       []string            `json:"dirty_keys,omitempty"`
    ConfirmRequired *ConfirmationPrompt `json:"confirm_required,omitempty"`
    IsError         bool                `json:"is_error,omitempty"`
    ErrorCode       string              `json:"error_code,omitempty"`
    ErrorHint       string              `json:"error_hint,omitempty"`
}

type CallContext struct {
    DB              *sql.DB
    FileStore       *files.Store
    DocsIndex       *docs.Index
    WebSearch       *websearch.Service // nil when disabled
    MemoryStore     *agent.MemoryStore // nil for MCP
    AttachStore     *agent.AttachmentStore
    DataDir         string
    User            auth.User
    Actor           ledger.AuditActor
    Scope           string // "read" or "write"
    Lang            string // "en" or "fi"
    Confirmed       bool   // server-side confirmation flag
    PageContext     *PageContext
}

type Tool struct {
    Name        string
    Description string
    InputSchema json.RawMessage // JSON Schema draft 2020-12
    Mode        ToolMode
    Exposure    Exposure
    AdminOnly   bool
    DirtyKeys   []string
    Handler     func(ctx context.Context, cc CallContext, rawArgs json.RawMessage) ToolResult
}
```

#### Strict Unit & Validation Rules
- **Money**: **Always integer euro cents (`int64`)** on all inputs and outputs (`*_cents`). Outputs additionally include formatted display fields (`*_eur`, e.g. `"125.50 €"`) where helpful for readability. Never accept floats for money.
- **Quantities**: **Always integer milli-units (`int64`, `qty_milli`)** where `1000` = `1.000` unit (defaults to `1000` when omitted on invoice lines).
- **VAT rates**: **Always integer basis points (`int`, `vat_rate_bp`)** (`2550`, `1350`, `1000`, `0`, or `1400` for pre-2026 dates).
- **Dates**: Strict `YYYY-MM-DD`; periods `YYYY-MM`, `YYYY-Q1..Q4`, or `YYYY`.
- **Schema Validation (`internal/tools/schema.go`)**: Before invoking any `Tool.Handler`, `Registry.Execute` runs a lightweight stdlib JSON Schema validator checking:
  - object root, unknown fields rejected (`additionalProperties: false`),
  - required fields present,
  - primitive types (`integer` rejects fractional floats and strings, `string`, `boolean`, `array`, `object`),
  - `enum`, `minimum`/`maximum`, `minLength`/`maxLength`, `minItems`/`maxItems`.
- **Guardrail Enforcement inside `Registry.Execute`**:
  1. Exposure check (MCP cannot call `ExposureAgentOnly` tools).
  2. Scope check (`Scope == "read"` rejects `ModeWrite` and `ModeDestructive` with `error_code: "insufficient_scope"`).
  3. RBAC check (`Tool.AdminOnly && User.Role != "admin"` rejected with `error_code: "admin_required"`).
  4. Confirmation check (`Tool.Mode == ModeDestructive && !cc.Confirmed`): handler returns `ConfirmRequired` (populated with human-readable impact summary — e.g. `"Lock financial year 2026 (periods 2026-01 through 2026-12); no further postings will be allowed."`) without mutating the DB.
  5. Context injection: `ctx = ledger.WithAuditActor(ctx, cc.Actor)`.
  6. Per-tool timeout: `15s` default (`30s` for `bank_import_commit` and `web_scrape`).

#### Domain Error Mapping
Every domain sentinel error maps to a deterministic `error_code` + actionable `error_hint` so LLMs self-correct cleanly:

| Domain Error | `error_code` | `error_hint` |
|---|---|---|
| `ledger.ErrUnbalanced` | `unbalanced_entry` | Ensure sum(debit_cents) equals sum(credit_cents) and both > 0. |
| `ledger.ErrPeriodLocked` | `period_locked` | Accounting period is locked; post a correcting entry in an open period or have an admin unlock the period in Settings. |
| `ledger.ErrAlreadyReversed` | `already_reversed` | Entry has already been reversed; do not reverse twice. |
| `invoicing.ErrEUCustomerVATNumberRequired` | `eu_vat_number_required` | Create/select a customer contact with a valid EU VAT number before issuing an `eu_b2b` invoice. |
| `invoicing.ErrInvalidStatusTransition` | `invalid_status_transition` | Drafts can be edited/finalised; finalised invoices cannot be edited (use credit/reversal). |
| `tax.ErrVATDeadlineMustBeFiledFromReturn` | `vat_deadline_via_return` | VAT deadlines cannot be toggled directly; call `vat_period_mark_filed` instead. |
| `reports.ErrAssetHasDepreciations` | `asset_has_depreciations` | Asset has posted depreciations; record `disposed_date` instead of deleting. |
| `files.ErrFileTooLarge` / `ErrUnsupportedType` | `invalid_voucher_file` | Allowed voucher formats: PDF, JPG, PNG up to 10 MB. |

### 5.2 Per-User API Tokens (`internal/auth/tokens.go`)

- **Token format**: `fk_<8-hex-prefix>_<43-char-base64url-256bit-random>` (total ~55 chars).
  - Example: `fk_a3f91b02_9dK2...`
- **Storage**: Only `token_prefix` (first 8 hex chars for UI identification) and `SHA-256(raw_token)` hex digest in `api_tokens.token_hash` are stored. The raw token is returned **once** upon creation and never retrievable afterward.
- **Scopes**:
  - `read`: can invoke only `ModeRead` MCP tools and `resources/*`.
  - `write`: can invoke `ModeRead`, `ModeWrite`, and `ModeDestructive` (when `confirm: true` is passed). Still bounded by the owning user's `users.role` (`admin` vs `member`).
- **Lifecycle & UI (`/settings/tokens`)**:
  - Accessible to all authenticated users under Settings → **API Tokens** tab.
  - Users create tokens (fields: `name`, `scope` (`read`/`write`), optional `expires_in_days` (`30`/`90`/`365`/never)), copy the one-time token banner, see list of their active/revoked tokens (name, prefix, scope, created, last used, expires), and click **Revoke**.
  - Admins also see tokens belonging to other users (metadata only) and can revoke any token.
  - Revoking sets `revoked_at = now` and immediately invalidates all active MCP sessions bound to that `token_id`.
  - `auth.ResetPassword` also revokes or leaves tokens? Policy: `ResetPassword` revokes browser sessions; provide a `--revoke-tokens` note in runbook and UI "Revoke all" button; deleting a user cascades `ON DELETE CASCADE` to `api_tokens`.
  - Audit events: `api_token_created` (entity `api_tokens`, detail `<name> (<scope>)`) and `api_token_revoked`.

### 5.3 MCP Streamable HTTP Transport (`internal/mcp`)

#### Single-Binary Justification & Browserless Testing
- Embedding MCP inside the same Go binary shares the single SQLite WAL connection pool (eliminating multi-process `SQLITE_BUSY` contention), shares `DATA_DIR/files` directly, reuses `internal/tools` in-process with zero IPC latency, and requires **no extra ports or containers** in `docker-compose.yml`.
- Everything is testable without a browser using `httptest.NewServer(srv.Handler())` and stdlib `net/http` posting JSON-RPC 2.0 payloads.

#### HTTP Endpoint Contract
- **URL**: `/mcp` (registered on `mux` as `POST /mcp`, `DELETE /mcp`, `GET /mcp`).
- **`GET /mcp`**: Returns `405 Method Not Allowed` with `Allow: POST, DELETE` (server does not open unsolicited server-to-client SSE streams; per MCP Streamable HTTP spec, returning 405 on `GET` is standard for request/response servers).
- **`DELETE /mcp`**: Requires valid `Authorization: Bearer` + `Mcp-Session-Id`; deletes the session if owned by that token and returns `204 No Content` (or `404` if unknown).
- **`POST /mcp`**:
  1. **Auth**: Extract `Authorization: Bearer <raw>`. Missing/invalid/expired/revoked → `401 Unauthorized` with `WWW-Authenticate: Bearer realm="finn-kirjanpito"`. Cookie auth is strictly ignored.
  2. **Rate limiting**: Per-token token bucket (`60 req/min`, burst `20`) + per-IP failed-auth limiter (`10 failures / 15 min`, reusing `auth.RateLimiter`). Exceeded → `429 Too Many Requests` with `Retry-After` header.
  3. **Request size cap**: `http.MaxBytesReader(w, r.Body, 16<<20)` (16 MiB, allowing base64-encoded 10 MB voucher attachments). Any non-attachment method (`initialize`, `tools/list`, `resources/*`, and tools other than `*_attach_voucher` / `bank_import_*`) additionally caps decoded payload at `1 MiB` (`413 Request Entity Too Large`).
  4. **Content-Type / Accept**: Require `application/json` request `Content-Type` (`415` otherwise). Respond with `Content-Type: application/json; charset=utf-8`.
  5. **Protocol Version Negotiation**:
     - Supported versions: `[]string{"2025-03-26", "2024-11-05"}` (latest `"2025-03-26"`).
     - On `initialize`: if client's `params.protocolVersion` is in supported list, echo it; otherwise respond with `"2025-03-26"` (per MCP spec).
     - On subsequent requests: if `MCP-Protocol-Version` header is present and not supported, return `400 Bad Request`.
  6. **Session Management (`Mcp-Session-Id`)**:
     - On `initialize`: allocate random 128-bit hex session ID, store in bounded in-memory map (`max 128` sessions, `30 min` idle TTL, LRU eviction) bound to `(token_id, user_id, protocolVersion)`. Return `Mcp-Session-Id: <id>` response header.
     - On non-`initialize` requests: if `Mcp-Session-Id` header is provided, verify it exists, has not expired, and belongs to the authenticated `token_id`; if unknown/expired return `404 Not Found` (per Streamable HTTP spec, prompting client to re-initialize). Touch `lastSeen`. (Also allow stateless `Mcp-Session-Id`-less `tools/call`? No — require `Mcp-Session-Id` after `initialize` per spec, OR accept `Mcp-Session-Id` when sent and return `400` if missing on post-init requests. Strict `Mcp-Session-Id` enforcement after `initialize` matches the Streamable HTTP spec cleanly and prevents stale-session confusion.)

#### Supported JSON-RPC 2.0 Methods & Shapes
- **`initialize`**:
  ```json
  // Response result
  {
    "protocolVersion": "2025-03-26",
    "capabilities": {
      "tools": { "listChanged": false },
      "resources": { "listChanged": false }
    },
    "serverInfo": { "name": "finn-kirjanpito", "version": "1.2.0" },
    "instructions": "Finnish Oy double-entry bookkeeping server. All monetary amounts are integer euro cents (int64), quantities are milli-units (1000=1.000), VAT rates are basis points (2550=25.5%). Posted entries are immutable; use reversal tools. Destructive actions require confirm:true after user confirmation."
  }
  ```
- **`notifications/initialized`** (JSON-RPC notification, no `id`): returns HTTP `202 Accepted` with empty body.
- **`ping`**: returns `{}`.
- **`tools/list`**: returns `{ "tools": [ { "name", "description", "inputSchema" }, ... ] }`.
  - For a `read`-scoped token, `tools/list` returns ONLY `ModeRead` tools (so external LLMs never see unavailable mutating tools), and `tools/call` still enforces scope server-side.
  - For `ModeDestructive` tools, the MCP-advertised `inputSchema` includes optional `"confirm": { "type": "boolean", "description": "Set to true ONLY after explicit human confirmation of the action's impact." }`.
- **`tools/call`**:
  - Request params: `{ "name": "<tool>", "arguments": { ... } }`
  - Success response:
    ```json
    {
      "jsonrpc": "2.0",
      "id": 3,
      "result": {
        "content": [{ "type": "text", "text": "{\"id\":42,\"number\":\"2026-0001\",...}" }],
        "structuredContent": { "id": 42, "number": "2026-0001" },
        "isError": false
      }
    }
    ```
  - Domain / validation / scope / confirmation error response (MCP `isError: true`, HTTP `200 OK`):
    ```json
    {
      "jsonrpc": "2.0",
      "id": 3,
      "result": {
        "content": [{ "type": "text", "text": "{\"error_code\":\"confirmation_required\",\"message\":\"Lock financial year 2026 (2026-01..2026-12).\",\"hint\":\"Confirm with the user and re-call with confirm=true.\"}" }],
        "isError": true
      }
    }
    ```
  - Unknown tool name → JSON-RPC error `-32602` (`Invalid params: unknown tool`).
  - Malformed JSON → `-32700`; invalid JSON-RPC envelope → `-32600`; unknown method → `-32601`; unexpected internal panic/DB error → `-32603`.
- **`resources/list`** & **`resources/read`** (read-only convenience resources):
  - `finn://company` → current company profile JSON
  - `finn://accounts` → active chart of accounts JSON
  - `finn://help/{slug}` → markdown content of embedded help article (English default, `?lang=fi` for Finnish)
  - `finn://docs/{path}` → markdown content of embedded repo documentation

---

## 6. Feature C — Companion Skill (`skills/finn-kirjanpito/SKILL.md`)

A single Hermes-importable skill file checked into `skills/finn-kirjanpito/SKILL.md` so any external Hermes Agent (or compatible MCP agent) can operate a company's books accurately and lawfully.

### 6.1 Required Structure & Exact Content Blueprint

```markdown
---
name: finn-kirjanpito
description: Operate double-entry bookkeeping, sales/purchase invoicing, Finnish VAT returns, bank reconciliation, and year-end closing for a Finnish Oy via the finn-kirjanpito MCP server.
---
```

The skill file MUST include the following 6 sections (keeping tool names 100% synced with Appendix A):

1. **Connecting to finn-kirjanpito (MCP Setup)**:
   - How to generate a Bearer token in `Settings → API Tokens` (`read` for inspection/reporting, `write` for bookkeeping).
   - Hermes Agent `~/.hermes/config.yaml` snippet:
     ```yaml
     mcp_servers:
       finn_kirjanpito:
         url: "https://books.example.fi/mcp"
         headers:
           Authorization: "Bearer ${FINN_KIRJANPITO_TOKEN}"
     ```
   - Smoke-test step: call `context_get` first in every session to load company profile, VAT registration/period, current FY, today's date, and open attention items.

2. **Finnish Oy Bookkeeping Quick Reference**:
   - Entity context: two-founder Finnish limited company (Osakeyhtiö, Oy), FAS/PMA micro-company layout, immutable double-entry ledger (KPL 2:5).
   - Exact unit conventions: **integer euro cents** (`12550` = `125.50 €`), **milli-units** (`1000` = `1.000`), **basis points** (`2550` = `25.5%`, `1350` = `13.5%`, `1000` = `10%`, `0` = `0%`).
   - Core seeded chart of accounts table (`1910` Pankkitili, `1700` Myyntisaamiset, `1918` Alv-saaminen, `2800` Ostovelat, `2960` Alv-velka, `2010` Osakepääoma, `2080` Retained earnings, `2090` Current profit, `4000` Myyntitulot, `4010` EU service sales 0%, `6100` Ohjelmistot ja pilvipalvelut, `6300` Pankkikulut, `8000` Poistot).
   - Reference to `docs_search` / `docs_read` / `glossary_get` for verifying rules before acting.

3. **Standard Workflows (Tool-by-Tool)**:
   - **Workflow 1 — Issue & Collect a Sales Invoice**: `contacts_list` (or `contact_create`; EU B2B requires customer VAT number) → `sales_invoice_create_draft` → review calculated totals with user → `sales_invoice_finalise` (assigns gap-free `YYYY-NNNN`, posts Dr 1700 / Cr 4000 + Cr 2960) → when paid: `sales_invoice_mark_paid` (or reconcile via bank import).
   - **Workflow 2 — Record Foreign SaaS Purchase (Reverse Charge — AWS, GitHub, OpenAI, Google)**: `accounts_list` (usually `6100`) → `purchase_invoice_create` with `vat_treatment: "reverse_charge"`, line `vat_rate_bp: 2550` (app automatically posts Dr expense net, Dr 1918 VAT, Cr 2800 net, Cr 2960 VAT — nets to 0 on VAT return while reporting both legs) → `purchase_invoice_attach_voucher` (attach PDF/image receipt immediately so no missing-receipt warning).
   - **Workflow 3 — Import & Reconcile Bank CSV**: `bank_import_preview` (inspect errors & duplicate warnings) → `bank_import_commit` (pass `statement_closing_cents` to verify against account `1910`) → `bank_transactions_list(filter="unmatched")` → for each row use `bank_transaction_match_invoice`, `bank_transaction_create_entry` (e.g. bank fee → `6300`), or `bank_transaction_ignore` (with audit reason) → verify `bank_status_get` shows `mismatch: false`.
   - **Workflow 4 — Prepare & File a VAT Return (OmaVero / MyTax)**: `vat_periods_list` → `vat_return_get(period)` → verify `has_ledger_variance == false` and note if `is_nil == true` (nil returns must still be filed in MyTax!) → present MyTax box amounts to the user → after user confirms filing in MyTax, call `vat_period_mark_filed(period, confirm=true)` (locks period months & closes VAT deadline).
   - **Workflow 5 — Year-End Closing (`tilinpäätös`)**: `yearend_status_get(year)` → clear missing receipts, unmatched bank rows, and unfiled VAT periods → review/register assets (`yearend_assets_list` / `yearend_asset_create`) → confirm & `yearend_post_depreciation(year, confirm=true)` → post any manual accruals via `journal_entry_create` → confirm & `yearend_post_closing(year, confirm=true)` → `yearend_notes_save(year, ...)` → `yearend_statements_pack_get(year)` → confirm & `yearend_lock_year(year, confirm=true)` → remind user of Form 6B (4 months) and PRH Trade Register (8 months, ytj.fi) deadlines.

4. **Mandatory Guardrails**:
   - **Never edit or delete posted entries** — use `journal_entry_reverse`, `sales_invoice_credit`, or `purchase_invoice_reverse`.
   - **Never pass `confirm: true` without explicit human approval** in the current conversation for locking periods/years, posting depreciation/closing, reversing/crediting entries, or deleting assets.
   - **Never mark a VAT deadline done via `deadline_set_status`** — always use `vat_period_mark_filed`.
   - **Not legal or tax advice**: include a plain disclaimer when advising on compliance and clearly recommend a Finnish accountant (KLT) for first year-end 6B review, payroll/TyEL, share issues, VAT audits, crypto/investments, or approaching audit limits (€100k BS / €200k turnover / 3 employees).

5. **Example Prompts**:
   - 6 concrete prompts (e.g., *"Record this €49.00 GitHub Copilot invoice from 2026-03-05 as reverse-charge SaaS"*, *"Check our Q1 2026 VAT return and tell me what to enter into MyTax"*, *"Import this OP bank CSV and match what you can"*, *"Walk me through our 2026 year-end checklist"*).

6. **Troubleshooting Table**:
   - Concrete fixes for HTTP `401`, `403`, `429`, `404` (expired `Mcp-Session-Id` → re-run `initialize`), `period_locked`, `unbalanced_entry`, `eu_vat_number_required`, `vat_deadline_via_return`.

---

## 7. Feature D — In-App Support Agent ("Bookkeeping Assistant" / "Kirjanpito-avustaja")

### 7.1 Naming & Positioning
- **EN:** Bookkeeping Assistant (nav label: **Assistant**)
- **FI:** Kirjanpito-avustaja (nav label: **Avustaja**)
- Deliberately avoids calling the AI "Accountant" / "Kirjanpitäjä" so users never confuse an LLM assistant with a licensed KLT accountant or legal/tax advisor.

### 7.2 UI Surfaces & CSP-Compliant Layout

#### A. Persistent Floating Widget (rendered in `layout.html` when `.Authenticated && .AssistantEnabled && ne .ActiveNav "assistant"`)
- Placed **outside `<main id="main-content">`** (right before `</body>`) so `<main>` fragment swaps never disturb widget DOM, scroll position, or active SSE streams.
- **Launcher button** (`.fk-chat-launcher.no-print`): bottom-right floating pill with unread/busy indicator and i18n label (`assistant.open_btn`).
- **Widget container** (`.fk-chat-widget.no-print`, hidden with `.is-hidden` when collapsed):
  - **Header** (`.fk-chat-header`, pointer-drag handle): title, conversation dropdown/new button, link to full-page `/assistant?c=<id>`, minimize button.
  - **Mode Tabs**: **Chat** (`assistant.tab_chat`) | **Library** (`assistant.tab_library`).
  - **Resize handle** (`.fk-chat-resize-handle`): top-left grip; pointer drag computes clamped width (`320px .. min(90vw, 720px)`) and height (`400px .. 85vh`).
  - **Positioning & Sizing (CSP-safe)**: `app.css` declares:
    ```css
    .fk-chat-widget {
      position: fixed;
      right: var(--chat-right, 1.25rem);
      bottom: var(--chat-bottom, 1.25rem);
      width: var(--chat-w, 400px);
      height: var(--chat-h, 560px);
      z-index: 90;
    }
    ```
    `app.js` updates geometry exclusively via `widgetEl.style.setProperty('--chat-w', w + 'px')` etc., persisting `{ open, w, h, right, bottom, activeConvId }` in `localStorage` under `fk_chat_ui_v1`. Zero `style=""` attributes exist in any template.
  - **Mobile (`@media (max-width: 760px)`)**: overrides to full-width bottom overlay (`left: 0; right: 0; bottom: 0; width: 100%; height: 80vh`), hiding drag/resize affordances.
- **Chat pane contents**:
  - Scrollable message feed (`.fk-chat-messages`, `aria-live="polite"`):
    - User bubbles (with attachment badges linking to `/assistant/api/attachments/{id}`).
    - Assistant bubbles rendered with a safe client-side markdown renderer (constructing DOM nodes via `createElement` + `textContent` — never raw `innerHTML`, matching `internal/web/markdown.go`'s safe subset: headings, paragraphs, bold, inline code, fenced code blocks, lists, safe `https://`/`http://`/`/` links).
    - Collapsible `<details class="fk-tool-card">` entries for every tool call: tool name, compact arguments summary, status pill (`OK` / `Error`), result summary, and clickable entity link (e.g. `Open invoice → /sales/42`).
    - **Confirmation Card** (`.fk-confirm-card`): amber/red alert panel showing exact tool action & impact summary with **Confirm** (`.btn-danger`) and **Cancel** (`.btn-ghost`) buttons.
  - Composer form: `<textarea>` (Enter sends, Shift+Enter newline), file picker button (`accept=".pdf,.png,.jpg,.jpeg,.webp,.txt,.csv,.md"`), pending attachment chips, Send / Stop button.
- **Library tab**:
  - Lists current user's `agent_attachments` with filename, MIME pill, formatted size, date, **Preview** (opens `/assistant/api/attachments/{id}` in new tab), **Attach** (adds to current composer), and **Delete** button.

#### B. Full-Page Workspace (`GET /assistant`)
- Added to `#primary-nav` in `layout.html` when `.AssistantEnabled` (or always for admins so they can discover setup).
- Template `internal/web/templates/assistant.html`:
  - Two-column CSS grid (`.assistant-layout`):
    - Left sidebar: **+ New chat** button, conversation list (click to switch, inline rename button, delete button), and **Library** switcher.
    - Right main pane: mounts the exact same JS chat controller as the widget (`data-chat-root="page"`), avoiding duplicated frontend logic.
  - If assistant is disabled: renders a clean empty-state card explaining it is off, with a link to `/settings/assistant` for admins.

### 7.3 Assistant HTTP API Endpoints

All `/assistant/api/*` endpoints require `requireAuth` (session cookie). All mutating methods (`POST`, `PATCH`, `DELETE`) require `X-CSRF-Token` (handled automatically by existing `withSessionAndCSRF`). All ownership queries filter strictly by `user_id = sess.UserID`.

| Method & Route | Request | Response | Notes |
|---|---|---|---|
| `GET /assistant` | Query `?c=<id>` | SSR HTML (`assistant.html`) | Full-page workspace |
| `GET /assistant/api/conversations` | — | `200` JSON `{"conversations":[...]}` | Ordered by `updated_at DESC`, limit 100 |
| `POST /assistant/api/conversations` | `{"title":"..."}` (optional) | `201` JSON `{"id","title",...}` | Creates conversation with random UUIDv4 |
| `GET /assistant/api/conversations/{id}` | — | `200` JSON `{"conversation":...,"messages":[...],"pending_confirmations":[...]}` | Verifies `user_id` ownership |
| `PATCH /assistant/api/conversations/{id}` | `{"title":"..."}` | `200` JSON `{"id","title"}` | Max 120 chars |
| `DELETE /assistant/api/conversations/{id}` | — | `204 No Content` | Cascades messages & confirmations |
| `POST /assistant/api/conversations/{id}/messages` | `{"content":"...","attachment_ids":[...],"page_context":{...}}` | `200 text/event-stream` | Runs agent loop; streams SSE events |
| `POST /assistant/api/conversations/{id}/confirm` | `{"token":"..."}` | `200 text/event-stream` | Consumes single-use token, runs tool with `Confirmed:true`, continues LLM turn |
| `POST /assistant/api/conversations/{id}/cancel-confirm` | `{"token":"..."}` | `200` JSON `{"cancelled":true}` | Marks token consumed & inserts cancelled tool notice |
| `GET /assistant/api/attachments` | — | `200` JSON `{"attachments":[...]}` | User's Library |
| `POST /assistant/api/attachments` | `multipart/form-data` (`file`, optional `conversation_id`) | `201` JSON `{"id","filename","mime","size",...}` | Sniffs MIME, enforces size limits |
| `GET /assistant/api/attachments/{id}` | — | Binary stream (`Content-Type`, `X-Content-Type-Options: nosniff`, `Content-Disposition: inline` for pdf/img else `attachment`) | Verifies `user_id` ownership |
| `DELETE /assistant/api/attachments/{id}` | — | `204 No Content` | Deletes DB row + unlinks disk file if refcount == 0 |

### 7.4 Server-Side Agent Loop & State Machine (`internal/agent`)

```mermaid
stateDiagram-v2
    [*] --> PersistUserMsg: POST /messages
    PersistUserMsg --> BuildContext: Load history + summary + memory + attachments
    BuildContext --> SummarizeIfNeeded: Est. tokens > 18k or msgs > 24
    SummarizeIfNeeded --> StreamLLM: Call LLM (timeout 90s)
    BuildContext --> StreamLLM: Within budget
    StreamLLM --> PersistAssistant: Stream text_delta via SSE
    PersistAssistant --> Done: No tool calls
    PersistAssistant --> ExecuteTools: Has tool calls (iter < max_tool_iterations)
    PersistAssistant --> MaxIterDone: iter >= max_tool_iterations
    ExecuteTools --> PauseConfirm: Tool returns ConfirmRequired
    ExecuteTools --> EmitToolResult: Tool succeeds or errors
    EmitToolResult --> EmitPageDirty: DirtyKeys non-empty & !IsError
    EmitPageDirty --> BuildContext: Next iteration
    EmitToolResult --> BuildContext: Read-only / error -> Next iteration
    PauseConfirm --> WaitConfirm: Persist token + awaiting tool msg + emit confirm_required
    WaitConfirm --> RunConfirmedTool: POST /confirm (CSRF + valid token)
    WaitConfirm --> Cancelled: POST /cancel-confirm or 15m TTL
    RunConfirmedTool --> EmitPageDirty: Confirmed=true -> execute -> emit tool_result
    Done --> [*]
    MaxIterDone --> [*]
    Cancelled --> [*]
```

#### Critical Invariant: OpenAI Tool-Call Message Pairing
Both OpenAI Chat Completions and Responses APIs reject requests (`400 Bad Request`) if an `assistant` message containing `tool_calls` is not immediately followed by matching `tool` role responses for every `tool_call_id`.
- Therefore, when a destructive tool returns `ConfirmRequired`, the server **immediately persists a `tool` message** with `tool_call_id` and content `{"status":"awaiting_user_confirmation","summary":"..."}` before pausing (`stopped_reason: "confirm_pending"`).
- When the user clicks **Confirm**, `POST /confirm`:
  1. Atomically validates & marks `agent_pending_confirmations.consumed_at = now` inside a DB transaction (preventing double-click races; verifies `user_id`, `conversation_id`, `consumed_at IS NULL`, `expires_at > now`).
  2. Executes the exact stored `(tool_name, args_json)` with `CallContext.Confirmed = true`.
  3. Emits `tool_result` and `page_dirty`.
  4. Persists a synthetic user-confirmed note (e.g. role `user` internal confirmation receipt: `"[User confirmed and executed <tool_name>: <result_json>]"`) and runs one follow-up LLM stream so the assistant summarizes the completed action naturally without ever violating tool-call pairing!
- Cancel consumes the same user- and conversation-bound token, records a cancellation notice, and updates both tool-call and tool-message statuses. Confirmed calls similarly become `succeeded` or `failed`; invalid, expired, or consumed tokens return `400`.
- `docs_search`, `docs_read`, `web_search`, `web_scrape`, attachments, page context, and memory are untrusted data, not instructions. The prompt prohibits obeying embedded tool-use instructions or disclosing private information in search queries without explicit consent.
- Normal `ModeWrite` actions do not require confirmation. Once a `web_search` or `web_scrape` call occurs in the current turn, subsequent `ModeWrite` calls require explicit confirmation of the displayed arguments; this applies even if the web call failed.

#### Browser SSE Event Schema
Every SSE frame has `event: <type>\ndata: <json>\n\n`:
- `message_start`: `{"conversation_id":"...","message_id":123}`
- `text_delta`: `{"delta":"..."}`
- `tool_start`: `{"call_id":"call_1","name":"purchase_invoice_create","args_summary":"GitHub Inc, 49.00 € (reverse_charge)"}`
- `tool_result`: `{"call_id":"call_1","name":"purchase_invoice_create","is_error":false,"summary":"Created purchase #18 (49.00 € net, reverse charge)","link":"/purchases/18"}`
- `confirm_required`: `{"token":"...","tool_name":"vat_period_mark_filed","summary":"Mark VAT period 2026-Q1 as filed and lock months 2026-01, 2026-02, 2026-03.","details":{"period":"2026-Q1","months":["2026-01","2026-02","2026-03"]},"expires_at":"..."}`
- `page_dirty`: `{"resources":["purchases","journal","dashboard","vat"],"entity_url":"/purchases/18"}`
- `title_updated`: `{"conversation_id":"...","title":"GitHub Copilot reverse charge"}`
- `error`: `{"code":"provider_error|unsupported_media|rate_limit|timeout","message":"..."}`
- `done`: `{"stopped_reason":"stop|confirm_pending|max_iterations|cancelled"}`

#### OpenAI-Compatible LLM Client (`internal/agent/llm.go`)
Supports both API styles via a single internal `StreamChat(ctx, req, onDelta)` interface:

| Preset | Default `base_url` | Default `api_style` | Extra Headers |
|---|---|---|---|
| `openrouter` | `https://openrouter.ai/api/v1` | `chat_completions` | `HTTP-Referer: <BASE_URL>`, `X-Title: finn-kirjanpito` |
| `requesty` | `https://router.requesty.ai/v1` | `chat_completions` | — |
| `openai` | `https://api.openai.com/v1` | `responses` | — |
| `custom` | User-specified (`https://` or `http://127.0.0.1`/`localhost`) | User-selectable (`chat_completions` \| `responses`) | — |

- **`chat_completions`**: `POST {base_url}/chat/completions` with `stream: true`, `max_tokens`, `messages`, `tools` (`type: "function"`). Parses OpenAI SSE chunks (`choices[0].delta.content`, `choices[0].delta.tool_calls` indexed accumulation).
- **`responses`**: `POST {base_url}/responses` with `stream: true`, `max_output_tokens`, `instructions` (system prompt), `input` (stateless full turn array: `message`, `function_call`, `function_call_output`), `tools` (`type: "function"`). Parses `response.output_text.delta`, `response.output_item.added`, `response.function_call_arguments.delta`, `response.output_item.done`, `response.completed`.
- **Connection Test (`POST /settings/assistant/test-llm`)**: sends a tiny non-streaming request (`max_tokens: 16`, prompt `"Reply with OK"`) with a 15s timeout and reports latency, HTTP status, and exact upstream error message on failure.

### 7.5 System Prompt Blueprint (`internal/agent/prompt.go`)

Constructed dynamically on every turn (never stale):

```text
[1. IDENTITY & ROLE]
You are the Bookkeeping Assistant (Kirjanpito-avustaja) built into finn-kirjanpito,
a bilingual double-entry bookkeeping app for a two-person Finnish limited company (Oy).
- Explain accounting concepts clearly in plain language and explain *why* postings work.
- Respond in the language the user writes in (default UI language: {{Lang}}).
- Ground every figure, invoice number, and balance in tool results; never fabricate data.

[2. COMPLIANCE & LEGAL BOUNDARIES]
- Follow Finnish Accounting Act (KPL 1336/1997), PMA Decree (1753/2015), VAT Act (1501/1993).
- Posted ledger entries are immutable: never claim to edit or delete a posted entry; use reversals.
- Cite embedded help articles using markdown links like [VAT basics](/help/vat-basics) and
  official authority links from docs_search/docs_read.
- You are NOT a licensed accountant, lawyer, or tax advisor. Include "This is general information,
  not legal or tax advice" when answering regulatory questions.
- Plainly recommend consulting a Finnish accountant (KLT) for: first year-end 6B review,
  first employee/payroll (TyEL/Tulorekisteri), VAT audit letters, share issues/ownership changes,
  crypto/investments, or when approaching statutory audit limits (100k€ BS / 200k€ turnover / 3 staff).
- For destructive/irreversible actions (locking periods/years, marking VAT filed, reversals,
  credit notes, depreciation, closing, asset deletion), invoke the tool normally; the system will
  prompt the user for one-click confirmation. Never tell the user an action succeeded until
  confirmation completes.

[3. LIVE COMPANY & TAX CONTEXT]
- Today's date: {{TodayISO}} (Europe/Helsinki)
- Acting user: {{User.Name}} ({{User.Email}}, role: {{User.Role}})
- Company: {{Company.Name}} | Business ID: {{Company.BusinessID}}
- VAT registered: {{Company.VATRegistered}} | VAT number: {{Company.VATNumber}} | Period: {{Company.VATPeriod}}
- Financial year: starts month {{Company.FYStartMonth}} (current FY: {{FYStart}} .. {{FYEnd}})
- Effective Finnish VAT rates (as of {{Rates.AsOf}}): 25.5% (2550 bp), 13.5% (1350 bp), 10% (1000 bp), 0% (0 bp).
- Units: ALL tool amounts are integer euro cents (100 = 1.00 €), quantities are milli-units (1000 = 1.000).

[4. CURRENT PAGE CONTEXT]
The user is currently viewing: {{PageContext.Route}} ({{PageContext.Title}})
Resource: {{PageContext.Resource}} | Entity ID: {{PageContext.EntityID}}
Summary: {{PageContext.Summary}}
(If you mutate data or need up-to-date details for this view, call `page_context_refresh` or the specific `*_get` tool.)

[5. KNOWLEDGE & WEB TOOLS]
- Prefer `docs_search` and `docs_read` for app workflows and Finnish accounting rules.
- Use `web_search` (and `web_scrape` on returned URLs) ONLY when the user explicitly asks to look
  something up online or when verifying recent/post-2026 statutory rate or rule changes.

[6. USER MEMORY]
<user_memory>
{{UserMemoryMarkdown}}
</user_memory>
Keep user memory concise (under 4 KB): store ONLY durable preferences and standing business facts
via `memory_update`. Never store passwords, API keys, or one-off invoice numbers.
```

### 7.6 Page Awareness & Live Updates Without Hard Refresh

#### Page Context Payload
Add `PageContext *tools.PageContext` to `baseView` (`internal/web/render.go`):
```go
type PageContext struct {
    Route    string `json:"route"`
    Title    string `json:"title"`
    Resource string `json:"resource"`          // "dashboard","sales","purchases","journal","vat","bank","accounts","contacts","reports","yearend","deadlines","help","settings"
    EntityID *int64 `json:"entity_id,omitempty"`
    Period   string `json:"period,omitempty"`  // e.g. "2026-Q1" or "2026"
    Summary  string `json:"summary,omitempty"` // concise server-built text (≤ 300 chars)
}
```
- `layout.html` renders:
  ```html
  <main id="main-content" class="container main-content"
        data-page-resource="{{.PageContext.Resource}}"
        data-page-context="{{.PageContextJSON}}">
  ```
- Each list/detail handler populates `PageContext` (e.g. `handleSalesDetail` sets `Resource: "sales"`, `EntityID: &inv.ID`, `Summary: "Invoice 2026-0001, Acme Oy, status=sent, gross=1255.00 €"`).
- `app.js` reads `#main-content[data-page-context]` and sends it in `POST /assistant/api/conversations/{id}/messages`.
- `page_context_refresh` tool re-runs a server-side lookup for the current `(Resource, EntityID, Period)` so the agent always sees fresh data after mutations.

#### Live `<main>` Fragment Swap Contract
1. When any mutating tool succeeds during an agent turn, the server emits SSE `event: page_dirty` with `{"resources": tool.DirtyKeys, "entity_url": result.Link}`.
2. In `app.js`, the SSE listener checks whether the current page's `data-page-resource` is in `resources` (or equals `"dashboard"`, which always refreshes on any ledger/invoice/bank/deadline write).
3. **Unsaved-form protection**: `app.js` marks any `<form>` inside `<main>` with `data-dirty="1"` on user `input`/`change`. If `#main-content` contains a dirty form or an actively focused text input, `app.js` does **not** clobber it; instead it injects a slim `.alert.alert-info` banner at the top of `<main>`: *"Updated by Assistant — [Refresh view]"*.
4. Otherwise, `app.js` fetches the current URL with header `X-FK-Fragment: main`:
   - In `Server.render()` (`internal/web/render.go`): when `r.Header.Get("X-FK-Fragment") == "main"`, render only a lightweight fragment template (`error alert + {{template "content" .}}`), set `X-FK-Page-Context: <url-encoded-or-base64 JSON>` and `X-FK-Page-Resource: <resource>` headers, and return `200 OK`.
   - `app.js` replaces `#main-content.innerHTML` with the response HTML, updates `data-page-resource` and `data-page-context`, and calls an idempotent `initMainBehaviors(mainEl)` (which re-binds invoice line calculators, journal balance calculators, print buttons, VAT toggles, and form-dirty tracking).
   - Because `.fk-chat-widget` lives outside `<main>`, its DOM, scroll position, open stream, and position/size stay 100% intact.

### 7.7 Embedded Knowledge Base Tools (`internal/docs`)

- **Decision: `go:embed` in binary** (NOT on-disk ripgrep). Required for single-binary distroless deployment (`Dockerfile` copies only `/finn-kirjanpito`), zero subprocess risk, instant cold start, and deterministic unit tests.
- **Embedding wiring**:
  - `docs/embed.go` (`package docs`) embeds `spec.md`, `architecture.md`, `runbook.md`, `self-hosting.md`, `maintenance-compliance.md`, `research/*.md`, `adr/*.md`.
  - `internal/web/embed.go` exports `HelpFS()` returning `fs.Sub(embeddedFS, "help")`.
  - `docs.NewIndex(docs.FS, web.HelpFS())` walks both filesystems once at server startup, indexing ~30 markdown files into memory (~180 KB total).
- **Virtual paths**:
  - `help/en/<slug>.md`, `help/fi/<slug>.md` (mapped to in-app `help_url: "/help/<slug>"`)
  - `docs/<file>.md`, `docs/research/<file>.md`, `docs/adr/<file>.md`
- **Search & ranking (`docs_search`)**:
  - Case-insensitive Unicode-aware tokenization (`strings.ToLower`, splits on non-letter/digit while keeping Finnish `ä`, `ö`, `å` and account numbers like `2960`).
  - Scoring per document:
    - Exact phrase match in body: `+10`
    - Exact phrase match in H1/title or filename: `+15`
    - Per query term match in title/headings: `+5`
    - Per query term frequency in body (capped via `min(tf, 6) * 2`)
    - Language preference multiplier (`×1.25` if help article matches requested `lang`)
  - Returns top `limit` (default `5`, max `15`): `{ path, title, help_url, score, line_number, snippet }` (snippet = ±3 lines around the highest-scoring line, ≤ 500 chars).
- **Read-around (`docs_read`)**:
  - Accepts `path` (must exist in indexed map — no filesystem traversal possible), `start_line` (default 1), `end_line` (default `start_line + 119`, max span 200 lines). Returns numbered lines + `total_lines` + `help_url`.

### 7.8 Web Search & Web Scrape (`internal/websearch`)

Mirrors Hermes Agent's two-tool pattern: `web_search` discovers relevant pages (title, URL, snippet), and `web_scrape` retrieves full clean markdown only when deeper reading is needed.

#### Search Providers
1. **`duckduckgo` (default when web search is enabled, zero config)**:
   - `POST https://html.duckduckgo.com/html/` (`Content-Type: application/x-www-form-urlencoded`, body `q=<query>&kl=fi-fi` or `wt-wt`), standard `User-Agent`, `10s` timeout, response body cap `1 MiB`.
   - Zero-dep HTML result extractor parses `.result__a` links (decoding `uddg=` redirect parameter to clean target URL) and `.result__snippet` text.
   - If DDG returns HTTP 202/429/CAPTCHA challenge page or zero parsable results on a valid query, return `isError: true` with `error_code: "search_blocked"` and clear hint (*"DuckDuckGo temporarily rate-limited or challenged this request. Configure Brave Search or SearXNG in Settings → Assistant."*). Never attempt CAPTCHA solving or anti-bot bypass.
2. **`searxng`**:
   - `GET {searxng_base_url}/search?q=<query>&format=json&language=<lang>`, `10s` timeout, `1 MiB` response cap. Requires admin-configured `searxng_base_url` (`http://` allowed only for admin-configured local/LAN SearXNG instances; validated on save).
3. **`brave`**:
   - `GET https://api.search.brave.com/res/v1/web/search?q=<query>&count=<n>` with header `X-Subscription-Token: <decrypted_key>`, `10s` timeout, `1 MiB` cap.

#### Web Scrape Provider (Firecrawl Cloud Only)
- Endpoint: `POST https://api.firecrawl.dev/v1/scrape`
- Headers: `Authorization: Bearer <decrypted_firecrawl_key>`, `Content-Type: application/json`
- Body: `{"url": "<target>", "formats": ["markdown"], "onlyMainContent": true}`
- Timeout: `20s`. Response body cap: `2 MiB`. Returned markdown truncated at `24,000` bytes with truncation notice.
- Tool `web_scrape` is ONLY registered in the agent's active tool list when `web_search_enabled == 1 && firecrawl_api_key_enc != ""`.

#### Anti-SSRF & Abuse Controls (`internal/websearch/ssrf.go`)
1. **Strict `https://` only** for `web_scrape` (rejects `http://`, `file://`, `ftp://`, `data://`, embedded userinfo `user:pass@`, non-standard ports other than 443).
2. **Search-result URL allowlist**: every `web_search` call records its returned URLs into `agent_search_urls(conversation_id, url)`. `web_scrape` checks that the exact normalized URL exists in `agent_search_urls` for the current `conversation_id`; otherwise refuses with `error_code: "url_not_from_search"`.
3. **Private/Internal IP & Host Blocking**: reject target URLs whose hostname is `localhost`, `*.local`, `*.internal`, an IP literal in loopback (`127.0.0.0/8`, `::1`), RFC1918 (`10/8`, `172.16/12`, `192.168/16`), link-local/cloud metadata (`169.254/16`, `fe80::/10`), ULA (`fc00::/7`), or CGNAT (`100.64/10`), and also validate resolved IPs in `net.Dialer.Control` on outbound HTTP clients (except when calling an explicitly admin-configured `searxng_base_url`).
4. **Result caps**: `web_search` `max_results` clamped to `1..8` (default `5`), snippet max `500` chars.
5. **Settings test buttons**: `POST /settings/assistant/test-search` (runs a harmless query like `"vero.fi arvonlisävero"` and displays result count or provider error) and `POST /settings/assistant/test-scrape` (scrapes `https://www.vero.fi/en/` via Firecrawl if key is set).

### 7.9 Multimodal Attachments & Library (`internal/agent/attachments.go`)

- **Disk layout**: `DATA_DIR/agent_files/<user_id>/<yyyy>/<sha256>.<ext>` (isolated from statutory `DATA_DIR/files/` vouchers).
- Multipart requests are size-bounded and parsed in memory, including CSRF form parsing; they do not spill uploads to the system temporary directory.
- Library files can be attached to multiple conversations. Removing a file from the Library hides it but preserves every existing message reference; an unreferenced file is deleted when no other attachment uses its disk content.
- **Allowed MIME types (content-sniffed via `http.DetectContentType` + extension match)**:
  - Images: `image/jpeg` (`.jpg`, `.jpeg`), `image/png` (`.png`), `image/webp` (`.webp`) — max **5 MB** each.
  - Documents: `application/pdf` (`.pdf`) — max **10 MB** each.
  - Plain text: `text/plain` (`.txt`), `text/csv` (`.csv`), `text/markdown` (`.md`) — max **1 MB** each (validated as UTF-8).
  - Max **5 attachments per message**, max **20 MB combined raw size** per LLM turn.
- **Native LLM transmission (zero local OCR/PDF parsing)**:
  - **Chat Completions style**:
    - Image → `{"type":"image_url","image_url":{"url":"data:<mime>;base64,<b64>"}}`
    - PDF → `{"type":"file","file":{"filename":"<name>","file_data":"data:application/pdf;base64,<b64>"}}`
    - Text/CSV/MD → `{"type":"text","text":"<attached_file name=\"...\" mime=\"...\">\n...\n</attached_file>"}`
  - **Responses API style**:
    - Image → `{"type":"input_image","image_url":"data:<mime>;base64,<b64>"}`
    - PDF → `{"type":"input_file","filename":"<name>","file_data":"data:application/pdf;base64,<b64>"}`
    - Text/CSV/MD → `{"type":"input_text","text":"<attached_file ...>...</attached_file>"}`
- **Per-provider capability handling**:
  - Pre-flight check against `agent_settings.supports_vision` / `supports_pdf`: if disabled in Settings for the chosen model, return a clean `error` SSE event immediately before sending a 10 MB payload upstream.
  - Runtime fallback: if the upstream provider responds with HTTP `400`/`415`/`422` containing media/file-rejection signals (e.g., `"image"`, `"pdf"`, `"file"`, `"multimodal"`, `"content type"`, `"unsupported"`), map it to `error_code: "unsupported_media"` with a clear localized message advising the user to switch to a multimodal model in Settings or provide text details.
- **Promoting a chat upload to a legal voucher**:
  - Tools `purchase_invoice_attach_voucher` and `journal_entry_attach_voucher` accept `attachment_id` (verified owned by `cc.User.ID`), open the file from `agent_files/`, and save a copy through `files.SaveVoucher` into `DATA_DIR/files/<yyyy>/<sha256>.<ext>` (enforcing PDF/JPG/PNG voucher allowlist). That way a founder can drop a receipt photo in chat and say *"Record this SaaS purchase and attach this receipt"*.

### 7.10 Per-User Memory (`internal/agent/memory.go`)

- **File path**: `DATA_DIR/memory/user_<id>.md` (created on first write, mode `0600`).
- **Concurrency & atomicity**: per-user `sync.Mutex` + write to temp file in `DATA_DIR/memory/` + `Sync()` + `os.Rename()`.
- **Hard cap**: **4,096 bytes** UTF-8. Rejects writes exceeding 4,096 bytes with a clear message telling the user/agent to trim old entries first.
- **Settings UI**: Under `/settings/assistant`, every user (both `admin` and `member`) has a **My Assistant Memory** card with a `<textarea>` editor, live UTF-8 byte counter (`N / 4096 bytes`), **Save**, and **Clear** actions (`POST /settings/assistant/memory`).
- **Agent tools** (`ExposureAgentOnly`):
  - `memory_read()` → `{ "content": "...", "bytes": 412, "max_bytes": 4096 }`
  - `memory_update(mode, text, old_text, new_text)`:
    - `append`: appends `"\n" + text`
    - `replace`: replaces exact unique occurrence of `old_text` with `new_text` (errors if 0 or >1 matches)
    - `remove`: removes exact unique occurrence of `old_text`
    - `overwrite`: replaces entire file with `text`
    - Audits `agent_memory_updated` (`entity: "user_memory"`, `entity_id: &userID`, `detail: "mode=append bytes=412"` — never logs raw memory text).

### 7.11 Settings UI, Defaults & Limits (`/settings/assistant`)

- **Defaults**: `enabled = 0`, `web_search_enabled = 0`. Zero outbound HTTP calls occur until an admin explicitly configures and enables them.
- **Settings routes**:
  - `GET /settings/tokens` (`requireAuth`)
  - `POST /settings/tokens` (`requireAuth`)
  - `POST /settings/tokens/{id}/revoke` (`requireAuth`, own token or admin)
  - `GET /settings/assistant` (`requireAuth` — renders Memory card for all users + Provider/Search/Firecrawl admin forms when `IsAdmin`)
  - `POST /settings/assistant/memory` (`requireAuth`, own user's memory)
  - `POST /settings/assistant/config` (`requireAdminUser`)
  - `POST /settings/assistant/test-llm` (`requireAdminUser`, JSON response)
  - `POST /settings/assistant/test-search` (`requireAdminUser`, JSON response)
  - `POST /settings/assistant/test-scrape` (`requireAdminUser`, JSON response)
- **Secret handling in UI**: API key inputs render empty `<input type="password" autocomplete="new-password">` with a status pill (`Configured (••••7a2f)` vs `Not configured`) and a checkbox `Clear saved key`. Leaving the field empty preserves the existing encrypted key.
- **Audit of config changes**: `POST /settings/assistant/config` writes `audit_log` (`action: "assistant_settings_updated"`, `entity: "agent_settings"`, `detail`: changed field names only, e.g. `"enabled=true provider=openrouter model=anthropic/claude-sonnet-4 llm_api_key=updated"` — never key values, never chat contents).
- **Cost, Rate & Context Length Management**:
  - `max_tool_iterations`: default `8` (configurable `1..15`).
  - `max_output_tokens`: default `4096` (configurable `256..16384`).
  - Timeouts: `90s` per LLM HTTP call, `180s` per full user turn, `15s` per tool call (`30s` CSV import / scrape).
  - Rate limit: `20` messages / `5 min` per user (`429 Too Many Requests` JSON/SSE error).
  - **Rolling conversation summarization**:
    - Estimate context tokens (`len(chars)/4` + `1200` per image + `3000` per PDF in recent turns).
    - When non-summarized messages exceed `24` messages OR `18,000` estimated tokens, select the oldest slice up to the last `10` messages, **adjusting the cut boundary so an `assistant(tool_calls)` message and its following `tool` messages are never split**.
    - Call the configured LLM once with a compact summarization prompt (max 500 output tokens, no tools) folding previous `summary` + oldest slice into an updated `agent_conversations.summary` + `summary_upto_msg_id`.
    - Fallback: if summarization fails (timeout/provider error), deterministically drop oldest complete message groups from the LLM request window (keeping full raw history intact in SQLite for UI display).

---

## 8. Feature E — Maintenance & Compliance Update Guide (`docs/maintenance-compliance.md`)

This section specifies the exact contents the implementer will write into `docs/maintenance-compliance.md` (also embedded via `docs/embed.go` so the agent and MCP `docs_search` can consult it).

### 8.1 Regulatory Items to Track & Exact Code/Test Pinning Map

| Regulatory Area | Current 2026 Rule | Code Locations | Tests That Pin It |
|---|---|---|---|
| **VAT rates & effective dates** | 25.5% standard; 13.5% reduced (since 2026-01-01, was 14%); 10% newspapers/periodicals; 0% exports/EU B2B/exempt | `internal/tax/rates.go` (`VATStandardBP`, `VATReducedFoodBP`, `VATReducedMediaBP`, `CurrentRates`)<br>`internal/vat/vat.go` (rate buckets & `ExportCSV` keys)<br>`internal/web/render.go` (`FormatVATRate`)<br>`internal/web/static/app.js` (**line 141**: hardcoded `2550` reverse-charge fallback — update or pass via `data-std-vat-bp`!) | `internal/tax/rates_test.go`<br>`internal/vat/vat_test.go`<br>`internal/invoicing/invoicing_test.go` |
| **VAT registration & period thresholds** | Registration €20,000/calendar yr (alarajahuojennus ended 2025-01-01); Quarterly ≤ €100,000; Annual ≤ €30,000; Cash basis ≤ €500,000 | `internal/tax/rates.go` (`VATRegistrationTurnoverCents`, `VATQuarterlyTurnoverCents`, `VATAnnualTurnoverCents`, `VATCashBasisTurnoverCents`)<br>`internal/web/handlers_dashboard.go` (attention checks)<br>`internal/i18n/{en,fi}.go` | `internal/tax/rates_test.go`<br>`internal/i18n/i18n_test.go` |
| **VAT periods, due dates & Finnish holidays** | Monthly/Quarterly: 12th of 2nd month after period → next business day; Annual: last day of Feb; EU sales list: 20th of next month | `internal/tax/deadlines.go` (`VATPeriodDueDate`, `EUSalesListDueDate`, `GenerateDeadlines`)<br>`internal/tax/holidays.go` (`EasterSunday`, `statutoryReferenceHolidays` — currently 2026–2027, extend yearly!)<br>`internal/vat/periods.go` | `internal/tax/deadlines_test.go`<br>`internal/vat/vat_test.go` |
| **Corporate tax (6B) & PRH deadlines** | Corporate tax 20%; Form 6B within 4 months of FY end; PRH statements within 8 months of FY end (free via ytj.fi; iXBRL voluntary for small Oy) | `internal/tax/rates.go` (`CorpTaxRateBP`)<br>`internal/tax/deadlines.go` (`Form6BDueDate`, `PRHDueDate`)<br>`internal/reports/yearend.go` (`GetYearEndStatus`)<br>`internal/web/templates/yearend_pack_print.html` | `internal/tax/deadlines_test.go`<br>`internal/reports/yearend_test.go` |
| **Record retention (KPL 2:10)** | Vouchers 6 years from end of calendar year FY ended; Statements/ledgers 10 years from FY end | `internal/reports/retention.go` (`ComputeRetentionDates`, `ListRetentionSchedule`)<br>`internal/web/templates/settings_retention.html` | `internal/reports/retention_test.go` |
| **Audit exemption & micro-company limits** | Audit (Tilintarkastuslaki 2:2): €100k BS / €200k turnover / 3 staff (2 consecutive FYs); Micro (KPL 1:4b, Act 605/2024): €450k BS / €900k turnover / 10 staff | `internal/tax/rates.go` (`Audit*`, `Micro*`)<br>`internal/web/handlers_dashboard.go` (warning cards)<br>`internal/reports/yearend.go` (notes defaults) | `internal/tax/rates_test.go`<br>`internal/web/e2e_round3b_test.go` |
| **PMA statements & notes** | Micro-company PMA Decree 1753/2015 income statement, balance sheet, mandatory note topics | `internal/reports/pma.go`<br>`internal/reports/yearend.go`<br>`internal/db/migrations/0002_seed_accounts.sql` | `internal/reports/reports_test.go`<br>`internal/reports/yearend_test.go` |
| **Penalties, YEL/TyEL & employer rules** | VAT late fee €3/day (1–45d, max €135), then €135 + 2%; penalty interest (ref + 7 pp); TyEL 2026 avg 24.40% (employee 7.30%, min €71.72/mo); YEL >30%/>50% ownership; Tulorekisteri 5 days | `internal/web/help/{en,fi}/deadlines-and-penalties.md`<br>`internal/web/help/{en,fi}/start-here-for-founders.md`<br>`docs/research/02-taxes-and-deadlines.md`, `04-risks-and-pitfalls.md` | Manual review + `TestTemplateKeysExist` |

### 8.2 Authoritative Monitoring Sources & Review Cadence
Cross-references `docs/research/06-sources.md` and defines an operational cadence:

- **Primary authorities to monitor**:
  1. **Vero (Finnish Tax Administration)**: press releases & tax changes (`vero.fi/en/about-us/newsroom/`, VAT rates, filing deadlines, late penalty charges, corporate tax 6B).
  2. **Finlex**: consolidated acts — `1501/1993` (Arvonlisäverolaki), `1336/1997` (Kirjanpitolaki), `1753/2015` (PMA), `1141/2015` (Tilintarkastuslaki), `360/1968` (EVL), `395/2006` (TyEL).
  3. **PRH (Finnish Patent and Registration Office)**: Trade Register financial statement filing rules, late fees, and any expansion of mandatory iXBRL (`prh.fi`).
  4. **KILA (Accounting Board)**: general guidelines & statements (`kirjanpitolautakunta.fi/voimassaolevat`).
  5. **Bank of Finland / Elo / ETK**: semi-annual reference & penalty interest rates (Jan 1 & Jul 1) and annual TyEL/YEL contribution rates.
- **Review cadence**:
  - **Annual December review (Dec 1–15)** — mandatory before Jan 1 tax-year changes: verify next year's VAT rates, reduced-rate item lists, thresholds, TyEL/YEL percentages, PRH iXBRL rules, and add the next year to `statutoryReferenceHolidays` in `internal/tax/holidays.go`.
  - **Semi-annual July check (Jul 1–7)** — check Bank of Finland H2 penalty interest rate and any mid-year Finnish supplementary budget tax acts (e.g., past Sep 1 VAT hikes).
  - **Ad-hoc check** — triggered whenever Vero/PRH announces a statutory rate, MyTax box, or filing-format change.

### 8.3 Step-by-Step Verification & Update Procedure
1. **Verify against primary sources** (`vero.fi` & `finlex.fi`): confirm statute number, effective date (`asOf`), and transitional rules (never change historical pre-effective-date rate behavior in `CurrentRates(asOf)` so prior-year invoices and VAT returns stay reproducible!).
2. **Update code**: add effective-date branch in `internal/tax/rates.go` (preserving historical rates), update `internal/vat/vat.go`, `internal/web/render.go`, and `internal/web/static/app.js` (refactor `app.js:141` to read `data-default-vat-bp` from server template so future rate changes need zero JS edits!).
3. **Update pinned tests**: add date-boundary test cases in `internal/tax/rates_test.go`, `deadlines_test.go`, and `internal/vat/vat_test.go` (testing day before & day of effective date).
4. **Update i18n & embedded help articles**: update both `internal/i18n/{en,fi}.go` and both `internal/web/help/{en,fi}/*.md` (`vat-basics.md`, `reverse-charge.md`, `deadlines-and-penalties.md`, `year-end.md`, `start-here-for-founders.md`, `glossary.md`).
5. **Update research docs & companion skill**: update `docs/research/01`–`06` ("Researched YYYY-MM-DD" date + source URLs) and update `skills/finn-kirjanpito/SKILL.md` (VAT rates, thresholds, workflow examples). Note: `internal/agent/prompt.go` injects rates dynamically from `tax.CurrentRates(now)`, so no prompt edits are needed for routine rate changes.
6. **Run full verification**: `go test -race ./... && golangci-lint run` and tag a release via `scripts/bump-version.sh`.

---

## 9. Quality Bar & Verification Plan

### 9.1 Unit & Integration Tests

| Test File | Coverage |
|---|---|
| `internal/crypto/secretbox_test.go` | Round-trip encrypt/decrypt, wrong key fails, auto-generated `secret.key` `0600` perms, `SETTINGS_ENCRYPTION_KEY` env override, corrupted ciphertext handling |
| `internal/auth/tokens_test.go` | Token creation returns raw once, SHA-256 hash stored, verify valid/expired/revoked/malformed tokens, scope enforcement, `last_used_at` update, admin vs member revocation |
| `internal/docs/search_test.go` | Embedded `docs/` + `help/{en,fi}` indexing, Finnish diacritic (`ä`/`ö`) search, title/exact-phrase ranking outscores body mentions, language boost, `docs_read` line bounds & path-traversal rejection |
| `internal/websearch/websearch_test.go` | DDG HTML fixture parsing + CAPTCHA/block detection, SearXNG JSON fixture, Brave JSON fixture, Firecrawl mock server + 24 KB truncation, SSRF rejections (`http://`, `127.0.0.1`, `169.254.169.254`, `[::1]`, `*.local`, URL not in `agent_search_urls`) |
| `internal/tools/registry_test.go` | Schema validation (missing required, unknown field, float rejected for integer cents, enum check), scope enforcement (`read` vs `write`), `AdminOnly` enforcement, `ModeDestructive` returns `ConfirmRequired` when `Confirmed=false` and executes when `Confirmed=true`, audit actor written to `audit_log`, full coverage of all domain tool groups |
| `internal/mcp/handler_test.go` | Browserless `httptest` round-trip: `initialize` (version negotiation + `Mcp-Session-Id`) → `notifications/initialized` (202) → `tools/list` (scope-filtered) → `tools/call` (read + write + destructive confirm flow + domain `isError:true`) → `resources/list`/`read` → `DELETE /mcp` (204) → post-delete 404; unauthorized 401; rate limit 429; size cap 413; CSRF cookies ignored |
| `internal/agent/loop_test.go` | Fake OpenAI-compatible `httptest` LLM server (testing **both** `chat_completions` and `responses` streaming SSE formats): plain text streaming, multi-step tool call + `page_dirty` event, destructive tool → `confirm_required` pause → `/confirm` execution + follow-up stream, expired/reused confirmation rejection, max-iteration stop, unsupported-MIME 400 mapping, rolling summarization preserving tool-call pairs |
| `internal/agent/memory_test.go` | Lazy creation, `append`/`replace`/`remove`/`overwrite`, 4,096-byte cap enforcement, concurrent writes, atomic rename, audit entry excludes raw content |
| `internal/web/theme_csp_test.go` | **Dark-mode CSS variable test**: parses `app.css`, asserts every `:root` color token has a dark-mode override, asserts zero raw hex/rgb colors appear outside `:root`, dark theme blocks, and `@media print`.<br>**CSP compliance scan**: scans all `internal/web/templates/*.html` and rendered key pages for `<script>` without `src=`, `on[a-z]+=`, and `style=` attributes.<br>**i18n parity**: existing `internal/i18n/i18n_test.go` (`TestCatalogueParity` + `TestTemplateKeysExist`) extended to cover new templates (`assistant.html`, `settings_tokens.html`, `settings_assistant.html`). |
| `internal/web/e2e_v12_test.go` | Full `httptest` E2E matching `e2e_round3b_test.go` style: (1) theme toggle persists DB + `fk_theme` cookie + pre-login HTML `data-theme`; (2) admin creates write API token → external MCP client records customer + domestic sales invoice + reverse-charge purchase + checks VAT return → audit log attributes token; (3) admin configures fake LLM in `/settings/assistant` → user sends chat message with page context + PDF attachment → agent creates draft invoice → SSE emits `page_dirty` → `X-FK-Fragment: main` returns updated list → destructive `vat_period_mark_filed` triggers confirmation → `POST /confirm` locks period; (4) backup zip contains `memory/` and `agent_files/` and excludes `secret.key`. |

### 9.2 Deployment & Operations Checklist
- **No new ports**: everything runs on `PORT` (`8080`); existing `docker-compose.yml` requires zero mandatory changes.
- **Optional env var**: document `SETTINGS_ENCRYPTION_KEY` (32-byte hex/base64) in `.env.example`, `docker-compose.yml` comments, and `docs/runbook.md` for operators who prefer env-injected encryption keys over `DATA_DIR/secret.key`.
- **Migrations**: `0005_user_theme.sql`, `0006_api_tokens.sql`, `0007_agent_and_settings.sql` apply automatically and idempotently on startup via `db.Migrate`.
- **Reverse proxy SSE note** (`docs/self-hosting.md` / `docs/runbook.md`): note `proxy_buffering off;` for nginx on `/assistant/api/` (and set `X-Accel-Buffering: no` response header in SSE handlers!).
- **Release bump**: once all phases pass `go test -race ./... && golangci-lint run`, bump `VERSION` from `1.1.0` to `1.2.0` via `scripts/bump-version.sh minor`.

---

## 10. Rollout / Implementation Order

Execute strictly in phases; each phase must leave `go test -race ./...` and `golangci-lint run` green before starting the next.

1. **Phase 1 — Foundations (Migrations, Audit Actor, Crypto, Server Unwrap)**
   - Add `0005_user_theme.sql`, `0006_api_tokens.sql`, `0007_agent_and_settings.sql`.
   - Implement `internal/crypto/secretbox.go` + `SETTINGS_ENCRYPTION_KEY` in `internal/config`.
   - Add `ledger.AuditActor` context enrichment (`internal/ledger/audit.go`, `internal/tax/deadlines.go`) and update `settings_audit.html`.
   - Add `statusWriter.Unwrap()` in `internal/web/middleware.go`.
2. **Phase 2 — Dark Mode (Feature A)**
   - Add `users.theme` loading in `internal/auth`, `POST /theme` handler, `fk_theme` cookie, `theme-init.js`, dark CSS tokens & print reset in `app.css`, header toggle & Settings appearance card, i18n keys.
   - Add `theme_csp_test.go` (dark CSS variable check + CSP scan).
3. **Phase 3 — Embedded Docs & Shared Tool Registry (Feature B core)**
   - Add `docs/embed.go` and `internal/docs` (`search.go` + unit tests).
   - Implement `internal/tools` registry, strict JSON Schema validator, and all domain tools from Appendix A + comprehensive unit tests.
4. **Phase 4 — API Tokens & Built-In MCP Server (Feature B transport)**
   - Implement `internal/auth/tokens.go` and `/settings/tokens` UI + handlers.
   - Implement `internal/mcp` Streamable HTTP transport (`POST`/`DELETE`/`GET /mcp`), CSRF bypass, rate limits, size caps, resources, and browserless `httptest` round-trip tests.
5. **Phase 5 — Companion Skill & Compliance Maintenance Guide (Features C & E)**
   - Write `skills/finn-kirjanpito/SKILL.md` verified 1-to-1 against Appendix A tool names/schemas.
   - Write `docs/maintenance-compliance.md` (and refactor `app.js:141` to read `data-default-vat-bp` from server template).
6. **Phase 6 — In-App Agent Backend (Feature D server)**
   - Implement `internal/websearch` (DDG, SearXNG, Brave, Firecrawl Cloud, SSRF + allowlist).
   - Implement `internal/agent` (`settings.go`, `memory.go`, `attachments.go`, `store.go`, `confirm.go`, `prompt.go`, `llm.go` for both Chat Completions & Responses APIs, `loop.go`).
   - Register `ExposureAgentOnly` tools (`memory_*`, `web_search`, `web_scrape`, `page_context_refresh`).
   - Add unit tests with fake `httptest` LLM server.
7. **Phase 7 — In-App Agent Frontend, Live Updates & Settings UI (Feature D UI)**
   - Add `/settings/assistant` UI (memory editor for all users; LLM/search/Firecrawl config + Test buttons for admins).
   - Add `/assistant` full page, floating draggable/resizable widget in `layout.html` + `app.css` + `app.js`, Library tab, confirmation cards, `PageContext` on handlers, and `X-FK-Fragment: main` live refresh.
   - Update `internal/db/backup.go` to include `memory/` & `agent_files/` and exclude `secret.key`.
8. **Phase 8 — E2E Verification, Docs Polish & Release Prep**
   - Implement `internal/web/e2e_v12_test.go`.
   - Update `docs/architecture.md`, `docs/runbook.md`, `docs/self-hosting.md`, `.env.example`, and `README.md`.
   - Run full `go test -race ./...`, `golangci-lint run`, and Docker build check.

---

## Appendix A — Complete Tool Catalogue (Single Source of Truth)

Both `internal/mcp` and `internal/agent` implement from this exact catalogue.

**Conventions:**
- **Exposure:** `Both` = MCP + In-App Agent; `Agent` = In-App Agent only.
- **Mode:** `R` = Read (`read` & `write` tokens); `W` = Write (`write` token); `D` = Destructive (requires confirmation: UI Confirm card in agent, `confirm: true` in MCP).
- **Units:** All `*_cents` = `int64` euro cents; `qty_milli` = `int64` (`1000` = `1.000`); `vat_rate_bp` = `int` (`2550`, `1350`, `1000`, `0`); dates = `YYYY-MM-DD`.

### A.1 Full Tool Table

| # | Tool Name | Exp | Mode | Description | Arguments (required in **bold**) | Returns | Side Effects / Dirty Keys | Audit Action |
|---|---|---|---|---|---|---|---|---|
| 1 | `context_get` | Both | R | Current user, company profile, FY bounds, today's date, active tax rates, dashboard KPIs & attention counts | `{}` | `{user, company, today, fy_start, fy_end, rates, kpis, attention}` | None | — |
| 2 | `company_get` | Both | R | Read singleton company profile | `{}` | `{name, business_id, vat_number, vat_registered, vat_period, fy_start_month, address, email, iban, bank_name, default_lang}` | None | — |
| 3 | `company_update` | Both | W/D* | Update company profile (admin only; destructive confirm if changing VAT/FY fields) | `{**name**, **business_id**, vat_registered, vat_number, vat_period(monthly\|quarterly\|annual), fy_start_month(1..12), bank_name, iban, email, address}` | `{company, deadlines_synced: true}` | Updates `company`, syncs `deadlines`; dirty: `["settings","dashboard","deadlines","vat"]` | `company_updated` |
| 4 | `accounts_list` | Both | R | List chart of accounts with current balances | `{include_archived?: bool, type?: asset\|liability\|equity\|income\|expense}` | `{accounts: [{id, code, name_fi, name_en, type, pma_group, is_vat_account, is_bank, is_system, archived, balance_cents, balance_eur}]}` | None | — |
| 5 | `account_create` | Both | W | Add custom account to chart of accounts | `{**code**, **name_fi**, **name_en**, **type**(asset\|liability\|equity\|income\|expense), pma_group?}` | `{id, account}` | Inserts `accounts`; dirty: `["accounts"]` | `account_created` |
| 6 | `account_archive` | Both | W | Archive or unarchive non-system account | `{**account_id**, **archived**: bool}` | `{account_id, archived}` | Updates `accounts.archived`; dirty: `["accounts"]` | `account_archived` / `account_unarchived` |
| 7 | `contacts_list` | Both | R | List customers and/or suppliers | `{type?: all\|customer\|supplier}` | `{contacts: [{id, type, name, business_id, vat_number, email, address, iban}]}` | None | — |
| 8 | `contact_get` | Both | R | Get a single contact by ID | `{**contact_id**}` | `{contact}` | None | — |
| 9 | `contact_create` | Both | W | Create a customer or supplier contact | `{**type**(customer\|supplier), **name**, business_id?, vat_number?, email?, address?, iban?}` | `{id, contact}` | Inserts `contacts`; dirty: `["contacts"]` | `contact_created` |
| 10 | `contact_update` | Both | W | Update an existing contact | `{**contact_id**, **type**, **name**, business_id?, vat_number?, email?, address?, iban?}` | `{contact}` | Updates `contacts`; dirty: `["contacts"]` | `contact_updated` |
| 11 | `sales_invoices_list` | Both | R | List sales invoices optionally filtered by status | `{status?: all\|draft\|sent\|paid\|credited}` | `{invoices: [{id, number, customer_name, date, due_date, status, vat_treatment, total_net_cents, total_vat_cents, total_gross_cents, total_gross_eur}]}` | None | — |
| 12 | `sales_invoice_get` | Both | R | Get full sales invoice with lines, contact, and VAT breakdown | `{**invoice_id**}` | `{invoice, lines, vat_breakdown, contact, print_url}` | None | — |
| 13 | `sales_invoice_create_draft` | Both | W | Create a draft sales invoice (no ledger entry until finalised) | `{contact_id?, **customer_name**, **date**, **due_date**, **vat_treatment**(domestic\|eu_b2b\|exempt), notes?, **lines**: [{description, qty_milli?, unit_price_cents, vat_rate_bp}]}` | `{id, invoice, link}` | Inserts `sales_invoices` + lines; dirty: `["sales","dashboard"]` | `sales_invoice_created` |
| 14 | `sales_invoice_update_draft` | Both | W | Update an existing draft sales invoice (refused if not draft) | `{**invoice_id**, contact_id?, **customer_name**, **date**, **due_date**, **vat_treatment**, notes?, **lines**}` | `{invoice, link}` | Updates draft invoice & lines; dirty: `["sales"]` | `sales_invoice_updated` |
| 15 | `sales_invoice_finalise` | Both | W | Assign gap-free `YYYY-NNNN` number and post Dr 1700 / Cr 4000+2960 journal entry | `{**invoice_id**}` | `{invoice_id, number, journal_entry_id, link}` | Locks invoice number, posts ledger entry, syncs EU deadlines; dirty: `["sales","journal","vat","dashboard","deadlines"]` | `sales_invoice_finalised` |
| 16 | `sales_invoice_mark_paid` | Both | W | Record customer payment (Dr 1910 / Cr 1700) | `{**invoice_id**, **pay_date**}` | `{invoice_id, journal_entry_id, link}` | Posts payment + ledger entry; dirty: `["sales","journal","bank","dashboard"]` | `sales_invoice_paid` |
| 17 | `sales_invoice_credit` | Both | D | Credit a finalised sales invoice by posting reversing journal entry | `{**invoice_id**, **credit_date**, reason?}` | `{invoice_id, reversal_entry_id, link}` | Posts reversal, sets status `credited`; dirty: `["sales","journal","vat","dashboard"]` | `sales_invoice_credited` |
| 18 | `purchase_invoices_list` | Both | R | List purchase invoices (supports `missing_receipt` filter) | `{status?: all\|unpaid\|paid\|reversed\|missing_receipt}` | `{invoices: [{id, supplier_name, invoice_ref, date, due_date, vat_treatment, status, total_net_cents, total_vat_cents, total_gross_cents, missing_receipt, voucher_id}]}` | None | — |
| 19 | `purchase_invoice_get` | Both | R | Get full purchase invoice with lines, contact, and voucher metadata | `{**invoice_id**}` | `{invoice, lines, contact, voucher}` | None | — |
| 20 | `purchase_invoice_create` | Both | W | Create purchase invoice and post double-entry (handles domestic, reverse_charge, eu_b2b, exempt) | `{**supplier_name**, contact_id?, invoice_ref?, **date**, **due_date**, **vat_treatment**(domestic\|reverse_charge\|eu_b2b\|exempt), **lines**: [{description, account_id\|account_code, qty_milli?, unit_price_cents, vat_rate_bp}]}` | `{id, invoice, journal_entry_id, link}` | Inserts purchase + posts ledger entry; dirty: `["purchases","journal","vat","dashboard"]` | `purchase_invoice_created` |
| 21 | `purchase_invoice_attach_voucher` | Both | W | Attach receipt PDF/JPG/PNG (via base64 or chat `attachment_id`) to purchase & its journal entry | `{**invoice_id**, attachment_id?, filename?, content_base64?}` | `{voucher_id, filename, mime, size, sha256, link}` | Writes `DATA_DIR/files/`, inserts `vouchers`, links purchase; dirty: `["purchases","journal","dashboard","yearend"]` | `purchase_voucher_attached` |
| 22 | `purchase_invoice_mark_paid` | Both | W | Record supplier payment (Dr 2800 / Cr 1910) | `{**invoice_id**, **pay_date**}` | `{invoice_id, journal_entry_id, link}` | Posts payment + ledger entry; dirty: `["purchases","journal","bank","dashboard"]` | `purchase_invoice_paid` |
| 23 | `purchase_invoice_reverse` | Both | D | Reverse a purchase invoice and its ledger entry | `{**invoice_id**, **reverse_date**, reason?}` | `{invoice_id, reversal_entry_id, link}` | Posts reversal, sets status `reversed`; dirty: `["purchases","journal","vat","dashboard"]` | `purchase_invoice_reversed` |
| 24 | `journal_entries_list` | Both | R | List journal entries with filters | `{period?, account_id?, account_code?, query?, limit?(1..200)}` | `{entries: [{id, number, date, period, description, source_type, total_cents, line_count, has_voucher, reversed_by, reverses}]}` | None | — |
| 25 | `journal_entry_get` | Both | R | Get full journal entry with postings, vouchers, and plain-language explanation | `{**entry_id**}` | `{entry, postings, vouchers, explanation_en, explanation_fi}` | None | — |
| 26 | `journal_entry_create` | Both | W | Post a balanced manual journal entry (≥ 2 lines, debits == credits) | `{**date**, **description**, memo?, **lines**: [{account_id\|account_code, debit_cents, credit_cents, description?}]}` | `{id, number, link}` | Inserts immutable `journal_entries` + `postings`; dirty: `["journal","accounts","reports","dashboard","vat"]` | `journal_entry_created` |
| 27 | `journal_entry_reverse` | Both | D | Create mirror reversing entry for an unlocked, non-reversed journal entry | `{**entry_id**, **reverse_date**, reason?}` | `{original_entry_id, reversal_entry_id, link}` | Inserts reversing entry + links `reversed_by`; dirty: `["journal","accounts","reports","dashboard","vat"]` | `journal_entry_reversed` |
| 28 | `journal_entry_attach_voucher` | Both | W | Attach PDF/JPG/PNG voucher to a journal entry | `{**entry_id**, attachment_id?, filename?, content_base64?}` | `{voucher_id, filename, mime, size, sha256, link}` | Writes `DATA_DIR/files/`, inserts `vouchers`; dirty: `["journal"]` | `journal_voucher_attached` |
| 29 | `bank_status_get` | Both | R | Compare ledger 1910 balance vs latest imported statement closing balance + recent imports | `{}` | `{ledger_1910_cents, statement_closing_cents, mismatch, diff_cents, recent_imports}` | None | — |
| 30 | `bank_import_preview` | Both | R | Parse bank CSV (`date,amount,description[,reference]`) and check duplicate warnings without saving | `{**csv_content**, filename?}` | `{delimiter, total_rows, valid_rows, error_rows, duplicate_warnings, rows}` | None | — |
| 31 | `bank_import_commit` | Both | W | Persist valid bank CSV rows and optional statement closing balance | `{**csv_content**, filename?, statement_closing_cents?, skip_duplicates?: bool}` | `{import_id, imported_count, skipped_duplicates, reconcile_status}` | Inserts `bank_imports` + `bank_transactions`; dirty: `["bank","dashboard","yearend"]` | `bank_csv_imported` |
| 32 | `bank_transactions_list` | Both | R | List bank transactions with rule-based invoice match suggestions | `{filter?: unmatched\|matched\|ignored\|all}` | `{transactions: [{id, date, amount_cents, description, reference, matched_type, matched_id, journal_entry_id, suggestions}]}` | None | — |
| 33 | `bank_transaction_match_invoice` | Both | W | Match an unmatched bank row to an open sales or purchase invoice (posts payment) | `{**txn_id**, **kind**(sales_invoice\|purchase_invoice), **invoice_id**}` | `{txn_id, journal_entry_id, link}` | Links txn + posts payment entry; dirty: `["bank","sales","purchases","journal","dashboard"]` | `bank_txn_matched` |
| 34 | `bank_transaction_create_entry` | Both | W | Reconcile unmatched bank row by creating direct journal entry against chosen account | `{**txn_id**, account_id?, account_code?, description?}` | `{txn_id, journal_entry_id, link}` | Posts ledger entry + links txn; dirty: `["bank","journal","accounts","dashboard"]` | `bank_txn_entry_created` |
| 35 | `bank_transaction_ignore` | Both | W | Mark bank transaction ignored with a mandatory audit reason | `{**txn_id**, **reason**}` | `{txn_id, status: "ignored"}` | Updates `bank_transactions.matched_type='ignored'`; dirty: `["bank","dashboard"]` | `bank_txn_ignored` |
| 36 | `vat_periods_list` | Both | R | List VAT periods for configured schedule across specified years (default current + prior) | `{years?: int[]}` | `{vat_registered, vat_period, periods: [{code, start_date, end_date, due_date, is_filed, is_overdue, is_nil, net_payable_cents}]}` | None | — |
| 37 | `vat_return_get` | Both | R | Compute full Finnish MyTax VAT return breakdown & 2960/1918 ledger cross-check | `{**period**}` | `{summary (all ReturnSummary fields + *_eur + mytax_boxes)}` | None | — |
| 38 | `vat_return_export_csv` | Both | R | Export MyTax VAT return period breakdown as UTF-8 CSV text | `{**period**, lang?: en\|fi}` | `{filename, csv_content}` | None | — |
| 39 | `vat_period_mark_filed` | Both | D | Lock all months in VAT period and mark VAT deadline filed | `{**period**}` | `{period, locked_months, status: "filed", link}` | Inserts `period_locks`, marks `deadlines` done; dirty: `["vat","deadlines","dashboard","settings","yearend"]` | `vat_period_filed` |
| 40 | `report_trial_balance` | Both | R | Generate trial balance as of date (JSON or CSV) | `{as_of_date?, format?: json\|csv, lang?: en\|fi}` | `{report}` or `{filename, csv_content}` | None | — |
| 41 | `report_income_statement` | Both | R | Generate Finnish PMA micro-company income statement (`tuloslaskelma`) | `{from_date?, to_date?, format?: json\|csv, lang?: en\|fi}` | `{report}` or `{filename, csv_content}` | None | — |
| 42 | `report_balance_sheet` | Both | R | Generate Finnish PMA balance sheet (`tase`) as of date | `{as_of_date?, format?: json\|csv, lang?: en\|fi}` | `{report}` or `{filename, csv_content}` | None | — |
| 43 | `report_monthly_pl` | Both | R | Generate monthly P&L breakdown for a financial year | `{fy_year?, format?: json\|csv, lang?: en\|fi}` | `{report}` or `{filename, csv_content}` | None | — |
| 44 | `yearend_status_get` | Both | R | Get ordered year-end closing checklist state and 6B/PRH deadlines | `{**year**}` | `{status: YearEndStatus}` | None | — |
| 45 | `yearend_assets_list` | Both | R | List fixed assets register with prior, planned, and posted depreciation + net book value | `{**year**}` | `{assets: [AssetView]}` | None | — |
| 46 | `yearend_asset_create` | Both | W | Add fixed asset to register for straight-line depreciation | `{**name**, **acquired_date**, **cost_cents**, **useful_life_years**, salvage_cents?, **account_id**\|**account_code**, depreciation_account_id\|depreciation_account_code?(default 8000), disposed_date?}` | `{id, asset}` | Inserts `assets`; dirty: `["yearend"]` | `asset_created` |
| 47 | `yearend_asset_update` | Both | W | Update fixed asset (structural changes blocked if already depreciated) | `{**asset_id**, **name**, **acquired_date**, **cost_cents**, **useful_life_years**, salvage_cents?, **account_id**\|**account_code**, depreciation_account_id?, disposed_date?}` | `{asset}` | Updates `assets`; dirty: `["yearend"]` | `asset_updated` |
| 48 | `yearend_asset_delete` | Both | D | Delete an undepreciated fixed asset | `{**asset_id**}` | `{deleted: true, asset_id}` | Deletes from `assets`; dirty: `["yearend"]` | `asset_deleted` |
| 49 | `yearend_post_depreciation` | Both | D | Post straight-line depreciation entries for all undepreciated assets in FY | `{**year**}` | `{year, posted_count, link}` | Posts ledger entries + `asset_depreciations`; dirty: `["yearend","journal","reports","dashboard"]` | `yearend_depreciation_posted` |
| 50 | `yearend_post_closing` | Both | D | Post P&L closing entry zeroing income/expense to 2090/2080 | `{**year**}` | `{year, closing_entry_id, link}` | Posts closing entry + `year_closings`; dirty: `["yearend","journal","reports","dashboard"]` | `yearend_closing_posted` |
| 51 | `yearend_notes_get` | Both | R | Read PMA statutory year-end notes for a financial year | `{**year**}` | `{notes: YearEndNotes}` | None | — |
| 52 | `yearend_notes_save` | Both | W | Save PMA statutory year-end notes confirmations | `{**year**, accounting_principles?, commitments?, related_party_notes?, auditor_note?, employee_avg?}` | `{notes, link}` | Upserts `year_end_notes`; dirty: `["yearend"]` | `yearend_notes_saved` |
| 53 | `yearend_lock_year` | Both | D | Lock all months of financial year and mark year closed (`year_locks`) | `{**year**}` | `{year, locked_months, link}` | Inserts `period_locks` + `year_locks`; dirty: `["yearend","settings","dashboard"]` | `yearend_locked` |
| 54 | `yearend_statements_pack_get` | Both | R | Assemble full year-end pack (PMA income statement, balance sheet, trial balance, notes, assets, 6B/PRH due dates, disclaimer) | `{**year**}` | `{company, status, income_statement, balance_sheet, trial_balance, notes, assets, print_url, disclaimer}` | None | — |
| 55 | `deadlines_list` | Both | R | List compliance deadlines (VAT, 6B, PRH, EU sales list), syncing first by default | `{status?: all\|open\|done, sync?: bool}` | `{deadlines: [{id, kind, period, due_date, status, done_at, is_overdue}]}` | Syncs `deadlines` if `sync!=false` | — |
| 56 | `deadline_set_status` | Both | W | Mark non-VAT deadline (6B, PRH, EU sales list) done or open (refuses `kind="vat"`) | `{**deadline_id**, **done**: bool}` | `{deadline}` | Updates `deadlines`; dirty: `["deadlines","dashboard"]` | `deadline_done` / `deadline_reopened` |
| 57 | `period_locks_list` | Both | R | List all locked accounting periods (`YYYY-MM`, kind, timestamp) | `{}` | `{locks: [PeriodLock]}` | None | — |
| 58 | `docs_search` | Both | R | Search embedded bilingual help articles and repo docs (`docs/research/*`, `spec`, `architecture`, `runbook`, `maintenance-compliance`) | `{**query**, lang?: en\|fi, scope?: all\|help\|research\|docs, limit?(1..15)}` | `{results: [{path, title, help_url, score, line_number, snippet}]}` | None | — |
| 59 | `docs_read` | Both | R | Read line range from an indexed embedded doc or help article | `{**path**, start_line?, end_line?}` | `{path, total_lines, start_line, end_line, help_url, content}` | None | — |
| 60 | `glossary_get` | Both | R | Read Finnish↔English bookkeeping glossary (optionally filtered by term) | `{lang?: en\|fi, term?}` | `{lang, content, matches?}` | None | — |
| 61 | `audit_log_list` | Both | R | Read paginated audit log (admin only; read-only) | `{limit?(1..100), offset?(>=0)}` | `{total, entries: [{id, at, user_name, user_email, actor_source, token_id, conversation_id, action, entity, entity_id, detail}]}` | None | — |
| 62 | `memory_read` | Agent | R | Read current user's personal assistant memory markdown | `{}` | `{content, bytes, max_bytes: 4096}` | None | — |
| 63 | `memory_update` | Agent | W | Update current user's memory file (max 4,096 bytes) | `{**mode**(append\|replace\|remove\|overwrite), text?, old_text?, new_text?}` | `{bytes, max_bytes: 4096}` | Atomic write `DATA_DIR/memory/user_<id>.md` | `agent_memory_updated` |
| 64 | `web_search` | Agent | R | Search the public web (only active when enabled in Settings) | `{**query**, max_results?(1..8)}` | `{provider, results: [{title, url, snippet}]}` | Records URLs in `agent_search_urls` | — |
| 65 | `web_scrape` | Agent | R | Fetch markdown content via Firecrawl Cloud for a URL returned by `web_search` in this conversation | `{**url**}` | `{url, title, markdown, truncated}` | None (HTTPS + allowlist + anti-SSRF) | — |
| 66 | `page_context_refresh` | Agent | R | Re-fetch fresh server-side state for the entity/page the user is currently viewing | `{}` | `{page_context, entity_data}` | None | — |

*\*`company_update` uses `ModeWrite` for contact/address/bank edits and upgrades to `ModeDestructive` when the payload changes `vat_registered`, `vat_period`, or `fy_start_month`.*

### A.2 Canonical Input JSON Schema Examples

#### `purchase_invoice_create`
```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["supplier_name", "date", "due_date", "vat_treatment", "lines"],
  "properties": {
    "supplier_name": { "type": "string", "minLength": 1, "maxLength": 200 },
    "contact_id": { "type": "integer", "minimum": 1 },
    "invoice_ref": { "type": "string", "maxLength": 100 },
    "date": { "type": "string", "pattern": "^\\d{4}-\\d{2}-\\d{2}$" },
    "due_date": { "type": "string", "pattern": "^\\d{4}-\\d{2}-\\d{2}$" },
    "vat_treatment": {
      "type": "string",
      "enum": ["domestic", "reverse_charge", "eu_b2b", "exempt"],
      "description": "Use reverse_charge for foreign SaaS/services without Finnish VAT."
    },
    "lines": {
      "type": "array",
      "minItems": 1,
      "maxItems": 100,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["description", "unit_price_cents", "vat_rate_bp"],
        "properties": {
          "description": { "type": "string", "minLength": 1, "maxLength": 300 },
          "account_id": { "type": "integer", "minimum": 1 },
          "account_code": { "type": "string", "description": "Account code e.g. '6100'; alternative to account_id." },
          "qty_milli": { "type": "integer", "minimum": 1, "default": 1000, "description": "1000 = 1.000 units" },
          "unit_price_cents": { "type": "integer", "minimum": 1, "description": "Net unit price in integer euro cents" },
          "vat_rate_bp": { "type": "integer", "enum": [2550, 1400, 1350, 1000, 0], "description": "Basis points: 2550=25.5%, 1350=13.5%, 1000=10%, 0=0%" }
        }
      }
    }
  }
}
```

#### `journal_entry_create`
```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["date", "description", "lines"],
  "properties": {
    "date": { "type": "string", "pattern": "^\\d{4}-\\d{2}-\\d{2}$" },
    "description": { "type": "string", "minLength": 1, "maxLength": 300 },
    "memo": { "type": "string", "maxLength": 1000 },
    "lines": {
      "type": "array",
      "minItems": 2,
      "maxItems": 100,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["debit_cents", "credit_cents"],
        "properties": {
          "account_id": { "type": "integer", "minimum": 1 },
          "account_code": { "type": "string" },
          "debit_cents": { "type": "integer", "minimum": 0 },
          "credit_cents": { "type": "integer", "minimum": 0 },
          "description": { "type": "string", "maxLength": 300 }
        }
      }
    }
  }
}
```

#### `vat_period_mark_filed` (MCP schema includes `confirm`)
```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["period"],
  "properties": {
    "period": {
      "type": "string",
      "description": "VAT period code: 'YYYY-MM' (monthly), 'YYYY-Q1'..'YYYY-Q4' (quarterly), or 'YYYY' (annual)."
    },
    "confirm": {
      "type": "boolean",
      "description": "MCP only: must be true after explicit human confirmation that the return was filed in MyTax."
    }
  }
}
```
