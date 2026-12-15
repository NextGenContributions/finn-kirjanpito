# 1. Legal framework: bookkeeping for a Finnish limited company (Oy)

*Researched 2026-12-15. Every figure below links to its source. Laws change; re-check
vero.fi / finlex.fi before relying on a number for a filing.*

## The four layers of Finnish GAAP (FAS)

Finnish accounting law is not one statute. "Hyvä kirjanpitotapa" (good accounting practice,
Accounting Act 1:3) is made of:

| Layer | What it covers | Source |
|---|---|---|
| Accounting Act (KPL, kirjanpitolaki 1336/1997) | Who keeps books, what the financial statements contain, valuation, accruals, consolidation, IFRS | [Finlex 1336/1997](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336) · [English translation](https://www.finlex.fi/en/legislation/1997/1336) |
| Accounting Ordinance (KPA, kirjanpitoasetus 1339/1997) | Schedules and notes for companies that are **not** small/micro | [Finlex](https://www.finlex.fi/fi/laki/ajantasa/1997/19971339) |
| PMA decree 1753/2015 | Shorter schedules and notes for **micro and small** companies (this is what a 2-person startup uses) | [KILA guidance](https://kirjanpitolautakunta.fi/voimassaolevat) |
| Accounting Board (KILA, kirjanpitolautakunta) statements | Interpretations of the Act | [kirjanpitolautakunta.fi](https://kirjanpitolautakunta.fi/voimassaolevat) |

Our company is micro, so the PMA schedules apply: income statement + balance sheet + a short
note list, and **no management report** (KPL 3:1). Cash flow statement is only for large
companies and public-interest entities.

Overview: [Karma Accounts — Finnish GAAP (FAS)](https://karmaaccounts.fi/articles/finnish-gaap-fas).

## Who must keep books, and from when

- **Every business keeps books from day one** — not from the first invoice. Setup costs,
  bank account fees and the first purchases all belong in the books.
  ([Tilitoimisto N.M guide](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide), [KPL 1336/1997](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336))
- An **Oy always keeps double-entry bookkeeping** (kirjanpito). Single-entry (yksinkertainen
  kirjanpito) is only available to a private trader (toiminimi) with minor operations.
- Books are kept in **euros**, and the financial statements in **Finnish or Swedish** (KPL 3:5).
  An English internal translation is fine but is not the statutory document.
  ([Karma — FAS](https://karmaaccounts.fi/articles/finnish-gaap-fas))

## What a bookkeeping entry must contain

Per KPL 2:5, each **voucher (tosite)** must show: date, voucher number, content of the
transaction, amount, and the accounts it is posted to. A voucher must be *verifiable*
(todennettavissa) — a receipt, an invoice, a bank statement line, or a contract. Digital
vouchers must stay legible and machine-readable for their whole retention period.

Practical rules that follow from this:

1. **No entry without a voucher.** A deduction without a valid receipt can be disallowed in
   a tax audit.
2. **Number vouchers sequentially** and keep them linked to the entry.
3. **Do not delete or overwrite posted entries.** Corrections are made with a reversing
   entry plus the correct entry (KPL 2:5, "oikaisu"), and the original is kept.
4. **Record promptly** — the Act requires up-to-date bookkeeping; the safe rhythm is monthly.

## Retention periods (KPL 2:10)

| Material | Retention |
|---|---|
| Vouchers (tositteet): receipts, invoices, bank statements, correspondence about a transaction | **6 years** from the end of the financial year in which the accounting period ended |
| Financial statements, annual report, ledgers, chart of accounts, list of ledgers | **10 years** from the end of the financial year |

Digital storage is allowed for everything except the *balance book* (tasetilikirja) — and even
that is accepted digitally with proper safeguards in practice. The board is responsible for
the archive.
([Finrepo — retention](https://finrepo.fi/en/accounting-11-how-long-accounting-records-should-be-retained-for),
[KPL 2:10](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336))

The tax administration's right to audit reaches 3 years back after the accounting year
(statute of limitations), but a 10-year window applies to some property/accounting offences and
for establishing the acquisition cost of fixed assets, which is why the 10-year rule exists.

## Size classes and what they switch off

A company is micro/small if **in both the year just ended and the year before** it exceeded at
most **one** of the limits on the balance-sheet date (KPL 1:4a / 1:4b):

| Class | Balance sheet total | Turnover | Average staff |
|---|---|---|---|
| Micro | 450 000 € | 900 000 € | 10 |
| Small | 7 500 000 € | 15 000 000 € | 50 |
| Large | 25 000 000 € | 50 000 000 € | 250 |

Limits were raised by Act 605/2024 for financial years starting 1 Jan 2025 or later.
([Karma — FAS](https://karmaaccounts.fi/articles/finnish-gaap-fas))

**Audit exemption** has its own, much lower limits (Auditing Act 1141/2015, 2:2). No auditor is
needed if, in **both** of the last two financial years, at most **one** of these is exceeded:

- balance sheet total **100 000 €**
- turnover **200 000 €**
- average employees **3**

An auditor is still required if the articles of association demand it, if the company is a
holding company with significant influence over another bookkeeping entity, or if shareholders
holding 10 % of the shares demand one at the general meeting.
([Karma — audit requirements](https://karmaaccounts.fi/articles/audit-requirements-finland),
[PRH FAQ](https://www.prh.fi/en/companiesandorganisations/financial_statements/frequently_asked_questions.html))

## Financial statements (tilinpäätös) — what a micro Oy must produce

1. **Income statement (tuloslaskelma)** — PMA small-company layout.
2. **Balance sheet (tase)** — PMA small-company layout.
3. **Notes (liitetiedot)** — PMA note list (e.g. accounting principles, related-party
   loans, staff, security given). 4R.

Content requirements: [KPL 3:1–3:2](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336) —
financial statements must give a **true and fair view** (oikea ja riittävä kuva).

**Deadlines** (calendar-year Oy, year ends 31 Dec):

| Filing | Deadline | Source |
|---|---|---|
| Financial statements approved/signed | 4 months after year end (30 Apr) | [PRH](https://www.prh.fi/en/companiesandorganisations/financial_statements/limited_liability_companies_co-operatives_and_other_companies.html) |
| Tax return (form 6B with financial statements attached) | **4 months** after the end of the last calendar month of the accounting period | [vero.fi deadlines](https://www.vero.fi/en/businesses-and-corporations/important_dates_and_deadlines_for_corporate_taxpayers/) |
| Financial statements to the Trade Register (PRH) | **8 months** after year end (31 Aug), **free of charge**; late filing costs a fee | [PRH — digital financial statements](https://www.prh.fi/en/companiesandorganisations/financial_statements/limited_liability_companies_co-operatives_and_other_companies/digital.html) |

Filing the **structured (iXBRL)** statements to PRH by the tax-return deadline lets the Tax
Administration pull them automatically — but a small company is not yet *obliged* to use iXBRL
(mandatory only for sustainability-reporting companies: turnover > 450 M€ and > 1 000 staff).
Other companies file in the **ytj.fi online service**; PDF filing via the service is possible,
and a PDF sent by email is not the route.
([PRH — digital statements](https://www.prh.fi/en/companiesandorganisations/financial_statements/limited_liability_companies_co-operatives_and_other_companies/digital.html),
[XBRL International](https://www.xbrl.org/news/finlands-near-universal-inline-xbrl-mandate-passes-parliament/))

**Consequence of not filing:** PRH sends a request to file; if ignored the company can be
**deregistered or ordered into liquidation**. That is the single most serious administrative
deadline for an Oy.
([PRH FAQ Q9–Q10](https://www.prh.fi/en/companiesandorganisations/financial_statements/frequently_asked_questions.html))

## Accounting-significant facts for a software

- **Accrual basis (suoriteperuste)** is the default: revenue when the service is delivered,
  expense when the benefit is received. Cash-basis ("maksuperusteinen") is a narrow relief for
  small entities and not the default; the software should post by invoice date and support
  period-end accrual entries.
- **Valuation:** receivables and liabilities at nominal value; fixed assets at acquisition cost
  less planned depreciation (KPL 5). Depreciation must be booked for tax deduction too — EVL 54
  bars deducting more than is booked ([Karma — FAS](https://karmaaccounts.fi/articles/finnish-gaap-fas)).
- **Language:** Finnish or Swedish. Notes may be in the other national language; the software
  emits Finnish statements with an English view for the founders.
- **Signing:** the board approves and signs the financial statements; an electronic signature
  is accepted for Trade Register filings ([PRH FAQ Q1](https://www.prh.fi/en/companiesandorganisations/financial_statements/frequently_asked_questions.html)).
- **Tositteet:** paper receipts can be photographed; the digital copy is the voucher if it is
  legible and kept per the retention table.

## References

- [Accounting Act 1336/1997 (Finlex, Finnish)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Accounting Act 1336/1997 (Finlex, English translation)](https://www.finlex.fi/en/legislation/1997/1336)
- [Accounting Board (KILA) guidance](https://kirjanpitolautakunta.fi/voimassaolevat)
- [PRH — Financial statements](https://www.prh.fi/en/companiesandorganisations/financial_statements.html)
- [PRH — Filing financial statements late / fees](https://www.prh.fi/en/companiesandorganisations/financial_statements/filing_financial_statements_late/fee-for-late-submission.html)
- [Karma Accounts — Finnish GAAP (FAS)](https://karmaaccounts.fi/articles/finnish-gaap-fas)
- [Karma Accounts — Audit requirements](https://karmaaccounts.fi/articles/audit-requirements-finland)
