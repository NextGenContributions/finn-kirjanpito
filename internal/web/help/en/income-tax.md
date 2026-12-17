# Income tax workpaper

An **Oy** pays corporate income tax (*yhteisövero*) on its **taxable income**, not directly on its accounting profit. **Year end → Income tax** (`/year-end/<year>/income-tax`) shows each step, records the reviewed result and books the tax entry. It supports the **6B** return and your accountant's review. It is not tax advice; Vero's assessment is final.

## Steps

1. **Accounting result before tax:** taken from line 9 of the income statement.
2. **Tax adjustments:** enter the booked amount for each item. Each category cites its legal source:
   - *Fines, penalty fees and sanctions* are not deductible ([EVL 16 § 5 kohta](https://finlex.fi/fi/laki/ajantasa/1968/19680360)). Private parking control fees and contractual penalties stay deductible.
   - *Tax surcharges and late-payment interest on taxes* are not deductible ([Act 1556/1995](https://finlex.fi/fi/laki/ajantasa/1995/19951556)).
   - *Representation expenses:* only 50 % is deductible, so half is added back ([EVL 8 § 1 mom. 8 kohta](https://finlex.fi/fi/laki/ajantasa/1968/19680360)).
   - *Limited interest* and *earlier non-deductible interest now deducted* ([EVL 18 a §](https://finlex.fi/fi/laki/ajantasa/1968/19680360)). The limit applies only above €500,000 of net interest a year.
   - *Tax-exempt dividends* are deducted ([EVL 6 a §](https://finlex.fi/fi/laki/ajantasa/1968/19680360)); check the exceptions.
   - *Other add-back / deduction:* manual categories. Give the reason and legal basis in a note.
3. **Loss pool:** confirmed losses are deducted automatically, oldest first ([TVL 119 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535)). Losses up to tax year 2025 last 10 years; corporate losses from 2026 last 25 years ([Vero](https://www.vero.fi/tietoa-verohallinnosta/uutishuone/verotuksen_muutoksia/yhteisoveroprosentti-alenee-ja-elinkeinotoiminnan-tappioiden-vahentamisaika-pitenee/)). Recording a workpaper for a loss year adds the loss to the pool. Enter losses confirmed by Vero, for example from years before using this app, with the decision reference. They replace the computed amount. The app does not check ownership changes, which may forfeit losses ([TVL 122 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535)).
4. **Rate:** the **tax year** is the calendar year in which the financial year ends. The rate is **20 %** for 2014–2026 and **18 %** from 2027 ([TVL 124 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535)). Tax is rounded to the cent.
5. **Prepayments:** book each *ennakkovero* payment on `1765`. Income tax already on `9900` for the year counts as this year's tax. The difference is the remaining payable or refundable amount.

## Recording

**Record workpaper and post tax entry** records exactly the figures you reviewed. If anything has changed since, the record is refused. The entry is dated the financial year end, or a date you choose within the year:

| Situation | Entry |
|---|---|
| Tax exceeds what is already expensed | Dr `9900` / Cr `1765` (up to prepayments), Cr `2940` for the rest |
| Less than already expensed | Dr `1765` / Cr `9900` |
| Equal | no entry; the workpaper is still recorded |

The entry is VAT-neutral, so it can be dated in a month with a filed VAT return. A **sealed year** or a posted **closing entry** blocks it, so book the tax before closing. The recorded workpaper is evidence for the **tax** readiness gate. It is included in the statements pack and in the books export (`income_tax_workpapers.csv`). If the books change, the gate fails again. To correct it, reverse it with a reason; reverse later years that used its losses first. Every action is audited.

## Export and 6B

**Export CSV for 6B** and **Print** list each step, adjustment and legal source, the loss table, the entry lines and the checks. Neither marks 6B as filed. File 6B in MyTax within four months of the end of the financial year's last month, then record the filing on the year-end page. The assistant tools `income_tax_get`, `income_tax_preview`, `income_tax_adjustments` and `income_tax_post` follow the same rules.
