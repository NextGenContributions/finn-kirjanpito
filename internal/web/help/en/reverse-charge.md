# Reverse Charge (Käännetty verovelvollisuus)

Foreign software and cloud invoices are the **number-one VAT mistake** for Finnish digital startups. When your Finnish company buys services from abroad — such as AWS, GitHub, Google Workspace, OpenAI, Adobe, or foreign contractors — the supplier typically bills **0 % VAT** with a note like *"Reverse charge"*. That does **not** mean the purchase is ignored on your VAT return.

## How reverse-charge purchases work

Under the EU B2B place-of-supply rules (and Finnish VAT Act rules for services purchased from outside Finland), the buyer is responsible for calculating and reporting Finnish VAT on the purchase. In practice, your VAT-registered Oy **self-assesses** 25.5 % VAT and reports it in **two places** on the same VAT return:

1. **Output VAT**: Tax on services purchased from abroad / EU (added to VAT payable).
2. **Deductible input VAT**: The same amount added to deductible VAT (if the purchase is for VAT-taxable business activity).

Because both sides are equal when your business is 100 % VAT-taxable, the net cash effect is **€0.00**, and the supplier still receives only the net invoice amount.

```text
Example: €100.00 GitHub / AWS bill (reverse charge, 25.5 % = €25.50)
Debit   6100 Software & cloud services     100.00 €
Debit   1918 VAT receivable (Alv-saaminen)  25.50 €
Credit  2800 Trade payables (Ostovelat)    100.00 €
Credit  2960 VAT payable (Alv-velka)        25.50 €
```

Choose **EU acquisition of goods**, **EU purchase of services** or **Services from outside the EU**. Enter the Finnish rate at the tax point and the deductible share. The rest of the tax is added to the expense.

On the VAT return, EU goods put the tax in field **305** and the net value in **313**; EU services use **306** and **314**. The tax on services from outside the EU is added to **301–303** by rate, and its net value is not reported. The deductible part goes to **307**.

If you are not VAT-registered or the tax point is outside your VAT liability period, the app refuses reverse-charge purchases. Ask an accountant about your obligations. Do not switch to an exempt or out-of-scope purchase to bypass the warning.

## EU B2B sales invoices (0 % reverse charge)

When your VAT-registered Oy sells B2B services to a VAT-registered business in another EU member state:

- Charge **0 % VAT** and include the mandatory reverse-charge text on the invoice (*Käännetty verovelvollisuus / Reverse charge, Art. 196*).
- Record **both** your VAT ID and the customer's valid **EU VAT number** (check it in VIES).
- The net sale is reported in field **311** (goods) or **312** (services) of the VAT return.
- Submit an **EU Sales List** (*yhteenvetoilmoitus*) in MyTax by the **20th of the following month** for every month in which you had EU B2B sales.

## Sources

- [Value Added Tax Act 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Vero — When to file and pay VAT](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/)
- [Vero — Filling in the VAT return](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/)
- [Tilitoimisto N.M — Bookkeeping in Finland 2026](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)
- [vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/)
