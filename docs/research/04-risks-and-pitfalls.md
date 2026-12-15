# 4. Risks, pitfalls and how to stay lawful

*Researched 2026-12-15.*

Doing the books yourself is legal and common in Finland. The risk is not "DIY" — it is
**silence**: an unfiled return, an unrecorded receipt, a deadline that passed while you were
building product.

## Who carries the liability

- Under the Accounting Act the **board of directors (hallitus) and managing director** are
  responsible for organising bookkeeping and the financial statements. In a two-founder Oy both
  founders are typically board members, so personal responsibility for *arranging* the books is
  real. ([Karma — FAS](https://karmaaccounts.fi/articles/finnish-gaap-fas),
  [Pome Group](https://www.pomegroup.studio/resources/blog/accounting-software-accountant-startup-finland))
- A bookkeeper's mistake does not remove the board's duty of supervision — delegating to an
  agency or to software does not transfer responsibility.

## Penalties you can actually hit

| Situation | Consequence | Source |
|---|---|---|
| VAT return 1–45 days late | **€3/day**, max €135 | [vero.fi](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/) |
| VAT return > 45 days late | €135 **+ 2 %** of tax due (max €15 000 per tax) | [vero.fi](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/) |
| Return not filed after a reminder | Assessment **by estimate** + punitive tax increase **up to 25 %** + the late penalty | [vero.fi](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/), [Karma](https://karmaaccounts.fi/articles/vat-return-deadlines-finland) |
| Late payment | **Late-payment interest** (reference rate + 7 pp, e.g. 2026 rates on [korkotutka.fi](https://korkotutka.fi/viivastyskorko/)) | [vero.fi](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/) |
| Financial statements to PRH **late** | PRH **late fee**; if the request is ignored → **deregistration / liquidation order** | [PRH](https://www.prh.fi/en/companiesandorganisations/financial_statements/filing_financial_statements_late/fee-for-late-submission.html) |
| Financial statements never filed (even dormant) | Company can be struck off; PRH states inactive companies must still file | [PRH FAQ Q2](https://www.prh.fi/en/companiesandorganisations/financial_statements/frequently_asked_questions.html) |
| Missing voucher for a deduction | Deduction **disallowed** in an audit | [Tilitoimisto N.M](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide) |
| Bookkeeping not kept at all | **Kirjanpitorikos** (accounting offence, Criminal Code 30:9) and **veropetos** (tax fraud) in serious cases — up to imprisonment | [KPL 1336/1997](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336) |

**Deleting a posted entry, or "fixing" books after the fact by editing** is itself a red flag in
an audit: corrections must be reversing entries with the original kept (KPL 2:5).

## The ten mistakes that actually happen to small companies

1. **Starting bookkeeping late** — thinking it starts with the first sale. It starts on day one.
2. **Mixing personal and company money** — hours of untangling; an audit problem for an Oy
   because the company is a separate person.
3. **Losing vouchers** — no receipt, no deduction; the 6-year rule means you find out much later.
4. **Forgetting reverse charge on foreign SaaS** (AWS, Google, OpenAI, GitHub, Adobe) — the
   single most common error for digital startups ([Tilitoimisto N.M](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)).
5. **Wrong VAT rate** — 25.5 % is the default; 13.5 % is a narrow list; "10 %" is newspapers.
6. **Skipping a nil VAT return** — a quiet period still needs a return; penalty applies even
   with zero tax ([vero.fi](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/)).
7. **Missing the filing calendar** — VAT on the 12th, 6B within 4 months, PRH within 8 months,
   EU sales list on the 20th.
8. **Forgetting the audit test** — crossing two of the three limits (100 k€ / 200 k€ / 3 staff)
   ends the audit exemption; a decision must be taken at the general meeting.
9. **Forgetting to book the payroll side** — when the first salary is paid, TyEL insurance must
   exist before the first payday report and employer contributions are due on the 12th.
10. **No year-end review** — the 4-month 6B deadline lands right after the 3-month VAT deadline,
    and nobody has done the depreciation or accruals.

Sources: [Tilitoimisto N.M](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide),
[Karma — VAT deadlines](https://karmaaccounts.fi/articles/vat-return-deadlines-finland),
[vero.fi](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/).

## How the software should reduce each risk

| Risk | Guardrail designed into finn-kirjanpito |
|---|---|
| Entry with no receipt | Every purchase entry requires a voucher/attachment reference; dashboard shows "missing receipts" count |
| Editing posted entries | Posted entries are immutable; corrections are reversals that reference the original; full audit log |
| Wrong VAT rate | Rate picker defaults to 25.5 %, shows the reduced-rate list; reverse-charge is a single documented "foreign purchase" flow that auto-creates both VAT lines |
| Missing a deadline | Deadline engine generates VAT/6B/PRH/EU-list dates from company settings, with countdown banners and overdue red alerts on every page |
| Skipping nil returns | Periods with no activity still appear in the deadline list flagged "nil return due" |
| Foreign supplier VAT | "Reverse charge" purchase type shows the two lines, and the VAT report includes them in the right boxes |
| Mixing money | Every entry is tied to the company; no personal cash accounts by default; bank account import is a separate reconciliation step |
| Audit threshold surprise | Dashboard warns when turnover / balance sheet / staff pass the audit or micro limits |
| Losing records | Backups, export of everything to CSV/JSON, retention dates shown per year |
| Not knowing what to do | Guided onboarding checklist, bilingual explanations on every screen, help centre with the rules and "why this matters" |

## "When to call a professional" — honest boundary

Software can do the routine: recording, VAT computation, deadlines, statements, reports.
These moments are worth buying a few hours of an accountant's time (or at least a review):

- first year-end before filing 6B (a one-off review of the statements is far cheaper than a
  monthly retainer);
- the first employee / first payroll;
- any of: VAT audit letter, assessment by estimate, ownership change, share issue, goodwill,
  business acquisition, EU/OSS distance sales, crypto or investment activity;
- the year the company approaches the audit limits (100 k€ / 200 k€ / 3 staff).

The software should say this in the UI, not hide it.

## References

- [Vero — Late penalty charges](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/)
- [PRH — Frequently asked questions](https://www.prh.fi/en/companiesandorganisations/financial_statements/frequently_asked_questions.html)
- [PRH — Fee for late submission](https://www.prh.fi/en/companiesandorganisations/financial_statements/filing_financial_statements_late/fee-for-late-submission.html)
- [Accounting Act 1336/1997](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Tilitoimisto N.M — Bookkeeping in Finland 2026](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)
- [Karma Accounts — Audit requirements](https://karmaaccounts.fi/articles/audit-requirements-finland)
