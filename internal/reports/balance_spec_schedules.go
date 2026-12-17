package reports

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

type BalanceSpecAsset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Account            string `json:"cost_account"`
	AccumulatedAccount string `json:"accumulated_account"`
	AcquiredDate       string `json:"acquired_date"`
	OpeningDate        string `json:"opening_import_date,omitempty"`
	DisposedDate       string `json:"disposed_date,omitempty"`
	AcquisitionPosting int64  `json:"acquisition_posting_id,omitempty"`
	DisposalEntry      int64  `json:"disposal_entry_id,omitempty"`
	CostCents          int64  `json:"original_cost_cents"`
	ClosingCostCents   int64  `json:"closing_cost_account_cents"`
	AccumulatedCents   int64  `json:"closing_contra_account_cents"`
	NetCents           int64  `json:"closing_net_cents"`
}

type BalanceSpecAccrual struct {
	ledger.AccrualSchedule
	ClosingCents int64 `json:"closing_cents"`
}

type BalanceSpecVATReturn struct {
	ID               int64  `json:"snapshot_id"`
	Period           string `json:"period"`
	Revision         int    `json:"revision"`
	SubmissionRef    string `json:"submission_reference,omitempty"`
	ReceiptVoucherID int64  `json:"receipt_voucher_id,omitempty"`
	SubmittedAt      string `json:"submitted_at,omitempty"`
}

func (r BalanceSpecVATReturn) Label() string {
	label := fmt.Sprintf("%s / v%d (#%d)", r.Period, r.Revision, r.ID)
	if r.SubmissionRef != "" {
		label += " / " + r.SubmissionRef
	}
	if r.ReceiptVoucherID != 0 {
		label += fmt.Sprintf(" / voucher #%d", r.ReceiptVoucherID)
	}
	if r.SubmittedAt != "" {
		label += " / " + r.SubmittedAt
	}
	return label
}

type BalanceSpecVATMovement struct {
	Account     string                 `json:"account_code"`
	Date        string                 `json:"date"`
	EntryID     int64                  `json:"entry_id"`
	Voucher     int64                  `json:"voucher_number"`
	SourceType  string                 `json:"source_type"`
	Description string                 `json:"description"`
	Cents       int64                  `json:"change_cents"`
	Returns     []BalanceSpecVATReturn `json:"returns"`
}

type BalanceSpecVATControl struct {
	Account         string `json:"account_code"`
	ClosingCents    int64  `json:"closing_cents"`
	LinkedCents     int64  `json:"linked_cents"`
	UnlinkedCents   int64  `json:"unlinked_cents"`
	DifferenceCents int64  `json:"unreconciled_cents"`
}

func (s *BalanceSpecification) loadDetails(ctx context.Context, q ledger.Querier) error {
	if err := s.loadOpenItems(ctx, q); err != nil {
		return err
	}
	if err := s.loadAssets(ctx, q); err != nil {
		return err
	}
	if err := s.loadAccruals(ctx, q); err != nil {
		return err
	}
	if err := s.tieSchedules(ctx, q); err != nil {
		return err
	}
	if err := s.loadVAT(ctx, q); err != nil {
		return err
	}
	s.tieVAT()
	return nil
}

func (s *BalanceSpecification) loadAssets(ctx context.Context, q ledger.Querier) error {
	rows, err := q.QueryContext(ctx, `SELECT a.id, a.name, acc.code, COALESCE(cacc.code,''), a.acquired_date,
		COALESCE(o.cutover_date,''), CASE WHEN a.disposed_date<=?1 THEN a.disposed_date ELSE '' END,
		COALESCE(a.acquisition_posting_id,0), COALESCE(dj.id,0), a.cost_cents,
		a.opening_accumulated_cents + COALESCE(SUM(d.amount_cents) FILTER (WHERE j.id IS NOT NULL AND
			(d.credit_account_id IS NULL OR d.credit_account_id=a.account_id)),0),
		COALESCE(SUM(d.amount_cents) FILTER (WHERE j.id IS NOT NULL AND
			d.credit_account_id<>a.account_id),0)
		FROM assets a JOIN accounts acc ON acc.id=a.account_id
		LEFT JOIN accounts cacc ON cacc.id=a.accumulated_account_id
		LEFT JOIN opening_balances o ON o.id=a.opening_id
		LEFT JOIN postings ap ON ap.id=a.acquisition_posting_id
		LEFT JOIN journal_entries aj ON aj.id=ap.entry_id
		LEFT JOIN asset_disposals disp ON disp.asset_id=a.id
		LEFT JOIN journal_entries dj ON dj.id=disp.journal_entry_id AND dj.date<=?1
		LEFT JOIN asset_depreciations d ON d.asset_id=a.id
		LEFT JOIN journal_entries j ON j.id=d.journal_entry_id AND j.date<=?1
		WHERE MAX(a.acquired_date,COALESCE(o.cutover_date,''),COALESCE(aj.date,''))<=?1
			AND (a.disposed_date IS NULL OR a.disposed_date>=?2 OR dj.id IS NULL)
		GROUP BY a.id ORDER BY a.acquired_date,a.id`, s.ToDate, s.FromDate)
	if err != nil {
		return fmt.Errorf("query balance specification assets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a BalanceSpecAsset
		var direct, contra int64
		if err := rows.Scan(&a.ID, &a.Name, &a.Account, &a.AccumulatedAccount, &a.AcquiredDate, &a.OpeningDate,
			&a.DisposedDate, &a.AcquisitionPosting, &a.DisposalEntry, &a.CostCents, &direct, &contra); err != nil {
			return fmt.Errorf("read balance specification asset: %w", err)
		}
		if a.DisposalEntry == 0 {
			a.ClosingCostCents, a.AccumulatedCents = a.CostCents-direct, -contra
			a.NetCents = a.ClosingCostCents + a.AccumulatedCents
		}
		s.FixedAssets = append(s.FixedAssets, a)
	}
	return rows.Err()
}

func (s *BalanceSpecification) loadAccruals(ctx context.Context, q ledger.Querier) error {
	schedules, err := ledger.ListAccruals(ctx, q, 0, "", "")
	if err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, `SELECT a.id, SUM(CASE WHEN acc.type='asset' THEN p.debit_cents-p.credit_cents
		ELSE p.credit_cents-p.debit_cents END), MAX(j.date)
		FROM accrual_schedules a JOIN accounts acc ON acc.id=a.clearing_account_id
		JOIN journal_entries j ON j.source_type=? AND j.source_id=a.id
		JOIN postings p ON p.entry_id=j.id AND p.account_id=acc.id
		WHERE j.date<=? GROUP BY a.id`, ledger.SourceAccrual, s.ToDate)
	if err != nil {
		return fmt.Errorf("query balance specification accruals: %w", err)
	}
	defer rows.Close()
	type carried struct {
		cents int64
		date  string
	}
	balances := map[int64]carried{}
	for rows.Next() {
		var id int64
		var b carried
		if err := rows.Scan(&id, &b.cents, &b.date); err != nil {
			return fmt.Errorf("read balance specification accrual: %w", err)
		}
		balances[id] = b
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, a := range schedules {
		b := balances[a.ID]
		if b.date == "" || b.cents == 0 && b.date < s.FromDate && a.EndDate < s.FromDate {
			continue
		}
		if a.SourceDate > s.ToDate {
			a.InitialEntry = 0
		}
		if a.CancelDate > s.ToDate {
			a.CancelEntry, a.CancelDate, a.CancelReason = nil, "", ""
		}
		for i := range a.Periods {
			if a.Periods[i].EndDate > s.ToDate {
				a.Periods[i].EntryID = nil
			}
		}
		s.Accruals = append(s.Accruals, BalanceSpecAccrual{AccrualSchedule: a, ClosingCents: b.cents})
	}
	return nil
}

func (s *BalanceSpecification) tieSchedules(ctx context.Context, q ledger.Querier) error {
	asset, accrual := map[string]int64{}, map[string]int64{"1980": 0, "2980": 0}
	for _, a := range s.FixedAssets {
		asset[a.Account] += a.ClosingCostCents
		if a.AccumulatedAccount != "" {
			asset[a.AccumulatedAccount] += a.AccumulatedCents
		}
	}
	for _, a := range s.Accruals {
		accrual[a.ClearingCode] += a.ClosingCents
	}
	seen := map[string]bool{}
	for _, a := range s.Accounts {
		seen[a.Code] = true
		if sum, ok := asset[a.Code]; ok || a.ScheduleKind == "assets" {
			a.ScheduleKind, a.ScheduleCents = "assets", sum
		}
		if sum, ok := accrual[a.Code]; ok {
			a.ScheduleKind, a.ScheduleCents = "accruals", sum
		}
		if a.ScheduleKind != "" {
			a.ScheduleDifference = a.ClosingCents - a.ScheduleCents
			s.Reconciled = s.Reconciled && a.ScheduleDifference == 0
		}
	}
	for _, register := range []struct {
		kind string
		sums map[string]int64
	}{{"assets", asset}, {"accruals", accrual}} {
		for code, sum := range register.sums {
			if seen[code] || sum == 0 {
				continue
			}
			a, err := ledger.GetAccountByCode(ctx, q, code)
			if err != nil {
				return err
			}
			row := specAccount(ledger.TrialBalanceRow{AccountID: a.ID, Code: a.Code, NameFI: a.NameFI, NameEN: a.NameEN, Type: a.Type})
			row.ScheduleKind, row.ScheduleCents, row.ScheduleDifference = register.kind, sum, -sum
			s.Accounts = append(s.Accounts, row)
			s.Reconciled = false
		}
	}
	slices.SortFunc(s.Accounts, func(a, b *BalanceSpecAccount) int { return strings.Compare(a.Code, b.Code) })
	return nil
}

func (s *BalanceSpecification) tieVAT() {
	controls := map[string]BalanceSpecVATControl{}
	for _, m := range s.VAT {
		c := controls[m.Account]
		c.Account = m.Account
		if len(m.Returns) == 0 {
			c.UnlinkedCents += m.Cents
		} else {
			c.LinkedCents += m.Cents
		}
		controls[m.Account] = c
	}
	for _, a := range s.Accounts {
		if c, ok := controls[a.Code]; ok {
			c.ClosingCents = a.ClosingCents
			controls[a.Code] = c
		}
	}
	for _, code := range slices.Sorted(maps.Keys(controls)) {
		c := controls[code]
		c.DifferenceCents = c.ClosingCents - c.LinkedCents - c.UnlinkedCents
		s.Reconciled = s.Reconciled && c.DifferenceCents == 0
		s.VATControls = append(s.VATControls, c)
	}
}

func (s *BalanceSpecification) loadVAT(ctx context.Context, q ledger.Querier) error {
	rows, err := q.QueryContext(ctx, `WITH refs(entry_id, snapshot_id) AS (
		SELECT j.id, j.source_id FROM journal_entries j WHERE j.source_type='vat_transfer'
		UNION SELECT v.journal_entry_id, v.snapshot_id FROM vat_settlements v
		UNION SELECT v.reversal_entry_id, v.snapshot_id FROM vat_settlements v WHERE v.reversal_entry_id IS NOT NULL
		UNION SELECT json_extract(e.value,'$.journal_entry_id'), sn.id
			FROM vat_return_snapshots sn, json_each(sn.events_json) e
	), movements AS (
		SELECT a.code, j.date, j.id, j.number, j.source_type, j.description,
			SUM(CASE WHEN a.type='asset' THEN p.debit_cents-p.credit_cents ELSE p.credit_cents-p.debit_cents END) AS cents
		FROM journal_entries j JOIN postings p ON p.entry_id=j.id JOIN accounts a ON a.id=p.account_id
		WHERE j.date<=?1 AND `+ledger.VATAccountsSQL+` GROUP BY a.id,j.id
	)
	SELECT m.code,m.date,m.id,m.number,m.source_type,m.description,m.cents,
		COALESCE(sn.id,0),COALESCE(sn.period,''),COALESCE(sn.revision,0),COALESCE(v.vero_reference,''),
		COALESCE(v.receipt_voucher_id,0),COALESCE(v.submitted_at,'')
	FROM movements m LEFT JOIN refs r ON r.entry_id=m.id
	LEFT JOIN vat_return_snapshots sn ON sn.id=r.snapshot_id
	LEFT JOIN vat_return_submissions v ON v.snapshot_id=sn.id
	ORDER BY m.code,m.date,m.id,sn.period,sn.revision`, s.ToDate)
	if err != nil {
		return fmt.Errorf("query balance specification VAT: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m BalanceSpecVATMovement
		var r BalanceSpecVATReturn
		if err := rows.Scan(&m.Account, &m.Date, &m.EntryID, &m.Voucher, &m.SourceType, &m.Description, &m.Cents,
			&r.ID, &r.Period, &r.Revision, &r.SubmissionRef, &r.ReceiptVoucherID, &r.SubmittedAt); err != nil {
			return fmt.Errorf("read balance specification VAT: %w", err)
		}
		n := len(s.VAT)
		if n == 0 || s.VAT[n-1].EntryID != m.EntryID || s.VAT[n-1].Account != m.Account {
			s.VAT = append(s.VAT, m)
			n++
		}
		if r.ID != 0 {
			s.VAT[n-1].Returns = append(s.VAT[n-1].Returns, r)
		}
	}
	return rows.Err()
}
