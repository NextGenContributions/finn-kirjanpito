package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func (r *Registry) registerPageContextTools() {
	if err := r.Register(Tool{
		Name: "page_context_refresh", Description: "Refresh facts for the page currently open in the browser",
		Exposure:    ExposureAgentOnly,
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		Handler:     pageContextRefresh,
	}); err != nil {
		panic(err)
	}
}

func pageContextRefresh(ctx context.Context, cc CallContext, _ json.RawMessage) ToolResult {
	var page struct {
		Route    string `json:"route"`
		Title    string `json:"title"`
		Resource string `json:"resource"`
		EntityID *int64 `json:"entity_id"`
		Period   string `json:"period"`
		Summary  string `json:"summary"`
	}
	if len(cc.PageContext) == 0 || !json.Valid(cc.PageContext) {
		return toolError("page_context_unavailable", "No current page context is available.")
	}
	if err := json.Unmarshal(cc.PageContext, &page); err != nil || page.Resource == "" {
		return toolError("page_context_unavailable", "No current page context is available.")
	}
	args := func(values map[string]any) json.RawMessage {
		encoded, _ := json.Marshal(values)
		return encoded
	}
	var result ToolResult
	switch page.Resource {
	case "dashboard", "reports", "settings", "deadlines", "bank":
		if page.Resource == "bank" {
			status, err := bank.GetReconcileStatus(ctx, cc.DB)
			if err != nil {
				return domainError(err)
			}
			return ToolResult{Data: map[string]any{"bank_status": status}, Summary: "Refreshed bank status"}
		}
		result = contextGet(ctx, cc, nil)
	case "sales":
		if page.EntityID != nil {
			result = getSales(ctx, cc, args(map[string]any{"invoice_id": *page.EntityID}))
		} else {
			result = listSales(ctx, cc, args(map[string]any{"status": "all"}))
		}
	case "purchases":
		if page.EntityID != nil {
			result = getPurchase(ctx, cc, args(map[string]any{"invoice_id": *page.EntityID}))
		} else {
			result = listPurchases(ctx, cc, args(map[string]any{"status": "all"}))
		}
	case "journal":
		if page.EntityID != nil {
			result = journalGet(ctx, cc, args(map[string]any{"entry_id": *page.EntityID}))
		} else {
			result = journalList(ctx, cc, args(map[string]any{}))
		}
	case "vat":
		if page.Period == "" {
			result = vatPeriodsList(ctx, cc, args(map[string]any{}))
		} else {
			result = vatReturnGet(ctx, cc, args(map[string]any{"period": page.Period}))
		}
	case "contacts":
		if page.EntityID != nil {
			contact, err := invoicing.GetContact(ctx, cc.DB, *page.EntityID)
			if err != nil {
				return domainError(err)
			}
			result = ToolResult{Data: map[string]any{"contact": contactData(contact)}, Summary: "Read contact", Link: "/contacts"}
		} else {
			contacts, err := invoicing.ListContacts(ctx, cc.DB, "all")
			if err != nil {
				return domainError(err)
			}
			rows := make([]map[string]any, 0, len(contacts))
			for _, contact := range contacts {
				rows = append(rows, contactData(contact))
			}
			result = ToolResult{Data: map[string]any{"contacts": rows}, Summary: fmt.Sprintf("Found %d contacts", len(rows))}
		}
	case "accounts":
		accounts, err := ledger.ListAccounts(ctx, cc.DB, false)
		if err != nil {
			return domainError(err)
		}
		rows := make([]map[string]any, 0, len(accounts))
		for _, account := range accounts {
			rows = append(rows, map[string]any{"id": account.ID, "code": account.Code, "name_fi": account.NameFI, "name_en": account.NameEN, "type": account.Type, "balance_cents": account.BalanceCents})
		}
		result = ToolResult{Data: map[string]any{"accounts": rows}, Summary: fmt.Sprintf("Found %d accounts", len(rows))}
	case "yearend":
		year, err := strconv.Atoi(page.Period)
		if err != nil || year == 0 {
			return toolError("page_context_unavailable", "The current year-end page has no valid year.")
		}
		result = yearendRead("status")(ctx, cc, args(map[string]any{"year": year}))
	case "help":
		result = ToolResult{Data: map[string]any{"route": page.Route, "title": page.Title, "summary": page.Summary}, Summary: "Refreshed current help page"}
	default:
		return toolError("page_context_unavailable", "The current page does not have refreshable accounting data.")
	}
	if result.IsError {
		return result
	}
	return ToolResult{
		Data:    map[string]any{"page_context": page, "entity_data": result.Data},
		Summary: "Refreshed current page data: " + page.Resource,
		Link:    result.Link,
	}
}
