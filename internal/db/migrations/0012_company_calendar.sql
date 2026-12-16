-- An unknown opening date must not hide a legacy company's earlier obligations.
ALTER TABLE company ADD COLUMN book_start_date TEXT NOT NULL DEFAULT '';
ALTER TABLE company ADD COLUMN vat_end_date TEXT NOT NULL DEFAULT '';

-- Preserve the reason for a zero rate even if the company settings change later.
ALTER TABLE sales_invoices ADD COLUMN vat_scope_reason TEXT NOT NULL DEFAULT '';
