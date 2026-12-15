# Money as integer cents, VAT in basis points

## Context
Floating-point money produces off-by-one-cent errors that surface in tax filings.

## Decision
`int64` euro cents everywhere; quantities in milli-units; VAT rates in basis points
(2550 = 25.5 %). VAT is rounded per line half-up to the cent; invoice totals are the sum of
rounded line values.

## Consequences
- Deterministic totals, unit-testable rounding.
- Input parsing accepts both `12,50` and `12.50` and formats by language.
