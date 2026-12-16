CREATE TABLE agent_turn_leases (
    conversation_id TEXT PRIMARY KEY REFERENCES agent_conversations(id) ON DELETE CASCADE,
    token TEXT NOT NULL,
    expires_at TEXT NOT NULL
);

DELETE FROM agent_conversations
WHERE NOT EXISTS (SELECT 1 FROM agent_messages m WHERE m.conversation_id = agent_conversations.id);
