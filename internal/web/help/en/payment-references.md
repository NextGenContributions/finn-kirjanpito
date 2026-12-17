# Payment references, terms and interest

The payment reference lets you identify the invoice on an imported bank statement. Customers should quote **one** reference: the domestic reference or its international RF equivalent. Leave the field blank for automatic assignment on issue, or enter an unused Finnish or RF reference with valid check digits. A matching bank reference identifies the invoice, but you still confirm the match; the incoming payment must equal the open balance.

## What goes on the invoice

Set the reference base, default payment term (initially 14 calendar days), bank details and any e-invoice address/operator in **Settings**. A draft can override the number of days or set an explicit due date. The due date, terms, reference and payment details are frozen when you issue. Earlier issued copies are not updated. A credit note has a separate reference and is not a request for payment.

For a Finnish IBAN, eligible invoices include a **54-digit virtual barcode** that can be copied into a compatible banking app: [Finance Finland Bank Bar Code Guide](https://www.finanssiala.fi/wp-content/uploads/2021/03/Bank_bar_code_guide.pdf), version 4 (domestic) or 5 (numeric RF). It is not a graphic barcode. It is omitted for foreign IBANs, RF references with letters, amounts above €999,999.99 and credit notes. See Finance Finland's [domestic](https://www.finanssiala.fi/wp-content/uploads/2021/03/Forming_a_Finnish_reference_number.pdf) and [RF](https://www.finanssiala.fi/wp-content/uploads/2024/04/structure-of-the-rf-creditor-reference-iso-11649.pdf) reference guides.

## When interest starts

An unpaid invoice is overdue from the day after the due date. The default interest basis is the published reference rate plus **7 percentage points** ([Finnish Interest Act 633/1982](https://finlex.fi/fi/lainsaadanto/1982/633), §§4, 5 and 12); select **+8** for qualifying commercial contracts (§4a). Where known, the invoice also shows the rate **on the invoice date**, using the [Bank of Finland's rate history](https://www.suomenpankki.fi/en/statistics/data-and-charts/mfi-balance-sheet/tables/rati-taulukot-en/viitekorko_en/) for 2023–2026. Outside that history it shows only the formula. The applicable rate can change; the app does not calculate or post interest charges.

## Paying VAT

VAT uses different details: copy the beneficiary, account and taxpayer reference from [MyTax](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/how-to-find-the-information-needed-for-paying-vat-in-mytax/) into the VAT payment section of Settings and record the source and date checked. The app does not look them up or initiate payment. Verify the values in MyTax before paying; instructions are hidden for refunds and when the details are unknown.
