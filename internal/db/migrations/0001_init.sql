-- Full v1 schema for finn-kirjanpito

CREATE TABLE users (
    id INTEGER PRIMARY KEY,
    email TEXT UNIQUE NOT NULL,
    name TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK(role IN ('admin', 'member')),
    created_at TEXT NOT NULL
);

CREATE TABLE sessions (
    token_hash TEXT PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf_token TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX idx_sessions_user_id ON sessions(user_id);
CREATE INDEX idx_sessions_expires_at ON sessions(expires_at);

CREATE TABLE company (
    id INTEGER PRIMARY KEY CHECK(id = 1),
    name TEXT NOT NULL,
    business_id TEXT NOT NULL,
    vat_number TEXT NOT NULL DEFAULT '',
    vat_registered INTEGER NOT NULL DEFAULT 0 CHECK(vat_registered IN (0, 1)),
    vat_period TEXT NOT NULL CHECK(vat_period IN ('monthly', 'quarterly', 'annual')),
    fy_start_month INTEGER NOT NULL DEFAULT 1 CHECK(fy_start_month BETWEEN 1 AND 12),
    address TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    iban TEXT NOT NULL DEFAULT '',
    bank_name TEXT NOT NULL DEFAULT '',
    employee_count INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    onboarded_at TEXT
);

CREATE TABLE accounts (
    id INTEGER PRIMARY KEY,
    code TEXT UNIQUE NOT NULL,
    name_fi TEXT NOT NULL,
    name_en TEXT NOT NULL,
    type TEXT NOT NULL CHECK(type IN ('asset', 'liability', 'equity', 'income', 'expense')),
    pma_group TEXT NOT NULL DEFAULT '',
    is_vat_account INTEGER NOT NULL DEFAULT 0 CHECK(is_vat_account IN (0, 1)),
    is_bank INTEGER NOT NULL DEFAULT 0 CHECK(is_bank IN (0, 1)),
    is_system INTEGER NOT NULL DEFAULT 0 CHECK(is_system IN (0, 1)),
    archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0, 1))
);

CREATE TABLE journal_entries (
    id INTEGER PRIMARY KEY,
    number INTEGER UNIQUE NOT NULL,
    date TEXT NOT NULL,
    period TEXT NOT NULL,
    description TEXT NOT NULL,
    memo TEXT NOT NULL DEFAULT '',
    source_type TEXT NOT NULL DEFAULT 'manual',
    source_id INTEGER,
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    reversed_by INTEGER REFERENCES journal_entries(id),
    reverses INTEGER REFERENCES journal_entries(id),
    locked INTEGER NOT NULL DEFAULT 0 CHECK(locked IN (0, 1))
);

CREATE TABLE postings (
    id INTEGER PRIMARY KEY,
    entry_id INTEGER NOT NULL REFERENCES journal_entries(id),
    account_id INTEGER NOT NULL REFERENCES accounts(id),
    debit_cents INTEGER NOT NULL DEFAULT 0 CHECK(debit_cents >= 0),
    credit_cents INTEGER NOT NULL DEFAULT 0 CHECK(credit_cents >= 0),
    description TEXT NOT NULL DEFAULT '',
    CHECK((debit_cents = 0 AND credit_cents > 0) OR (credit_cents = 0 AND debit_cents > 0))
);

CREATE TRIGGER postings_no_update
BEFORE UPDATE ON postings
BEGIN
    SELECT RAISE(ABORT, 'postings are immutable');
END;

CREATE TRIGGER postings_no_delete
BEFORE DELETE ON postings
BEGIN
    SELECT RAISE(ABORT, 'postings are immutable');
END;

CREATE TRIGGER journal_entries_no_delete
BEFORE DELETE ON journal_entries
BEGIN
    SELECT RAISE(ABORT, 'journal entries are immutable');
END;

CREATE TRIGGER journal_entries_no_update
BEFORE UPDATE ON journal_entries
WHEN NEW.id != OLD.id
  OR NEW.number != OLD.number
  OR NEW.date != OLD.date
  OR NEW.period != OLD.period
  OR NEW.description != OLD.description
  OR NEW.memo != OLD.memo
  OR NEW.source_type != OLD.source_type
  OR NEW.source_id IS NOT OLD.source_id
  OR NEW.created_by IS NOT OLD.created_by
  OR NEW.created_at != OLD.created_at
  OR NEW.reverses IS NOT OLD.reverses
  OR (OLD.reversed_by IS NOT NULL AND NEW.reversed_by IS NOT OLD.reversed_by)
BEGIN
    SELECT RAISE(ABORT, 'journal entries are immutable');
END;

CREATE TABLE vouchers (
    id INTEGER PRIMARY KEY,
    journal_entry_id INTEGER REFERENCES journal_entries(id),
    filename TEXT NOT NULL,
    mime TEXT NOT NULL,
    sha256 TEXT NOT NULL,
    size INTEGER NOT NULL,
    path TEXT NOT NULL,
    uploaded_by INTEGER REFERENCES users(id),
    uploaded_at TEXT NOT NULL
);

CREATE TABLE audit_log (
    id INTEGER PRIMARY KEY,
    at TEXT NOT NULL,
    user_id INTEGER REFERENCES users(id),
    action TEXT NOT NULL,
    entity TEXT NOT NULL,
    entity_id INTEGER,
    detail TEXT NOT NULL DEFAULT ''
);

CREATE TABLE contacts (
    id INTEGER PRIMARY KEY,
    type TEXT NOT NULL CHECK(type IN ('customer', 'supplier')),
    name TEXT NOT NULL,
    business_id TEXT NOT NULL DEFAULT '',
    vat_number TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    address TEXT NOT NULL DEFAULT '',
    iban TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE sales_invoices (
    id INTEGER PRIMARY KEY,
    number TEXT UNIQUE,
    contact_id INTEGER REFERENCES contacts(id),
    customer_name TEXT NOT NULL DEFAULT '',
    date TEXT NOT NULL,
    due_date TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('draft', 'sent', 'paid', 'credited')),
    notes TEXT NOT NULL DEFAULT '',
    vat_treatment TEXT NOT NULL DEFAULT 'domestic' CHECK(vat_treatment IN ('domestic', 'eu_b2b', 'exempt')),
    total_net_cents INTEGER NOT NULL DEFAULT 0,
    total_vat_cents INTEGER NOT NULL DEFAULT 0,
    total_gross_cents INTEGER NOT NULL DEFAULT 0,
    journal_entry_id INTEGER REFERENCES journal_entries(id),
    created_at TEXT NOT NULL
);

CREATE TABLE sales_invoice_lines (
    id INTEGER PRIMARY KEY,
    invoice_id INTEGER NOT NULL REFERENCES sales_invoices(id) ON DELETE CASCADE,
    description TEXT NOT NULL,
    qty_milli INTEGER NOT NULL,
    unit_price_cents INTEGER NOT NULL,
    vat_rate_bp INTEGER NOT NULL,
    net_cents INTEGER NOT NULL,
    vat_cents INTEGER NOT NULL,
    gross_cents INTEGER NOT NULL
);

CREATE TABLE purchase_invoices (
    id INTEGER PRIMARY KEY,
    supplier_name TEXT NOT NULL,
    contact_id INTEGER REFERENCES contacts(id),
    invoice_ref TEXT NOT NULL DEFAULT '',
    date TEXT NOT NULL,
    due_date TEXT NOT NULL,
    vat_treatment TEXT NOT NULL CHECK(vat_treatment IN ('domestic', 'reverse_charge', 'eu_b2b', 'exempt')),
    status TEXT NOT NULL CHECK(status IN ('unpaid', 'paid', 'reversed')),
    total_net_cents INTEGER NOT NULL DEFAULT 0,
    total_vat_cents INTEGER NOT NULL DEFAULT 0,
    total_gross_cents INTEGER NOT NULL DEFAULT 0,
    journal_entry_id INTEGER REFERENCES journal_entries(id),
    voucher_id INTEGER REFERENCES vouchers(id),
    created_at TEXT NOT NULL
);

CREATE TABLE purchase_invoice_lines (
    id INTEGER PRIMARY KEY,
    invoice_id INTEGER NOT NULL REFERENCES purchase_invoices(id) ON DELETE CASCADE,
    description TEXT NOT NULL,
    account_id INTEGER NOT NULL REFERENCES accounts(id),
    qty_milli INTEGER NOT NULL,
    unit_price_cents INTEGER NOT NULL,
    vat_rate_bp INTEGER NOT NULL,
    net_cents INTEGER NOT NULL,
    vat_cents INTEGER NOT NULL,
    gross_cents INTEGER NOT NULL
);

CREATE TABLE payments (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL CHECK(kind IN ('sales', 'purchase')),
    invoice_id INTEGER NOT NULL,
    date TEXT NOT NULL,
    amount_cents INTEGER NOT NULL,
    bank_txn_id INTEGER,
    journal_entry_id INTEGER REFERENCES journal_entries(id),
    created_at TEXT NOT NULL
);

CREATE TABLE bank_imports (
    id INTEGER PRIMARY KEY,
    filename TEXT NOT NULL,
    row_count INTEGER NOT NULL,
    statement_closing_cents INTEGER,
    imported_by INTEGER REFERENCES users(id),
    imported_at TEXT NOT NULL
);

CREATE TABLE bank_transactions (
    id INTEGER PRIMARY KEY,
    import_id INTEGER REFERENCES bank_imports(id),
    date TEXT NOT NULL,
    amount_cents INTEGER NOT NULL,
    description TEXT NOT NULL,
    reference TEXT NOT NULL DEFAULT '',
    matched_type TEXT NOT NULL DEFAULT '' CHECK(matched_type IN ('', 'sales_invoice', 'purchase_invoice', 'journal_entry')),
    matched_id INTEGER,
    journal_entry_id INTEGER REFERENCES journal_entries(id),
    imported_at TEXT NOT NULL
);

CREATE TABLE assets (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    acquired_date TEXT NOT NULL,
    cost_cents INTEGER NOT NULL,
    useful_life_years INTEGER NOT NULL CHECK(useful_life_years > 0),
    salvage_cents INTEGER NOT NULL DEFAULT 0,
    account_id INTEGER NOT NULL REFERENCES accounts(id),
    depreciation_account_id INTEGER NOT NULL REFERENCES accounts(id),
    disposed_date TEXT,
    created_at TEXT NOT NULL
);

CREATE TABLE asset_depreciations (
    asset_id INTEGER NOT NULL REFERENCES assets(id),
    fy_year INTEGER NOT NULL,
    journal_entry_id INTEGER NOT NULL REFERENCES journal_entries(id),
    amount_cents INTEGER NOT NULL,
    PRIMARY KEY(asset_id, fy_year)
);

CREATE TABLE period_locks (
    period TEXT PRIMARY KEY,
    kind TEXT NOT NULL DEFAULT 'vat' CHECK(kind IN ('vat', 'yearend', 'manual')),
    locked_at TEXT NOT NULL,
    locked_by INTEGER REFERENCES users(id)
);

CREATE TABLE deadlines (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL,
    period TEXT NOT NULL,
    due_date TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('open', 'done')),
    done_at TEXT,
    UNIQUE(kind, period)
);

CREATE TABLE year_end_notes (
    year INTEGER PRIMARY KEY,
    accounting_principles TEXT NOT NULL DEFAULT '',
    commitments TEXT NOT NULL DEFAULT '',
    related_party_notes TEXT NOT NULL DEFAULT '',
    auditor_note TEXT NOT NULL DEFAULT '',
    employee_avg INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);

CREATE TABLE sequences (
    key TEXT PRIMARY KEY,
    last_val INTEGER NOT NULL
);

CREATE INDEX idx_journal_entries_date ON journal_entries(date);
CREATE INDEX idx_journal_entries_period ON journal_entries(period);
CREATE INDEX idx_postings_entry_id ON postings(entry_id);
CREATE INDEX idx_postings_account_id ON postings(account_id);
CREATE INDEX idx_sales_invoices_status_due ON sales_invoices(status, due_date);
CREATE INDEX idx_purchase_invoices_status_due ON purchase_invoices(status, due_date);
CREATE INDEX idx_bank_transactions_matched_date ON bank_transactions(matched_type, date);
CREATE INDEX idx_audit_log_at ON audit_log(at);
