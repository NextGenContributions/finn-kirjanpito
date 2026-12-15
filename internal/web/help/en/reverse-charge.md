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

In this software, selecting **Foreign service — reverse charge** or **EU B2B reverse charge purchase** automatically creates all four ledger lines and populates both MyTax boxes. If your company is **not** VAT-registered, consult Vero's rules on foreign service purchases — normally non-registered businesses cannot deduct VAT and may still face VAT obligations on certain cross-border service purchases, so verify before ordering.

## EU B2B sales invoices (0 % reverse charge)

When your VAT-registered Oy sells B2B services to a VAT-registered business in another EU member state:

- Charge **0 % VAT** and include the mandatory reverse-charge text on the invoice (*Käännetty verovelvollisuus / Reverse charge, Art. 196*).
- Record **both** your VAT ID and the customer's valid **EU VAT number** (check it in VIES).
- Submit an **EU Sales List** (*yhteenvetoilmoitus*) in MyTax by the **20th of the following month** for every month in which you had EU B2B sales.

## Sources

- [Value Added Tax Act 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Vero — When to file and pay VAT](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/when-to-file-and-pay/)
- [Tilitoimisto N.M — Bookkeeping in Finland 2026](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)
- [vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/)
