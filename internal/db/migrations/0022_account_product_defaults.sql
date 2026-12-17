ALTER TABLE accounts ADD COLUMN role TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN default_description TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN default_vat_treatment TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN default_vat_rate_family TEXT NOT NULL DEFAULT '';

-- Materialize the former report fallbacks once, without changing postings.
UPDATE accounts SET pma_group = CASE
    WHEN type IN ('income', 'expense') THEN CASE
        WHEN pma_group IN ('turnover','other_income','materials','staff_costs','depreciation',
                           'other_expenses','financial_income','financial_expenses','income_taxes') THEN pma_group
        WHEN code LIKE '49%' THEN 'other_income'
        WHEN code LIKE '4%' THEN 'turnover'
        WHEN code LIKE '5%' THEN 'materials'
        WHEN code LIKE '7%' THEN 'staff_costs'
        WHEN code LIKE '8%' THEN 'depreciation'
        WHEN code LIKE '99%' THEN 'income_taxes'
        WHEN code LIKE '9%' AND type = 'income' THEN 'financial_income'
        WHEN code LIKE '9%' THEN 'financial_expenses'
        WHEN type = 'income' THEN 'other_income'
        ELSE 'other_expenses' END
    WHEN pma_group IN ('assets_intangible','assets_tangible','investments','inventory','receivables',
                       'cash','share_capital','retained_earnings','current_profit','liabilities_long','liabilities_short') THEN pma_group
    WHEN type = 'asset' THEN CASE
        WHEN code LIKE '123%' THEN 'assets_intangible'
        WHEN code LIKE '12%' THEN 'assets_tangible'
        WHEN code LIKE '19%' THEN 'cash'
        ELSE 'receivables' END
    WHEN type = 'equity' THEN CASE code
        WHEN '2010' THEN 'share_capital'
        WHEN '2090' THEN 'current_profit'
        ELSE 'retained_earnings' END
    ELSE 'liabilities_short' END;

UPDATE accounts SET role = CASE
    WHEN code = '1918' OR (is_vat_account = 1 AND type = 'asset') THEN 'vat_input'
    WHEN code = '2960' OR (is_vat_account = 1 AND type = 'liability') THEN 'vat_output'
    WHEN code = '1700' THEN 'ar'
    WHEN code = '2800' THEN 'ap'
    WHEN is_bank = 1 THEN 'bank'
    WHEN pma_group = 'current_profit' AND type = 'equity' THEN 'result'
    WHEN pma_group = 'retained_earnings' AND type = 'equity' THEN 'retained_earnings'
    WHEN pma_group IN ('assets_intangible','assets_tangible') AND type = 'asset' THEN 'fixed_asset'
    WHEN pma_group = 'turnover' AND type = 'income' THEN 'sales'
    WHEN type = 'income' THEN 'revenue'
    ELSE type END;

UPDATE accounts SET default_vat_treatment = 'domestic', default_vat_rate_family = 'standard'
WHERE code IN ('4000', '1918', '2960');
UPDATE accounts SET default_vat_treatment = 'eu_services' WHERE code = '4010';

ALTER TABLE sales_invoice_lines ADD COLUMN account_id INTEGER REFERENCES accounts(id);
ALTER TABLE sales_invoice_lines ADD COLUMN unit TEXT NOT NULL DEFAULT '';
ALTER TABLE purchase_invoice_lines ADD COLUMN unit TEXT NOT NULL DEFAULT '';

CREATE TABLE products (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL CHECK (length(trim(name)) > 0),
    description TEXT NOT NULL DEFAULT '',
    sale_account_id INTEGER REFERENCES accounts(id),
    purchase_account_id INTEGER REFERENCES accounts(id),
    vat_treatment TEXT NOT NULL DEFAULT '',
    vat_rate_family TEXT NOT NULL DEFAULT '',
    unit TEXT NOT NULL DEFAULT '',
    unit_price_cents INTEGER NOT NULL CHECK (unit_price_cents >= 0),
    active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    CHECK (sale_account_id IS NOT NULL OR purchase_account_id IS NOT NULL)
);
