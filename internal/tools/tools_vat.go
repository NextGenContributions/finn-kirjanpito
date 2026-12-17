package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

// vatReturnPayload is the tool form of a computed return. It carries the
// same ReturnSummary the web page renders, so the figures are identical.
func vatReturnPayload(s vat.ReturnSummary, lang string) map[string]any {
	boxes := make([]map[string]any, 0, len(s.Boxes))
	for _, b := range s.Boxes {
		boxes = append(boxes, map[string]any{
			"code": b.Code, "field": b.Field, "group": string(b.Group), "label": i18n.T(lang, b.LabelKey()), "hint": i18n.T(lang, b.HintKey()),
			"cents": b.Cents, "eur": money.FormatEUR(b.Cents, lang), "base_cents": b.BaseCents, "rates": b.Rates,
			"reported": b.Field != "" && b.Supported, "supported": b.Supported, "eu_sales_list": b.EUSalesList, "events": b.Events,
		})
	}
	variances := make([]map[string]any, 0, len(s.Variances))
	for _, v := range s.Variances {
		variances = append(variances, map[string]any{
			"kind": v.Kind, "box": v.Box, "account": v.Account, "journal_entry_id": v.EntryID, "journal_entry_number": v.EntryNumber,
			"posting_id": v.PostingID, "source_type": v.SourceType, "source_id": v.SourceID,
			"line_id": v.LineID, "source_cents": v.SourceCents,
			"event_cents": v.EventCents, "ledger_cents": v.LedgerCents, "diff_cents": v.DiffCents, "message": v.Text(lang), "link": v.Link,
		})
	}
	warnings := make([]map[string]any, 0, len(s.Warnings))
	for _, w := range s.Warnings {
		warnings = append(warnings, map[string]any{"code": w.Code, "message": w.Text(lang)})
	}
	out := map[string]any{
		"period": s.Period, "vat_registered": s.VATRegistered, "calc_start": s.CalcStart, "calc_end": s.CalcEnd,
		"box_rule_version": s.RuleVersion, "boxes": boxes, "mytax_boxes": s.FieldCents(), "no_activity_056": s.IsNil,
		"events": s.Events, "reconciliation": s.Reconciliation, "variances": variances, "warnings": warnings,
		"eu_sales_list_reconciliation": s.EUSalesReconciliation,
		"status":                       s.Status, "input_digest": s.InputDigest, "used_legacy_path": s.UsedLegacyPath,
		"has_ledger_variance": s.HasLedgerVariance, "is_nil": s.IsNil, "is_filed": s.Filing.Submitted(), "is_overdue": s.IsOverdue,
		"history_conflict": s.HistoryConflict, "can_confirm": s.CanConfirm, "can_mark_filed": s.CanConfirm,
		"has_unclassified_vat": s.HasUnclassifiedVAT, "unclassified_vat_postings": s.UnclassifiedVATPostings,
		"event_documents": s.EventDocuments, "legacy_documents": s.LegacyDocuments,
		"link": "/vat/" + s.Period.Code,
	}
	if s.PaymentInstruction != nil {
		out["payment_instruction"] = s.PaymentInstruction
	}
	if s.Snapshot != nil {
		out["snapshot"] = map[string]any{
			"id": s.Snapshot.ID, "revision": s.Snapshot.Revision, "confirmed_at": s.Snapshot.ConfirmedAt, "input_digest": s.Snapshot.InputDigest,
			"rule_version": s.Snapshot.RuleVersion, "net_payable_cents": s.Snapshot.NetPayableCents, "fields": s.Snapshot.FieldCents(),
			"matches_current": s.Snapshot.InputDigest == s.InputDigest, "no_activity_056": s.Snapshot.IsNil,
			"label": vat.RevisionLabel(s.Snapshot.Revision),
		}
	}
	vatFilingPayload(out, s, lang)
	switch {
	case s.HasUnclassifiedVAT:
		out["error"] = fmt.Sprintf("%d manual VAT posting(s) are unclassified and excluded from the return boxes; classify them with journal_vat_classify before confirming.", len(s.UnclassifiedVATPostings))
	case len(s.Variances) > 0:
		out["error"] = fmt.Sprintf("%d variance(s) between the tax events and the VAT ledger accounts; resolve them before vat_return_confirm.", len(s.Variances))
	}
	return out
}

func vatReturnConfirm(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var args struct {
		Period      string `json:"period"`
		InputDigest string `json:"input_digest"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	period, err := vat.ParsePeriod(ctx, cc.DB, args.Period)
	if err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	sn, err := vat.ConfirmReturn(ctx, cc.DB, period, &cc.User.ID, args.InputDigest)
	if err != nil {
		return domainError(err)
	}
	filing, err := vat.LoadFiling(ctx, cc.DB, period.Code)
	if err != nil {
		return domainError(err)
	}
	link := "/vat/" + period.Code
	data := map[string]any{
		"period": period.Code, "locked_months": period.Months, "status": vat.StatusConfirmed, "link": link,
		"snapshot_id": sn.ID, "revision": sn.Revision, "input_digest": sn.InputDigest,
		"net_payable_cents": sn.NetPayableCents, "mytax_boxes": sn.FieldCents(), "is_nil": sn.IsNil, "no_activity_056": sn.IsNil,
	}
	data["label"] = vat.RevisionLabel(sn.Revision)
	data["stage"] = filing.Stage
	data["is_filed"] = filing.Submitted()
	data["transfer_entry_id"] = sn.TransferEntryID
	if filing.TransferPending {
		data["next"] = i18n.T(cc.Lang, "vat.next_review_transfer")
	} else if !filing.Submitted() {
		data["next"] = "Confirmed locally only: nothing was sent to Vero. Submit the figures in OmaVero, then record the evidence with vat_return_submit; record the payment or refund with vat_settlement."
	}
	return ToolResult{Data: data, Summary: "Confirmed VAT return " + period.Code + " locally (nothing sent to Vero)", Link: link}
}
