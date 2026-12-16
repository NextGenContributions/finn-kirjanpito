package vat

import (
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// This file is the single place for the Finnish VAT return field map
// (oma-aloitteisten verojen veroilmoitus, arvonlisäveron tiedot).
//
// Field numbers are the Vero record codes ("tunnus") of the official record
// description VSRALVKV v1.10 (27.2.2026), which matches the 2026 paper form
// 4001 and the MyTax (OmaVero) return; see docs/research/02-taxes-and-deadlines.md
// "VAT return fields". Placement of each treatment follows Vero's filling
// instructions cited there. Lines with an empty Field are information for the
// user and are not reported on the return; they keep a code name only.

// BoxRuleVersion identifies this mapping. Confirmed snapshots record it, so a
// later change of the template or mapping must change this value.
const BoxRuleVersion = "FI-VSRALVKV-1.10/finn-2026-12"

// NilField is the "no activity" flag (056 Ei toimintaa). It is given instead
// of, never together with, fields 301–320.
const NilField = "056"

// BoxGroup groups lines the way the return form does.
type BoxGroup string

const (
	// GroupDomesticTax is "Vero kotimaan myynnistä verokannoittain".
	GroupDomesticTax BoxGroup = "domestic_tax"
	// GroupPurchaseTax is "Vero ostoista ja maahantuonneista".
	GroupPurchaseTax BoxGroup = "purchase_tax"
	// GroupDeductible is "Verokauden vähennettävä vero".
	GroupDeductible BoxGroup = "deductible"
	// GroupPayable is "Maksettava vero / Palautukseen oikeuttava vero".
	GroupPayable BoxGroup = "payable"
	// GroupTurnover is "Myynnit, ostot ja maahantuonnit".
	GroupTurnover BoxGroup = "turnover"
	// GroupInfo lines are not reported on the return.
	GroupInfo BoxGroup = "info"
)

// Box codes. They are stable identifiers for the web page, tools, CSV and
// snapshots; the official field number is BoxDef.Field.
const (
	BoxDomesticStandard        = "domestic_tax_standard"
	BoxDomesticMiddle          = "domestic_tax_middle"
	BoxDomesticReduced         = "domestic_tax_reduced"
	BoxImportTax               = "import_goods_tax"
	BoxEUGoodsPurchaseTax      = "eu_goods_purchase_tax"
	BoxEUServicesPurchaseTax   = "eu_services_purchase_tax"
	BoxConstructionPurchaseTax = "construction_purchase_tax"
	BoxDeductible              = "deductible_tax"
	BoxPayable                 = "tax_payable"
	BoxZeroRatedTurnover       = "zero_rated_turnover"
	BoxImports                 = "import_goods"
	BoxEUGoodsSales            = "eu_goods_sales"
	BoxEUServicesSales         = "eu_services_sales"
	BoxEUGoodsPurchases        = "eu_goods_purchases"
	BoxEUServicesPurchases     = "eu_services_purchases"
	BoxConstructionSales       = "construction_sales"
	BoxConstructionPurchases   = "construction_purchases"

	InfoExemptSales            = "info_exempt_sales"
	InfoOutOfScopeSales        = "info_out_of_scope_sales"
	InfoDomesticPurchases      = "info_domestic_purchases"
	InfoPurchasesWithoutVAT    = "info_purchases_without_vat"
	InfoNonEUServicePurchases  = "info_non_eu_service_purchases"
	InfoNonDeductibleVAT       = "info_non_deductible_vat"
	InfoLegacyUnallocated      = "info_legacy_unallocated"
	InfoLegacyUnallocatedTaxes = "info_legacy_unallocated_tax"
)

// BoxDef describes one return line.
type BoxDef struct {
	Code  string
	Field string // official Vero field number; "" = not reported
	Group BoxGroup
	// Tax lines enter the payable total 308.
	Tax bool
	// Supported is false for fields whose scenarios the app refuses at input
	// (imports, construction/scrap reverse charge); they always stay zero.
	Supported bool
	// EUSalesList lines must also be reported monthly on the EU sales list.
	EUSalesList bool
}

// LabelKey is the i18n key of the line label (official wording in Finnish).
func (b BoxDef) LabelKey() string { return "vatbox." + b.Code }

// HintKey is the i18n key of the short novice explanation.
func (b BoxDef) HintKey() string { return "vatbox." + b.Code + "_hint" }

// boxDefs is the display order. Historic lower-limit relief fields 315–317
// (only for periods up to 12/2024) are deliberately absent: the app never
// computes relief and warns for such periods instead.
var boxDefs = []BoxDef{
	{Code: BoxDomesticStandard, Field: "301", Group: GroupDomesticTax, Tax: true, Supported: true},
	{Code: BoxDomesticMiddle, Field: "302", Group: GroupDomesticTax, Tax: true, Supported: true},
	{Code: BoxDomesticReduced, Field: "303", Group: GroupDomesticTax, Tax: true, Supported: true},
	{Code: BoxEUGoodsPurchaseTax, Field: "305", Group: GroupPurchaseTax, Tax: true, Supported: true},
	{Code: BoxEUServicesPurchaseTax, Field: "306", Group: GroupPurchaseTax, Tax: true, Supported: true},
	{Code: BoxImportTax, Field: "304", Group: GroupPurchaseTax, Tax: true},
	{Code: BoxConstructionPurchaseTax, Field: "318", Group: GroupPurchaseTax, Tax: true},
	{Code: BoxDeductible, Field: "307", Group: GroupDeductible, Supported: true},
	{Code: BoxPayable, Field: "308", Group: GroupPayable, Supported: true},
	{Code: BoxZeroRatedTurnover, Field: "309", Group: GroupTurnover, Supported: true},
	{Code: BoxEUGoodsSales, Field: "311", Group: GroupTurnover, Supported: true, EUSalesList: true},
	{Code: BoxEUServicesSales, Field: "312", Group: GroupTurnover, Supported: true, EUSalesList: true},
	{Code: BoxEUGoodsPurchases, Field: "313", Group: GroupTurnover, Supported: true},
	{Code: BoxEUServicesPurchases, Field: "314", Group: GroupTurnover, Supported: true},
	{Code: BoxImports, Field: "310", Group: GroupTurnover},
	{Code: BoxConstructionSales, Field: "319", Group: GroupTurnover},
	{Code: BoxConstructionPurchases, Field: "320", Group: GroupTurnover},
	{Code: InfoExemptSales, Group: GroupInfo, Supported: true},
	{Code: InfoOutOfScopeSales, Group: GroupInfo, Supported: true},
	{Code: InfoDomesticPurchases, Group: GroupInfo, Supported: true},
	{Code: InfoPurchasesWithoutVAT, Group: GroupInfo, Supported: true},
	{Code: InfoNonEUServicePurchases, Group: GroupInfo, Supported: true},
	{Code: InfoNonDeductibleVAT, Group: GroupInfo, Supported: true},
	{Code: InfoLegacyUnallocated, Group: GroupInfo, Supported: true},
	// Pre-P0.3 generic reverse-charge tax cannot be placed in 301, 305 or 306.
	// It still enters 308 so the payable matches the ledger; confirmation is
	// blocked until the document is re-entered with a specific treatment.
	{Code: InfoLegacyUnallocatedTaxes, Group: GroupInfo, Tax: true, Supported: true},
}

// BoxDefs returns the return lines in display order.
func BoxDefs() []BoxDef { return append([]BoxDef(nil), boxDefs...) }

// LookupBox returns the definition of a box code.
func LookupBox(code string) (BoxDef, bool) {
	for _, b := range boxDefs {
		if b.Code == code {
			return b, true
		}
	}
	return BoxDef{}, false
}

// rateBoxes places domestic-rate tax by rate. Field 301 covers 24 % and
// 25.5 %, 302 covers 14 % and 13.5 % (VSRALVKV v1.7 and v1.9 names).
var rateBoxes = map[int]string{
	2550: BoxDomesticStandard,
	2400: BoxDomesticStandard,
	1400: BoxDomesticMiddle,
	1350: BoxDomesticMiddle,
	1000: BoxDomesticReduced,
}

// RateBox returns the domestic tax box for a rate, if any.
func RateBox(rateBP int) (string, bool) {
	b, ok := rateBoxes[rateBP]
	return b, ok
}

// amountKind selects which signed event amount a contribution uses.
type amountKind uint8

const (
	amtBase amountKind = iota + 1
	amtVAT
	amtDeductible
	// amtNonDeductible is VAT − deductible: tax charged but booked as cost.
	amtNonDeductible
)

// rateBox is a contribution target resolved through rateBoxes.
const rateBox = "@rate"

// contribution adds one event amount to a box value, or to the box's
// informational base when Base is set (the base of 301–303 is not reported).
type contribution struct {
	Box    string
	Amount amountKind
	Base   bool
}

// ledgerExpectation says where the event's tax must sit on VAT accounts.
type ledgerExpectation uint8

const (
	// expectOutput: liability-side VAT accounts carry the VAT (e.g. 2960).
	expectOutput ledgerExpectation = iota + 1
	// expectDeductible: asset-side VAT accounts carry the deductible part (e.g. 1918).
	expectDeductible
	// expectInputVAT: a manual line classified non-deductible sits on an
	// asset-side VAT account in full (warned: move it to cost).
	expectInputVAT
)

// eventRule maps a tax-event role and treatment class to return lines.
type eventRule struct {
	Role   string
	Class  string
	Into   []contribution
	Ledger ledgerExpectation
	// NeedsRate requires a known positive rate (domestic and reverse-charge facts).
	NeedsRate bool
}

// Treatment classes. Invoice line codes and manual classifications collapse
// onto these; anything else is rejected rather than guessed.
const (
	classDomestic      = "domestic"
	classNonDeductible = "non_deductible"
)

var eventRules = []eventRule{
	{Role: ledger.TaxRoleOutput, Class: classDomestic, Ledger: expectOutput, NeedsRate: true,
		Into: []contribution{{Box: rateBox, Amount: amtVAT}, {Box: rateBox, Amount: amtBase, Base: true}}},
	{Role: ledger.TaxRoleOutput, Class: string(tax.CodeZeroRatedExport), Ledger: expectOutput,
		Into: []contribution{{Box: BoxZeroRatedTurnover, Amount: amtBase}}},
	// Vero: general-rule service sales to outside the EU belong to 309.
	{Role: ledger.TaxRoleOutput, Class: string(tax.CodeNonEUServices), Ledger: expectOutput,
		Into: []contribution{{Box: BoxZeroRatedTurnover, Amount: amtBase}}},
	{Role: ledger.TaxRoleOutput, Class: string(tax.CodeEUGoods), Ledger: expectOutput,
		Into: []contribution{{Box: BoxEUGoodsSales, Amount: amtBase}}},
	{Role: ledger.TaxRoleOutput, Class: string(tax.CodeEUServices), Ledger: expectOutput,
		Into: []contribution{{Box: BoxEUServicesSales, Amount: amtBase}}},
	// Vero: exempt sales without deduction right are not part of 309.
	{Role: ledger.TaxRoleOutput, Class: string(tax.CodeExempt), Ledger: expectOutput,
		Into: []contribution{{Box: InfoExemptSales, Amount: amtBase}}},
	{Role: ledger.TaxRoleOutput, Class: string(tax.CodeOutOfScope), Ledger: expectOutput,
		Into: []contribution{{Box: InfoOutOfScopeSales, Amount: amtBase}}},
	{Role: ledger.TaxRoleOutput, Class: string(tax.CodeNotVATLiable), Ledger: expectOutput},

	{Role: ledger.TaxRoleInput, Class: classDomestic, Ledger: expectDeductible, NeedsRate: true,
		Into: []contribution{{Box: BoxDeductible, Amount: amtDeductible}, {Box: InfoNonDeductibleVAT, Amount: amtNonDeductible},
			{Box: InfoDomesticPurchases, Amount: amtBase}}},
	{Role: ledger.TaxRoleInput, Class: string(tax.CodeExempt), Ledger: expectDeductible,
		Into: []contribution{{Box: InfoPurchasesWithoutVAT, Amount: amtBase}}},
	{Role: ledger.TaxRoleInput, Class: string(tax.CodeOutOfScope), Ledger: expectDeductible,
		Into: []contribution{{Box: InfoPurchasesWithoutVAT, Amount: amtBase}}},
	{Role: ledger.TaxRoleInput, Class: string(tax.CodeNotVATLiable), Ledger: expectDeductible},
	{Role: ledger.TaxRoleInput, Class: classNonDeductible, Ledger: expectInputVAT,
		Into: []contribution{{Box: InfoNonDeductibleVAT, Amount: amtVAT}}},

	{Role: ledger.TaxRoleReverseOutput, Class: string(tax.CodeEUGoods), Ledger: expectOutput, NeedsRate: true,
		Into: []contribution{{Box: BoxEUGoodsPurchaseTax, Amount: amtVAT}, {Box: BoxEUGoodsPurchases, Amount: amtBase}}},
	{Role: ledger.TaxRoleReverseOutput, Class: string(tax.CodeEUServices), Ledger: expectOutput, NeedsRate: true,
		Into: []contribution{{Box: BoxEUServicesPurchaseTax, Amount: amtVAT}, {Box: BoxEUServicesPurchases, Amount: amtBase}}},
	// Vero: tax on services bought from outside the EU goes to 301–303 by rate; the base is not reported.
	{Role: ledger.TaxRoleReverseOutput, Class: string(tax.CodeNonEUServices), Ledger: expectOutput, NeedsRate: true,
		Into: []contribution{{Box: rateBox, Amount: amtVAT}, {Box: rateBox, Amount: amtBase, Base: true},
			{Box: InfoNonEUServicePurchases, Amount: amtBase}}},

	{Role: ledger.TaxRoleReverseInput, Class: string(tax.CodeEUGoods), Ledger: expectDeductible, NeedsRate: true,
		Into: []contribution{{Box: BoxDeductible, Amount: amtDeductible}, {Box: InfoNonDeductibleVAT, Amount: amtNonDeductible}}},
	{Role: ledger.TaxRoleReverseInput, Class: string(tax.CodeEUServices), Ledger: expectDeductible, NeedsRate: true,
		Into: []contribution{{Box: BoxDeductible, Amount: amtDeductible}, {Box: InfoNonDeductibleVAT, Amount: amtNonDeductible}}},
	{Role: ledger.TaxRoleReverseInput, Class: string(tax.CodeNonEUServices), Ledger: expectDeductible, NeedsRate: true,
		Into: []contribution{{Box: BoxDeductible, Amount: amtDeductible}, {Box: InfoNonDeductibleVAT, Amount: amtNonDeductible}}},
}

// eventClass collapses invoice line codes and manual classifications.
func eventClass(treatment string) string {
	switch treatment {
	case string(tax.CodeDomesticStandard), string(tax.CodeDomesticMiddle), string(tax.CodeDomesticReduced),
		ledger.VATClassOutputDomestic, ledger.VATClassInputDeductible:
		return classDomestic
	case ledger.VATClassReverseChargeEUGoods:
		return string(tax.CodeEUGoods)
	case ledger.VATClassReverseChargeEUServices:
		return string(tax.CodeEUServices)
	case ledger.VATClassReverseChargeNonEU:
		return string(tax.CodeNonEUServices)
	case ledger.VATClassNonDeductible:
		return classNonDeductible
	}
	return treatment
}

func findRule(role, class string) (eventRule, bool) {
	for _, r := range eventRules {
		if r.Role == role && r.Class == class {
			return r, true
		}
	}
	return eventRule{}, false
}

// boxHit is one resolved contribution of an event.
type boxHit struct {
	Box   string
	Cents int64
	Base  bool
}

// mapEvent resolves the return lines and the VAT-account expectation of one
// signed event. Unknown roles, treatments and rates are errors, never zero.
func mapEvent(role, treatment string, rateBP int, base, vatCents, deductible int64) ([]boxHit, eventRule, error) {
	r, ok := findRule(role, eventClass(treatment))
	if !ok {
		return nil, eventRule{}, fmt.Errorf("%w: %s %s", ErrUnknownTaxEvent, role, treatment)
	}
	if !tax.KnownVATRate(rateBP) || (r.NeedsRate && rateBP == 0 && treatment != ledger.VATClassInputDeductible) {
		return nil, eventRule{}, fmt.Errorf("%w: %s at %d bp", tax.ErrUnsupportedVATRate, treatment, rateBP)
	}
	hits := make([]boxHit, 0, len(r.Into))
	for _, c := range r.Into {
		target := c.Box
		if target == rateBox {
			if target, ok = rateBoxes[rateBP]; !ok {
				return nil, eventRule{}, fmt.Errorf("%w: %s at %d bp has no return field", tax.ErrUnsupportedVATRate, treatment, rateBP)
			}
		}
		var cents int64
		switch c.Amount {
		case amtBase:
			cents = base
		case amtVAT:
			cents = vatCents
		case amtDeductible:
			cents = deductible
		case amtNonDeductible:
			cents = vatCents - deductible
		}
		hits = append(hits, boxHit{Box: target, Cents: cents, Base: c.Base})
	}
	return hits, r, nil
}

// expectedLedger returns the amounts an event should leave on liability-side
// and asset-side VAT accounts.
func expectedLedger(r eventRule, vatCents, deductible int64) (output, input int64) {
	switch r.Ledger {
	case expectOutput:
		return vatCents, 0
	case expectDeductible:
		return 0, deductible
	case expectInputVAT:
		return 0, vatCents
	}
	return 0, 0
}
