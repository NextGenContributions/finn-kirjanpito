# Opening Balances (Tilinavaus)

When a company moves its books here from another system, or starts at a new financial year, its balances are brought over once: the **opening** (*tilinavaus*). Open **Accounts → Opening balances**.

## Step by step

1. **Cutover date.** The first day this app covers, usually the first day of a financial year (e.g. `2026-01-01`). Balances are as at the previous day.
2. **Source.** Say where the figures come from (e.g. *"balance sheet 31.12.2025"*) and keep that document as the voucher.
3. **Account balances.** Type each balance-sheet account as a positive number in its normal direction: assets as debit, liabilities and equity as credit. Use a minus sign only for a contra balance. Typical lines:
   - bank `1910`, trade receivables `1700`, fixed assets `1230`/`1250`;
   - trade payables `2800`, loans, **VAT carry**: unpaid VAT payable (`2960`) or VAT receivable from an earlier period;
   - share capital `2010`, retained earnings `2080`, prior-year result `2090`.
4. **Open items.** List every unpaid customer and supplier invoice: paste CSV or upload a file (columns shown under each box). Their totals **must equal** accounts `1700` and `2800`.
5. **Fixed assets.** List cost, accumulated depreciation and useful life so depreciation continues. Net book value must equal the asset account.
6. **Preview.** Save the draft. The preview shows the totals, ties and entry. Posting is refused while any error remains; each names the mismatch.
7. **Post.** One balanced entry dated the cutover is booked (source *opening*).

## What the opening does and does not do

- **Payments of opening invoices** clear the receivable or payable only (bank ↔ `1700`/`2800`). They create **no new revenue, purchases or VAT**: the sale or purchase was taxed in the previous system.
- Opening invoices are **not counted** in VAT returns, the VAT registration threshold (turnover), EU sales lists or missing-receipt checks.
- **VAT carry** lines are an earlier period's balance, settled as VAT payments; never new VAT in a return.
- The balance sheet and trial balance include the opening from the cutover. It also gives the first statements' **prior-year comparatives**: enter the prior-year income statement in the *Prior year* column. At a first-day cutover the opening balances are the prior balance sheet.
- Posting the same opening again changes nothing.

## Mid-year cutover

If the cutover is inside a financial year, also enter the **year-to-date income and expense** balances. Then assets = liabilities + equity + the year-to-date result.

For comparatives, also enter the **prior year-end balance sheet** (from the signed statements, result in `2090`) in the *Prior year* column of the balance-sheet accounts. It must tie; without it the comparatives must be attested at year end.

## Correcting the opening

The opening entry cannot be reversed from the journal:

- **Before posting**, change the draft and preview again as often as needed.
- **After posting**, choose *Correct the opening balances*, change the draft and post it with a **reason**. The old entry is reversed and its open items voided. Paid items or depreciated assets must be undone first.
- **After a lock** (filed VAT return, sealed year or manual lock) the replacement is refused until an admin reopens the period through its controlled workflow.

## Trial balance only (not recommended)

If the open invoices cannot be listed, open `1700`/`2800` as bare balances with a **"not itemised" attestation**. The app warns loudly, here and at year end: payments cannot be matched to invoices.

## New or dormant company

A company with nothing to bring over records **"No opening balances"** with a short attestation.

## Sources

- [Accounting Act 1336/1997 (Finlex)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Vero — VAT returns and payments](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/)
