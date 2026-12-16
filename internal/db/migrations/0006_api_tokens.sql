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
