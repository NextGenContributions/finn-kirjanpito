CREATE TABLE agent_message_attachments (
    message_id INTEGER NOT NULL REFERENCES agent_messages(id) ON DELETE CASCADE,
    attachment_id TEXT NOT NULL REFERENCES agent_attachments(id) ON DELETE CASCADE,
    PRIMARY KEY (message_id, attachment_id)
);

CREATE INDEX idx_agent_message_attachments_attachment
    ON agent_message_attachments(attachment_id);

UPDATE agent_attachments SET mime = 'text/csv'
WHERE mime = 'text/plain' AND lower(substr(filename, -4)) = '.csv';
UPDATE agent_attachments SET mime = 'text/markdown'
WHERE mime = 'text/plain' AND lower(substr(filename, -3)) = '.md';

INSERT OR IGNORE INTO agent_message_attachments (message_id, attachment_id)
SELECT message_id, id FROM agent_attachments WHERE message_id IS NOT NULL;

INSERT OR IGNORE INTO agent_message_attachments (message_id, attachment_id)
SELECT m.id, a.id FROM agent_messages m
JOIN agent_conversations c ON c.id = m.conversation_id
JOIN json_each(m.content_parts_json) part
JOIN agent_attachments a ON a.id = json_extract(
    CASE WHEN json_valid(part.value) THEN part.value ELSE '{}' END, '$.attachment_id'
) AND a.user_id = c.user_id;
