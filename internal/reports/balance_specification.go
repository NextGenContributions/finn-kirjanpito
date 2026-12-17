package reports

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// BalanceSpecification is a private roll-forward and supporting detail, not a filing.
type BalanceSpecification struct {
	Private                   bool                     `json:"private"`
	Year                      int                      `json:"year,omitempty"`
	Company                   PackCompany              `json:"company"`
	FromDate                  string                   `json:"from_date"`
	ToDate                    string                   `json:"to_date"`
	StatementVersion          int                      `json:"statement_version,omitempty"`
	LegacyLive                bool                     `json:"legacy_live,omitempty"`
	PriorDate                 string                   `json:"prior_closing_date,omitempty"`
	PriorSource               string                   `json:"prior_source"`
	PriorPeriodMismatch       bool                     `json:"prior_period_mismatch"`
	CompareOpening            bool                     `json:"compare_opening"`
	Accounts                  []*BalanceSpecAccount    `json:"accounts"`
	AssetsCents               int64                    `json:"assets_cents"`
	EquityLiabilitiesCents    int64                    `json:"equity_liabilities_cents"`
	AssetDifferenceCents      int64                    `json:"asset_difference_cents"`
	EquityLiabDifferenceCents int64                    `json:"equity_liabilities_difference_cents"`
	UnclosedProfitCents       int64                    `json:"unclosed_profit_cents"`
	BooksBalanced             bool                     `json:"books_balanced"`
	AR                        BalanceSpecControl       `json:"receivables"`
	AP                        BalanceSpecControl       `json:"payables"`
	FixedAssets               []BalanceSpecAsset       `json:"fixed_assets"`
	Accruals                  []BalanceSpecAccrual     `json:"accruals"`
	VAT                       []BalanceSpecVATMovement `json:"vat_movements"`
	VATControls               []BalanceSpecVATControl  `json:"vat_controls"`
	Reconciled                bool                     `json:"reconciled"`
}

// BalanceSpecAccount uses the normal sign of the account, as in the trial balance.
type BalanceSpecAccount struct {
	ledger.TrialBalanceRow
	OpeningCents        int64                 `json:"opening_cents"`
	PriorClosingCents   int64                 `json:"prior_closing_cents"`
	OpeningDifference   int64                 `json:"opening_difference_cents"`
	ClosingCents        int64                 `json:"closing_cents"`
	TrialDifference     int64                 `json:"trial_difference_cents"`
	StatementCents      int64                 `json:"balance_sheet_cents"`
	StatementDifference int64                 `json:"balance_sheet_difference_cents"`
	Inventory           bool                  `json:"inventory"`
	ScheduleKind        string                `json:"schedule_kind,omitempty"`
	ScheduleCents       int64                 `json:"schedule_cents"`
	ScheduleDifference  int64                 `json:"schedule_unreconciled_cents"`
	Movements           []BalanceSpecMovement `json:"movements"`
}

// BalanceSpecMovement groups the account's lines on one voucher. Counterpart
// accounts are listed, not apportioned when a voucher has multiple legs.
type BalanceSpecMovement struct {
	Date             string   `json:"date"`
	EntryID          int64    `json:"entry_id"`
	Voucher          int64    `json:"voucher_number"`
	SourceType       string   `json:"source_type"`
	Description      string   `json:"description"`
	SupportReference string   `json:"support_reference"`
	Counterparts     []string `json:"counterpart_accounts"`
	DebitCents       int64    `json:"debit_cents"`
	CreditCents      int64    `json:"credit_cents"`
	ChangeCents      int64    `json:"change_cents"`
	OpeningImport    bool     `json:"opening_import"`
}

// reportSnapshot reuses a caller's transaction (notably the seal transaction).
func reportSnapshot[T any](ctx context.Context, q ledger.Querier, read func(ledger.Querier) (T, error)) (T, error) {
	db, ok := q.(*sql.DB)
	if !ok {
		return read(q)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	var zero T
	if err != nil {
		return zero, fmt.Errorf("begin report snapshot: %w", err)
	}
	defer tx.Rollback()
	out, err := read(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, fmt.Errorf("finish report snapshot: %w", err)
	}
	return out, nil
}

// GetBalanceSpecification returns the frozen private attachment when available.
// Versions sealed before this report existed have a clearly marked live view.
func GetBalanceSpecification(ctx context.Context, db *sql.DB, year int) (BalanceSpecification, error) {
	if year < 1990 || year > 2200 {
		return BalanceSpecification{}, ErrBooksExportPeriod
	}
	return reportSnapshot(ctx, db, func(q ledger.Querier) (BalanceSpecification, error) {
		v, err := GetActiveStatementVersion(ctx, q, year)
		if err != nil {
			return BalanceSpecification{}, err
		}
		if v != nil && !v.Verified {
			return BalanceSpecification{}, fmt.Errorf("sealed statement version %d did not pass hash verification", v.ID)
		}
		if v != nil && v.Pack.BalanceSpecification != nil {
			out := *v.Pack.BalanceSpecification
			out.StatementVersion = v.Version
			return out, nil
		}
		company, err := invoicing.LoadCompanyProfile(ctx, q)
		if err != nil {
			return BalanceSpecification{}, err
		}
		start, end := tax.FinancialYearBounds(year, company.FYStartMonth)
		fromDate, toDate := start.Format(time.DateOnly), end.Format(time.DateOnly)
		if v != nil {
			fromDate, toDate = v.FYStartDate, v.FYEndDate
		}
		tb, err := BuildTrialBalance(ctx, q, toDate)
		if err != nil {
			return BalanceSpecification{}, err
		}
		bs, err := PMABalanceSheet(ctx, q, toDate)
		if err != nil {
			return BalanceSpecification{}, err
		}
		out, err := buildBalanceSpecification(ctx, q, company, year, fromDate, toDate, tb, bs)
		out.LegacyLive = v != nil
		return out, err
	})
}

func isBalanceAccount(kind string) bool {
	return kind == "asset" || kind == "liability" || kind == "equity"
}

func specAccount(row ledger.TrialBalanceRow) *BalanceSpecAccount {
	return &BalanceSpecAccount{TrialBalanceRow: row}
}

func buildBalanceSpecification(ctx context.Context, q ledger.Querier, company invoicing.CompanyProfile, year int, from, to string, tb TrialBalanceReport, bs BalanceSheetReport) (BalanceSpecification, error) {
	out := BalanceSpecification{
		Private: true, Year: year, FromDate: from, ToDate: to,
		Company: PackCompany{Name: company.Name, BusinessID: company.BusinessID, Address: company.Address},
	}
	start, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return out, fmt.Errorf("specification start: %w", err)
	}
	out.PriorDate = start.AddDate(0, 0, -1).Format(time.DateOnly)
	before, err := BuildTrialBalance(ctx, q, out.PriorDate)
	if err != nil {
		return out, err
	}
	opening, err := ledger.ActiveOpening(ctx, q)
	if err != nil {
		return out, err
	}
	if opening != nil && (opening.Status != ledger.OpeningPosted || opening.CutoverDate < from || opening.CutoverDate > to) {
		opening = nil
	}
	accounts := make(map[string]*BalanceSpecAccount)
	for _, row := range tb.Rows {
		if isBalanceAccount(row.Type) {
			accounts[row.Code] = specAccount(row)
		} else if row.Type == "income" {
			out.UnclosedProfitCents += row.BalanceCents
		} else if row.Type == "expense" {
			out.UnclosedProfitCents -= row.BalanceCents
		}
	}
	for _, row := range before.Rows {
		if isBalanceAccount(row.Type) {
			if accounts[row.Code] == nil {
				accounts[row.Code] = specAccount(row)
				accounts[row.Code].BalanceCents = 0
			}
			accounts[row.Code].OpeningCents = row.BalanceCents
		}
	}
	if err := out.setPrior(ctx, q, accounts, before.Rows, opening); err != nil {
		return out, err
	}
	if err := loadSpecMovements(ctx, q, accounts, from, to, opening); err != nil {
		return out, err
	}
	out.tieBalances(accounts, tb, bs)
	if err := out.loadDetails(ctx, q); err != nil {
		return out, err
	}
	out.Reconciled = out.Reconciled && out.AR.DifferenceCents == 0 && out.AP.DifferenceCents == 0
	return out, nil
}

func (s *BalanceSpecification) setPrior(ctx context.Context, q ledger.Querier, accounts map[string]*BalanceSpecAccount, before []ledger.TrialBalanceRow, opening *ledger.Opening) error {
	priorRows := before
	s.PriorSource = "ledger"
	s.CompareOpening = len(before) > 0
	if s.Year == 0 {
		s.PriorSource, s.PriorDate, s.CompareOpening = "date_range", "", false
		return nil
	}
	prior, err := GetActiveStatementVersion(ctx, q, s.Year-1)
	if err != nil {
		return err
	}
	switch {
	case prior != nil:
		if !prior.Verified {
			return fmt.Errorf("prior statement version %d did not pass hash verification", prior.ID)
		}
		s.PriorSource, s.CompareOpening = ComparativesSealedVersion, true
		s.PriorPeriodMismatch = prior.FYEndDate != s.PriorDate
		s.PriorDate = prior.FYEndDate
		priorRows = prior.Pack.TrialBalance.Rows
	case opening != nil:
		s.PriorSource = ComparativesOpening
		lines := opening.Input.ComparativeBalances
		s.CompareOpening = opening.CutoverDate == s.FromDate
		if s.CompareOpening {
			lines = opening.Input.Balances
		} else {
			s.PriorSource = "mid_year_cutover"
			if len(lines) == 0 {
				s.PriorDate = ""
			}
		}
		for _, line := range lines {
			if accounts[line.AccountCode] == nil {
				a, loadErr := ledger.GetAccountByCode(ctx, q, line.AccountCode)
				if loadErr != nil {
					return loadErr
				}
				accounts[a.Code] = specAccount(ledger.TrialBalanceRow{AccountID: a.ID, Code: a.Code, NameFI: a.NameFI, NameEN: a.NameEN, Type: a.Type})
			}
			accounts[line.AccountCode].PriorClosingCents = line.AmountCents
		}
		return nil
	case !s.CompareOpening:
		s.PriorSource, s.PriorDate = ComparativesFirstYear, ""
	}
	for _, row := range priorRows {
		if !isBalanceAccount(row.Type) {
			continue
		}
		if accounts[row.Code] == nil {
			accounts[row.Code] = specAccount(row)
			accounts[row.Code].BalanceCents = 0
		}
		accounts[row.Code].PriorClosingCents = row.BalanceCents
	}
	return nil
}

func loadSpecMovements(ctx context.Context, q ledger.Querier, accounts map[string]*BalanceSpecAccount, from, to string, opening *ledger.Opening) error {
	var voucher []ledger.BookPosting
	flush := func() {
		legs := map[string]*BalanceSpecMovement{}
		for _, p := range voucher {
			if isBalanceAccount(p.AccountType) && accounts[p.AccountCode] == nil {
				accounts[p.AccountCode] = specAccount(ledger.TrialBalanceRow{
					AccountID: p.AccountID, Code: p.AccountCode, NameFI: p.AccountFI, NameEN: p.AccountEN, Type: p.AccountType,
				})
			}
			m := legs[p.AccountCode]
			if m == nil {
				m = &BalanceSpecMovement{
					Date: p.Date, EntryID: p.EntryID, Voucher: p.Number, SourceType: p.SourceType, Description: p.EntryDescription,
					SupportReference: p.SupportReference, OpeningImport: opening != nil && opening.CutoverDate == from && derefID(opening.JournalEntryID) == p.EntryID,
				}
				legs[p.AccountCode] = m
			}
			m.DebitCents += p.DebitCents
			m.CreditCents += p.CreditCents
			m.ChangeCents += p.BalanceChangeCents()
		}
		codes := slices.Sorted(maps.Keys(legs))
		for _, code := range codes {
			if a := accounts[code]; a != nil {
				m := legs[code]
				for _, other := range codes {
					if other != code || m.DebitCents != 0 && m.CreditCents != 0 {
						m.Counterparts = append(m.Counterparts, other)
					}
				}
				if m.OpeningImport {
					a.OpeningCents += m.ChangeCents
				}
				a.Movements = append(a.Movements, *m)
			}
		}
		voucher = voucher[:0]
	}
	if err := ledger.WalkBookPostings(ctx, q, ledger.EntryFilter{FromDate: from, ToDate: to}, false, func(p ledger.BookPosting) error {
		if len(voucher) > 0 && voucher[0].EntryID != p.EntryID {
			flush()
		}
		voucher = append(voucher, p)
		return nil
	}); err != nil {
		return err
	}
	flush()
	return nil
}

func (s *BalanceSpecification) tieBalances(accounts map[string]*BalanceSpecAccount, tb TrialBalanceReport, bs BalanceSheetReport) {
	s.BooksBalanced = tb.Balanced && bs.Balanced
	s.Reconciled = s.BooksBalanced && !s.PriorPeriodMismatch
	for _, lines := range [][]PMALine{bs.AssetLines, bs.EquityLines, bs.LiabilityLines} {
		for _, line := range lines {
			for _, row := range line.Accounts {
				a := accounts[row.Code]
				if a == nil {
					a = specAccount(ledger.TrialBalanceRow{AccountID: row.AccountID, Code: row.Code, NameFI: row.NameFI, NameEN: row.NameEN})
					accounts[row.Code] = a
				}
				a.StatementCents = row.AmountCents
				a.Inventory = line.Key == "inventory"
				if line.Key == "assets_tangible" || line.Key == "assets_intangible" {
					a.ScheduleKind = "assets"
				}
			}
		}
	}
	for _, code := range slices.Sorted(maps.Keys(accounts)) {
		a := accounts[code]
		a.ClosingCents = a.OpeningCents
		for _, m := range a.Movements {
			if !m.OpeningImport {
				a.ClosingCents += m.ChangeCents
			}
		}
		if s.CompareOpening {
			a.OpeningDifference = a.OpeningCents - a.PriorClosingCents
		}
		a.TrialDifference = a.ClosingCents - a.BalanceCents
		presented := a.ClosingCents
		receivable := vatSettlementReceivable(code, a.Type, a.ClosingCents)
		if receivable {
			presented = -presented
		}
		a.StatementDifference = presented - a.StatementCents
		if a.OpeningDifference != 0 || a.TrialDifference != 0 || a.StatementDifference != 0 {
			s.Reconciled = false
		}
		if a.Type == "asset" || receivable {
			s.AssetsCents += presented
		} else {
			s.EquityLiabilitiesCents += a.ClosingCents
		}
		if a.ClosingCents != 0 || a.OpeningCents != 0 || a.PriorClosingCents != 0 || len(a.Movements) > 0 || a.TrialDifference != 0 || a.StatementDifference != 0 {
			s.Accounts = append(s.Accounts, a)
		}
	}
	// PMA presents unposted P&L in equity without changing the 2090 GL account.
	s.EquityLiabilitiesCents += s.UnclosedProfitCents
	s.AssetDifferenceCents = s.AssetsCents - bs.TotalAssetsCents
	s.EquityLiabDifferenceCents = s.EquityLiabilitiesCents - bs.TotalEquityAndLiabilities
	s.Reconciled = s.Reconciled && s.AssetDifferenceCents == 0 && s.EquityLiabDifferenceCents == 0
}
