package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

const openingPayloadProps = `"cutover_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},` +
	`"source_note":{"type":"string","maxLength":1000},` +
	`"balances":{"type":"array","maxItems":500,"items":{"type":"object","additionalProperties":false,"required":["account_code","amount_cents"],"properties":{"account_code":{"type":"string","minLength":1},"amount_cents":{"type":"integer"}}}},` +
	`"receivables":{"type":"array","maxItems":5000,"items":{"type":"object","additionalProperties":false,"required":["customer","invoice_number","date","amount_cents"],"properties":{"customer":{"type":"string","minLength":1,"maxLength":200},"invoice_number":{"type":"string","minLength":1,"maxLength":100},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"due_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"amount_cents":{"type":"integer","minimum":1}}}},` +
	`"payables":{"type":"array","maxItems":5000,"items":{"type":"object","additionalProperties":false,"required":["supplier","reference","date","amount_cents"],"properties":{"supplier":{"type":"string","minLength":1,"maxLength":200},"reference":{"type":"string","minLength":1,"maxLength":100},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"due_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"amount_cents":{"type":"integer","minimum":1}}}},` +
	`"assets":{"type":"array","maxItems":1000,"items":{"type":"object","additionalProperties":false,"required":["name","account_code","acquired_date","cost_cents","useful_life_years"],"properties":{"name":{"type":"string","minLength":1,"maxLength":200},"account_code":{"type":"string","minLength":1},"depreciation_account_code":{"type":"string"},"acquired_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"cost_cents":{"type":"integer","minimum":1},"accumulated_cents":{"type":"integer","minimum":0},"useful_life_years":{"type":"integer","minimum":1},"salvage_cents":{"type":"integer","minimum":0}}}},` +
	`"comparatives":{"type":"array","maxItems":500,"items":{"type":"object","additionalProperties":false,"required":["account_code","amount_cents"],"properties":{"account_code":{"type":"string","minLength":1},"amount_cents":{"type":"integer"}}}},` +
	`"comparative_balances":{"type":"array","maxItems":500,"items":{"type":"object","additionalProperties":false,"required":["account_code","amount_cents"],"properties":{"account_code":{"type":"string","minLength":1},"amount_cents":{"type":"integer"}}}},` +
	`"not_itemised":{"type":"boolean"},"not_itemised_attestation":{"type":"string","maxLength":1000}`

func (r *Registry) registerOpening() {
	tools := []Tool{
		{Name: "opening_balance_get", Description: "Get the opening balances (tilinavaus): the posted or skipped opening with its journal entry and open items, the staged draft with its live validation, and history",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`), Handler: openingGet},
		{Name: "opening_balance_preview", Description: "Validate opening balances without writing: balance sheet must tie (assets = liabilities + equity + year-to-date result) and itemised receivables/payables/fixed assets must equal their control accounts (1700, 2800, asset accounts). Returns errors, warnings, the opening entry lines and the digest that opening_balance_create needs. Omit the payload to preview the staged draft. Amounts are in the account's natural sign (positive = normal balance). comparatives are the prior financial year's income and expense totals; comparative_balances the balance sheet at the end of the prior financial year (needed for the comparatives of a mid-year cutover, must tie; with a first-day cutover they must equal the opening balances)",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + openingPayloadProps + `}}`), Handler: openingPreview},
		{Name: "opening_balance_create", Description: "Opening balances workflow. action post (default): post the reviewed payload (or the staged draft with use_draft) as one balanced opening entry dated the cutover, with receivables/payables as open invoices that later payments settle without new revenue or VAT; needs preview_digest from opening_balance_preview; repeating the posted payload is a no-op. action replace: reverse the posted opening and post the corrected one (needs reason; refused once the cutover month is VAT- or year-locked until an admin reopens it). action save_draft / discard_draft: stage or drop the draft. action skip: record that a new or dormant company has no opening balances (needs attestation)",
			Mode: ModeDestructive, AdminOnly: true, DirtyKeys: []string{"journal", "accounts", "reports", "dashboard", "sales", "purchases", "yearend", "vat"},
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"action":{"type":"string","enum":["post","replace","save_draft","discard_draft","skip"]},"use_draft":{"type":"boolean"},"preview_digest":{"type":"string","pattern":"^[0-9a-f]{64}$"},"reason":{"type":"string","maxLength":1000},"attestation":{"type":"string","maxLength":1000},` + openingPayloadProps + `}}`), Handler: openingCreate},
		{Name: "opening_items_import", Description: "Parse an itemised opening list from CSV text (kind receivables: customer, invoice_number, date, due_date, amount; payables: supplier, reference, date, due_date, amount; assets: name, account, acquired_date, cost, accumulated, useful_life_years, salvage, depreciation_account). Comma or semicolon separated, euro amounts, Finnish headers accepted. Writes nothing: pass the returned items to opening_balance_preview",
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["kind","csv"],"properties":{"kind":{"type":"string","enum":["receivables","payables","assets"]},"csv":{"type":"string","minLength":1,"maxLength":2000000}}}`), Handler: openingImport},
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

type openingArgs struct {
	ledger.OpeningInput
	Action        string `json:"action"`
	UseDraft      bool   `json:"use_draft"`
	PreviewDigest string `json:"preview_digest"`
	Reason        string `json:"reason"`
	Attestation   string `json:"attestation"`
}

func (a openingArgs) hasPayload() bool {
	in := a.OpeningInput
	return in.CutoverDate != "" || in.SourceNote != "" || len(in.Balances) > 0 || len(in.Receivables) > 0 ||
		len(in.Payables) > 0 || len(in.Assets) > 0 || len(in.Comparatives) > 0 || len(in.ComparativeBalances) > 0 || in.NotItemised
}

func openingError(err error, p *ledger.OpeningPreview) ToolResult {
	res := domainError(err)
	if p != nil {
		res.Data = map[string]any{"errors": p.Errors, "warnings": p.Warnings, "digest": p.Digest}
	}
	return res
}

func openingGet(ctx context.Context, cc CallContext, _ json.RawMessage) ToolResult {
	active, err := ledger.ActiveOpening(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	draft, err := ledger.DraftOpening(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	history, err := ledger.ListOpenings(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	data := map[string]any{"active": active, "draft": draft, "history": history, "link": "/opening"}
	if active != nil {
		items, itemsErr := invoicing.ListOpeningItems(ctx, cc.DB, active.ID)
		if itemsErr != nil {
			return domainError(itemsErr)
		}
		data["items"] = items
	}
	if draft != nil {
		p, previewErr := ledger.PreviewOpening(ctx, cc.DB, draft.Input)
		if previewErr != nil {
			return domainError(previewErr)
		}
		data["draft_preview"] = p
	}
	summary := "No opening balances recorded"
	switch {
	case active != nil && active.Status == ledger.OpeningSkipped:
		summary = "Opening balances skipped with an attestation"
	case active != nil:
		summary = fmt.Sprintf("Opening balances posted at %s", active.CutoverDate)
	}
	return ToolResult{Data: data, Summary: summary, Link: "/opening"}
}

func openingPreview(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a openingArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	in := a.OpeningInput
	if !a.hasPayload() {
		draft, err := ledger.DraftOpening(ctx, cc.DB)
		if err != nil {
			return domainError(err)
		}
		if draft == nil {
			return domainError(ledger.ErrOpeningNotFound)
		}
		in = draft.Input
	}
	p, err := ledger.PreviewOpening(ctx, cc.DB, in)
	if err != nil {
		return domainError(err)
	}
	summary := fmt.Sprintf("Opening preview: %d errors, %d warnings", len(p.Errors), len(p.Warnings))
	if p.AlreadyPosted {
		summary = "These opening balances are already posted; posting again changes nothing"
	}
	return ToolResult{Data: p, Summary: summary, Link: "/opening"}
}

func openingCreate(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a openingArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	user := &cc.User.ID
	switch a.Action {
	case "save_draft":
		id, err := invoicing.SaveOpeningDraft(ctx, cc.DB, a.OpeningInput, user)
		if err != nil {
			return domainError(err)
		}
		p, err := ledger.PreviewOpening(ctx, cc.DB, a.OpeningInput)
		if err != nil {
			return domainError(err)
		}
		return ToolResult{Data: map[string]any{"draft_id": id, "preview": p}, Summary: fmt.Sprintf("Saved opening draft #%d (%d errors)", id, len(p.Errors)), Link: "/opening"}
	case "discard_draft":
		if err := ledger.DiscardOpeningDraft(ctx, cc.DB, user); err != nil {
			return domainError(err)
		}
		return ToolResult{Summary: "Discarded the opening draft", Link: "/opening"}
	case "skip":
		o, err := invoicing.SkipOpening(ctx, cc.DB, a.CutoverDate, a.Attestation, user)
		if err != nil {
			return domainError(err)
		}
		return ToolResult{Data: map[string]any{"opening": o}, Summary: "Recorded that there are no opening balances", Link: "/opening"}
	}
	req := invoicing.OpeningRequest{ExpectedDigest: a.PreviewDigest, Replace: a.Action == "replace", Reason: a.Reason}
	if !a.UseDraft {
		if !a.hasPayload() {
			return toolError("invalid_arguments", "give the opening payload or use_draft")
		}
		in := a.OpeningInput
		req.Input = &in
	}
	res, err := invoicing.PostOpening(ctx, cc.DB, req, user)
	if err != nil {
		var p *ledger.OpeningPreview
		if errors.Is(err, ledger.ErrOpeningInvalid) || errors.Is(err, ledger.ErrOpeningStale) {
			in := a.OpeningInput
			if req.Input == nil {
				if draft, _ := ledger.DraftOpening(ctx, cc.DB); draft != nil {
					in = draft.Input
				}
			}
			if prev, prevErr := ledger.PreviewOpening(ctx, cc.DB, in); prevErr == nil {
				p = &prev
			}
		}
		return openingError(err, p)
	}
	link := fmt.Sprintf("/journal/%d", res.EntryID)
	summary := fmt.Sprintf("Posted opening balances at %s: entry %d, %d open receivables, %d open payables, %d assets",
		res.Opening.CutoverDate, res.EntryID, len(res.ReceivableIDs), len(res.PayableIDs), len(res.AssetIDs))
	switch {
	case res.AlreadyPosted:
		summary = "These opening balances were already posted; nothing was changed"
	case res.ReplacedID != nil:
		summary += fmt.Sprintf(" (replaced opening #%d)", *res.ReplacedID)
	}
	if res.Opening.NotItemised {
		summary += ". WARNING: receivables and payables are not itemised"
	}
	return ToolResult{Data: res, Summary: summary, Link: link}
}

func openingImport(_ context.Context, _ CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Kind string `json:"kind"`
		CSV  string `json:"csv"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	items, err := invoicing.ParseOpeningCSV(a.Kind, []byte(a.CSV))
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: items, Summary: fmt.Sprintf("Parsed %d %s (total %d cents); pass them to opening_balance_preview",
		items.Rows, a.Kind, items.TotalCents), Link: "/opening"}
}
