package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

func (r *Registry) registerReadOnlyAccounting() {
	empty := json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`)
	tools := []Tool{
		{Name: "company_get", Description: "Read singleton company profile", InputSchema: empty, Handler: companyGet},
		{Name: "period_locks_list", Description: "List active period lock reasons (vat_filing, year_close, manual); a month locked for two reasons is listed twice", InputSchema: empty, Handler: periodLocksList},
		{Name: "audit_log_list", Description: "Read paginated audit log", AdminOnly: true, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"limit":{"type":"integer","minimum":1,"maximum":100},"offset":{"type":"integer","minimum":0}}}`), Handler: auditLogList},
		{Name: "reports_books_export", Description: "Export complete books as a ZIP (base64, up to 4 MiB before encoding; call outside JSON-RPC batches). Specify the financial-year start year or both inclusive dates. Includes journal, ledger, trial balance, chart, document index, accrual and fixed asset workpapers, and manifest, not original attachments.",
			Exposure: ExposureMCPOnly, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"fy_year":{"type":"integer","minimum":1990,"maximum":2200},"from_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"to_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"format":{"type":"string","enum":["zip"]}}}`),
			Handler: booksExport},
		{Name: "vat_periods_list", Description: "List VAT periods for configured schedule", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"years":{"type":"array","items":{"type":"integer","minimum":1990,"maximum":2200}}}}`), Handler: vatPeriodsList},
		{Name: "vat_return_export_csv", Description: "Export the VAT return period breakdown as UTF-8 CSV text; with revision, the frozen summary of that confirmed revision for manual entry in OmaVero (not a Vero submission file)", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period"],"properties":{"period":{"type":"string","minLength":4,"maxLength":7},"revision":{"type":"integer","minimum":1},"lang":{"type":"string","enum":["en","fi"]}}}`), Handler: vatReturnCSV},
		{Name: "vat_return_confirm", Description: "Confirm the reviewed VAT return locally: nothing is sent to Vero. Requires summary.input_digest from vat_return_get. Refuses future, off-schedule, changed or unreconciled returns, and changed figures of a confirmed return (use vat_return_correct). Freezes the revision, transfers deductible VAT to 2960 once and locks the period. Submit in OmaVero and record it with vat_return_submit.", Mode: ModeDestructive, DirtyKeys: vatConfirmDirtyKeys, InputSchema: vatConfirmSchema, Handler: vatReturnConfirm},
		{Name: "vat_period_mark_filed", Description: "Deprecated alias of vat_return_confirm", Mode: ModeDestructive, DirtyKeys: vatConfirmDirtyKeys, InputSchema: vatConfirmSchema, Handler: vatReturnConfirm},
	}
	for _, spec := range []struct {
		name, description, fields string
	}{
		{"report_trial_balance", "Generate trial balance as of date", `"as_of_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}`},
		{"report_income_statement", "Generate Finnish PMA micro-company income statement", `"from_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"to_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}`},
		{"report_balance_sheet", "Generate Finnish PMA balance sheet as of date", `"as_of_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}`},
		{"report_monthly_pl", "Generate monthly P&L breakdown for a financial year", `"fy_year":{"type":"integer","minimum":1990,"maximum":2200}`},
	} {
		tools = append(tools, Tool{
			Name: spec.name, Description: spec.description,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + spec.fields + `,"format":{"type":"string","enum":["json","csv"]},"lang":{"type":"string","enum":["en","fi"]}}}`),
			Handler:     reportHandler(spec.name),
		})
	}
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

const maxInlineBooksZIP = 4 << 20

// BooksExportTimeout caps inline export generation, before MCP serializes it.
const BooksExportTimeout = time.Minute

var errInlineBooksZIPLimit = errors.New("ZIP exceeds the 4 MiB inline export limit")

type inlineBooksZIP struct{ bytes.Buffer }

func (b *inlineBooksZIP) Write(p []byte) (int, error) {
	if len(p) > maxInlineBooksZIP-b.Len() {
		return 0, errInlineBooksZIPLimit
	}
	return b.Buffer.Write(p)
}

func booksExport(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var request reports.BooksExportRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	var bundle inlineBooksZIP
	filename, err := reports.WriteBooksExport(ctx, cc.DB, &bundle, request, time.Now())
	if errors.Is(err, reports.ErrBooksExportPeriod) {
		return toolError("invalid_arguments", err.Error())
	}
	if errors.Is(err, errInlineBooksZIPLimit) {
		params := url.Values{}
		if request.Year != 0 {
			params.Set("year", strconv.Itoa(request.Year))
		} else {
			params.Set("from", request.FromDate)
			params.Set("to", request.ToDate)
		}
		return toolError("export_too_large", err.Error()+". Download the complete export in the web app: /reports/books-export?"+params.Encode())
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return toolError("export_timeout", "Books export timed out; use a shorter date range or download the export from the web app.")
	}
	if err != nil {
		slog.Error("export complete books", "error", err)
		return toolError("internal_error", "Complete books export failed")
	}
	// encoding/json represents the ZIP bytes as standard base64.
	return ToolResult{Data: map[string]any{"filename": filename, "content_type": "application/zip", "content_base64": bundle.Bytes()},
		Summary: "Exported complete books"}
}

func vatReturnCSV(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var args struct {
		Period   string `json:"period"`
		Revision int    `json:"revision"`
		Lang     string `json:"lang"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if args.Lang == "" {
		args.Lang = cc.Lang
	}
	if args.Revision != 0 {
		return vatRevisionCSV(ctx, cc, args.Period, args.Revision, args.Lang)
	}
	period, err := vat.ParsePeriod(ctx, cc.DB, args.Period)
	if err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	summary, err := vat.ComputeReturn(ctx, cc.DB, period, time.Now().UTC())
	if err != nil {
		return domainError(err)
	}
	content, err := vat.ExportCSV(summary, args.Lang)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"filename": "vat-" + period.Code + ".csv", "csv_content": string(content)}, Summary: "Exported VAT return"}
}

var (
	vatConfirmDirtyKeys = []string{"vat", "deadlines", "dashboard", "settings", "yearend", "journal", "reports"}
	vatConfirmSchema    = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period","input_digest"],"properties":{"period":{"type":"string","minLength":4,"maxLength":7},"input_digest":{"type":"string","minLength":64,"maxLength":64}}}`)
)

func companyGet(ctx context.Context, cc CallContext, _ json.RawMessage) ToolResult {
	c, err := invoicing.LoadCompanyProfile(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{
		"name": c.Name, "business_id": c.BusinessID, "vat_number": c.VATNumber,
		"vat_registered": c.VATRegistered, "vat_period": c.VATPeriod, "fy_start_month": c.FYStartMonth,
		"book_start_date": c.BookStartDate, "vat_start_date": c.VATStartDate, "vat_end_date": c.VATEndDate,
		"address": c.Address, "email": c.Email, "iban": c.IBAN, "bank_name": c.BankName, "default_lang": c.DefaultLang,
		"bic": c.BIC, "einvoice_address": c.EInvoiceAddress, "einvoice_operator": c.EInvoiceOperator,
		"payment_reference_base": c.PaymentReferenceBase, "default_payment_terms_days": c.DefaultPaymentTermsDays, "late_interest_margin_bp": c.LateInterestMarginBP,
	}, Summary: "Read company profile"}
}

func periodLocksList(ctx context.Context, cc CallContext, _ json.RawMessage) ToolResult {
	locks, err := ledger.ListPeriodLocks(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(locks))
	for _, lock := range locks {
		out = append(out, map[string]any{"period": lock.Period, "reason": lock.Reason, "ref": lock.Ref, "note": lock.Note, "locked_at": lock.LockedAt, "locked_by": lock.LockedBy, "locked_by_name": lock.LockedByName})
	}
	return ToolResult{Data: map[string]any{"locks": out}, Summary: "Listed period locks"}
}

func auditLogList(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var args struct {
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	total, err := ledger.CountAuditLog(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	entries, err := ledger.ListAuditLogPage(ctx, cc.DB, args.Limit, args.Offset)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{"id": e.ID, "at": e.At, "user_name": e.UserName, "user_email": e.UserEmail, "actor_source": e.ActorSource, "token_id": e.TokenID, "conversation_id": e.ConversationID, "action": e.Action, "entity": e.Entity, "entity_id": e.EntityID, "detail": e.Detail})
	}
	return ToolResult{Data: map[string]any{"total": total, "entries": out}, Summary: "Listed audit log"}
}

func vatPeriodsList(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var args struct {
		Years []int `json:"years"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	company, err := tax.LoadCalendar(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	now := time.Now().UTC()
	if len(args.Years) == 0 {
		args.Years = []int{now.Year(), now.Year() - 1}
	}
	summaries, err := vat.ListReturns(ctx, cc.DB, args.Years, now)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(summaries))
	for _, s := range summaries {
		period := s.Period
		item := map[string]any{"code": period.Code, "start_date": period.StartDate, "end_date": period.EndDate, "due_date": period.DueDate,
			"calc_start": s.CalcStart, "calc_end": s.CalcEnd, "status": s.Status, "can_confirm": s.CanConfirm, "variance_count": len(s.Variances),
			"is_filed": s.Filing.Submitted(), "is_overdue": s.IsOverdue, "is_nil": s.IsNil, "net_payable_cents": s.NetPayableCents,
			"output_vat_cents": s.TotalOutputVATCents, "deductible_vat_cents": s.TotalInputVATCents, "history_conflict": s.HistoryConflict,
			"used_legacy_path": s.UsedLegacyPath, "link": "/vat/" + period.Code,
			"stage": s.Filing.Stage, "active_revision": s.Filing.ActiveRevision, "active_label": s.Filing.ActiveLabel, "settlement_state": s.Filing.SettlementState,
			"outstanding_cents": s.Filing.OutstandingCents, "next_step": s.NextStep()}
		if s.Snapshot != nil {
			item["confirmed_net_payable_cents"] = s.Snapshot.NetPayableCents
		}
		out = append(out, item)
	}
	return ToolResult{Data: map[string]any{"vat_registered": company.VATRegistered, "vat_period": company.VATPeriod, "periods": out, "totals": vat.Totals(summaries)}, Summary: "Listed VAT periods"}
}

func reportHandler(name string) func(context.Context, CallContext, json.RawMessage) ToolResult {
	return func(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
		var args struct {
			AsOfDate string `json:"as_of_date"`
			FromDate string `json:"from_date"`
			ToDate   string `json:"to_date"`
			FYYear   int    `json:"fy_year"`
			Format   string `json:"format"`
			Lang     string `json:"lang"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		for _, date := range []string{args.AsOfDate, args.FromDate, args.ToDate} {
			if date != "" {
				if _, err := time.Parse("2006-01-02", date); err != nil {
					return toolError("invalid_arguments", "Invalid date: "+date)
				}
			}
		}
		if args.Lang == "" {
			args.Lang = cc.Lang
		}
		company, err := invoicing.LoadCompanyProfile(ctx, cc.DB)
		if err != nil {
			return domainError(err)
		}
		if args.FYYear == 0 {
			args.FYYear = tax.CurrentFinancialYear(time.Now().UTC(), company.FYStartMonth)
		}
		start, end := tax.FinancialYearBounds(args.FYYear, company.FYStartMonth)
		if args.FromDate == "" {
			args.FromDate = start.Format("2006-01-02")
		}
		if args.ToDate == "" {
			args.ToDate = end.Format("2006-01-02")
		}
		if args.FromDate > args.ToDate {
			return toolError("invalid_arguments", "from_date must not be after to_date")
		}
		if args.AsOfDate == "" && name == "report_balance_sheet" {
			args.AsOfDate = end.Format("2006-01-02")
		}
		var report any
		var csv []byte
		switch name {
		case "report_trial_balance":
			var value reports.TrialBalanceReport
			value, err = reports.BuildTrialBalance(ctx, cc.DB, args.AsOfDate)
			report = value
			if err == nil && args.Format == "csv" {
				csv, err = reports.ExportTrialBalanceCSV(value, args.Lang)
			}
		case "report_income_statement":
			var value reports.IncomeStatementReport
			value, err = reports.PMAIncomeStatement(ctx, cc.DB, args.FromDate, args.ToDate)
			report = value
			if err == nil && args.Format == "csv" {
				csv, err = reports.ExportIncomeStatementCSV(value, args.Lang)
			}
		case "report_balance_sheet":
			var value reports.BalanceSheetReport
			value, err = reports.PMABalanceSheet(ctx, cc.DB, args.AsOfDate)
			report = value
			if err == nil && args.Format == "csv" {
				csv, err = reports.ExportBalanceSheetCSV(value, args.Lang)
			}
		case "report_monthly_pl":
			var value reports.MonthlyPLReport
			value, err = reports.MonthlyPL(ctx, cc.DB, args.FYYear, company.FYStartMonth)
			report = value
			if err == nil && args.Format == "csv" {
				csv, err = reports.ExportMonthlyPLCSV(value, args.Lang)
			}
		}
		if err != nil {
			return domainError(err)
		}
		if args.Format == "csv" {
			return ToolResult{Data: map[string]any{"filename": name + ".csv", "csv_content": string(csv)}, Summary: "Generated report"}
		}
		return ToolResult{Data: map[string]any{"report": report}, Summary: fmt.Sprintf("Generated %s", name)}
	}
}
