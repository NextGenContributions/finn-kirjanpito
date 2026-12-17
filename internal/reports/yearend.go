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
	// ErrNothingToClose indicates there are no P&L balances or prior 2090 balance to close.
	ErrNothingToClose = errors.New("no P&L or prior profit balances to close")
	// ErrClosingRequired indicates a year with balances to close cannot be sealed before its closing entry is posted.
	ErrClosingRequired = errors.New("post the year-end closing entry before sealing the financial year")
	// ErrClosingStale indicates the posted closing no longer zeroes the year's P&L and must be reopened and posted again.
	ErrClosingStale = errors.New("the posted closing entry no longer zeroes the year's P&L; reopen the closing and close again")
	ErrPriorPLOpen  = errors.New("prior-period profit and loss accounts are still open; close earlier years first")
	// ErrDormantAttestationRequired indicates a year with nothing to close needs a written dormant-year attestation to be sealed.
	ErrDormantAttestationRequired = errors.New("a dormant-year attestation is required to seal a year with nothing to close")
	// ErrNotClosed indicates the financial year has no posted closing entry.
	ErrNotClosed = errors.New("financial year has no posted closing entry")
	// ErrYearNotSealed indicates the financial year is not sealed.
	ErrYearNotSealed = errors.New("financial year is not sealed")
	// ErrLaterYearClosed indicates a later financial year's closing depends on this year's result.
	ErrLaterYearClosed = errors.New("a later financial year is already closed; reopen it first")
	// ErrDepreciationNotFound indicates the entry is not a recorded asset depreciation.
	ErrDepreciationNotFound = errors.New("journal entry is not a recorded asset depreciation")
	ErrYearSchedulesPending = errors.New("post due accruals and fixed asset depreciation before closing the financial year")
)

// SealInput documents a financial-year seal. DormantAttestation is required,
// and only accepted, when the year has nothing to close. ReviewDigest names
// the statements pack the preparer reviewed (BuildStatementPack); the seal is
// refused when the pack changed since. The sign-off fields are frozen with
// the statement version.
type SealInput struct {
	Note               string
	DormantAttestation string
	ReviewDigest       string
	Preparer           string
	Signatories        string
	BoardApprovedOn    string
	Audited            bool
	AuditorName        string
	AuditorReportOn    string
}

// SealResult identifies the statement version frozen by a seal.
type SealResult struct {
	VersionID int64  `json:"version_id"`
	Version   int    `json:"version"`
	PackHash  string `json:"pack_hash"`
	// AlreadySealed is set when the year was sealed before the call.
	AlreadySealed bool `json:"already_sealed"`
}

// YearSeal is the active seal of a financial year.
type YearSeal struct {
	SealedAt           string `json:"sealed_at"`
	SealedBy           string `json:"sealed_by"`
	Note               string `json:"note"`
	DormantAttestation string `json:"dormant_attestation"`
	ClosingEntryID     *int64 `json:"closing_entry_id"`
}

// Asset represents a fixed asset row in the assets register.
type Asset struct {
	ID                    int64  `json:"id"`
	Name                  string `json:"name"`
	Category              string `json:"category"`
	Method                string `json:"method"`
	AcquiredDate          string `json:"acquired_date"`
	CostCents             int64  `json:"cost_cents"`
	UsefulLifeYears       int    `json:"useful_life_years"`
	SalvageCents          int64  `json:"salvage_cents"`
	AccountID             int64  `json:"account_id"`
	DepreciationAccountID int64  `json:"depreciation_account_id"`
	AccumulatedAccountID  int64  `json:"accumulated_account_id"`
	AcquisitionPostingID  int64  `json:"acquisition_posting_id"`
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
	AccumulatedCode    string `json:"accumulated_account_code"`
	OpeningDate        string `json:"opening_date,omitempty"`
	OpeningAccumulated int64  `json:"opening_accumulated_cents,omitempty"`
	LegacyDirectCents  int64  `json:"direct_depreciation_cents,omitempty"`
	DisposalEntryID    *int64 `json:"disposal_entry_id,omitempty"`
	DisposalProceeds   int64  `json:"disposal_proceeds_cents,omitempty"`
	DisposalCarrying   int64  `json:"disposal_carrying_cents,omitempty"`
	DisposalGainLoss   int64  `json:"disposal_gain_loss_cents,omitempty"`
	PriorDepCents      int64  `json:"prior_dep_cents"`
	YearDepCents       int64  `json:"year_dep_cents"` // posted if DepreciatedForYear, otherwise planned
	PlannedYearCents   int64  `json:"planned_year_cents"`
	NetBookValueCents  int64  `json:"net_book_value_cents"`
	DepreciatedForYear bool   `json:"depreciated_for_year"`
	YearDepEntryID     *int64 `json:"year_dep_entry_id"`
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
	Category              string
	Method                string
	AcquiredDate          string
	CostCents             int64
	UsefulLifeYears       int
	SalvageCents          int64
	AccountID             int64
	DepreciationAccountID int64
	AccumulatedAccountID  int64
	AcquisitionPostingID  int64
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
	Year                     int       `json:"year"`
	FYStartDate              string    `json:"fy_start_date"`
	FYEndDate                string    `json:"fy_end_date"`
	Due6B                    string    `json:"due_6b"`
	DuePRH                   string    `json:"due_prh"`
	MissingReceiptsCount     int       `json:"missing_receipts_count"`
	UnmatchedBankCount       int       `json:"unmatched_bank_count"`
	UnfiledVATCount          int       `json:"unfiled_vat_count"`
	ManualAccrualsCount      int       `json:"manual_accruals_count"`
	PendingAccrualPeriods    int       `json:"pending_accrual_periods"`
	UndepreciatedAssetsCount int       `json:"undepreciated_assets_count"`
	ClosingDone              bool      `json:"closing_done"`
	ClosingEntryID           *int64    `json:"closing_entry_id"`
	ClosingStale             bool      `json:"closing_stale"`
	NothingToClose           bool      `json:"nothing_to_close"`
	NotesSaved               bool      `json:"notes_saved"`
	YearLocked               bool      `json:"year_locked"`
	Seal                     *YearSeal `json:"seal"`
	Months                   []string  `json:"months"`
}

// CreateAsset inserts a new fixed asset into the asset register.
func CreateAsset(ctx context.Context, db *sql.DB, in AssetInput, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create asset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return 0, roleErr
	}
	norm, err := validateAssetInput(ctx, tx, in, Asset{})
	if err != nil {
		return 0, err
	}
	if freezeErr := ledger.CheckAssetRegisterDate(ctx, tx, norm.AcquiredDate); freezeErr != nil {
		return 0, freezeErr
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO assets (
			name, acquired_date, cost_cents, useful_life_years, salvage_cents,
			account_id, depreciation_account_id, created_at, category, accumulated_account_id, acquisition_posting_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		norm.Name, norm.AcquiredDate, norm.CostCents, norm.UsefulLifeYears, norm.SalvageCents,
		norm.AccountID, norm.DepreciationAccountID, now, norm.Category, norm.AccumulatedAccountID, nullAssetID(norm.AcquisitionPostingID),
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
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update asset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return roleErr
	}
	existing, err := getAssetRow(ctx, tx, assetID)
	if err != nil {
		return err
	}
	norm, err := validateAssetInput(ctx, tx, in, existing)
	if err != nil {
		return err
	}
	structural := norm.CostCents != existing.CostCents || norm.SalvageCents != existing.SalvageCents ||
		norm.UsefulLifeYears != existing.UsefulLifeYears || norm.AccountID != existing.AccountID ||
		norm.DepreciationAccountID != existing.DepreciationAccountID || norm.AccumulatedAccountID != existing.AccumulatedAccountID ||
		norm.AcquisitionPostingID != existing.AcquisitionPostingID || norm.AcquiredDate != existing.AcquiredDate
	if structural {
		frozen, err := assetHasHistory(ctx, tx, assetID)
		if err != nil {
			return err
		}
		if frozen || existing.DisposedDate != "" {
			return ErrAssetHasDepreciations
		}
		if err := ledger.CheckAssetRegisterDate(ctx, tx, min(existing.AcquiredDate, norm.AcquiredDate)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE assets
		 SET name = ?, acquired_date = ?, cost_cents = ?, useful_life_years = ?, salvage_cents = ?,
		     account_id = ?, depreciation_account_id = ?, category = ?, accumulated_account_id = ?, acquisition_posting_id = ?
		 WHERE id = ?`,
		norm.Name, norm.AcquiredDate, norm.CostCents, norm.UsefulLifeYears, norm.SalvageCents,
		norm.AccountID, norm.DepreciationAccountID, norm.Category, nullAssetID(norm.AccumulatedAccountID), nullAssetID(norm.AcquisitionPostingID), assetID,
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

	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return roleErr
	}
	existing, err := getAssetRow(ctx, tx, assetID)
	if err != nil {
		return err
	}
	frozen, err := assetHasHistory(ctx, tx, assetID)
	if err != nil {
		return err
	}
	if frozen || existing.DisposedDate != "" {
		return ErrAssetHasDepreciations
	}
	if err := ledger.CheckAssetRegisterDate(ctx, tx, existing.AcquiredDate); err != nil {
		return err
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
		        a.category, COALESCE(a.accumulated_account_id,0), COALESCE(a.acquisition_posting_id,0),
		        acc.code, acc.name_fi, acc.name_en, dacc.code, COALESCE(cacc.code,''),
		        COALESCE(o.cutover_date,''), a.opening_accumulated_cents, disp.journal_entry_id,
		        COALESCE(disp.proceeds_cents,0), COALESCE(disp.carrying_cents,0), COALESCE(disp.gain_loss_cents,0),
		        COALESCE((SELECT SUM(ad.amount_cents) FROM asset_depreciations ad
		          WHERE ad.asset_id=a.id AND ad.fy_year<=? AND ad.credit_account_id IS NULL),0),
		        a.opening_accumulated_cents + COALESCE((SELECT SUM(ad.amount_cents) FROM asset_depreciations ad WHERE ad.asset_id = a.id AND ad.fy_year < ?), 0),
		        COALESCE((SELECT ad.amount_cents FROM asset_depreciations ad WHERE ad.asset_id = a.id AND ad.fy_year = ?), 0),
		        EXISTS (SELECT 1 FROM asset_depreciations ad WHERE ad.asset_id = a.id AND ad.fy_year = ?),
		        (SELECT ad.journal_entry_id FROM asset_depreciations ad WHERE ad.asset_id = a.id AND ad.fy_year = ?)
		 FROM assets a
		 JOIN accounts acc ON acc.id = a.account_id
		 JOIN accounts dacc ON dacc.id = a.depreciation_account_id
		 LEFT JOIN accounts cacc ON cacc.id = a.accumulated_account_id
		 LEFT JOIN opening_balances o ON o.id = a.opening_id
		 LEFT JOIN asset_disposals disp ON disp.asset_id = a.id
		 ORDER BY a.acquired_date ASC, a.id ASC`,
		fyYear, fyYear, fyYear, fyYear, fyYear,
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
			&av.Category, &av.AccumulatedAccountID, &av.AcquisitionPostingID,
			&av.AccountCode, &av.AccountFI, &av.AccountEN, &av.DepAccountCode, &av.AccumulatedCode,
			&av.OpeningDate, &av.OpeningAccumulated, &av.DisposalEntryID, &av.DisposalProceeds, &av.DisposalCarrying, &av.DisposalGainLoss,
			&av.LegacyDirectCents,
			&av.PriorDepCents, &av.YearDepCents, &depDone, &av.YearDepEntryID,
		); scanErr != nil {
			return nil, fmt.Errorf("scan asset: %w", scanErr)
		}
		av.Method = AssetStraightLine
		av.DepreciatedForYear = depDone == 1
		if !av.DepreciatedForYear {
			av.PlannedYearCents = assetPeriodDepreciation(av, fyStart, fyEnd, av.DisposedDate)
			av.YearDepCents = av.PlannedYearCents
			av.NetBookValueCents = av.CostCents - av.PriorDepCents
		} else {
			av.PlannedYearCents = av.YearDepCents
			av.NetBookValueCents = av.CostCents - av.PriorDepCents - av.YearDepCents
		}
		if av.AcquiredDate > fyEnd || av.OpeningDate > fyEnd || av.DisposalEntryID != nil && av.DisposedDate <= fyEnd {
			av.NetBookValueCents = 0
		}
		out = append(out, av)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate assets: %w", err)
	}
	return out, nil
}

// CalcStraightLineDepreciation uses started months of useful life. Differences
// of rounded cumulative amounts allocate the rounding cents within that life.
func CalcStraightLineDepreciation(
	costCents, salvageCents int64,
	usefulLifeYears int,
	acquiredDate, disposedDate, fyStart, fyEnd string,
	priorAccumulated int64,
) int64 {
	if usefulLifeYears <= 0 || usefulLifeYears > 1000 {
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
	start = maxDate(start, acq)
	if strings.TrimSpace(disposedDate) != "" {
		disp, err := time.Parse("2006-01-02", strings.TrimSpace(disposedDate))
		if err != nil {
			return 0
		}
		if disp.Before(end) {
			end = disp
		}
	}
	if end.Before(start) {
		return 0
	}
	monthIndex := func(d time.Time) int64 { return int64(d.Year()*12 + int(d.Month())) }
	life := int64(usefulLifeYears) * 12
	first := min(monthIndex(start)-monthIndex(acq), life)
	last := min(monthIndex(end)-monthIndex(acq)+1, life)
	if first < life && last == life {
		// Legacy and opening balances may have used a different rounding plan.
		return remaining
	}
	allocated := func(age int64) int64 {
		return depreciable/life*age + (depreciable%life*age+life/2)/life
	}
	return min(remaining, allocated(last)-allocated(first))
}

func maxDate(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// PostYearEndDepreciation posts one journal entry for all due assets and freezes
// the year's register calculation until the controlled reversal of that entry.
func PostYearEndDepreciation(ctx context.Context, db *sql.DB, fyYear int, userID *int64) (int, error) {
	if fyYear < 1990 || fyYear > 2200 {
		return 0, ledger.ErrInvalidDate
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin post depreciation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return 0, roleErr
	}
	var batch bool
	if scanErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM asset_depreciation_batches WHERE fy_year=?)`, fyYear).Scan(&batch); scanErr != nil {
		return 0, scanErr
	}
	if batch {
		return 0, nil
	}
	if ensureYearNotSealedErr := ensureYearNotSealed(ctx, tx, fyYear); ensureYearNotSealedErr != nil {
		return 0, ensureYearNotSealedErr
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

	var due []AssetView
	var lines []ledger.PostingInput
	for _, a := range assets {
		if a.DepreciatedForYear || a.PlannedYearCents <= 0 {
			continue
		}
		if orderErr := checkDepreciationOrder(ctx, tx, a, fyYear, comp.FYStartMonth); orderErr != nil {
			return 0, orderErr
		}
		if accountErr := checkAssetAccounts(ctx, tx, a.AccountID, a.DepreciationAccountID, a.AccumulatedAccountID); accountErr != nil {
			return 0, accountErr
		}
		due = append(due, a)
		lines = append(lines, depreciationLines(a, a.PlannedYearCents)...)
	}
	if len(due) == 0 {
		return 0, nil
	}
	srcID := int64(fyYear)
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date: fyEndStr, Description: fmt.Sprintf("Depreciation FY %d", fyYear), SourceType: ledger.SourceDepreciation,
		SourceID: &srcID, CreatedBy: userID, Lines: lines,
	})
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO asset_depreciation_batches (fy_year,end_date,journal_entry_id) VALUES (?,?,?)`,
		fyYear, fyEndStr, entryID); err != nil {
		return 0, fmt.Errorf("record annual depreciation: %w", err)
	}
	for _, a := range due {
		if _, insErr := tx.ExecContext(
			ctx,
			`INSERT INTO asset_depreciations (asset_id, fy_year, journal_entry_id, amount_cents, credit_account_id)
			 VALUES (?, ?, ?, ?, ?)`,
			a.ID, fyYear, entryID, a.PlannedYearCents, nullAssetID(a.AccumulatedAccountID),
		); insErr != nil {
			return 0, fmt.Errorf("record asset depreciation (%d, %d): %w", a.ID, fyYear, insErr)
		}
	}

	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_depreciation_posted", "asset_depreciations", &entryID, fmt.Sprintf("FY %d (%d assets)", fyYear, len(due))); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit post depreciation: %w", err)
	}
	return len(due), nil
}

// sealedLockError reports the year seal that refuses a year-end action.
func sealedLockError(fyYear int, date string) error {
	period := date
	if len(date) >= 7 {
		period = date[:7]
	}
	return &ledger.LockError{Date: date, Period: period, Reasons: []ledger.ActiveLock{
		{Period: period, Reason: ledger.LockYearClose, Ref: fmt.Sprint(fyYear)},
	}}
}

// ensureYearNotSealed returns a year_close LockError when fyYear is sealed.
func ensureYearNotSealed(ctx context.Context, q ledger.Querier, fyYear int) error {
	var end string
	err := q.QueryRowContext(ctx,
		`SELECT end_date FROM fiscal_year_seals WHERE year = ? AND reopened_at IS NULL`, fyYear).Scan(&end)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check year seal %d: %w", fyYear, err)
	}
	return sealedLockError(fyYear, end)
}

// closingLines computes the closing entry for [fyStartStr, fyEndStr]:
//  1. any 2090 balance up to the year end moves to 2080 retained earnings;
//  2. every income and expense account is zeroed into 2090.
//
// Fewer than two lines means the year has nothing to close.
func closingLines(ctx context.Context, q ledger.Querier, fyYear int, fyStartStr, fyEndStr string) ([]ledger.PostingInput, error) {
	acc2080, err := ledger.GetAccountByCode(ctx, q, "2080")
	if err != nil {
		return nil, err
	}
	acc2090, err := ledger.GetAccountByCode(ctx, q, ledger.CurrentYearResultAccount)
	if err != nil {
		return nil, err
	}

	var lines []ledger.PostingInput
	var prior2090 int64
	if scanErr := q.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0)
		 FROM postings p
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE p.account_id = ? AND j.date <= ?`,
		acc2090.ID, fyEndStr,
	).Scan(&prior2090); scanErr != nil {
		return nil, fmt.Errorf("query prior 2090 balance: %w", scanErr)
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

	rows, err := q.QueryContext(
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
		return nil, fmt.Errorf("query P&L balances for closing: %w", err)
	}
	defer rows.Close()

	var currentProfit int64
	for rows.Next() {
		var accID, debit, credit int64
		var code string
		if scanErr := rows.Scan(&accID, &code, &debit, &credit); scanErr != nil {
			return nil, fmt.Errorf("scan P&L closing row: %w", scanErr)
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
		return nil, fmt.Errorf("iterate P&L closing rows: %w", rowErr)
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
	return lines, nil
}

// pnlOpen reports whether any income or expense account still has a balance in
// [start, end]; after a valid closing every one of them nets to zero.
func pnlOpen(ctx context.Context, q ledger.Querier, start, end string) (bool, error) {
	var open bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM postings p
			JOIN accounts a ON a.id = p.account_id
			JOIN journal_entries j ON j.id = p.entry_id
			WHERE a.type IN ('income', 'expense') AND j.date >= ? AND j.date <= ?
			GROUP BY a.id HAVING SUM(p.debit_cents) != SUM(p.credit_cents))`,
		start, end).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("check P&L balances: %w", err)
	}
	return open, nil
}

func priorPLOpen(ctx context.Context, q ledger.Querier, start time.Time) (bool, error) {
	var open bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM postings p
		JOIN accounts a ON a.id = p.account_id
		JOIN journal_entries j ON j.id = p.entry_id
		WHERE a.type IN ('income', 'expense') AND j.date < ?
		GROUP BY a.id, CAST(substr(j.date, 1, 4) AS INTEGER) - (CAST(substr(j.date, 6, 2) AS INTEGER) < ?)
		HAVING SUM(p.debit_cents) <> SUM(p.credit_cents))`, start.Format(time.DateOnly), int(start.Month())).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("check prior-year P&L balances: %w", err)
	}
	return open, nil
}

func ensureNoLaterClosing(ctx context.Context, q ledger.Querier, fyYear int) error {
	var later bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM year_closings WHERE year > ?)`, fyYear).Scan(&later); err != nil {
		return fmt.Errorf("check later closings: %w", err)
	}
	if later {
		return ErrLaterYearClosed
	}
	return nil
}

// currentClosing returns the posted closing entry of fyYear, if any.
func currentClosing(ctx context.Context, q ledger.Querier, fyYear int) (int64, bool, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT journal_entry_id FROM year_closings WHERE year = ?`, fyYear).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("check year_closings %d: %w", fyYear, err)
	}
	return id, true, nil
}

// PostYearEndClosing posts the year-end closing entry for fyYear (see
// closingLines). It is idempotent: when a valid closing exists its entry ID is
// returned unchanged. A closing is VAT-neutral, so a filed VAT return for the
// last month does not block it; a sealed year does. Once posted, the closing
// guard refuses result-affecting postings in the year until an administrator
// reopens the closing (ReopenYearClosing); closing again is the explicit reclose.
func PostYearEndClosing(ctx context.Context, db *sql.DB, fyYear int, userID *int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin year closing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return 0, roleErr
	}

	comp, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return 0, err
	}
	fyStart, fyEnd := tax.FinancialYearBounds(fyYear, comp.FYStartMonth)
	fyStartStr := fyStart.Format("2006-01-02")
	fyEndStr := fyEnd.Format("2006-01-02")

	existingID, closed, err := currentClosing(ctx, tx, fyYear)
	if err != nil {
		return 0, err
	}
	if open, priorErr := priorPLOpen(ctx, tx, fyStart); priorErr != nil {
		return 0, priorErr
	} else if open {
		return 0, ErrPriorPLOpen
	}
	if closed {
		open, openErr := pnlOpen(ctx, tx, fyStartStr, fyEndStr)
		if openErr != nil {
			return 0, openErr
		}
		if open {
			return 0, ErrClosingStale
		}
		return existingID, nil
	}
	if ensureYearNotSealedErr := ensureYearNotSealed(ctx, tx, fyYear); ensureYearNotSealedErr != nil {
		return 0, ensureYearNotSealedErr
	}
	if laterErr := ensureNoLaterClosing(ctx, tx, fyYear); laterErr != nil {
		return 0, laterErr
	}

	pending, err := pendingAccruals(ctx, tx, fyEndStr)
	if err != nil {
		return 0, err
	}
	assets, err := ListAssets(ctx, tx, fyYear, fyStartStr, fyEndStr)
	if err != nil {
		return 0, err
	}
	if pending > 0 || undepreciatedAssets(assets) > 0 {
		return 0, ErrYearSchedulesPending
	}

	lines, err := closingLines(ctx, tx, fyYear, fyStartStr, fyEndStr)
	if err != nil {
		return 0, err
	}
	if len(lines) < 2 {
		return 0, ErrNothingToClose
	}

	fyYear64 := int64(fyYear)
	entryID, err := ledger.PostEntry(ctx, tx, ledger.EntryInput{
		Date:        fyEndStr,
		Description: fmt.Sprintf("Year-end closing entry %d", fyYear),
		SourceType:  ledger.SourceYearClosing,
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
		`INSERT INTO year_closings (year, journal_entry_id, closed_at, closed_by, start_date, end_date) VALUES (?, ?, ?, ?, ?, ?)`,
		fyYear, entryID, now, userID, fyStartStr, fyEndStr,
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

// ReopenYearClosing is the controlled reopen of a posted closing: an
// administrator with a written reason reverses the closing entry on its own
// date, which lifts the closing guard so P&L corrections can be booked before
// closing again. A sealed year must be reopened first, and a later closed
// year (whose 2090 transfer depends on this result) blocks it.
func ReopenYearClosing(ctx context.Context, db *sql.DB, fyYear int, userID *int64, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, ledger.ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin reopen closing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if requireAdminErr := ledger.RequireAdmin(ctx, tx, userID); requireAdminErr != nil {
		return 0, requireAdminErr
	}
	if ensureYearNotSealedErr := ensureYearNotSealed(ctx, tx, fyYear); ensureYearNotSealedErr != nil {
		return 0, ensureYearNotSealedErr
	}
	closingID, closed, err := currentClosing(ctx, tx, fyYear)
	if err != nil {
		return 0, err
	}
	if !closed {
		return 0, ErrNotClosed
	}
	if laterErr := ensureNoLaterClosing(ctx, tx, fyYear); laterErr != nil {
		return 0, laterErr
	}
	var date string
	if scanErr := tx.QueryRowContext(ctx, `SELECT date FROM journal_entries WHERE id = ?`, closingID).Scan(&date); scanErr != nil {
		return 0, fmt.Errorf("load closing entry: %w", scanErr)
	}
	if _, execErr := tx.ExecContext(ctx, `DELETE FROM year_closings WHERE year = ?`, fyYear); execErr != nil {
		return 0, fmt.Errorf("remove year closing %d: %w", fyYear, execErr)
	}
	revID, err := tax.ReverseManagedEntry(ctx, tx, closingID, date, userID, reason, ledger.SourceYearClosing)
	if err != nil {
		return 0, err
	}
	fyYear64 := int64(fyYear)
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_closing_reopened", "year_closings", &fyYear64,
		fmt.Sprintf("FY %d entry #%d reversed by #%d — %s", fyYear, closingID, revID, reason)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit reopen closing: %w", err)
	}
	return revID, nil
}

// LockYear seals financial year fyYear; see SealYear.
func LockYear(ctx context.Context, db *sql.DB, fyYear int, userID *int64, in SealInput) error {
	_, err := SealYear(ctx, db, fyYear, userID, in)
	return err
}

// SealYear seals financial year fyYear and freezes its statement version. In
// one transaction it requires a valid posted closing (or nothing to close and
// a dormant-year attestation), every readiness gate to pass (*ReadinessError
// names the failing ones), the reviewed pack to be unchanged (ErrPackStale)
// and valid sign-off evidence. It then records a fiscal_year_seals row, adds
// a year_close lock reason to all 12 months (keeping any VAT filing or manual
// reasons), marks the year's entries locked and stores the pack with its
// hashes. Sealing an already sealed year is a no-op.
func SealYear(ctx context.Context, db *sql.DB, fyYear int, userID *int64, in SealInput) (SealResult, error) {
	in.Note = strings.TrimSpace(in.Note)
	in.DormantAttestation = strings.TrimSpace(in.DormantAttestation)
	in.ReviewDigest = strings.TrimSpace(in.ReviewDigest)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return SealResult{}, fmt.Errorf("begin lock year: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return SealResult{}, roleErr
	}

	sealed, err := IsYearLocked(ctx, tx, fyYear)
	if err != nil {
		return SealResult{}, err
	}
	if sealed {
		res := SealResult{AlreadySealed: true}
		if v, vErr := GetActiveStatementVersion(ctx, tx, fyYear); vErr != nil {
			return SealResult{}, vErr
		} else if v != nil {
			res.VersionID, res.Version, res.PackHash = v.ID, v.Version, v.PackHash
		}
		return res, tx.Commit()
	}

	comp, err := invoicing.LoadCompanyProfile(ctx, tx)
	if err != nil {
		return SealResult{}, err
	}
	fyStart, fyEnd := tax.FinancialYearBounds(fyYear, comp.FYStartMonth)
	fyStartStr := fyStart.Format("2006-01-02")
	fyEndStr := fyEnd.Format("2006-01-02")

	if open, priorErr := priorPLOpen(ctx, tx, fyStart); priorErr != nil {
		return SealResult{}, priorErr
	} else if open {
		return SealResult{}, ErrPriorPLOpen
	}
	closingID, closed, err := currentClosing(ctx, tx, fyYear)
	if err != nil {
		return SealResult{}, err
	}
	var closingRef *int64
	detail := fmt.Sprintf("FY %d sealed", fyYear)
	if closed {
		open, openErr := pnlOpen(ctx, tx, fyStartStr, fyEndStr)
		if openErr != nil {
			return SealResult{}, openErr
		}
		if open {
			return SealResult{}, ErrClosingStale
		}
		closingRef = &closingID
		in.DormantAttestation = ""
		detail += fmt.Sprintf(" (closing entry %d)", closingID)
	} else {
		lines, linesErr := closingLines(ctx, tx, fyYear, fyStartStr, fyEndStr)
		if linesErr != nil {
			return SealResult{}, linesErr
		}
		if len(lines) >= 2 {
			return SealResult{}, ErrClosingRequired
		}
		if in.DormantAttestation == "" {
			return SealResult{}, ErrDormantAttestationRequired
		}
		detail += " (dormant year: " + in.DormantAttestation + ")"
	}

	now := time.Now().UTC()
	pack, rd, digest, err := BuildStatementPack(ctx, tx, fyYear, now)
	if err != nil {
		return SealResult{}, err
	}
	if !rd.Ready {
		return SealResult{}, &ReadinessError{Year: fyYear, Failing: rd.Failing}
	}
	if in.ReviewDigest == "" {
		return SealResult{}, ErrPackReviewRequired
	}
	if in.ReviewDigest != digest {
		return SealResult{}, ErrPackStale
	}
	signOff, err := normalizeSignOff(in, fyEndStr, now.Format(time.DateOnly))
	if err != nil {
		return SealResult{}, err
	}
	signOff.DormantAttestation = in.DormantAttestation
	if in.Note != "" {
		detail += " — " + in.Note
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO fiscal_year_seals (year, start_date, end_date, closing_entry_id, dormant_attestation, note, sealed_at, sealed_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		fyYear, fyStartStr, fyEndStr, closingRef, in.DormantAttestation, in.Note, now.Format(time.RFC3339), userID)
	if err != nil {
		return SealResult{}, fmt.Errorf("insert fiscal_year_seals: %w", err)
	}
	sealID, _ := res.LastInsertId()

	versionID, version, packHash, err := insertStatementVersion(ctx, tx, sealID, pack, digest, signOff, userID)
	if err != nil {
		return SealResult{}, err
	}
	detail += fmt.Sprintf("; statement version %d pack sha256=%s", version, packHash)

	ref := fmt.Sprint(fyYear)
	for i := 0; i < 12; i++ {
		period := fyStart.AddDate(0, i, 0).Format("2006-01")
		if lockErr := ledger.LockPeriod(ctx, tx, period, ledger.LockYearClose, ref, in.Note, userID); lockErr != nil {
			return SealResult{}, lockErr
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE journal_entries SET locked = 1 WHERE date >= ? AND date <= ?`,
		fyStartStr, fyEndStr,
	); err != nil {
		return SealResult{}, fmt.Errorf("lock journal entries for FY %d: %w", fyYear, err)
	}

	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_locked", "fiscal_year_seals", &sealID, detail); err != nil {
		return SealResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SealResult{}, fmt.Errorf("commit lock year: %w", err)
	}
	return SealResult{VersionID: versionID, Version: version, PackHash: packHash}, nil
}

// ReopenYear is the controlled reopen of a sealed financial year: an
// administrator with a written reason releases only the year_close reasons
// and supersedes the sealed statement version, which stays readable; the
// next seal freezes a new version.
// VAT filing and manual locks on the same months stay, and the posted closing
// keeps guarding the result until ReopenYearClosing.
func ReopenYear(ctx context.Context, db *sql.DB, fyYear int, userID *int64, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ledger.ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reopen year: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if requireAdminErr := ledger.RequireAdmin(ctx, tx, userID); requireAdminErr != nil {
		return requireAdminErr
	}
	var sealID int64
	var start, end string
	err = tx.QueryRowContext(ctx,
		`SELECT id, start_date, end_date FROM fiscal_year_seals WHERE year = ? AND reopened_at IS NULL`, fyYear).
		Scan(&sealID, &start, &end)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrYearNotSealed
	}
	if err != nil {
		return fmt.Errorf("load year seal %d: %w", fyYear, err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx,
		`UPDATE fiscal_year_seals SET reopened_at = ?, reopened_by = ?, reopen_reason = ? WHERE id = ?`,
		now, userID, reason, sealID); err != nil {
		return fmt.Errorf("reopen year seal %d: %w", fyYear, err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE statement_versions SET superseded_at = ?, superseded_by = ?, supersede_reason = ?
		 WHERE year = ? AND superseded_at IS NULL`, now, userID, reason, fyYear); err != nil {
		return fmt.Errorf("supersede statement version %d: %w", fyYear, err)
	}
	if _, err := ledger.ReleaseLocks(ctx, tx, ledger.LockYearClose, fmt.Sprint(fyYear), userID, reason); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE journal_entries SET locked = 0 WHERE date >= ? AND date <= ?`, start, end); err != nil {
		return fmt.Errorf("unlock journal entries for FY %d: %w", fyYear, err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_reopened", "fiscal_year_seals", &sealID,
		fmt.Sprintf("FY %d — %s", fyYear, reason)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reopen year: %w", err)
	}
	return nil
}

// ReverseDepreciation is the source-aware correction for a depreciation entry:
// it reverses the entry on its own date and removes the asset_depreciations row
// so the year can be depreciated again. The closing guard and seal apply.
func ReverseDepreciation(ctx context.Context, db *sql.DB, entryID int64, userID *int64, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, ledger.ErrReasonRequired
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin reverse depreciation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, userID); roleErr != nil {
		return 0, roleErr
	}
	var fyYear int
	var date string
	err = tx.QueryRowContext(ctx,
		`SELECT ad.fy_year, j.date FROM asset_depreciations ad JOIN journal_entries j ON j.id=ad.journal_entry_id
		 WHERE ad.journal_entry_id=? AND j.source_type=? LIMIT 1`, entryID, ledger.SourceDepreciation).
		Scan(&fyYear, &date)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrDepreciationNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("load depreciation: %w", err)
	}
	var later bool
	if scanErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM asset_depreciations a JOIN assets s ON s.id=a.asset_id
		WHERE a.journal_entry_id=? AND (s.disposed_date>=? OR EXISTS
			(SELECT 1 FROM asset_depreciations b WHERE b.asset_id=a.asset_id AND b.fy_year>a.fy_year)))`, entryID, date).Scan(&later); scanErr != nil {
		return 0, scanErr
	}
	if later {
		return 0, ErrDepreciationOrder
	}
	revID, err := tax.ReverseManagedEntry(ctx, tx, entryID, date, userID, reason, ledger.SourceDepreciation)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM asset_depreciations WHERE journal_entry_id=?`, entryID); err != nil {
		return 0, fmt.Errorf("remove asset depreciation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM asset_depreciation_batches WHERE journal_entry_id=?`, entryID); err != nil {
		return 0, err
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "yearend_depreciation_reversed", "asset_depreciations", &entryID,
		fmt.Sprintf("FY %d entry %d reversed by %d — %s", fyYear, entryID, revID, reason)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit reverse depreciation: %w", err)
	}
	return revID, nil
}

// IsYearLocked reports whether fyYear has an active seal.
func IsYearLocked(ctx context.Context, q ledger.Querier, fyYear int) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM fiscal_year_seals WHERE year = ? AND reopened_at IS NULL)`, fyYear).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check year seal %d: %w", fyYear, err)
	}
	return exists, nil
}

// GetYearSeal returns the active seal of fyYear, or nil.
func GetYearSeal(ctx context.Context, q ledger.Querier, fyYear int) (*YearSeal, error) {
	var seal YearSeal
	err := q.QueryRowContext(ctx,
		`SELECT s.sealed_at, COALESCE(u.name, ''), s.note, s.dormant_attestation, s.closing_entry_id
		 FROM fiscal_year_seals s LEFT JOIN users u ON u.id = s.sealed_by
		 WHERE s.year = ? AND s.reopened_at IS NULL`, fyYear).
		Scan(&seal.SealedAt, &seal.SealedBy, &seal.Note, &seal.DormantAttestation, &seal.ClosingEntryID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load year seal %d: %w", fyYear, err)
	}
	return &seal, nil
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

// SaveYearEndNotes inserts or updates PMA notes for fyYear. Notes of a
// sealed year are part of its frozen statement version and are refused.
func SaveYearEndNotes(ctx context.Context, db *sql.DB, in YearEndNotes, userID *int64) error {
	if in.EmployeeAvg < 0 {
		return fmt.Errorf("%w: employee count cannot be negative", ErrInvalidAsset)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save year_end_notes: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if sealedErr := ensureYearNotSealed(ctx, tx, in.Year); sealedErr != nil {
		return sealedErr
	}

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
		`SELECT COUNT(*) FROM purchase_invoices WHERE status != 'reversed' AND voucher_id IS NULL AND opening_id IS NULL AND date >= ? AND date <= ?
		 AND NOT EXISTS (SELECT 1 FROM purchase_drafts WHERE invoice_id=purchase_invoices.id AND override_type!='')`,
		fyStartStr, fyEndStr,
	).Scan(&st.MissingReceiptsCount); scanErr != nil {
		return YearEndStatus{}, fmt.Errorf("count missing receipts: %w", scanErr)
	}

	if scanErr := q.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM bank_transactions WHERE deleted_at IS NULL AND matched_type = '' AND date >= ? AND date <= ?`,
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

	if scanErr := q.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM journal_entries WHERE source_type = 'manual' AND date >= ? AND date <= ?`,
		fyStartStr, fyEndStr,
	).Scan(&st.ManualAccrualsCount); scanErr != nil {
		return YearEndStatus{}, fmt.Errorf("count manual journal entries: %w", scanErr)
	}
	if st.PendingAccrualPeriods, err = pendingAccruals(ctx, q, fyEndStr); err != nil {
		return YearEndStatus{}, err
	}

	assets, err := ListAssets(ctx, q, fyYear, fyStartStr, fyEndStr)
	if err != nil {
		return YearEndStatus{}, err
	}
	st.UndepreciatedAssetsCount = undepreciatedAssets(assets)

	closingJEID, closed, err := currentClosing(ctx, q, fyYear)
	if err != nil {
		return YearEndStatus{}, err
	}
	if closed {
		st.ClosingDone = true
		st.ClosingEntryID = &closingJEID
		if st.ClosingStale, err = pnlOpen(ctx, q, fyStartStr, fyEndStr); err != nil {
			return YearEndStatus{}, err
		}
	} else {
		lines, linesErr := closingLines(ctx, q, fyYear, fyStartStr, fyEndStr)
		if linesErr != nil {
			return YearEndStatus{}, linesErr
		}
		st.NothingToClose = len(lines) < 2
	}

	var notesExists int
	if scanErr := q.QueryRowContext(ctx, `SELECT 1 FROM year_end_notes WHERE year = ? LIMIT 1`, fyYear).Scan(&notesExists); scanErr == nil {
		st.NotesSaved = true
	}

	st.Seal, err = GetYearSeal(ctx, q, fyYear)
	if err != nil {
		return YearEndStatus{}, err
	}
	st.YearLocked = st.Seal != nil
	return st, nil
}

func getAssetRow(ctx context.Context, q ledger.Querier, id int64) (Asset, error) {
	var a Asset
	err := q.QueryRowContext(
		ctx,
		`SELECT id, name, acquired_date, cost_cents, useful_life_years, salvage_cents,
		        account_id, depreciation_account_id, COALESCE(disposed_date, ''), created_at,
		        category, COALESCE(accumulated_account_id,0), COALESCE(acquisition_posting_id,0)
		 FROM assets WHERE id = ?`,
		id,
	).Scan(
		&a.ID, &a.Name, &a.AcquiredDate, &a.CostCents, &a.UsefulLifeYears, &a.SalvageCents,
		&a.AccountID, &a.DepreciationAccountID, &a.DisposedDate, &a.CreatedAt,
		&a.Category, &a.AccumulatedAccountID, &a.AcquisitionPostingID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Asset{}, ErrAssetNotFound
		}
		return Asset{}, fmt.Errorf("get asset %d: %w", id, err)
	}
	a.Method = AssetStraightLine
	return a, nil
}
