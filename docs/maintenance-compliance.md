# Finnish compliance maintenance

This is a maintenance checklist, not legal or tax advice. The figures below describe the application's 2026 baseline; verify current law and transitional provisions with primary authorities before relying on or changing them. See [research sources](research/06-sources.md) and consult a Finnish accountant when appropriate.

## Rules, implementation and tests

| Area and 2026 baseline | Code and content to review | Tests |
|---|---|---|
| VAT: standard 25.5%, reduced 13.5% from 2026-01-01 (previously 14%), newspapers/periodicals 10%, exports/EU B2B/exempt 0% | `internal/tax/rates.go` (`CurrentRates`); `internal/vat/vat.go` buckets and CSV; `internal/web/render.go` rate labels; `internal/web/static/app.js` reads `data-default-vat-bp` from `templates/layout.html` | `internal/tax/rates_test.go`, `internal/vat/vat_test.go`, `internal/invoicing/invoicing_test.go`, `internal/web/theme_csp_test.go` |
| VAT registration €20,000/calendar year; quarterly €100,000, annual €30,000, cash basis €500,000 turnover ceilings; lower-limit relief ended 2025 | `internal/tax/rates.go`, `internal/web/handlers_dashboard.go`, `internal/i18n/{en,fi}.go` | `internal/tax/rates_test.go`, `internal/i18n/i18n_test.go` |
| VAT due dates: monthly/quarterly 12th of second following month, adjusted to business day; annual last day of February; EU sales list 20th of next month | `internal/tax/deadlines.go`, `internal/tax/holidays.go` (`statutoryReferenceHolidays`, currently 2026–2027), `internal/vat/periods.go` | `internal/tax/deadlines_test.go`, `internal/vat/vat_test.go` |
| Corporate tax 20%; Form 6B within four months of FY end, PRH statements within eight months; check current YTJ and iXBRL rules | `internal/tax/rates.go`, `internal/tax/deadlines.go`, `internal/reports/yearend.go`, `internal/web/templates/yearend_pack_print.html` | `internal/tax/deadlines_test.go`, `internal/reports/yearend_test.go` |
| KPL 2:10 retention: vouchers six years from end of calendar year FY ended; statements and ledgers ten years from FY end | `internal/reports/retention.go`, `internal/reports/archive_readme.go` (`archiveRetentionRule`), `internal/web/templates/settings_retention.html`, `internal/web/templates/year_archives.html`, `internal/web/help/{en,fi}/year-archive.md` | `internal/reports/retention_test.go`, `internal/reports/archive_test.go` |
| Audit exemption thresholds €100k balance sheet, €200k turnover, three employees over two consecutive FYs; micro-company limits €450k, €900k, ten employees | `internal/tax/rates.go`, `internal/web/handlers_dashboard.go`, `internal/reports/yearend.go` | `internal/tax/rates_test.go`, `internal/web/e2e_round3b_test.go` |
| PMA micro-company statements and mandatory notes | `internal/reports/pma.go`, `internal/reports/yearend.go`, `internal/db/migrations/0002_seed_accounts.sql` | `internal/reports/reports_test.go`, `internal/reports/yearend_test.go` |
| Penalties, YEL/TyEL, payroll: VAT late fee €3/day for days 1–45 (max €135), then €135 plus 2%; interest reference + 7 percentage points; 2026 TyEL average 24.40%, employee 7.30%, minimum €71.72/month; ownership thresholds and Income Register five-day rule | `internal/web/help/{en,fi}/deadlines-and-penalties.md`, `start-here-for-founders.md`, `docs/research/02-taxes-and-deadlines.md`, `docs/research/04-risks-and-pitfalls.md` | Manual review and `TestTemplateKeysExist` |

Confirm each baseline and its applicability with the authority; thresholds, eligibility conditions, penalties and deadlines can change.

## Monitoring and cadence

- **December 1–15 annually:** check next year's VAT rates and reduced-rate categories, turnover thresholds, TyEL/YEL, PRH/iXBRL and holidays; extend `statutoryReferenceHolidays` for the next year.
- **July 1–7:** check the Bank of Finland's second-half reference/penalty interest and any mid-year supplementary-budget tax changes.
- **Ad hoc:** check Vero/PRH announcements affecting rates, MyTax boxes, filing formats or deadlines.

Monitor [Vero newsroom](https://www.vero.fi/en/about-us/newsroom/) and its VAT, 6B and penalty pages; [Finlex](https://finlex.fi/) consolidated acts 1501/1993 (VAT), 1336/1997 (Accounting Act), 1753/2015 (PMA), 1141/2015 (Audit Act), 360/1968 (EVL), and 395/2006 (TyEL); [PRH](https://www.prh.fi/) filing rules and fees; [KILA](https://kirjanpitolautakunta.fi/voimassaolevat); and the Bank of Finland, Elo and ETK for reference interest and pension rates.

## Update procedure

1. Verify the statute, authority guidance, effective date and transitional rules. Preserve historical `CurrentRates(asOf)` behavior so old invoices and returns remain reproducible.
2. Add dated rate branches in `internal/tax/rates.go`; review VAT buckets/CSV in `internal/vat/vat.go`, rate formatting in `internal/web/render.go`, and the server-rendered `data-default-vat-bp` used by `app.js`. Update holidays and deadlines as needed.
3. Add before/on-effective-date cases to `internal/tax/rates_test.go`, `internal/tax/deadlines_test.go`, and `internal/vat/vat_test.go`, plus relevant invoicing and frontend tests.
4. Update both `internal/i18n/{en,fi}.go` catalogues and both languages of help (`vat-basics`, `reverse-charge`, `deadlines-and-penalties`, `year-end`, `start-here-for-founders`, and `glossary`).
5. Update `docs/research/01`–`06` research dates and source URLs and the companion `skills/finn-kirjanpito/SKILL.md` rates, thresholds and examples. Assistant prompts use `tax.CurrentRates` dynamically.
6. Run `go build ./...`, `go test -race ./...`, and `golangci-lint run ./...`. Follow the release process and `scripts/bump-version.sh` only when authorized.
