-- Records that proposed fields came from the configured LLM provider rather
-- than only the local PDF text layer. Kept separate from text_status because the
-- latter describes the deterministic local read.
ALTER TABLE purchase_imports
    ADD COLUMN ai_extracted INTEGER NOT NULL DEFAULT 0;
