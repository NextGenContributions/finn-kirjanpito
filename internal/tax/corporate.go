package tax

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

// Corporate income tax (yhteisövero) rules used by the income tax workpaper.
// The workpaper supports the 6B return; Vero's assessment is authoritative.

const (
	// TVLURL is the consolidated Income Tax Act (tuloverolaki 1535/1992).
	TVLURL = "https://finlex.fi/fi/laki/ajantasa/1992/19921535"
	// EVLURL is the consolidated Business Income Tax Act (EVL 360/1968).
	EVLURL = "https://finlex.fi/fi/laki/ajantasa/1968/19680360"
	// TaxInterestActURL is the Act on Tax Increase and Late-Payment Interest (1556/1995).
	TaxInterestActURL = "https://finlex.fi/fi/laki/ajantasa/1995/19951556"
	// CorpRateChangeURL is Vero's notice of the 18 % rate (tax year 2027) and 25-year loss period (losses from 2026).
	CorpRateChangeURL = "https://www.vero.fi/tietoa-verohallinnosta/uutishuone/verotuksen_muutoksia/yhteisoveroprosentti-alenee-ja-elinkeinotoiminnan-tappioiden-vahentamisaika-pitenee/"
	// CorpIncomeTaxURL is Vero's limited-company income tax guidance.
	CorpIncomeTaxURL = "https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/limited-companies-and-cooperatives/income-tax/"

	// CorpTaxHistoryStart is the first tax year covered by the reviewed rate history.
	CorpTaxHistoryStart = 2014
)

// ErrCorpTaxYear indicates a tax year outside the reviewed corporate rate history.
var ErrCorpTaxYear = errors.New("tax year is outside the reviewed corporate income tax rate history (2014 onwards)")

type corpRateVersion struct {
	fromYear, bp int
	source       string
}

// corpRateHistory is keyed by tax year (verovuosi): the calendar year in which
// the financial year ends. TVL 124 § sets 20 % from tax year 2014; the 2026
// amendment lowers it to 18 % first for tax year 2027 (Vero notice).
var corpRateHistory = []corpRateVersion{
	{2014, 2000, "TVL 124 § (20 %, tax years 2014–2026)"},
	{2027, 1800, "TVL 124 § as amended 2026 (18 % from tax year 2027; Vero notice)"},
}

// CorpTaxRateFor returns the corporate income tax rate (basis points) and its
// legal source for a tax year.
func CorpTaxRateFor(taxYear int) (int, string, error) {
	if taxYear < CorpTaxHistoryStart || taxYear > 2300 {
		return 0, "", fmt.Errorf("%w: %d", ErrCorpTaxYear, taxYear)
	}
	v := corpRateHistory[0]
	for _, candidate := range corpRateHistory {
		if taxYear >= candidate.fromYear {
			v = candidate
		}
	}
	return v.bp, v.source, nil
}

// LossCarryYears is how many following tax years a confirmed business loss of
// lossTaxYear can be deducted: 10 (TVL 119 §), or 25 for corporate losses from
// tax year 2026 (Vero notice on the 2026 amendment).
func LossCarryYears(lossTaxYear int) int {
	if lossTaxYear >= 2026 {
		return 25
	}
	return 10
}

// LossLastTaxYear is the last tax year in which a loss of lossTaxYear is deductible.
func LossLastTaxYear(lossTaxYear int) int { return lossTaxYear + LossCarryYears(lossTaxYear) }

// Adjustment category keys.
const (
	AdjFines             = "fines_penalties"
	AdjTaxInterest       = "tax_interest_surcharges"
	AdjRepresentation    = "representation_50"
	AdjInterestLimit     = "nondeductible_interest"
	AdjExemptDividends   = "exempt_dividends"
	AdjInterestCarryUsed = "interest_carryforward_used"
	AdjManualAdd         = "manual_add"
	AdjManualDeduct      = "manual_deduct"
)

// AdjustmentCategory is a documented book-to-tax adjustment. Sign +1 adds the
// effect to the accounting result, -1 deducts it. ShareBP is the share of the
// booked base that is the adjustment (5000 = half).
type AdjustmentCategory struct {
	Key       string `json:"key"`
	Sign      int    `json:"sign"`
	ShareBP   int    `json:"share_bp"`
	Source    string `json:"legal_source"`
	SourceURL string `json:"legal_source_url"`
	Manual    bool   `json:"manual"`
}

var adjustmentCategories = []AdjustmentCategory{
	{AdjFines, 1, 10000, "EVL 16 § 5 kohta (sakot, seuraamusmaksut ja muut sanktionluonteiset maksut)", EVLURL, false},
	{AdjTaxInterest, 1, 10000, "Laki veronlisäyksestä ja viivekorosta 1556/1995 (veronlisäys ja viivekorko eivät ole vähennyskelpoisia)", TaxInterestActURL, false},
	{AdjRepresentation, 1, 5000, "EVL 8 § 1 mom. 8 kohta (50 % edustusmenoista vähennyskelpoista)", EVLURL, false},
	{AdjInterestLimit, 1, 10000, "EVL 18 a § (korkovähennysrajoitus)", EVLURL, false},
	{AdjExemptDividends, -1, 10000, "EVL 6 a § (verovapaat osingot)", EVLURL, false},
	{AdjInterestCarryUsed, -1, 10000, "EVL 18 a § (aiemmin vähentämättömät nettokorkomenot)", EVLURL, false},
	{AdjManualAdd, 1, 10000, "Manual: document the legal basis in the note", "", true},
	{AdjManualDeduct, -1, 10000, "Manual: document the legal basis in the note", "", true},
}

// AdjustmentCategories returns the supported categories in display order.
func AdjustmentCategories() []AdjustmentCategory {
	return append([]AdjustmentCategory(nil), adjustmentCategories...)
}

// LookupAdjustment returns the category for key.
func LookupAdjustment(key string) (AdjustmentCategory, bool) {
	for _, c := range adjustmentCategories {
		if c.Key == key {
			return c, true
		}
	}
	return AdjustmentCategory{}, false
}

// Effect is the signed change to the taxable result for a booked base amount.
// The non-deductible half of representation is rounded up to the cent.
func (c AdjustmentCategory) Effect(baseCents int64) int64 {
	share := mulDivRound(baseCents, int64(c.ShareBP), 10000)
	return int64(c.Sign) * share
}

// mulDivRound returns a*b/d rounded half up for non-negative a, b and positive d without overflow for b, d <= 10000.
func mulDivRound(a, b, d int64) int64 {
	return a/d*b + (a%d*b+d/2)/d
}

// CorporateAdjustment is one reviewed adjustment line.
type CorporateAdjustment struct {
	Category  string `json:"category"`
	BaseCents int64  `json:"base_cents"`
}

// LossLayer is the available part of one year's confirmed or computed loss.
type LossLayer struct {
	LossYear       int   `json:"loss_year"`
	TaxYear        int   `json:"tax_year"`
	AvailableCents int64 `json:"available_cents"`
}

// LossUse is the deduction of one loss layer in the workpaper year.
type LossUse struct {
	LossYear int   `json:"loss_year"`
	Cents    int64 `json:"cents"`
}

// CorporateTaxInput holds every fact the computation depends on.
type CorporateTaxInput struct {
	TaxYear             int                   `json:"tax_year"`
	PreTaxCents         int64                 `json:"pre_tax_cents"`
	Adjustments         []CorporateAdjustment `json:"adjustments"`
	Losses              []LossLayer           `json:"losses"`
	AdvancesCents       int64                 `json:"advances_cents"`
	ExpensedCents       int64                 `json:"expensed_cents"`
	AccruedPayableCents int64                 `json:"accrued_payable_cents,omitempty"`
}

// CorporateTaxResult is the step-by-step computation.
type CorporateTaxResult struct {
	RateBP                 int       `json:"rate_bp"`
	RateSource             string    `json:"rate_source"`
	PreTaxCents            int64     `json:"pre_tax_cents"`
	AddBackCents           int64     `json:"add_back_cents"`
	DeductionCents         int64     `json:"deduction_cents"`
	TaxableBeforeLossCents int64     `json:"taxable_before_loss_cents"`
	LossAvailableCents     int64     `json:"loss_available_cents"`
	LossUsedCents          int64     `json:"loss_used_cents"`
	LossUses               []LossUse `json:"loss_uses"`
	TaxableCents           int64     `json:"taxable_cents"`
	LossCreatedCents       int64     `json:"loss_created_cents"`
	TaxCents               int64     `json:"tax_cents"`
	AdvancesCents          int64     `json:"advances_cents"`
	ExpensedCents          int64     `json:"expensed_cents"`
	AccruedPayableCents    int64     `json:"accrued_payable_cents,omitempty"`
	// RemainingCents is positive when tax remains payable, negative when refundable.
	RemainingCents int64 `json:"remaining_cents"`
	// AdditionalExpenseCents is the tax expense still to book (tax − already expensed).
	AdditionalExpenseCents int64 `json:"additional_expense_cents"`
	// EffectiveRateBP is tax as a share of the accounting result before tax.
	EffectiveRateBP int `json:"effective_rate_bp"`
}

// ErrCorporateAmount indicates an invalid or overflowing workpaper amount.
var ErrCorporateAmount = errors.New("invalid income tax workpaper amount")

const corpAmountLimit = int64(1) << 52

func checkedAdd(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, ErrCorporateAmount
	}
	return a + b, nil
}

// ComputeCorporateTax applies adjustments, the oldest-first mandatory loss
// deduction and the tax-year rate. It never rounds the taxable income; tax is
// rounded half up to the cent.
func ComputeCorporateTax(in CorporateTaxInput) (CorporateTaxResult, error) {
	bp, source, err := CorpTaxRateFor(in.TaxYear)
	if err != nil {
		return CorporateTaxResult{}, err
	}
	r := CorporateTaxResult{RateBP: bp, RateSource: source, PreTaxCents: in.PreTaxCents, AdvancesCents: in.AdvancesCents,
		ExpensedCents: in.ExpensedCents, AccruedPayableCents: in.AccruedPayableCents, LossUses: []LossUse{}}
	for _, v := range []int64{in.PreTaxCents, in.AdvancesCents, in.ExpensedCents, in.AccruedPayableCents} {
		if v > corpAmountLimit || v < -corpAmountLimit {
			return CorporateTaxResult{}, ErrCorporateAmount
		}
	}
	for _, a := range in.Adjustments {
		c, ok := LookupAdjustment(a.Category)
		if !ok || a.BaseCents <= 0 || a.BaseCents > corpAmountLimit {
			return CorporateTaxResult{}, fmt.Errorf("%w: adjustment %q", ErrCorporateAmount, a.Category)
		}
		effect := c.Effect(a.BaseCents)
		if effect >= 0 {
			r.AddBackCents, err = checkedAdd(r.AddBackCents, effect)
		} else {
			r.DeductionCents, err = checkedAdd(r.DeductionCents, -effect)
		}
		if err != nil || r.AddBackCents > corpAmountLimit || r.DeductionCents > corpAmountLimit {
			return CorporateTaxResult{}, ErrCorporateAmount
		}
	}
	r.TaxableBeforeLossCents = in.PreTaxCents + r.AddBackCents - r.DeductionCents
	layers := append([]LossLayer(nil), in.Losses...)
	sort.SliceStable(layers, func(i, j int) bool { return layers[i].LossYear < layers[j].LossYear })
	for _, l := range layers {
		if l.AvailableCents < 0 || l.AvailableCents > corpAmountLimit {
			return CorporateTaxResult{}, ErrCorporateAmount
		}
		r.LossAvailableCents += l.AvailableCents
	}
	if r.TaxableBeforeLossCents < 0 {
		r.LossCreatedCents = -r.TaxableBeforeLossCents
		return finishCorporate(r), nil
	}
	remaining := r.TaxableBeforeLossCents
	for _, l := range layers {
		if remaining == 0 {
			break
		}
		use := min(remaining, l.AvailableCents)
		if use > 0 {
			r.LossUses = append(r.LossUses, LossUse{LossYear: l.LossYear, Cents: use})
			r.LossUsedCents += use
			remaining -= use
		}
	}
	r.TaxableCents = remaining
	r.TaxCents = mulDivRound(remaining, int64(bp), 10000)
	return finishCorporate(r), nil
}

func finishCorporate(r CorporateTaxResult) CorporateTaxResult {
	r.AdditionalExpenseCents = r.TaxCents - r.ExpensedCents
	r.RemainingCents = r.AdditionalExpenseCents + r.AccruedPayableCents - r.AdvancesCents
	if r.PreTaxCents > 0 {
		r.EffectiveRateBP = int(math.Round(float64(r.TaxCents) * 10000 / float64(r.PreTaxCents)))
	}
	return r
}
