package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

func (r *Registry) registerServiceTools() {
	tools := []Tool{
		{Name: "context_get", Description: "Get company and accounting context", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`), Handler: contextGet},
		{Name: "company_update", Description: "Update company settings. Dates are inclusive YYYY-MM-DD; use an empty string to clear a boundary.", AdminOnly: true, Mode: ModeWrite, DirtyKeys: []string{"settings", "dashboard", "deadlines", "vat"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name","business_id"],"properties":{"name":{"type":"string","minLength":1},"business_id":{"type":"string","minLength":1},"vat_registered":{"type":"boolean"},"vat_number":{"type":"string"},"vat_period":{"type":"string","enum":["monthly","quarterly","annual"]},"fy_start_month":{"type":"integer","minimum":1,"maximum":12},"book_start_date":{"type":"string"},"vat_start_date":{"type":"string"},"vat_end_date":{"type":"string"},"bank_name":{"type":"string"},"iban":{"type":"string"},"email":{"type":"string"},"address":{"type":"string"}}}`), Handler: companyUpdate},
		{Name: "deadlines_list", Description: "List current reminders; use sync=false for all stored obligations including history", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"status":{"type":"string","enum":["all","open","done"]},"sync":{"type":"boolean"}}}`), Handler: deadlinesList},
		{Name: "deadline_set_status", Description: "Update a non-VAT deadline", Mode: ModeWrite, DirtyKeys: []string{"deadlines", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["deadline_id","done"],"properties":{"deadline_id":{"type":"integer","minimum":1},"done":{"type":"boolean"}}}`), Handler: deadlineSetStatus},
		{Name: "vat_return_get", Description: "Get VAT return", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period"],"properties":{"period":{"type":"string","minLength":4,"maxLength":7}}}`), Handler: vatReturnGet},
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func contextGet(ctx context.Context, cc CallContext, _ json.RawMessage) ToolResult {
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	company, err := invoicing.LoadCompanyProfile(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	year := tax.CurrentFinancialYear(now, company.FYStartMonth)
	start, end := tax.FinancialYearBounds(year, company.FYStartMonth)
	trial, err := ledger.TrialBalance(ctx, cc.DB, start.Format("2006-01-02"), end.Format("2006-01-02"))
	if err != nil {
		return domainError(err)
	}
	var revenue, expenses int64
	for _, row := range trial.Rows {
		switch row.Type {
		case "income":
			revenue += row.CreditCents - row.DebitCents
		case "expense":
			expenses += row.DebitCents - row.CreditCents
		}
	}
	bankStatus, err := bank.GetReconcileStatus(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	kpis := map[string]any{"cash_cents": bankStatus.Ledger1910Cents, "revenue_cents": revenue, "expenses_cents": expenses, "profit_cents": revenue - expenses}
	if company.Calendar().VATLiable(today) && today >= company.BookStartDate {
		period, periodErr := tax.PeriodForDate(company.VATPeriod, now)
		if periodErr != nil {
			return domainError(periodErr)
		}
		summary, computeErr := vat.ComputeReturn(ctx, cc.DB, period, now)
		if computeErr != nil {
			return domainError(computeErr)
		}
		kpis["vat_cents"], kpis["vat_period"], kpis["vat_due_date"] = summary.NetPayableCents, period.Code, period.DueDate
	}
	sales, err := invoicing.ListSalesInvoices(ctx, cc.DB, "sent")
	if err != nil {
		return domainError(err)
	}
	purchases, err := invoicing.ListPurchaseInvoices(ctx, cc.DB, "all")
	if err != nil {
		return domainError(err)
	}
	var overdueSales, overduePurchases, missingReceipts int
	for _, invoice := range sales {
		if invoice.DueDate < today {
			overdueSales++
		}
	}
	for _, invoice := range purchases {
		if invoice.Status == "unpaid" && invoice.DueDate < today {
			overduePurchases++
		}
		if invoice.MissingReceipt() {
			missingReceipts++
		}
	}
	unmatched, err := bank.CountUnmatchedTransactions(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	deadlines, err := tax.PreviewDeadlines(ctx, cc.DB, now)
	if err != nil {
		return domainError(err)
	}
	var overdueDeadlines, unfiledVAT int
	for _, d := range deadlines {
		if d.Status != "open" {
			continue
		}
		if d.Kind != "vat" && d.DueDate < today {
			overdueDeadlines++
		}
		if d.Kind == "vat" && d.PeriodEnd < today {
			unfiledVAT++
		}
	}
	c := companyGet(ctx, cc, nil)
	if c.IsError {
		return c
	}
	return ToolResult{Data: map[string]any{
		"user":    map[string]any{"id": cc.User.ID, "name": cc.User.Name, "email": cc.User.Email, "role": cc.User.Role},
		"company": c.Data, "today": today, "fy_start": start.Format("2006-01-02"), "fy_end": end.Format("2006-01-02"),
		"rates": tax.CurrentRates(now), "kpis": kpis,
		"attention": map[string]any{"overdue_sales": overdueSales, "overdue_purchases": overduePurchases, "missing_receipts": missingReceipts, "unmatched_bank": unmatched, "overdue_deadlines": overdueDeadlines, "unfiled_vat": unfiledVAT},
	}, Summary: "Read accounting context"}
}

func vatReturnGet(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Period string `json:"period"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	period, err := vat.ParsePeriod(ctx, cc.DB, a.Period)
	if err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	s, err := vat.ComputeReturn(ctx, cc.DB, period, time.Now().UTC())
	if err != nil {
		return domainError(err)
	}
	amounts := map[string]int64{
		"sales_net_2550": s.SalesNet2550Cents, "sales_vat_2550": s.SalesVAT2550Cents,
		"sales_net_1350": s.SalesNet1350Cents, "sales_vat_1350": s.SalesVAT1350Cents,
		"sales_net_1000": s.SalesNet1000Cents, "sales_vat_1000": s.SalesVAT1000Cents,
		"sales_net_eu_b2b": s.SalesNetEUB2BCents, "sales_net_zero": s.SalesNetZeroCents,
		"total_sales_net": s.TotalSalesNetCents, "sales_output_vat": s.SalesOutputVATCents,
		"purchases_domestic_net": s.PurchasesDomesticNetCents, "purchases_domestic_vat": s.PurchasesDomesticVATCents,
		"purchases_reverse_charge_net": s.PurchasesReverseChargeNetCents, "purchases_reverse_charge_vat": s.PurchasesReverseChargeVATCents,
		"total_purchases_net": s.TotalPurchasesNetCents, "total_output_vat": s.TotalOutputVATCents,
		"total_input_vat": s.TotalInputVATCents, "net_payable": s.NetPayableCents,
		"ledger_2960_net": s.Ledger2960NetCents, "ledger_1918_net": s.Ledger1918NetCents, "ledger_variance": s.LedgerVarianceCents,
		"sales_net_2400": s.SalesNet2400Cents, "sales_vat_2400": s.SalesVAT2400Cents,
		"sales_net_1400": s.SalesNet1400Cents, "sales_vat_1400": s.SalesVAT1400Cents,
		"sales_net_eu_goods": s.SalesNetEUGoodsCents, "sales_net_eu_services": s.SalesNetEUServicesCents,
		"sales_net_non_eu_services": s.SalesNetNonEUServicesCents, "sales_net_zero_rated": s.SalesNetZeroRatedCents,
		"sales_net_exempt": s.SalesNetExemptCents, "sales_net_out_of_scope": s.SalesNetOutOfScopeCents,
		"purchases_exempt_net": s.PurchasesExemptNetCents, "purchases_out_of_scope_net": s.PurchasesOutOfScopeNetCents,
		"purchases_non_deductible_vat":        s.PurchasesNonDeductibleVATCents,
		"purchases_reverse_charge_deductible": s.PurchasesReverseChargeDeductibleCents,
		"purchases_eu_goods_net":              s.PurchasesEUGoodsNetCents, "purchases_eu_goods_vat": s.PurchasesEUGoodsVATCents,
		"purchases_eu_services_net": s.PurchasesEUServicesNetCents, "purchases_eu_services_vat": s.PurchasesEUServicesVATCents,
		"purchases_non_eu_services_net": s.PurchasesNonEUServicesNetCents, "purchases_non_eu_services_vat": s.PurchasesNonEUServicesVATCents,
		"manual_output_vat": s.ManualOutputVATCents, "manual_input_vat": s.ManualInputVATCents,
	}
	summary := map[string]any{"period": s.Period, "vat_registered": s.VATRegistered, "has_ledger_variance": s.HasLedgerVariance, "is_nil": s.IsNil, "is_filed": s.IsFiled, "is_overdue": s.IsOverdue, "history_conflict": s.HistoryConflict,
		"can_mark_filed": s.CanMarkFiled, "has_unclassified_vat": s.HasUnclassifiedVAT, "unclassified_vat_postings": s.UnclassifiedVATPostings,
		"event_documents": s.EventDocuments, "legacy_documents": s.LegacyDocuments}
	if s.HasUnclassifiedVAT {
		summary["error"] = fmt.Sprintf("%d manual VAT posting(s) are unclassified and excluded from every figure; classify them with journal_vat_classify before filing.", len(s.UnclassifiedVATPostings))
	}
	for name, cents := range amounts {
		summary[name+"_cents"] = cents
		summary[name+"_eur"] = money.FormatEUR(cents, cc.Lang)
	}
	summary["mytax_boxes"] = map[string]int64{
		"sales_vat_2550_cents": s.SalesVAT2550Cents, "sales_vat_2400_cents": s.SalesVAT2400Cents,
		"sales_vat_1350_cents": s.SalesVAT1350Cents, "sales_vat_1400_cents": s.SalesVAT1400Cents,
		"sales_vat_1000_cents": s.SalesVAT1000Cents, "sales_net_eu_b2b_cents": s.SalesNetEUB2BCents,
		"sales_net_zero_cents": s.SalesNetZeroCents, "sales_net_zero_rated_cents": s.SalesNetZeroRatedCents,
		"purchases_reverse_charge_net_cents": s.PurchasesReverseChargeNetCents, "purchases_reverse_charge_vat_cents": s.PurchasesReverseChargeVATCents,
		"total_input_vat_cents": s.TotalInputVATCents, "net_payable_cents": s.NetPayableCents,
	}
	return ToolResult{Data: map[string]any{"summary": summary}, Summary: "Computed VAT return"}
}

func companyUpdate(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Name          string  `json:"name"`
		BusinessID    string  `json:"business_id"`
		VATRegistered *bool   `json:"vat_registered"`
		VATNumber     *string `json:"vat_number"`
		VATPeriod     *string `json:"vat_period"`
		FYStartMonth  *int    `json:"fy_start_month"`
		BookStartDate *string `json:"book_start_date"`
		VATStartDate  *string `json:"vat_start_date"`
		VATEndDate    *string `json:"vat_end_date"`
		BankName      *string `json:"bank_name"`
		IBAN          *string `json:"iban"`
		Email         *string `json:"email"`
		Address       *string `json:"address"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	company, err := invoicing.LoadCompanyProfile(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	expected := company
	company.Name, company.BusinessID = a.Name, a.BusinessID
	if a.VATRegistered != nil {
		company.VATRegistered = *a.VATRegistered
	}
	if a.VATNumber != nil {
		company.VATNumber = *a.VATNumber
	}
	if a.VATPeriod != nil {
		company.VATPeriod = *a.VATPeriod
	}
	if a.FYStartMonth != nil {
		company.FYStartMonth = *a.FYStartMonth
	}
	if a.BookStartDate != nil {
		company.BookStartDate = *a.BookStartDate
	}
	if a.VATStartDate != nil {
		company.VATStartDate = *a.VATStartDate
	}
	if a.VATEndDate != nil {
		company.VATEndDate = *a.VATEndDate
	}
	if err := company.Calendar().ValidateDates(); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if !cc.Confirmed {
		changes := map[string]any{}
		compare := func(field string, from, to any) {
			if from != to {
				changes[field] = map[string]any{"from": from, "to": to}
			}
		}
		compare("vat_registered", expected.VATRegistered, company.VATRegistered)
		compare("vat_period", expected.VATPeriod, company.VATPeriod)
		compare("fy_start_month", expected.FYStartMonth, company.FYStartMonth)
		compare("book_start_date", expected.BookStartDate, company.BookStartDate)
		compare("vat_start_date", expected.VATStartDate, company.VATStartDate)
		compare("vat_end_date", expected.VATEndDate, company.VATEndDate)
		if len(changes) > 0 {
			summary := "Confirm the validated company tax-period changes."
			return ToolResult{Summary: summary, ConfirmRequired: &ConfirmationPrompt{Summary: summary, Details: changes}}
		}
	}
	if a.BankName != nil {
		company.BankName = *a.BankName
	}
	if a.IBAN != nil {
		company.IBAN = *a.IBAN
	}
	if a.Email != nil {
		company.Email = *a.Email
	}
	if a.Address != nil {
		company.Address = *a.Address
	}
	if err := invoicing.UpdateCompanyProfileIfUnchanged(ctx, cc.DB, company, expected, &cc.User.ID); err != nil {
		return domainError(err)
	}
	if _, err := tax.SyncDeadlines(ctx, cc.DB, time.Now().UTC()); err != nil {
		slog.Error("sync deadlines after company update", "error", err)
		result := toolError("domain_error", "company updated, but syncing deadlines failed; review deadlines before retrying")
		result.DirtyKeys = []string{"settings", "dashboard", "deadlines", "vat"}
		return result
	}
	result := companyGet(ctx, cc, nil)
	if result.IsError {
		return result
	}
	return ToolResult{Data: map[string]any{"company": result.Data, "deadlines_synced": true}, Summary: "Updated company settings"}
}

func deadlineData(d tax.Deadline, today string) map[string]any {
	return map[string]any{"id": d.ID, "kind": d.Kind, "period": d.Period, "due_date": d.DueDate, "status": d.Status, "done_at": d.DoneAt, "is_overdue": d.Status == "open" && d.DueDate < today}
}

func deadlinesList(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Status string `json:"status"`
		Sync   *bool  `json:"sync"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	now := time.Now().UTC()
	var deadlines []tax.Deadline
	var err error
	if a.Sync != nil && !*a.Sync {
		deadlines, err = tax.ListDeadlines(ctx, cc.DB)
	} else if cc.Scope == "read" {
		deadlines, err = tax.PreviewDeadlines(ctx, cc.DB, now)
	} else {
		deadlines, err = tax.SyncDeadlines(ctx, cc.DB, now)
	}
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(deadlines))
	for _, d := range deadlines {
		if a.Status == "" || a.Status == "all" || d.Status == a.Status {
			out = append(out, deadlineData(d, now.Format("2006-01-02")))
		}
	}
	return ToolResult{Data: map[string]any{"deadlines": out}, Summary: "Listed deadlines"}
}

func deadlineSetStatus(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID   int64 `json:"deadline_id"`
		Done bool  `json:"done"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	deadline, err := tax.SetDeadlineStatus(ctx, cc.DB, a.ID, a.Done, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"deadline": deadlineData(deadline, time.Now().UTC().Format("2006-01-02"))}, Summary: "Updated deadline"}
}
