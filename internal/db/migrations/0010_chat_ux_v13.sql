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
