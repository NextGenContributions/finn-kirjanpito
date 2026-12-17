package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

func creditSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["invoice_id","credit_date","reason"],"properties":{` + invoiceIDProperty +
		`,"credit_date":` + dateProperty + `,"vat_date":` + dateProperty +
		`,"reason":{"type":"string","minLength":1,"maxLength":500}` +
		`,"scope":{"type":"string","enum":["full","partial"]}` +
		`,"purpose":{"type":"string","enum":["commercial","error_correction"]}` +
		`,"expected_remaining_gross_cents":{"type":"integer","minimum":0}` +
		`,"lines":{"type":"array","minItems":1,"maxItems":100,"items":{"type":"object","additionalProperties":false,"required":["invoice_line_id"],"properties":{"invoice_line_id":{"type":"integer","minimum":1},"qty_milli":{"type":"integer","minimum":1},"gross_cents":{"type":"integer","minimum":1}}}}}}`)
}

func deliverySchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["delivered_on","method"],"properties":{` + invoiceIDProperty +
		`,"credit_note_id":{"type":"integer","minimum":1},"delivered_on":` + dateProperty +
		`,"method":{"type":"string","enum":` + enumJSON(invoicing.DeliveryMethods) + `}` +
		`,"recipient":{"type":"string","maxLength":200},"note":{"type":"string","maxLength":500}}}`)
}

func issuedDocumentData(doc invoicing.IssuedDocument, link string) map[string]any {
	return map[string]any{"number": doc.Number, "snapshot_sha256": doc.SnapshotSHA256, "content_sha256": doc.ContentSHA256, "content_type": doc.ContentType,
		"render_version": doc.RenderVersion, "wording_version": doc.WordingVersion, "frozen_at": doc.FrozenAt, "intact": doc.ContentIntact(),
		"document_url": link + "/document", "print_url": link + "/print"}
}

func creditNoteData(c invoicing.CreditNote, lang string) map[string]any {
	return map[string]any{"id": c.ID, "number": c.Number, "invoice_id": c.InvoiceID, "invoice_number": c.InvoiceNumber, "invoice_date": c.InvoiceDate,
		"customer_name": c.CustomerName, "date": c.Date, "vat_date": c.VATDate, "purpose": c.Purpose, "scope": c.Scope, "reason": c.Reason,
		"total_net_cents": c.TotalNetCents, "total_vat_cents": c.TotalVATCents, "total_gross_cents": c.TotalGrossCents,
		"total_gross_eur": money.FormatEUR(c.TotalGrossCents, lang), "journal_entry_id": c.JournalEntryID, "legacy_reversal": c.LegacyReversal,
		"delivered": c.Delivered(), "created_at": c.CreatedAt, "link": fmt.Sprintf("/credit-notes/%d", c.ID),
		"payment_reference": c.PaymentReference, "rf_reference": c.RFReference}
}

func creditableLinesData(lines []invoicing.CreditableLine) []map[string]any {
	out := make([]map[string]any, 0, len(lines))
	for _, l := range lines {
		out = append(out, map[string]any{"invoice_line_id": l.ID, "description": l.Description, "vat_rate_bp": l.VATRateBP, "vat_code": string(l.VATCode),
			"qty_milli": l.QtyMilli, "gross_cents": l.GrossCents, "remaining_qty_milli": l.RemainingQtyMilli, "remaining_net_cents": l.RemainingNetCents,
			"remaining_vat_cents": l.RemainingVATCents, "remaining_gross_cents": l.RemainingGrossCents})
	}
	return out
}

func deliveriesData(ds []invoicing.Delivery) []map[string]any {
	out := make([]map[string]any, 0, len(ds))
	for _, d := range ds {
		out = append(out, map[string]any{"id": d.ID, "delivered_on": d.DeliveredOn, "method": d.Method, "recipient": d.Recipient, "note": d.Note, "recorded_at": d.RecordedAt})
	}
	return out
}

// addIssuanceData adds the frozen copy, deliveries, credit notes and
// remaining creditable amounts to a sales invoice detail.
func addIssuanceData(ctx context.Context, cc CallContext, data map[string]any, d invoicing.SalesInvoiceDetail) error {
	link := fmt.Sprintf("/sales/%d", d.ID)
	data["issued_document"] = nil
	if d.Issued() {
		doc, err := invoicing.GetIssuedDocument(ctx, cc.DB, invoicing.DocTypeSalesInvoice, d.ID)
		switch {
		case err == nil:
			data["issued_document"] = issuedDocumentData(doc, link)
		case !errors.Is(err, invoicing.ErrNoIssuedDocument):
			return err
		}
	}
	deliveries, err := invoicing.ListDeliveries(ctx, cc.DB, invoicing.DocTypeSalesInvoice, d.ID)
	if err != nil {
		return err
	}
	data["deliveries"] = deliveriesData(deliveries)
	notes, err := invoicing.ListCreditNotes(ctx, cc.DB, d.ID)
	if err != nil {
		return err
	}
	out := make([]map[string]any, 0, len(notes))
	for _, n := range notes {
		out = append(out, creditNoteData(n, cc.Lang))
	}
	data["credit_notes"] = out
	lines, err := invoicing.CreditableLines(ctx, cc.DB, d.ID)
	if err != nil {
		return err
	}
	data["creditable_lines"] = creditableLinesData(lines)
	data["remaining_creditable_gross_cents"] = invoicing.RemainingGrossCents(lines)
	return nil
}

func creditSales(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID                int64  `json:"invoice_id"`
		CreditDate        string `json:"credit_date"`
		VATDate           string `json:"vat_date"`
		Reason            string `json:"reason"`
		Scope             string `json:"scope"`
		Purpose           string `json:"purpose"`
		ExpectedRemaining *int64 `json:"expected_remaining_gross_cents"`
		Lines             []struct {
			LineID     int64 `json:"invoice_line_id"`
			QtyMilli   int64 `json:"qty_milli"`
			GrossCents int64 `json:"gross_cents"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	in := invoicing.CreditNoteInput{Date: a.CreditDate, VATDate: a.VATDate, Reason: a.Reason, Scope: a.Scope, Purpose: a.Purpose, ExpectedRemainingGrossCents: a.ExpectedRemaining}
	for _, l := range a.Lines {
		in.Lines = append(in.Lines, invoicing.CreditNoteLineInput{InvoiceLineID: l.LineID, QtyMilli: l.QtyMilli, GrossCents: l.GrossCents})
	}
	note, err := invoicing.IssueCreditNote(ctx, cc.DB, a.ID, in, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	inv, err := invoicing.GetSalesInvoice(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	events, err := ledger.ListTaxEventsByEntry(ctx, cc.DB, note.JournalEntryID)
	if err != nil {
		return domainError(err)
	}
	doc, err := invoicing.GetIssuedDocument(ctx, cc.DB, invoicing.DocTypeSalesCreditNote, note.ID)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/credit-notes/%d", note.ID)
	data := map[string]any{"invoice_id": a.ID, "credit_note_id": note.ID, "number": note.Number, "credit_note": creditNoteData(note.CreditNote, cc.Lang),
		"journal_entry_id": note.JournalEntryID, "tax_events": taxEventsData(events), "invoice": salesData(inv.SalesInvoice, cc.Lang),
		"issued_document": issuedDocumentData(doc, link), "link": link}
	return ToolResult{Data: data, Summary: fmt.Sprintf("Issued credit note %s for invoice %s", note.Number, inv.Number), Link: link}
}

func listCreditNotes(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		InvoiceID int64 `json:"invoice_id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	notes, err := invoicing.ListCreditNotes(ctx, cc.DB, a.InvoiceID)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(notes))
	for _, n := range notes {
		out = append(out, creditNoteData(n, cc.Lang))
	}
	return ToolResult{Data: map[string]any{"credit_notes": out}, Summary: fmt.Sprintf("Found %d credit notes", len(out))}
}

func getCreditNote(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID int64 `json:"credit_note_id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	note, err := invoicing.GetCreditNote(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	lines := make([]map[string]any, 0, len(note.Lines))
	for _, l := range note.Lines {
		lines = append(lines, map[string]any{"id": l.ID, "invoice_line_id": l.InvoiceLineID, "description": l.Description, "qty_milli": l.QtyMilli,
			"unit_price_cents": l.UnitPriceCents, "vat_rate_bp": l.VATRateBP, "vat_code": string(l.VATCode), "exempt_grounds": l.ExemptGrounds,
			"net_cents": l.NetCents, "vat_cents": l.VATCents, "gross_cents": l.GrossCents})
	}
	link := fmt.Sprintf("/credit-notes/%d", note.ID)
	data := map[string]any{"credit_note": creditNoteData(note.CreditNote, cc.Lang), "lines": lines, "invoice_link": fmt.Sprintf("/sales/%d", note.InvoiceID)}
	doc, err := invoicing.GetIssuedDocument(ctx, cc.DB, invoicing.DocTypeSalesCreditNote, note.ID)
	if err != nil {
		return domainError(err)
	}
	data["issued_document"] = issuedDocumentData(doc, link)
	deliveries, err := invoicing.ListDeliveries(ctx, cc.DB, invoicing.DocTypeSalesCreditNote, note.ID)
	if err != nil {
		return domainError(err)
	}
	data["deliveries"] = deliveriesData(deliveries)
	events, err := ledger.ListTaxEventsByEntry(ctx, cc.DB, note.JournalEntryID)
	if err != nil {
		return domainError(err)
	}
	data["tax_events"] = taxEventsData(events)
	return ToolResult{Data: data, Summary: "Read credit note " + note.Number, Link: link}
}

func recordDelivery(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		InvoiceID    int64  `json:"invoice_id"`
		CreditNoteID int64  `json:"credit_note_id"`
		DeliveredOn  string `json:"delivered_on"`
		Method       string `json:"method"`
		Recipient    string `json:"recipient"`
		Note         string `json:"note"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if (a.InvoiceID > 0) == (a.CreditNoteID > 0) {
		return toolError("invalid_arguments", "Provide exactly one of invoice_id or credit_note_id")
	}
	docType, docID, link := invoicing.DocTypeSalesInvoice, a.InvoiceID, fmt.Sprintf("/sales/%d", a.InvoiceID)
	if a.CreditNoteID > 0 {
		docType, docID, link = invoicing.DocTypeSalesCreditNote, a.CreditNoteID, fmt.Sprintf("/credit-notes/%d", a.CreditNoteID)
	}
	id, err := invoicing.RecordDelivery(ctx, cc.DB, docType, docID, invoicing.DeliveryInput{DeliveredOn: a.DeliveredOn, Method: a.Method, Recipient: a.Recipient, Note: a.Note}, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"delivery_id": id, "doc_type": docType, "doc_id": docID, "link": link}, Summary: "Recorded delivery", Link: link}
}

// issueValidationHint lists the blocking fields for the assistant.
func issueValidationHint(err error) string {
	ve, ok := invoicing.AsIssueValidationError(err)
	if !ok {
		return ""
	}
	parts := make([]string, len(ve.Fields))
	for i, f := range ve.Fields {
		parts[i] = f.String()
	}
	return "Fix these fields before issuing (seller fields in company settings, buyer fields on the customer contact, dates on the draft): " +
		strings.Join(parts, "; ") + ". Nothing was posted and no number was used."
}
