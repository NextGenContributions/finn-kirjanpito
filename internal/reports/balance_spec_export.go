package reports

import (
	"encoding/csv"
	"io"
	"strconv"
	"strings"
)

const balanceSpecHeader = "classification,from_date,to_date,row_type,account_code,date,due_date,entry_id,voucher_number,item_id,reference,counterpart,description,source_type,age_bucket,status,comparative_source,debit_cents,credit_cents,amount_cents,prior_closing_cents,opening_cents,closing_cents,trial_balance_cents,balance_sheet_cents,trial_difference_cents,balance_sheet_difference_cents,opening_difference_cents,unreconciled_cents"

// WriteBalanceSpecificationCSV writes the private, spreadsheet-safe listing.
func WriteBalanceSpecificationCSV(w io.Writer, spec BalanceSpecification) error {
	c := &booksCSV{writer: csv.NewWriter(w)}
	c.writer.UseCRLF = true
	if err := c.writer.Write(strings.Split(balanceSpecHeader, ",")); err != nil {
		return err
	}
	if err := writeBalanceSpecification(c, spec); err != nil {
		return err
	}
	c.writer.Flush()
	return c.writer.Error()
}

func writeBalanceSpecification(c *booksCSV, s BalanceSpecification) error {
	header := strings.Split(balanceSpecHeader, ",")
	type fields map[string]string
	row := func(kind, code string, f fields) error {
		cells := make([]string, len(header))
		cells[0], cells[1], cells[2], cells[3], cells[4] = "private_not_for_prh", s.FromDate, s.ToDate, kind, booksText(code)
		for i, k := range header[5:] {
			cells[i+5] = f[k]
		}
		return c.row(cells...)
	}
	status := "unreconciled"
	if s.Reconciled {
		status = "reconciled"
	}
	if err := row("report", "", fields{
		"description": booksText(s.Company.Name), "reference": booksText(s.Company.BusinessID), "date": s.PriorDate,
		"comparative_source": s.PriorSource, "status": status,
	}); err != nil {
		return err
	}
	for _, f := range []struct {
		kind              string
		cents, difference int64
	}{
		{"total_assets", s.AssetsCents, s.AssetDifferenceCents},
		{"total_equity_liabilities", s.EquityLiabilitiesCents, s.EquityLiabDifferenceCents},
		{"unclosed_profit_pma_bridge", s.UnclosedProfitCents, 0},
	} {
		if err := row(f.kind, "", fields{"closing_cents": decimal(f.cents), "unreconciled_cents": decimal(f.difference)}); err != nil {
			return err
		}
	}
	for _, a := range s.Accounts {
		f := fields{"description": booksText(a.NameFI + " / " + a.NameEN), "opening_cents": decimal(a.OpeningCents),
			"closing_cents": decimal(a.ClosingCents), "trial_balance_cents": decimal(a.BalanceCents), "balance_sheet_cents": decimal(a.StatementCents),
			"trial_difference_cents": decimal(a.TrialDifference), "balance_sheet_difference_cents": decimal(a.StatementDifference)}
		if s.PriorDate != "" {
			f["prior_closing_cents"] = decimal(a.PriorClosingCents)
		}
		if s.CompareOpening {
			f["opening_difference_cents"] = decimal(a.OpeningDifference)
		}
		if err := row("account", a.Code, f); err != nil {
			return err
		}
		if a.Inventory {
			if err := row("inventory_external_detail", a.Code, fields{"closing_cents": decimal(a.ClosingCents)}); err != nil {
				return err
			}
		}
		if a.ScheduleKind != "" {
			if err := row(a.ScheduleKind+"_control", a.Code, fields{"closing_cents": decimal(a.ScheduleCents),
				"trial_balance_cents": decimal(a.BalanceCents), "unreconciled_cents": decimal(a.ScheduleDifference)}); err != nil {
				return err
			}
		}
		for _, m := range a.Movements {
			kind := "movement"
			if m.OpeningImport {
				kind = "opening_import"
			}
			if err := row(kind, a.Code, fields{"date": m.Date, "entry_id": decimal(m.EntryID), "voucher_number": decimal(m.Voucher),
				"description": booksText(m.Description), "reference": booksText(m.SupportReference), "counterpart": booksText(strings.Join(m.Counterparts, "; ")),
				"source_type": booksText(m.SourceType), "debit_cents": decimal(m.DebitCents), "credit_cents": decimal(m.CreditCents),
				"amount_cents": decimal(m.ChangeCents)}); err != nil {
				return err
			}
		}
	}
	for _, control := range []BalanceSpecControl{s.AR, s.AP} {
		if err := row("item_control", control.Code, fields{"closing_cents": decimal(control.TotalCents),
			"trial_balance_cents": decimal(control.ControlCents), "unreconciled_cents": decimal(control.DifferenceCents)}); err != nil {
			return err
		}
		for _, b := range control.Ageing {
			if err := row("ageing", control.Code, fields{"age_bucket": b.Bucket, "amount_cents": decimal(b.Cents)}); err != nil {
				return err
			}
		}
		for _, item := range control.Items {
			if err := row("open_item", control.Code, fields{"date": item.Date, "due_date": item.DueDate,
				"item_id": decimal(item.ID), "reference": booksText(item.Number), "counterpart": booksText(item.Party),
				"age_bucket": item.Bucket, "closing_cents": decimal(item.OutstandingCents),
				"unreconciled_cents": decimal(item.HistoryDifferenceCents)}); err != nil {
				return err
			}
			for _, h := range item.History {
				if err := row(h.Kind, control.Code, fields{"date": h.Date, "entry_id": decimal(h.EntryID),
					"voucher_number": decimal(h.Voucher), "item_id": decimal(item.ID),
					"reference": booksText(h.Reference), "amount_cents": decimal(h.Cents)}); err != nil {
					return err
				}
			}
		}
	}
	for _, a := range s.FixedAssets {
		if err := row("fixed_asset", a.Account, fields{"date": a.AcquiredDate, "due_date": a.DisposedDate, "item_id": decimal(a.ID),
			"counterpart": booksText(a.AccumulatedAccount), "description": booksText(a.Name), "entry_id": positiveDecimal(a.DisposalEntry),
			"reference": positiveDecimal(a.AcquisitionPosting), "amount_cents": decimal(a.CostCents), "closing_cents": decimal(a.NetCents)}); err != nil {
			return err
		}
		if a.AccumulatedAccount != "" {
			if err := row("fixed_asset_contra", a.AccumulatedAccount, fields{"item_id": decimal(a.ID), "closing_cents": decimal(a.AccumulatedCents)}); err != nil {
				return err
			}
		}
	}
	for _, a := range s.Accruals {
		if err := row("accrual", a.ClearingCode, fields{"date": a.SourceDate, "entry_id": decimal(a.SourceEntry),
			"item_id": decimal(a.ID), "counterpart": booksText(a.ResultCode), "description": a.Template, "reference": positiveDecimal(a.InitialEntry),
			"amount_cents": decimal(a.AmountCents), "closing_cents": decimal(a.ClosingCents)}); err != nil {
			return err
		}
		for _, p := range a.Periods {
			if err := row("accrual_period", a.ClearingCode, fields{"date": p.StartDate, "due_date": p.EndDate,
				"entry_id": optionalInt(p.EntryID), "item_id": decimal(a.ID), "amount_cents": decimal(p.Cents)}); err != nil {
				return err
			}
			if a.CancelEntry != nil {
				if err := row("accrual_cancellation", a.ClearingCode, fields{"date": a.CancelDate, "entry_id": optionalInt(a.CancelEntry),
					"item_id": decimal(a.ID), "description": booksText(a.CancelReason)}); err != nil {
					return err
				}
			}
		}
		for _, control := range s.VATControls {
			if err := row("vat_linked", control.Account, fields{"amount_cents": decimal(control.LinkedCents)}); err != nil {
				return err
			}
			if err := row("vat_unlinked", control.Account, fields{"amount_cents": decimal(control.UnlinkedCents),
				"closing_cents": decimal(control.ClosingCents), "unreconciled_cents": decimal(control.DifferenceCents)}); err != nil {
				return err
			}
		}
	}
	for _, m := range s.VAT {
		refs := make([]string, 0, len(m.Returns))
		for _, r := range m.Returns {
			refs = append(refs, r.Label())
		}
		if err := row("vat_movement", m.Account, fields{"date": m.Date, "entry_id": decimal(m.EntryID), "voucher_number": decimal(m.Voucher),
			"source_type": booksText(m.SourceType), "description": booksText(m.Description), "reference": booksText(strings.Join(refs, "; ")),
			"amount_cents": decimal(m.Cents)}); err != nil {
			return err
		}
	}
	if s.PriorPeriodMismatch {
		if err := row("prior_period_mismatch", "", fields{"date": s.PriorDate}); err != nil {
			return err
		}
	}
	if s.StatementVersion != 0 {
		return row("sealed_version", "", fields{"reference": strconv.Itoa(s.StatementVersion)})
	}
	if s.LegacyLive {
		return row("legacy_live_not_sealed", "", nil)
	}
	return nil
}

func positiveDecimal(n int64) string {
	if n == 0 {
		return ""
	}
	return decimal(n)
}
