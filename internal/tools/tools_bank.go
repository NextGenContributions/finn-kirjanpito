package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
)

const txnID = `"txn_id":{"type":"integer","minimum":1}`
const csvFields = `"csv_content":{"type":"string","minLength":1},"filename":{"type":"string"}`

func bankTools() []Tool {
	return []Tool{
		{Name: "bank_status_get", Description: "Get bank reconciliation status", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`), Handler: bankStatus},
		{Name: "bank_import_preview", Description: "Preview a bank CSV import", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["csv_content"],"properties":{` + csvFields + `}}`), Handler: bankPreview},
		{Name: "bank_import_commit", Description: "Import a bank CSV", Mode: ModeWrite, DirtyKeys: []string{"bank", "dashboard", "yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["csv_content"],"properties":{` + csvFields + `,"statement_closing_cents":{"type":"integer"},"skip_duplicates":{"type":"boolean"}}}`), Handler: bankCommit},
		{Name: "bank_transactions_list", Description: "List bank transactions", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"filter":{"type":"string","enum":["unmatched","matched","ignored","all"]}}}`), Handler: bankList},
		{Name: "bank_transaction_match_invoice", Description: "Match a bank transaction to an invoice", Mode: ModeWrite, DirtyKeys: []string{"bank", "sales", "purchases", "journal", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id","kind","invoice_id"],"properties":{` + txnID + `,"kind":{"type":"string","enum":["sales_invoice","purchase_invoice"]},` + invoiceIDProperty + `}}`), Handler: bankMatch},
		{Name: "bank_transaction_create_entry", Description: "Create a journal entry for a bank transaction", Mode: ModeWrite, DirtyKeys: []string{"bank", "journal", "accounts", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id"],"properties":{` + txnID + `,` + accountChoice + `,"description":{"type":"string"}}}`), Handler: bankCreateEntry},
		{Name: "bank_transaction_ignore", Description: "Ignore a bank transaction", Mode: ModeWrite, DirtyKeys: []string{"bank", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id","reason"],"properties":{` + txnID + `,"reason":{"type":"string","minLength":1}}}`), Handler: bankIgnore},
		{Name: "payment_undo", Description: "Undo a sales/purchase payment or bank entry: reverses the journal entry, reopens the invoice and returns the bank row to the unmatched queue", Mode: ModeDestructive, DirtyKeys: []string{"bank", "sales", "purchases", "journal", "accounts", "reports", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["entry_id","reason"],"properties":{` + entryID + `,"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"reason":{"type":"string","minLength":1,"maxLength":500}}}`), Handler: paymentUndo},
	}
}

func importData(i bank.BankImport) map[string]any {
	return map[string]any{"id": i.ID, "filename": i.Filename, "row_count": i.RowCount, "statement_closing_cents": i.StatementClosingCents, "imported_by": i.ImportedBy, "imported_at": i.ImportedAt}
}

func reconcileData(s bank.ReconcileStatus) map[string]any {
	return map[string]any{"ledger_1910_cents": s.Ledger1910Cents, "statement_closing_cents": s.StatementClosingCents, "mismatch": s.Mismatch, "diff_cents": s.DiffCents}
}

func bankStatus(ctx context.Context, cc CallContext, _ json.RawMessage) ToolResult {
	status, err := bank.GetReconcileStatus(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	imports, err := bank.ListImports(ctx, cc.DB, 20)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(imports))
	for _, i := range imports {
		out = append(out, importData(i))
	}
	data := reconcileData(status)
	data["recent_imports"] = out
	return ToolResult{Data: data, Summary: "Read bank reconciliation status"}
}

type bankCSVArgs struct {
	Content        string `json:"csv_content"`
	Filename       string `json:"filename"`
	Closing        *int64 `json:"statement_closing_cents"`
	SkipDuplicates bool   `json:"skip_duplicates"`
}

func parseBankRows(ctx context.Context, cc CallContext, content string) (bank.ParseResult, error) {
	parsed, err := bank.ParseCSV([]byte(content))
	if err != nil {
		return parsed, err
	}
	parsed.Rows, err = bank.MarkDuplicateWarnings(ctx, cc.DB, parsed.Rows)
	return parsed, err
}

func bankPreview(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a bankCSVArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	parsed, err := parseBankRows(ctx, cc, a.Content)
	if err != nil {
		return domainError(err)
	}
	rows := make([]map[string]any, 0, len(parsed.Rows))
	duplicates := 0
	for _, row := range parsed.Rows {
		if row.IsDuplicate {
			duplicates++
		}
		rows = append(rows, map[string]any{"row_num": row.RowNum, "date": row.Date, "amount_cents": row.AmountCents, "description": row.Description, "reference": row.Reference, "raw_date": row.RawDate, "raw_amount": row.RawAmount, "raw_description": row.RawDescription, "raw_reference": row.RawReference, "error": row.Error, "is_duplicate": row.IsDuplicate})
	}
	return ToolResult{Data: map[string]any{"delimiter": string(parsed.Delimiter), "total_rows": len(rows), "valid_rows": len(parsed.ValidRows), "error_rows": parsed.ErrorCount, "duplicate_warnings": duplicates, "rows": rows}, Summary: "Previewed bank CSV"}
}

func bankCommit(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a bankCSVArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	parsed, err := parseBankRows(ctx, cc, a.Content)
	if err != nil {
		return domainError(err)
	}
	rows := make([]bank.ParsedRow, 0, len(parsed.Rows))
	skipped := 0
	for _, row := range parsed.Rows {
		if row.Error == "" && row.IsDuplicate && a.SkipDuplicates {
			skipped++
			continue
		}
		rows = append(rows, row)
	}
	id, count, err := bank.ImportRows(ctx, cc.DB, a.Filename, rows, a.Closing, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	status, err := bank.GetReconcileStatus(ctx, cc.DB)
	if err != nil {
		return toolError("reconcile_status_failed", fmt.Sprintf("Import %d was saved, but reconciliation status failed: %v", id, err))
	}
	return ToolResult{Data: map[string]any{"import_id": id, "imported_count": count, "skipped_duplicates": skipped, "reconcile_status": reconcileData(status)}, Summary: "Imported bank CSV", Link: "/bank"}
}

func bankList(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Filter string `json:"filter"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if a.Filter == "matched" {
		a.Filter = "matched_only"
	}
	txns, err := bank.ListTransactions(ctx, cc.DB, a.Filter)
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(txns))
	for _, t := range txns {
		suggestions := make([]map[string]any, 0, len(t.Suggestions))
		for _, s := range t.Suggestions {
			suggestions = append(suggestions, map[string]any{"kind": s.Kind, "id": s.ID, "label": s.Label, "date": s.Date, "amount_cents": s.AmountCents, "score": s.Score})
		}
		out = append(out, map[string]any{"id": t.ID, "date": t.Date, "amount_cents": t.AmountCents, "description": t.Description, "reference": t.Reference, "matched_type": t.MatchedType, "matched_id": t.MatchedID, "journal_entry_id": t.JournalEntryID, "suggestions": suggestions})
	}
	return ToolResult{Data: map[string]any{"transactions": out}, Summary: "Listed bank transactions"}
}

func bankMatch(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID        int64  `json:"txn_id"`
		Kind      string `json:"kind"`
		InvoiceID int64  `json:"invoice_id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	id, err := bank.MatchToInvoice(ctx, cc.DB, a.ID, a.Kind, a.InvoiceID, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/journal/%d", id)
	return ToolResult{Data: map[string]any{"txn_id": a.ID, "journal_entry_id": id, "link": link}, Summary: "Matched bank transaction", Link: link}
}

func bankCreateEntry(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID          int64  `json:"txn_id"`
		AccountID   *int64 `json:"account_id"`
		AccountCode string `json:"account_code"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if (a.AccountID == nil) == (a.AccountCode == "") {
		return toolError("invalid_arguments", "Provide exactly one account_id or account_code")
	}
	accountID, err := resolveAccount(ctx, cc, a.AccountID, a.AccountCode, true)
	if err != nil {
		return domainError(err)
	}
	id, err := bank.CreateEntryForTxn(ctx, cc.DB, a.ID, accountID, a.Description, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/journal/%d", id)
	return ToolResult{Data: map[string]any{"txn_id": a.ID, "journal_entry_id": id, "link": link}, Summary: "Created bank transaction entry", Link: link}
}

func bankIgnore(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID     int64  `json:"txn_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if err := bank.IgnoreTxn(ctx, cc.DB, a.ID, a.Reason, &cc.User.ID); err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"txn_id": a.ID, "status": "ignored"}, Summary: "Ignored bank transaction"}
}

func paymentUndo(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID     int64  `json:"entry_id"`
		Date   string `json:"date"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	date := a.Date
	if date == "" {
		if err := cc.DB.QueryRowContext(ctx, `SELECT date FROM journal_entries WHERE id = ?`, a.ID).Scan(&date); err != nil {
			return domainError(err)
		}
	}
	revID, err := bank.UndoPayment(ctx, cc.DB, a.ID, date, &cc.User.ID, a.Reason)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/journal/%d", revID)
	return ToolResult{Data: map[string]any{"entry_id": a.ID, "reversal_entry_id": revID, "date": date, "link": link}, Summary: "Undid payment", Link: link}
}
