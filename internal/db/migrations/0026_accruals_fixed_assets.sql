INSERT OR IGNORE INTO accounts (code, name_fi, name_en, type, pma_group, role) VALUES
    ('1980', 'Siirtosaamiset', 'Prepayments and accrued income', 'asset', 'receivables', 'asset'),
    ('2980', 'Siirtovelat', 'Accrued expenses and deferred income', 'liability', 'liabilities_short', 'liability'),
    ('1239', 'ATK-ohjelmien kertyneet poistot', 'Accumulated depreciation of software', 'asset', 'assets_intangible', 'fixed_asset'),
    ('1259', 'Koneiden ja kaluston kertyneet poistot', 'Accumulated depreciation of equipment', 'asset', 'assets_tangible', 'fixed_asset');

CREATE TABLE accrual_schedules (
    id INTEGER PRIMARY KEY,
    source_kind TEXT NOT NULL CHECK(source_kind IN ('manual', 'purchase_invoice', 'sales_invoice')),
    source_line_id INTEGER NOT NULL,
    source_entry_id INTEGER NOT NULL REFERENCES journal_entries(id),
    result_account_id INTEGER NOT NULL REFERENCES accounts(id),
    clearing_account_id INTEGER NOT NULL REFERENCES accounts(id),
    template TEXT NOT NULL CHECK(template IN ('prepaid_expense', 'deferred_income', 'late_expense', 'late_income')),
    amount_cents INTEGER NOT NULL CHECK(amount_cents > 0),
    start_date TEXT NOT NULL,
    end_date TEXT NOT NULL,
    initial_entry_id INTEGER REFERENCES journal_entries(id),
    cancel_entry_id INTEGER REFERENCES journal_entries(id),
    cancel_reason TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX accrual_source_line ON accrual_schedules(source_kind, source_line_id);
CREATE INDEX accrual_source_entry ON accrual_schedules(source_entry_id);

CREATE TABLE accrual_periods (
    schedule_id INTEGER NOT NULL REFERENCES accrual_schedules(id),
    start_date TEXT NOT NULL,
    end_date TEXT NOT NULL,
    amount_cents INTEGER NOT NULL CHECK(amount_cents >= 0),
    journal_entry_id INTEGER UNIQUE REFERENCES journal_entries(id),
    PRIMARY KEY(schedule_id, end_date)
);
CREATE INDEX accrual_period_dates ON accrual_periods(end_date, schedule_id);

ALTER TABLE assets ADD COLUMN category TEXT NOT NULL DEFAULT '';
ALTER TABLE assets ADD COLUMN accumulated_account_id INTEGER REFERENCES accounts(id);
ALTER TABLE assets ADD COLUMN acquisition_posting_id INTEGER REFERENCES postings(id);
CREATE UNIQUE INDEX asset_acquisition_posting ON assets(acquisition_posting_id);
ALTER TABLE asset_depreciations ADD COLUMN credit_account_id INTEGER REFERENCES accounts(id);

CREATE TABLE asset_depreciation_batches (
    fy_year INTEGER PRIMARY KEY,
    end_date TEXT NOT NULL,
    journal_entry_id INTEGER NOT NULL UNIQUE REFERENCES journal_entries(id)
);

CREATE TABLE asset_disposals (
    asset_id INTEGER PRIMARY KEY REFERENCES assets(id),
    journal_entry_id INTEGER NOT NULL UNIQUE REFERENCES journal_entries(id),
    proceeds_posting_id INTEGER UNIQUE REFERENCES postings(id),
    proceeds_cents INTEGER NOT NULL CHECK(proceeds_cents >= 0),
    carrying_cents INTEGER NOT NULL CHECK(carrying_cents >= 0),
    gain_loss_cents INTEGER NOT NULL
);
