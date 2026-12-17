package reports

import (
	"slices"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func TestOpeningGivesComparatives(t *testing.T) {
	db := setupReportsDB(t)
	in := ledger.OpeningInput{
		CutoverDate: "2026-01-01",
		SourceNote:  "Signed financial statements 2025",
		Balances: []ledger.OpeningAccountLine{
			{AccountCode: "1910", AmountCents: 4000_00},
			{AccountCode: "2010", AmountCents: 2500_00},
			{AccountCode: "2090", AmountCents: 1500_00},
		},
		Comparatives: []ledger.OpeningAccountLine{
			{AccountCode: "4000", AmountCents: 2000_00},
			{AccountCode: "6000", AmountCents: 500_00},
		},
	}
	if _, err := invoicing.PostOpening(t.Context(), db, invoicing.OpeningRequest{Input: &in, ExpectedDigest: ledger.OpeningDigest(in)}, scheduleAdmin(t, db)); err != nil {
		t.Fatal(err)
	}
	cmp, o, err := openingComparatives(t.Context(), db, 2026, 1)
	if err != nil || cmp == nil || o == nil {
		t.Fatalf("comparatives = %+v, %v", cmp, err)
	}
	if cmp.Year != 2025 || cmp.BalanceSheet.TotalAssetsCents != 4000_00 || !cmp.BalanceSheet.Balanced ||
		cmp.IncomeStatement.TurnoverCents != 2000_00 || cmp.IncomeStatement.NetProfitCents != 1500_00 {
		t.Fatalf("comparatives = %+v", cmp)
	}
	if cmp2, _, err := openingComparatives(t.Context(), db, 2027, 1); err != nil || cmp2 != nil {
		t.Fatalf("FY 2027 comparatives from the opening: %+v %v", cmp2, err)
	}
	spec := loadSpec(t, db, 2026)
	if a := findSpecAccount(t, spec, "1910"); !spec.Reconciled || !spec.CompareOpening || a.PriorClosingCents != 4000_00 ||
		a.OpeningCents != 4000_00 || a.ClosingCents != 4000_00 || len(a.Movements) != 1 || !a.Movements[0].OpeningImport {
		t.Fatalf("start-of-year import was not treated as opening: %+v / %+v", spec, a)
	}
}

func midYearOpening() ledger.OpeningInput {
	return ledger.OpeningInput{
		CutoverDate: "2026-07-01",
		SourceNote:  "Previous system: trial balance 30.6.2026 and signed financial statements 2025",
		Balances: []ledger.OpeningAccountLine{
			{AccountCode: "1910", AmountCents: 5000_00},
			{AccountCode: "2010", AmountCents: 2500_00},
			{AccountCode: "2080", AmountCents: 1500_00},
			{AccountCode: "4000", AmountCents: 2000_00},
			{AccountCode: "6000", AmountCents: 1000_00},
		},
		Comparatives: []ledger.OpeningAccountLine{
			{AccountCode: "4000", AmountCents: 3000_00},
			{AccountCode: "6000", AmountCents: 1500_00},
		},
		ComparativeBalances: []ledger.OpeningAccountLine{
			{AccountCode: "1910", AmountCents: 4000_00},
			{AccountCode: "2010", AmountCents: 2500_00},
			{AccountCode: "2090", AmountCents: 1500_00},
		},
	}
}

func previewCodes(t *testing.T, p ledger.OpeningPreview) (errs, warns []string) {
	t.Helper()
	for _, is := range p.Errors {
		errs = append(errs, is.Code)
	}
	for _, is := range p.Warnings {
		warns = append(warns, is.Code)
	}
	return errs, warns
}

// TestMidYearOpeningComparatives: a company migrating mid-year gets its
// first statements' comparatives from the staged prior year-end balance
// sheet and prior-year income statement, not from the cutover balances.
func TestMidYearOpeningComparatives(t *testing.T) {
	db := setupReportsDB(t)
	cal := tax.Calendar{FYStartMonth: 1}
	in := midYearOpening()
	if _, err := invoicing.PostOpening(t.Context(), db, invoicing.OpeningRequest{Input: &in, ExpectedDigest: ledger.OpeningDigest(in)}, scheduleAdmin(t, db)); err != nil {
		t.Fatal(err)
	}
	cmp, o, err := openingComparatives(t.Context(), db, 2026, 1)
	if err != nil || cmp == nil || o == nil {
		t.Fatalf("comparatives = %+v, %v", cmp, err)
	}
	if cmp.Year != 2025 || cmp.FYEndDate != "2025-12-31" || cmp.BalanceSheet.TotalAssetsCents != 4000_00 || !cmp.BalanceSheet.Balanced ||
		cmp.IncomeStatement.TurnoverCents != 3000_00 || cmp.IncomeStatement.NetProfitCents != 1500_00 {
		t.Fatalf("comparatives = %+v", cmp)
	}
	g, src, err := comparativesGate(t.Context(), db, cal, 2026, "2026-01-01")
	if err != nil || src != ComparativesOpening || g.Status != GatePass {
		t.Fatalf("gate = %+v %q %v", g, src, err)
	}
	if cmp2, o2, err := openingComparatives(t.Context(), db, 2027, 1); err != nil || cmp2 != nil || o2 != nil {
		t.Fatalf("FY 2027 comparatives from the opening: %+v %v", cmp2, err)
	}
}

// TestMidYearOpeningWithoutPriorBalanceSheet: the opening still governs the
// comparatives gate (not "first year"), which fails until attested.
func TestMidYearOpeningWithoutPriorBalanceSheet(t *testing.T) {
	db := setupReportsDB(t)
	in := midYearOpening()
	in.ComparativeBalances, in.Comparatives = nil, nil
	p, err := ledger.PreviewOpening(t.Context(), db, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, warns := previewCodes(t, p); !slices.Contains(warns, "comparatives_mid_year") {
		t.Fatalf("warnings = %v", warns)
	}
	if _, err = invoicing.PostOpening(t.Context(), db, invoicing.OpeningRequest{Input: &in, ExpectedDigest: ledger.OpeningDigest(in)}, scheduleAdmin(t, db)); err != nil {
		t.Fatal(err)
	}
	cmp, o, err := openingComparatives(t.Context(), db, 2026, 1)
	if err != nil || cmp != nil || o == nil {
		t.Fatalf("comparatives = %+v, %+v, %v", cmp, o, err)
	}
	g, src, err := comparativesGate(t.Context(), db, tax.Calendar{FYStartMonth: 1}, 2026, "2026-01-01")
	if err != nil || src != ComparativesOpening || g.Status != GateFail || !g.Attestable || g.DetailKey != "yearend.gd_comparatives_opening_mid_year" {
		t.Fatalf("gate = %+v %q %v", g, src, err)
	}
}

func TestOpeningComparativeBalanceValidation(t *testing.T) {
	db := setupReportsDB(t)
	in := midYearOpening()
	in.ComparativeBalances[0].AmountCents = 3900_00
	in.ComparativeBalances = append(in.ComparativeBalances, ledger.OpeningAccountLine{AccountCode: "4000", AmountCents: 1})
	p, err := ledger.PreviewOpening(t.Context(), db, in)
	if err != nil {
		t.Fatal(err)
	}
	if errs, _ := previewCodes(t, p); !slices.Contains(errs, "comparative_unbalanced") || !slices.Contains(errs, "comparative_balance_invalid") {
		t.Fatalf("errors = %v", errs)
	}
	if _, err = invoicing.PostOpening(t.Context(), db, invoicing.OpeningRequest{Input: &in, ExpectedDigest: ledger.OpeningDigest(in)}, scheduleAdmin(t, db)); err == nil {
		t.Fatal("unbalanced prior balance sheet posted")
	}

	first := ledger.OpeningInput{
		CutoverDate: "2026-01-01", SourceNote: "Signed financial statements 2025",
		Balances:            []ledger.OpeningAccountLine{{AccountCode: "1910", AmountCents: 4000_00}, {AccountCode: "2010", AmountCents: 4000_00}},
		ComparativeBalances: []ledger.OpeningAccountLine{{AccountCode: "1910", AmountCents: 4100_00}},
	}
	if p, err = ledger.PreviewOpening(t.Context(), db, first); err != nil {
		t.Fatal(err)
	}
	if errs, _ := previewCodes(t, p); !slices.Contains(errs, "comparative_balance_differs") {
		t.Fatalf("first-day errors = %v", errs)
	}
}
