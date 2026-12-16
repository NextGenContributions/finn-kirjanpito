# Finnish Invoicing Rules (VAT Act)

A Finnish sales invoice is both a payment request and an accounting voucher. Under the Value Added Tax Act (*arvonlisäverolaki* 1501/1993) and the Accounting Act, every finalised invoice must contain mandatory statutory fields and follow an unbroken, gap-free numbering sequence.

## Mandatory fields on a Finnish invoice

1. **Date of issue** and **date of supply** (if different from the issue date). Enter the supply date as the **Tax point (VAT date)**; it decides the VAT period and rate.
2. **Sequential, unique invoice number** with no gaps.
3. **Supplier details**: Company name, address, **Business ID (Y-tunnus)**, and **VAT number (`FI12345678`)** if VAT-registered.
4. **Customer details**: Customer name, address, and the customer's **EU VAT number** whenever selling zero-rated EU B2B reverse-charge services.
5. **Line items**: Clear description of goods or services, quantity, and unit price excluding VAT.
6. **Taxable net amount and VAT breakdown**: Net amount, VAT rate (`25.5 %`, `13.5 %`, `10 %`, or `0 %`), and euro amount of VAT shown separately per rate.
7. **Total payable amount** and payment details (IBAN, due date).
8. **Mandatory VAT notes when charging 0 %**:
   - **EU B2B services**: *"Käännetty verovelvollisuus / Reverse charge (ALV 44 §, Dir 2006/112/EC Art. 196)"*.
   - **Not VAT-registered**: *"Myyjä ei ole ALV-rekisterissä / Supplier is not VAT-registered (ALV 3 §)"*.
   - **EU goods, exports and exempt sales** get their own legend; exempt lines must name the exemption grounds. The app prints the legend for each VAT code used.

## Why numbering must be gap-free

Deleting an issued invoice leaves a hole in the sequence, which looks like suppressed revenue in an audit. To prevent accidental gaps, **draft** invoices in this software have no invoice number and can be edited or discarded freely. Only when you click **Finalise & post to ledger** does the server assign the next `YYYY-NNNN` number and create the immutable ledger entry (`Dr 1700 / Cr 4000 / Cr 2960`).

## Correcting an issued invoice

Never delete or overwrite a finalised invoice. If a customer was billed the wrong amount or the deal is cancelled, issue a **credit note** (*hyvityslasku*) using the **Credit** button on the invoice page. That assigns a new sequence reference and posts a linked reversing journal entry while keeping the original invoice intact for the 6-year archive.

## Sources

- [Value Added Tax Act 1501/1993 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1993/19931501)
- [Accounting Act 1336/1997 (Finlex, English)](https://www.finlex.fi/en/legislation/1997/1336)
- [vatcalc — Finland VAT guide 2026](https://www.vatcalc.com/finland/finland-vat-guide/)
