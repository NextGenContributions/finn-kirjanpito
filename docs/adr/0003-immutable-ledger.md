# Immutable ledger, corrections by reversal

## Context
KPL 2:5 requires verifiable vouchers and does not allow silent editing of posted entries.
An audit must be able to see what was originally recorded.

## Decision
Journal entries and postings are never updated or deleted — enforced in Go and by SQLite
triggers. Corrections are new entries with `reverses = <original id>`. A period lock blocks
new postings (VAT return marked filed, or year closed). Every mutation is appended to
`audit_log`.

## Consequences
- The ledger is truthful by construction and survives an audit.
- Mistakes stay visible, which is the point; the UI offers "Reverse" rather than "Edit".
