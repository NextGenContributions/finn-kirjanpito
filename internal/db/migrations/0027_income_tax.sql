INSERT OR IGNORE INTO accounts (code, name_fi, name_en, type, pma_group, role) VALUES
    ('1765', 'Tuloverosaamiset (ennakkoverot)', 'Income tax prepayments and receivables', 'asset', 'receivables', 'asset');

-- Reviewed book-to-tax adjustments of one financial year (fy_year = start year).
CREATE TABLE income_tax_adjustments (
    id INTEGER PRIMARY KEY,
    fy_year INTEGER NOT NULL,
    category TEXT NOT NULL,
    base_cents INTEGER NOT NULL CHECK(base_cents > 0),
    note TEXT NOT NULL DEFAULT '',
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    removed_by INTEGER REFERENCES users(id),
    removed_at TEXT
);
CREATE INDEX income_tax_adjustments_year ON income_tax_adjustments(fy_year, removed_at);

-- Losses confirmed by Vero (for example before the books moved to this app).
-- A confirmed loss of a year supersedes the loss computed by its workpaper.
CREATE TABLE income_tax_losses (
    id INTEGER PRIMARY KEY,
    loss_year INTEGER NOT NULL,
    amount_cents INTEGER NOT NULL CHECK(amount_cents > 0),
    note TEXT NOT NULL,
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    removed_by INTEGER REFERENCES users(id),
    removed_at TEXT
);
CREATE UNIQUE INDEX income_tax_losses_active ON income_tax_losses(loss_year) WHERE removed_at IS NULL;

-- A recorded workpaper: the frozen computation and its (optional) tax entry.
CREATE TABLE income_tax_postings (
    id INTEGER PRIMARY KEY,
    fy_year INTEGER NOT NULL,
    posting_date TEXT NOT NULL,
    journal_entry_id INTEGER UNIQUE REFERENCES journal_entries(id),
    digest TEXT NOT NULL,
    workpaper_json TEXT NOT NULL,
    taxable_cents INTEGER NOT NULL,
    tax_cents INTEGER NOT NULL,
    loss_used_cents INTEGER NOT NULL,
    loss_created_cents INTEGER NOT NULL,
    posted_by INTEGER REFERENCES users(id),
    posted_at TEXT NOT NULL,
    reversal_entry_id INTEGER REFERENCES journal_entries(id),
    reversed_by INTEGER REFERENCES users(id),
    reversed_at TEXT,
    reverse_reason TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX income_tax_postings_active ON income_tax_postings(fy_year) WHERE reversed_at IS NULL;

CREATE TABLE income_tax_loss_uses (
    posting_id INTEGER NOT NULL REFERENCES income_tax_postings(id),
    loss_year INTEGER NOT NULL,
    cents INTEGER NOT NULL CHECK(cents > 0),
    PRIMARY KEY(posting_id, loss_year)
);
