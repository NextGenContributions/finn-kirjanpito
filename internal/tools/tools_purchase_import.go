package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/docproc"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
)

func importFieldEnum() string { return enumJSON(invoicing.ImportFieldNames) }

func importValuesSchema() string {
	props := make([]string, 0, len(invoicing.ImportFieldNames))
	for _, f := range invoicing.ImportFieldNames {
		props = append(props, fmt.Sprintf(`%q:{"type":"string","maxLength":200}`, f))
	}
	return `{"type":"object","additionalProperties":false,"properties":{` + strings.Join(props, ",") + `}}`
}

func (r *Registry) registerPurchaseImport() {
	tools := []Tool{
		{Name: "purchase_import_extract", Description: "Read a supplier invoice PDF locally (text layer only, no OCR, no external model) and stage it on a new purchase draft with proposed supplier, business ID, invoice number, dates, currency, net/VAT/gross, VAT rate, IBAN and reference, each with confidence, source snippet and location, plus duplicate candidates. Give attachment_id, or filename and content_base64. Give only draft_id to re-read a stored proposal. Never posts: show the user every field and snippet, then save the reviewed values with purchase_import_commit. Scanned or image-only files report no text layer and propose nothing; ask the user to enter the values.",
			Mode: ModeWrite, DirtyKeys: []string{"purchases"},
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + draftIDProperty + `,"attachment_id":{"type":"string","minLength":1},"filename":{"type":"string","minLength":1},"content_base64":{"type":"string","minLength":1}}}`),
			Handler:     purchaseImportExtract},
		{Name: "purchase_import_commit", Description: "Save the user's review of an imported invoice on its draft (draft only, never posts). values holds corrected fields (omitted fields keep the shown value); confirmed lists low-confidence fields the user checked against the original and accepts unchanged; duplicate_reason is required when duplicates are listed. Values the assistant supplies are labelled AI-assisted. Then verify the document with purchase_document_verify and post with purchase_invoice_create using the reviewed supplier, invoice number, dates and gross total and the latest revision.",
			Mode: ModeDestructive, DirtyKeys: []string{"purchases"},
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["draft_id","revision"],"properties":{` + draftIDProperty + `,"revision":{"type":"integer","minimum":1},"values":` + importValuesSchema() + `,"confirmed":{"type":"array","maxItems":12,"items":{"type":"string","enum":` + importFieldEnum() + `}},"duplicate_reason":{"type":"string","maxLength":500}}}`),
			Handler:     purchaseImportCommit},
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

var importTextHints = map[string]string{
	"no_text":    "No text layer (scanned or image-only original). Nothing was proposed: ask the user to read the original and enter every value.",
	"encrypted":  "The PDF is encrypted. Nothing was proposed: ask the user to enter every value from the original.",
	"unreadable": "The PDF text could not be read reliably. Nothing was proposed: ask the user to enter every value from the original.",
}

func importData(p invoicing.PurchaseImport) map[string]any {
	fields := make([]map[string]any, 0, len(p.Fields))
	for _, f := range p.Fields {
		fields = append(fields, map[string]any{"field": f.Field, "value": f.Current(), "extracted_value": f.ExtractedValue,
			"confidence": f.Confidence, "low_confidence": f.Low(), "required": f.Required(), "snippet": f.Snippet, "location": f.Location,
			"source": f.Source, "confirmed": f.Confirmed})
	}
	dups := make([]map[string]any, 0, len(p.Duplicates))
	for _, d := range p.Duplicates {
		link := fmt.Sprintf("/purchases/%d", d.ID)
		if d.Kind == "draft" {
			link = fmt.Sprintf("/purchase-imports/%d", d.ID)
		}
		dups = append(dups, map[string]any{"kind": d.Kind, "id": d.ID, "supplier_name": d.SupplierName, "invoice_ref": d.InvoiceRef,
			"date": d.Date, "gross_cents": d.GrossCents, "match": d.Match, "link": link})
	}
	edits := make([]map[string]any, 0, len(p.Edits))
	for _, e := range p.Edits {
		edits = append(edits, map[string]any{"field": e.Field, "old_value": e.OldValue, "new_value": e.NewValue, "source": e.Source, "edited_by": e.EditedBy, "edited_at": e.EditedAt})
	}
	data := map[string]any{"draft_id": p.DraftID, "revision": p.Revision, "draft_status": p.DraftStatus, "invoice_id": p.InvoiceID,
		"voucher_id": p.VoucherID, "filename": p.Filename, "text_status": p.TextStatus, "review_status": p.ReviewStatus,
		"ai_assisted": p.AIAssisted, "ai_extracted": p.AIExtracted, "warnings": append([]string{}, p.Warnings...), "fields": fields, "duplicates": dups,
		"duplicate_reason": p.DuplicateReason, "edits": edits, "posted": false, "link": fmt.Sprintf("/purchase-imports/%d", p.DraftID)}
	if hint, ok := importTextHints[p.TextStatus]; ok {
		data["text_hint"] = hint
	}
	if p.InvoiceID != 0 {
		data["posted"] = true
	}
	return data
}

func purchaseImportExtract(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		DraftID      int64  `json:"draft_id"`
		AttachmentID string `json:"attachment_id"`
		Filename     string `json:"filename"`
		Content      string `json:"content_base64"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	id := a.DraftID
	if id != 0 {
		if a.AttachmentID != "" || a.Content != "" || a.Filename != "" {
			return toolError("invalid_arguments", "Give draft_id alone to re-read, or a file to import")
		}
	} else {
		upload, closeUpload, fail := toolUpload(ctx, cc, a.AttachmentID, a.Filename, a.Content)
		if fail != nil {
			return *fail
		}
		defer closeUpload()
		var err error
		processor := docproc.Processor{DB: cc.DB, DataDir: cc.DataDir}
		var extractor invoicing.DocumentFieldExtractor
		if processor.Available(ctx) {
			extractor = func(ctx context.Context, filename string, data []byte, text files.PDFText) (map[string]string, error) {
				return processor.Propose(ctx, filename, data, text)
			}
		}
		if id, err = invoicing.ImportPurchaseInvoice(ctx, cc.DB, cc.FileStore, cc.User.ID, *upload, extractor); err != nil {
			return domainError(err)
		}
	}
	p, err := invoicing.GetPurchaseImport(ctx, cc.DB, id, cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: importData(p), Summary: fmt.Sprintf("Invoice import on draft #%d (%s, %s); not posted", id, p.TextStatus, p.ReviewStatus), Link: fmt.Sprintf("/purchase-imports/%d", id)}
}

func purchaseImportCommit(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var in invoicing.ImportReviewInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	in.AIAssisted = cc.Actor.Source == "agent"
	p, err := invoicing.ReviewPurchaseImport(ctx, cc.DB, cc.User.ID, in)
	if err != nil {
		res := domainError(err)
		if len(p.Duplicates) > 0 {
			res.Data = map[string]any{"duplicates": importData(p)["duplicates"]}
		}
		return res
	}
	data := importData(p)
	data["next"] = "Verify the document with purchase_document_verify, then post with purchase_invoice_create using the reviewed values and the latest revision."
	return ToolResult{Data: data, Summary: fmt.Sprintf("Saved invoice review on draft #%d; not posted", p.DraftID), Link: fmt.Sprintf("/purchases/new?draft_id=%d", p.DraftID)}
}
