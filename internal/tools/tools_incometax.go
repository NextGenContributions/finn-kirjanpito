package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var incomeTaxDirty = []string{"yearend", "journal", "reports", "dashboard"}

const incomeTaxFilingNote = "Reading, previewing, exporting or recording the income tax workpaper never marks 6B as filed or submitted; use yearend_filing_record after filing outside the app."

func (r *Registry) registerIncomeTax() {
	tools := []Tool{
		{Name: "income_tax_get", Description: "Get the corporate income tax (yhteisövero) workpaper of a financial year (year = FY start year): accounting result before tax, reviewed adjustments with legal sources, loss carry-forward pool, tax-year rate, prepayments on 1765, tax already expensed on 9900, payable/refundable, plain-language steps, what-to-check hints, recorded entry and history. Supports 6B preparation; it is not tax advice and never records a 6B filing.",
			InputSchema: json.RawMessage(yearSchema), Handler: incomeTaxRead(false)},
		{Name: "income_tax_preview", Description: "Preview the income tax entry exactly as income_tax_post would record it: planned lines (Dr 9900 / Cr 1765 prepayments then 2940 payable, or Dr 1765 / Cr 9900 for a refund), default posting date, blockers and the digest to pass to income_tax_post. Optional what_if_adjustments show the effect of unsaved adjustments; a what-if result has no postable digest.",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"what_if_adjustments":{"type":"array","maxItems":50,"items":{"type":"object","additionalProperties":false,"required":["category","base_cents"],"properties":{"category":{"type":"string"},"base_cents":{"type":"integer","minimum":1}}}}}}`),
			Handler:     incomeTaxRead(true)},
		{Name: "income_tax_adjustments", Description: "Maintain the reviewed inputs of an unrecorded year: action add (category, base_cents = the booked amount, note; manual_add/manual_deduct need a note with the legal basis), remove (adjustment_id), add_loss (loss_year = FY start year, amount_cents and a note referencing Vero's loss confirmation; it supersedes that year's computed loss) or remove_loss (loss_id). Categories: fines_penalties, tax_interest_surcharges, representation_50 (half added back), nondeductible_interest, exempt_dividends, interest_carryforward_used, manual_add, manual_deduct.",
			AdminOnly: true, Mode: ModeWrite, DirtyKeys: incomeTaxDirty,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year","action"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"action":{"type":"string","enum":["add","remove","add_loss","remove_loss"]},"category":{"type":"string","enum":["fines_penalties","tax_interest_surcharges","representation_50","nondeductible_interest","exempt_dividends","interest_carryforward_used","manual_add","manual_deduct"]},"base_cents":{"type":"integer","minimum":1},"note":{"type":"string","maxLength":1000},"adjustment_id":{"type":"integer","minimum":1},"loss_year":{"type":"integer","minimum":1990,"maximum":2200},"amount_cents":{"type":"integer","minimum":1},"loss_id":{"type":"integer","minimum":1}}}`),
			Handler:     incomeTaxAdjust},
		{Name: "income_tax_post", Description: "Action post records the reviewed workpaper (digest from income_tax_preview) and books its VAT-neutral tax entry dated the financial year end or the chosen posting_date within the year. It passes a VAT-filed month but never a sealed year or a posted closing; retries do not post twice. Action reverse reverses the recorded workpaper and its entry with the user's reason (later years first). Never marks 6B as filed.",
			AdminOnly: true, Mode: ModeDestructive, DirtyKeys: incomeTaxDirty,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"action":{"type":"string","enum":["post","reverse"]},"digest":{"type":"string","pattern":"^[0-9a-f]{64}$"},"posting_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"reason":{"type":"string","maxLength":1000}}}`),
			Handler:     incomeTaxPost},
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func incomeTaxLink(year int) string { return fmt.Sprintf("/year-end/%d/income-tax", year) }

func incomeTaxRead(preview bool) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var in struct {
			Year   int                       `json:"year"`
			WhatIf []tax.CorporateAdjustment `json:"what_if_adjustments"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		wp, err := reports.BuildIncomeTaxWorkpaper(ctx, cc.DB, in.Year, time.Now().UTC())
		if err != nil {
			return domainError(err)
		}
		wp.Localize(cc.Lang)
		link := incomeTaxLink(in.Year)
		if !preview {
			return ToolResult{Data: map[string]any{"workpaper": wp, "link": link, "csv_url": link + "/export.csv", "print_url": link + "/print",
				"filed": false, "filing_note": incomeTaxFilingNote}, Summary: "Read the income tax workpaper", Link: link}
		}
		data := map[string]any{"year": in.Year, "posting_date": wp.PostingDate, "calculation": wp.Calc, "planned_lines": wp.Lines,
			"blockers": wp.Blockers, "can_record": wp.CanRecord(), "steps": wp.Steps, "checks": wp.Checks, "recorded": wp.Recorded,
			"recorded_stale": wp.RecordedStale, "filed": false, "filing_note": incomeTaxFilingNote, "link": link}
		if len(in.WhatIf) == 0 {
			data["digest"] = wp.Digest
			return ToolResult{Data: data, Summary: "Previewed the income tax entry", Link: link}
		}
		input := wp.Input
		input.Adjustments = append(append([]tax.CorporateAdjustment{}, input.Adjustments...), in.WhatIf...)
		calc, err := tax.ComputeCorporateTax(input)
		if err != nil {
			return domainError(err)
		}
		data["what_if"], data["calculation"], data["planned_lines"], data["can_record"] = true, calc, reports.PlanIncomeTaxLines(calc), false
		data["what_if_note"] = "What-if adjustments are not saved; add them with income_tax_adjustments and preview again to get a postable digest."
		return ToolResult{Data: data, Summary: "Previewed income tax with unsaved adjustments", Link: link}
	}
}

func incomeTaxAdjust(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var in struct {
		Year         int    `json:"year"`
		Action       string `json:"action"`
		Category     string `json:"category"`
		BaseCents    int64  `json:"base_cents"`
		Note         string `json:"note"`
		AdjustmentID int64  `json:"adjustment_id"`
		LossYear     int    `json:"loss_year"`
		AmountCents  int64  `json:"amount_cents"`
		LossID       int64  `json:"loss_id"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	var id int64
	var err error
	summary := ""
	switch in.Action {
	case "add":
		id, err = reports.AddIncomeTaxAdjustment(ctx, cc.DB, in.Year, reports.IncomeTaxAdjustmentInput{Category: in.Category, BaseCents: in.BaseCents, Note: in.Note}, &cc.User.ID)
		summary = "Added an income tax adjustment"
	case "remove":
		id, err = in.AdjustmentID, reports.RemoveIncomeTaxAdjustment(ctx, cc.DB, in.Year, in.AdjustmentID, &cc.User.ID)
		summary = "Removed an income tax adjustment"
	case "add_loss":
		id, err = reports.AddIncomeTaxLoss(ctx, cc.DB, reports.IncomeTaxLossInput{LossYear: in.LossYear, AmountCents: in.AmountCents, Note: in.Note}, &cc.User.ID)
		summary = "Recorded a confirmed tax loss"
	case "remove_loss":
		id, err = in.LossID, reports.RemoveIncomeTaxLoss(ctx, cc.DB, in.LossID, &cc.User.ID)
		summary = "Removed a confirmed tax loss"
	default:
		return toolError("invalid_arguments", "action must be add, remove, add_loss or remove_loss")
	}
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]int64{"id": id}, Summary: summary, Link: incomeTaxLink(in.Year)}
}

func incomeTaxPost(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var in struct {
		Year        int    `json:"year"`
		Action      string `json:"action"`
		Digest      string `json:"digest"`
		PostingDate string `json:"posting_date"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	var record reports.IncomeTaxRecord
	var err error
	summary := "Recorded the income tax workpaper"
	switch in.Action {
	case "", "post":
		if in.Digest == "" {
			result := toolError("income_tax_review_required", "Review the workpaper first")
			result.ErrorHint = "Call income_tax_preview, review it with the user and pass its digest."
			return result
		}
		record, err = reports.PostIncomeTax(ctx, cc.DB, in.Year, reports.IncomeTaxPostInput{Digest: in.Digest, PostingDate: in.PostingDate}, &cc.User.ID, time.Now().UTC())
	case "reverse":
		record, err = reports.ReverseIncomeTax(ctx, cc.DB, in.Year, in.Reason, &cc.User.ID)
		summary = "Reversed the income tax workpaper"
	default:
		return toolError("invalid_arguments", "action must be post or reverse")
	}
	if err != nil {
		return domainError(err)
	}
	link := incomeTaxLink(in.Year)
	if record.JournalEntryID != nil && record.Active() {
		link = fmt.Sprintf("/journal/%d", *record.JournalEntryID)
	}
	return ToolResult{Data: map[string]any{"record": record, "filed": false, "filing_note": incomeTaxFilingNote}, Summary: summary, Link: link}
}
