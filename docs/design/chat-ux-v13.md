# Design Specification — Bookkeeping Assistant Chat UX Redesign (`v1.3.0`)

- **Target version:** `1.3.0` (upgrading from `1.2.0`)
- **Status:** Build-ready redesign plan (no implementation code in this change)
- **Scope:** Bookkeeping Assistant chat experience only — floating widget (`layout.html`), full-page workspace (`/assistant`, `assistant.html`), server markdown renderer (`internal/web/markdown.go`), agent turn persistence & SSE streaming (`internal/agent/*`, `internal/web/handlers_assistant*.go`), shared chat JS (`internal/web/static/chat-core.js`, `app.js`), chat CSS (`internal/web/static/app.css`), and EN/FI copy (`internal/i18n/{en,fi}.go`). Does **not** redesign any other part of the application.

---

## 1. Hard Constraints (Inherited from v1.2.0)

Every change in this plan MUST preserve the repository's existing architectural invariants:

1. **Go 1.26 stdlib-only; zero new external Go or JS dependencies.** Markdown parsing, HTML escaping, JSON streaming, and auto-titling are pure Go stdlib. Frontend uses plain ES5/ES2018 vanilla JS with zero build step and zero npm runtime deps.
2. **Single static binary with `embed.FS`.** `internal/web/embed.go` embeds `templates/*.html static/* help/en/*.md help/fi/*.md`. Adding `internal/web/static/chat-core.js` is embedded automatically.
3. **Strict CSP (`internal/web/middleware.go:77`)**:
   `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'`
   - **Zero** inline `<script>` tags (note: `TestThemeCSSAndTemplateCSP` in `internal/web/theme_csp_test.go:202` rejects *any* `<script>` without `src=`, including `<script type="application/json">`). Pass structured data via `data-*` attributes (matching `data-page-context`).
   - **Zero** `on*=` event attributes and **zero** `style=""` attributes in HTML templates, server-rendered markdown HTML, or JS-constructed DOM. Dynamic widget geometry uses CSS custom properties (`--chat-w`, `--chat-h`, `--chat-right`, `--chat-bottom`) set via `el.style.setProperty(...)`.
4. **Dark-mode CSS token hygiene (`internal/web/theme_csp_test.go:155-201`)**:
   - Every `--*` color variable in `:root` MUST have matching overrides in `[data-theme="dark"], [data-resolved-theme="dark"]`, `@media (prefers-color-scheme: dark)`, and `@media print`.
   - Zero raw `#hex`, `rgb()`, or `rgba()` values may appear outside those theme/print blocks.
   - Preserve tested contrast pairs (`--primary-ink`/`--primary-btn-bg` ≥ 4.5, `--ink`/`--success-bg` ≥ 4.5, `--ink`/`--chat-user-bg` ≥ 4.5, `--border`/`--surface` ≥ 3, `--border`/`--bg` ≥ 3) and keep `.assistant-confirmation` warning colors ordered after `.chat-tool-*` background rules.
5. **100% bilingual EN/FI parity.** Every user-visible string lives in both `internal/i18n/en.go` and `internal/i18n/fi.go`; `TestCatalogueParity` and `TestTemplateKeysExist` must pass.
6. **360px minimum viewport width with zero horizontal page or widget scroll.** Wide tables and code blocks scroll strictly inside their own inner wrapper.

---

## 2. Root-Cause Analysis (Every Reported Bug Mapped to v1.2.0 Code)

| # | Reported Symptom | Exact Code Location(s) | Root Cause |
|---|---|---|---|
| **1a** | Tables render as raw pipes/text; headings, lists, blockquotes, code blocks, italics, HRs missing on `/assistant` SSR | `internal/web/handlers_assistant.go:387-422` (`assistantMarkdown`), `internal/web/markdown.go:14-272` (`RenderMarkdown`) | `assistant.html` calls `assistantMarkdown`, a 25-line regex that ONLY handles `**bold**`, `` `code` ``, `*em*`, `[a](b)`, and turns `\n` into `<br>` — ignoring `RenderMarkdown` completely. Even `markdown.go` lacks tables, blockquotes, HRs, italics, and hard/soft breaks. |
| **1b** | Tables collapse into a single line of pipe text in JS/widget; italics/ordered lists/blockquotes/HRs missing; raw unformatted text during streaming | `internal/web/static/app.js:128-219` (`renderSafeMarkdown`), `:629`, `:1101` | `renderSafeMarkdown` ignores tables (`paragraph.push(line.trim())` joins every table row with spaces into one `<p>`), omits `<ol>`, `<em>`, `<blockquote>`, `<hr>`, and only runs on `done`. During streaming, `body.textContent += delta` renders into a `white-space: normal` `<div>`, collapsing all line breaks. |
| **2a** | Enormous stacked tool cards (~140px each) push assistant reply off-screen | `internal/web/templates/assistant.html:66-81`, `internal/web/static/app.js:249-277`, `:1122`, `internal/agent/loop.go:362` | Every tool call renders its own standalone `.assistant-tool-row` card (`100%` width, padded border box). `loop.go:362` sends raw `string(call.Args)` JSON as `ArgsSummary`. Worse, `app.js:1122` executes `activeTool.open = true;` on every `tool_result`, forcing every card open. Six tool calls = ~840px of stacked cards. |
| **2b** | Tool rendering differs between `/assistant` SSR and widget; confirmation receipts appear as fake user bubbles | `assistant.html:68-80` vs `app.js:933-956`; `loop.go:197-198`, `confirmation.go:116-119` | SSR renders `<article>` from `role="tool"` rows plus duplicate `<article>` for `awaiting_confirmation`; widget renders `<details>` from `assistant.tool_calls`. Confirmation and cancellation insert synthetic `role="user"` messages (`"[User confirmed and executed ...]"`) that both UIs render as visible User bubbles containing raw JSON. |
| **3a** | Many empty "Assistant" bubbles appear between tool cards | `internal/agent/loop.go:272-276`; `app.js:623-626`, `:631-633`, `:1094-1098`, `:1103-1105` | `loop.go` inserts an empty `role="assistant"` DB row and emits `message_start` at the start of **every** tool-loop iteration before calling the LLM. Both `/assistant` and widget immediately append an empty `<article><h3>Assistant</h3><div></div></article>` on `message_start`. When the LLM emits only tool calls (no text), `tool_start` clears `activeAssistantMessage = null`, leaving the empty card orphaned in the DOM (and empty rows persisted on error). |
| **3b** | Assistant gets stuck and never responds; busy state never clears | `internal/agent/llm/client.go:270-273,437-439`; `loop.go:221-236,350-361`; `handlers_assistant.go:317-322`; `app.js:279-310,685-716,1252` | (1) `llm/client.go` only sets `done = true` on literal `data: [DONE]`; OpenRouter/compatible providers that emit `finish_reason` and close EOF without `[DONE]` trigger `"LLM stream ended before completion"`, discarding tool calls. (2) No per-chunk idle timeout on upstream LLM (can hang 90s silently). (3) On `max_iterations`, `loop.go:350-361` cancels tool calls and emits `done` with zero text and zero notice. (4) `handlers_assistant.go:317` returns without guaranteeing a terminal SSE event on `DeadlineExceeded`/pre-loop errors. (5) `consumeSSE` resolves silently on premature EOF without `done`/`error`, leaving UI stuck. (6) No client stall watchdog (`: ping` is ignored). (7) `/assistant` has no busy tracking, no Stop button, and no `AbortController`. (8) `app.js:292` runs unguarded `JSON.parse` on SSE frames. |
| **4** | Enter does not send on `/assistant`; widget sends during IME composition and lacks mobile/Ctrl+Enter handling | `app.js:685-716` (no `keydown`), `app.js:1258-1263` | `/assistant` has no keyboard handler on `<textarea>`. Widget checks only `event.key === "Enter" && !event.shiftKey` without checking `event.isComposing`, `event.keyCode === 229`, or mobile coarse pointer. |
| **5** | Empty "New conversation" rows pile up in DB and sidebar | `assistant.html:23-26,107-112`, `handlers_assistant.go:107-115`, `app.js:997-1003,1267` | Clicking "New conversation" immediately `POST`s to create a DB row with 0 messages. Uploading a file in the widget also calls `ensureConversation()` -> `POST /assistant/api/conversations`, even though `AttachmentStore.Save` supports nullable `conversation_id`. `/assistant` hides the composer unless a persisted conversation is open. |
| **6** | Every conversation stays titled `"New conversation"` | `internal/agent/store.go:84-86`, `loop.go`, `agent_conversations` schema | `title_updated` was specified in v1.2 (`agent-experience-v2.md:754`) but never implemented. No `title_manual` column exists to distinguish user renames from auto-titles. |
| **7a** | **Minimize button, Library tab, Conversations popover, Stop button, and Refresh pill hiding ALL broken** | `internal/web/static/app.css:464,828,880,925,944,967` | **CSS cascade catastrophe:** `.is-hidden { display: none; }` is declared at line 828 **before** equal-specificity rules `.fk-chat-widget { display: flex }` (:880), `.fk-chat-conversation-popover { display: grid }` (:944), and `.fk-chat-updates { display: flex }` (:967) — so `.is-hidden` NEVER hides any of them! Simultaneously, `app.css` has no `[hidden] { display: none !important; }` rule, so `.fk-chat-panel { display: flex }` (:925) and `.btn { display: inline-flex }` (:464) override the browser's UA `[hidden]` stylesheet. Result: widget cannot minimize; popover stays stuck open; Chat & Library panels both stay `display: flex` at once; Stop button is always shown; "This page has updates / Refresh view" is permanently visible and never hides after clicking Refresh. |
| **7b** | Widget clipped with horizontal scroll; Chat/Library tabs clipped; composer overlapped/unfocusable | `app.css:880-975,1075-1083` (`layout.html:109-145`) | (1) `.assistant-transcript` (`min-height: 20rem` at line 1075) comes **after** `.fk-chat-messages` (`min-height: 0` at line 933), overriding it! (2) Combined with both Chat & Library panels visible at once inside `height: 560px; overflow: hidden`, `.fk-chat-header` and `.fk-chat-tabs` (which lack `flex-shrink: 0`) get vertically crushed and the composer gets pushed behind `.fk-chat-updates` / clipped out of the viewport, preventing focus/typing/clicking Send. (3) `.fk-chat-header` lacks `min-width: 0` / text truncation (Finnish labels exceed 400px). (4) `.assistant-transcript` uses `display: grid` without `grid-template-columns: minmax(0, 1fr)`, allowing wide content to blow out horizontal width. |
| **7c** | Vertical drag moves window the **wrong way**; drag/resize lose capture or go off-screen | `internal/web/static/app.js:1305-1338` | Line 1311 computes `bottom + (e.clientY - y)`. Moving the mouse **down** increases `clientY`, which increases CSS `bottom` and moves the widget **up** (inverted sign — must be `bottom - (e.clientY - y)`). Clamping uses `window.innerWidth - 80` instead of `window.innerWidth - width`, letting the header drag off-screen. Missing `pointercancel` cleanup, missing `event.preventDefault()` / `user-select: none` during drag, and resizing does not re-clamp position. |
| **7d** | Popover never closes on outside click; Escape closes whole widget; duplicate cancel listeners on `/assistant`; widget & `/assistant` diverge | `app.js:524-831` vs `835-1345`, `:784-793`, `:1289-1291` | No document outside-click listener for popover; Escape unconditionally calls `setOpen(false)` even when popover is open; `app.js:788` nests cancel-button binding inside confirm-button `.forEach`, attaching `N` duplicate listeners; two separate 300-line implementations exist for `/assistant` and the widget. |

---

## 3. Database Schema & Migrations

Existing migrations end at `0009_agent_message_attachments.sql`. Add one new migration:

### 3.1 `internal/db/migrations/0010_chat_ux_v13.sql`

```sql
-- Track manual vs auto-generated conversation titles
ALTER TABLE agent_conversations
    ADD COLUMN title_manual INTEGER NOT NULL DEFAULT 0 CHECK(title_manual IN (0, 1));

ALTER TABLE agent_conversations
    ADD COLUMN title_auto_generated INTEGER NOT NULL DEFAULT 0 CHECK(title_auto_generated IN (0, 1));

-- Preserve existing non-default titles as manual so upgrades never overwrite them
UPDATE agent_conversations
SET title_manual = 1, title_auto_generated = 1
WHERE TRIM(title) != '' AND title != 'New conversation' AND title != 'Uusi keskustelu';

-- One-time cleanup of accumulated empty conversations from v1.2.0
DELETE FROM agent_conversations
WHERE NOT EXISTS (
    SELECT 1 FROM agent_messages m WHERE m.conversation_id = agent_conversations.id
);

-- Single-message-per-turn ordered parts, turn terminal status, error metadata, and internal-msg flag
ALTER TABLE agent_messages
    ADD COLUMN turn_parts_json TEXT NOT NULL DEFAULT '[]';

ALTER TABLE agent_messages
    ADD COLUMN turn_status TEXT NOT NULL DEFAULT 'completed'
    CHECK(turn_status IN ('streaming', 'completed', 'awaiting_confirmation', 'error', 'aborted', 'max_iterations'));

ALTER TABLE agent_messages
    ADD COLUMN error_code TEXT NOT NULL DEFAULT '';

ALTER TABLE agent_messages
    ADD COLUMN error_message TEXT NOT NULL DEFAULT '';

ALTER TABLE agent_messages
    ADD COLUMN is_internal INTEGER NOT NULL DEFAULT 0 CHECK(is_internal IN (0, 1));

-- Hide legacy v1.2.0 synthetic confirmation/cancellation user receipts from rendered UI
UPDATE agent_messages
SET is_internal = 1
WHERE role = 'user'
  AND (
    content LIKE '[User confirmed and executed %]'
    OR content LIKE '[User cancelled %]'
  );

-- Delete legacy v1.2.0 orphaned empty assistant rows (no text and no tool calls)
DELETE FROM agent_messages
WHERE role = 'assistant'
  AND TRIM(content) = ''
  AND (tool_calls_json = '' OR tool_calls_json = '[]');
```

### 3.2 Data Model Updates (`internal/agent/store.go`)

```go
type Conversation struct {
	ID                 string `json:"id"`
	UserID             int64  `json:"-"`
	Title              string `json:"title"`
	TitleManual        bool   `json:"title_manual"`
	TitleAutoGenerated bool   `json:"title_auto_generated"`
	Summary            string `json:"summary,omitempty"`
	LastMessagePreview string `json:"last_message_preview"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
	LastMessageAt      string `json:"last_message_at,omitempty"`
}

// TurnPart is an ordered element inside a single assistant turn message.
type TurnPart struct {
	Type        string          `json:"type"` // "text" | "tool_call" | "notice"
	Iteration   int             `json:"iteration"`
	Text        string          `json:"text,omitempty"`
	CallID      string          `json:"call_id,omitempty"`
	Name        string          `json:"name,omitempty"`
	Args        json.RawMessage `json:"args,omitempty"`
	ArgsSummary string          `json:"args_summary,omitempty"`
	Status      string          `json:"status,omitempty"` // "running"|"succeeded"|"failed"|"awaiting_confirmation"|"cancelled"
	IsError     bool            `json:"is_error,omitempty"`
	Summary     string          `json:"summary,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Link        string          `json:"link,omitempty"`
	NoticeCode  string          `json:"notice_code,omitempty"`
}

type Message struct {
	ID           int64             `json:"id"`
	Conversation string            `json:"conversation_id"`
	Role         string            `json:"role"` // "user" | "assistant" | "tool" (legacy read-only)
	Content      string            `json:"content"`
	ContentParts []json.RawMessage `json:"content_parts"`
	TurnParts    []TurnPart        `json:"turn_parts,omitempty"`
	TurnStatus   string            `json:"turn_status,omitempty"`
	ErrorCode    string            `json:"error_code,omitempty"`
	ErrorMessage string            `json:"error_message,omitempty"`
	IsInternal   bool              `json:"is_internal,omitempty"`
	ToolCalls    []ToolCallRecord  `json:"tool_calls,omitempty"` // kept for legacy rows & tests
	ToolCallID   string            `json:"tool_call_id,omitempty"`
	ToolName     string            `json:"tool_name,omitempty"`
	ToolArgs     json.RawMessage   `json:"tool_args,omitempty"`
	ToolResult   json.RawMessage   `json:"tool_result,omitempty"`
	ToolStatus   string            `json:"tool_status,omitempty"`
	ToolIsError  bool              `json:"tool_is_error,omitempty"`
	ToolSummary  string            `json:"tool_summary,omitempty"`
	ToolLink     string            `json:"tool_link,omitempty"`
	PageContext  json.RawMessage   `json:"page_context,omitempty"`
	CreatedAt    string            `json:"created_at"`
}
```

#### Single-Assistant-Message-Per-Turn Persistence Rules
1. When a user sends a message, the backend persists the `user` row (`AddUserMessageWithAttachments` — or atomically creates the conversation + user row on first message via `CreateConversationWithFirstMessage`).
2. The agent loop maintains an in-memory `turnParts []TurnPart` across all `iteration = 0..maxIterations` of that turn. **No empty `assistant` DB row is inserted before the LLM produces output.**
3. On the first text chunk, first tool call, or terminal error/abort, the loop creates **one** `role = "assistant"` row (`turn_status = "streaming"`) and updates that **same row** in-place (`UpdateAssistantTurn`) after each tool call completes and once at turn termination:
   - `turn_parts_json`: ordered array of `TurnPart`s (all `text` and `tool_call` parts across iterations; whitespace-only `text` parts are dropped).
   - `content`: concatenation of non-empty `text` parts joined by `\n\n` (used for `last_message_preview`, plain-text copy, and summary fallback).
   - `turn_status`: `"completed"`, `"awaiting_confirmation"`, `"error"`, `"aborted"`, or `"max_iterations"`.
   - `error_code` / `error_message`: populated when `turn_status == "error"`.
   - `tool_calls_json`: flattened mirror of `tool_call` parts so existing confirmation/query helpers remain simple.
4. **OpenAI Tool-Call Pairing (`internal/agent/history.go`)**:
   - `buildRequest` inspects each `role == "assistant"` message:
     - **New format (`len(m.TurnParts) > 0`)**: groups `TurnParts` by `Iteration` ascending. For each iteration `k`:
       - Collects text parts at iteration `k` (`iterText`) and `tool_call` parts at iteration `k` (`iterCalls`).
       - If `len(iterCalls) > 0`: emits an OpenAI `assistant` message (`content: iterText`, `tool_calls: [...]` for Chat Completions; `message` + `function_call` items for Responses), immediately followed by one `tool` / `function_call_output` item per call using `call.Result` (or `{"status":"awaiting_user_confirmation",...}` / `{"status":"cancelled"}` if unfinished).
       - Else if `strings.TrimSpace(iterText) != ""`: emits a plain `assistant` message with `iterText`.
       - Empty iterations (`iterText == "" && len(iterCalls) == 0`) are **never** emitted to the LLM!
     - **Legacy v1.2 format (`len(m.TurnParts) == 0`)**: falls back to existing `m.ToolCalls` + subsequent `role == "tool"` rows seamlessly so pre-upgrade conversations continue working without migration loss.
5. **Confirmations (`internal/agent/confirmation.go` & `loop.go`)**:
   - On `Confirm`: consumes token atomically, executes tool with `Confirmed = true`, updates the matching `tool_call` part inside that turn's `turn_parts_json` (`status` -> `"succeeded"` or `"failed"`, `result`, `summary`, `link`, `is_error`), persists an **internal** receipt (`role = "user", is_internal = 1`) for OpenAI message pairing, emits `tool_result` + `page_dirty`, and runs the follow-up LLM stream appending the summary text part into the **same assistant turn row** (or updating its `turn_status = "completed"`).
   - On `Cancel`: consumes token atomically, updates the matching `tool_call` part inside `turn_parts_json` (`status = "cancelled"`, `summary = "Cancelled by user"`), updates `turn_status = "completed"`, and inserts an `is_internal = 1` cancellation note. Zero fake user bubbles appear in the UI!

---

## 4. Backend Architecture, State Machine, Endpoints & SSE Protocol

### 4.1 Turn State Machine

```mermaid
stateDiagram-v2
    [*] --> Idle
    Idle --> Sending: Submit message (or lazy create + send)
    Sending --> StreamingThinking: SSE open / turn_start
    Sending --> Errored: HTTP 4xx/5xx or network error
    StreamingThinking --> StreamingTools: tool_start
    StreamingThinking --> StreamingText: First non-empty text_delta
    StreamingThinking --> Errored: turn_error / stall watchdog (35s) / EOF w/o terminal
    StreamingThinking --> Aborted: User clicks Stop (AbortController)
    StreamingTools --> StreamingTools: tool_result / next tool_start
    StreamingTools --> AwaitingConfirmation: confirm_required + message_done
    StreamingTools --> StreamingText: First non-empty text_delta
    StreamingTools --> Errored: turn_error / stall watchdog / EOF
    StreamingTools --> Aborted: User clicks Stop
    StreamingText --> StreamingTools: tool_start (next iteration)
    StreamingText --> Completed: message_done (stop | max_iterations)
    StreamingText --> Errored: turn_error / stall watchdog / EOF
    StreamingText --> Aborted: User clicks Stop
    AwaitingConfirmation --> StreamingTools: User clicks Confirm
    AwaitingConfirmation --> Completed: User clicks Cancel
    Completed --> Idle: Render canonical HTML, clear busy, apply title_updated if received
    Errored --> Idle: Render partial + inline error w/ Retry, clear busy
    Aborted --> Idle: Render partial + Stopped notice, clear busy
```

### 4.2 Server-Side Reliability Fixes

1. **`internal/agent/llm/client.go`**:
   - **Missing `[DONE]` tolerance (Chat Completions)**: track `sawFinishReason := false` whenever any choice has `choice.FinishReason != nil`. If the stream hits clean EOF (`scanner.Err() == nil && ctx.Err() == nil`) after `sawFinishReason == true`, treat it as `done = true` instead of returning `"LLM stream ended before completion"`.
   - **Per-chunk upstream idle timeout (`45s`)**: wrap `res.Body` reads with a per-read idle timer (`45 * time.Second`) using `time.AfterFunc` that cancels a child `readCtx` if zero bytes arrive for 45s (reset on every `scanner.Scan()` line). Return `&ProviderError{Code: "timeout", Message: "LLM provider stalled while streaming"}`. Keep overall per-LLM-call cap at `90s` and per-turn cap at `180s`.
2. **`internal/agent/loop.go`**:
   - **Per-turn timeout (`180s`)**: enforced on `TurnWithAttachments` and `ConfirmForUser` via `turnCtx, cancel := context.WithTimeout(ctx, 180*time.Second)`.
   - **Concise tool argument summaries (`SummarizeToolArgs`)**: new helper in `internal/agent/tool_summary.go` that converts `(toolName, rawArgsJSON)` into a ≤ 90-char plain-text summary (e.g., `contact_create` -> `"Acme Oy (customer)"`, `purchase_invoice_create` -> `"GitHub Inc · 49.00 € · reverse_charge"`, `docs_search` -> `"\"reverse charge\""`, generic fallback -> sorted `key=value` pairs up to 90 runes). Never emit raw JSON in `args_summary`; full pretty JSON is still passed in `args` for the row's expandable JSON inspector.
   - **`max_iterations` synthesis step**: when `iteration >= maxIterations` and the LLM still requested tool calls, skip executing those calls, persist a `notice` part (`notice_code: "max_iterations"`), and execute **one final tool-less LLM call** (`available = nil`, `MaxTokens = 1024`, system instruction appended with `"You have reached the maximum number of tool calls for this turn. Summarize what you found and what remains for the user."`) so the user always receives a coherent answer instead of silence. If that synthesis call fails, persist a localized fallback notice.
   - **Terminal event guarantee**: `streamAssistantEvents` in `internal/web/handlers_assistant.go` tracks `terminalSent bool` (`message_done`, `turn_error`, `turn_aborted`, or `done`).
     - If `run()` returns an error and `!terminalSent`: emit `turn_error` using a fresh write attempt (even when `turnCtx` timed out — because `r.Context()` is still open!), then emit `done {stopped_reason: "error"}`.
     - If `r.Context()` was cancelled by client disconnect (`Stop` button): persist partial assistant turn with `turn_status = "aborted"` (using `context.WithoutCancel` with 5s timeout), close unfinished tool calls as `"cancelled"`, and attempt `turn_aborted` + `done {stopped_reason: "aborted"}`.
     - **Every HTTP 200 SSE stream terminates with `done`** (unless the underlying TCP socket failed with `writeErr != nil`).

### 4.3 Lazy Conversation Creation & Cleanup

**Decision: Lazy creation on first message send (chosen over create-then-delete-on-unload).**
- *Rationale:* `beforeunload`/`sendBeacon` deletion fails on tab crashes, mobile OS kills, bfcache navigation, and CSRF edge cases. Lazy creation makes empty conversations impossible by construction in normal UI flows.
- **Draft state UX:**
  - Clicking **"New conversation"** on `/assistant` navigates to `GET /assistant` (no `POST`, no DB insert). `assistant.html` renders the full chat pane in **draft mode** (`data-conversation-id=""`) with a welcome state, 3 clickable example prompt chips (localized EN/FI), and a live ready-to-type composer.
  - Clicking **"+ New chat"** in the floating widget resets `conversationID = ""`, clears `state.activeConvId`, clears transcript to the compact welcome state, closes the popover, and focuses the composer — zero network call.
  - Attaching files in draft mode uploads to `POST /assistant/api/attachments` with empty `conversation_id` (already supported by `AttachmentStore.Save`). Files are linked atomically when the first message is sent.
- **Atomic first-message creation (`POST /assistant/api/messages`)**:
  - When `conversation_id` is empty:
    1. Validate message non-empty (≤ 32 KiB) and check per-user rate limit (`20 / 5 min`) **before** creating any DB row.
    2. Compute immediate `FallbackTitle(userMessage)` (strip newlines/markdown syntax, collapse spaces, word-boundary truncate to ≤ 48 runes with `"…"`).
    3. Inside a single SQLite transaction (`Store.CreateConversationWithFirstMessage`): insert `agent_conversations` (`title = fallbackTitle, title_manual = 0, title_auto_generated = 0`) + insert the `user` `agent_messages` row + link `attachment_ids`.
    4. Emit `event: conversation_created` (`{"conversation_id":"...","title":"...","created_at":"...","updated_at":"..."}`) as the **first** SSE event.
    5. Run the agent loop normally.
  - Client handles `conversation_created` by setting `currentConversation = payload.conversation_id`, updating `/assistant` URL via `history.replaceState(null, "", "/assistant/" + encodeURIComponent(id))`, prepending the new conversation item to the sidebar / popover, and saving `activeConvId` to `localStorage`.
- **Legacy routes & cleanup**:
  - Keep `POST /assistant/api/conversations` working for explicit API callers (sets `title_manual = 1` if non-empty title provided).
  - Keep `POST /assistant` (no-JS fallback): redirect `303 See Other` to `/assistant` (or if explicit form title provided, create). Note: update `TestAssistantCSRFAndLibraryUploadDelete` in `handlers_assistant_test.go` to test lazy creation via `POST /assistant/api/messages` and explicit API creation via `POST /assistant/api/conversations`.
  - Migration `0010_chat_ux_v13.sql` deletes all pre-existing 0-message conversations once on upgrade.

### 4.4 Auto-Title Generation Specification

| Aspect | Specification |
|---|---|
| **Trigger** | First completed assistant turn in a conversation where `title_manual == 0 && title_auto_generated == 0` AND `stopped_reason == "stop"` AND non-empty assistant text was produced. |
| **Non-blocking delivery** | Immediately upon completing the assistant's text, the server persists the turn and emits `event: message_done` (unlocking the client composer and rendering the reply at `t = 0ms`). A detached goroutine (`ctx = context.WithTimeout(context.WithoutCancel(r.Context()), 6*time.Second)`) calls the LLM to generate the title. The SSE handler waits up to **`4s`** on `titleCh`: if the title arrives in time, it emits `event: title_updated` before `event: done`; if `4s` elapses, it emits `event: done` immediately while the goroutine still finishes persisting to SQLite within its remaining `2s` budget. |
| **Manual-title guard** | DB update uses atomic guard: `UPDATE agent_conversations SET title = ?, title_auto_generated = 1 WHERE id = ? AND user_id = ? AND title_manual = 0`. Manual rename (`PATCH /assistant/api/conversations/{id}` or `POST /assistant/{id}/rename`) sets `title_manual = 1`. Auto-title can **never** overwrite a manual title, even under a concurrent race. |
| **LLM Prompt** | System: `"Generate a concise 3 to 6 word title for this bookkeeping conversation in the same language as the user's message. Output ONLY the plain title text: no quotes, no prefix, no markdown, no trailing period."`<br>User: `"User: <first 300 runes of user msg>\nAssistant: <first 300 runes of assistant reply>"`<br>Request params: `MaxTokens: 24`, `Tools: nil`, uses existing `SettingsStore.StreamChat` (works identically with `chat_completions` and `responses` styles). |
| **Sanitization & Limits** | Take first non-empty line -> strip leading `#`, `*`, `-`, `Title:`, `Otsikko:` -> strip surrounding `"`, `'`, `` ` ``, `«`, `»` -> collapse internal whitespace to single spaces -> trim trailing `.` / `:` -> truncate to ≤ 60 runes. |
| **Failure / Fallback** | If the LLM call fails, times out, or sanitizes to empty string: keep the immediate 48-rune `FallbackTitle(userMessage)` saved at creation, set `title_auto_generated = 1`, log at `slog.Debug` (never surface an error to the user, never retry on subsequent turns). |
| **Live UI update** | Client listens for `event: title_updated` (`{"conversation_id","title"}`) and updates: (1) widget header title, (2) `/assistant` chat header `<h2>` and rename `<input>` (if not focused), (3) matching sidebar/popover conversation list item, (4) `document.title` if on `/assistant/{id}`. |

### 4.5 HTTP Endpoints (Changes & Additions)

All `/assistant/api/*` routes require `requireAuth` and CSRF (`X-CSRF-Token`) on mutating methods. Ownership strictly filtered by `user_id = sess.UserID`.

| Method & Route | Request | Response | Change vs v1.2.0 |
|---|---|---|---|
| `POST /assistant/api/messages` | `{"conversation_id":"<optional>","message":"...","attachment_ids":[...],"page_context":{...}}` | `200 text/event-stream` | **NEW canonical send endpoint.** Creates conversation lazily in one tx when `conversation_id == ""`, emits `conversation_created` then streams turn. |
| `POST /assistant/api/conversations/{id}/messages` | Same (uses path `{id}`) | `200 text/event-stream` | **Kept** (shares handler with `/assistant/api/messages` for existing callers/tests). |
| `POST /assistant/{id}/message` | Same | `200 text/event-stream` | **Kept** as compatibility alias. |
| `GET /assistant/api/conversations/{id}` | — | `200` JSON `{"conversation":{...},"turns":[...],"messages":[...],"pending_confirmations":[...]}` | **Enhanced:** adds canonical `turns` projection (with server-rendered `content_html` and grouped `tool_calls`) alongside legacy `messages`. |
| `GET /assistant/api/conversations` | — | `200` JSON `{"conversations":[...]}` | **Enhanced:** includes `title_manual` field; excludes empty 0-message rows unless `?include_empty=1`. |
| `PATCH /assistant/api/conversations/{id}` | `{"title":"..."}` | `200` JSON `{"id","title","title_manual":true}` | **Enhanced:** sets `title_manual = 1`. |
| `DELETE /assistant/api/conversations/{id}` | — | `204 No Content` | Unchanged. |
| `POST /assistant/api/conversations/{id}/confirm` | `{"token":"..."}` | `200 text/event-stream` | **Enhanced:** emits canonical v1.3 SSE events, updates `turn_parts_json` in place, no visible fake user bubble. |
| `POST /assistant/api/conversations/{id}/cancel-confirm` | `{"token":"..."}` | `200` JSON `{"cancelled":true,"turn":{...}}` | **Enhanced:** returns updated turn projection so client updates in place without full page reload. |
| `POST /assistant/api/attachments` | `multipart/form-data` (`file`, optional `conversation_id`) | `201` JSON | Unchanged (used in draft mode with no `conversation_id`). |
| `GET /assistant` & `GET /assistant/{id}` | `?c=<id>` redirects to `/assistant/{id}` | SSR HTML (`assistant.html`) | **Enhanced:** `GET /assistant` renders active draft composer; both pass `Turns` projection and `ChatI18nJSON`. |

### 4.6 Complete SSE Event Schema

Every SSE frame is `event: <type>\ndata: <json>\n\n`. Keepalive comment `: ping\n\n` every `15s` resets client stall watchdog.

| Event Name | Payload JSON | When Emitted & Client Behavior |
|---|---|---|
| `conversation_created` | `{"conversation_id":"uuid","title":"...","created_at":"rfc3339","updated_at":"rfc3339"}` | First event when `POST /assistant/api/messages` lazily created a conversation. Client binds ID, updates URL/sidebar/storage. |
| `turn_start` | `{"conversation_id":"uuid","turn_id":"uuid","user_message_id":12,"created_at":"rfc3339"}` | Start of assistant turn. Client renders a subtle thinking indicator (NOT an empty assistant bubble). |
| `tool_start` | `{"call_id":"call_1","name":"sales_invoices_list","args_summary":"status=unpaid, limit=20","args":{...}}` | Tool begins executing. Client creates/updates the single collapsed `.chat-tool-group` for this turn; increments running count (`"Used 3 tools · 1 running"`). |
| `tool_result` | `{"call_id":"call_1","name":"sales_invoices_list","status":"succeeded\|failed\|cancelled","is_error":false,"summary":"Found 4 unpaid invoices","result":{...},"link":"/sales"}` | Tool finished. Client updates row inside `.chat-tool-group`, updates collapsed header count/error indicator without auto-expanding the group. |
| `confirm_required` | `{"token":"...","call_id":"call_2","tool_name":"vat_period_mark_filed","summary":"...","details":{...},"expires_at":"rfc3339"}` | Destructive/post-web write paused. Client renders prominent `.chat-confirm-card` **outside** the collapsed tool group. |
| `text_delta` | `{"delta":"..."}` | Assistant text chunk. On first non-whitespace delta, client creates assistant bubble with `pre-wrap` streaming body and appends text; auto-scrolls if sticky. |
| `page_dirty` | `{"resources":["sales","dashboard"],"entity_url":"/sales/42"}` | Mutating tool succeeded. Client schedules `<main>` fragment refresh (or reveals in-flow updates bar if form dirty/focused). |
| `message_done` | `{"conversation_id":"uuid","message_id":45,"stopped_reason":"stop\|confirm_pending\|max_iterations","content":"raw md","content_html":"<p>...</p>","created_at":"rfc3339","notice_code":""}` | Assistant reply finalized. Client swaps streaming text for `adoptSafeHTML(body, content_html)`, renders timestamp + copy button, **unlocks composer & clears busy state immediately**. |
| `title_updated` | `{"conversation_id":"uuid","title":"Q1 2026 VAT return check"}` | Auto-title finished within SSE grace window. Client live-updates widget header, `/assistant` header, and sidebar/popover item. |
| `turn_error` | `{"code":"provider_error\|timeout\|rate_limit\|unsupported_media\|disabled","message":"...","retryable":true,"message_id":45,"partial_content_html":"..."}` | Turn failed. Client renders any partial HTML + inline `.chat-turn-error` callout with Retry button; clears busy state. *(Note: backend also sets `code` and `message` fields identically so error handling is uniform.)* |
| `turn_aborted` | `{"message_id":45,"partial_content_html":"..."}` | Turn cancelled/aborted. Client renders any partial HTML + muted `"Stopped"` footer; clears busy state. |
| `done` | `{"stopped_reason":"stop\|confirm_pending\|max_iterations\|error\|aborted"}` | **Guaranteed final event on every SSE stream.** Client marks `receivedTerminal = true`, clears watchdog & busy state in `finally`. |

*(Backwards-compatibility note: `handlers_assistant_test.go` and `loop_test.go` will be updated to assert the new `turn_start` / `message_done` / `turn_error` / `done` contract.)*

---

## 5. Safe Markdown Rendering Specification

### 5.1 Architectural Choice & Trade-Off

**Decision: Single authoritative CommonMark-ish renderer in Go (`internal/web/markdown.go`) + pre-wrapped plain-text streaming (`white-space: pre-wrap`) that swaps in server-rendered `content_html` on `message_done` (passed through a tiny client DOM allowlist adopter for defense-in-depth).**

| Criterion | Chosen: Server Go Renderer + Pre-Wrap Stream → HTML Swap | Alternative: Duplicate Full JS Markdown Parser |
|---|---|---|
| **Parser parity** | **Guaranteed 100%** across SSR (`/assistant`), JSON history load, live SSE completion, and `/help/*` articles — one codebase. | Constant risk of subtle drift in table/list/escaping edge cases between Go and JS. |
| **Streaming stability** | Clean `white-space: pre-wrap` with subtle blinking caret while tokens arrive; zero flicker from half-typed `**bold`, partial `[links](...`, or broken pipe tables mid-row. | Re-parsing entire message per token causes layout jumps and broken half-tables during streaming. |
| **Security & testing** | 100% unit-testable in `go test` with hostile XSS corpora; client adds a ~45-line `adoptSafeHTML` DOM allowlist check so even a compromised/buggy HTML payload cannot execute scripts or inject `style=`. | Requires maintaining two security boundaries and browser/Node test harnesses for parser XSS parity. |
| **Trade-off accepted** | Formatted tables/bold appear when the turn finishes (typically 2–8s) rather than mid-stream. Partial replies on abort/error still render via `partial_content_html`. | Live formatting mid-stream at the cost of ~500 lines of duplicated JS parser logic and streaming flicker. |

**User messages:** Rendered as escaped plain text with `white-space: pre-wrap; overflow-wrap: anywhere` (never parsed as markdown tables/headings so pasted receipts, CSV rows, and accounting logs stay literal).

### 5.2 Supported Markdown Grammar (`internal/web/markdown.go`)

Replace both `assistantMarkdown` (`handlers_assistant.go:387-422`, delete it) and the minimal `RenderMarkdown` (`markdown.go`) with ONE enhanced `RenderMarkdown(src string) template.HTML` plus `RenderChatMarkdown(src string) template.HTML` (the only difference: `RenderChatMarkdown` enables soft line breaks `\n` -> `<br>` inside paragraphs and maps `#`..`######` to `<h3>`..`<h6>` so assistant messages never inject page-level `<h1>`/`<h2>` headings inside chat bubbles; `RenderMarkdown` for `/help/*` keeps `<h1>`..`<h6>` and standard paragraph folding).

#### Block Elements
1. **Fenced code blocks**: ```` ``` ```` or `~~~` (optional info string `[a-zA-Z0-9_+-]{1,24}`, e.g. ```` ```json ````). Emits:
   ```html
   <div class="md-code-wrap" data-code-lang="json"><pre><code>...escaped...</code></pre></div>
   ```
   Unclosed fence at EOF auto-closes safely.
2. **GFM Pipe Tables with alignment**:
   - Trigger: header row containing `|` followed immediately by a delimiter row matching `^\s*\|?(\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$` (also handles single-column `|---|`).
   - Alignment per column: `:---:` -> `class="md-align-center"`, `---:` -> `class="md-align-right"`, `:---` or `---` -> `class="md-align-left"` (**CSS classes ONLY — zero `style=` attributes**).
   - Supports escaped pipes `\|` inside cells and inline code spans containing `|` (e.g. `` `a|b` `` does not split columns).
   - Pads missing trailing cells with empty `<td></td>`; ignores extra cells beyond header count.
   - Emits:
     ```html
     <div class="md-table-wrap"><table class="md-table"><thead><tr><th class="md-align-left">...</th></tr></thead><tbody><tr><td class="md-align-right">...</td></tr></tbody></table></div>
     ```
3. **ATX Headings**: `#{1,6} text` (optional trailing `#` stripped).
4. **Horizontal Rules**: `---`, `***`, `___` (≥ 3 identical chars, optional spaces) -> `<hr>`.
5. **Blockquotes**: consecutive lines starting with `>` (optional space). Recursively parses inner blocks (paragraphs, lists, bold, code; nesting capped at depth 3 to prevent stack abuse). Emits `<blockquote>...</blockquote>`.
6. **Lists (unordered `-`, `*`, `+` and ordered `1.` / `1)`)**:
   - Supports nesting up to 3 levels via 2-or-4-space indentation.
   - Switches cleanly between `<ul>` and `<ol>` when list marker kind changes.
7. **Paragraphs & Line Breaks**:
   - Blank line terminates paragraph.
   - Two trailing spaces + `\n` or `\` + `\n` emits `<br>`.
   - In `RenderChatMarkdown`, single `\n` within a paragraph also emits `<br>` (matches Slack/ChatGPT/GitHub comments so multi-line addresses and calculation steps never collapse).

#### Inline Elements (Parsed in Single Left-to-Right Scanner)
1. **Backslash escapes**: `\*`, `\_`, `` \` ``, `\[`, `\]`, `\|`, `\\` emit literal escaped char.
2. **Inline code**: `` `...` `` and ```` ``...`` ```` -> `<code>...escaped...</code>` (contents never parsed for bold/links).
3. **Links**: `[label](url)` (handles balanced single-level parentheses inside URLs like Wikipedia links).
   - URL validation (`isSafeLinkURL`): trim whitespace, reject control chars (`\x00-\x1f`, `\x7f`), reject protocol-relative `//...`, allow ONLY:
     - `https://` or `http://` with non-empty host and `u.User == nil` -> emits `<a href="..." target="_blank" rel="noopener noreferrer">...</a>`
     - Relative app path starting with `/` (and not `//`, e.g. `/sales/42`, `/help/vat-basics`) -> emits `<a href="...">...</a>` (opens in same tab so navigating to invoices/help feels native; note: `/help/*` articles use `RenderMarkdown` which keeps `target="_blank" rel="noopener noreferrer"` on external `http(s)` links and preserves `TestHelpArticlesSlugParityAndBodies`).
     - Any other scheme (`javascript:`, `data:`, `vbscript:`, `file:`, etc.) -> emits escaped plain text of `label` (no `<a>` tag).
4. **Strong + Emphasis**: `***text***` -> `<strong><em>...</em></strong>`.
5. **Strong**: `**text**` or `__text__` (word-boundary check for `__` so `sales_invoice_create` is **never** turned into italic/bold!).
6. **Emphasis**: `*text*` or `_text_` (word-boundary check for `_` so `vat_rate_bp` and `2026_01` stay intact!).
7. **Strikethrough**: `~~text~~` -> `<del>...</del>`.
8. **Everything else**: passed through `html.EscapeString` — raw `<`, `>`, `&`, `"`, `'` are ALWAYS escaped.

### 5.3 Security Invariants (XSS & CSP)
- **Escape-first by construction:** The parser never copies raw input slices unescaped into HTML. Every text node passes through `html.EscapeString`; every `href` passes through `isSafeLinkURL` + `html.EscapeString`.
- **Server tag allowlist:** `p, br, h1, h2, h3, h4, h5, h6, strong, em, del, code, pre, blockquote, hr, ul, ol, li, div, table, thead, tbody, tr, th, td, a`.
- **Server attribute allowlist:** `class` (only `md-table-wrap`, `md-table`, `md-align-left`, `md-align-center`, `md-align-right`, `md-code-wrap`), `data-code-lang`, `href` (validated), `target="_blank"`, `rel="noopener noreferrer"`.
- **Client defense-in-depth (`adoptSafeHTML(target, htmlStr)` in `chat-core.js`):** Parses `htmlStr` via `new DOMParser().parseFromString(htmlStr, "text/html")`, recursively clones ONLY elements in the exact allowlist above, copies ONLY allowed attributes (re-verifying `href` starts with `/`, `http://`, or `https://` and not `//`, dropping `style` and all `on*` attributes), and mounts into `target` via `replaceChildren`.

---

## 6. Tool-Call Grouping & Transcript Projection

### 6.1 Visual & Interaction Design

```text
┌──────────────────────────────────────────────────────────┐
│ [You]  Show unpaid invoices and check Q1 VAT status      │  ← User bubble (right-aligned)
│                                                    12:14 │
└──────────────────────────────────────────────────────────┘

  ▸ ✓ Used 3 tools                                            ← Collapsed by default (32px height!)

  ▼ ✓ Used 3 tools                                            ← Expanded state:
    ┌──────────────────────────────────────────────────────┐
    │ ▸ ✓ sales_invoices_list   status=unpaid       Open → │  ← One compact line per call (28px)
    │ ▸ ✓ vat_return_get        period=2026-Q1      Open → │
    │ ▼ ✕ bank_status_get       No bank import yet         │  ← Expanded row shows JSON:
    │     ┌──────────────────────────────────────────────┐ │
    │     │ Arguments: {}                                │ │
    │     │ Error: No bank transactions imported yet.    │ │
    │     └──────────────────────────────────────────────┘ │
    └──────────────────────────────────────────────────────┘

  ▸ ✕ Used 3 tools · 1 failed · No bank import yet            ← Collapsed state when a tool errored
                                                                (red icon + short error; NEVER auto-opens!)

  ┌────────────────────────────────────────────────────────┐
  │ ⚠ Confirmation required                                │  ← ALWAYS outside tool group, prominent
  │ Mark VAT period 2026-Q1 as filed and lock 2026-01..03. │
  │ [Confirm]  [Cancel]                                    │
  └────────────────────────────────────────────────────────┘

┌──────────────────────────────────────────────────────────┐
│ Assistant                                     12:14  [⧉] │  ← Single assistant bubble, markdown rendered
│ Here are your 2 unpaid invoices:                         │
│ ┌──────────┬──────────┬──────────┐                       │
│ │ Invoice  │ Customer │   Amount │  (scrolls internally) │
│ └──────────┴──────────┴──────────┘                       │
└──────────────────────────────────────────────────────────┘
```

### 6.2 Grouping & Header Label Rules
1. **One group per assistant turn**: All tool calls executed during an assistant turn (even across multiple internal LLM iterations, e.g. `context_get` -> `sales_invoices_list` -> `vat_return_get`) belong to **ONE** `<details class="chat-tool-group">` rendered directly above the assistant's text reply.
2. **Default state**: **Always collapsed** (`open` attribute absent), both during streaming and when loading persisted history. User clicks the summary line to inspect calls.
3. **Header text states** (all localized via i18n):
   - **Thinking (0 tools yet, 0 text yet)**: spinner + `"Assistant is working…"` (`assistant.working`) — shown as a sleek inline status row, replaced by the tool group on first `tool_start` or removed on first `text_delta`.
   - **Streaming with tools running**: spinner + `"Used {total} tools · {running} running"` (or `"Running {name}…"` when `total == 1 && running == 1`).
   - **Completed, 0 errors**: green `✓` + `"Used 1 tool"` / `"Used {n} tools"`.
   - **Completed (or streaming) with ≥ 1 error**: red `✕` + `"Used {n} tools · {e} failed"` + truncated first error summary (`· {short_error}` in muted/error text, `text-overflow: ellipsis`), **without opening the group**.
4. **Expanded tool rows**:
   - Each call is a nested `<details class="chat-tool-item">` with a single-line `<summary>` showing:
     - Status icon: spinner (`running`), green `✓` (`succeeded`), red `✕` (`failed`), amber `⏸` (`awaiting_confirmation`), muted `⊘` (`cancelled`).
     - Monospace tool name (`.chat-tool-name`).
     - Concise 1-line summary (`.chat-tool-summary`, `text-overflow: ellipsis`): while running shows `args_summary`; after result shows `summary || args_summary`.
     - Optional clickable entity link (`<a class="chat-tool-link" href="...">Open →</a>`) when `link` is safe relative path; JS stops click propagation on the `<a>` so clicking it navigates without toggling `<details>`.
   - Expanding a row reveals `.chat-tool-detail`: pretty-printed `Arguments` JSON and `Result` JSON (or `Error` message) in `<pre><code>` capped at `max-height: 12rem; overflow: auto`.
5. **Confirmations**: Never placed inside `<details class="chat-tool-group">`. Rendered as a sibling `<article class="assistant-confirmation chat-confirm-card">` directly below the tool group in the turn container.

### 6.3 Server-Side History Projection (`internal/agent/transcript.go`)

Both SSR (`assistant.html`) and JSON API (`GET /assistant/api/conversations/{id}`) use ONE deterministic projection function `BuildTranscriptTurns(messages []Message, pending []PendingConfirmation, renderHTML func(string) string) []TranscriptTurn`:

```go
type TranscriptTurn struct {
	ID            string                `json:"id"`
	Role          string                `json:"role"` // "user" | "assistant"
	MessageID     int64                 `json:"message_id"`
	Content       string                `json:"content"`
	ContentHTML   string                `json:"content_html,omitempty"` // assistant only, from RenderChatMarkdown
	Attachments   []AttachmentRef       `json:"attachments,omitempty"`  // user only
	Tools         []ToolCallView        `json:"tools,omitempty"`        // grouped across the entire assistant turn
	Confirmations []PendingConfirmation `json:"confirmations,omitempty"`
	Status        string                `json:"status"` // "completed"|"awaiting_confirmation"|"error"|"aborted"|"max_iterations"
	ErrorCode     string                `json:"error_code,omitempty"`
	ErrorMessage  string                `json:"error_message,omitempty"`
	NoticeCode    string                `json:"notice_code,omitempty"`
	CreatedAt     string                `json:"created_at"`
}

type ToolCallView struct {
	CallID      string          `json:"call_id"`
	Name        string          `json:"name"`
	ArgsSummary string          `json:"args_summary"`
	Args        json.RawMessage `json:"args,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Status      string          `json:"status"`
	IsError     bool            `json:"is_error"`
	Summary     string          `json:"summary,omitempty"`
	Link        string          `json:"link,omitempty"`
}
```

**Projection algorithm (handles BOTH new v1.3 single-row turns AND legacy v1.2 multi-row turns):**
1. Iterate `messages` in `id ASC` order.
2. Skip any message with `m.IsInternal == true`.
3. On `role == "user"`: flush any open assistant turn, emit a `user` `TranscriptTurn` with `Attachments` extracted from `ContentParts`.
4. On `role == "assistant"` or legacy `role == "tool"`:
   - Accumulate into a single active `assistant` `TranscriptTurn` until the next visible `user` message (this automatically collapses legacy v1.2 multi-iteration `assistant` + `tool` rows into **one** grouped turn!).
   - If `len(m.TurnParts) > 0`: extract non-empty `text` parts and `tool_call` parts in order.
   - Else (legacy v1.2): merge `m.ToolCalls` with matching `role == "tool"` rows by `tool_call_id` (populating `ArgsSummary` via `SummarizeToolArgs`, `Summary`, `Link`, `IsError`, `Result`), and collect non-empty `m.Content`.
   - Attach matching `pending` confirmations (by `ToolCallID`) to the assistant turn containing that tool call (or to the final turn if unmatched).
   - **Never emit an empty assistant turn**: if an accumulated assistant turn has `Content == ""`, `len(Tools) == 0`, `len(Confirmations) == 0`, and `Status == "completed"`, drop it completely.
   - Render `ContentHTML = renderHTML(Content)` when `Content != ""`.

### 6.4 Aborted & Errored Turn Transcript Appearance
- **Aborted (`status == "aborted"`)**:
  - If `Tools` is non-empty: render collapsed tool group (in-flight calls marked `cancelled`).
  - If `Content != ""`: render assistant bubble with rendered partial markdown + muted footer tag `"Stopped"` (`assistant.turn_aborted`).
  - If `Content == "" && len(Tools) == 0`: render compact muted status line `"Response stopped"` with inline `"Retry"` button (no empty bubble!).
- **Errored (`status == "error"`)**:
  - Preserve any completed tools in the collapsed tool group and any partial markdown in the bubble.
  - Render inline `<div class="chat-turn-error" role="alert">` at the bottom of the turn: red error icon + localized message (`error_message` or fallback for `error_code`) + **"Retry"** button (re-submits the preceding user turn without duplicating the user bubble in the DOM — backend accepts optional `"retry_user_message_id"` or simply resends; simplest & safest: client sends the message text and replaces the failed assistant turn UI in place while backend appends the retry cleanly, OR backend deletes the errored 0-tool assistant row on retry when `retry_message_id` is passed so history stays spotless!). Let's include optional `retry_assistant_message_id` on `POST /assistant/api/messages` so retrying a failed turn replaces the errored assistant row atomically if it had no committed write mutations!

---

## 7. Unified Frontend Architecture & Exact DOM Trees

### 7.1 Shared JS Module Structure (Zero Build Step, CSP-Safe)

Split chat logic out of `app.js` into a dedicated embedded file loaded with `defer`:
- `internal/web/static/chat-core.js` — loaded in `layout.html` ONLY when `{{and .Authenticated .AssistantEnabled (not .IsPrint)}}` (right before `app.js`):
  ```html
  {{if and .Authenticated .AssistantEnabled (not .IsPrint)}}<script src="/static/chat-core.js" defer></script>{{end}}
  <script src="/static/app.js" defer></script>
  ```
- Exposes a single frozen namespace `window.FKChat` (IIFE, `"use strict"`) with 7 composable modules so `/assistant` and the floating widget share **100% of message rendering, streaming, tool grouping, confirmation handling, and composer behavior**:

| Module inside `chat-core.js` | Responsibility |
|---|---|
| `FKChat.SafeHTML` | `adoptSafeHTML(target, html)` allowlist DOM importer; wires per-code-block "Copy" buttons inside `.md-code-wrap`. |
| `FKChat.StreamClient` | `stream(url, opts, handlers)`: Fetch + `ReadableStream` SSE frame parser (safe `try/catch` `JSON.parse`), `: ping` heartbeat handler, **35s stall watchdog** (`setTimeout` reset on every chunk/ping), `AbortController` integration, guarantees `onTerminal` on premature EOF. |
| `FKChat.TurnRenderer` | Pure DOM builders for: `renderUserTurn`, `renderAssistantTurn`, `createLiveAssistantTurn` (lazy bubble creation, live `.chat-tool-group` counter, live error badge without auto-open, `finalize(payload)` swapping `content_html`), `renderConfirmationCard`, `renderEmptyState` (with clickable prompt chips), `renderLoadingSkeleton`, `renderTurnError`. Includes relative/local timestamp (`HH:MM`) and Copy-message button (`navigator.clipboard.writeText` with `"Copied"` feedback). |
| `FKChat.ComposerController` | Shared controller bound to `[data-chat-composer]`: (1) **Enter / Shift+Enter / Ctrl+Cmd+Enter + IME guard** (`event.isComposing \|\| event.keyCode === 229 \|\| composing` never sends; `Ctrl/Meta+Enter` always sends; plain `Enter` without `Shift/Alt` sends on fine pointer `!matchMedia("(pointer: coarse)").matches` and inserts newline on touch/mobile); (2) auto-grow `<textarea>` height (`min 2.5rem`, `max 9rem` via CSS class/height CSSOM `--composer-h`); (3) attachment upload to `POST /assistant/api/attachments` + removable chips; (4) Send/Stop button toggling (`hidden` attribute now works reliably). |
| `FKChat.ScrollManager` | Tracks `isPinnedToBottom` (`scrollHeight - scrollTop - clientHeight <= 48`). Auto-scrolls during `text_delta` ONLY when `isPinnedToBottom` is true. Shows `[data-chat-jump-latest]` pill button when scrolled up during activity or with unread content; clicking smooth-scrolls to bottom and re-pins. |
| `FKChat.SessionController` | Shared stateful chat controller (`new FKChat.SessionController(rootEl, hooks)`): owns `conversationID`, `state` (`idle\|sending\|streaming`), `attached[]`, `lastPrompt`, `activeStream`, `i18n` (parsed from `data-chat-i18n`), tab switching (`chat` \| `library`), Library CRUD, `send()`, `stop()`, `confirm()`, `cancelConfirm()`, `loadConversation()`, `startDraft()`, toast notifications (`showToast(msg, onRetry)`), and hooks (`onConversationCreated`, `onTitleUpdated`, `onBusyChange`, `onPageDirty`). |
| `FKChat.mountWidget(el)` & `FKChat.mountPage(el)` | Thin surface adapters (~120 lines each) called from `app.js`:<br>• `mountWidget`: launcher button, open/minimize persistence, pointer-event drag + resize + double-click reset + viewport clamping (`window.resize`), popover with outside-click + Escape layering, Tab focus trap, in-flow `<main>` fragment refresh bar.<br>• `mountPage`: sidebar active state, live prepend on `conversation_created`, live title sync on `title_updated`, `history.replaceState` URL update, inline rename/delete, no-reload conversation switching. |

### 7.2 Floating Widget Redesign (Intercom / Slack / Claude Bar)

- **Launcher button** (bottom-right when widget is minimized): compact pill with chat icon, label (`Ask Assistant` / `Kysy avustajalta`), and pulsing busy indicator dot when a stream is running while minimized.
- **Header (`.fk-chat-header`, drag handle, `flex: 0 0 auto`, 44px height)**:
  - Left: conversation title (`.fk-chat-title`, defaults to `"Bookkeeping Assistant"`, updates live on `title_updated`, `overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; flex: 1`).
  - Right (`.fk-chat-header-actions`, `flex: 0 0 auto`): 4 compact icon+tooltip buttons (`aria-label` + `title`):
    1. **Conversations** (`☰` / list icon, `data-chat-conversations`, `aria-expanded`, `aria-haspopup="menu"`) — opens popover right below header.
    2. **New chat** (`+` icon, `data-chat-new`) — instant zero-request draft mode.
    3. **Expand to full page** (`⤢` icon, `<a data-chat-full-link href="/assistant">`, updates to `/assistant/{id}` when a conversation is active).
    4. **Minimize** (`−` icon, `data-chat-minimize`).
- **Mode tabs bar (`.fk-chat-tabs`, `flex: 0 0 auto`)**: compact segmented control (`Chat` | `Library`) using `role="tablist"` / `role="tab"` / `aria-selected`.
- **Body (`.fk-chat-panel`, `flex: 1 1 0; min-height: 0; min-width: 0`)**:
  - **Chat panel**:
    1. `.chat-transcript-wrap` (`position: relative; flex: 1 1 0; min-height: 0; display: flex; flex-direction: column`):
       - `.chat-transcript` (`flex: 1 1 0; min-height: 0; overflow-y: auto; overflow-x: hidden`)
       - `<button class="chat-jump-latest" data-chat-jump-latest hidden>` (positioned inside `.chat-transcript-wrap`, bottom-center above footer)
    2. `.chat-toast` (`data-chat-toast`, `role="alert"`, `hidden`, `flex: 0 0 auto`) — dismissible error banner with Retry action.
    3. `.fk-chat-updates` (`data-chat-updates`, `role="status"`, `hidden`, `flex: 0 0 auto`) — **in-flow flex item directly above composer** (NEVER `position: absolute`, so it can never overlap the composer!).
    4. `.chat-composer-wrap` (`flex: 0 0 auto`) — attached file chips + auto-growing `<textarea>` + footer toolbar (Attach button, subtle shortcut hint on desktop, Send / Stop button).
  - **Library panel** (`hidden` by default, `flex: 1 1 0; min-height: 0; overflow-y: auto`): user's uploaded files with Preview, Attach, Delete.
- **Drag behavior (Desktop `> 760px`)**:
  - Initiated on `pointerdown` on `[data-chat-drag-handle]` ONLY when `event.button === 0` and `!event.target.closest("button, a, input, [data-chat-conversation-list]")`.
  - Calls `event.preventDefault()`, `dragHandle.setPointerCapture(event.pointerId)`, adds `.is-dragging` class to widget (sets `user-select: none`).
  - Formula (fixes inverted vertical sign bug):
    ```js
    var dx = e.clientX - startX;
    var dy = e.clientY - startY;
    var rect = widget.getBoundingClientRect();
    var maxRight = Math.max(8, window.innerWidth - rect.width - 8);
    var maxBottom = Math.max(8, window.innerHeight - rect.height - 8);
    state.right = clamp(startRight - dx, 8, maxRight);
    state.bottom = clamp(startBottom - dy, 8, maxBottom);
    ```
  - Cleans up listeners and `.is-dragging` on BOTH `pointerup` and `pointercancel`; persists to `localStorage` (`fk_chat_ui_v2`).
- **Resize handle (`.fk-chat-resize-handle`, top-left corner, Desktop `> 760px`)**:
  - `pointerdown` with `setPointerCapture`, `pointermove`, `pointerup`, `pointercancel`.
  - Clamps `w` ∈ `[320, Math.min(720, window.innerWidth - 16)]` and `h` ∈ `[400, Math.min(window.innerHeight * 0.85, window.innerHeight - 16)]`, then re-clamps `right` and `bottom` so the widget never clips outside the viewport.
  - **Double-click** (`dblclick`) on resize handle OR drag handle resets geometry to default (`w: 400, h: 560, right: 20, bottom: 20`).
  - `window.addEventListener("resize", clampGeometryToViewport)` keeps widget reachable after viewport shrinks.
- **Popover & Escape / Focus Management**:
  - Clicking outside `[data-chat-conversation-list]` and `[data-chat-conversations]` (via `document` `pointerdown` listener) closes the popover and sets `aria-expanded="false"`.
  - Pressing `Escape` inside widget:
    1. If conversations popover is open -> closes popover and returns focus to `[data-chat-conversations]` (does NOT minimize widget!).
    2. Else -> minimizes widget (`setOpen(false)`) and returns focus to `[data-chat-launcher]`.
  - Opening widget: focuses `[data-chat-message]` textarea directly (so user can type immediately!).
  - `Tab` / `Shift+Tab` inside open widget cycles through visible focusable elements inside `#fk-chat-widget` (excluding `[hidden]` and `.is-hidden` descendants).
- **Persistence (`localStorage` key `fk_chat_ui_v2`)**:
  `{ open: boolean, w: number, h: number, right: number, bottom: number, activeConvId: string, activeTab: "chat"|"library" }`. Validates every field on load and clamps geometry against current `window.innerWidth`/`innerHeight`.

### 7.3 Exact DOM Tree — Floating Widget (`internal/web/templates/layout.html`)

Placed right before `</body>` (outside `<main id="main-content">`), guarded by `{{if and .Authenticated .AssistantEnabled (ne .ActiveNav "assistant") (not .IsPrint)}}`:

```html
<div class="fk-chat-launcher-wrap no-print" data-chat-launcher-wrap>
  <button type="button" class="fk-chat-launcher" data-chat-launcher
          aria-controls="fk-chat-widget" aria-expanded="false">
    <span class="fk-chat-launcher-icon" aria-hidden="true">💬</span>
    <span class="fk-chat-launcher-label">{{T .Lang "assistant.open_btn"}}</span>
    <span class="fk-chat-busy" data-chat-busy hidden aria-label="{{T .Lang "assistant.busy"}}"></span>
  </button>
</div>

<section id="fk-chat-widget"
         class="fk-chat-widget no-print"
         data-chat-widget
         data-csrf="{{.CSRFToken}}"
         data-chat-i18n="{{.ChatI18nJSON}}"
         role="dialog"
         aria-modal="false"
         aria-labelledby="fk-chat-widget-title"
         tabindex="-1"
         hidden>

  <header class="fk-chat-header" data-chat-drag-handle>
    <h2 id="fk-chat-widget-title" class="fk-chat-title" data-chat-title>{{T .Lang "assistant.widget_title"}}</h2>
    <div class="fk-chat-header-actions">
      <button type="button" class="btn btn-icon btn-ghost" data-chat-conversations
              aria-expanded="false" aria-haspopup="menu" aria-controls="fk-chat-conv-popover"
              aria-label="{{T .Lang "assistant.conversations"}}" title="{{T .Lang "assistant.conversations"}}">☰</button>
      <button type="button" class="btn btn-icon btn-ghost" data-chat-new
              aria-label="{{T .Lang "assistant.new_conversation"}}" title="{{T .Lang "assistant.new_conversation"}}">+</button>
      <a class="btn btn-icon btn-ghost" data-chat-full-link href="/assistant"
         aria-label="{{T .Lang "assistant.open_full"}}" title="{{T .Lang "assistant.open_full"}}">⤢</a>
      <button type="button" class="btn btn-icon btn-ghost" data-chat-minimize
              aria-label="{{T .Lang "assistant.minimize"}}" title="{{T .Lang "assistant.minimize"}}">−</button>
    </div>
    <div id="fk-chat-conv-popover" class="fk-chat-conversation-popover" data-chat-conversation-list role="menu" hidden></div>
  </header>

  <div class="fk-chat-tabs" role="tablist" aria-label="{{T .Lang "assistant.workspace"}}">
    <button type="button" class="chat-tab is-active" role="tab" id="fk-tab-chat"
            aria-selected="true" aria-controls="fk-panel-chat" data-chat-tab="chat">{{T .Lang "assistant.chat_tab"}}</button>
    <button type="button" class="chat-tab" role="tab" id="fk-tab-library"
            aria-selected="false" aria-controls="fk-panel-library" data-chat-tab="library">{{T .Lang "assistant.library_tab"}}</button>
  </div>

  <section id="fk-panel-chat" class="fk-chat-panel" role="tabpanel" aria-labelledby="fk-tab-chat" data-chat-panel="chat">
    <div class="chat-transcript-wrap">
      <div class="chat-transcript" data-chat-messages role="log" aria-live="polite" aria-relevant="additions text"></div>
      <button type="button" class="btn btn-sm btn-ghost chat-jump-latest" data-chat-jump-latest hidden>
        ↓ {{T .Lang "assistant.jump_latest"}}
      </button>
    </div>

    <div class="chat-toast" data-chat-error role="alert" hidden></div>

    <div class="fk-chat-updates" data-chat-updates role="status" hidden>
      <span>{{T .Lang "assistant.page_updated"}}</span>
      <button type="button" class="btn btn-sm btn-ghost" data-chat-refresh>{{T .Lang "assistant.refresh"}}</button>
    </div>

    <div class="chat-composer-wrap">
      <div class="chat-attached" data-chat-attached aria-live="polite"></div>
      <form class="chat-composer" data-chat-composer>
        <label class="sr-only" for="fk-chat-message">{{T .Lang "assistant.message_label"}}</label>
        <textarea id="fk-chat-message" class="chat-input" name="message" rows="2" maxlength="32768"
                  data-chat-input placeholder="{{T .Lang "assistant.message_placeholder"}}"></textarea>
        <div class="chat-composer-bar">
          <label class="btn btn-sm btn-ghost chat-attach-btn">
            <span aria-hidden="true">📎</span> {{T .Lang "assistant.attach"}}
            <input type="file" data-chat-file accept=".jpg,.jpeg,.png,.webp,.pdf,.txt,.csv,.md">
          </label>
          <span class="chat-shortcut-hint">{{T .Lang "assistant.shortcut_hint"}}</span>
          <div class="chat-composer-submit">
            <button type="submit" class="btn btn-sm btn-primary" data-chat-send>{{T .Lang "assistant.send"}}</button>
            <button type="button" class="btn btn-sm btn-danger" data-chat-stop hidden>{{T .Lang "assistant.stop"}}</button>
          </div>
        </div>
      </form>
    </div>
  </section>

  <section id="fk-panel-library" class="fk-chat-panel fk-chat-library-panel" role="tabpanel"
           aria-labelledby="fk-tab-library" data-chat-panel="library" hidden>
    <div class="chat-library-body" data-chat-library></div>
  </section>

  <button type="button" class="fk-chat-resize-handle" data-chat-resize
          aria-label="{{T .Lang "assistant.resize"}}" title="{{T .Lang "assistant.resize_hint"}}"></button>
</section>
```

### 7.4 Exact DOM Tree — Full-Page Workspace (`internal/web/templates/assistant.html`)

Reuses the exact same `data-chat-*` contract as the widget so `SessionController`, `TurnRenderer`, `ComposerController`, and `ScrollManager` bind identically:

```html
<section class="assistant-page"
         data-assistant-page
         data-conversation-id="{{if .Conversation}}{{.Conversation.ID}}{{end}}"
         data-csrf="{{.CSRFToken}}"
         data-chat-i18n="{{.ChatI18nJSON}}">

  <header class="page-head assistant-heading">
    <h1 class="page-title">{{T .Lang "assistant.title"}}</h1>
    <a class="btn btn-sm btn-ghost" href="/settings/assistant">{{T .Lang "assistant.memory_link"}}</a>
  </header>

  <div class="assistant-layout">
    <aside class="card assistant-sidebar" aria-label="{{T .Lang "assistant.conversations"}}">
      <a class="btn btn-primary assistant-new" href="/assistant" data-chat-new>
        + {{T .Lang "assistant.new_conversation"}}
      </a>
      <nav class="assistant-conversations" data-assistant-sidebar-list>
        {{range .Conversations}}
        <a class="assistant-conversation{{if and $.Conversation (eq $.Conversation.ID .ID)}} is-active{{end}}"
           data-conversation-id="{{.ID}}" href="/assistant/{{.ID}}">
          <strong data-conv-title>{{.Title}}</strong>
          {{if .LastMessagePreview}}<span data-conv-preview>{{.LastMessagePreview}}</span>{{end}}
        </a>
        {{else}}
        <p class="muted" data-no-conversations>{{T $.Lang "assistant.no_conversations"}}</p>
        {{end}}
      </nav>
    </aside>

    <div class="assistant-workspace">
      <div class="assistant-tabs" role="tablist" aria-label="{{T .Lang "assistant.workspace"}}">
        <button type="button" class="chat-tab is-active" role="tab" id="asst-tab-chat"
                aria-selected="true" aria-controls="asst-panel-chat" data-chat-tab="chat">{{T .Lang "assistant.chat_tab"}}</button>
        <button type="button" class="chat-tab" role="tab" id="asst-tab-library"
                aria-selected="false" aria-controls="asst-panel-library" data-chat-tab="library">{{T .Lang "assistant.library_tab"}}</button>
      </div>

      <section id="asst-panel-chat" class="card assistant-chat" role="tabpanel" aria-labelledby="asst-tab-chat" data-chat-panel="chat">
        <header class="assistant-chat-head" data-chat-conv-header{{if not .Conversation}} hidden{{end}}>
          <h2 class="section-title chat-conv-title" data-chat-title>{{if .Conversation}}{{.Conversation.Title}}{{end}}</h2>
          <div class="btn-group">
            <form method="post" action="{{if .Conversation}}/assistant/{{.Conversation.ID}}/rename{{end}}"
                  class="assistant-rename" data-chat-rename-form>
              <input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
              <label class="sr-only" for="assistant-title">{{T .Lang "assistant.rename"}}</label>
              <input id="assistant-title" name="title" value="{{if .Conversation}}{{.Conversation.Title}}{{end}}" maxlength="120" data-chat-rename-input>
              <button type="submit" class="btn btn-sm btn-ghost">{{T .Lang "assistant.rename"}}</button>
            </form>
            <form method="post" action="{{if .Conversation}}/assistant/{{.Conversation.ID}}/delete{{end}}" data-chat-delete-form>
              <input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
              <button type="submit" class="btn btn-sm btn-ghost">{{T .Lang "assistant.delete"}}</button>
            </form>
          </div>
        </header>

        <div class="chat-transcript-wrap">
          <div class="chat-transcript" data-chat-messages role="log" aria-live="polite" aria-relevant="additions text">
            {{if .Turns}}
              {{range .Turns}}
                <!-- SSR-rendered turns using identical classes to TurnRenderer:
                     .chat-turn-user, .chat-turn-assistant, details.chat-tool-group,
                     details.chat-tool-item, .assistant-confirmation.chat-confirm-card,
                     .chat-bubble > .md-content (using assistantMarkdown -> RenderChatMarkdown),
                     .chat-turn-error, .chat-turn-aborted -->
              {{end}}
            {{else}}
              <div class="chat-empty-state" data-chat-empty>
                <h2 class="section-title">{{T .Lang "assistant.welcome"}}</h2>
                <p class="muted">{{T .Lang "assistant.empty_subtitle"}}</p>
                <div class="chat-prompt-chips">
                  <button type="button" class="btn btn-sm btn-ghost" data-prompt-chip>{{T .Lang "assistant.prompt_example_1"}}</button>
                  <button type="button" class="btn btn-sm btn-ghost" data-prompt-chip>{{T .Lang "assistant.prompt_example_2"}}</button>
                  <button type="button" class="btn btn-sm btn-ghost" data-prompt-chip>{{T .Lang "assistant.prompt_example_3"}}</button>
                </div>
              </div>
            {{end}}
          </div>
          <button type="button" class="btn btn-sm btn-ghost chat-jump-latest" data-chat-jump-latest hidden>
            ↓ {{T .Lang "assistant.jump_latest"}}
          </button>
        </div>

        <div class="chat-toast" data-chat-error role="alert" hidden></div>

        <div class="chat-composer-wrap">
          <div class="chat-attached" data-chat-attached aria-live="polite"></div>
          <form class="chat-composer" data-chat-composer>
            <label class="sr-only" for="assistant-message">{{T .Lang "assistant.message_label"}}</label>
            <textarea id="assistant-message" class="chat-input" name="message" rows="2" maxlength="32768"
                      data-chat-input placeholder="{{T .Lang "assistant.message_placeholder"}}"></textarea>
            <div class="chat-composer-bar">
              <label class="btn btn-sm btn-ghost chat-attach-btn">
                <span aria-hidden="true">📎</span> {{T .Lang "assistant.attach"}}
                <input type="file" data-chat-file accept=".jpg,.jpeg,.png,.webp,.pdf,.txt,.csv,.md">
              </label>
              <span class="chat-shortcut-hint">{{T .Lang "assistant.shortcut_hint"}}</span>
              <div class="chat-composer-submit">
                <button type="submit" class="btn btn-sm btn-primary" data-chat-send>{{T .Lang "assistant.send"}}</button>
                <button type="button" class="btn btn-sm btn-danger" data-chat-stop hidden>{{T .Lang "assistant.stop"}}</button>
              </div>
            </div>
          </form>
        </div>
      </section>

      <section id="asst-panel-library" class="card assistant-library" role="tabpanel"
               aria-labelledby="asst-tab-library" data-chat-panel="library" hidden>
        <h2 class="section-title">{{T .Lang "assistant.library_title"}}</h2>
        <div class="chat-library-body" data-chat-library>
          <!-- SSR initial list for no-JS fallback, hydrated by SessionController on Library tab open -->
        </div>
      </section>
    </div>
  </div>
</section>
```

---

## 8. CSS Tokens & Exact Layout Rules (`internal/web/static/app.css`)

### 8.1 New CSS Custom Properties (Added to ALL 4 Theme Blocks)

Must be added identically to `:root`, `[data-theme="dark"], [data-resolved-theme="dark"]`, `@media (prefers-color-scheme: dark)`, and `@media print` so `TestThemeCSSAndTemplateCSP` passes:

| Token | Light & Print | Dark & Auto-Dark | Purpose |
|---|---|---|---|
| `--chat-code-bg` | `#f1f5f9` | `#0b1220` | Fenced/inline code background inside bubbles |
| `--chat-table-stripe` | `#f8fafc` | `#162032` | Subtle zebra striping in markdown tables |
| `--chat-skeleton-bg` | `#e2e8f0` | `#334155` | Loading skeleton shimmer bars |
| `--chat-shadow` | `0 12px 32px rgba(17, 24, 39, 0.16)` | `0 12px 32px rgba(0, 0, 0, 0.55)` | Elevated floating widget & popover shadow |

### 8.2 Critical Cascade & Layout Rules (Exact CSS Specification)

```css
/* 1. ALWAYS place visibility primitives at the END of app.css (highest cascade priority) */
[hidden] {
  display: none !important;
}
.is-hidden {
  display: none !important;
}

/* 2. Floating widget shell — strict flex column, zero overflow leak */
.fk-chat-widget {
  position: fixed;
  right: var(--chat-right, 1.25rem);
  bottom: var(--chat-bottom, 1.25rem);
  z-index: 90;
  display: flex;
  flex-direction: column;
  width: var(--chat-w, 400px);
  height: var(--chat-h, 560px);
  min-width: 320px;
  max-width: calc(100vw - 1rem);
  min-height: 400px;
  max-height: calc(100vh - 1rem);
  overflow: hidden;
  border: 1px solid var(--border);
  border-radius: var(--radius);
  background: var(--surface);
  box-shadow: var(--chat-shadow);
}
.fk-chat-widget.is-dragging,
.fk-chat-widget.is-resizing {
  user-select: none;
}

/* 3. Non-shrinking header & tabs */
.fk-chat-header {
  position: relative;
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.4rem;
  min-height: 2.75rem;
  padding: 0.4rem 0.5rem 0.4rem 0.75rem;
  border-bottom: 1px solid var(--border);
  background: var(--surface-muted);
  cursor: grab;
  touch-action: none;
}
.fk-chat-widget.is-dragging .fk-chat-header { cursor: grabbing; }
.fk-chat-title {
  margin: 0;
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 0.92rem;
  font-weight: 700;
}
.fk-chat-header-actions {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  gap: 0.2rem;
}
.btn-icon {
  min-width: 2rem;
  min-height: 2rem;
  padding: 0.2rem 0.35rem;
  font-size: 0.9rem;
  line-height: 1;
}

.fk-chat-tabs,
.assistant-tabs {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  gap: 0.25rem;
  padding: 0.35rem 0.65rem;
  border-bottom: 1px solid var(--border);
  background: var(--surface);
}
.chat-tab {
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--ink-muted);
  padding: 0.3rem 0.7rem;
  font: inherit;
  font-size: 0.85rem;
  font-weight: 600;
  cursor: pointer;
}
.chat-tab.is-active {
  background: var(--surface-muted);
  border-color: var(--border);
  color: var(--ink);
}

/* 4. Active panel & scrollable transcript — flex: 1 1 0 + min-height/min-width: 0 */
.fk-chat-panel {
  flex: 1 1 0;
  min-height: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.fk-chat-library-panel {
  overflow-y: auto;
  padding: 0.65rem;
}
.chat-transcript-wrap {
  position: relative;
  flex: 1 1 0;
  min-height: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
}
.chat-transcript {
  flex: 1 1 0;
  min-height: 0;
  min-width: 0;
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  align-content: start;
  gap: 0.65rem;
  overflow-y: auto;
  overflow-x: hidden;
  padding: 0.75rem;
}

/* 5. In-flow updates pill, error toast, composer (NEVER absolute over composer!) */
.chat-toast,
.fk-chat-updates {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
  margin: 0.35rem 0.65rem 0;
  padding: 0.4rem 0.6rem;
  border-radius: 8px;
  font-size: 0.84rem;
}
.chat-toast {
  background: var(--error-bg);
  border: 1px solid var(--error-border);
  color: var(--error-ink);
}
.fk-chat-updates {
  background: var(--surface-muted);
  border: 1px solid var(--border);
  color: var(--ink);
}

.chat-composer-wrap {
  flex: 0 0 auto;
  border-top: 1px solid var(--border);
  padding: 0.5rem 0.65rem 0.65rem;
  background: var(--surface);
}
.chat-input {
  width: 100%;
  min-height: 2.5rem;
  max-height: 9rem;
  height: var(--composer-h, auto);
  resize: none;
  overflow-y: auto;
  line-height: 1.4;
}
.chat-composer-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.4rem;
  margin-top: 0.4rem;
  flex-wrap: wrap;
}
.chat-shortcut-hint {
  font-size: 0.75rem;
  color: var(--ink-muted);
  margin-right: auto;
}

/* 6. Jump-to-latest pill */
.chat-jump-latest {
  position: absolute;
  left: 50%;
  bottom: 0.5rem;
  transform: translateX(-50%);
  z-index: 3;
  box-shadow: var(--shadow);
  border-radius: 999px;
}

/* 7. Messages & Markdown content (360px safe, tables scroll inside own wrapper) */
.chat-turn {
  display: flex;
  flex-direction: column;
  gap: 0.4rem;
  min-width: 0;
}
.chat-bubble {
  max-width: 92%;
  min-width: 0;
  padding: 0.6rem 0.8rem;
  border: 1px solid var(--border);
  border-radius: var(--radius);
  overflow-wrap: anywhere;
  font-size: 0.92rem;
}
.assistant-message-user {
  align-self: flex-end;
  background: var(--chat-user-bg);
}
.assistant-message-user .chat-user-text {
  white-space: pre-wrap;
  margin: 0;
}
.assistant-message-agent {
  align-self: flex-start;
  width: 100%;
  max-width: 100%;
  background: var(--chat-assistant-bg);
}
.chat-bubble-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
  margin-bottom: 0.3rem;
  font-size: 0.78rem;
  color: var(--ink-muted);
}
.chat-streaming-text {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

/* Markdown typography inside bubbles */
.md-content { min-width: 0; }
.md-content > :first-child { margin-top: 0; }
.md-content > :last-child { margin-bottom: 0; }
.md-content p, .md-content ul, .md-content ol, .md-content blockquote { margin: 0.45rem 0; }
.md-content ul, .md-content ol { padding-left: 1.35rem; }
.md-content h3, .md-content h4, .md-content h5, .md-content h6 { margin: 0.7rem 0 0.3rem; font-size: 0.96rem; line-height: 1.3; }
.md-content h3 { font-size: 1.02rem; }
.md-content blockquote {
  border-left: 3px solid var(--primary);
  padding: 0.25rem 0.65rem;
  background: var(--surface-muted);
  border-radius: 0 6px 6px 0;
  color: var(--ink-muted);
}
.md-content hr { border: 0; border-top: 1px solid var(--border); margin: 0.65rem 0; }
.md-content code {
  background: var(--chat-code-bg);
  padding: 0.1rem 0.3rem;
  border-radius: 4px;
  font-size: 0.86em;
}
.md-code-wrap {
  position: relative;
  margin: 0.5rem 0;
  border: 1px solid var(--border);
  border-radius: 6px;
  background: var(--chat-code-bg);
  overflow: hidden;
}
.md-code-wrap pre {
  margin: 0;
  padding: 0.6rem 0.75rem;
  overflow-x: auto;
  max-width: 100%;
  font-size: 0.82rem;
  line-height: 1.45;
}
.md-code-wrap pre code { background: transparent; padding: 0; }
.md-table-wrap {
  width: 100%;
  max-width: 100%;
  overflow-x: auto;
  -webkit-overflow-scrolling: touch;
  margin: 0.5rem 0;
  border: 1px solid var(--border);
  border-radius: 6px;
}
.md-table {
  width: max-content;
  min-width: 100%;
  border-collapse: collapse;
  font-size: 0.84rem;
}
.md-table th, .md-table td {
  padding: 0.35rem 0.55rem;
  border-bottom: 1px solid var(--border);
  vertical-align: top;
}
.md-table thead th {
  background: var(--surface-muted);
  font-weight: 600;
  white-space: nowrap;
}
.md-table tbody tr:nth-child(even) { background: var(--chat-table-stripe); }
.md-table tbody tr:last-child td { border-bottom: 0; }
.md-align-left { text-align: left; }
.md-align-center { text-align: center; }
.md-align-right { text-align: right; font-variant-numeric: tabular-nums; }

/* 8. Compact Slack-style Tool Group (collapsed ~32px, never pushes reply off-screen) */
.chat-tool-group {
  width: 100%;
  min-width: 0;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: var(--chat-tool-bg);
  font-size: 0.82rem;
}
.chat-tool-group.has-error { border-color: var(--error-border); }
.chat-tool-group > summary {
  display: flex;
  align-items: center;
  gap: 0.4rem;
  padding: 0.35rem 0.6rem;
  cursor: pointer;
  list-style: none;
  color: var(--ink-muted);
  min-width: 0;
}
.chat-tool-group > summary::-webkit-details-marker { display: none; }
.chat-tool-group > summary::before {
  content: "▸";
  flex: 0 0 auto;
  transition: transform 0.15s ease;
}
.chat-tool-group[open] > summary::before { transform: rotate(90deg); }
.chat-tool-group-label {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.chat-tool-list {
  list-style: none;
  margin: 0;
  padding: 0.2rem 0.45rem 0.45rem;
  display: flex;
  flex-direction: column;
  gap: 0.25rem;
  border-top: 1px solid var(--border);
}
.chat-tool-item > summary {
  display: flex;
  align-items: center;
  gap: 0.4rem;
  padding: 0.25rem 0.35rem;
  border-radius: 6px;
  cursor: pointer;
  list-style: none;
  min-width: 0;
}
.chat-tool-item > summary:hover { background: var(--surface-muted); }
.chat-tool-item > summary::-webkit-details-marker { display: none; }
.chat-tool-name {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 0.78rem;
  font-weight: 600;
  color: var(--ink);
  flex: 0 0 auto;
}
.chat-tool-summary {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--ink-muted);
}
.chat-tool-detail {
  margin: 0.25rem 0 0.25rem 1.25rem;
  padding: 0.45rem 0.55rem;
  border-radius: 6px;
  background: var(--chat-code-bg);
  border: 1px solid var(--border);
  max-height: 12rem;
  overflow: auto;
  font-size: 0.76rem;
}
.chat-tool-detail pre { margin: 0.2rem 0 0.4rem; white-space: pre-wrap; word-break: break-word; }
.chat-status-icon { flex: 0 0 auto; font-weight: 700; width: 1rem; text-align: center; }
.chat-status-ok { color: var(--success-ink); }
.chat-status-error { color: var(--error-ink); }
.chat-status-warn { color: var(--warn-ink); }
.chat-spinner {
  display: inline-block;
  width: 0.75rem;
  height: 0.75rem;
  border: 2px solid var(--border);
  border-top-color: var(--primary);
  border-radius: 50%;
  animation: fk-spin 0.8s linear infinite;
}
@keyframes fk-spin { to { transform: rotate(360deg); } }
@media (prefers-reduced-motion: reduce) {
  .chat-spinner { animation: none; }
  .chat-tool-group > summary::before { transition: none; }
}

/* 9. Confirmations — MUST remain AFTER --chat-tool-bg rules (TestThemeContrast invariant) */
.assistant-confirmation {
  border-color: var(--warn-border);
  background: var(--warn-bg);
  color: var(--ink);
  padding: 0.75rem 0.9rem;
  border-radius: var(--radius);
  border-width: 1px;
  border-style: solid;
}

/* 10. Full-page /assistant layout */
.assistant-chat {
  display: flex;
  flex-direction: column;
  height: calc(100vh - 13rem);
  min-height: 28rem;
  padding: 0;
  overflow: hidden;
}
.assistant-chat-head {
  flex: 0 0 auto;
  padding: 0.75rem 1rem;
  border-bottom: 1px solid var(--border);
}

/* 11. Mobile & 360px rules */
@media (max-width: 760px) {
  .fk-chat-widget {
    inset: auto 0 0 0;
    width: 100%;
    max-width: 100%;
    height: 85dvh;
    max-height: 85dvh;
    min-width: 0;
    min-height: 0;
    border-radius: var(--radius) var(--radius) 0 0;
  }
  .chat-shortcut-hint { display: none; }
  .btn-icon { min-width: 2.5rem; min-height: 2.5rem; }
  .assistant-chat { height: calc(100dvh - 10rem); min-height: 24rem; }
}
```

---

## 9. Bilingual Copy (`internal/i18n/en.go` & `internal/i18n/fi.go`)

All new keys MUST be added to both files (`TestCatalogueParity` & `TestTemplateKeysExist`). `baseView.ChatI18nJSON` serializes the subset needed by `chat-core.js` as a single JSON map on `data-chat-i18n`.

| Key | English (`en.go`) | Finnish (`fi.go`) |
|---|---|---|
| `assistant.working` | `Assistant is working…` | `Avustaja työskentelee…` |
| `assistant.tool_used_one` | `Used 1 tool` | `Käytti 1 työkalua` |
| `assistant.tool_used_many` | `Used %d tools` | `Käytti %d työkalua` |
| `assistant.tool_running_suffix` | `%d running` | `%d käynnissä` |
| `assistant.tool_failed_suffix` | `%d failed` | `%d epäonnistui` |
| `assistant.tool_args_label` | `Arguments` | `Parametrit` |
| `assistant.tool_result_label` | `Result` | `Tulos` |
| `assistant.tool_cancelled` | `Cancelled` | `Peruutettu` |
| `assistant.turn_aborted` | `Response stopped.` | `Vastaus pysäytettiin.` |
| `assistant.turn_max_iterations` | `Reached the tool step limit for this turn.` | `Tämän vuoron työkaluvaiheiden enimmäismäärä täyttyi.` |
| `assistant.stream_stalled` | `The connection stalled. Please retry.` | `Yhteys pysähtyi. Yritä uudelleen.` |
| `assistant.stream_interrupted` | `The response ended unexpectedly.` | `Vastaus keskeytyi odottamatta.` |
| `assistant.stream_timeout` | `The request timed out. Please retry.` | `Pyyntö aikakatkaistiin. Yritä uudelleen.` |
| `assistant.copy` | `Copy` | `Kopioi` |
| `assistant.copied` | `Copied` | `Kopioitu` |
| `assistant.jump_latest` | `Jump to latest` | `Siirry uusimpaan` |
| `assistant.shortcut_hint` | `Enter to send · Shift+Enter for new line` | `Enter lähettää · Shift+Enter uusi rivi` |
| `assistant.resize_hint` | `Drag to resize · Double-click to reset` | `Vedä muuttaaksesi kokoa · Kaksoisnapsauta palauttaaksesi` |
| `assistant.empty_subtitle` | `Ask about invoices, VAT returns, bank imports, or Finnish Oy bookkeeping.` | `Kysy laskuista, ALV-ilmoituksista, tiliotteista tai osakeyhtiön kirjanpidosta.` |
| `assistant.prompt_example_1` | `Summarize our unpaid sales invoices` | `Tee yhteenveto maksamattomista myyntilaskuistamme` |
| `assistant.prompt_example_2` | `Check our current VAT return status` | `Tarkista nykyisen ALV-kauden tilanne` |
| `assistant.prompt_example_3` | `How do I book a reverse-charge SaaS invoice?` | `Miten kirjaan käännetyn verovelvollisuuden SaaS-laskun?` |
| `assistant.loading` | `Loading conversation…` | `Ladataan keskustelua…` |
| `assistant.remove_attachment` | `Remove attachment` | `Poista liite` |
| `assistant.dismiss` | `Dismiss` | `Sulje` |

---

## 10. Accessibility Specification (WCAG 2.1 AA)

1. **Roles & Live Regions**:
   - Widget container: `role="dialog"`, `aria-modal="false"`, `aria-labelledby="fk-chat-widget-title"`.
   - Transcript feed: `role="log"`, `aria-live="polite"`, `aria-relevant="additions text"`.
   - Error toast & inline turn errors: `role="alert"`. Page updates bar: `role="status"`.
   - Mode switcher: `role="tablist"` + `role="tab"` + `aria-selected` + `role="tabpanel"` (supports Left/Right arrow key tab switching).
   - Conversations popover: `role="menu"` with `role="menuitem"` buttons, `aria-expanded` & `aria-controls` on trigger.
2. **Keyboard & Focus Management**:
   - Opening widget focuses `<textarea data-chat-input>` immediately.
   - `Tab` / `Shift+Tab` inside the open widget wraps among visible focusable controls inside `#fk-chat-widget`.
   - `Escape`: closes conversations popover first (restoring focus to `[data-chat-conversations]`); if no popover is open, minimizes widget and restores focus to `[data-chat-launcher]`.
   - `Enter` sends on desktop fine-pointer devices (strictly gated on `!event.isComposing && event.keyCode !== 229 && !composing`); `Shift+Enter` inserts newline; `Ctrl+Enter` / `Cmd+Enter` always sends; touch/coarse-pointer devices use `Enter` for newline and the 44×44px Send button to submit.
   - Tool groups and tool items use native `<details>`/`<summary>`, giving built-in Enter/Space toggle and screen-reader expanded state announcement.
3. **Motion & Contrast**:
   - Spinner animation and chevron transitions respect `@media (prefers-reduced-motion: reduce)`.
   - All light/dark/print tokens meet WCAG AA contrast (≥ 4.5:1 text, ≥ 3:1 UI borders) verified automatically by `TestThemeContrast`.

---

## 11. Numbered Implementation Order

Execute strictly in phases; every phase must pass `go test -race ./...` and `golangci-lint run` before proceeding.

1. **Phase 1 — Migration & Store (`internal/db/migrations/0010_chat_ux_v13.sql`, `internal/agent/store.go`, `confirmation.go`)**
   - Add migration `0010_chat_ux_v13.sql` (`title_manual`, `title_auto_generated`, `turn_parts_json`, `turn_status`, `error_code`, `error_message`, `is_internal`, empty-conversation cleanup, legacy backfill).
   - Add `TurnPart`, `CreateConversationWithFirstMessage`, `UpdateAssistantTurn`, `SetAutoTitle` (`WHERE title_manual = 0`), `RenameConversation` (`SET title_manual = 1`), `DeleteErroredAssistantTurn` (for clean retry), and `ListConversations` empty-row filtering.
   - Update `confirmation.go` so confirm/cancel updates `turn_parts_json` in place and inserts `is_internal = 1` pairing notes.
2. **Phase 2 — Server Markdown Renderer & i18n (`internal/web/markdown.go`, `render.go`, `internal/i18n/{en,fi}.go`)**
   - Upgrade `RenderMarkdown` and add `RenderChatMarkdown` (GFM tables with CSS alignment classes, headings, bold/italic/strikethrough with `_` word-boundary safety, inline & fenced code, nested lists, blockquotes, HRs, safe `http(s)` & `/` links, line breaks).
   - Remove the regex `assistantMarkdown` from `handlers_assistant.go`; wire `assistantMarkdown` template func to `RenderChatMarkdown`.
   - Add all EN + FI keys from Section 9 and `baseView.ChatI18nJSON`.
3. **Phase 3 — Agent Loop, LLM Client, Auto-Title & Transcript Projection (`internal/agent/{llm/client.go,loop.go,history.go,tool_summary.go,title.go,transcript.go}`, `internal/web/handlers_assistant*.go`, `server.go`)**
   - Fix `llm/client.go` (`finish_reason` EOF completion + 45s per-chunk idle timeout).
   - Refactor `loop.go` to persist ONE assistant row per turn with `TurnPart`s, emit concise `SummarizeToolArgs`, run final tool-less synthesis on `max_iterations`, and never insert empty assistant rows.
   - Update `history.go` to project `TurnParts` (by iteration) and legacy v1.2 rows into OpenAI-compliant `assistant` + `tool` pairs.
   - Implement `title.go` (`FallbackTitle` + async non-blocking LLM auto-title with 4s SSE grace window & 6s detached DB write).
   - Implement `transcript.go` (`BuildTranscriptTurns`) and wire into `GET /assistant/api/conversations/{id}` and `renderAssistantPage`.
   - Register `POST /assistant/api/messages` (lazy create + send) and enforce guaranteed terminal SSE events (`turn_error` / `turn_aborted` / `done`) in `streamAssistantEvents`.
4. **Phase 4 — Shared Frontend Core (`internal/web/static/chat-core.js`, `app.js`)**
   - Implement `SafeHTML`, `StreamClient` (with 35s stall watchdog & `: ping` reset), `TurnRenderer`, `ComposerController` (Enter/Shift+Enter/Ctrl+Cmd+Enter/IME/mobile/auto-grow), `ScrollManager`, and `SessionController`.
   - Remove the two duplicated chat blocks from `app.js`; replace with calls to `FKChat.mountWidget` and `FKChat.mountPage`.
5. **Phase 5 — Floating Widget & CSS Redesign (`internal/web/templates/layout.html`, `internal/web/static/app.css`)**
   - Update `layout.html` to Section 7.3 DOM tree (including `<script src="/static/chat-core.js" defer></script>`).
   - Update `app.css` with Section 8 tokens, `[hidden]` / `.is-hidden` at bottom of stylesheet, flex-column layout, in-flow `.fk-chat-updates`, compact tool groups, `.md-table-wrap`, and 360px mobile rules.
   - Implement `FKChat.mountWidget` (fixed `bottom - dy` drag, viewport clamping, resize + dblclick reset, popover outside-click/Escape, focus trap, `<main>` fragment refresh).
6. **Phase 6 — Full-Page `/assistant` Workspace (`internal/web/templates/assistant.html`)**
   - Update `assistant.html` to Section 7.4 DOM tree (draft composer on `GET /assistant`, SSR grouped turns, Stop button, Jump-to-latest, welcome prompt chips).
   - Implement `FKChat.mountPage` (live sidebar prepend on `conversation_created`, live title sync on `title_updated`, `history.replaceState`, inline rename/delete, no-reload switching).
7. **Phase 7 — Comprehensive Tests & Verification**
   - Add all unit/integration/CSP/contrast/i18n/JS tests listed in Section 12 and align updated v1.2 assertions.
   - Run `go test -race ./... && golangci-lint run` plus manual 360px/dark-mode/keyboard/mobile verification.

---

## 12. Test Plan & Regression Test List

### 12.1 Go Unit & `httptest` Integration Tests

| Test File | Test Cases to Add / Update |
|---|---|
| `internal/web/markdown_test.go` | **Tables & alignment:** GFM table with `:---`, `:---:`, `---:`, escaped pipe `\|`, inline code `` `a\|b` ``, ragged rows -> asserts `<div class="md-table-wrap"><table class="md-table">`, `.md-align-left/center/right`, zero `style=` attributes.<br>**Full CommonMark subset:** headings, bold, italic, bold+italic, strikethrough, snake_case (`vat_rate_bp`) untouched by `_`, nested `<ul>`/`<ol>`, blockquotes, HRs, fenced code with lang, soft/hard line breaks, internal `/` links (no `target="_blank"`) vs `https://`/`http://` links (`target="_blank" rel="noopener noreferrer"`).<br>**Hostile XSS corpus:** `<script>alert(1)</script>`, `<img src=x onerror=alert(1)>`, `<svg onload=alert(1)>`, `[x](javascript:alert(1))`, `[x](data:text/html,<script>alert(1)</script>)`, `[x](vbscript:msgbox(1))`, `[x](//evil.test/phish)`, `[x](https://a.test" onmouseover="alert(1))`, raw HTML inside table cells & blockquotes -> asserts zero raw HTML tags, zero `javascript:`/`data:`, zero `on*=`, zero `style=`. |
| `internal/agent/transcript_test.go` | **Tool grouping:** 6 tool calls across 3 iterations collapse into ONE `TranscriptTurn` with 6 ordered `Tools` and 1 final `ContentHTML`; zero empty assistant turns emitted; legacy v1.2 multi-row `assistant` + `tool` history reconstructs identical single grouped turn; `is_internal = 1` confirmation receipts excluded from visible turns; pending confirmations stay attached separately; tool errors preserve `IsError: true` and short summary. |
| `internal/agent/loop_test.go` | **Single message per turn:** multi-step tool loop persists ONE `agent_messages` assistant row with ordered `TurnParts`; `history.go` expands it back into valid paired OpenAI requests for both `chat_completions` and `responses`.<br>**Terminal SSE guarantee:** provider error, 180s turn timeout, 45s chunk stall, and client abort all emit `turn_error`/`turn_aborted` + `done`; never persist empty orphan assistant rows.<br>**Missing `[DONE]`:** fake provider sending `finish_reason: "stop"` and closing EOF succeeds.<br>**`max_iterations`:** runs final tool-less synthesis call and emits coherent text + `notice_code: "max_iterations"`. |
| `internal/agent/title_test.go` | **Auto-title:** first completed reply updates title via fake LLM and emits `title_updated` without blocking `message_done`; sanitizes quotes/markdown/newlines; falls back to 48-rune truncated user message when LLM fails or times out; **never overwrites** when `title_manual == 1` (including concurrent rename race). |
| `internal/web/handlers_assistant_test.go` & `handlers_assistant_api_test.go` | **Lazy creation:** `GET /assistant` renders active draft composer with 0 DB rows; uploading attachment with no `conversation_id` succeeds with 0 conversations; `POST /assistant/api/messages` with empty `conversation_id` atomically creates conversation + user message, links attachment, emits `conversation_created` -> `turn_start` -> ... -> `message_done` -> `title_updated` -> `done`; rate-limited 429 on draft send creates 0 DB rows.<br>**Migration `0010`:** pre-populated empty conversations are deleted; legacy non-default titles get `title_manual = 1`; legacy `[User confirmed ...]` rows get `is_internal = 1`.<br>**Confirm/Cancel:** `POST .../cancel-confirm` returns updated `turn` JSON and hides internal receipt from `GET /assistant/api/conversations/{id}`. |
| `internal/web/theme_csp_test.go` | Verifies all 4 new `--chat-*` tokens exist in `:root`, dark, auto-dark, and print blocks; zero raw colors outside theme/print blocks; zero inline `<script>`, `on*=`, or `style=` across all templates including `layout.html` and `assistant.html` (and rendered `/assistant/{id}` output containing a GFM table!). |
| `internal/web/assistant_experience_test.go` | Update string-matching checks (`setBusy`, `showError`) to assert the unified `chat-core.js` + `layout.html` + `assistant.html` contract (`data-chat-i18n`, `data-chat-launcher`, `data-chat-busy`, `data-chat-stop`, `data-chat-updates`, `chat-core.js` script tag). |
| `internal/i18n/i18n_test.go` | `TestCatalogueParity` and `TestTemplateKeysExist` verify 100% EN/FI parity for all new Section 9 keys. |

### 12.2 JS Logic Tests (Pure-JS, Zero Runtime Deps)

Add an optional developer test file `internal/web/static/chat-core.test.mjs` (runnable via `node --test internal/web/static/chat-core.test.mjs`; excluded from `embed.FS` by moving to `scripts/test/chat-core.test.mjs` so the embedded binary stays clean!):
- **SSE parser & watchdog:** multi-chunk UTF-8 split across frames, `: ping` resets 35s stall timer, missing terminal event triggers `stream_interrupted`, malformed JSON frame caught cleanly.
- **Composer keydown matrix:** `Enter` sends (fine pointer), `Shift+Enter` inserts newline, `Enter` with `isComposing: true` or `keyCode === 229` does NOT send, `Ctrl+Enter` / `Cmd+Enter` sends everywhere, `Enter` on coarse pointer does NOT send.
- **Geometry & clamping math:** vertical drag down (`dy > 0`) decreases `bottom` (moves widget down); horizontal drag right (`dx > 0`) decreases `right`; clamping keeps entire widget within `[8, viewport - size - 8]`; resize clamps `w ∈ [320, 720]`, `h ∈ [400, 85vh]` and re-clamps `right`/`bottom`; double-click resets to defaults.
- **`adoptSafeHTML` sanitizer:** strips `<script>`, `<iframe>`, `onerror`, `style`, and `javascript:` hrefs while preserving tables, `.md-align-*`, code blocks, and safe links.

### 12.3 Manual Verification Checklist (Browser)
- **360×800 mobile viewport** (both light & dark themes, EN & FI): zero horizontal page/widget scroll; GFM tables scroll smoothly inside `.md-table-wrap`; tabs/header/composer never clipped; Enter inserts newline on touch.
- **Desktop widget interactions**: minimize/reopen persists across navigation; drag up/down/left/right tracks cursor 1:1; resize top-left handle & double-click reset; conversations popover closes on outside click and Escape; Escape closes popover first, then minimizes; Library tab switches cleanly and attaches files; "This page has updates / Refresh view" appears above composer only when `<main>` form is dirty and hides immediately after refresh; Stop aborts stream cleanly; Retry recovers from killed network/stalled stream.
- **6-tool multi-step turn**: renders ONE collapsed `"Used 6 tools"` line above a crisp markdown table reply, zero empty "Assistant" bubbles, and live auto-title updates header + sidebar within ~1–2s.
