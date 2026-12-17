package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

const invoiceIDProperty = `"invoice_id":{"type":"integer","minimum":1}`
const draftIDProperty = `"draft_id":{"type":"integer","minimum":1}`
const evidenceFields = draftIDProperty + `,"revision":{"type":"integer","minimum":1},"override_type":{"type":"string","enum":["bank_statement","internal_voucher"]},"override_reference":{"type":"string","maxLength":300},"override_reason":{"type":"string","maxLength":500}`
const reviewSchema = `{"type":"object","additionalProperties":false,"required":["draft_id","voucher_id"],"properties":{` + draftIDProperty + `,"voucher_id":{"type":"integer","minimum":1}}}`

// enumJSON renders a JSON enum list for tool schemas.
func enumJSON(values ...[]string) string {
	var all []string
	for _, v := range values {
		all = append(all, v...)
	}
	b, err := json.Marshal(all)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func rateEnumJSON() string {
	var bps []int
	for _, r := range tax.AllVATRates() {
		bps = append(bps, r.BasisPoints)
	}
	b, err := json.Marshal(bps)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// legacyTreatments are accepted by the schema so the domain can explain how to choose instead.
var legacyTreatments = []string{"eu_b2b", "reverse_charge"}

const dateProperty = `{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}`

var (
	invoiceLineProperties = `"description":{"type":"string","minLength":1,"maxLength":300},"qty_milli":{"type":"integer","minimum":1},"unit":{"type":"string","maxLength":32},"product_id":{"type":"integer","minimum":1,"description":"Copy defaults onto a new line; omit account, description, unit, price and VAT code/rate"},"unit_price_cents":{"type":"integer","minimum":1},"vat_rate_bp":{"type":"integer","enum":` + rateEnumJSON() + `}`
	expectedTotals        = `,"price_basis":{"type":"string","enum":["net","gross"]},"vat_date":` + dateProperty + `,"expected_total_gross_cents":{"type":"integer","minimum":0},"expected_total_vat_cents":{"type":"integer","minimum":0}`
	salesPaymentFields    = `"payment_reference":{"type":"string","maxLength":64,"description":"Optional domestic or RF reference; blank generates it at issuance."},"payment_terms_days":{"type":"integer","minimum":0,"maximum":365,"description":"Optional override; omit both this and due_date to use company terms."},`
	salesFields           = salesPaymentFields + `"contact_id":{"type":"integer","minimum":1},"customer_name":{"type":"string","minLength":1,"maxLength":200},"date":` + dateProperty + `,"due_date":` + dateProperty + `,"supply_date":` + dateProperty + `,"vat_treatment":{"type":"string","enum":` + enumJSON(tax.SalesTreatments(), tax.UnsupportedTreatments(), legacyTreatments) + `},"exempt_grounds":{"type":"string","enum":` + enumJSON(tax.ExemptGrounds()) + `},"notes":{"type":"string","maxLength":1000}` + expectedTotals + `,"lines":{"type":"array","minItems":1,"maxItems":100,"items":{"type":"object","additionalProperties":false,"properties":{` + invoiceLineProperties + `,` + accountChoice + `,"vat_code":{"type":"string","enum":` + enumJSON(tax.LineCodes(false), tax.UnsupportedTreatments()) + `},"exempt_grounds":{"type":"string","enum":` + enumJSON(tax.ExemptGrounds()) + `}}}}`
	purchaseVATFields     = `,"exempt_grounds":{"type":"string","enum":` + enumJSON(tax.PurchaseExemptGrounds()) + `},"deductible_pct_bp":{"type":"integer","minimum":0,"maximum":10000}`
	purchaseFields        = `"contact_id":{"type":"integer","minimum":1},"supplier_name":{"type":"string","minLength":1,"maxLength":200},"invoice_ref":{"type":"string","maxLength":100},"date":` + dateProperty + `,"due_date":` + dateProperty + `,"vat_treatment":{"type":"string","enum":` + enumJSON(tax.PurchaseTreatments(), tax.UnsupportedTreatments(), legacyTreatments) + `}` + purchaseVATFields + expectedTotals +
		`,"lines":{"type":"array","minItems":1,"maxItems":100,"items":{"type":"object","additionalProperties":false,"properties":{` + invoiceLineProperties + `,` + accountChoice + `,"vat_code":{"type":"string","enum":` + enumJSON(tax.LineCodes(true), tax.UnsupportedTreatments()) + `}` + purchaseVATFields + `}}}`
)

type invoiceLineArgs struct {
	Description    string `json:"description"`
	QtyMilli       *int64 `json:"qty_milli"`
	UnitPriceCents *int64 `json:"unit_price_cents"`
	VATRateBP      *int   `json:"vat_rate_bp"`
	AccountID      *int64 `json:"account_id"`
	AccountCode    string `json:"account_code"`
	ProductID      int64  `json:"product_id"`
	Unit           string `json:"unit"`
	VATCode        string `json:"vat_code"`
	ExemptGrounds  string `json:"exempt_grounds"`
	DeductiblePct  *int   `json:"deductible_pct_bp"`
}

func (l invoiceLineArgs) account(ctx context.Context, cc CallContext, purchase bool) (int64, error) {
	if l.ProductID != 0 {
		if l.AccountID != nil || l.AccountCode != "" || l.Description != "" || l.Unit != "" ||
			l.UnitPriceCents != nil || l.VATRateBP != nil || l.VATCode != "" {
			return 0, fmt.Errorf("%w: product_id must not be mixed with explicit line defaults", invoicing.ErrInvalidProduct)
		}
		return 0, nil
	}
	if l.Description == "" || l.UnitPriceCents == nil || l.VATRateBP == nil ||
		(l.AccountID != nil && l.AccountCode != "") || (purchase && l.AccountID == nil && l.AccountCode == "") {
		return 0, fmt.Errorf("%w: specify description, unit_price_cents and vat_rate_bp, and an eligible account for purchases", ledger.ErrInvalidAccount)
	}
	if l.AccountID != nil {
		return *l.AccountID, nil
	}
	if l.AccountCode == "" {
		return 0, nil
	}
	a, err := ledger.GetAccountByCode(ctx, cc.DB, l.AccountCode)
	return a.ID, err
}

func (l invoiceLineArgs) priceAndRate() (int64, int) {
	if l.ProductID != 0 {
		return 0, 0
	}
	return *l.UnitPriceCents, *l.VATRateBP
}

func (l invoiceLineArgs) quantity() int64 {
	if l.QtyMilli == nil {
		return 1000
	}
	return *l.QtyMilli
}

type invoiceArgs struct {
	invoicing.PurchaseEvidence
	ID            int64             `json:"invoice_id"`
	ContactID     *int64            `json:"contact_id"`
	CustomerName  string            `json:"customer_name"`
	SupplierName  string            `json:"supplier_name"`
	InvoiceRef    string            `json:"invoice_ref"`
	Date          string            `json:"date"`
	DueDate       string            `json:"due_date"`
	VATTreatment  string            `json:"vat_treatment"`
	VATDate       string            `json:"vat_date"`
	SupplyDate    string            `json:"supply_date"`
	PriceBasis    string            `json:"price_basis"`
	ExemptGrounds string            `json:"exempt_grounds"`
	DeductiblePct *int              `json:"deductible_pct_bp"`
	ExpectedGross *int64            `json:"expected_total_gross_cents"`
	ExpectedVAT   *int64            `json:"expected_total_vat_cents"`
	Notes         string            `json:"notes"`
	Lines         []invoiceLineArgs `json:"lines"`

	PaymentTermsDays *int   `json:"payment_terms_days"`
	PaymentReference string `json:"payment_reference"`
}

// salesData describes an invoice. status is the lifecycle (sent = issued);
// delivered is separate and only true after a recorded delivery.
func salesData(i invoicing.SalesInvoice, lang string) map[string]any {
	return map[string]any{"id": i.ID, "number": i.Number, "contact_id": i.ContactID, "customer_name": i.CustomerName, "date": i.Date, "due_date": i.DueDate, "status": i.Status, "display_status": i.DisplayStatus(), "notes": i.Notes, "vat_treatment": i.VATTreatment, "vat_scenario": i.VATScenario, "vat_date": i.VATDate, "supply_date": i.SupplyDate, "price_basis": i.PriceBasis, "vat_scope_reason": i.VATScopeReason, "total_net_cents": i.TotalNetCents, "total_vat_cents": i.TotalVATCents, "total_gross_cents": i.TotalGrossCents, "total_gross_eur": money.FormatEUR(i.TotalGrossCents, lang), "journal_entry_id": i.JournalEntryID, "created_at": i.CreatedAt,
		"issued": i.Issued(), "issued_at": i.IssuedAt, "delivered": i.Delivered(), "credit_status": i.CreditStatus, "credited_gross_cents": i.CreditedGrossCents, "paid_cents": i.PaidCents, "outstanding_gross_cents": i.OutstandingGrossCents(),
		"is_overdue": i.Overdue(time.Now().UTC().Format(time.DateOnly)), "payment_terms_days": i.PaymentTermsDays,
		"payment_reference": i.PaymentReference, "rf_reference": i.RFReference, "payment_reference_override": i.PaymentReferenceOverride}
}

func purchaseData(i invoicing.PurchaseInvoice) map[string]any {
	return map[string]any{"id": i.ID, "supplier_name": i.SupplierName, "contact_id": i.ContactID, "invoice_ref": i.InvoiceRef, "date": i.Date, "due_date": i.DueDate, "vat_treatment": i.VATTreatment, "vat_scenario": i.VATScenario, "vat_date": i.VATDate, "price_basis": i.PriceBasis, "status": i.Status, "display_status": i.DisplayStatus(), "paid_cents": i.PaidCents, "outstanding_cents": i.OutstandingCents(), "total_net_cents": i.TotalNetCents, "total_vat_cents": i.TotalVATCents, "total_gross_cents": i.TotalGrossCents, "missing_receipt": i.MissingReceipt(), "journal_entry_id": i.JournalEntryID, "voucher_id": i.VoucherID, "created_at": i.CreatedAt, "draft_id": i.DraftID, "override_type": i.OverrideType}
}

func salesDetailData(d invoicing.SalesInvoiceDetail, lang string) map[string]any {
	lines := make([]map[string]any, 0, len(d.Lines))
	for _, l := range d.Lines {
		lines = append(lines, map[string]any{"id": l.ID, "invoice_id": l.InvoiceID, "description": l.Description, "account_id": l.AccountID, "unit": l.Unit, "qty_milli": l.QtyMilli, "unit_price_cents": l.UnitPriceCents, "vat_rate_bp": l.VATRateBP, "vat_code": string(l.VATCode), "exempt_grounds": l.ExemptGrounds, "net_cents": l.NetCents, "vat_cents": l.VATCents, "gross_cents": l.GrossCents})
	}
	breakdown := make([]map[string]any, 0, len(d.VATBreakdown))
	for _, v := range d.VATBreakdown {
		breakdown = append(breakdown, map[string]any{"vat_rate_bp": v.VATRateBP, "net_cents": v.NetCents, "vat_cents": v.VATCents, "gross_cents": v.GrossCents})
	}
	var contact any
	if d.Contact != nil {
		contact = contactData(*d.Contact)
	}
	return map[string]any{"invoice": salesData(d.SalesInvoice, lang), "lines": lines, "vat_breakdown": breakdown, "contact": contact, "print_url": fmt.Sprintf("/sales/%d/print", d.ID)}
}

func taxEventsData(events []ledger.TaxEvent) []map[string]any {
	out := make([]map[string]any, 0, len(events))
	for _, e := range events {
		out = append(out, map[string]any{"id": e.ID, "journal_entry_id": e.JournalEntryID, "source_type": e.SourceType, "source_id": e.SourceID, "line_id": e.LineID, "role": e.Role, "treatment": e.Treatment, "jurisdiction": e.Jurisdiction, "rate_bp": e.RateBP, "tax_date": e.TaxDate, "base_cents": e.BaseCents, "vat_cents": e.VATCents, "deductible_cents": e.DeductibleCents, "adjustment_of": e.AdjustmentOf})
	}
	return out
}

func purchaseDetailData(d invoicing.PurchaseInvoiceDetail, voucher any) map[string]any {
	lines := make([]map[string]any, 0, len(d.Lines))
	for _, l := range d.Lines {
		lines = append(lines, map[string]any{"id": l.ID, "invoice_id": l.InvoiceID, "description": l.Description, "account_id": l.AccountID, "unit": l.Unit, "account_code": l.AccountCode, "account_name_fi": l.AccountFI, "account_name_en": l.AccountEN, "qty_milli": l.QtyMilli, "unit_price_cents": l.UnitPriceCents, "vat_rate_bp": l.VATRateBP, "vat_code": string(l.VATCode), "exempt_grounds": l.ExemptGrounds, "net_cents": l.NetCents, "vat_cents": l.VATCents, "gross_cents": l.GrossCents, "deductible_pct_bp": l.DeductiblePctBP, "deductible_vat_cents": l.DeductibleVATCents, "nonrecoverable_vat_cents": l.NonrecoverableVATCents, "cost_cents": l.CostCents()})
	}
	var contact any
	if d.Contact != nil {
		contact = contactData(*d.Contact)
	}
	return map[string]any{"invoice": purchaseData(d.PurchaseInvoice), "lines": lines, "contact": contact, "voucher": voucher}
}

func voucherData(v files.Voucher) map[string]any {
	return map[string]any{"voucher_id": v.ID, "filename": v.Filename, "mime": v.MIME, "size": v.Size, "sha256": v.SHA256, "link": fmt.Sprintf("/vouchers/%d", v.ID)}
}

func (r *Registry) registerInvoicing() {
	tools := []Tool{
		{Name: "sales_invoices_list", Description: "List sales invoices", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"status":{"type":"string","enum":["all","draft","sent","paid","credited","partially_credited"]}}}`), Handler: listSales},
		{Name: "sales_invoice_get", Description: "Get a sales invoice", InputSchema: idSchema(), Handler: getSales},
		{Name: "sales_invoice_create_draft", Description: "Create a sales invoice draft", Mode: ModeWrite, DirtyKeys: []string{"sales", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["customer_name","date","vat_treatment","lines"],"properties":{` + salesFields + `}}`), Handler: saveSales(false)},
		{Name: "sales_invoice_update_draft", Description: "Update a sales invoice draft", Mode: ModeWrite, DirtyKeys: []string{"sales"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["invoice_id","customer_name","date","vat_treatment","lines"],"properties":{` + invoiceIDProperty + `,` + salesFields + `}}`), Handler: saveSales(true)},
		{Name: "sales_invoice_finalise", Description: "Finalise a sales invoice", Mode: ModeWrite, DirtyKeys: []string{"sales", "journal", "vat", "dashboard", "deadlines"}, InputSchema: idSchema(), Handler: invoiceAction("sales", "finalise")},
		{Name: "sales_invoice_mark_paid", Description: "Record a payment booked by hand (not from a bank row): the whole outstanding amount, or amount_cents for a partial payment. Status becomes paid only when nothing is outstanding. Prefer bank_transaction_match_invoice for imported bank rows.", Mode: ModeWrite, DirtyKeys: []string{"sales", "journal", "bank", "dashboard"}, InputSchema: paySchema(), Handler: invoiceAction("sales", "pay_date")},
		{Name: "sales_invoice_credit", Description: "Issue a numbered credit note (full or partial) against a sales invoice", Mode: ModeDestructive, DirtyKeys: []string{"sales", "journal", "vat", "dashboard"}, InputSchema: creditSchema(), Handler: creditSales},
		{Name: "sales_credit_notes_list", Description: "List sales credit notes", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"invoice_id":{"type":"integer","minimum":1}}}`), Handler: listCreditNotes},
		{Name: "sales_credit_note_get", Description: "Get a sales credit note", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["credit_note_id"],"properties":{"credit_note_id":{"type":"integer","minimum":1}}}`), Handler: getCreditNote},
		{Name: "sales_document_record_delivery", Description: "Record delivery of an issued sales invoice or credit note", Mode: ModeWrite, DirtyKeys: []string{"sales"}, InputSchema: deliverySchema(), Handler: recordDelivery},
		{Name: "purchase_invoices_list", Description: "List purchase invoices", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"status":{"type":"string","enum":["all","unpaid","paid","reversed","missing_receipt"]}}}`), Handler: listPurchases},
		{Name: "purchase_invoice_get", Description: "Get a purchase invoice", InputSchema: idSchema(), Handler: getPurchase},
		{Name: "purchase_draft_create", Description: "Start an unposted purchase evidence draft", Mode: ModeWrite, DirtyKeys: []string{"purchases"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`), Handler: purchaseDraftAction("create")},
		{Name: "purchase_documents_list", Description: "List own purchase drafts, or get one draft's documents and current revision", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + draftIDProperty + `}}`), Handler: purchaseDraftAction("list")},
		{Name: "purchase_document_verify", Description: "Confirm the user reviewed this legible document against supplier, reference, supply, date, amount and VAT", Mode: ModeDestructive, DirtyKeys: []string{"purchases"}, InputSchema: json.RawMessage(reviewSchema), Handler: purchaseDraftAction("verify")},
		{Name: "purchase_document_remove", Description: "Retire a draft document permanently without deleting its audit history", Mode: ModeDestructive, DirtyKeys: []string{"purchases"}, InputSchema: json.RawMessage(reviewSchema), Handler: purchaseDraftAction("remove")},
		{Name: "purchase_draft_archive", Description: "Archive an unposted purchase draft and preserve its evidence", Mode: ModeDestructive, DirtyKeys: []string{"purchases"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["draft_id"],"properties":{` + draftIDProperty + `}}`), Handler: purchaseDraftAction("archive")},
		{Name: "purchase_invoice_create", Description: "Post a reviewed draft with draft_id and current revision after verifying every document and VAT eligibility. Only for legally sufficient alternatives without VAT deduction, give override_type, retained override_reference and override_reason on an empty draft.", Mode: ModeDestructive, DirtyKeys: []string{"purchases", "journal", "vat", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["supplier_name","date","due_date","vat_treatment","lines"],"properties":{` + evidenceFields + `,` + purchaseFields + `}}`), Handler: createPurchase},
		{Name: "purchase_invoice_attach_voucher", Description: "Stage a receipt on draft_id (omit for a new draft); invoice_id only for missing legacy receipts. Supply shared_document_reason only when a previously used original genuinely supports another purchase.", Mode: ModeWrite, DirtyKeys: []string{"purchases", "journal", "dashboard", "yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + draftIDProperty + `,` + invoiceIDProperty + `,"attachment_id":{"type":"string","minLength":1},"filename":{"type":"string","minLength":1},"content_base64":{"type":"string","minLength":1},"shared_document_reason":{"type":"string","minLength":1}}}`), Handler: attachPurchaseVoucher},
		{Name: "purchase_invoice_mark_paid", Description: "Record a supplier payment booked by hand (not from a bank row): the whole outstanding amount, or amount_cents for a partial payment. Status becomes paid only when nothing is outstanding. Prefer bank_transaction_match_invoice for imported bank rows.", Mode: ModeWrite, DirtyKeys: []string{"purchases", "journal", "bank", "dashboard"}, InputSchema: paySchema(), Handler: invoiceAction("purchases", "pay_date")},
		{Name: "purchase_invoice_reverse", Description: "Reverse a purchase invoice", Mode: ModeDestructive, DirtyKeys: []string{"purchases", "journal", "vat", "dashboard"}, InputSchema: actionSchema("reverse_date", true), Handler: invoiceAction("purchases", "reverse_date")},
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func idSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["invoice_id"],"properties":{` + invoiceIDProperty + `}}`)
}

func paySchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["invoice_id","pay_date"],"properties":{` + invoiceIDProperty + `,"pay_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"amount_cents":{"type":"integer","minimum":1}}}`)
}

func actionSchema(date string, reason bool) json.RawMessage {
	extra := ""
	if reason {
		extra = `,"reason":{"type":"string"}`
	}
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["invoice_id","` + date + `"],"properties":{` + invoiceIDProperty + `,"` + date + `":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}` + extra + `}}`)
}

func listSales(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	invoices, err := invoicing.ListSalesInvoices(ctx, cc.DB, a.Status)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(invoices))
	for _, i := range invoices {
		out = append(out, salesData(i, cc.Lang))
	}
	return ToolResult{Data: map[string]any{"invoices": out}, Summary: fmt.Sprintf("Found %d sales invoices", len(out))}
}

func getSales(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a invoiceArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	d, err := invoicing.GetSalesInvoice(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	events, err := ledger.ListTaxEvents(ctx, cc.DB, ledger.TaxSourceSalesInvoice, a.ID)
	if err != nil {
		return domainError(err)
	}
	data := salesDetailData(d, cc.Lang)
	data["tax_events"] = taxEventsData(events)
	if data["payments"], err = invoicing.ListInvoicePayments(ctx, cc.DB, invoicing.DirectionSales, a.ID); err != nil {
		return domainError(err)
	}
	if err = addIssuanceData(ctx, cc, data, d); err != nil {
		return domainError(err)
	}
	return ToolResult{Data: data, Summary: "Read sales invoice", Link: fmt.Sprintf("/sales/%d", a.ID)}
}

func saveSales(update bool) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a invoiceArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		in := invoicing.SalesInvoiceInput{ContactID: a.ContactID, CustomerName: a.CustomerName, Date: a.Date, DueDate: a.DueDate, VATTreatment: a.VATTreatment, Notes: a.Notes,
			PaymentTermsDays: a.PaymentTermsDays, PaymentReference: a.PaymentReference,
			VATDate: a.VATDate, SupplyDate: a.SupplyDate, PriceBasis: a.PriceBasis, ExemptGrounds: a.ExemptGrounds, ExpectedGrossCents: a.ExpectedGross, ExpectedVATCents: a.ExpectedVAT}
		for _, l := range a.Lines {
			id, err := l.account(ctx, cc, false)
			if err != nil {
				return domainError(err)
			}
			price, rate := l.priceAndRate()
			in.Lines = append(in.Lines, invoicing.SalesLineInput{Description: l.Description, AccountID: id, ProductID: l.ProductID, Unit: l.Unit, QtyMilli: l.quantity(), UnitPriceCents: price, VATRateBP: rate, VATCode: l.VATCode, ExemptGrounds: l.ExemptGrounds})
		}
		var err error
		if update {
			err = invoicing.UpdateSalesDraft(ctx, cc.DB, a.ID, in, &cc.User.ID)
		} else {
			a.ID, err = invoicing.CreateSalesDraft(ctx, cc.DB, in, &cc.User.ID)
		}
		if err != nil {
			return domainError(err)
		}
		d, err := invoicing.GetSalesInvoice(ctx, cc.DB, a.ID)
		if err != nil {
			return domainError(err)
		}
		link := fmt.Sprintf("/sales/%d", a.ID)
		data := map[string]any{"invoice": salesData(d.SalesInvoice, cc.Lang), "link": link}
		if !update {
			data["id"] = a.ID
		}
		return ToolResult{Data: data, Summary: "Saved sales invoice draft", Link: link}
	}
}

func listPurchases(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	invoices, err := invoicing.ListPurchaseInvoices(ctx, cc.DB, a.Status)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(invoices))
	for _, i := range invoices {
		if a.Status != "missing_receipt" || i.MissingReceipt() {
			out = append(out, purchaseData(i))
		}
	}
	return ToolResult{Data: map[string]any{"invoices": out}, Summary: fmt.Sprintf("Found %d purchase invoices", len(out))}
}

func getPurchase(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a invoiceArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	d, err := invoicing.GetPurchaseInvoice(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	var voucher any
	if d.VoucherID != nil {
		v, vErr := files.GetVoucher(ctx, cc.DB, *d.VoucherID)
		if vErr != nil {
			return domainError(vErr)
		}
		voucher = voucherData(v)
	}
	events, err := ledger.ListTaxEvents(ctx, cc.DB, ledger.TaxSourcePurchaseInvoice, a.ID)
	if err != nil {
		return domainError(err)
	}
	data := purchaseDetailData(d, voucher)
	data["documents"] = documentsData(d.Documents)
	data["evidence"] = d.PurchaseEvidence
	data["tax_events"] = taxEventsData(events)
	if data["payments"], err = invoicing.ListInvoicePayments(ctx, cc.DB, invoicing.DirectionPurchase, a.ID); err != nil {
		return domainError(err)
	}
	imp, err := invoicing.PurchaseImportForInvoice(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	if imp != nil {
		data["import"] = importData(*imp)
	}
	return ToolResult{Data: data, Summary: "Read purchase invoice", Link: fmt.Sprintf("/purchases/%d", a.ID)}
}

func createPurchase(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a invoiceArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	in := invoicing.PurchaseInvoiceInput{ContactID: a.ContactID, SupplierName: a.SupplierName, InvoiceRef: a.InvoiceRef, Date: a.Date, DueDate: a.DueDate, VATTreatment: a.VATTreatment,
		PurchaseEvidence: a.PurchaseEvidence, Store: cc.FileStore,
		VATDate: a.VATDate, PriceBasis: a.PriceBasis, ExemptGrounds: a.ExemptGrounds, DeductiblePctBP: a.DeductiblePct, ExpectedGrossCents: a.ExpectedGross, ExpectedVATCents: a.ExpectedVAT}
	for _, l := range a.Lines {
		id, err := l.account(ctx, cc, true)
		if err != nil {
			return domainError(err)
		}
		price, rate := l.priceAndRate()
		in.Lines = append(in.Lines, invoicing.PurchaseLineInput{Description: l.Description, AccountID: id, ProductID: l.ProductID, Unit: l.Unit, QtyMilli: l.quantity(), UnitPriceCents: price, VATRateBP: rate, VATCode: l.VATCode, ExemptGrounds: l.ExemptGrounds, DeductiblePctBP: l.DeductiblePct})
	}
	id, err := invoicing.CreatePurchaseInvoice(ctx, cc.DB, in, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	d, err := invoicing.GetPurchaseInvoice(ctx, cc.DB, id)
	if err != nil {
		return domainError(err)
	}
	events, err := ledger.ListTaxEvents(ctx, cc.DB, ledger.TaxSourcePurchaseInvoice, id)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/purchases/%d", id)
	return ToolResult{Data: map[string]any{"id": id, "invoice": purchaseData(d.PurchaseInvoice), "journal_entry_id": d.JournalEntryID, "tax_events": taxEventsData(events), "link": link}, Summary: "Created purchase invoice", Link: link}
}

func invoiceAction(kind, action string) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a struct {
			ID          int64  `json:"invoice_id"`
			PayDate     string `json:"pay_date"`
			ReverseDate string `json:"reverse_date"`
			Reason      string `json:"reason"`
			Amount      int64  `json:"amount_cents"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		link := fmt.Sprintf("/%s/%d", kind, a.ID)
		data := map[string]any{"invoice_id": a.ID, "link": link}
		var entry int64
		var err error
		switch {
		case action == "finalise":
			var number string
			number, err = invoicing.FinaliseSalesInvoice(ctx, cc.DB, a.ID, &cc.User.ID)
			if err == nil {
				var d invoicing.SalesInvoiceDetail
				d, err = invoicing.GetSalesInvoice(ctx, cc.DB, a.ID)
				if err == nil {
					data["number"], data["journal_entry_id"] = number, d.JournalEntryID
					events, evErr := ledger.ListTaxEvents(ctx, cc.DB, ledger.TaxSourceSalesInvoice, a.ID)
					if evErr != nil {
						return domainError(evErr)
					}
					data["tax_events"] = taxEventsData(events)
					doc, docErr := invoicing.GetIssuedDocument(ctx, cc.DB, invoicing.DocTypeSalesInvoice, a.ID)
					if docErr != nil {
						return domainError(docErr)
					}
					data["issued_document"] = issuedDocumentData(doc, link)
					data["delivered"] = false
					if _, syncErr := tax.SyncDeadlines(ctx, cc.DB, time.Now().UTC()); syncErr != nil {
						return toolError("deadline_sync_failed", fmt.Sprintf("Invoice %s was finalised, but deadline synchronization failed: %v", number, syncErr))
					}
				}
			}
		case action == "pay_date" && a.Amount > 0:
			direction := invoicing.DirectionSales
			if kind == "purchases" {
				direction = invoicing.DirectionPurchase
			}
			var alloc invoicing.Allocation
			alloc, err = invoicing.RecordManualPayment(ctx, cc.DB, invoicing.AllocationInput{Direction: direction, Date: a.PayDate,
				Invoices: []invoicing.AllocationInvoice{{InvoiceID: a.ID, AmountCents: a.Amount}}}, &cc.User.ID)
			data["journal_entry_id"], data["allocation_id"] = alloc.JournalEntryID, alloc.ID
		case kind == "sales":
			entry, err = invoicing.MarkSalesInvoicePaid(ctx, cc.DB, a.ID, a.PayDate, &cc.User.ID)
			data["journal_entry_id"] = entry
		case action == "pay_date":
			entry, err = invoicing.MarkPurchasePaid(ctx, cc.DB, a.ID, a.PayDate, &cc.User.ID)
			data["journal_entry_id"] = entry
		default:
			entry, err = invoicing.ReversePurchaseInvoice(ctx, cc.DB, a.ID, a.ReverseDate, &cc.User.ID, a.Reason)
			data["reversal_entry_id"] = entry
		}
		if err != nil {
			return domainError(err)
		}
		if rev, ok := data["reversal_entry_id"].(int64); ok {
			events, evErr := ledger.ListTaxEventsByEntry(ctx, cc.DB, rev)
			if evErr != nil {
				return domainError(evErr)
			}
			data["tax_events"] = taxEventsData(events)
		}
		return ToolResult{Data: data, Summary: "Updated invoice", Link: link}
	}
}

func attachPurchaseVoucher(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		DraftID              int64  `json:"draft_id"`
		ID                   int64  `json:"invoice_id"`
		AttachmentID         string `json:"attachment_id"`
		Filename             string `json:"filename"`
		Content              string `json:"content_base64"`
		SharedDocumentReason string `json:"shared_document_reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if a.DraftID != 0 && a.ID != 0 {
		return toolError("invalid_arguments", "Choose draft_id or legacy invoice_id, not both")
	}
	upload, closeUpload, fail := toolUpload(ctx, cc, a.AttachmentID, a.Filename, a.Content)
	if fail != nil {
		return *fail
	}
	defer closeUpload()
	u := *upload
	u.SharedDocumentReason = a.SharedDocumentReason
	if a.ID != 0 {
		if err := invoicing.AttachLegacyReceipt(ctx, cc.DB, cc.FileStore, a.ID, u, &cc.User.ID); err != nil {
			return domainError(err)
		}
		return getPurchase(ctx, cc, raw)
	}
	id, err := invoicing.StagePurchase(ctx, cc.DB, cc.FileStore, a.DraftID, cc.User.ID, []files.Upload{u})
	if err != nil {
		return domainError(err)
	}
	return draftResult(ctx, cc, id)
}

func documentsData(docs []invoicing.PurchaseDocument) []map[string]any {
	out := make([]map[string]any, 0, len(docs))
	for _, doc := range docs {
		m := voucherData(doc.Voucher)
		m["verified_by"], m["verified_at"] = doc.VerifiedBy, doc.VerifiedAt
		m["uploaded_by"], m["created_at"] = doc.UploadedBy, doc.UploadedAt
		out = append(out, m)
	}
	return out
}

func draftResult(ctx context.Context, cc CallContext, id int64) ToolResult {
	d, err := invoicing.GetPurchaseDraft(ctx, cc.DB, id, cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/purchases/new?draft_id=%d", id)
	if d.Status == "archived" {
		link = "/purchases"
	}
	if d.InvoiceID != 0 {
		link = fmt.Sprintf("/purchases/%d", d.InvoiceID)
	}
	return ToolResult{Summary: "Purchase draft: " + d.Status, Link: link, Data: map[string]any{"draft_id": id, "revision": d.Revision, "status": d.Status, "invoice_id": d.InvoiceID, "documents": documentsData(d.Documents)}}
}

func purchaseDraftAction(action string) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a struct {
			ID        int64 `json:"draft_id"`
			VoucherID int64 `json:"voucher_id"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		var err error
		switch action {
		case "create":
			a.ID, err = invoicing.StagePurchase(ctx, cc.DB, cc.FileStore, 0, cc.User.ID, nil)
		case "verify", "remove":
			err = invoicing.ReviewPurchaseDocument(ctx, cc.DB, cc.FileStore, a.ID, a.VoucherID, cc.User.ID, action == "remove")
		case "archive":
			err = invoicing.ArchivePurchaseDraft(ctx, cc.DB, a.ID, cc.User.ID)
		case "list":
			if a.ID == 0 {
				drafts, listErr := invoicing.PurchaseDrafts(ctx, cc.DB, cc.User.ID)
				if listErr != nil {
					return domainError(listErr)
				}
				out := make([]map[string]any, 0, len(drafts))
				for _, d := range drafts {
					out = append(out, map[string]any{"draft_id": d.DraftID, "status": d.Status, "revision": d.Revision, "created_at": d.CreatedAt, "document_count": d.DocumentCount, "verified_count": d.VerifiedCount})
				}
				return ToolResult{Summary: "Open purchase drafts", Data: map[string]any{"drafts": out}}
			}
		}
		if err != nil {
			return domainError(err)
		}
		return draftResult(ctx, cc, a.ID)
	}
}
