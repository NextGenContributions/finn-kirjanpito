package ledger

import (
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

// ExplainEntry produces a bilingual plain-language explanation of a journal entry and its postings
// so non-accountant founders understand what each debit and credit leg records.
func ExplainEntry(entry Entry, postings []PostingDetail, lang string) string {
	var debits, credits []string
	for _, p := range postings {
		label := fmt.Sprintf("%s %s (%s)", p.AccountCode, p.AccountName(lang), money.FormatEUR(p.DebitCents+p.CreditCents, lang))
		if p.DebitCents > 0 {
			debits = append(debits, label)
		} else {
			credits = append(credits, label)
		}
	}

	debitsStr := strings.Join(debits, ", ")
	creditsStr := strings.Join(credits, ", ")

	if lang == "fi" {
		purpose := explainPurposeFI(entry.SourceType)
		return fmt.Sprintf("Debet: %s; Kredit: %s — %s", debitsStr, creditsStr, purpose)
	}
	purpose := explainPurposeEN(entry.SourceType)
	return fmt.Sprintf("Debit %s; credit %s — %s", debitsStr, creditsStr, purpose)
}

func explainPurposeEN(sourceType string) string {
	switch sourceType {
	case "sales_invoice":
		return "records a finalised sales invoice as trade receivable, sales revenue, and VAT payable (if applicable)."
	case "sales_payment":
		return "records customer payment arriving in the bank account and clears the trade receivable."
	case "purchase_invoice":
		return "records a supplier purchase/expense, any deductible or reverse-charge VAT, and the amount owed to the supplier."
	case "purchase_payment":
		return "records paying a supplier invoice from the bank account and clears the trade payable."
	case "payment_allocation":
		return "applies a bank or manual payment to one or more open invoices (receivable 1700 or payable 2800), with any fee, interest, rounding, exchange difference or write-off on its chosen account."
	case "bank_entry":
		return "records a bank statement transaction directly against an expense, equity/owner, liability, or income account."
	case "depreciation":
		return "records planned straight-line depreciation for a fixed asset for the financial year."
	case "year_closing":
		return "transfers prior-year profit/loss (2090) to retained earnings (2080) and closes current-year income and expense accounts into 2090."
	case "reversal":
		return "reverses an earlier entry by swapping debits and credits while preserving the immutable audit trail."
	default:
		return "manual double-entry bookkeeping entry."
	}
}

func explainPurposeFI(sourceType string) string {
	switch sourceType {
	case "sales_invoice":
		return "kirjaa vahvistetun myyntilaskun myyntisaamiseksi, myyntituloksi ja maksettavaksi arvonlisäveroksi."
	case "sales_payment":
		return "kirjaa asiakkaan suorituksen pankkitilille ja kuittaa myyntisaamisen."
	case "purchase_invoice":
		return "kirjaa ostolaskun kuluksi, mahdollisen vähennettävän tai käännetyn ALV:n sekä ostovelan."
	case "purchase_payment":
		return "kirjaa ostolaskun maksun pankkitililtä ja kuittaa ostovelan."
	case "payment_allocation":
		return "kohdistaa pankki- tai käsin kirjatun suorituksen yhdelle tai useammalle avoimelle laskulle (myyntisaamiset 1700 tai ostovelat 2800) ja kirjaa mahdollisen kulun, koron, pyöristyksen, kurssieron tai luottotappion valitulle tilille."
	case "bank_entry":
		return "kirjaa tiliotetapahtuman suoraan valitulle kulu-, oman pääoman, velka- tai tulotilille."
	case "depreciation":
		return "kirjaa käyttöomaisuuden tilikauden suunnitelman mukaisen poiston."
	case "year_closing":
		return "siirtää edellisen tilikauden tuloksen (2090) voittovaroihin (2080) ja päättää tilikauden tulo- ja kulutilit tilille 2090."
	case "reversal":
		return "peruuttaa aiemman tositteen käänteiskirjauksella säilyttäen muuttumattoman kirjausketjun."
	default:
		return "käsin tehty kahdenkertaisen kirjanpidon kirjaus."
	}
}
