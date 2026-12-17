package reports

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

const AssetStraightLine = "straight_line"

var (
	ErrDepreciationOrder = errors.New("post depreciation in fiscal-year order; a prior year is missing or a later posting depends on this year")
	ErrAssetDisposed     = errors.New("this asset already has a disposal date")
)

func nullAssetID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

func assetHasHistory(ctx context.Context, q ledger.Querier, id int64) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assets a WHERE a.id=? AND
		(a.opening_id IS NOT NULL OR EXISTS(SELECT 1 FROM asset_depreciations d WHERE d.asset_id=a.id)))`, id).Scan(&ok)
	return ok, err
}

func validateAssetInput(ctx context.Context, q ledger.Querier, in AssetInput, old Asset) (AssetInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Category = strings.TrimSpace(in.Category)
	in.AcquiredDate = strings.TrimSpace(in.AcquiredDate)
	in.DisposedDate = strings.TrimSpace(in.DisposedDate)
	if in.Name == "" || len(in.Name) > 400 || len(in.Category) > 200 || in.CostCents <= 0 || in.SalvageCents < 0 ||
		in.SalvageCents > in.CostCents || in.UsefulLifeYears <= 0 || in.UsefulLifeYears > 100 ||
		(in.Method != "" && in.Method != AssetStraightLine) {
		return AssetInput{}, ErrInvalidAsset
	}
	if in.DisposedDate != "" && in.DisposedDate != old.DisposedDate {
		return AssetInput{}, fmt.Errorf("%w: post a disposal instead of editing its date", ErrInvalidAsset)
	}
	acq, err := time.Parse(time.DateOnly, in.AcquiredDate)
	if err != nil || acq.Year() < 1900 || acq.Year() > 2200 {
		return AssetInput{}, fmt.Errorf("%w: invalid acquired date", ErrInvalidAsset)
	}
	cost, err := ledger.GetAccountByID(ctx, q, in.AccountID)
	if err != nil {
		return AssetInput{}, err
	}
	if cost.Role != ledger.RoleFixed || cost.Archived || cost.IsVATAccount || cost.Code == "1239" || cost.Code == "1259" {
		return AssetInput{}, fmt.Errorf("%w: choose a fixed asset cost account", ledger.ErrAccountRole)
	}
	if in.Category == "" {
		in.Category = cost.PMAGroup
	}
	if in.DepreciationAccountID == 0 {
		acc, accountErr := ledger.GetAccountByCode(ctx, q, "8000")
		if accountErr != nil {
			return AssetInput{}, accountErr
		}
		in.DepreciationAccountID = acc.ID
	}
	if in.AccumulatedAccountID == 0 && old.ID != 0 && old.AccountID == in.AccountID {
		in.AccumulatedAccountID = old.AccumulatedAccountID
	} else if in.AccumulatedAccountID == 0 {
		code := map[string]string{"1230": "1239", "1250": "1259"}[cost.Code]
		if code == "" {
			return AssetInput{}, fmt.Errorf("%w: select an accumulated depreciation account for %s", ledger.ErrAccountRole, cost.Code)
		}
		contra, accountErr := ledger.GetAccountByCode(ctx, q, code)
		if accountErr != nil {
			return AssetInput{}, accountErr
		}
		in.AccumulatedAccountID = contra.ID
	}
	if err := checkAssetAccounts(ctx, q, cost.ID, in.DepreciationAccountID, in.AccumulatedAccountID); err != nil {
		return AssetInput{}, err
	}
	if err := checkAssetAcquisition(ctx, q, in, old.ID); err != nil {
		return AssetInput{}, err
	}
	return in, nil
}

func checkAssetAccounts(ctx context.Context, q ledger.Querier, costID, expenseID, contraID int64) error {
	cost, err := ledger.GetAccountByID(ctx, q, costID)
	if err != nil {
		return err
	}
	expense, err := ledger.GetAccountByID(ctx, q, expenseID)
	if err != nil {
		return err
	}
	if cost.Role != ledger.RoleFixed || cost.Archived || cost.IsVATAccount || cost.Code == "1239" || cost.Code == "1259" ||
		expense.Role != ledger.RoleExpense || expense.PMAGroup != "depreciation" || expense.Archived || expense.IsVATAccount {
		return fmt.Errorf("%w: use a fixed asset cost account and a planned depreciation expense account", ledger.ErrAccountRole)
	}
	if contraID == 0 {
		return nil // Register rows predating the separate accumulated account.
	}
	contra, err := ledger.GetAccountByID(ctx, q, contraID)
	if err != nil {
		return err
	}
	if contra.ID == costID || contra.Role != ledger.RoleFixed || contra.PMAGroup != cost.PMAGroup ||
		contra.Archived || contra.IsVATAccount || contra.Code == "1230" || contra.Code == "1250" {
		return fmt.Errorf("%w: use a separate accumulated depreciation account in the same group as %s", ledger.ErrAccountRole, cost.Code)
	}
	var conflict bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assets WHERE account_id=? OR accumulated_account_id=?)`,
		contraID, costID).Scan(&conflict); err != nil {
		return err
	}
	if conflict {
		return fmt.Errorf("%w: a fixed asset account cannot carry both gross cost and accumulated depreciation", ledger.ErrAccountRole)
	}
	return nil
}

func checkAssetAcquisition(ctx context.Context, q ledger.Querier, in AssetInput, id int64) error {
	if in.AcquisitionPostingID == 0 {
		return nil
	}
	var valid bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM postings p JOIN journal_entries j ON j.id=p.entry_id
		WHERE p.id=? AND p.account_id=? AND p.debit_cents=? AND j.date<=?
		AND j.source_type IN ('manual','purchase_invoice') AND j.reversed_by IS NULL
		AND NOT EXISTS(SELECT 1 FROM assets a WHERE a.acquisition_posting_id=p.id AND a.id!=?)
	)`, in.AcquisitionPostingID, in.AccountID, in.CostCents, in.AcquiredDate, id).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("%w: acquisition posting must be an unused debit for the full cost on the selected account by the acquisition date", ErrInvalidAsset)
	}
	return nil
}

func assetPeriodDepreciation(a AssetView, start, end, disposal string) int64 {
	if a.DisposalEntryID != nil && disposal < start {
		return 0
	}
	return CalcStraightLineDepreciation(a.CostCents, a.SalvageCents, a.UsefulLifeYears,
		a.AcquiredDate, disposal, max(start, a.OpeningDate), end, a.PriorDepCents)
}

func undepreciatedAssets(assets []AssetView) int {
	var pending int
	for _, a := range assets {
		if !a.DepreciatedForYear && a.PlannedYearCents > 0 {
			pending++
		}
	}
	return pending
}

func depreciationLines(a AssetView, amount int64) []ledger.PostingInput {
	credit := a.AccumulatedAccountID
	if credit == 0 {
		credit = a.AccountID
	}
	label := fmt.Sprintf("Asset #%d: %s", a.ID, a.Name)
	return []ledger.PostingInput{
		{AccountID: a.DepreciationAccountID, DebitCents: amount, Description: label},
		{AccountID: credit, CreditCents: amount, Description: label},
	}
}

func checkDepreciationOrder(ctx context.Context, q ledger.Querier, a AssetView, year, startMonth int) error {
	rows, err := q.QueryContext(ctx, `SELECT fy_year,amount_cents FROM asset_depreciations WHERE asset_id=?`, a.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	posted := map[int]int64{}
	for rows.Next() {
		var y int
		var amount int64
		if scanErr := rows.Scan(&y, &amount); scanErr != nil {
			return scanErr
		}
		if y > year {
			return fmt.Errorf("%w: asset #%d has depreciation in FY %d", ErrDepreciationOrder, a.ID, y)
		}
		posted[y] = amount
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return rowsErr
	}
	// Historical rows may already have prior depreciation outside the register.
	if a.AccumulatedAccountID == 0 {
		return nil
	}
	started := max(a.AcquiredDate, a.OpeningDate)
	date, err := time.Parse(time.DateOnly, started)
	if err != nil {
		return err
	}
	a.PriorDepCents = a.OpeningAccumulated
	for y := tax.CurrentFinancialYear(date, startMonth); y < year; y++ {
		start, end := tax.FinancialYearBounds(y, startMonth)
		if amount, ok := posted[y]; ok {
			a.PriorDepCents += amount
		} else if assetPeriodDepreciation(a, start.Format(time.DateOnly), end.Format(time.DateOnly), a.DisposedDate) > 0 {
			return fmt.Errorf("%w: asset #%d still has depreciation due in FY %d", ErrDepreciationOrder, a.ID, y)
		}
	}
	return nil
}

type DisposalInput struct {
	AssetID           int64  `json:"asset_id"`
	Date              string `json:"date"`
	ProceedsCents     int64  `json:"proceeds_cents"`
	ProceedsPostingID int64  `json:"proceeds_posting_id"`
	NonVATBankSale    bool   `json:"non_vat_bank_sale"`
	Reference         string `json:"reference"`
}

type DisposalResult struct {
	JournalEntryID int64 `json:"journal_entry_id"`
	CarryingCents  int64 `json:"carrying_cents"`
	GainLossCents  int64 `json:"gain_loss_cents"`
}

// DisposeAsset removes booked cost and accumulated depreciation, posting the
// current year's depreciation through the disposal month in the same entry.
func DisposeAsset(ctx context.Context, db *sql.DB, in DisposalInput, actor *int64) (DisposalResult, error) {
	in.Reference = strings.TrimSpace(in.Reference)
	date, err := time.Parse(time.DateOnly, in.Date)
	if err != nil || in.AssetID <= 0 || in.ProceedsCents < 0 || in.ProceedsPostingID < 0 || in.Reference == "" || len(in.Reference) > 1000 ||
		(in.ProceedsCents > 0 && (in.ProceedsPostingID > 0) == in.NonVATBankSale) ||
		(in.ProceedsCents == 0 && (in.ProceedsPostingID != 0 || in.NonVATBankSale)) {
		return DisposalResult{}, fmt.Errorf("%w: give a date, reference and either a booked proceeds posting or a VAT-free bank sale (neither for scrapping)", ErrInvalidAsset)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DisposalResult{}, err
	}
	defer tx.Rollback()
	if roleErr := ledger.RequireAdmin(ctx, tx, actor); roleErr != nil {
		return DisposalResult{}, roleErr
	}
	a, year, start, err := assetForDisposal(ctx, tx, in, date)
	if err != nil {
		return DisposalResult{}, err
	}
	stub := assetPeriodDepreciation(a, start, in.Date, in.Date)
	result := DisposalResult{CarryingCents: a.CostCents - a.PriorDepCents - stub}
	result.GainLossCents = in.ProceedsCents - result.CarryingCents
	lines, err := disposalLines(ctx, tx, in, a, result, stub)
	if err != nil {
		return DisposalResult{}, err
	}
	entry, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{Date: in.Date, Description: fmt.Sprintf("Asset disposal #%d: %s", a.ID, a.Name),
		SourceType: ledger.SourceAssetDisposal, SourceID: &a.ID, CreatedBy: actor, SupportReference: in.Reference, Lines: lines})
	if err != nil {
		return DisposalResult{}, err
	}
	result.JournalEntryID = entry
	if _, err := tx.ExecContext(ctx, `INSERT INTO asset_disposals
		(asset_id,journal_entry_id,proceeds_posting_id,proceeds_cents,carrying_cents,gain_loss_cents) VALUES (?,?,?,?,?,?)`,
		a.ID, entry, nullAssetID(in.ProceedsPostingID), in.ProceedsCents, result.CarryingCents, result.GainLossCents); err != nil {
		return DisposalResult{}, err
	}
	if stub > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO asset_depreciations (asset_id,fy_year,journal_entry_id,amount_cents,credit_account_id)
			VALUES (?,?,?,?,?)`, a.ID, year, entry, stub, nullAssetID(a.AccumulatedAccountID)); err != nil {
			return DisposalResult{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE assets SET disposed_date=? WHERE id=?`, in.Date, a.ID); err != nil {
		return DisposalResult{}, err
	}
	if err := ledger.WriteAudit(ctx, tx, actor, "asset_disposed", "assets", &a.ID,
		fmt.Sprintf("Entry %d, proceeds %d, carrying value %d, gain/loss %d: %s", entry, in.ProceedsCents, result.CarryingCents, result.GainLossCents, in.Reference)); err != nil {
		return DisposalResult{}, err
	}
	return result, tx.Commit()
}

func assetForDisposal(ctx context.Context, tx *sql.Tx, in DisposalInput, date time.Time) (AssetView, int, string, error) {
	company, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return AssetView{}, 0, "", err
	}
	year := tax.CurrentFinancialYear(date, company.FYStartMonth)
	start, end := tax.FinancialYearBounds(year, company.FYStartMonth)
	startDate := start.Format(time.DateOnly)
	assets, err := ListAssets(ctx, tx, year, startDate, end.Format(time.DateOnly))
	if err != nil {
		return AssetView{}, 0, "", err
	}
	for _, a := range assets {
		if a.ID != in.AssetID {
			continue
		}
		if a.DisposedDate != "" {
			return AssetView{}, 0, "", ErrAssetDisposed
		}
		if in.Date < max(a.AcquiredDate, a.OpeningDate) || a.AcquisitionPostingID == 0 && a.OpeningDate == "" {
			return AssetView{}, 0, "", fmt.Errorf("%w: disposal needs a booked acquisition or opening item on or before the disposal date", ErrInvalidAsset)
		}
		if err := ledger.CheckAssetRegisterDate(ctx, tx, in.Date); err != nil {
			return AssetView{}, 0, "", err
		}
		if a.DepreciatedForYear {
			return AssetView{}, 0, "", ledger.ErrAssetYearFrozen
		}
		if err := checkDepreciationOrder(ctx, tx, a, year, company.FYStartMonth); err != nil {
			return AssetView{}, 0, "", err
		}
		if err := checkAssetAccounts(ctx, tx, a.AccountID, a.DepreciationAccountID, a.AccumulatedAccountID); err != nil {
			return AssetView{}, 0, "", err
		}
		return a, year, startDate, nil
	}
	return AssetView{}, 0, "", ErrAssetNotFound
}

func disposalLines(ctx context.Context, q ledger.Querier, in DisposalInput, a AssetView, result DisposalResult, stub int64) ([]ledger.PostingInput, error) {
	var lines []ledger.PostingInput
	cost := a.CostCents - a.OpeningAccumulated
	var direct int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount_cents),0) FROM asset_depreciations WHERE asset_id=? AND credit_account_id IS NULL`, a.ID).Scan(&direct); err != nil {
		return nil, err
	}
	cost -= direct
	accumulated := a.PriorDepCents - a.OpeningAccumulated - direct
	if cost < 0 || accumulated < 0 || result.CarryingCents < 0 {
		return nil, fmt.Errorf("%w: reconcile historical acquisition and depreciation before disposal", ErrInvalidAsset)
	}
	if stub > 0 {
		lines = append(lines, depreciationLines(a, stub)...)
		if a.AccumulatedAccountID == 0 {
			cost -= stub
		} else {
			accumulated += stub
		}
	}
	if cost > 0 {
		lines = append(lines, ledger.PostingInput{AccountID: a.AccountID, CreditCents: cost})
	}
	if accumulated > 0 {
		lines = append(lines, ledger.PostingInput{AccountID: a.AccumulatedAccountID, DebitCents: accumulated})
	}
	if in.ProceedsCents > 0 {
		proceeds, err := disposalProceedsAccount(ctx, q, in)
		if err != nil {
			return nil, err
		}
		lines = append(lines, ledger.PostingInput{AccountID: proceeds, DebitCents: in.ProceedsCents})
	}
	if result.GainLossCents != 0 {
		code, role := "4900", ledger.RoleRevenue
		if result.GainLossCents < 0 {
			code, role = "6000", ledger.RoleExpense
		}
		acc, err := ledger.GetAccountByCode(ctx, q, code)
		if err != nil {
			return nil, err
		}
		if acc.Role != role || acc.Archived || acc.IsVATAccount {
			return nil, fmt.Errorf("%w: configure disposal gain/loss account %s", ledger.ErrAccountRole, code)
		}
		lines = append(lines, ledger.PostingInput{AccountID: acc.ID, DebitCents: max(-result.GainLossCents, 0), CreditCents: max(result.GainLossCents, 0)})
	}
	return lines, nil
}

func disposalProceedsAccount(ctx context.Context, q ledger.Querier, in DisposalInput) (int64, error) {
	if in.NonVATBankSale {
		bank, err := ledger.GetAccountByCode(ctx, q, "1910")
		if err != nil {
			return 0, err
		}
		if bank.Role != ledger.RoleBank || bank.Archived || bank.IsVATAccount {
			return 0, ledger.ErrAccountRole
		}
		return bank.ID, nil
	}
	var id int64
	err := q.QueryRowContext(ctx, `SELECT a.id FROM postings p JOIN accounts a ON a.id=p.account_id
		JOIN journal_entries j ON j.id=p.entry_id
		WHERE p.id=? AND p.credit_cents=? AND j.date=? AND j.reversed_by IS NULL
		AND j.source_type IN ('manual','sales_invoice') AND a.role IN ('sales','revenue') AND a.archived=0 AND a.is_vat_account=0
		AND NOT EXISTS(SELECT 1 FROM asset_disposals d WHERE d.proceeds_posting_id=p.id)
		AND NOT EXISTS(SELECT 1 FROM accrual_schedules s WHERE s.source_entry_id=j.id AND s.result_account_id=a.id)
		AND NOT EXISTS(SELECT 1 FROM sales_credit_notes c WHERE j.source_type='sales_invoice' AND c.invoice_id=j.source_id)`,
		in.ProceedsPostingID, in.ProceedsCents, in.Date).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: proceeds must be an unused and uncorrected net revenue posting for this amount and disposal date", ErrInvalidAsset)
	}
	return id, err
}
