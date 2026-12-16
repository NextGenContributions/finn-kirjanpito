# Finnish Invoicing Rules (VAT Act)

A Finnish sales invoice is both a payment request and an accounting voucher. Under the Value Added Tax Act (*arvonlisäverolaki* 1501/1993) and the Accounting Act, every finalised invoice must contain mandatory statutory fields and follow an unbroken, gap-free numbering sequence.

## Mandatory fields on a Finnish invoice

1. **Date of issue** and **date of supply**. The **Tax point (VAT date)** decides the VAT period and rate; it is printed as the supply date when none is given.
2. **Sequential, unique invoice number** with no gaps.
3. **Supplier details**: Company name, address, **Business ID (Y-tunnus)**, and **VAT number (`FI` + the Y-tunnus digits, e.g. `FI12345671`)** if VAT-registered.
4. **Customer details**: Name and address (address optional only on a simplified invoice up to EUR 400), plus another member state's valid **EU VAT ID** (`DE123456789`) for intra-EU supplies.
5. **Line items**: Clear description of goods or services, quantity, and unit price excluding VAT.
6. **Taxable net amount and VAT breakdown**: Net amount, VAT rate (`25.5 %`, `13.5 %`, `10 %`, or `0 %`), and euro amount of VAT shown separately per rate.
7. **Total payable amount** and payment details (IBAN, due date).
8. **Mandatory VAT notes when charging 0 %**:
   - **EU B2B services**: *"Käännetty verovelvollisuus / Reverse charge (ALV 44 §, Dir 2006/112/EC Art. 196)"*.
   - **Not VAT-registered**: *"Myyjä ei ole ALV-rekisterissä / Supplier is not VAT-registered (ALV 3 §)"*.
   - **EU goods, exports and exempt sales** get their own legend; exempt lines must name the exemption grounds. The app prints the legend for each VAT code used.

## Why numbering must be gap-free

Deleting an issued invoice leaves a hole in the sequence, which looks like suppressed revenue in an audit. To prevent accidental gaps, **draft** invoices have no invoice number and can be edited or discarded freely. Only when you click **Issue & post to ledger** does the server assign the next `YYYY-NNNN` number and create the immutable ledger entry (`Dr 1700 / Cr 4000 / Cr 2960`).

## What happens when you issue

Issuing checks the fields above for the scenario. If any is missing or malformed, the page lists the fields to fix; nothing is posted and no number is used.

The app then **freezes the issued facts** and stores the rendered invoice with its SHA-256 hash. Printing uses this frozen copy, so later company or customer edits never change it.

**Issued is not delivered.** Record each delivery on the invoice page; until then it shows *Not delivered*.

## Correcting an issued invoice

Never delete or overwrite an issued invoice. For a return, discount or cancellation, issue a **credit note** (*hyvityslasku*): a separate `YYYY-CNNNN` document referring to the original, with a reason and negative amounts.

- Credit everything that remains or only some lines (a quantity or an amount per line); never more than remains, and duplicate submissions are refused.
- Each credited line keeps the original line's VAT rate and treatment.
- The original becomes *Partially credited* or *Credited*; its issued copy never changes. Paid invoices cannot be credited.

A **commercial credit** is reported in the VAT period of its own date. If the original's period is already filed, date the credit note in an open period; the filed return stays untouched. If the original was **wrong**, choose *Correction of an erroneous invoice*: it belongs to the original period, and once that period is filed the app points you to a **replacement VAT return** instead.

## Sources

- [Value Added Tax Act 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Accounting Act 1336/1997 (Finlex, English)](https://www.finlex.fi/en/legislation/1997/1336)
- [vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/)
