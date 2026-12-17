package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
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
		{Name: "bank_transaction_match_invoice", Description: "Match or allocate a bank transaction to invoices. Exact match: kind and invoice_id when the unapplied bank amount equals the invoice's outstanding amount. Partial or grouped allocation: allocations (positive amount_cents per open invoice of the row's direction: incoming rows settle sales invoices, outgoing rows purchases) and optional residuals classifying the difference: positive amount_cents settles invoices without cash (bank_fee withheld, write_off with reason, discount), negative classifies cash beyond the invoices (interest, rounding, fx, bank_fee paid on top); each to an income or expense account. The cash used is invoices minus residuals and must not exceed the unapplied bank amount; any remainder stays open on the row. Over-allocation and zero/negative invoice amounts are refused. preview=true returns the exact journal lines and resulting balances without writing. link_entry_id links a payment already booked by hand (see bank_transaction_allocations_get preposted) so the bank leg is not posted twice. Undo with payment_undo.", Mode: ModeWrite, DirtyKeys: []string{"bank", "sales", "purchases", "journal", "accounts", "reports", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id"],"properties":{` + txnID + `,"kind":{"type":"string","enum":["sales_invoice","purchase_invoice"]},` + invoiceIDProperty + `,
			"allocations":{"type":"array","minItems":1,"maxItems":50,"items":{"type":"object","additionalProperties":false,"required":["invoice_id","amount_cents"],"properties":{` + invoiceIDProperty + `,"amount_cents":{"type":"integer","minimum":1}}}},
			"residuals":{"type":"array","maxItems":5,"items":{"type":"object","additionalProperties":false,"required":["kind","amount_cents"],"properties":{"kind":{"type":"string","enum":["bank_fee","interest","rounding","fx","write_off","other"]},"amount_cents":{"type":"integer"},` + accountChoice + `,"reason":{"type":"string","maxLength":500}}}},
			"memo":{"type":"string","maxLength":500},"preview":{"type":"boolean"},"link_entry_id":{"type":"integer","minimum":1}}}`), Handler: bankMatch},
		{Name: "bank_transaction_allocations_get", Description: "Get a bank transaction with its allocated and unapplied amounts, allocation history (including undone ones with reasons), open invoices of its direction with outstanding amounts, ranked suggestions (a verified reference first; equal amounts stay ambiguous) and preposted payments that can be linked", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id"],"properties":{` + txnID + `}}`), Handler: bankAllocationsGet},
		{Name: "open_items_get", Description: "List receivables and payables outstanding at a date (as_of, default today) from dated invoices, credits, payments and undos, and reconcile their totals with control accounts 1700 and 2800", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"as_of":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"}}}`), Handler: openItemsGet},
		{Name: "bank_transaction_create_entry", Description: "Create a journal entry for a bank transaction. On a partly allocated row it posts only the unapplied remainder to the account, as an undoable allocation residual.", Mode: ModeWrite, DirtyKeys: []string{"bank", "journal", "accounts", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id"],"properties":{` + txnID + `,` + accountChoice + `,"description":{"type":"string"}}}`), Handler: bankCreateEntry},
		{Name: "bank_transaction_ignore", Description: "Ignore a bank transaction", Mode: ModeWrite, DirtyKeys: []string{"bank", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["txn_id","reason"],"properties":{` + txnID + `,"reason":{"type":"string","minLength":1}}}`), Handler: bankIgnore},
		{Name: "payment_undo", Description: "Undo a sales/purchase payment, payment allocation or bank entry with a reason: reverses the journal entry (dated date, default the payment date), reopens the invoices with their outstanding restored and returns the amount to the bank row's unapplied queue. History is kept. Give entry_id or allocation_id.", Mode: ModeDestructive, DirtyKeys: []string{"bank", "sales", "purchases", "journal", "accounts", "reports", "dashboard"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["reason"],"properties":{` + entryID + `,"allocation_id":{"type":"integer","minimum":1},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"reason":{"type":"string","minLength":1,"maxLength":500}}}`), Handler: paymentUndo},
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
		out = append(out, txnData(t.BankTransaction, t.Suggestions))
	}
	return ToolResult{Data: map[string]any{"transactions": out}, Summary: "Listed bank transactions"}
}

func txnData(t bank.BankTransaction, sugs []bank.MatchSuggestion) map[string]any {
	suggestions := make([]map[string]any, 0, len(sugs))
	for _, s := range sugs {
		suggestions = append(suggestions, map[string]any{"kind": s.Kind, "id": s.ID, "label": s.Label, "date": s.Date, "amount_cents": s.AmountCents, "score": s.Score, "partial": s.Partial})
	}
	return map[string]any{"id": t.ID, "import_id": t.ImportID, "source_line": t.SourceLine,
		"date": t.Date, "amount_cents": t.AmountCents, "description": t.Description, "reference": t.Reference,
		"counterparty": t.Counterparty, "message": t.Message, "archived_reference": t.ArchivedReference,
		"matched_type": t.MatchedType, "matched_id": t.MatchedID, "journal_entry_id": t.JournalEntryID,
		"allocated_cents": t.AllocatedCents, "unapplied_cents": t.RemainingCents(), "partially_allocated": t.PartiallyAllocated(),
		"suggestions": suggestions}
}

func bankAllocationsGet(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID int64 `json:"txn_id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	v, err := bank.GetTxnAllocations(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/bank/%d", a.ID)
	return ToolResult{Data: map[string]any{"transaction": txnData(v.Txn, v.Suggestions), "direction": v.Txn.Direction(),
		"allocations": v.Allocations, "open_invoices": v.OpenInvoices, "preposted": v.Preposted, "link": link},
		Summary: "Read bank transaction allocations", Link: link}
}

func openItemsGet(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		AsOf string `json:"as_of"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if a.AsOf == "" {
		a.AsOf = time.Now().UTC().Format(time.DateOnly)
	}
	o, err := reports.OpenItemsAsOf(ctx, cc.DB, a.AsOf)
	if err != nil {
		return domainError(err)
	}
	return ToolResult{Data: map[string]any{"open_items": o, "reconciled": o.Reconciled()}, Summary: "Read open items"}
}

type allocationArgs struct {
	ID          int64                         `json:"txn_id"`
	Kind        string                        `json:"kind"`
	InvoiceID   int64                         `json:"invoice_id"`
	Allocations []invoicing.AllocationInvoice `json:"allocations"`
	Residuals   []struct {
		Kind        string `json:"kind"`
		AmountCents int64  `json:"amount_cents"`
		AccountID   *int64 `json:"account_id"`
		AccountCode string `json:"account_code"`
		Reason      string `json:"reason"`
	} `json:"residuals"`
	Memo    string `json:"memo"`
	Preview bool   `json:"preview"`
	LinkID  int64  `json:"link_entry_id"`
}

func allocationData(a invoicing.Allocation) map[string]any {
	return map[string]any{"allocation": a, "journal_entry_id": a.JournalEntryID, "link": fmt.Sprintf("/journal/%d", a.JournalEntryID)}
}

func bankAllocate(ctx context.Context, cc CallContext, a allocationArgs) ToolResult {
	req := bank.AllocationRequest{Invoices: a.Allocations, Memo: a.Memo}
	for _, r := range a.Residuals {
		accountID, err := resolveAccount(ctx, cc, r.AccountID, r.AccountCode, true)
		if err != nil {
			return toolError("invalid_arguments", err.Error())
		}
		req.Residuals = append(req.Residuals, invoicing.AllocationResidual{Kind: r.Kind, AmountCents: r.AmountCents, AccountID: accountID, Reason: r.Reason})
	}
	if a.Preview {
		p, err := bank.PreviewAllocation(ctx, cc.DB, a.ID, req, &cc.User.ID)
		if err != nil {
			return domainError(err)
		}
		postings := make([]map[string]any, 0, len(p.Postings))
		for _, l := range p.Postings {
			postings = append(postings, map[string]any{"account_code": l.AccountCode, "account_name": l.AccountName(cc.Lang),
				"debit_cents": l.DebitCents, "credit_cents": l.CreditCents, "description": l.Description})
		}
		return ToolResult{Data: map[string]any{"preview": true, "txn_id": a.ID, "bank_amount_cents": p.BankAmountCents,
			"unapplied_after_cents": p.RemainingCents, "postings": postings, "invoices_after": p.Invoices}, Summary: "Previewed bank allocation"}
	}
	alloc, err := bank.AllocateTxn(ctx, cc.DB, a.ID, req, &cc.User.ID)
	if err != nil {
		return domainError(err)
	}
	data := allocationData(alloc)
	data["txn_id"] = a.ID
	return ToolResult{Data: data, Summary: "Allocated bank transaction", Link: fmt.Sprintf("/bank/%d", a.ID)}
}

func bankMatch(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a allocationArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	exact := a.Kind != "" || a.InvoiceID != 0
	allocate := len(a.Allocations) > 0 || len(a.Residuals) > 0
	switch {
	case a.LinkID != 0:
		if exact || allocate || a.Preview {
			return toolError("invalid_arguments", "link_entry_id cannot be combined with other match arguments")
		}
		if err := bank.LinkPrepostedPayment(ctx, cc.DB, a.ID, a.LinkID, &cc.User.ID); err != nil {
			return domainError(err)
		}
		link := fmt.Sprintf("/bank/%d", a.ID)
		return ToolResult{Data: map[string]any{"txn_id": a.ID, "journal_entry_id": a.LinkID, "linked": true, "link": link}, Summary: "Linked preposted payment", Link: link}
	case exact && allocate:
		return toolError("invalid_arguments", "Use kind and invoice_id for an exact match, or allocations/residuals for a partial or grouped allocation, not both")
	case allocate:
		return bankAllocate(ctx, cc, a)
	case a.Kind == "" || a.InvoiceID == 0 || a.Preview:
		return toolError("invalid_arguments", "Provide kind and invoice_id, allocations, or link_entry_id")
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
		ID           int64  `json:"entry_id"`
		AllocationID int64  `json:"allocation_id"`
		Date         string `json:"date"`
		Reason       string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if (a.ID == 0) == (a.AllocationID == 0) {
		return toolError("invalid_arguments", "Provide exactly one entry_id or allocation_id")
	}
	if a.AllocationID != 0 {
		alloc, err := bank.UndoAllocation(ctx, cc.DB, a.AllocationID, a.Date, &cc.User.ID, a.Reason)
		if err != nil {
			return domainError(err)
		}
		link := fmt.Sprintf("/journal/%d", *alloc.ReversalEntryID)
		return ToolResult{Data: map[string]any{"allocation_id": alloc.ID, "entry_id": alloc.JournalEntryID, "reversal_entry_id": *alloc.ReversalEntryID,
			"allocation": alloc, "link": link}, Summary: "Undid payment allocation", Link: link}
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
