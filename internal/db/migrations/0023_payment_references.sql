ALTER TABLE company ADD COLUMN payment_reference_base TEXT NOT NULL DEFAULT '1';
ALTER TABLE company ADD COLUMN default_payment_terms_days INTEGER NOT NULL DEFAULT 14 CHECK (default_payment_terms_days BETWEEN 0 AND 365);
ALTER TABLE company ADD COLUMN late_interest_margin_bp INTEGER NOT NULL DEFAULT 700 CHECK (late_interest_margin_bp IN (700, 800));
ALTER TABLE company ADD COLUMN bic TEXT NOT NULL DEFAULT '';
ALTER TABLE company ADD COLUMN einvoice_address TEXT NOT NULL DEFAULT '';
ALTER TABLE company ADD COLUMN einvoice_operator TEXT NOT NULL DEFAULT '';
ALTER TABLE company ADD COLUMN vat_payment_beneficiary TEXT NOT NULL DEFAULT '';
ALTER TABLE company ADD COLUMN vat_payment_iban TEXT NOT NULL DEFAULT '';
ALTER TABLE company ADD COLUMN vat_payment_reference TEXT NOT NULL DEFAULT '';
ALTER TABLE company ADD COLUMN vat_payment_source TEXT NOT NULL DEFAULT '';

-- NULL keeps existing explicit due dates, including old and opening invoices.
ALTER TABLE sales_invoices ADD COLUMN payment_terms_days INTEGER CHECK (payment_terms_days BETWEEN 0 AND 365);
ALTER TABLE sales_invoices ADD COLUMN payment_reference_override TEXT NOT NULL DEFAULT '';

CREATE TABLE sales_payment_references (
    invoice_id INTEGER UNIQUE REFERENCES sales_invoices(id),
    credit_note_id INTEGER UNIQUE REFERENCES sales_credit_notes(id),
    reference TEXT NOT NULL,
    rf_reference TEXT NOT NULL,
    domestic_key TEXT UNIQUE,
    rf_key TEXT NOT NULL UNIQUE,
    CHECK ((invoice_id IS NULL) <> (credit_note_id IS NULL))
);

CREATE TRIGGER sales_payment_references_no_update
BEFORE UPDATE ON sales_payment_references
BEGIN
    SELECT RAISE(ABORT, 'issued payment references are immutable');
END;

CREATE TRIGGER sales_payment_references_no_delete
BEFORE DELETE ON sales_payment_references
BEGIN
    SELECT RAISE(ABORT, 'issued payment references are immutable');
END;

CREATE TRIGGER sales_invoices_payment_terms_immutable
BEFORE UPDATE ON sales_invoices
WHEN OLD.status != 'draft' AND (
       NEW.payment_terms_days IS NOT OLD.payment_terms_days
    OR NEW.payment_reference_override != OLD.payment_reference_override)
BEGIN
    SELECT RAISE(ABORT, 'issued sales invoices are immutable');
END;
