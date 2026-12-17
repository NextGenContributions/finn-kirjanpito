# 2. Taxes, VAT and the compliance calendar

*Researched 2026-12-15. Rates are the 2026 ones. Check vero.fi before filing.*

## VAT (arvonlisäverolaki, ALV)

### Rates in 2026

| Rate | Applies to |
|---|---|
| **25.5 %** standard | Default for services, most goods, SaaS subscriptions |
| **13.5 %** (from 1 Jan 2026; was 14 %) | Food, restaurants, books, newspapers/magazines*, medicines, public transport, hotel rooms, cultural/sports entrance fees, cut flowers |
| **10 %** | Newspapers and periodicals sold by subscription (down from 13.5 % in 2026), some other items |
| **0 %** | Exports, intra-EU supplies of goods, reverse-charge sales to VAT-registered EU businesses, certain vessel/aircraft services |

*Newspapers/periodicals: the 2026 change cut the reduced rate from 13.5 % to 10 %.
([vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/),
[vatcalc — 2026 reduced rate cut](https://www.vatcalc.com/finland/finland-cuts-reduced-vat-to-13-5-jan-2026/))*

### Registration and thresholds

- Registration is **compulsory once turnover in the calendar year exceeds 20 000 €**
  (from the day the limit is passed). The lower-limit relief (alarajahuojennus) **ended on
  1 Jan 2025** — no relief between 20 000 and 30 000 € any more.
- A company **may register voluntarily** before the threshold (usually worth it if you sell
  B2B: you deduct input VAT and look credible).
- Micro startuppers often sell only B2B services or nothing yet — registration status must be
  a setting in the software, because it chooses where VAT goes on every invoice.
  ([Karma — VAT return deadlines](https://karmaaccounts.fi/articles/vat-return-deadlines-finland),
  [vatcalc](https://www.vatcalc.com/finland/finland-vat-guide/))

### VAT periods and due dates

Default is **monthly**. You may apply for:

| Turnover (calendar year) | Period allowed | Due date |
|---|---|---|
| any | **Monthly** (default) | **12th of the 2nd month after the period** |
| ≤ 100 000 € | **Quarterly** | 12 May / 12 Aug / 12 Nov / 12 Feb |
| ≤ 30 000 € | **Annual** | last day of February of the following year |

- Return **and payment** are due on the same day. If the 12th is a weekend or public holiday
  it moves to the next business day (e.g. Oct 2026 → 14 Dec 2026; Dec 2026 → 12 Feb 2027).
- A **nil return is still due** for every period ("No activities during the tax period" in MyTax).
- Filing is **electronic only** (MyTax / OmaVero), via Suomi.fi mandate if an accountant files.
- Corrections under €500 can go in the next return; above that a replacement return.
  ([Karma — VAT deadlines](https://karmaaccounts.fi/articles/vat-return-deadlines-finland),
  [Vero — when to file and pay](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/))
- **EU sales list (yhteenvetoilmoitus)** for qualifying EU B2B goods and services: **every
  calendar month with reportable sales, even if the VAT return is quarterly or annual**.
  Due by the **20th of the next month**, moved to the next business day if it falls on a
  weekend or public holiday.
  ([Vero — filing guide and corrections](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/international-commerce/intra-community-trade/eu-vat-recapitulative-statement/),
  [Vero — VSRALVYV v1.4, §§2, 4 and 6–9](https://www.vero.fi/contentassets/ef5905e0f5b74bcba89aa9ba9c34015d/finnish-tax-administration_description-of-the-data-file_vsralvyv.pdf)).

#### EU sales list in the app

- Go to **VAT → EU sales list**. The month comes from the signed tax event's VAT date,
  not the invoice's current status, the payment date or today's contact. Review that date
  against Vero's goods/services timing rules; the app does not infer adjustments for
  advances, continuous supplies or delivery timing. Commercial credits use their own signed
  period; error corrections to an issued invoice use the corrected tax period.
- Check the frozen buyer VAT number and signed net amounts before confirming. Country-specific
  identifiers can contain letters; format checks are not VIES or proof of registration.
  Missing/malformed IDs and legacy records without frozen or classified facts are excluded
  with a source warning and prevent confirming the list. Review those documents and handle
  unresolved historical or special sales separately, rather than guessing a VAT ID or
  classifying generic `eu_b2b` as services. Triangulation, own-goods transfers and call-off
  stock are not supported in this workflow.
- The VAT detail shows the comparison of the **live** monthly totals to live boxes 311 and
  312 across the entire VAT period. EU filing does not submit, confirm or lock a VAT return.
- Confirm a local copy after month-end. The **CSV and printable summary are worksheets for
  manual entry in OmaVero**, not upload formats. Submit outside the app and record the
  reference or receipt against the exact revision; record Vero's acceptance separately.
  Old done reminders are only legacy local marks. Check OmaVero before resubmitting one.
- After correcting source facts, confirm a **replacement** with a reason; the prior copy and
  evidence remain unchanged. Use the replacement values for the affected buyers, not the
  deltas, in OmaVero. Replace a wrongly reported buyer's amounts with zero. The overall
  VAT-return obligation is separate; check whether it also needs a replacement.
- Optional **VSRALVYV** export is the official `identifier:data` text format, not XML. Set
  `ILMOITIN_SOFTWARE_ID` to the software provider's field 014 identifier
  (`1234567-1_AB` format; the permitted `0000000-0` business-ID placeholder is only for a
  provider without a Finnish Business ID). The app supplies 048 and the generation timestamp
  198; the transfer service supplies 049. The file contains the full revised month's rows,
  including zeroes for removed buyers. Check the file with Ilmoitin's validation before
  uploading; the app does not contact Ilmoitin, perform production onboarding or verify
  acceptance. See Vero's [general electronic filing specification, §§4.4 and 8–10](https://www.vero.fi/globalassets/tietoa-verohallinnosta/ohjelmistokehittajille/finnish-tax-administration_electronic-filing-of-information-returns-general-description.pdf).

Upgrade: take and verify a database backup before applying `0019_eu_sales_list.sql`.
It adds revision and evidence tables without rewriting invoices, tax events, or deadline history.

### VAT return fields

Field numbers are the record codes ("tunnus") of Vero's record description **VSRALVKV v1.10**
(27 Feb 2026, A86/200/2016), which match the 2026 paper form **4001** and the MyTax return.
The app keeps them in one table (`internal/vat/boxes.go`, rule version
`FI-VSRALVKV-1.10/finn-2026-12`); confirmed snapshots record that version.

| Field | Finnish label | English label (Vero) | App use |
|---|---|---|---|
| 056 | Ei toimintaa verokaudella | No activities during the tax period | Nil return; never with 301–320 |
| 301 | Vero kotimaan myynnistä: 25,5 %:n (24 %:n) vero | Tax on domestic sales by tax rate | Sales at 25.5/24 %; tax on non-EU service purchases at that rate |
| 302 | 13,5 %:n (14 %:n) vero | (as above) | Sales at 13.5/14 % |
| 303 | 10 %:n vero | (as above) | Sales at 10 % |
| 304 | Vero tavaroiden maahantuonneista EU:n ulkopuolelta | Tax on imports of goods from outside the EU | Unsupported (always 0) |
| 305 | Vero tavaraostoista muista EU-maista | Tax on goods purchased from other EU Member States | EU goods reverse charge |
| 306 | Vero palveluostoista muista EU-maista | Tax on services purchased from other EU Member States | EU services reverse charge |
| 307 | Verokauden vähennettävä vero | Tax deductible for the tax period | Deductible part only |
| 308 | Maksettava vero / Palautukseen oikeuttava vero (−) | Tax payable or tax that qualifies for refund | 301+302+303+304+305+306+318−307 |
| 309 | 0-verokannan alainen liikevaihto | Turnover taxable at zero VAT rate | Exports; general-rule services sold outside the EU |
| 310 | Tavaroiden maahantuonnit EU:n ulkopuolelta | Imports of goods from outside the EU | Unsupported |
| 311 | Tavaroiden myynnit muihin EU-maihin | Sales of goods to other EU Member States | Also on the EU sales list |
| 312 | Palvelujen myynnit muihin EU-maihin | Sales of services to other EU Member States | Also on the EU sales list |
| 313 | Tavaraostot muista EU-maista | Purchases of goods from other EU Member States | Net of 305 |
| 314 | Palveluostot muista EU-maista | Purchases of services from other EU Member States | Net of 306 |
| 315–317 | Alarajahuojennus | Lower-limit relief | Periods ≤ 12/2024 only; not computed, warned |
| 318–320 | Rakentamispalvelut ja metalliromu | Construction services and scrap metal | Unsupported |

Placement rules from Vero's filling instructions: tax on services bought from outside the EU
goes to 301–303 by rate and its base is not reported; general-rule services sold outside the EU
belong to 309; VAT-exempt sales without a deduction right are not reported (not in 309); the
deductible share of reverse-charge tax is included in 307.
([VSRALVKV v1.10](https://www.vero.fi/contentassets/ef5905e0f5b74bcba89aa9ba9c34015d/verohallinto_tietuekuvaus_vsralvkv_290824.pdf), [form 4001 (2026)](https://www.vero.fi/contentassets/48f889722c1e43f1a4a0589f817e9d95/4001v25-2_ws.pdf),
[Vero — ilmoitus- ja maksuohjeet](https://www.vero.fi/yritykset-ja-yhteisot/verot-ja-maksut/arvonlisaverotus/ilmoitus-ja-maksuohjeet/), [Vero — when to file and pay](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/))

### Reverse charge — the #1 startup trap

Purchases of services from suppliers abroad without a Finnish VAT number (AWS, Google,
OpenAI, GitHub, Adobe, Stripe fees in some cases, foreign SaaS) arrive with **no VAT charged**.
The Finnish VAT-registered buyer must self-assess: report the purchase as both output and
input VAT at 25.5 % on the VAT return (nets to zero when fully deductible). Missing it is the
most common error for digital businesses.
([Tilitoimisto N.M guide](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide),
[Karma — VAT deadlines](https://karmaaccounts.fi/articles/vat-return-deadlines-finland))

Invoice for an EU business customer: 0 % with reverse charge, the customer's VAT number
required on the invoice (VIES-validated). For non-EU customers: generally outside the scope
of Finnish VAT (export of services).

### Invoice content (VAT Act)

Date; sequential unique invoice number; supplier name, address and **business ID / VAT number**;
customer name, address and VAT number where applicable; date of supply if different; description
and quantity; unit price; taxable amount; VAT rate and VAT amount (broken out per rate);
total. Keep the numbering gap-free — the software issues numbers server-side.
([vatcalc — invoice content](https://www.vatcalc.com/finland/finland-vat-guide/))

### Cash accounting scheme

Businesses with turnover ≤ 500 000 € can elect **cash-basis VAT** (VAT triggered by payment);
not available for intra-EU supplies or import/export. Off by default in our software.
([vatcalc](https://www.vatcalc.com/finland/finland-vat-guide/))

## Corporate income tax (yhteisövero)

- Rate **20 %** on taxable profit through tax year 2026, **18 %** from 2027 (see below; [Karma — FAS](https://karmaaccounts.fi/articles/finnish-gaap-fas), [Tilitoimisto N.M](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)).
- Paid via **prepayments (ennakkovero)**; the Tax Administration does *not* impose them
  automatically — the company must request them in MyTax. Underpaid prepayments carry
  late-payment interest. ([vero.fi — new entrepreneur checklist](https://www.vero.fi/en/businesses-and-corporations/business-operations/setting-up-a-business/checklist-for-the-founder-of-a-new-business/))
- **Tax return (form 6B)** due **within 4 months** of the end of the last calendar month of the
  accounting period — 30 April for a calendar-year company. Financial statements attach.
- **Back taxes** due on the 3rd of the first month after the assessment end date.
  ([vero.fi — corporate deadlines](https://www.vero.fi/en/businesses-and-corporations/important_dates_and_deadlines_for_corporate_taxpayers/))

### Book-to-tax adjustments, losses and rate history (income tax workpaper)

- **Rate by tax year** (the calendar year in which the financial year ends): **20 %** for tax years
  2014–2026 ([TVL 124 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535)); **18 %** from tax year
  2027 ([Vero — yhteisöveroprosentti alenee](https://www.vero.fi/tietoa-verohallinnosta/uutishuone/verotuksen_muutoksia/yhteisoveroprosentti-alenee-ja-elinkeinotoiminnan-tappioiden-vahentamisaika-pitenee/)).
- **Losses** are deducted oldest first as income arises and cannot be saved ([TVL 119 §](https://finlex.fi/fi/laki/ajantasa/1992/19921535));
  10 tax years for losses up to 2025, **25 years** for corporate losses from tax year 2026 (same Vero notice).
  A change of more than half of the owners forfeits them unless Vero grants an exemption (TVL 122 §).
- **Not deductible:** fines, sanction fees and other penalty-type payments ([EVL 16 § 5 kohta](https://finlex.fi/fi/laki/ajantasa/1968/19680360));
  tax surcharges and late-payment interest on taxes ([Act 1556/1995](https://finlex.fi/fi/laki/ajantasa/1995/19951556)).
  Private parking control fees and contractual penalties are not public sanctions.
- **Representation:** 50 % deductible ([EVL 8 § 1 mom. 8 kohta](https://finlex.fi/fi/laki/ajantasa/1968/19680360)).
- **Interest limitation** above €500,000 net interest and its carry-forward ([EVL 18 a §](https://finlex.fi/fi/laki/ajantasa/1968/19680360)).
- **Dividends received** are generally tax-exempt with exceptions ([EVL 6 a §](https://finlex.fi/fi/laki/ajantasa/1968/19680360)).

## Employer obligations (relevant when the company starts paying salaries)

- **TyEL** (earnings-related pension) in 2026: average **24.40 %** of pay — employee **7.30 %**,
  employer average **17.10 %**; small contract employer basic rate **24.85 %** (+ admin charge,
  − client bonus); temporary employer **25.85 %**. Insure from the first wage: minimum pay
  71.72 €/month in 2026, ages 17–69.
  ([Karma — TyEL 2026](https://karmaaccounts.fi/articles/tyel-pension-contribution-finland-2026),
  [Elo — social insurance contributions 2026 (PDF)](https://www.elo.fi/-/media/files/vakuuttaminen-esitteet/social_insurance_contributions_2026.pdf))
- **YEL** (self-employed pension) is the founder's own insurance when owning **> 30 %** of the
  shares alone (or > 50 % with family) and working in a leading role (managing director,
  board member). Below that threshold a shareholder working for the company is an **employee**
  under TyEL. ([Karma — TyEL 2026](https://karmaaccounts.fi/articles/tyel-pension-contribution-finland-2026))
- **Withholding (ennakonpidätys)** on wages, reported to the **Incomes Register (Tulorekisteri)**
  within **5 days** of the payday; employer contributions paid monthly on the 12th.
- Employer's total cost is roughly **20 % on top of gross salary** before pension company
  charges. ([Karma — employer costs](https://karmaaccounts.fi/articles/first-employee-payroll-costs-finland))

## The compliance calendar (calendar-year Oy)

| When | What | Penalty if late |
|---|---| --- |
| 12th of 2nd month after each VAT period | VAT return + payment (monthly) | €3/day up to €135 (1–45 days late), then €135 + 2 % of tax due |
| Within 5 days of payday | Incomes Register report for wages | separate sanction |
| 12th of month | Employer contributions (withholding + social) | late-payment interest |
| 4 months after year end (30 Apr) | Financial statements approved; corporate tax return 6B (+ statements) | late-filing penalty; assessment by estimate with 25 % increase |
| 8 months after year end (31 Aug) | Financial statements to PRH Trade Register | PRH late fee; deregistration risk if ignored |
| Ongoing | EU sales list by the 20th for EU B2B goods/services | penalty |

Sources: [Vero — late penalty charges](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/),
[Vero — corporate deadlines](https://www.vero.fi/en/businesses-and-corporations/important_dates_and_deadlines_for_corporate_taxpayers/),
[PRH](https://www.prh.fi/en/companiesandorganisations/financial_statements/limited_liability_companies_co-operatives_and_other_companies/digital.html),
[Karma — VAT deadlines](https://karmaaccounts.fi/articles/vat-return-deadlines-finland).

**Late-payment interest** (viivästyskorko) is the reference rate + 7 percentage points, checked
twice a year (Bank of Finland publishes it; 1.7–31.12.2026 rate is on
[korkotutka.fi](https://korkotutka.fi/viivastyskorko/)). VAT late-filing penalty details:
[vero.fi](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/self-assessed-taxes/late-penalty-charges/).
