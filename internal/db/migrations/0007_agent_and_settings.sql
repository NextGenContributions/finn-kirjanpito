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
