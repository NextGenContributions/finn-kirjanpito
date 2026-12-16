-- P0.3 tax facts: typed line classification, tax point, gross/net input,
-- purchase recoverability and signed tax events. Existing rows keep empty codes
-- and no events; the VAT calculator reads them through its compatibility path.

ALTER TABLE sales_invoices ADD COLUMN vat_date TEXT NOT NULL DEFAULT '';
ALTER TABLE sales_invoices ADD COLUMN vat_scenario TEXT NOT NULL DEFAULT '';
ALTER TABLE sales_invoices ADD COLUMN price_basis TEXT NOT NULL DEFAULT 'net' CHECK(price_basis IN ('net', 'gross'));
ALTER TABLE sales_invoice_lines ADD COLUMN vat_code TEXT NOT NULL DEFAULT '';
ALTER TABLE sales_invoice_lines ADD COLUMN exempt_grounds TEXT NOT NULL DEFAULT '';

ALTER TABLE purchase_invoices ADD COLUMN vat_date TEXT NOT NULL DEFAULT '';
ALTER TABLE purchase_invoices ADD COLUMN vat_scenario TEXT NOT NULL DEFAULT '';
ALTER TABLE purchase_invoices ADD COLUMN price_basis TEXT NOT NULL DEFAULT 'net' CHECK(price_basis IN ('net', 'gross'));
ALTER TABLE purchase_invoice_lines ADD COLUMN vat_code TEXT NOT NULL DEFAULT '';
ALTER TABLE purchase_invoice_lines ADD COLUMN exempt_grounds TEXT NOT NULL DEFAULT '';
ALTER TABLE purchase_invoice_lines ADD COLUMN deductible_pct_bp INTEGER NOT NULL DEFAULT 10000 CHECK(deductible_pct_bp BETWEEN 0 AND 10000);
ALTER TABLE purchase_invoice_lines ADD COLUMN deductible_vat_cents INTEGER NOT NULL DEFAULT 0;
ALTER TABLE purchase_invoice_lines ADD COLUMN nonrecoverable_vat_cents INTEGER NOT NULL DEFAULT 0;

-- One signed fact per source line, role and posting. Credits and reversals add
-- negative rows linked through adjustment_of; rows are never edited.
CREATE TABLE tax_events (
    id INTEGER PRIMARY KEY,
    source_type TEXT NOT NULL CHECK(source_type IN ('sales_invoice', 'purchase_invoice', 'journal_entry')),
    source_id INTEGER NOT NULL,
    line_id INTEGER NOT NULL,
    journal_entry_id INTEGER NOT NULL REFERENCES journal_entries(id),
    role TEXT NOT NULL CHECK(role IN ('output', 'input', 'reverse_output', 'reverse_input')),
    treatment TEXT NOT NULL,
    jurisdiction TEXT NOT NULL CHECK(jurisdiction IN ('FI', 'EU', 'non_EU')),
    rate_bp INTEGER NOT NULL CHECK(rate_bp >= 0),
    tax_date TEXT NOT NULL,
    base_cents INTEGER NOT NULL,
    vat_cents INTEGER NOT NULL,
    deductible_cents INTEGER NOT NULL DEFAULT 0,
    adjustment_of INTEGER REFERENCES tax_events(id),
    created_at TEXT NOT NULL,
    UNIQUE(source_type, source_id, line_id, role, journal_entry_id)
);

CREATE INDEX idx_tax_events_tax_date ON tax_events(tax_date);
CREATE INDEX idx_tax_events_source ON tax_events(source_type, source_id);
CREATE INDEX idx_tax_events_entry ON tax_events(journal_entry_id);
CREATE UNIQUE INDEX idx_tax_events_original ON tax_events(source_type, source_id, line_id, role)
    WHERE adjustment_of IS NULL;

CREATE TRIGGER tax_events_no_update
BEFORE UPDATE ON tax_events
BEGIN
    SELECT RAISE(ABORT, 'tax events are immutable');
END;

CREATE TRIGGER tax_events_no_delete
BEFORE DELETE ON tax_events
BEGIN
    SELECT RAISE(ABORT, 'tax events are immutable');
END;

-- Explicit classification of manual VAT-account postings. Settlement rows are
-- notes (VAT payment, refund or transfer) and create no tax event.
CREATE TABLE journal_vat_classifications (
    posting_id INTEGER PRIMARY KEY REFERENCES postings(id),
    entry_id INTEGER NOT NULL REFERENCES journal_entries(id),
    classification TEXT NOT NULL CHECK(classification IN (
        'output_domestic', 'input_deductible', 'reverse_charge_eu_goods', 'reverse_charge_eu_services',
        'reverse_charge_non_eu_services', 'non_deductible', 'settlement')),
    rate_bp INTEGER NOT NULL DEFAULT 0 CHECK(rate_bp >= 0),
    note TEXT NOT NULL DEFAULT '',
    classified_by INTEGER REFERENCES users(id),
    classified_at TEXT NOT NULL
);

CREATE INDEX idx_journal_vat_classifications_entry ON journal_vat_classifications(entry_id);

CREATE TRIGGER journal_vat_classifications_no_update
BEFORE UPDATE ON journal_vat_classifications
BEGIN
    SELECT RAISE(ABORT, 'VAT classifications are immutable');
END;

CREATE TRIGGER journal_vat_classifications_no_delete
BEFORE DELETE ON journal_vat_classifications
BEGIN
    SELECT RAISE(ABORT, 'VAT classifications are immutable');
END;
