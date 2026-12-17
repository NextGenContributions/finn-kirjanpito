package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
)

const txnID = `"txn_id":{"type":"integer","minimum":1}`
const statementRequired = `"iban","period_start","period_end","statement_opening_cents","statement_closing_cents"`
const columnNumber = `{"type":"integer","minimum":0}`
const csvFields = `"csv_content":{"type":"string","minLength":1},"content_base64":{"type":"string","minLength":1},
	"filename":{"type":"string"},"iban":{"type":"string"},"period_start":{"type":"string"},"period_end":{"type":"string"},
	"statement_opening_cents":{"type":"integer"},"statement_closing_cents":{"type":"integer"},
	"profile_name":{"type":"string"},"save_profile":{"type":"string"},
	"csv_format":{"type":"object","additionalProperties":false,"properties":{
		"delimiter":{"type":"string","enum":[",",";","\t"]},"encoding":{"type":"string","enum":["utf-8","latin-1"]},
		"decimal":{"type":"string","enum":[",",".","mixed"]},"date_format":{"type":"string","enum":["ymd","dmy","mdy","mixed"]},
		"header":{"type":"boolean"},"date":` + columnNumber + `,"amount":` + columnNumber + `,"debit":` + columnNumber + `,
		"credit":` + columnNumber + `,"counterparty":` + columnNumber + `,"message":` + columnNumber + `,
		"reference":` + columnNumber + `,"archived_reference":` + columnNumber + `}}`

func bankTools() []Tool {
	return []Tool{
		{Name: "bank_status_get", Description: "Get bank reconciliation status", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`), Handler: bankStatus},
		{Name: "bank_import_preview", Description: "Preview a bank CSV with its IBAN, inclusive ISO period and opening/closing cents. Supply exactly one of csv_content (UTF-8) or content_base64 (original bytes, including Latin-1). Auto-detect the CSV format, use a named profile for this IBAN, or supply csv_format (1-based columns; 0 unmapped). Review mapped rows, skipped lines, source balance difference, duplicate SHA-256 and overlapping import IDs. Include save_profile in the preview to save or update that name on commit. Does not write files.", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":[` + statementRequired + `],"properties":{` + csvFields + `}}`), Handler: bankPreview},
		{Name: "bank_import_commit", Description: "Commit the exact reviewed bank CSV using the same arguments and preview_digest. Retains the original file and metadata, reports skipped lines, and never imports the same SHA-256 twice. Overlaps are refused unless replace_overlaps is explicitly confirmed; only fully covered batches with no linked journal entries can be replaced. Their rows are soft-deleted and originals retained.", Mode: ModeWrite, DirtyKeys: []string{"bank", "dashboard", "yearend"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":[` + statementRequired + `,"preview_digest"],"properties":{` + csvFields + `,"preview_digest":{"type":"string","minLength":64,"maxLength":64},"replace_overlaps":{"type":"boolean"}}}`), Handler: bankCommit},
		{Name: "bank_transactions_list", Description: "List bank transactions", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"filter":{"type":"string","enum":["unmatched","matched","ignored","all"]}}}`), Handler: bankList},
		{Name: "bank_transaction_match_invoice", Description: "Match a bank transaction to an invoice", Mode: ModeWrite, DirtyKeys: []string{"bank", "sales", "purchases", "journal", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id","kind","invoice_id"],"properties":{` + txnID + `,"kind":{"type":"string","enum":["sales_invoice","purchase_invoice"]},` + invoiceIDProperty + `}}`), Handler: bankMatch},
		{Name: "bank_transaction_create_entry", Description: "Create a journal entry for a bank transaction", Mode: ModeWrite, DirtyKeys: []string{"bank", "journal", "accounts", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id"],"properties":{` + txnID + `,` + accountChoice + `,"description":{"type":"string"}}}`), Handler: bankCreateEntry},
		{Name: "bank_transaction_ignore", Description: "Ignore a bank transaction", Mode: ModeWrite, DirtyKeys: []string{"bank", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id","reason"],"properties":{` + txnID + `,"reason":{"type":"string","minLength":1}}}`), Handler: bankIgnore},
		{Name: "payment_undo", Description: "Undo a sales/purchase payment or bank entry: reverses the journal entry, reopens the invoice and returns the bank row to the unmatched queue", Mode: ModeDestructive, DirtyKeys: []string{"bank", "sales", "purchases", "journal", "accounts", "reports", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["entry_id","reason"],"properties":{` + entryID + `,"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"reason":{"type":"string","minLength":1,"maxLength":500}}}`), Handler: paymentUndo},
	}
}

func reconcileData(s bank.ReconcileStatus) map[string]any {
	data := map[string]any{"ledger_1910_cents": s.Ledger1910Cents, "statement_closing_cents": s.StatementClosingCents,
		"mismatch": s.Mismatch, "diff_cents": s.DiffCents}
	if i := s.LatestImport; i != nil {
		data["ledger_cutoff_cents"] = i.LedgerCutoffCents
		data["period_end"] = i.PeriodEnd
		data["source_difference_cents"] = i.SourceDifferenceCents
		data["explained"] = i.Explained()
	}
	return data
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
	data := reconcileData(status)
	data["recent_imports"] = imports
	profiles, err := bank.ListCSVProfiles(ctx, cc.DB)
	if err != nil {
		return domainError(err)
	}
	data["csv_profiles"] = profiles
	return ToolResult{Data: data, Summary: "Read bank reconciliation status"}
}

type bankCSVArgs struct {
	bank.StatementInput
	Content string `json:"csv_content"`
	Base64  string `json:"content_base64"`
	Digest  string `json:"preview_digest"`
	Replace bool   `json:"replace_overlaps"`
}

func (a bankCSVArgs) source() ([]byte, error) {
	if (a.Content == "") == (a.Base64 == "") {
		return nil, errors.New("provide exactly one of csv_content or content_base64")
	}
	if a.Content != "" {
		return []byte(a.Content), nil
	}
	if len(a.Base64) > base64.StdEncoding.EncodedLen(bank.MaxStatementSize) {
		return nil, bank.ErrStatementSize
	}
	return base64.StdEncoding.DecodeString(a.Base64)
}

func bankPreview(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a bankCSVArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	content, err := a.source()
	if err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	p, err := bank.PreviewStatement(ctx, cc.DB, content, a.StatementInput)
	if err != nil {
		return bankStatementError(err)
	}
	rows := make([]map[string]any, 0, len(p.Parsed.Rows))
	for _, row := range p.Parsed.Rows {
		rows = append(rows, map[string]any{"row_num": row.RowNum, "date": row.Date, "amount_cents": row.AmountCents,
			"description": row.Description, "counterparty": row.Counterparty, "message": row.Message, "reference": row.Reference,
			"archived_reference": row.ArchivedReference, "raw_date": row.RawDate, "raw_amount": row.RawAmount, "error": row.Error})
	}
	return ToolResult{Data: map[string]any{"delimiter": string(p.Parsed.Delimiter), "csv_format": p.Parsed.Format,
		"statement": p.Input, "total_rows": len(rows), "valid_rows": len(p.Parsed.ValidRows), "error_rows": p.Parsed.ErrorCount,
		"rows": rows, "skipped_rows": p.Skipped, "preview_digest": p.Digest, "sha256": p.SHA256,
		"duplicate_import_id": p.DuplicateID, "overlap_ids": p.OverlapIDs, "can_replace": p.CanReplace,
		"movement_cents": p.MovementCents, "source_difference_cents": p.SourceDifferenceCents}, Summary: "Previewed bank statement"}
}

func bankCommit(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a bankCSVArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	content, err := a.source()
	if err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	i, err := bank.CommitStatement(ctx, cc.DB, cc.FileStore, content, a.StatementInput, a.Digest, a.Replace, &cc.User.ID)
	if err != nil {
		return bankStatementError(err)
	}
	return ToolResult{Data: map[string]any{"import_id": i.ID, "imported_count": i.RowCount, "statement": i,
		"skipped_rows": i.Skipped, "mismatch": i.HasDifference(), "explained": i.Explained()}, Summary: "Imported bank statement", Link: "/bank"}
}

func bankStatementError(err error) ToolResult {
	switch {
	case errors.Is(err, bank.ErrDuplicateStatement):
		return toolError("duplicate_statement", err.Error())
	case errors.Is(err, bank.ErrStatementOverlap), errors.Is(err, bank.ErrStatementReplacement):
		return toolError("statement_overlap", err.Error())
	case errors.Is(err, bank.ErrStatementStale):
		return toolError("statement_preview_stale", err.Error())
	case errors.Is(err, bank.ErrTITOUnsupported), errors.Is(err, bank.ErrCAMTUnsupported):
		return toolError("unsupported_statement_format", err.Error())
	default:
		return domainError(err)
	}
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
		out = append(out, map[string]any{"id": t.ID, "import_id": t.ImportID, "source_line": t.SourceLine,
			"date": t.Date, "amount_cents": t.AmountCents, "description": t.Description, "reference": t.Reference,
			"counterparty": t.Counterparty, "message": t.Message, "archived_reference": t.ArchivedReference,
			"matched_type": t.MatchedType, "matched_id": t.MatchedID, "journal_entry_id": t.JournalEntryID, "suggestions": suggestions})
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
