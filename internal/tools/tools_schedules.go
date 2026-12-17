package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

var scheduleDirty = []string{"assets", "accruals", "yearend", "journal", "reports", "dashboard"}

func assetSaveSchema(update bool) json.RawMessage {
	const extra = `,"category":{"type":"string","maxLength":100},"method":{"type":"string","enum":["straight_line"]},` +
		`"depreciation_account_code":{"type":"string","minLength":1},"accumulated_account_id":{"type":"integer","minimum":1},` +
		`"accumulated_account_code":{"type":"string","minLength":1},"acquisition_posting_id":{"type":"integer","minimum":1}`
	fields, required := assetFields+extra, assetRequired
	if update {
		fields = `"asset_id":{"type":"integer","minimum":1},` + fields
		required = `"asset_id",` + required
	}
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":[` + required + `],"properties":{` + fields + `}}`)
}

func (r *Registry) registerSchedules() {
	tools := []Tool{
		{Name: "asset_list", Description: "List the fixed asset register and the posted or planned depreciation for the selected financial year", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("assets")},
		{Name: "asset_create", Description: "Register a straight-line asset. Link the posted purchase/manual cost debit with acquisition_posting_id; registration does not book the acquisition. Default contra accounts: 1230→1239, 1250→1259.",
			AdminOnly: true, Mode: ModeWrite, DirtyKeys: scheduleDirty, InputSchema: assetSaveSchema(false), Handler: yearendAssetSave(false)},
		{Name: "asset_update", Description: "Replace asset details. Include the existing acquisition posting link if keeping it. Posted years freeze structural changes; use asset_dispose to record disposal.",
			AdminOnly: true, Mode: ModeWrite, DirtyKeys: scheduleDirty, InputSchema: assetSaveSchema(true), Handler: yearendAssetSave(true)},
		{Name: "asset_post_depreciation", Description: "Post the selected financial year's outstanding straight-line depreciation as a single entry with lines per asset; retries do not repost.",
			AdminOnly: true, Mode: ModeDestructive, DirtyKeys: scheduleDirty, InputSchema: json.RawMessage(yearSchema), Handler: yearendWrite("depreciation")},
		{Name: "asset_dispose", Description: "Post disposal, including depreciation through the disposal month and the gain or loss. For a sale, pass net proceeds and the already-posted revenue posting ID, or explicitly confirm a non-VAT bank sale. For scrapping, pass zero proceeds. Does not post VAT.",
			AdminOnly: true, Mode: ModeDestructive, DirtyKeys: scheduleDirty,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["asset_id","date","proceeds_cents","reference"],"properties":{"asset_id":{"type":"integer","minimum":1},"date":{"type":"string"},"proceeds_cents":{"type":"integer","minimum":0},"proceeds_posting_id":{"type":"integer","minimum":1},"non_vat_bank_sale":{"type":"boolean"},"reference":{"type":"string","minLength":1,"maxLength":1000}}}`), Handler: assetDispose},
		{Name: "accrual_create", Description: "Schedule recognition on a booked purchase line, sales line, or manual posting (source_kind manual). Omit amount_cents for the whole booked line excluding recoverable VAT. Choose one of months (equal monthly), end_date (daily-weighted to each month end), or ordered period_ends (daily-weighted custom periods). Posts only the source reclassification; use accrual_run for period postings.",
			AdminOnly: true, Mode: ModeDestructive, DirtyKeys: scheduleDirty,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["source_kind","source_line_id","template","start_date"],"properties":{"source_kind":{"type":"string","enum":["manual","purchase_invoice","sales_invoice"]},"source_line_id":{"type":"integer","minimum":1},"template":{"type":"string","enum":["prepaid_expense","deferred_income","late_expense","late_income"]},"start_date":{"type":"string"},"end_date":{"type":"string"},"months":{"type":"integer","minimum":1,"maximum":600},"period_ends":{"type":"array","minItems":1,"maxItems":600,"items":{"type":"string"}},"amount_cents":{"type":"integer","minimum":1}}}`), Handler: accrualCreate},
		{Name: "accrual_run", Description: "Post unposted periods ending through the given date. Locked bookkeeping periods are skipped and reported; retries post each period at most once.",
			AdminOnly: true, Mode: ModeDestructive, DirtyKeys: scheduleDirty,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["schedule_id","through_date"],"properties":{"schedule_id":{"type":"integer","minimum":1},"through_date":{"type":"string"}}}`), Handler: accrualRun},
		{Name: "accrual_cancel", Description: "Void only unposted accrual periods and release their remaining amount on an open date no earlier than the source or already-posted periods. Give the user's reason; posted periods stay unchanged.",
			AdminOnly: true, Mode: ModeDestructive, DirtyKeys: scheduleDirty,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["schedule_id","date","reason"],"properties":{"schedule_id":{"type":"integer","minimum":1},"date":{"type":"string"},"reason":{"type":"string","minLength":1,"maxLength":1000}}}`), Handler: accrualCancel},
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func assetDispose(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var in reports.DisposalInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	out, err := reports.DisposeAsset(ctx, cc.DB, in, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: out, Summary: "Posted asset disposal", Link: fmt.Sprintf("/journal/%d", out.JournalEntryID)}
}

func accrualCreate(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var in ledger.AccrualInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	id, err := ledger.CreateAccrual(ctx, cc.DB, in, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]int64{"schedule_id": id}, Summary: "Created accrual schedule and booked the source reclassification", Link: fmt.Sprintf("/accruals#schedule-%d", id)}
}

func accrualRun(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var in struct {
		ID      int64  `json:"schedule_id"`
		Through string `json:"through_date"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	out, err := ledger.RunAccrual(ctx, cc.DB, in.ID, in.Through, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: out, Summary: fmt.Sprintf("Posted %d accrual periods; skipped %d locked periods", len(out.Posted), len(out.Skipped)), Link: fmt.Sprintf("/accruals#schedule-%d", in.ID)}
}

func accrualCancel(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var in struct {
		ID     int64  `json:"schedule_id"`
		Date   string `json:"date"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	id, err := ledger.CancelAccrual(ctx, cc.DB, in.ID, in.Date, in.Reason, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]int64{"journal_entry_id": id}, Summary: "Cancelled unposted accrual periods", Link: fmt.Sprintf("/accruals#schedule-%d", in.ID)}
}
