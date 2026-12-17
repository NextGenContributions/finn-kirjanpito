package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

const accountChoice = `"account_id":{"type":"integer","minimum":1},"account_code":{"type":"string","minLength":1}`
const entryID = `"entry_id":{"type":"integer","minimum":1}`

var vatClassProperties = `"vat_class":{"type":"string","enum":` + enumJSON(ledger.VATClasses()) + `},"vat_rate_bp":{"type":"integer","enum":` + rateEnumJSON() + `},"vat_base_cents":{"type":"integer"},"vat_note":{"type":"string","maxLength":300}`

type postingVATArgs struct {
	VATClass string `json:"vat_class"`
	VATRate  int    `json:"vat_rate_bp"`
	VATBase  int64  `json:"vat_base_cents"`
	VATNote  string `json:"vat_note"`
}

func (a postingVATArgs) posting() *ledger.PostingVAT {
	if a.VATClass == "" && a.VATRate == 0 && a.VATBase == 0 && a.VATNote == "" {
		return nil
	}
	return &ledger.PostingVAT{Class: a.VATClass, RateBP: a.VATRate, BaseCents: a.VATBase, Note: a.VATNote}
}

func (r *Registry) registerJournalBank() {
	tools := []Tool{
		{Name: "journal_entries_list", Description: "List journal entries", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"period":{"type":"string"},"query":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":200},` + accountChoice + `}}`), Handler: journalList},
		{Name: "journal_entry_get", Description: "Get a journal entry", InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["entry_id"],"properties":{` + entryID + `}}`), Handler: journalGet},
		{Name: "journal_entry_create", Description: "Create a manual journal entry with support_reference identifying the retained voucher", Mode: ModeWrite, DirtyKeys: []string{"journal", "accounts", "reports", "dashboard", "vat"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["date","description","support_reference","lines"],"properties":{"support_reference":{"type":"string","minLength":1,"maxLength":500},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"description":{"type":"string","minLength":1,"maxLength":300},"memo":{"type":"string","maxLength":1000},"lines":{"type":"array","minItems":2,"maxItems":100,"items":{"type":"object","additionalProperties":false,"required":["debit_cents","credit_cents"],"properties":{` + accountChoice + `,"debit_cents":{"type":"integer","minimum":0},"credit_cents":{"type":"integer","minimum":0},"description":{"type":"string","maxLength":300},` + vatClassProperties + `}}}}}`), Handler: journalCreate},
		{Name: "journal_entry_reverse", Description: "Reverse a manual journal entry once; entries from invoices, payments, bank rows, depreciation or closings must use their own workflow", Mode: ModeDestructive, DirtyKeys: []string{"journal", "accounts", "reports", "dashboard", "vat"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["entry_id","reverse_date"],"properties":{` + entryID + `,"reverse_date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"reason":{"type":"string","maxLength":500}}}`), Handler: journalReverse},
		{Name: "journal_vat_classify", Description: "Classify an unclassified manual posting on a VAT account (1918/2960) so the VAT return can use it, or note it as a VAT settlement", Mode: ModeWrite, DirtyKeys: []string{"journal", "vat"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["posting_id","vat_class"],"properties":{"posting_id":{"type":"integer","minimum":1},` + vatClassProperties + `}}`), Handler: journalVATClassify},
		{Name: "journal_entry_attach_voucher", Description: "Attach a journal voucher. Supply shared_document_reason only if a previously used original genuinely supports another entry.", Mode: ModeWrite, DirtyKeys: []string{"journal"}, InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["entry_id"],"properties":{` + entryID + `,"attachment_id":{"type":"string","minLength":1},"filename":{"type":"string","minLength":1},"content_base64":{"type":"string","minLength":1},"shared_document_reason":{"type":"string","minLength":1}}}`), Handler: journalAttach},
	}
	tools = append(tools, bankTools()...)
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

func resolveAccount(ctx context.Context, cc CallContext, id *int64, code string, required bool) (int64, error) {
	if id != nil && code != "" || required && id == nil && code == "" {
		return 0, fmt.Errorf("provide exactly one account_id or account_code")
	}
	if id != nil {
		return *id, nil
	}
	if code == "" {
		return 0, nil
	}
	account, err := ledger.GetAccountByCode(ctx, cc.DB, code)
	if err != nil {
		return 0, err
	}
	return account.ID, nil
}

func journalList(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Period      string `json:"period"`
		AccountID   *int64 `json:"account_id"`
		AccountCode string `json:"account_code"`
		Query       string `json:"query"`
		Limit       int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if a.AccountID != nil && a.AccountCode != "" {
		return toolError("invalid_arguments", "Provide at most one account_id or account_code")
	}
	id, err := resolveAccount(ctx, cc, a.AccountID, a.AccountCode, false)
	if err != nil {
		return domainError(err)
	}
	entries, err := ledger.ListEntries(ctx, cc.DB, ledger.EntryFilter{Period: a.Period, AccountID: id, Query: a.Query, Limit: a.Limit})
	if err != nil {
		return domainError(err)
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{"id": e.ID, "number": e.Number, "date": e.Date, "period": e.Period, "description": e.Description, "source_type": e.SourceType, "total_cents": e.TotalCents, "line_count": e.LineCount, "has_voucher": e.HasVoucher, "reversed_by": e.ReversedBy, "reverses": e.Reverses})
	}
	return ToolResult{Data: map[string]any{"entries": out}, Summary: "Listed journal entries"}
}

func journalGet(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID int64 `json:"entry_id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	d, err := ledger.GetEntry(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	vouchers, err := files.ListVouchersByEntry(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	vs := make([]map[string]any, 0, len(vouchers))
	for _, v := range vouchers {
		vs = append(vs, voucherData(v))
	}
	postings := make([]map[string]any, 0, len(d.Postings))
	for _, p := range d.Postings {
		postings = append(postings, map[string]any{"id": p.ID, "entry_id": p.EntryID, "account_id": p.AccountID, "account_code": p.AccountCode, "account_name_fi": p.AccountFI, "account_name_en": p.AccountEN, "account_type": p.AccountType, "debit_cents": p.DebitCents, "credit_cents": p.CreditCents, "description": p.Description})
	}
	vatPostings, err := ledger.ListEntryVATPostings(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	events, err := ledger.ListTaxEventsByEntry(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	e := d.Entry
	entry := map[string]any{"id": e.ID, "number": e.Number, "date": e.Date, "period": e.Period, "description": e.Description, "memo": e.Memo, "source_type": e.SourceType, "source_id": e.SourceID, "created_by": e.CreatedBy, "created_at": e.CreatedAt, "reversed_by": e.ReversedBy, "reverses": e.Reverses, "locked": e.Locked, "period_locked": d.PeriodLocked, "lock_reasons": d.Locks, "owner_source": d.OwnerSource, "correction_workflow": d.Workflow, "reversible": d.Reversible, "total_cents": d.TotalCents}
	entry["support_reference"] = e.SupportReference
	link := fmt.Sprintf("/journal/%d", a.ID)
	return ToolResult{Data: map[string]any{"entry": entry, "postings": postings, "vat_postings": vatPostings, "tax_events": taxEventsData(events), "vouchers": vs, "explanation_en": ledger.ExplainEntry(e, d.Postings, "en"), "explanation_fi": ledger.ExplainEntry(e, d.Postings, "fi")}, Summary: "Read journal entry", Link: link}
}

func journalCreate(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		SupportReference string `json:"support_reference"`
		Date             string `json:"date"`
		Description      string `json:"description"`
		Memo             string `json:"memo"`
		Lines            []struct {
			AccountID   *int64 `json:"account_id"`
			AccountCode string `json:"account_code"`
			Debit       int64  `json:"debit_cents"`
			Credit      int64  `json:"credit_cents"`
			Description string `json:"description"`
			postingVATArgs
		} `json:"lines"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	in := ledger.EntryInput{Date: a.Date, Description: a.Description, Memo: a.Memo, SupportReference: a.SupportReference, CreatedBy: &cc.User.ID}
	for _, line := range a.Lines {
		if (line.AccountID == nil) == (line.AccountCode == "") {
			return toolError("invalid_arguments", "Each line must specify exactly one account_id or account_code")
		}
		id, err := resolveAccount(ctx, cc, line.AccountID, line.AccountCode, true)
		if err != nil {
			return domainError(err)
		}
		in.Lines = append(in.Lines, ledger.PostingInput{AccountID: id, DebitCents: line.Debit, CreditCents: line.Credit, Description: line.Description, VAT: line.posting()})
	}
	tx, err := cc.DB.BeginTx(ctx, nil)
	if err != nil {
		return domainError(err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := tax.PostManualEntry(ctx, tx, in)
	if err != nil {
		return domainError(err)
	}
	if auditErr := ledger.WriteAudit(ctx, tx, &cc.User.ID, "journal_entry_created", "journal_entries", &id, a.Description); auditErr != nil {
		return domainError(auditErr)
	}
	d, err := ledger.GetEntry(ctx, tx, id)
	if err != nil {
		return domainError(err)
	}
	vatPostings, err := ledger.ListEntryVATPostings(ctx, tx, id)
	if err != nil {
		return domainError(err)
	}
	if err := tx.Commit(); err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/journal/%d", id)
	data := map[string]any{"id": id, "number": d.Number, "link": link, "vat_postings": vatPostings}
	return ToolResult{Data: data, Summary: "Created journal entry", Link: link}
}

func journalVATClassify(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		PostingID int64 `json:"posting_id"`
		postingVATArgs
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	v := a.posting()
	if v == nil {
		return toolError("invalid_arguments", "vat_class is required")
	}
	tx, err := cc.DB.BeginTx(ctx, nil)
	if err != nil {
		return domainError(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := tax.ClassifyVATPosting(ctx, tx, a.PostingID, *v, &cc.User.ID); err != nil {
		return domainError(err)
	}
	var entry int64
	if err := tx.QueryRowContext(ctx, `SELECT entry_id FROM postings WHERE id = ?`, a.PostingID).Scan(&entry); err != nil {
		return domainError(err)
	}
	if err := tx.Commit(); err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/journal/%d", entry)
	return ToolResult{Data: map[string]any{"posting_id": a.PostingID, "entry_id": entry, "vat_class": a.VATClass, "link": link}, Summary: "Classified VAT posting", Link: link}
}

func journalReverse(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID     int64  `json:"entry_id"`
		Date   string `json:"reverse_date"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	tx, err := cc.DB.BeginTx(ctx, nil)
	if err != nil {
		return domainError(err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := tax.ReverseEntry(ctx, tx, a.ID, a.Date, &cc.User.ID, a.Reason)
	if err != nil {
		return domainError(err)
	}
	if err := ledger.WriteAudit(ctx, tx, &cc.User.ID, "journal_entry_reversed", "journal_entries", &a.ID, a.Reason); err != nil {
		return domainError(err)
	}
	if err := tx.Commit(); err != nil {
		return domainError(err)
	}
	link := fmt.Sprintf("/journal/%d", id)
	return ToolResult{Data: map[string]any{"original_entry_id": a.ID, "reversal_entry_id": id, "link": link}, Summary: "Reversed journal entry", Link: link}
}

func journalAttach(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		ID                   int64  `json:"entry_id"`
		AttachmentID         string `json:"attachment_id"`
		Filename             string `json:"filename"`
		Content              string `json:"content_base64"`
		SharedDocumentReason string `json:"shared_document_reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	if (a.AttachmentID != "") == (a.Content != "") || a.AttachmentID != "" && a.Filename != "" || a.Content != "" && a.Filename == "" {
		return toolError("invalid_arguments", "Provide either attachment_id or filename and content_base64")
	}
	d, err := ledger.GetEntry(ctx, cc.DB, a.ID)
	if err != nil {
		return domainError(err)
	}
	if cc.FileStore == nil {
		return toolError("configuration_error", "File store is not configured")
	}
	var reader io.Reader
	if a.AttachmentID != "" {
		var path string
		if queryErr := cc.DB.QueryRowContext(ctx, `SELECT filename, path FROM agent_attachments WHERE id = ? AND user_id = ?`, a.AttachmentID, cc.User.ID).Scan(&a.Filename, &path); queryErr != nil {
			return domainError(queryErr)
		}
		root, openErr := os.OpenRoot(filepath.Join(cc.DataDir, "agent_files", strconv.FormatInt(cc.User.ID, 10)))
		if openErr != nil {
			return domainError(openErr)
		}
		defer root.Close()
		path = filepath.Clean(filepath.FromSlash(path))
		prefix := strconv.FormatInt(cc.User.ID, 10) + string(filepath.Separator)
		if !strings.HasPrefix(path, prefix) {
			return toolError("invalid_attachment", "Invalid attachment path")
		}
		file, openErr := root.Open(strings.TrimPrefix(path, prefix))
		if openErr != nil {
			return domainError(openErr)
		}
		defer file.Close()
		reader = file
	} else {
		if len(a.Content) > base64.StdEncoding.EncodedLen(int(files.MaxFileSize)) {
			return domainError(files.ErrFileTooLarge)
		}
		decoded, decodeErr := base64.StdEncoding.Strict().DecodeString(a.Content)
		if decodeErr != nil {
			return toolError("invalid_arguments", "Invalid base64 content")
		}
		reader = bytes.NewReader(decoded)
	}
	date, err := time.Parse("2006-01-02", d.Date)
	if err != nil {
		return domainError(err)
	}
	upload := files.Upload{Reader: reader, Filename: a.Filename, SharedDocumentReason: a.SharedDocumentReason}
	v, err := files.SaveVoucherUpload(ctx, cc.DB, cc.FileStore, &a.ID, &cc.User.ID, upload, date.Year())
	if err != nil {
		return domainError(err)
	}
	if err := ledger.WriteAudit(ctx, cc.DB, &cc.User.ID, "journal_voucher_attached", "journal_entries", &a.ID, v.Filename); err != nil {
		return toolError("audit_failed", fmt.Sprintf("Voucher %d was saved, but its audit failed: %v", v.ID, err))
	}
	link := fmt.Sprintf("/journal/%d", a.ID)
	data := voucherData(v)
	data["link"] = link
	return ToolResult{Data: data, Summary: "Attached journal voucher", Link: link}
}
