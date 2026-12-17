-- Opt-in: use the configured assistant provider to read uploaded purchase
-- invoices (document processing) instead of only the local text layer.
ALTER TABLE agent_settings
    ADD COLUMN document_processing INTEGER NOT NULL DEFAULT 0;
