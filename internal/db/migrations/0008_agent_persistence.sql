ALTER TABLE agent_conversations ADD COLUMN last_message_preview TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_conversations ADD COLUMN last_message_at TEXT;

ALTER TABLE agent_messages ADD COLUMN content_parts_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE agent_messages ADD COLUMN tool_args_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE agent_messages ADD COLUMN tool_result_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE agent_messages ADD COLUMN tool_status TEXT NOT NULL DEFAULT '';

ALTER TABLE agent_attachments ADD COLUMN deleted_at TEXT;
CREATE INDEX idx_agent_attachments_library
    ON agent_attachments(user_id, created_at DESC)
    WHERE deleted_at IS NULL;

ALTER TABLE agent_pending_confirmations ADD COLUMN args_sha256 TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_agent_confirmations_expiry
    ON agent_pending_confirmations(expires_at)
    WHERE consumed_at IS NULL;
