package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

func (r *Registry) registerYearEnd() {
	const yearSchema = `{"type":"object","additionalProperties":false,"required":["year"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200}}}`
	const assetFields = `"name":{"type":"string","minLength":1,"maxLength":200},"acquired_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"cost_cents":{"type":"integer","minimum":1},"useful_life_years":{"type":"integer","minimum":1},"salvage_cents":{"type":"integer","minimum":0},` + accountChoice + `,"depreciation_account_id":{"type":"integer","minimum":1},"disposed_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}`
	const assetRequired = `"name","acquired_date","cost_cents","useful_life_years"`
	tools := []Tool{
		{Name: "yearend_status_get", Description: "Get year-end status", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("status")},
		{Name: "yearend_assets_list", Description: "List fixed assets", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("assets")},
		{Name: "yearend_notes_get", Description: "Get year-end notes", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("notes")},
		{Name: "yearend_statements_pack_get", Description: "Get financial statements pack", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("pack")},
		{Name: "yearend_asset_create", Description: "Create a fixed asset", Mode: ModeWrite, DirtyKeys: []string{"yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":[` + assetRequired + `],"properties":{` + assetFields + `,"depreciation_account_code":{"type":"string","minLength":1}}}`), Handler: yearendAssetSave(false)},
		{Name: "yearend_asset_update", Description: "Update a fixed asset", Mode: ModeWrite, DirtyKeys: []string{"yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["asset_id",` + assetRequired + `],"properties":{"asset_id":{"type":"integer","minimum":1},` + assetFields + `}}`), Handler: yearendAssetSave(true)},
		{Name: "yearend_asset_delete", Description: "Delete a fixed asset", Mode: ModeDestructive, DirtyKeys: []string{"yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["asset_id"],"properties":{"asset_id":{"type":"integer","minimum":1}}}`), Handler: yearendAssetDelete},
		{Name: "yearend_post_depreciation", Description: "Post year-end depreciation", Mode: ModeDestructive, DirtyKeys: []string{"yearend", "journal", "reports", "dashboard"}, InputSchema: json.RawMessage(yearSchema), Handler: yearendWrite("depreciation")},
		{Name: "yearend_post_closing", Description: "Post year-end closing", Mode: ModeDestructive, DirtyKeys: []string{"yearend", "journal", "reports", "dashboard"}, InputSchema: json.RawMessage(yearSchema), Handler: yearendWrite("closing")},
		{Name: "yearend_lock_year", Description: "Seal a financial year after its closing entry is posted (or, for a year with nothing to close, with a dormant_attestation)", Mode: ModeDestructive, DirtyKeys: []string{"yearend", "settings", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"note":{"type":"string","maxLength":500},"dormant_attestation":{"type":"string","maxLength":1000}}}`), Handler: yearendWrite("lock")},
		{Name: "yearend_notes_save", Description: "Save year-end notes", Mode: ModeWrite, DirtyKeys: []string{"yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"accounting_principles":{"type":"string"},"commitments":{"type":"string"},"related_party_notes":{"type":"string"},"auditor_note":{"type":"string"},"employee_avg":{"type":"integer","minimum":0}}}`), Handler: yearendNotesSave},
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func yearendRead(kind string) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a struct {
			Year int `json:"year"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		if kind == "notes" {
			notes, err := reports.GetYearEndNotes(ctx, cc.DB, a.Year)
			if err != nil {
				return domainError(err)
			}
			return ToolResult{Data: map[string]any{"notes": notes}, Summary: "Read year-end notes"}
		}
		status, err := reports.GetYearEndStatus(ctx, cc.DB, a.Year)
		if err != nil {
			return domainError(err)
		}
		if kind == "status" {
			return ToolResult{Data: map[string]any{"status": status}, Summary: "Read year-end status"}
		}
		assets, err := reports.ListAssets(ctx, cc.DB, a.Year, status.FYStartDate, status.FYEndDate)
		if err != nil {
			return domainError(err)
		}
		if assets == nil {
			assets = []reports.AssetView{}
		}
		if kind == "assets" {
			return ToolResult{Data: map[string]any{"assets": assets}, Summary: "Listed fixed assets"}
		}
		company, err := invoicing.LoadCompanyProfile(ctx, cc.DB)
		if err != nil {
			return domainError(err)
		}
		income, err := reports.PMAIncomeStatement(ctx, cc.DB, status.FYStartDate, status.FYEndDate)
		if err != nil {
			return domainError(err)
		}
		balance, err := reports.PMABalanceSheet(ctx, cc.DB, status.FYEndDate)
		if err != nil {
			return domainError(err)
		}
		trial, err := reports.BuildTrialBalance(ctx, cc.DB, status.FYEndDate)
		if err != nil {
			return domainError(err)
		}
		notes, err := reports.GetYearEndNotes(ctx, cc.DB, a.Year)
		if err != nil {
			return domainError(err)
		}
		link := fmt.Sprintf("/year-end/%d/pack", a.Year)
		return ToolResult{Data: map[string]any{"company": company, "status": status, "income_statement": income, "balance_sheet": balance, "trial_balance": trial, "notes": notes, "assets": assets, "print_url": link, "disclaimer": i18n.T(cc.Lang, "app.footer_disclaimer")}, Summary: "Generated financial statements pack", Link: link}
	}
}

func yearendAssetSave(update bool) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a struct {
			ID                      int64  `json:"asset_id"`
			Name                    string `json:"name"`
			AcquiredDate            string `json:"acquired_date"`
			CostCents               int64  `json:"cost_cents"`
			UsefulLifeYears         int    `json:"useful_life_years"`
			SalvageCents            int64  `json:"salvage_cents"`
			AccountID               *int64 `json:"account_id"`
			AccountCode             string `json:"account_code"`
			DepreciationAccountID   *int64 `json:"depreciation_account_id"`
			DepreciationAccountCode string `json:"depreciation_account_code"`
			DisposedDate            string `json:"disposed_date"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		if (a.AccountID == nil) == (a.AccountCode == "") || a.DepreciationAccountID != nil && a.DepreciationAccountCode != "" {
			return toolError("invalid_arguments", "Provide exactly one asset account and at most one depreciation account")
		}
		account, err := resolveAccount(ctx, cc, a.AccountID, a.AccountCode, true)
		if err != nil {
			return domainError(err)
		}
		dep, err := resolveAccount(ctx, cc, a.DepreciationAccountID, a.DepreciationAccountCode, false)
		if err != nil {
			return domainError(err)
		}
		input := reports.AssetInput{Name: a.Name, AcquiredDate: a.AcquiredDate, CostCents: a.CostCents, UsefulLifeYears: a.UsefulLifeYears, SalvageCents: a.SalvageCents, AccountID: account, DepreciationAccountID: dep, DisposedDate: a.DisposedDate}
		if update {
			err = reports.UpdateAsset(ctx, cc.DB, a.ID, input, &cc.User.ID)
		} else {
			a.ID, err = reports.CreateAsset(ctx, cc.DB, input, &cc.User.ID)
		}
		if err != nil {
			return domainError(err)
		}
		company, err := invoicing.LoadCompanyProfile(ctx, cc.DB)
		if err != nil {
			return domainError(err)
		}
		year := tax.CurrentFinancialYear(time.Now().UTC(), company.FYStartMonth)
		start, end := tax.FinancialYearBounds(year, company.FYStartMonth)
		assets, err := reports.ListAssets(ctx, cc.DB, year, start.Format("2006-01-02"), end.Format("2006-01-02"))
		if err != nil {
			return domainError(err)
		}
		for _, asset := range assets {
			if asset.ID == a.ID {
				data := map[string]any{"asset": asset}
				if !update {
					data["id"] = a.ID
				}
				return ToolResult{Data: data, Summary: "Saved fixed asset"}
			}
		}
		return toolError("domain_error", "Saved asset could not be found")
	}
}

func yearendAssetDelete(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID int64 `json:"asset_id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if err := reports.DeleteAsset(ctx, cc.DB, a.ID, &cc.User.ID); err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"asset_id": a.ID, "deleted": true}, Summary: "Deleted fixed asset"}
}

func yearendWrite(kind string) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a struct {
			Year               int    `json:"year"`
			Note               string `json:"note"`
			DormantAttestation string `json:"dormant_attestation"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		link := fmt.Sprintf("/year-end/%d", a.Year)
		data := map[string]any{"year": a.Year, "link": link}
		switch kind {
		case "depreciation":
			count, err := reports.PostYearEndDepreciation(ctx, cc.DB, a.Year, &cc.User.ID)
			if err != nil {
				return domainError(err)
			}
			data["posted_count"] = count
		case "closing":
			id, err := reports.PostYearEndClosing(ctx, cc.DB, a.Year, &cc.User.ID)
			if err != nil {
				return domainError(err)
			}
			data["closing_entry_id"] = id
		case "lock":
			status, err := reports.GetYearEndStatus(ctx, cc.DB, a.Year)
			if err != nil {
				return domainError(err)
			}
			if err = reports.LockYear(ctx, cc.DB, a.Year, &cc.User.ID, reports.SealInput{Note: a.Note, DormantAttestation: a.DormantAttestation}); err != nil {
				return domainError(err)
			}
			data["locked_months"] = status.Months
		}
		return ToolResult{Data: data, Summary: "Updated year-end", Link: link}
	}
}

func yearendNotesSave(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Year                 int    `json:"year"`
		AccountingPrinciples string `json:"accounting_principles"`
		Commitments          string `json:"commitments"`
		RelatedPartyNotes    string `json:"related_party_notes"`
		AuditorNote          string `json:"auditor_note"`
		EmployeeAvg          int    `json:"employee_avg"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	input := reports.YearEndNotes{Year: a.Year, AccountingPrinciples: a.AccountingPrinciples, Commitments: a.Commitments, RelatedPartyNotes: a.RelatedPartyNotes, AuditorNote: a.AuditorNote, EmployeeAvg: a.EmployeeAvg}
	if err := reports.SaveYearEndNotes(ctx, cc.DB, input, &cc.User.ID); err != nil {
		return domainError(err)
	}
	notes, err := reports.GetYearEndNotes(ctx, cc.DB, a.Year)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/year-end/%d", a.Year)
	return ToolResult{Data: map[string]any{"notes": notes, "link": link}, Summary: "Saved year-end notes", Link: link}
}
