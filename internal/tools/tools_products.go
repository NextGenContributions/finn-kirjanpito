package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

var defaultVATProperties = `"vat_treatment":{"type":"string","enum":` + enumJSON([]string{""}, ledger.DefaultTreatments()) +
	`},"vat_rate_family":{"type":"string","enum":` + enumJSON([]string{""}, ledger.DefaultRateFamilies()) + `}`

func (r *Registry) registerProducts() {
	fields := `"name":{"type":"string","minLength":1,"maxLength":200},"description":{"type":"string","maxLength":300},` +
		`"sale_account_id":{"type":"integer","minimum":1},"purchase_account_id":{"type":"integer","minimum":1},` + defaultVATProperties +
		`,"unit":{"type":"string","maxLength":32},"unit_price_cents":{"type":"integer","minimum":0},"active":{"type":"boolean"}`
	for _, tool := range []Tool{{
		Name: "product_list", Description: "List products and services with prospective line defaults", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"include_archived":{"type":"boolean"}}}`),
		Handler: func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
			var a struct {
				IncludeArchived bool `json:"include_archived"`
			}
			if err := json.Unmarshal(raw, &a); err != nil {
				return toolError("invalid_arguments", err.Error())
			}
			products, err := invoicing.ListProducts(ctx, cc.DB, a.IncludeArchived)
			if err != nil {
				return domainError(err)
			}
			return ToolResult{Data: map[string]any{"products": products}, Summary: fmt.Sprintf("Found %d products", len(products)), Link: "/products"}
		},
	}, {
		Name: "product_create", Description: "Create a product/service with a net unit price and at least one sale or purchase account", Mode: ModeWrite, DirtyKeys: []string{"products"},
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name","unit_price_cents"],"properties":{` + fields + `}}`),
		Handler:     saveProduct,
	}, {
		Name: "product_update", Description: "Replace a product's defaults; include all fields to retain and set active=false to archive. Existing lines are not changed.", Mode: ModeWrite, DirtyKeys: []string{"products"},
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["product_id","name","unit_price_cents","active"],"properties":{"product_id":{"type":"integer","minimum":1},` + fields + `}}`),
		Handler:     saveProduct,
	}} {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func saveProduct(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	a := struct {
		ID int64 `json:"product_id"`
		invoicing.ProductInput
	}{ProductInput: invoicing.ProductInput{Active: true}}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	p, err := invoicing.SaveProduct(ctx, cc.DB, a.ID, a.ProductInput, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"product": p}, Summary: "Saved product " + p.Name, Link: "/products"}
}
