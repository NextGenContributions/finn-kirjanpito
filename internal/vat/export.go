package vat

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strconv"

	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

// ExportCSV renders a period's return as UTF-8 CSV: the official fields
// (section "box"), information lines, the descriptive breakdown, both
// reconciliation sides and every variance and warning.
func ExportCSV(s ReturnSummary, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	amount := func(c int64) string { return money.FormatAmount(c, lang) }
	rows := [][]string{{"period", "due_date", "status", "section", "field", "item", "label", "amount_eur"}}
	add := func(section, field, item, label, value string) {
		rows = append(rows, []string{s.Period.Code, s.Period.DueDate, s.Status, section, field, item, label, value})
	}

	if s.IsNil {
		add("box", NilField, "no_activity", i18n.T(lang, "vatbox.no_activity"), "1")
	}
	for _, b := range s.Boxes {
		section := "box"
		if !b.Supported {
			continue
		}
		if b.Field == "" {
			section = "info"
		}
		add(section, b.Field, b.Code, i18n.T(lang, b.LabelKey()), amount(b.Cents))
		if b.Group == GroupDomesticTax {
			add("info", "", b.Code+"_base", i18n.T(lang, "vat.base_info"), amount(b.BaseCents))
		}
	}

	detail := []struct {
		item  string
		cents int64
	}{
		{"sales_net_25_5", s.SalesNet2550Cents},
		{"sales_vat_25_5", s.SalesVAT2550Cents},
		{"sales_net_24_0", s.SalesNet2400Cents},
		{"sales_vat_24_0", s.SalesVAT2400Cents},
		{"sales_net_14_0", s.SalesNet1400Cents},
		{"sales_vat_14_0", s.SalesVAT1400Cents},
		{"sales_net_13_5", s.SalesNet1350Cents},
		{"sales_vat_13_5", s.SalesVAT1350Cents},
		{"sales_net_10_0", s.SalesNet1000Cents},
		{"sales_vat_10_0", s.SalesVAT1000Cents},
		{"sales_net_eu_b2b_0", s.SalesNetEUB2BCents},
		{"sales_net_eu_goods_0", s.SalesNetEUGoodsCents},
		{"sales_net_eu_services_0", s.SalesNetEUServicesCents},
		{"sales_net_non_eu_services", s.SalesNetNonEUServicesCents},
		{"sales_net_exempt_0", s.SalesNetZeroCents},
		{"sales_net_zero_rated", s.SalesNetZeroRatedCents},
		{"sales_net_exempt", s.SalesNetExemptCents},
		{"sales_net_out_of_scope", s.SalesNetOutOfScopeCents},
		{"purchases_domestic_net", s.PurchasesDomesticNetCents},
		{"purchases_domestic_vat", s.PurchasesDomesticVATCents},
		{"purchases_exempt_net", s.PurchasesExemptNetCents},
		{"purchases_out_of_scope_net", s.PurchasesOutOfScopeNetCents},
		{"purchases_reverse_charge_net", s.PurchasesReverseChargeNetCents},
		{"purchases_reverse_charge_vat", s.PurchasesReverseChargeVATCents},
		{"purchases_eu_goods_net", s.PurchasesEUGoodsNetCents},
		{"purchases_eu_goods_vat", s.PurchasesEUGoodsVATCents},
		{"purchases_eu_services_net", s.PurchasesEUServicesNetCents},
		{"purchases_eu_services_vat", s.PurchasesEUServicesVATCents},
		{"purchases_non_eu_services_net", s.PurchasesNonEUServicesNetCents},
		{"purchases_non_eu_services_vat", s.PurchasesNonEUServicesVATCents},
		{"purchases_reverse_charge_deductible_vat", s.PurchasesReverseChargeDeductibleCents},
		{"purchases_non_deductible_vat", s.PurchasesNonDeductibleVATCents},
		{"manual_output_vat", s.ManualOutputVATCents},
		{"manual_input_vat", s.ManualInputVATCents},
		{"total_output_vat", s.TotalOutputVATCents},
		{"total_input_vat", s.TotalInputVATCents},
		{"net_vat_payable", s.NetPayableCents},
	}
	for _, d := range detail {
		add("detail", "", d.item, "", amount(d.cents))
	}

	r := s.Reconciliation
	for _, d := range []struct {
		item  string
		cents int64
	}{
		{"event_output", r.EventOutput}, {"event_input", r.EventInput}, {"event_net", r.EventNet},
		{"ledger_output", r.LedgerOutput}, {"ledger_input", r.LedgerInput}, {"ledger_net", r.LedgerNet},
		{"ledger_settlement", r.LedgerSettlement}, {"non_deductible_on_vat_accounts", r.NonDeductibleOnVATAccounts},
	} {
		add("reconciliation", "", d.item, "", amount(d.cents))
	}
	for _, a := range r.Accounts {
		add("reconciliation", "", "account_"+a.Code+"_tax", csvsafe.Cell(a.Name(lang)), amount(a.Tax))
	}
	for _, v := range s.Variances {
		add("variance", csvsafe.Cell(v.Box), csvsafe.Cell(v.Kind), csvsafe.Cell(v.Text(lang)), amount(v.DiffCents))
	}
	for _, wn := range s.Warnings {
		add("warning", "", wn.Code, wn.Text(lang), "")
	}
	if s.HasUnclassifiedVAT {
		add("detail", "", "unclassified_vat_postings", "", strconv.Itoa(len(s.UnclassifiedVATPostings)))
	}
	if s.Snapshot != nil {
		add("snapshot", "", "revision", s.Snapshot.ConfirmedAt, strconv.Itoa(s.Snapshot.Revision))
	}

	if err := w.WriteAll(rows); err != nil {
		return nil, fmt.Errorf("write vat csv: %w", err)
	}
	return buf.Bytes(), nil
}

// ExportRevisionCSV renders one confirmed revision as a summary for manual
// entry in OmaVero. It is explicitly not a Vero submission file: there is no
// verified Vero or Ilmoitin interface here, and downloading it changes
// nothing. It lists the frozen fields, the correction reason and delta of a
// replacement revision, and any recorded submission evidence.
func ExportRevisionCSV(rev *Revision, lang string) ([]byte, error) {
	if rev == nil || rev.Snapshot() == nil {
		return nil, ErrRevisionNotFound
	}
	sn := rev.Snapshot()
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	amount := func(c int64) string { return money.FormatAmount(c, lang) }
	rows := [][]string{{"period", "revision", "section", "field", "item", "label", "value"}}
	add := func(section, field, item, label, value string) {
		rows = append(rows, []string{sn.Period, rev.Label, section, field, item, label, value})
	}
	add("notice", "", "not_a_submission_file", i18n.T(lang, "vat.summary_notice"), "")
	add("meta", "", "period_start", "", sn.PeriodStart)
	add("meta", "", "period_end", "", sn.PeriodEnd)
	add("meta", "", "due_date", "", sn.DueDate)
	add("meta", "", "confirmed_at", "", sn.ConfirmedAt)
	add("meta", "", "input_digest", "", sn.InputDigest)
	add("meta", "", "stage", "", rev.Stage)
	if rev.TransferEntryID != 0 {
		add("meta", "", "transfer_entry_id", "", strconv.FormatInt(rev.TransferEntryID, 10))
	}
	if sn.IsNil {
		add("field", NilField, "no_activity", i18n.T(lang, "vatbox.no_activity"), "1")
	}
	for _, b := range sn.Boxes {
		if !b.Supported || b.Field == "" {
			continue
		}
		add("field", b.Field, b.Code, i18n.T(lang, "vatbox."+b.Code), amount(b.Cents))
	}
	if c := rev.Correction; c != nil {
		add("correction", "", "replaces", "", c.PreviousLabel)
		add("correction", "", "reason", "", csvsafe.Cell(c.Reason))
		for _, d := range c.Delta {
			value := amount(d.DeltaCents)
			if d.Field == NilField {
				value = d.Format(d.DeltaCents, lang)
			}
			add("delta", d.Field, d.Code, d.Format(d.PreviousCents, lang)+" → "+d.Format(d.CurrentCents, lang), value)
		}
	}
	if sub := rev.Submission; sub != nil {
		add("submission", "", "channel", "", sub.Channel)
		add("submission", "", "submitted_at", "", sub.SubmittedAt)
		add("submission", "", "vero_reference", "", csvsafe.Cell(sub.VeroReference))
		if sub.Accepted {
			add("submission", "", "accepted_on", "", sub.AcceptedOn)
			add("submission", "", "acceptance_reference", "", csvsafe.Cell(sub.AcceptanceReference))
		}
	}
	if err := w.WriteAll(rows); err != nil {
		return nil, fmt.Errorf("write vat revision csv: %w", err)
	}
	return buf.Bytes(), nil
}
