# 5. Reference material for the implementation: chart of accounts and statement layout

*Compiled 2026-12-15 from the Accounting Act, the PMA decree and KILA guidance.*

## Account number ranges (Finnish convention, tilikartta)

Finnish charts of accounts conventionally group by the first digit. The software ships a
seeded chart that follows this; users can add accounts but cannot delete ones with postings.

| Range | Class | Examples |
|---|---|---|
| **1xxx** Vastaavaa (assets) | Current + fixed assets | 1910 Pankkitili (bank), 1700 Myyntisaamiset (trade receivables), 1250 Koneet ja kalusto (machinery/equipment), 1230 ATK-ohjelmat (software) |
| **2xxx** Vastattavaa (liabilities + equity) | Short-term liabilities, equity | 2800 Ostovelat (trade payables), 2939 Muut velat (other liabilities), 2960 Alv-velka (VAT payable), 2010 Osakepääoma (share capital), 2080 Edellisten tilikausien voitto (retained earnings), 2090 Tilikauden voitto (profit for the period) |
| **3xxx** | (used for internal/transfer accounts; optional) | 3000 Alv-saaminen / VAT receivable |
| **4xxx–7xxx** P&L | | 4000 Myyntitulot (revenue), 5xxx Materiaalit ja palvelut, 6xxx Liiketoiminnan muut kulut, 7xxx Palkat, 8xxx Poistot (depreciation), 9xxx Rahoituskulut (interest) |

**The three accounts every automatic posting must use correctly**

| Transaction | Debit | Credit |
|---|---|---|
| Sales invoice, domestic 25.5 % | 1700 Myyntisaamiset (gross) | 4000 Myyntitulot (net), **2960 Alv-velka (VAT)** |
| Sales invoice, EU B2B reverse charge 0 % | 1700 Myyntisaamiset | 4000 Myyntitulot (with "reverse charge" note; 0 € VAT) |
| Purchase invoice, domestic 25.5 % | 5xxx/6xxx expense (net), **1918 Alv-saaminen (VAT receivable)** | 2800 Ostovelat (gross) |
| Purchase invoice, foreign SaaS (reverse charge) | 6xxx expense (net), 1918 Alv-saaminen (25.5 %) | 2800 Ostovelat (net), **2960 Alv-velka (25.5 %)** — the two VAT lines net to zero |
| Bank payment of supplier invoice | 2800 Ostovelat | 1910 Pankkitili |
| Bank receipt from customer | 1910 Pankkitili | 1700 Myyntisaamiset |
| Depreciation year end | 8xxx Poistot | 1250 Koneet ja kalusto (accumulated) |

A **VAT receivable** account (1918) is kept separate from a VAT liability account (2960) so the
VAT report can be produced by summing them; the "net VAT to pay" is the difference.

## PMA income statement layout for a micro company (tuloslaskelma)

1. **Liikevaihto** (Net turnover)
2. Liiketoiminnan muut tuotot (Other operating income)
3. Materiaalit ja palvelut (Materials and services)
4. Henkilöstökulut (Staff costs)
5. Poistot ja arvonalentumiset (Depreciation and impairment)
6. Liiketoiminnan muut kulut (Other operating expenses)
7. **Liikevoitto / -tappio** (Operating profit/loss)
8. Rahoitustuotot ja -kulut (Financial income and expenses)
9. **Voitto / tappio ennen tilinpäätössiirtoja ja veroja**
10. Tilinpäätössiirrot (Appropriations — depreciation difference, optional)
11. Tuloverot (Income taxes)
12. **Tilikauden voitto / tappio** (Profit/loss for the period)

## PMA balance sheet layout (tase)

**Vastaavaa (Assets)**
- A. Pysyvät vastaavat — I. Aineettomat hyödykkeet, II. Aineelliset hyödykkeet, III. Sijoitukset
- B. Vaihtuvat vastaavat — I. Vaihto-omaisuus, II. Saamiset (lyhytaikaiset), III. Rahat ja pankkisaamiset

**Vastattavaa (Equity and liabilities)**
- A. Oma pääoma — I. Osakepääoma, II. Edellisten tilikausien voitto/tappio, III. Tilikauden voitto/tappio
- B. Tilinpäätössiirtojen kertymä (optional)
- C. Vieras pääoma — I. Pitkäaikainen, II. Lyhytaikainen

## Notes (PMA liitetiedot) a micro Oy typically needs

- Accounting principles (valuation, depreciation method and rates)
- Number of employees (average)
- Share capital and changes
- Loans and other receivables from/to related parties (shareholders)
- Expenses of the financial period broken down by nature (if not shown on the face)
- Commitments and contingent liabilities (rent, guarantees)
- Auditor's note or the "no auditor" statement (if the audit exemption applies)

The software can generate the first four automatically from the ledger and let the user
confirm the rest from templates.

## Year-end closing sequence the software must implement

1. Verify every bank transaction is reconciled and every purchase has a voucher.
2. Check the trial balance (debits = credits) and that the VAT report matches the VAT accounts.
3. Post accruals (prepaid expenses, accrued salaries, interest) — optional entries with a
   description shown on the notes.
4. Post planned depreciation per asset (straight-line, useful life; EVL maximum rates are a
   tax ceiling, not a requirement).
5. Zero the P&L accounts (the "closing entry" transfers the profit to 2090 / retained earnings
   2080 at the start of the next period).
6. Generate the statements pack: tuloslaskelma, tase, notes, trial balance, and the
   **"what you still have to do" checklist** (6B by 30 Apr, PRH by 31 Aug).
7. Lock the year (no further edits; corrections in the next period).

## Taxes — accounts

| Tax | Account | Where it goes |
|---|---|---|
| VAT payable (output) | 2960 Alv-velka | 2960 credit on sales; debited when the return is paid |
| VAT receivable (input) | 1918 Alv-saaminen | 1918 debit on purchases; credited when the refund is received |
| Payroll withholding | 2941 Ennakonpidätysvelka | Payable to the Tax Administration by the 12th |
| TyEL payable | 2942 Tyel-velka | Paid to the pension company |
| Employer's social contributions | 2943 Sosiaaliturvamaksu | Paid to the Tax Administration |
| Corporate income tax | 9xxx Tuloverot / 2940 Verovelka | Accrued at year end or via prepayments |

## Sources

- [Accounting Act 1336/1997, chapter 3 (financial statements)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Accounting Decree 1339/1997 / PMA 1753/2015](https://www.finlex.fi/fi/laki/ajantasa/1997/19971339)
- [KILA — guidance and statements](https://kirjanpitolautakunta.fi/voimassaolevat)
- [PRH — financial statement forms](https://www.prh.fi/en/companiesandorganisations/financial_statements.html)
- [Karma Accounts — Finnish GAAP (FAS)](https://karmaaccounts.fi/articles/finnish-gaap-fas)
