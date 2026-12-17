package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

const yearSchema = `{"type":"object","additionalProperties":false,"required":["year"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200}}}`
const assetFields = `"name":{"type":"string","minLength":1,"maxLength":200},"acquired_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"cost_cents":{"type":"integer","minimum":1},"useful_life_years":{"type":"integer","minimum":1,"maximum":100},"salvage_cents":{"type":"integer","minimum":0},` + accountChoice + `,"depreciation_account_id":{"type":"integer","minimum":1}`
const assetRequired = `"name","acquired_date","cost_cents","useful_life_years"`

func (r *Registry) registerYearEnd() {
	tools := []Tool{
		{Name: "yearend_status_get", Description: "Get year-end status", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("status")},
		{Name: "yearend_assets_list", Description: "List fixed assets", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("assets")},
		{Name: "yearend_notes_get", Description: "Get year-end notes", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("notes")},
		{Name: "yearend_statements_pack_get", Description: "Get financial statements pack", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("pack")},
		{Name: "balance_specification_get", Description: "Get the private balance-sheet specification (tase-erittely) for a financial year. Internal only, not for PRH. Read-only; does not record a filing.", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("balance_specification")},
		{Name: "yearend_asset_create", Description: "Create a fixed asset", Mode: ModeWrite, AdminOnly: true, DirtyKeys: []string{"yearend"}, InputSchema: assetSaveSchema(false), Handler: yearendAssetSave(false)},
		{Name: "yearend_asset_update", Description: "Update a fixed asset", Mode: ModeWrite, AdminOnly: true, DirtyKeys: []string{"yearend"}, InputSchema: assetSaveSchema(true), Handler: yearendAssetSave(true)},
		{Name: "yearend_asset_delete", Description: "Delete a fixed asset", Mode: ModeDestructive, AdminOnly: true, DirtyKeys: []string{"yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["asset_id"],"properties":{"asset_id":{"type":"integer","minimum":1}}}`), Handler: yearendAssetDelete},
		{Name: "yearend_post_depreciation", Description: "Post year-end depreciation", Mode: ModeDestructive, AdminOnly: true, DirtyKeys: []string{"yearend", "journal", "reports", "dashboard"}, InputSchema: json.RawMessage(yearSchema), Handler: yearendWrite("depreciation")},
		{Name: "yearend_post_closing", Description: "Post year-end closing", Mode: ModeDestructive, AdminOnly: true, DirtyKeys: []string{"yearend", "journal", "reports", "dashboard"}, InputSchema: json.RawMessage(yearSchema), Handler: yearendWrite("closing")},
		{Name: "yearend_readiness_get", Description: "Get the closing readiness checklist: blocking gates (pass/fail/attested/not_applicable with fix_url and the facts an attestation must cover) and separate non-blocking warnings", InputSchema: json.RawMessage(yearSchema), Handler: yearendRead("readiness")},
		{Name: "yearend_attest", Description: "Record (action attest) or withdraw (action withdraw) a reasoned attestation of one failing attestable readiness gate (vat, bank, purchase_evidence, fixed_assets, accruals, tax, comparatives). It records the user, reason and time and covers only the gate's current facts. Attest only what the user confirms after review", Mode: ModeDestructive, AdminOnly: true, DirtyKeys: []string{"yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year","gate","reason"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"gate":{"type":"string","enum":["vat","bank","purchase_evidence","fixed_assets","accruals","tax","comparatives"]},"reason":{"type":"string","minLength":1,"maxLength":1000},"action":{"type":"string","enum":["attest","withdraw"]}}}`), Handler: yearendAttest},
		{Name: "yearend_lock_year", AdminOnly: true, Description: "Seal a financial year and freeze its statement version with hashes. Needs every readiness gate passing, the posted closing (or dormant_attestation for a year with nothing to close), pack_digest = review_digest from yearend_statements_pack_get, and sign-off: preparer, signatories (signing board members), board_approved_on, plus auditor_name and auditor_report_on when audited", Mode: ModeDestructive, DirtyKeys: []string{"yearend", "settings", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year","pack_digest","preparer","signatories","board_approved_on"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"note":{"type":"string","maxLength":500},"dormant_attestation":{"type":"string","maxLength":1000},"pack_digest":{"type":"string","pattern":"^[0-9a-f]{64}$"},"preparer":{"type":"string","minLength":1,"maxLength":200},"signatories":{"type":"string","minLength":1,"maxLength":1000},"board_approved_on":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"audited":{"type":"boolean"},"auditor_name":{"type":"string","maxLength":200},"auditor_report_on":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}}}`), Handler: yearendWrite("lock")},
		{Name: "yearend_adoption_record", Description: "Record the general meeting's adoption date of the sealed statement version (immutable). Needed before the PRH filing", Mode: ModeDestructive, AdminOnly: true, DirtyKeys: []string{"yearend", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year","adopted_on"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"adopted_on":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"note":{"type":"string","maxLength":1000}}}`), Handler: yearendAdoption},
		{Name: "yearend_filing_record", AdminOnly: true, Description: "Record immutable evidence for the corporate income tax return (kind 6b) or the PRH financial statements filing (kind prh) of the sealed version: stage prepared, submitted (channel omavero/ytj/paper, date, authority reference or receipt; completes the deadline) or accepted. Nothing is sent to Vero or PRH: the user files outside the app first. Printing or exporting never records a filing", Mode: ModeDestructive, DirtyKeys: []string{"yearend", "deadlines", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["year","kind","stage","date"],"properties":{"year":{"type":"integer","minimum":1990,"maximum":2200},"kind":{"type":"string","enum":["6b","prh"]},"stage":{"type":"string","enum":["prepared","submitted","accepted"]},"channel":{"type":"string","enum":["omavero","ytj","paper"]},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"reference":{"type":"string","maxLength":200},"note":{"type":"string","maxLength":1000},"attachment_id":{"type":"string"},"filename":{"type":"string"},"content_base64":{"type":"string"}}}`), Handler: yearendFiling},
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
		if kind == "balance_specification" {
			spec, err := reports.GetBalanceSpecification(ctx, cc.DB, a.Year)
			if err != nil {
				return domainError(err)
			}
			link := fmt.Sprintf("/year-end/%d/balance-specification", a.Year)
			return ToolResult{Data: map[string]any{"balance_specification": spec}, Summary: "Read private balance specification (not for filing)", Link: link}
		}
		if kind == "readiness" {
			rd, err := reports.GetReadiness(ctx, cc.DB, a.Year, time.Now().UTC())
			if err != nil {
				return domainError(err)
			}
			link := fmt.Sprintf("/year-end/%d?stage=readiness", a.Year)
			return ToolResult{Data: map[string]any{"readiness": rd, "link": link}, Summary: "Read year-end readiness", Link: link}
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
			filings, filingsErr := reports.GetStatutoryFilings(ctx, cc.DB, a.Year, time.Now().UTC())
			if filingsErr != nil {
				return domainError(filingsErr)
			}
			return ToolResult{Data: map[string]any{"status": status, "filings": filings}, Summary: "Read year-end status"}
		}
		assets, err := reports.ListAssets(ctx, cc.DB, a.Year, status.FYStartDate, status.FYEndDate)
		if err != nil {
			return domainError(err)
		}
		if assets == nil {
			assets = []reports.AssetView{}
		}
		if kind == "assets" {
			return ToolResult{Data: map[string]any{"assets": assets}, Summary: "Listed fixed assets", Link: fmt.Sprintf("/assets?year=%d", a.Year)}
		}
		link := fmt.Sprintf("/year-end/%d/pack", a.Year)
		data := map[string]any{"status": status, "assets": assets, "print_url": link, "disclaimer": i18n.T(cc.Lang, "app.footer_disclaimer"),
			"filed": false, "filing_note": "Reading or printing the pack records no 6B or PRH filing; use yearend_filing_record after filing outside the app."}
		version, err := reports.GetActiveStatementVersion(ctx, cc.DB, a.Year)
		if err != nil {
			return domainError(err)
		}
		var pack reports.StatementPack
		if version != nil {
			pack = version.Pack.StatementPack
			data["statement_version"] = version
			data["sign_off"] = version.Pack.SignOff
			data["sealed"] = true
		} else {
			var rd reports.Readiness
			var digest string
			pack, rd, digest, err = reports.BuildStatementPack(ctx, cc.DB, a.Year, time.Now().UTC())
			if err != nil {
				return domainError(err)
			}
			data["review_digest"], data["readiness"], data["sealed"] = digest, rd, false
		}
		data["company"], data["income_statement"], data["balance_sheet"] = pack.Company, pack.IncomeStatement, pack.BalanceSheet
		data["assets"], data["accruals"] = pack.Assets, pack.Accruals
		data["trial_balance"], data["notes"], data["comparatives"] = pack.TrialBalance, pack.Notes, pack.Comparatives
		data["comparatives_source"], data["gates"] = pack.ComparativesSource, pack.Gates
		data["private_balance_specification_url"] = fmt.Sprintf("/year-end/%d/balance-specification", a.Year)
		return ToolResult{Data: data, Summary: "Generated financial statements pack", Link: link}
	}
}

func yearendAssetSave(update bool) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var a struct {
			ID                      int64  `json:"asset_id"`
			Name                    string `json:"name"`
			Category                string `json:"category"`
			Method                  string `json:"method"`
			AcquiredDate            string `json:"acquired_date"`
			CostCents               int64  `json:"cost_cents"`
			UsefulLifeYears         int    `json:"useful_life_years"`
			SalvageCents            int64  `json:"salvage_cents"`
			AccountID               *int64 `json:"account_id"`
			AccountCode             string `json:"account_code"`
			DepreciationAccountID   *int64 `json:"depreciation_account_id"`
			DepreciationAccountCode string `json:"depreciation_account_code"`
			AccumulatedAccountID    *int64 `json:"accumulated_account_id"`
			AccumulatedAccountCode  string `json:"accumulated_account_code"`
			AcquisitionPostingID    int64  `json:"acquisition_posting_id"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		if (a.AccountID == nil) == (a.AccountCode == "") || a.DepreciationAccountID != nil && a.DepreciationAccountCode != "" ||
			a.AccumulatedAccountID != nil && a.AccumulatedAccountCode != "" {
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
		contra, err := resolveAccount(ctx, cc, a.AccumulatedAccountID, a.AccumulatedAccountCode, false)
		if err != nil {
			return domainError(err)
		}
		input := reports.AssetInput{Name: a.Name, Category: a.Category, Method: a.Method,
			AcquiredDate: a.AcquiredDate, CostCents: a.CostCents, UsefulLifeYears: a.UsefulLifeYears, SalvageCents: a.SalvageCents,
			AccountID: account, DepreciationAccountID: dep, AccumulatedAccountID: contra, AcquisitionPostingID: a.AcquisitionPostingID}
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
				return ToolResult{Data: data, Summary: "Saved fixed asset", Link: fmt.Sprintf("/assets?year=%d&edit=%d", year, a.ID)}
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
			PackDigest         string `json:"pack_digest"`
			Preparer           string `json:"preparer"`
			Signatories        string `json:"signatories"`
			BoardApprovedOn    string `json:"board_approved_on"`
			Audited            bool   `json:"audited"`
			AuditorName        string `json:"auditor_name"`
			AuditorReportOn    string `json:"auditor_report_on"`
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
			res, err := reports.SealYear(ctx, cc.DB, a.Year, &cc.User.ID, reports.SealInput{
				Note: a.Note, DormantAttestation: a.DormantAttestation, ReviewDigest: a.PackDigest,
				Preparer: a.Preparer, Signatories: a.Signatories, BoardApprovedOn: a.BoardApprovedOn,
				Audited: a.Audited, AuditorName: a.AuditorName, AuditorReportOn: a.AuditorReportOn,
			})
			if err != nil {
				return domainError(err)
			}
			data["locked_months"] = status.Months
			data["statement_version"], data["pack_hash"], data["already_sealed"] = res.Version, res.PackHash, res.AlreadySealed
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

func yearendAttest(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Year   int    `json:"year"`
		Gate   string `json:"gate"`
		Reason string `json:"reason"`
		Action string `json:"action"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	var err error
	if a.Action == "withdraw" {
		err = reports.WithdrawAttestation(ctx, cc.DB, a.Year, a.Gate, a.Reason, &cc.User.ID)
	} else {
		err = reports.AttestGate(ctx, cc.DB, a.Year, a.Gate, a.Reason, &cc.User.ID)
	}
	if err != nil {
		return domainError(err)
	}
	rd, err := reports.GetReadiness(ctx, cc.DB, a.Year, time.Now().UTC())
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/year-end/%d?stage=readiness", a.Year)
	return ToolResult{Data: map[string]any{"gate": rd.Gate(a.Gate), "ready": rd.Ready, "failing": rd.Failing, "link": link}, Summary: "Updated year-end attestation", Link: link}
}

func yearendAdoption(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Year      int    `json:"year"`
		AdoptedOn string `json:"adopted_on"`
		Note      string `json:"note"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if err := reports.RecordAdoption(ctx, cc.DB, reports.AdoptionInput{Year: a.Year, AdoptedOn: a.AdoptedOn, Note: a.Note, UserID: &cc.User.ID}); err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/year-end/%d?stage=filing", a.Year)
	return ToolResult{Data: map[string]any{"year": a.Year, "adopted_on": a.AdoptedOn, "link": link}, Summary: "Recorded adoption of the financial statements", Link: link}
}

func yearendFiling(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Year         int    `json:"year"`
		Kind         string `json:"kind"`
		Stage        string `json:"stage"`
		Channel      string `json:"channel"`
		Date         string `json:"date"`
		Reference    string `json:"reference"`
		Note         string `json:"note"`
		AttachmentID string `json:"attachment_id"`
		Filename     string `json:"filename"`
		Content      string `json:"content_base64"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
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
	if err := reports.RecordStatutoryFiling(ctx, cc.DB, cc.FileStore, reports.FilingInput{
		Year: a.Year, Kind: a.Kind, Stage: a.Stage, Channel: a.Channel, Date: a.Date,
		Reference: a.Reference, Note: a.Note, Receipt: receipt, UserID: &cc.User.ID,
	}); err != nil {
		return domainError(err)
	}
	filings, err := reports.GetStatutoryFilings(ctx, cc.DB, a.Year, time.Now().UTC())
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/year-end/%d?stage=filing", a.Year)
	return ToolResult{Data: map[string]any{"filings": filings, "link": link}, Summary: fmt.Sprintf("Recorded %s %s evidence", a.Kind, a.Stage), Link: link}
}
