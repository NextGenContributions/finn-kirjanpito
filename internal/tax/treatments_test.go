package tax

import (
	"errors"
	"testing"
)

func TestResolveLineDomesticByTaxDate(t *testing.T) {
	cases := []struct {
		code string
		bp   int
		date string
		want VATCode
		rate int
	}{
		{"domestic", 2400, "2024-08-31", CodeDomesticStandard, 2400},
		{"domestic", 2550, "2024-09-01", CodeDomesticStandard, 2550},
		{"domestic", 1400, "2025-12-31", CodeDomesticMiddle, 1400},
		{"domestic", 1350, "2026-01-01", CodeDomesticMiddle, 1350},
		{"domestic_standard", 0, "2024-08-31", CodeDomesticStandard, 2400},
		{"domestic_middle", 0, "2026-01-01", CodeDomesticMiddle, 1350},
	}
	for _, c := range cases {
		lineCode := c.code
		if lineCode == "domestic" {
			lineCode = ""
		}
		lv, err := ResolveLine(false, "domestic", lineCode, c.bp, day(c.date))
		if err != nil || lv.Code != c.want || lv.RateBP != c.rate {
			t.Errorf("ResolveLine(%s, %d, %s) = %+v, %v; want %s/%d", c.code, c.bp, c.date, lv, err, c.want, c.rate)
		}
	}
	if _, err := ResolveLine(false, "domestic", "", 2550, day("2024-08-31")); !errors.Is(err, ErrUnsupportedVATRate) {
		t.Errorf("25.5 %% before 1 Sep 2024 err = %v", err)
	}
	if _, err := ResolveLine(false, "domestic", "domestic_middle", 1400, day("2026-01-01")); !errors.Is(err, ErrUnsupportedVATRate) {
		t.Errorf("14 %% middle after 2025 err = %v", err)
	}
	if _, err := ResolveLine(false, "domestic", "", 0, day("2026-01-01")); !errors.Is(err, ErrUnsupportedVATRate) {
		t.Errorf("domestic 0 %% err = %v", err)
	}
	if _, err := ResolveLine(false, "exempt", "", 2300, day("2026-01-01")); !errors.Is(err, ErrUnsupportedVATRate) {
		t.Errorf("unknown bp on exempt line err = %v, want ErrUnsupportedVATRate", err)
	}
}

func TestUnsupportedTreatmentsRefused(t *testing.T) {
	for _, purchase := range []bool{false, true} {
		for _, tr := range UnsupportedTreatments() {
			if err := CheckTreatment(purchase, tr); !errors.Is(err, ErrUnsupportedVATTreatment) {
				t.Errorf("CheckTreatment(%v, %s) = %v", purchase, tr, err)
			}
			if _, err := ResolveLine(purchase, "domestic", tr, 2550, day("2026-01-01")); !errors.Is(err, ErrUnsupportedVATTreatment) {
				t.Errorf("ResolveLine(%v, line code %s) = %v", purchase, tr, err)
			}
			if err := CheckLine(purchase, tr, ""); !errors.Is(err, ErrUnsupportedVATTreatment) {
				t.Errorf("CheckLine(%v, %s) = %v", purchase, tr, err)
			}
		}
		for _, tr := range []string{"eu_b2b", "reverse_charge"} {
			if err := CheckTreatment(purchase, tr); !errors.Is(err, ErrAmbiguousVATTreatment) {
				t.Errorf("legacy %s accepted for new input: %v", tr, err)
			}
		}
		if err := CheckTreatment(purchase, "bogus"); !errors.Is(err, ErrInvalidVATTreatment) {
			t.Errorf("bogus treatment err = %v", err)
		}
	}
	if err := CheckTreatment(true, "zero_rated_export"); !errors.Is(err, ErrInvalidVATTreatment) {
		t.Errorf("zero-rated export accepted as purchase scenario: %v", err)
	}
}

func TestResolveLineReverseChargeAndZeroCodes(t *testing.T) {
	if _, err := ResolveLine(true, "eu_goods", "", 0, day("2026-01-01")); !errors.Is(err, ErrReverseChargeRateRequired) {
		t.Errorf("RC without rate err = %v", err)
	}
	lv, err := ResolveLine(true, "eu_services", "", 2400, day("2024-08-31"))
	if err != nil || lv.Code != CodeEUServices || lv.RateBP != 2400 || !lv.Code.IsReverseCharge() {
		t.Errorf("RC services = %+v, %v", lv, err)
	}
	if _, err := ResolveLine(true, "non_eu_services", "", 2550, day("2024-08-31")); !errors.Is(err, ErrUnsupportedVATRate) {
		t.Errorf("RC rate invalid on tax date err = %v", err)
	}
	for _, code := range []string{"eu_goods", "eu_services", "non_eu_services", "zero_rated_export", "exempt", "out_of_scope"} {
		lv, err := ResolveLine(false, code, "", 2550, day("2026-01-01"))
		if err != nil || lv.RateBP != 0 || string(lv.Code) != code {
			t.Errorf("sales %s = %+v, %v; want 0 %%", code, lv, err)
		}
	}
	if CodeEUGoods.Jurisdiction() == CodeNonEUServices.Jurisdiction() {
		t.Errorf("EU and non-EU codes share a jurisdiction")
	}
}

func TestExemptGrounds(t *testing.T) {
	if len(ExemptGrounds()) == 0 || !ValidExemptGrounds(ExemptGrounds()[0]) {
		t.Fatal("exempt grounds list empty or invalid")
	}
	if ValidExemptGrounds("") || ValidExemptGrounds("made_up") {
		t.Error("unknown exempt grounds accepted")
	}
}
