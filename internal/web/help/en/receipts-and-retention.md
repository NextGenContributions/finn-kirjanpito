# Receipts, Vouchers, and Retention Rules

In Finnish bookkeeping, every single ledger entry must be backed by a verifiable **voucher** (*tosite*). Under the Accounting Act (**KPL 2:5**), a bookkeeping deduction without a valid receipt or invoice can be disallowed in a tax audit, and you may lose both the corporate tax deduction and the input VAT credit.

## What counts as a valid voucher

A voucher must clearly show:

- **Date** of the transaction or invoice
- **Sequential voucher number** linking it to the journal entry
- **Description** of what was bought or sold (goods or services)
- **Euro amount** and VAT breakdown (rate and euro amount of VAT)
- **Counterparty** (supplier or customer name, and Business ID / VAT number on invoices)

Bank statement lines alone are usually **not** enough for purchases because they do not show what was bought or how much VAT was charged. Always attach the original PDF invoice or a clear photo of the paper receipt.

## Entering a receipt

Choose **Including VAT** when copying amounts from a receipt: the app splits net and VAT per line, rounding to the cent, and stores the split. Type the receipt total and VAT to have mismatches refused. Set a lower deductible share for mixed-use or non-deductible costs; the non-deductible VAT is added to the expense, never dropped.

If the supplier charged Finnish VAT, choose **Domestic** and enter the actual rate even if you cannot deduct it. For a VAT-exempt purchase, enter 0 % and select the exemption grounds on the invoice or line. Use **Outside the scope** only when the purchase is outside Finnish VAT, not simply because the VAT is non-deductible.

## Paper receipts can be digitised

Under Finnish accounting law, you may photograph or scan paper receipts and store them digitally (PDF, JPG, or PNG), provided the digital image is complete, legible, and preserved safely for the entire statutory retention period. Thermal paper receipts fade quickly, so photographing them immediately is good practice.

## Statutory retention periods (KPL 2:10)

The Accounting Act defines two retention windows, both tracked automatically on the **Retention** page in Settings:

- **6 years for vouchers (*tositteet*)**: Receipts, sales and purchase invoices, bank statements, and transaction correspondence must be kept for at least **6 years from the end of the calendar year in which the financial year ended**. For a 2026 calendar financial year, vouchers may be deleted only after **31 December 2032** (`2026 + 6`).
- **10 years for financial statements and ledgers**: The adopted financial statements (*tilinpäätös*), general journal, general ledger, chart of accounts, and list of ledgers must be kept for at least **10 years from the end of the financial year**. For a 2026 financial year, statements must be kept until after **31 December 2036** (`2026 + 10`).

The board of directors is responsible for preserving the archive safely — keep regular off-site backups of your database and uploaded files.

## Sources

- [Accounting Act 1336/1997, Chapter 2 § 5 and § 10 (Finlex, Finnish)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Accounting Act 1336/1997 (Finlex, English)](https://www.finlex.fi/en/legislation/1997/1336)
- [Finrepo — How long accounting records should be retained](https://finrepo.fi/en/accounting-11-how-long-accounting-records-should-be-retained-for)
- [Tilitoimisto N.M — Bookkeeping in Finland 2026](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)
