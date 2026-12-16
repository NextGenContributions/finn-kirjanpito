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
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

var (
	// ErrInvalidAsset indicates invalid asset register input fields.
	ErrInvalidAsset = errors.New("invalid asset input")
	// ErrAssetNotFound indicates no asset matched the requested ID.
	ErrAssetNotFound = errors.New("asset not found")
	// ErrAssetHasDepreciations indicates an asset has posted depreciation history and cannot be deleted or structurally altered.
	ErrAssetHasDepreciations = errors.New("asset already has posted depreciations")
	// ErrAlreadyClosed indicates the financial year's closing entry has already been posted.
	ErrAlreadyClosed = errors.New("financial year closing entry already posted")
	// ErrNothingToClose indicates there are no P&L balances or prior 2090 balance to close.
	ErrNothingToClose = errors.New("no P&L or prior profit balances to close")
)

// Asset represents a fixed asset row in the assets register.
type Asset struct {
	ID                    int64  `json:"id"`
	Name                  string `json:"name"`
	AcquiredDate          string `json:"acquired_date"`
	CostCents             int64  `json:"cost_cents"`
	UsefulLifeYears       int    `json:"useful_life_years"`
	SalvageCents          int64  `json:"salvage_cents"`
	AccountID             int64  `json:"account_id"`
	DepreciationAccountID int64  `json:"depreciation_account_id"`
	DisposedDate          string `json:"disposed_date"`
	CreatedAt             string `json:"created_at"`
}

// AssetView enriches Asset with account labels, accumulated depreciation, planned year depreciation, and net book value.
type AssetView struct {
	Asset
	AccountCode        string `json:"account_code"`
	AccountFI          string `json:"account_fi"`
	AccountEN          string `json:"account_en"`
	DepAccountCode     string `json:"dep_account_code"`
	PriorDepCents      int64  `json:"prior_dep_cents"`
	YearDepCents       int64  `json:"year_dep_cents"` // posted if DepreciatedForYear, otherwise planned
	PlannedYearCents   int64  `json:"planned_year_cents"`
	NetBookValueCents  int64  `json:"net_book_value_cents"`
	DepreciatedForYear bool   `json:"depreciated_for_year"`
}

// AccountName returns the asset account name in lang.
func (a AssetView) AccountName(lang string) string {
	if lang == "fi" {
		return a.AccountFI
	}
	return a.AccountEN
}

// AssetInput holds validated fields for creating or updating an asset.
type AssetInput struct {
	Name                  string
	AcquiredDate          string
	CostCents             int64
	UsefulLifeYears       int
	SalvageCents          int64
	AccountID             int64
	DepreciationAccountID int64
	DisposedDate          string
}

// YearEndNotes holds PMA statutory notes confirmations for a financial year.
type YearEndNotes struct {
	Year                 int    `json:"year"`
	AccountingPrinciples string `json:"accounting_principles"`
	Commitments          string `json:"commitments"`
	RelatedPartyNotes    string `json:"related_party_notes"`
	AuditorNote          string `json:"auditor_note"`
	EmployeeAvg          int    `json:"employee_avg"`
	UpdatedAt            string `json:"updated_at"`
	Saved                bool   `json:"saved"`
}

// YearEndStatus captures the real-state ordered year-end checklist and deadlines for a financial year.
type YearEndStatus struct {
	Year                     int      `json:"year"`
	FYStartDate              string   `json:"fy_start_date"`
	FYEndDate                string   `json:"fy_end_date"`
	Due6B                    string   `json:"due_6b"`
	DuePRH                   string   `json:"due_prh"`
	MissingReceiptsCount     int      `json:"missing_receipts_count"`
	UnmatchedBankCount       int      `json:"unmatched_bank_count"`
	UnfiledVATCount          int      `json:"unfiled_vat_count"`
	ManualAccrualsCount      int      `json:"manual_accruals_count"`
	UndepreciatedAssetsCount int      `json:"undepreciated_assets_count"`
	ClosingDone              bool     `json:"closing_done"`
	ClosingEntryID           *int64   `json:"closing_entry_id"`
	NotesSaved               bool     `json:"notes_saved"`
	YearLocked               bool     `json:"year_locked"`
	Months                   []string `json:"months"`
}

// CreateAsset inserts a new fixed asset into the asset register.
func CreateAsset(ctx context.Context, db *sql.DB, in AssetInput, userID *int64) (int64, error) {
	norm, err := validateAssetInput(ctx, db, in)
	if err != nil {
		return 0, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create asset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var disp any
	if norm.DisposedDate != "" {
		disp = norm.DisposedDate
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO assets (
			name, acquired_date, cost_cents, useful_life_years, salvage_cents,
			account_id, depreciation_account_id, disposed_date, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		norm.Name, norm.AcquiredDate, norm.CostCents, norm.UsefulLifeYears, norm.SalvageCents,
		norm.AccountID, norm.DepreciationAccountID, disp, now,
	)
	if err != nil {
		return 0, fmt.Errorf("insert asset: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("asset last insert id: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "asset_created", "assets", &id, norm.Name); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit create asset: %w", err)
	}
	return id, nil
}

// UpdateAsset updates an asset in the register. Structural fields (cost, salvage, useful life, accounts)
// cannot be modified once depreciation entries have been posted for the asset.
func UpdateAsset(ctx context.Context, db *sql.DB, assetID int64, in AssetInput, userID *int64) error {
	norm, err := validateAssetInput(ctx, db, in)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update asset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := getAssetRow(ctx, tx, assetID)
	if err != nil {
		return err
	}

	var depCount int
	if scanErr := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM asset_depreciations WHERE asset_id = ?`, assetID).Scan(&depCount); scanErr != nil {
		return fmt.Errorf("count asset depreciations: %w", scanErr)
	}
	if depCount > 0 {
		if norm.CostCents != existing.CostCents ||
			norm.SalvageCents != existing.SalvageCents ||
			norm.UsefulLifeYears != existing.UsefulLifeYears ||
			norm.AccountID != existing.AccountID ||
			norm.DepreciationAccountID != existing.DepreciationAccountID ||
			norm.AcquiredDate != existing.AcquiredDate {
			return ErrAssetHasDepreciations
		}
	}

	var disp any
	if norm.DisposedDate != "" {
		disp = norm.DisposedDate
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE assets
		 SET name = ?, acquired_date = ?, cost_cents = ?, useful_life_years = ?, salvage_cents = ?,
		     account_id = ?, depreciation_account_id = ?, disposed_date = ?
		 WHERE id = ?`,
		norm.Name, norm.AcquiredDate, norm.CostCents, norm.UsefulLifeYears, norm.SalvageCents,
		norm.AccountID, norm.DepreciationAccountID, disp, assetID,
	); err != nil {
		return fmt.Errorf("update asset: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "asset_updated", "assets", &assetID, norm.Name); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update asset: %w", err)
	}
	return nil
}

// DeleteAsset removes an asset from the register if it has no posted depreciation entries.
func DeleteAsset(ctx context.Context, db *sql.DB, assetID int64, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete asset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := getAssetRow(ctx, tx, assetID)
	if err != nil {
		return err
	}
	var depCount int
	if scanErr := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM asset_depreciations WHERE asset_id = ?`, assetID).Scan(&depCount); scanErr != nil {
		return fmt.Errorf("count asset depreciations: %w", scanErr)
	}
	if depCount > 0 {
		return ErrAssetHasDepreciations
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM assets WHERE id = ?`, assetID); err != nil {
		return fmt.Errorf("delete asset: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "asset_deleted", "assets", &assetID, existing.Name); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete asset: %w", err)
	}
	return nil
}

// ListAssets returns all assets enriched with accumulated and planned/posted depreciation for fyYear.
func ListAssets(ctx context.Context, q ledger.Querier, fyYear int, fyStart, fyEnd string) ([]AssetView, error) {
	rows, err := q.QueryContext(
		ctx,
		`SELECT a.id, a.name, a.acquired_date, a.cost_cents, a.useful_life_years, a.salvage_cents,
		        a.account_id, a.depreciation_account_id, COALESCE(a.disposed_date, ''), a.created_at,
		        acc.code, acc.name_fi, acc.name_en, dacc.code,
		        COALESCE((SELECT SUM(ad.amount_cents) FROM asset_depreciations ad WHERE ad.asset_id = a.id AND ad.fy_year < ?), 0),
		        COALESCE((SELECT ad.amount_cents FROM asset_depreciations ad WHERE ad.asset_id = a.id AND ad.fy_year = ?), 0),
		        EXISTS (SELECT 1 FROM asset_depreciations ad WHERE ad.asset_id = a.id AND ad.fy_year = ?)
		 FROM assets a
		 JOIN accounts acc ON acc.id = a.account_id
		 JOIN accounts dacc ON dacc.id = a.depreciation_account_id
		 ORDER BY a.acquired_date ASC, a.id ASC`,
		fyYear, fyYear, fyYear,
	)
	if err != nil {
		return nil, fmt.Errorf("list assets: %w", err)
	}
	defer rows.Close()

	var out []AssetView
	for rows.Next() {
		var av AssetView
		var depDone int
		if scanErr := rows.Scan(
			&av.ID, &av.Name, &av.AcquiredDate, &av.CostCents, &av.UsefulLifeYears, &av.SalvageCents,
			&av.AccountID, &av.DepreciationAccountID, &av.DisposedDate, &av.CreatedAt,
			&av.AccountCode, &av.AccountFI, &av.AccountEN, &av.DepAccountCode,
			&av.PriorDepCents, &av.YearDepCents, &depDone,
		); scanErr != nil {
			return nil, fmt.Errorf("scan asset: %w", scanErr)
		}
		av.DepreciatedForYear = depDone == 1
		av.PlannedYearCents = CalcStraightLineDepreciation(
			av.CostCents, av.SalvageCents, av.UsefulLifeYears,
			av.AcquiredDate, av.DisposedDate, fyStart, fyEnd, av.PriorDepCents,
		)
		if !av.DepreciatedForYear {
			av.YearDepCents = av.PlannedYearCents
			av.NetBookValueCents = av.CostCents - av.PriorDepCents
		} else {
			av.NetBookValueCents = av.CostCents - av.PriorDepCents - av.YearDepCents
		}
		out = append(out, av)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate assets: %w", err)
	}
	return out, nil
}

// CalcStraightLineDepreciation computes straight-line annual depreciation in cents for [fyStart, fyEnd],
// pro-rated by whole/started months owned in the financial year and capped so net book value never
// drops below salvageCents.
func CalcStraightLineDepreciation(
	costCents, salvageCents int64,
	usefulLifeYears int,
	acquiredDate, disposedDate, fyStart, fyEnd string,
	priorAccumulated int64,
) int64 {
	if usefulLifeYears <= 0 {
		return 0
	}
	depreciable := costCents - salvageCents
	if depreciable <= 0 {
		return 0
	}
	remaining := depreciable - priorAccumulated
	if remaining <= 0 {
		return 0
	}

	acq, err := time.Parse("2006-01-02", strings.TrimSpace(acquiredDate))
	if err != nil {
		return 0
	}
	start, err := time.Parse("2006-01-02", strings.TrimSpace(fyStart))
	if err != nil {
		return 0
	}
	end, err := time.Parse("2006-01-02", strings.TrimSpace(fyEnd))
	if err != nil {
		return 0
	}
	if acq.After(end) {
		return 0
	}

	var hasDisp bool
	var disp time.Time
	if strings.TrimSpace(disposedDate) != "" {
		disp, err = time.Parse("2006-01-02", strings.TrimSpace(disposedDate))
		if err != nil {
			return 0
		}
		if !disp.After(start) {
			return 0
		}
		hasDisp = true
	}

	activeMonths := 0
	for i := 0; i < 12; i++ {
		mStart := start.AddDate(0, i, 0)
		mEnd := mStart.AddDate(0, 1, -1)
		if acq.After(mEnd) {
			continue
		}
		if hasDisp && disp.Before(mStart) {
			continue
		}
		activeMonths++
	}
	if activeMonths == 0 {
		return 0
	}

	annual := halfUpDiv(depreciable, int64(usefulLifeYears))
	dep := annual
	if activeMonths < 12 {
		dep = halfUpDiv(annual*int64(activeMonths), 12)
	}
	if dep > remaining {
		dep = remaining
	} else if activeMonths == 12 && remaining > dep && remaining-dep < int64(usefulLifeYears) {
		// Clear final-year sub-euro integer rounding remainder so asset reaches exact salvage.
		dep = remaining
	}
	return dep
}

// PostYearEndDepreciation posts one journal entry per active asset that has not yet been depreciated
// for fyYear: Dr depreciation_account (8000) / Cr asset_account (1230|1250).
// Idempotent per (asset_id, fy_year) via asset_depreciations.
func PostYearEndDepreciation(ctx context.Context, db *sql.DB, fyYear int, userID *int64) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin post depreciation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	locked, err := IsYearLocked(ctx, tx, fyYear)
	if err != nil {
		return 0, err
	}
	if locked {
		return 0, fmt.Errorf("%w: year %d", ledger.ErrPeriodLocked, fyYear)
	}

	comp, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return 0, err
	}
	fyStart, fyEnd := tax.FinancialYearBounds(fyYear, comp.FYStartMonth)
	fyStartStr := fyStart.Format("2006-01-02")
	fyEndStr := fyEnd.Format("2006-01-02")

	assets, err := ListAssets(ctx, tx, fyYear, fyStartStr, fyEndStr)
	if err != nil {
		return 0, err
	}

	postedCount := 0
	for _, a := range assets {
		if a.DepreciatedForYear {
			continue
		}
		amount := a.PlannedYearCents
		if amount <= 0 {
			continue
		}
		srcID := a.ID
		entryID, postErr := ledger.PostEntry(ctx, tx, ledger.EntryInput{
			Date:        fyEndStr,
			Description: fmt.Sprintf("Depreciation %d — %s", fyYear, a.Name),
			SourceType:  "depreciation",
			SourceID:    &srcID,
			CreatedBy:   userID,
			Lines: []ledger.PostingInput{
				{AccountID: a.DepreciationAccountID, DebitCents: amount, Description: a.Name},
				{AccountID: a.AccountID, CreditCents: amount, Description: a.Name},
			},
		})
		if postErr != nil {
			return 0, postErr
		}

		if _, insErr := tx.ExecContext(
			ctx,
			`INSERT INTO asset_depreciations (asset_id, fy_year, journal_entry_id, amount_cents)
			 VALUES (?, ?, ?, ?)`,
			a.ID, fyYear, entryID, amount,
		); insErr != nil {
			return 0, fmt.Errorf("record asset depreciation (%d, %d): %w", a.ID, fyYear, insErr)
		}
		postedCount++
	}

	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_depreciation_posted", "asset_depreciations", nil, fmt.Sprintf("FY %d (%d assets)", fyYear, postedCount)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit post depreciation: %w", err)
	}
	return postedCount, nil
}

// PostYearEndClosing posts the year-end closing entry for fyYear:
//  1. Transfers any prior-year balance in 2090 (Tilikauden voitto) to 2080 (Edellisten tilikausien voitto).
//  2. Zeroes all P&L accounts (4xxx-9xxx / income & expense) for the FY into 2090.
//
// Protected by year_closings(year) so it can only run once per financial year.
func PostYearEndClosing(ctx context.Context, db *sql.DB, fyYear int, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin year closing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existingID int64
	err = tx.QueryRowContext(ctx, `SELECT journal_entry_id FROM year_closings WHERE year = ?`, fyYear).Scan(&existingID)
	if err == nil {
		return 0, ErrAlreadyClosed
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("check year_closings %d: %w", fyYear, err)
	}

	locked, err := IsYearLocked(ctx, tx, fyYear)
	if err != nil {
		return 0, err
	}
	if locked {
		return 0, fmt.Errorf("%w: year %d", ledger.ErrPeriodLocked, fyYear)
	}

	comp, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return 0, err
	}
	fyStart, fyEnd := tax.FinancialYearBounds(fyYear, comp.FYStartMonth)
	fyStartStr := fyStart.Format("2006-01-02")
	fyEndStr := fyEnd.Format("2006-01-02")

	acc2080, err := ledger.GetAccountByCode(ctx, tx, "2080")
	if err != nil {
		return 0, err
	}
	acc2090, err := ledger.GetAccountByCode(ctx, tx, "2090")
	if err != nil {
		return 0, err
	}

	var lines []ledger.PostingInput

	// 1. Move prior-year 2090 balance to 2080 retained earnings.
	var prior2090 int64
	if scanErr := tx.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0)
		 FROM postings p
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE p.account_id = ? AND j.date <= ?`,
		acc2090.ID, fyEndStr,
	).Scan(&prior2090); scanErr != nil {
		return 0, fmt.Errorf("query prior 2090 balance: %w", scanErr)
	}
	if prior2090 > 0 {
		lines = append(lines,
			ledger.PostingInput{AccountID: acc2090.ID, DebitCents: prior2090, Description: "Prior year profit transfer to 2080"},
			ledger.PostingInput{AccountID: acc2080.ID, CreditCents: prior2090, Description: "Retained earnings from prior year (2090)"},
		)
	} else if prior2090 < 0 {
		absLoss := -prior2090
		lines = append(lines,
			ledger.PostingInput{AccountID: acc2080.ID, DebitCents: absLoss, Description: "Retained loss from prior year (2090)"},
			ledger.PostingInput{AccountID: acc2090.ID, CreditCents: absLoss, Description: "Prior year loss transfer to 2080"},
		)
	}

	// 2. Zero all P&L accounts (4xxx-9xxx) in [fyStartStr, fyEndStr] into 2090.
	rows, err := tx.QueryContext(
		ctx,
		`SELECT a.id, a.code,
		        COALESCE(SUM(p.debit_cents), 0) AS debit_cents,
		        COALESCE(SUM(p.credit_cents), 0) AS credit_cents
		 FROM accounts a
		 JOIN postings p ON p.account_id = a.id
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE a.type IN ('income', 'expense')
		   AND j.date >= ? AND j.date <= ?
		 GROUP BY a.id
		 HAVING debit_cents != credit_cents
		 ORDER BY a.code ASC`,
		fyStartStr, fyEndStr,
	)
	if err != nil {
		return 0, fmt.Errorf("query P&L balances for closing: %w", err)
	}
	defer rows.Close()

	var currentProfit int64
	for rows.Next() {
		var accID, debit, credit int64
		var code string
		if scanErr := rows.Scan(&accID, &code, &debit, &credit); scanErr != nil {
			return 0, fmt.Errorf("scan P&L closing row: %w", scanErr)
		}
		if credit > debit {
			diff := credit - debit
			currentProfit += diff
			lines = append(lines, ledger.PostingInput{
				AccountID:   accID,
				DebitCents:  diff,
				Description: fmt.Sprintf("Close %s for FY %d", code, fyYear),
			})
		} else {
			diff := debit - credit
			currentProfit -= diff
			lines = append(lines, ledger.PostingInput{
				AccountID:   accID,
				CreditCents: diff,
				Description: fmt.Sprintf("Close %s for FY %d", code, fyYear),
			})
		}
	}
	if rowErr := rows.Err(); rowErr != nil {
		return 0, fmt.Errorf("iterate P&L closing rows: %w", rowErr)
	}

	if currentProfit > 0 {
		lines = append(lines, ledger.PostingInput{
			AccountID:   acc2090.ID,
			CreditCents: currentProfit,
			Description: fmt.Sprintf("Profit for FY %d", fyYear),
		})
	} else if currentProfit < 0 {
		lines = append(lines, ledger.PostingInput{
			AccountID:   acc2090.ID,
			DebitCents:  -currentProfit,
			Description: fmt.Sprintf("Loss for FY %d", fyYear),
		})
	}

	if len(lines) < 2 {
		return 0, ErrNothingToClose
	}

	fyYear64 := int64(fyYear)
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        fyEndStr,
		Description: fmt.Sprintf("Year-end closing entry %d", fyYear),
		SourceType:  "year_closing",
		SourceID:    &fyYear64,
		CreatedBy:   userID,
		Lines:       lines,
	})
	if err != nil {
		return 0, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO year_closings (year, journal_entry_id, closed_at, closed_by) VALUES (?, ?, ?, ?)`,
		fyYear, entryID, now, userID,
	); err != nil {
		return 0, fmt.Errorf("insert year_closings: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_closing_posted", "year_closings", &fyYear64, fmt.Sprintf("FY %d -> entry #%d", fyYear, entryID)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit year closing: %w", err)
	}
	return entryID, nil
}

// LockYear locks all 12 calendar months of financial year fyYear, records a year_locks row,
// and marks all journal entries within the FY as locked=1.
func LockYear(ctx context.Context, db *sql.DB, fyYear int, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin lock year: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	comp, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return err
	}
	fyStart, fyEnd := tax.FinancialYearBounds(fyYear, comp.FYStartMonth)

	for i := 0; i < 12; i++ {
		period := fyStart.AddDate(0, i, 0).Format("2006-01")
		if lockErr := ledger.LockPeriod(ctx, tx, period, "yearend", userID); lockErr != nil {
			return lockErr
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO year_locks (year, locked_at, locked_by) VALUES (?, ?, ?)`,
		fyYear, now, userID,
	); err != nil {
		return fmt.Errorf("insert year_locks: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE journal_entries SET locked = 1 WHERE date >= ? AND date <= ?`,
		fyStart.Format("2006-01-02"), fyEnd.Format("2006-01-02"),
	); err != nil {
		return fmt.Errorf("lock journal entries for FY %d: %w", fyYear, err)
	}

	fyYear64 := int64(fyYear)
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_locked", "year_locks", &fyYear64, fmt.Sprintf("FY %d locked", fyYear)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit lock year: %w", err)
	}
	return nil
}

// IsYearLocked reports whether year_locks contains fyYear.
func IsYearLocked(ctx context.Context, q ledger.Querier, fyYear int) (bool, error) {
	var exists int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM year_locks WHERE year = ? LIMIT 1`, fyYear).Scan(&exists)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("check year_locks %d: %w", fyYear, err)
	}
	return true, nil
}

// GetYearEndNotes returns stored PMA notes for fyYear, or defaults if not yet saved.
func GetYearEndNotes(ctx context.Context, q ledger.Querier, fyYear int) (YearEndNotes, error) {
	var n YearEndNotes
	err := q.QueryRowContext(
		ctx,
		`SELECT year, accounting_principles, commitments, related_party_notes, auditor_note, employee_avg, updated_at
		 FROM year_end_notes WHERE year = ?`,
		fyYear,
	).Scan(&n.Year, &n.AccountingPrinciples, &n.Commitments, &n.RelatedPartyNotes, &n.AuditorNote, &n.EmployeeAvg, &n.UpdatedAt)
	if err == nil {
		n.Saved = true
		return n, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return YearEndNotes{}, fmt.Errorf("get year_end_notes %d: %w", fyYear, err)
	}

	var empCount int
	_ = q.QueryRowContext(ctx, `SELECT employee_count FROM company WHERE id = 1`).Scan(&empCount)
	return YearEndNotes{
		Year:                 fyYear,
		AccountingPrinciples: "Micro-enterprise provisions (PMA, 1753/2015); fixed assets depreciated straight-line over useful life.",
		Commitments:          "None.",
		RelatedPartyNotes:    "No loans or guarantees granted to shareholders or management.",
		AuditorNote:          "No statutory auditor appointed (audit exemption thresholds per Auditing Act 1141/2015 Ch. 2 § 2).",
		EmployeeAvg:          empCount,
		Saved:                false,
	}, nil
}

// SaveYearEndNotes inserts or updates PMA notes for fyYear.
func SaveYearEndNotes(ctx context.Context, db *sql.DB, in YearEndNotes, userID *int64) error {
	if in.EmployeeAvg < 0 {
		return fmt.Errorf("%w: employee count cannot be negative", ErrInvalidAsset)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save year_end_notes: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO year_end_notes (
			year, accounting_principles, commitments, related_party_notes, auditor_note, employee_avg, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(year) DO UPDATE SET
			accounting_principles = excluded.accounting_principles,
			commitments = excluded.commitments,
			related_party_notes = excluded.related_party_notes,
			auditor_note = excluded.auditor_note,
			employee_avg = excluded.employee_avg,
			updated_at = excluded.updated_at`,
		in.Year,
		strings.TrimSpace(in.AccountingPrinciples),
		strings.TrimSpace(in.Commitments),
		strings.TrimSpace(in.RelatedPartyNotes),
		strings.TrimSpace(in.AuditorNote),
		in.EmployeeAvg,
		now,
	); err != nil {
		return fmt.Errorf("upsert year_end_notes: %w", err)
	}

	fyYear64 := int64(in.Year)
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_notes_saved", "year_end_notes", &fyYear64, fmt.Sprintf("FY %d", in.Year)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save year_end_notes: %w", err)
	}
	return nil
}

// GetYearEndStatus builds the real-state ordered year-end checklist for fyYear.
func GetYearEndStatus(ctx context.Context, q ledger.Querier, fyYear int) (YearEndStatus, error) {
	comp, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return YearEndStatus{}, err
	}
	fyStart, fyEnd := tax.FinancialYearBounds(fyYear, comp.FYStartMonth)
	fyStartStr := fyStart.Format("2006-01-02")
	fyEndStr := fyEnd.Format("2006-01-02")

	months := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		months = append(months, fyStart.AddDate(0, i, 0).Format("2006-01"))
	}

	st := YearEndStatus{
		Year:        fyYear,
		FYStartDate: fyStartStr,
		FYEndDate:   fyEndStr,
		Due6B:       tax.Form6BDueDate(fyEnd).Format("2006-01-02"),
		DuePRH:      tax.PRHDueDate(fyEnd).Format("2006-01-02"),
		Months:      months,
	}

	if scanErr := q.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM purchase_invoices WHERE status != 'reversed' AND voucher_id IS NULL AND date >= ? AND date <= ?`,
		fyStartStr, fyEndStr,
	).Scan(&st.MissingReceiptsCount); scanErr != nil {
		return YearEndStatus{}, fmt.Errorf("count missing receipts: %w", scanErr)
	}

	if scanErr := q.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM bank_transactions WHERE matched_type = '' AND date >= ? AND date <= ?`,
		fyStartStr, fyEndStr,
	).Scan(&st.UnmatchedBankCount); scanErr != nil {
		return YearEndStatus{}, fmt.Errorf("count unmatched bank rows: %w", scanErr)
	}

	if comp.VATRegistered {
		years := []int{fyStart.Year()}
		if fyEnd.Year() != fyStart.Year() {
			years = append(years, fyEnd.Year())
		}
		now := time.Now().UTC()
		periods, pErr := comp.Periods(years, now)
		if pErr != nil {
			return YearEndStatus{}, pErr
		}
		for _, p := range periods {
			start, end := comp.ReturnBounds(p)
			if end < fyStartStr || start > fyEndStr {
				continue
			}
			sum, cErr := vat.ComputeReturn(ctx, q, p, now)
			if cErr != nil {
				return YearEndStatus{}, cErr
			}
			if !sum.IsFiled {
				st.UnfiledVATCount++
			}
		}
	}

	_ = q.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM journal_entries WHERE source_type = 'manual' AND date >= ? AND date <= ?`,
		fyStartStr, fyEndStr,
	).Scan(&st.ManualAccrualsCount)

	assets, err := ListAssets(ctx, q, fyYear, fyStartStr, fyEndStr)
	if err != nil {
		return YearEndStatus{}, err
	}
	for _, a := range assets {
		if !a.DepreciatedForYear && a.PlannedYearCents > 0 {
			st.UndepreciatedAssetsCount++
		}
	}

	var closingJEID int64
	if scanErr := q.QueryRowContext(ctx, `SELECT journal_entry_id FROM year_closings WHERE year = ?`, fyYear).Scan(&closingJEID); scanErr == nil {
		st.ClosingDone = true
		st.ClosingEntryID = &closingJEID
	}

	var notesExists int
	if scanErr := q.QueryRowContext(ctx, `SELECT 1 FROM year_end_notes WHERE year = ? LIMIT 1`, fyYear).Scan(&notesExists); scanErr == nil {
		st.NotesSaved = true
	}

	st.YearLocked, err = IsYearLocked(ctx, q, fyYear)
	if err != nil {
		return YearEndStatus{}, err
	}
	return st, nil
}

func validateAssetInput(ctx context.Context, q ledger.Querier, in AssetInput) (AssetInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.AcquiredDate = strings.TrimSpace(in.AcquiredDate)
	in.DisposedDate = strings.TrimSpace(in.DisposedDate)
	if in.Name == "" || in.CostCents <= 0 || in.SalvageCents < 0 || in.SalvageCents > in.CostCents || in.UsefulLifeYears <= 0 {
		return AssetInput{}, ErrInvalidAsset
	}
	acq, err := time.Parse("2006-01-02", in.AcquiredDate)
	if err != nil {
		return AssetInput{}, fmt.Errorf("%w: invalid acquired date", ErrInvalidAsset)
	}
	if in.DisposedDate != "" {
		disp, dispErr := time.Parse("2006-01-02", in.DisposedDate)
		if dispErr != nil || disp.Before(acq) {
			return AssetInput{}, fmt.Errorf("%w: invalid disposed date", ErrInvalidAsset)
		}
	}
	acc, err := ledger.GetAccountByID(ctx, q, in.AccountID)
	if err != nil || acc.Type != "asset" {
		return AssetInput{}, fmt.Errorf("%w: invalid asset account", ErrInvalidAsset)
	}
	if in.DepreciationAccountID == 0 {
		acc8000, aErr := ledger.GetAccountByCode(ctx, q, "8000")
		if aErr != nil {
			return AssetInput{}, aErr
		}
		in.DepreciationAccountID = acc8000.ID
	} else {
		dacc, dErr := ledger.GetAccountByID(ctx, q, in.DepreciationAccountID)
		if dErr != nil || dacc.Type != "expense" {
			return AssetInput{}, fmt.Errorf("%w: invalid depreciation account", ErrInvalidAsset)
		}
	}
	return in, nil
}

func getAssetRow(ctx context.Context, q ledger.Querier, id int64) (Asset, error) {
	var a Asset
	err := q.QueryRowContext(
		ctx,
		`SELECT id, name, acquired_date, cost_cents, useful_life_years, salvage_cents,
		        account_id, depreciation_account_id, COALESCE(disposed_date, ''), created_at
		 FROM assets WHERE id = ?`,
		id,
	).Scan(
		&a.ID, &a.Name, &a.AcquiredDate, &a.CostCents, &a.UsefulLifeYears, &a.SalvageCents,
		&a.AccountID, &a.DepreciationAccountID, &a.DisposedDate, &a.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Asset{}, ErrAssetNotFound
		}
		return Asset{}, fmt.Errorf("get asset %d: %w", id, err)
	}
	return a, nil
}

func halfUpDiv(num, den int64) int64 {
	if den <= 0 {
		return 0
	}
	if num >= 0 {
		return (num + den/2) / den
	}
	return -((-num + den/2) / den)
}
