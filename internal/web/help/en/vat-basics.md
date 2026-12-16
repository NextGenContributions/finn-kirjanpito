# VAT Basics (Arvonlisävero, ALV)

VAT (**ALV**) is charged on taxable sales, and VAT on eligible purchases is deducted. The difference is paid to the Finnish Tax Administration (Vero) or refunded.

## Finnish VAT rates

- **25.5 % (standard)**: services, consulting, software/SaaS and most goods.
- **13.5 % (from 1 Jan 2026)**: food, restaurants, books, medicines, passenger transport, accommodation, event admissions.
- **10 %**: subscribed newspapers, periodicals and certain specific services.
- **0 %**: non-EU exports, intra-EU goods and **EU B2B reverse-charge** services.

The **tax point (VAT date)** decides the rate: 24 % until 31 Aug 2024, then 25.5 %; 14 % until 31 Dec 2025, then 13.5 %. Every line is checked against its tax point, and credit notes keep the original rate.

Construction or scrap reverse charge, imports, margin schemes, cash-basis VAT, advance invoices and travel-agency sales are **not supported** — use an accountant. Classify manual journal lines on VAT accounts (1918/2960) before confirming a return.

## Registration threshold (€20,000)

Registration is **compulsory** once calendar-year turnover exceeds **€20,000**. The small-business relief (*alarajahuojennus*) ended on **1 January 2025**. Voluntary registration lets B2B startups deduct input VAT. Unregistered companies charge no VAT and deduct none.

Enter the **bookkeeping start** separately from VAT registration. If an existing company registers on 15 August, earlier 6B and PRH reminders remain and Q3 starts on 15 August (or a later bookkeeping start). If registration ends, keep it checked and enter the last liable day. Both dates are inclusive; outside them sales show 0 % with a reason and purchases give no deduction. Turnover warnings use calendar-year sales.

## Reporting periods and due dates

Returns are **monthly** by default; based on calendar-year turnover you can apply in MyTax (OmaVero) for a longer cycle:

- **Monthly**: the **12th of the second month** after the period (October VAT on 12 December).
- **Quarterly** (turnover **≤ €100,000**): due 12 May, 12 August, 12 November, and 12 February.
- **Annual** (turnover **≤ €30,000**): the **last day of February** of the next year.

Return and payment share the due date (the next business day after a weekend or holiday). Quiet periods still need a **nil return** (*ei toimintaa*) on time.

## What the return fields mean

The VAT page shows MyTax fields by number; enter only the numbered lines.

- **301–303**: VAT on domestic sales by rate (25.5 %, 13.5 %, 10 %; earlier 24 % and 14 %) and self-assessed VAT on non-EU services bought.
- **305 / 306**: self-assessed VAT on EU goods / services purchases; **313 / 314** are their net values.
- **307**: deductible VAT. Non-deductible VAT (such as entertainment) stays in the cost.
- **308**: total tax (301–306) minus 307; a negative figure is a refund.
- **309**: zero-rated sales such as exports. Exempt sales are not reported.
- **311 / 312**: VAT-free goods / services sold to EU businesses; also report them on the EU sales list.
- **056**: nil return ("no activities").

Import, construction and scrap fields (304, 310, 318–320) stay empty.

A credit note is a negative line in the period of its own tax date. Before confirming, the app reconciles the return with the VAT accounts and lists each difference. Fix them, file in MyTax, then **confirm** to store an unchangeable copy and lock the period.

## Sources

- [Value Added Tax Act 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Vero — How to register for VAT](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/how-to-register-for-vat/)
- [Vero — When to file and pay VAT](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/)
- [Vero — VAT relief scheme ended 1 Jan 2025](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/vat-relief-scheme/)
- [Vero — VAT return record description VSRALVKV v1.10 (field numbers)](https://www.vero.fi/contentassets/ef5905e0f5b74bcba89aa9ba9c34015d/verohallinto_tietuekuvaus_vsralvkv_290824.pdf)
- [Karma Accounts — VAT return deadlines](https://karmaaccounts.fi/articles/vat-return-deadlines-finland)
