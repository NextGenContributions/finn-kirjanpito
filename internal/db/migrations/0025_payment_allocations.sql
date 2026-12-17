-- P1.5 payment allocation: one posted settlement entry per allocation,
-- applying a bank (or manual) amount to one or more open invoices and
-- classifying any difference. Undo reverses the entry and keeps the row.
CREATE TABLE payment_allocations (
    id INTEGER PRIMARY KEY,
    direction TEXT NOT NULL CHECK(direction IN ('sales', 'purchase')),
    bank_txn_id INTEGER REFERENCES bank_transactions(id),
    date TEXT NOT NULL,
    bank_amount_cents INTEGER NOT NULL CHECK(bank_amount_cents >= 0),
    journal_entry_id INTEGER NOT NULL REFERENCES journal_entries(id),
    memo TEXT NOT NULL DEFAULT '',
    created_by INTEGER REFERENCES users(id),
    created_at TEXT NOT NULL,
    undone_at TEXT,
    undone_by INTEGER REFERENCES users(id),
    undo_reason TEXT NOT NULL DEFAULT '',
    reversal_entry_id INTEGER REFERENCES journal_entries(id),
    CHECK((undone_at IS NULL) = (reversal_entry_id IS NULL)),
    CHECK(undone_at IS NULL OR trim(undo_reason) <> '')
);
CREATE UNIQUE INDEX payment_allocations_entry ON payment_allocations(journal_entry_id);
CREATE INDEX payment_allocations_bank_txn ON payment_allocations(bank_txn_id) WHERE bank_txn_id IS NOT NULL;

-- Invoice lines settle a positive amount of one invoice. Residual lines carry
-- a signed amount: positive settles without cash (fee withheld, write-off,
-- discount), negative classifies extra cash (interest, rounding, surplus).
CREATE TABLE payment_allocation_lines (
    id INTEGER PRIMARY KEY,
    allocation_id INTEGER NOT NULL REFERENCES payment_allocations(id),
    line_kind TEXT NOT NULL CHECK(line_kind IN ('invoice', 'residual')),
    invoice_id INTEGER,
    payment_id INTEGER REFERENCES payments(id),
    amount_cents INTEGER NOT NULL CHECK(amount_cents <> 0),
    residual_kind TEXT NOT NULL DEFAULT ''
        CHECK(residual_kind IN ('', 'bank_fee', 'interest', 'rounding', 'fx', 'write_off', 'other')),
    account_id INTEGER REFERENCES accounts(id),
    reason TEXT NOT NULL DEFAULT '',
    CHECK((line_kind = 'invoice' AND invoice_id IS NOT NULL AND payment_id IS NOT NULL AND amount_cents > 0 AND residual_kind = '')
       OR (line_kind = 'residual' AND invoice_id IS NULL AND residual_kind <> '' AND account_id IS NOT NULL)),
    CHECK(residual_kind <> 'write_off' OR (amount_cents > 0 AND trim(reason) <> ''))
);
CREATE INDEX payment_allocation_lines_allocation ON payment_allocation_lines(allocation_id);

ALTER TABLE payments ADD COLUMN allocation_id INTEGER REFERENCES payment_allocations(id);
ALTER TABLE payments ADD COLUMN created_by INTEGER REFERENCES users(id);
CREATE INDEX payments_invoice ON payments(kind, invoice_id);
