package vat

import (
	"errors"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// Field numbers of VSRALVKV v1.10 / form 4001 (2026), see docs/research.
var officialFields = map[string]string{
	BoxDomesticStandard: "301", BoxDomesticMiddle: "302", BoxDomesticReduced: "303",
	BoxImportTax: "304", BoxEUGoodsPurchaseTax: "305", BoxEUServicesPurchaseTax: "306",
	BoxDeductible: "307", BoxPayable: "308", BoxZeroRatedTurnover: "309", BoxImports: "310",
	BoxEUGoodsSales: "311", BoxEUServicesSales: "312", BoxEUGoodsPurchases: "313", BoxEUServicesPurchases: "314",
	BoxConstructionPurchaseTax: "318", BoxConstructionSales: "319", BoxConstructionPurchases: "320",
}

func TestBoxDefinitions(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range BoxDefs() {
		if want := officialFields[d.Code]; d.Field != want {
			t.Errorf("%s field = %q, want %q", d.Code, d.Field, want)
		}
		if d.Field != "" {
			if seen[d.Field] {
				t.Errorf("field %s defined twice", d.Field)
			}
			seen[d.Field] = true
		}
		for _, lang := range []string{i18n.LangEN, i18n.LangFI} {
			if !i18n.HasKey(lang, d.LabelKey()) || !i18n.HasKey(lang, d.HintKey()) {
				t.Errorf("%s: missing %s label or hint", d.Code, lang)
			}
		}
		taxLine := d.Group == GroupDomesticTax || d.Group == GroupPurchaseTax
		if d.Field != "" && d.Tax != taxLine {
			t.Errorf("%s: Tax=%v but group %s", d.Code, d.Tax, d.Group)
		}
	}
	if len(seen) != len(officialFields) {
		t.Errorf("fields = %d, want %d", len(seen), len(officialFields))
	}
	for rate, code := range rateBoxes {
		if def, _ := LookupBox(code); def.Group != GroupDomesticTax || !tax.KnownVATRate(rate) {
			t.Errorf("rate %d → %s", rate, code)
		}
	}
	// Rules only target supported lines; imports and construction stay zero.
	for _, r := range eventRules {
		for _, c := range r.Into {
			if c.Box == rateBox {
				continue
			}
			if def, ok := LookupBox(c.Box); !ok || !def.Supported {
				t.Errorf("%s/%s targets %s", r.Role, r.Class, c.Box)
			}
		}
	}
}

func TestEventRulesFillOfficialFields(t *testing.T) {
	const (
		out, in, rcOut, rcIn = ledger.TaxRoleOutput, ledger.TaxRoleInput, ledger.TaxRoleReverseOutput, ledger.TaxRoleReverseInput
	)
	type want map[string]int64 // field or info code → cents; "b:301" is the informational base
	for _, tc := range []struct {
		name            string
		role, treatment string
		rate            int
		base, vat, ded  int64
		want            want
		err             error
	}{
		{"domestic 25.5", out, "domestic_standard", 2550, 100_00, 25_50, 0, want{"301": 25_50, "b:301": 100_00}, nil},
		{"domestic 24 before Sep 2024", out, "domestic_standard", 2400, 100_00, 24_00, 0, want{"301": 24_00, "b:301": 100_00}, nil},
		{"domestic 13.5", out, "domestic_middle", 1350, 100_00, 13_50, 0, want{"302": 13_50, "b:302": 100_00}, nil},
		{"domestic 14", out, "domestic_middle", 1400, 100_00, 14_00, 0, want{"302": 14_00, "b:302": 100_00}, nil},
		{"domestic 10", out, "domestic_reduced", 1000, 100_00, 10_00, 0, want{"303": 10_00, "b:303": 100_00}, nil},
		{"credit is negative", out, "domestic_reduced", 1000, -50_00, -5_00, 0, want{"303": -5_00, "b:303": -50_00}, nil},
		{"manual output", out, ledger.VATClassOutputDomestic, 2550, 100_00, 25_50, 0, want{"301": 25_50, "b:301": 100_00}, nil},
		{"export of goods", out, "zero_rated_export", 0, 200_00, 0, 0, want{"309": 200_00}, nil},
		{"services outside EU", out, "non_eu_services", 0, 300_00, 0, 0, want{"309": 300_00}, nil},
		{"EU goods sale", out, "eu_goods", 0, 400_00, 0, 0, want{"311": 400_00}, nil},
		{"EU services sale", out, "eu_services", 0, 500_00, 0, 0, want{"312": 500_00}, nil},
		{"exempt sale is not 309", out, "exempt", 0, 600_00, 0, 0, want{InfoExemptSales: 600_00}, nil},
		{"out of scope sale", out, "out_of_scope", 0, 700_00, 0, 0, want{InfoOutOfScopeSales: 700_00}, nil},
		{"domestic purchase 50 %", in, "domestic_standard", 2550, 100_00, 25_50, 12_75,
			want{"307": 12_75, InfoNonDeductibleVAT: 12_75, InfoDomesticPurchases: 100_00}, nil},
		{"manual deductible", in, ledger.VATClassInputDeductible, 2550, 100_00, 25_50, 25_50,
			want{"307": 25_50, InfoDomesticPurchases: 100_00}, nil},
		{"manual non-deductible", in, ledger.VATClassNonDeductible, 0, 0, 10_00, 0, want{InfoNonDeductibleVAT: 10_00}, nil},
		{"exempt purchase", in, "exempt", 0, 20_00, 0, 0, want{InfoPurchasesWithoutVAT: 20_00}, nil},
		{"EU goods purchase tax", rcOut, "eu_goods", 1400, 100_00, 14_00, 0, want{"305": 14_00, "313": 100_00}, nil},
		{"EU services purchase tax", rcOut, "eu_services", 2550, 200_00, 51_00, 0, want{"306": 51_00, "314": 200_00}, nil},
		{"manual EU services", rcOut, ledger.VATClassReverseChargeEUServices, 2550, 200_00, 51_00, 0, want{"306": 51_00, "314": 200_00}, nil},
		{"non-EU services tax goes to 301", rcOut, "non_eu_services", 2550, 100_00, 25_50, 0,
			want{"301": 25_50, "b:301": 100_00, InfoNonEUServicePurchases: 100_00}, nil},
		{"reverse charge partly deductible", rcIn, "eu_goods", 1400, 100_00, 14_00, 7_00, want{"307": 7_00, InfoNonDeductibleVAT: 7_00}, nil},
		{"import is refused", rcOut, "import_goods", 2550, 100_00, 25_50, 0, nil, ErrUnknownTaxEvent},
		{"construction is refused", rcOut, "construction_reverse_charge", 2550, 100_00, 25_50, 0, nil, ErrUnknownTaxEvent},
		{"scrap is refused", rcOut, "scrap_reverse_charge", 2550, 100_00, 25_50, 0, nil, ErrUnknownTaxEvent},
		{"historic relief is refused", in, "lower_limit_relief", 0, 0, 10_00, 10_00, nil, ErrUnknownTaxEvent},
		{"unknown role", "settlement", "domestic_standard", 2550, 0, 0, 0, nil, ErrUnknownTaxEvent},
		{"unknown rate", out, "domestic_standard", 2000, 100_00, 20_00, 0, nil, tax.ErrUnsupportedVATRate},
		{"domestic without rate", out, "domestic_standard", 0, 100_00, 0, 0, nil, tax.ErrUnsupportedVATRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits, _, err := mapEvent(tc.role, tc.treatment, tc.rate, tc.base, tc.vat, tc.ded)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			got := want{}
			for _, h := range hits {
				if h.Cents == 0 {
					continue
				}
				def, _ := LookupBox(h.Box)
				key := def.Field
				if key == "" {
					key = def.Code
				}
				if h.Base {
					key = "b:" + key
				}
				got[key] += h.Cents
			}
			if len(got) != len(tc.want) {
				t.Fatalf("lines = %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("lines = %v, want %v", got, tc.want)
				}
			}
		})
	}
}
