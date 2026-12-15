# i18n by key catalogue; Finnish is the statutory output

## Context
The founders read English; Finnish authorities read Finnish. The law requires the financial
statements in Finnish or Swedish (KPL 3:5).

## Decision
All user-visible strings live in `internal/i18n/en.go` and `fi.go`; templates call `T(key)`;
a test fails if either catalogue is missing a key. Statutory documents (invoice, income
statement, balance sheet, notes) are Finnish-first with an English view.

## Consequences
- No untranslated strings slip into the UI.
- Adding a string means adding it twice; the parity test enforces it.
