package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

const (
	euSalesToolPath   = "/vat/eu-sales-list"
	euSalesPeriodProp = `"period":{"type":"string","pattern":"^\\d{4}-(0[1-9]|1[0-2])$"}`
	euSalesReviewProp = euSalesPeriodProp + `,"revision":{"type":"integer","minimum":0},"input_digest":{"type":"string","pattern":"^[a-f0-9]{64}$"}`
)

func (r *Registry) registerEUSalesList() {
	for _, t := range []Tool{
		{Name: "eu_sales_list_get", Description: "List EU sales months or get a month with signed buyer rows, issues, revision history, evidence and replacement deltas. Always monthly, even for quarterly VAT. Set worksheet=true for manual-entry CSV; revision selects a frozen worksheet.",
			Mode: ModeRead, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + euSalesPeriodProp +
				`,"worksheet":{"type":"boolean"},"revision":{"type":"integer","minimum":1}}}`), Handler: euSalesListGet},
		{Name: "eu_sales_list_confirm", Description: "Freeze the reviewed EU sales list locally. Use active_revision (0 before first confirmation) and input_digest from eu_sales_list_get. Nothing is sent to Vero.",
			Mode: ModeDestructive, DirtyKeys: vatFilingDirtyKeys, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period","revision","input_digest"],"properties":{` + euSalesReviewProp + `}}`), Handler: euSalesListConfirm(false)},
		{Name: "eu_sales_list_correct", Description: "Confirm a replacement for a submitted EU sales list after correcting the source facts. Supply the reviewed input_digest, active_revision and reason. Records full values and buyer deltas; prior revisions stay immutable.",
			Mode: ModeDestructive, DirtyKeys: vatFilingDirtyKeys, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period","revision","input_digest","reason"],"properties":{` + euSalesReviewProp + `,"reason":{"type":"string","minLength":1,"maxLength":1000}}}`), Handler: euSalesListConfirm(true)},
		{Name: "eu_sales_list_submit", Description: "Record Vero evidence after filing outside the app. Action submit needs channel; accept records separate acceptance. Each needs the date, active revision and Vero reference or receipt (attachment_id or filename and content_base64). Nothing is sent to Vero.",
			Mode: ModeDestructive, DirtyKeys: vatFilingDirtyKeys, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period","revision","action","date"],"properties":{` + euSalesPeriodProp +
				`,"revision":{"type":"integer","minimum":1},"action":{"type":"string","enum":["submit","accept"]},"channel":{"type":"string","enum":["omavero","file_upload","paper"]},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"reference":{"type":"string","maxLength":200},"attachment_id":{"type":"string"},"filename":{"type":"string"},"content_base64":{"type":"string"},"note":{"type":"string","maxLength":1000}}}`), Handler: euSalesListSubmit},
	} {
		if err := r.Register(t); err != nil {
			panic(err)
		}
	}
}

func euSalesListGet(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Period    string `json:"period"`
		Worksheet bool   `json:"worksheet"`
		Revision  int    `json:"revision"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	now := time.Now().UTC()
	if a.Revision != 0 && !a.Worksheet || a.Worksheet && a.Period == "" {
		return toolError("invalid_arguments", "Provide a month for a worksheet and select a revision only when requesting a worksheet")
	}
	if a.Period == "" {
		lists, err := vat.ListEUSalesLists(ctx, cc.DB, now)
		if err != nil {
			return domainError(err)
		}
		items := make([]map[string]any, 0, len(lists))
		for _, list := range lists {
			items = append(items, map[string]any{"period": list.Period, "stage": list.Stage, "totals": list.Figures.Totals,
				"blocked": len(list.Figures.Issues) != 0, "changed": list.Changed, "link": euSalesToolPath + "/month/" + list.Period.Code})
		}
		return ToolResult{Summary: i18n.T(cc.Lang, "eu_sales.title"), Link: euSalesToolPath,
			Data: map[string]any{"lists": items, "guidance": i18n.T(cc.Lang, "eu_sales.monthly"), "vero_guide": vat.EUSalesVeroGuide(cc.Lang)}}
	}
	list, err := vat.ComputeEUSalesList(ctx, cc.DB, a.Period, now)
	if err != nil {
		return domainError(err)
	}
	var worksheet map[string]any
	if a.Worksheet {
		rev, err := list.ExportRevision(a.Revision)
		if err != nil {
			return domainError(err)
		}
		csv, err := vat.ExportEUSalesWorksheet(rev, cc.Lang)
		if err != nil {
			return domainError(err)
		}
		worksheet = map[string]any{"filename": rev.WorksheetFilename(), "csv_content": string(csv)}
	}
	return euSalesListResponse(cc, list, worksheet)
}

func euSalesListResponse(cc CallContext, list vat.EUSalesList, worksheet map[string]any) ToolResult {
	link := euSalesToolPath + "/month/" + list.Period.Code
	summary := fmt.Sprintf("%s — %s · %s", i18n.T(cc.Lang, "eu_sales.title"), list.Period.Code, i18n.T(cc.Lang, "vat.stage_"+list.Stage))
	data := map[string]any{"list": list, "guidance": i18n.T(cc.Lang, "eu_sales.workflow"), "vero_guide": vat.EUSalesVeroGuide(cc.Lang), "print_url": link + "/print"}
	for key, value := range worksheet {
		data[key] = value
	}
	if len(list.Figures.Issues) != 0 {
		var messages []string
		for _, issue := range list.Figures.Issues {
			messages = append(messages, i18n.T(cc.Lang, "eu_sales.issue_"+issue.Problem))
		}
		data["error"], data["issue_messages"] = i18n.T(cc.Lang, "eu_sales.blocked"), messages
		delete(data, "print_url")
	}
	return ToolResult{Data: data, Summary: summary, Link: link}
}

func euSalesListConfirm(replacement bool) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a struct {
			Period   string `json:"period"`
			Revision int    `json:"revision"`
			Digest   string `json:"input_digest"`
			Reason   string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		if err := vat.ConfirmEUSalesList(ctx, cc.DB, vat.EUSalesConfirmInput{
			Period: a.Period, Revision: a.Revision, InputDigest: a.Digest, Reason: a.Reason, Replacement: replacement, UserID: &cc.User.ID,
		}); err != nil {
			return domainError(err)
		}
		return euSalesAfterAction(ctx, cc, a.Period)
	}
}

func euSalesListSubmit(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Period       string `json:"period"`
		Revision     int    `json:"revision"`
		Action       string `json:"action"`
		Date         string `json:"date"`
		Channel      string `json:"channel"`
		Reference    string `json:"reference"`
		Note         string `json:"note"`
		AttachmentID string `json:"attachment_id"`
		Filename     string `json:"filename"`
		Content      string `json:"content_base64"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if a.Action != "submit" && a.Action != "accept" {
		return toolError("invalid_arguments", "action must be submit or accept")
	}
	var receipt *files.Upload
	if a.AttachmentID != "" || a.Content != "" || a.Filename != "" {
		upload, closeUpload, fail := toolUpload(ctx, cc, a.AttachmentID, a.Filename, a.Content)
		if fail != nil {
			return *fail
		}
		defer closeUpload()
		receipt = upload
	}
	if err := vat.RecordEUSalesEvidence(ctx, cc.DB, cc.FileStore, vat.EUSalesEvidenceInput{
		Period: a.Period, Revision: a.Revision, Accept: a.Action == "accept", Date: a.Date,
		Channel: a.Channel, Reference: a.Reference, Note: a.Note, Receipt: receipt, UserID: &cc.User.ID,
	}); err != nil {
		return domainError(err)
	}
	return euSalesAfterAction(ctx, cc, a.Period)
}

func euSalesAfterAction(ctx context.Context, cc CallContext, period string) ToolResult {
	list, err := vat.ComputeEUSalesList(ctx, cc.DB, period, time.Now().UTC())
	if err != nil {
		return domainError(err)
	}
	return euSalesListResponse(cc, list, nil)
}
