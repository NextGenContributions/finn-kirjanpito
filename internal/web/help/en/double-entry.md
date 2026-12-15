# Double-Entry Bookkeeping in Plain Words

In Finland, every limited company (**Oy**) must use **double-entry bookkeeping** (*kahdenkertainen kirjanpito*). Even if the name sounds technical, the idea is simple: every transaction records **where value came from** and **where value went**. Because both sides are recorded for the same euro amount, the ledger always stays in balance.

## Debit and credit without mystery

Each account has a **debit** (*debet*) side and a **credit** (*kredit*) side. Instead of guessing what "debit" or "credit" means emotionally, look at how each account group behaves:

- **Assets** (`1xxx`, such as `1910` Bank or `1700` Trade receivables): **debit increases** the balance, **credit decreases** it.
- **Expenses** (`5xxx–9xxx`, such as `6100` Software): **debit increases** expenses.
- **Liabilities** (`28xx–29xx`, such as `2800` Trade payables or `2960` VAT payable): **credit increases** what you owe, **debit decreases** it.
- **Equity** (`20xx`, such as `2010` Share capital): **credit increases** equity.
- **Income** (`4xxx`, such as `4000` Sales): **credit increases** revenue.

In every journal entry, the sum of all debits must equal the sum of all credits.

## Everyday examples

When you finalise a domestic sales invoice for €100.00 net plus 25.5 % VAT (€25.50):

```text
Debit   1700 Trade receivables (Myyntisaamiset)   125.50 €
Credit  4000 Sales revenue (Myyntitulot)          100.00 €
Credit  2960 VAT payable (Alv-velka)               25.50 €
```

When the customer pays €125.50 into your bank account:

```text
Debit   1910 Bank account (Pankkitili)            125.50 €
Credit  1700 Trade receivables (Myyntisaamiset)   125.50 €
```

Notice that `1700` increases when the invoice is issued and returns to zero when paid.

## Why posted entries cannot be edited

Under **KPL 2:5**, bookkeeping entries must form a verifiable audit trail and may not be silently deleted or overwritten. If you make a mistake in a posted entry, you leave the original entry intact and post a **reversing entry** (*oikaisutosite*) that swaps debit and credit, followed by the corrected entry. This software enforces immutability automatically and tracks every reversal in the journal and audit log.

## Sources

- [Accounting Act 1336/1997, Chapter 2 (Finlex, Finnish)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Accounting Act 1336/1997 (Finlex, English)](https://www.finlex.fi/en/legislation/1997/1336)
- [Karma Accounts — Finnish GAAP (FAS)](https://karmaaccounts.fi/articles/finnish-gaap-fas)
- [Tilitoimisto N.M — Bookkeeping in Finland 2026](https://tilitoimistonm.fi/en/blogi/bookkeeping-finland-guide)
