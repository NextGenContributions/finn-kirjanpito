# Importing a Supplier Invoice

**Purchases → Import invoice (PDF)** saves typing: the app reads a supplier's PDF invoice and suggests the values for a purchase. You stay in charge. Nothing is booked until you have checked every value, verified the original and posted the purchase yourself.

## What the app reads

Most invoices sent by e-mail are PDFs with a **text layer**: the words are stored as text, so you can select and copy them. By default the app reads that text on this server with fixed rules and sends nothing anywhere.

If an administrator has enabled **Settings → Assistant → Use this provider for document processing**, the uploaded PDF is also sent to that configured provider, which proposes the same fields (every value marked low-confidence for your review). With that option on, scanned or image-only invoices can be read too, if the chosen model supports PDF input. Turn the option off to keep all documents on the server.

It looks for:

- supplier name and business ID (*Y-tunnus*)
- invoice number, invoice date and due date
- currency, total excluding VAT, VAT amount, total to pay and VAT rate
- the supplier's IBAN and the payment reference (*viitenumero*)

Each suggestion shows the line of the invoice it came from, where it is (page and line) and a confidence percentage.

## Scanned and photographed invoices

A scan or photo is only a picture of text. The app does **not** do text recognition (OCR), so it tells you that there is no text layer and suggests nothing. Type the values from the original yourself. The same applies to password-protected or damaged PDFs.

## Reviewing the suggestions

1. Open the original from the review page and compare each value with it.
2. **Highlighted rows** have low confidence. Correct the value, or tick that you checked it.
3. Supplier, invoice date, total to pay and currency are required.
4. If the total excluding VAT plus VAT is not the total to pay, the app warns you. It never changes the figures to make them agree: read them again from the invoice.
5. Purchases are booked in euro. Convert a foreign-currency invoice and set the currency to EUR.

Every change you make is stored with the purchase: the value read from the PDF, the value you chose, who changed it and when. Values filled in through the in-app assistant are labelled **AI-assisted**, and the assistant cannot post anything without your approval.

## Duplicates

Paying the same invoice twice is a common mistake. If a purchase or another import has the same supplier and invoice number, or the same supplier, date and total, the app lists it. Open it and compare. To continue you must give a reason, for example that the supplier sent a separate invoice with the same number. Uploading exactly the same file again is refused and points you to the existing draft or purchase.

## After the review

Saving the review fills the purchase draft. Choose the expense account and VAT treatment, verify the original document and post. The posted supplier, invoice number, dates and total must match your review; change them in the review if needed. The purchase page then shows where each value came from.

Keep the original invoice for the statutory period ([guide](/help/receipts-and-retention)).

## Sources

- [Accounting Act 1336/1997, Chapter 2 (Finlex, Finnish)](https://www.finlex.fi/fi/laki/ajantasa/1997/19971336)
- [Vero: VAT (Finnish Tax Administration)](https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/)
