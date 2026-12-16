package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

var (
	vatFilingDirtyKeys     = []string{"vat", "deadlines", "dashboard"}
	vatSettlementDirtyKeys = []string{"vat", "journal", "bank", "reports", "dashboard"}
	vatPeriodProp          = `"period":{"type":"string","minLength":4,"maxLength":7}`
	vatSubmitSchema        = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period","revision","action","date"],"properties":{` + vatPeriodProp +
		`,"action":{"type":"string","enum":["submit","accept"]},"revision":{"type":"integer","minimum":1},"channel":{"type":"string","enum":["omavero","file_upload","paper"]},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"submitted_time":{"type":"string","pattern":"^\\d{2}:\\d{2}$"},"vero_reference":{"type":"string","maxLength":200},"attachment_id":{"type":"string"},"filename":{"type":"string"},"content_base64":{"type":"string"},"note":{"type":"string","maxLength":1000}}}`)
	vatCorrectSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period","action","reason"],"properties":{` + vatPeriodProp +
		`,"action":{"type":"string","enum":["reopen","confirm"]},"reason":{"type":"string","minLength":1,"maxLength":1000},"input_digest":{"type":"string","minLength":64,"maxLength":64}}}`)
	vatSettlementSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["period","action"],"properties":{` + vatPeriodProp +
		`,"action":{"type":"string","enum":["record","reverse"]},"revision":{"type":"integer","minimum":1},"kind":{"type":"string","enum":["payment","refund"]},"date":{"type":"string","pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"amount_cents":{"type":"integer","minimum":1},"bank_reference":{"type":"string","maxLength":200},"account_code":{"type":"string"},"bank_transaction_id":{"type":"integer","minimum":1},"note":{"type":"string","maxLength":1000},"settlement_id":{"type":"integer","minimum":1},"reason":{"type":"string","maxLength":1000}}}`)
)

func (r *Registry) registerVATFiling() {
	for _, t := range []Tool{
		{Name: "vat_return_submit", Description: "Record evidence for filing.active_revision (1 = R0). Action submit: channel omavero/file_upload/paper, date, optional submitted_time (HH:MM Finnish time). Action accept: record Vero's later acceptance date separately. Each step needs Vero's reference or a receipt file and is immutable and audited. Nothing is sent to Vero: submit outside the app first.", Mode: ModeDestructive, DirtyKeys: vatFilingDirtyKeys, InputSchema: vatSubmitSchema, Handler: vatReturnSubmit},
		{Name: "vat_return_correct", Description: "Normally post reversals or credits in an open period. To replace a confirmed VAT return, action reopen (admin, reason) releases its VAT locks. After explicit correcting postings, action confirm (reason, input_digest from vat_return_get) stores the full replacement R1, R2... and delta, posts only the VAT transfer difference to 2960 and locks the period again. Earlier revisions stay immutable.", Mode: ModeDestructive, DirtyKeys: vatConfirmDirtyKeys, InputSchema: vatCorrectSchema, Handler: vatReturnCorrect},
		{Name: "vat_settlement", Description: "Record a VAT payment or refund (action record: revision from filing.active_revision, date, amount_cents, bank_reference, account_code default 1910, optional bank_transaction_id to match an imported unmatched bank row). Posts debit 2960 / credit bank for a payment and the opposite for a refund; partial amounts up to the outstanding balance; locked months refuse it. action reverse (settlement_id, reason) reverses one.", Mode: ModeDestructive, DirtyKeys: vatSettlementDirtyKeys, InputSchema: vatSettlementSchema, Handler: vatSettlement},
	} {
		if err := r.Register(t); err != nil {
			panic(err)
		}
	}
}

// toolUpload opens a chat attachment of the caller or decodes inline base64
// content. close releases the file; a non-nil result is the tool error.
func toolUpload(ctx context.Context, cc CallContext, attachmentID, filename, content string) (*files.Upload, func(), *ToolResult) {
	noop := func() {}
	fail := func(res ToolResult) (*files.Upload, func(), *ToolResult) { return nil, noop, &res }
	if (attachmentID != "") == (content != "") || attachmentID != "" && filename != "" || content != "" && filename == "" {
		return fail(toolError("invalid_arguments", "Provide either attachment_id or filename and content_base64"))
	}
	if cc.FileStore == nil {
		return fail(toolError("configuration_error", "File store is not configured"))
	}
	if content != "" {
		if len(content) > base64.StdEncoding.EncodedLen(int(files.MaxFileSize)) {
			return fail(domainError(files.ErrFileTooLarge))
		}
		decoded, err := base64.StdEncoding.Strict().DecodeString(content)
		if err != nil {
			return fail(toolError("invalid_arguments", "Invalid base64 content"))
		}
		return &files.Upload{Reader: bytes.NewReader(decoded), Filename: filename}, noop, nil
	}
	var path, expectedHash string
	if err := cc.DB.QueryRowContext(ctx, `SELECT filename, path, sha256 FROM agent_attachments WHERE id = ? AND user_id = ?`,
		attachmentID, cc.User.ID).Scan(&filename, &path, &expectedHash); err != nil {
		return fail(domainError(err))
	}
	if expectedHash == "" {
		return fail(domainError(files.ErrIntegrity))
	}
	root, err := os.OpenRoot(filepath.Join(cc.DataDir, "agent_files", strconv.FormatInt(cc.User.ID, 10)))
	if err != nil {
		return fail(domainError(err))
	}
	path = filepath.Clean(filepath.FromSlash(path))
	prefix := strconv.FormatInt(cc.User.ID, 10) + string(filepath.Separator)
	if !strings.HasPrefix(path, prefix) {
		_ = root.Close()
		return fail(toolError("invalid_attachment", "Invalid attachment path"))
	}
	file, err := root.Open(strings.TrimPrefix(path, prefix))
	if err != nil {
		_ = root.Close()
		return fail(domainError(err))
	}
	return &files.Upload{Reader: file, Filename: filename, ExpectedSHA256: expectedHash}, func() {
		_ = file.Close()
		_ = root.Close()
	}, nil
}

func filingResult(ctx context.Context, cc CallContext, code, summary string, extra map[string]any) ToolResult {
	f, err := vat.LoadFiling(ctx, cc.DB, code)
	if err != nil {
		return domainError(err)
	}
	return filingResponse(f, cc.Lang, code, summary, extra)
}

func filingResponse(f vat.Filing, lang, code, summary string, extra map[string]any) ToolResult {
	link := "/vat/" + strings.ToUpper(strings.TrimSpace(code))
	data := map[string]any{"period": strings.ToUpper(strings.TrimSpace(code)), "filing": f, "link": link,
		"outstanding_eur": money.FormatEUR(f.OutstandingCents, lang)}
	for k, v := range extra {
		data[k] = v
	}
	return ToolResult{Data: data, Summary: summary, Link: link}
}

func vatReturnSubmit(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Period        string `json:"period"`
		Action        string `json:"action"`
		Revision      int    `json:"revision"`
		Channel       string `json:"channel"`
		Date          string `json:"date"`
		SubmittedTime string `json:"submitted_time"`
		VeroReference string `json:"vero_reference"`
		AttachmentID  string `json:"attachment_id"`
		Filename      string `json:"filename"`
		Content       string `json:"content_base64"`
		Note          string `json:"note"`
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
	var (
		sub *vat.Submission
		err error
	)
	switch a.Action {
	case "submit":
		sub, err = vat.SubmitReturn(ctx, cc.DB, cc.FileStore, vat.SubmissionInput{Period: a.Period, Revision: a.Revision, Channel: a.Channel,
			SubmittedOn: a.Date, SubmittedTime: a.SubmittedTime, VeroReference: a.VeroReference, Receipt: receipt, Note: a.Note, UserID: &cc.User.ID})
	case "accept":
		sub, err = vat.AcceptReturn(ctx, cc.DB, cc.FileStore, vat.AcceptanceInput{Period: a.Period, Revision: a.Revision,
			AcceptedOn: a.Date, Reference: a.VeroReference, Receipt: receipt, Note: a.Note, UserID: &cc.User.ID})
	default:
		return toolError("invalid_arguments", "action must be submit or accept")
	}
	if err != nil {
		return domainError(err)
	}
	summary := fmt.Sprintf("Recorded VAT return %s submission evidence", strings.ToUpper(a.Period))
	if a.Action == "accept" {
		summary = fmt.Sprintf("Recorded Vero's acceptance of VAT return %s", strings.ToUpper(a.Period))
	}
	return filingResult(ctx, cc, a.Period, summary, map[string]any{"submission": sub})
}

func vatReturnCorrect(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Period      string `json:"period"`
		Action      string `json:"action"`
		Reason      string `json:"reason"`
		InputDigest string `json:"input_digest"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	period, err := vat.ParsePeriod(ctx, cc.DB, a.Period)
	if err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	switch a.Action {
	case "reopen":
		if err := vat.ReopenFiledPeriod(ctx, cc.DB, period.Code, &cc.User.ID, a.Reason); err != nil {
			return domainError(err)
		}
		// A legacy local mark may have no snapshot to load after reopening.
		s, err := vat.ComputeReturn(ctx, cc.DB, period, time.Now().UTC())
		if err != nil {
			return domainError(err)
		}
		return filingResponse(s.Filing, cc.Lang, period.Code, "Reopened VAT return "+period.Code+" for correction", map[string]any{
			"next": "Post any explicit corrections in the period, then read vat_return_get. Review its pending_delta and input_digest before confirming a replacement with vat_return_correct, or use vat_return_confirm for an unchanged or first revision.",
		})
	case "confirm":
		sn, err := vat.CorrectReturn(ctx, cc.DB, period, &cc.User.ID, a.Reason, a.InputDigest)
		if err != nil {
			return domainError(err)
		}
		return filingResult(ctx, cc, period.Code, fmt.Sprintf("Confirmed correction %s of VAT return %s", vat.RevisionLabel(sn.Revision), period.Code),
			map[string]any{"snapshot_id": sn.ID, "revision": sn.Revision, "label": vat.RevisionLabel(sn.Revision), "mytax_boxes": sn.FieldCents(),
				"locked_months": period.Months})
	}
	return toolError("invalid_arguments", "action must be reopen or confirm")
}

func vatSettlement(ctx context.Context, cc CallContext, raw json.RawMessage) ToolResult {
	var a struct {
		Period            string `json:"period"`
		Action            string `json:"action"`
		Revision          int    `json:"revision"`
		Kind              string `json:"kind"`
		Date              string `json:"date"`
		AmountCents       int64  `json:"amount_cents"`
		BankReference     string `json:"bank_reference"`
		AccountCode       string `json:"account_code"`
		BankTransactionID *int64 `json:"bank_transaction_id"`
		Note              string `json:"note"`
		SettlementID      int64  `json:"settlement_id"`
		Reason            string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolError("invalid_arguments", err.Error())
	}
	var (
		st     *vat.Settlement
		filing vat.Filing
		err    error
	)
	switch a.Action {
	case "record":
		if a.Revision == 0 {
			return toolError("invalid_arguments", "Use revision from filing.active_revision in vat_return_get")
		}
		st, filing, err = vat.RecordSettlement(ctx, cc.DB, vat.SettlementInput{Period: a.Period, Revision: a.Revision, Kind: a.Kind, Date: a.Date,
			AmountCents: a.AmountCents, BankReference: a.BankReference, AccountCode: a.AccountCode, BankTransactionID: a.BankTransactionID,
			Note: a.Note, UserID: &cc.User.ID})
	case "reverse":
		if a.SettlementID == 0 {
			return toolError("invalid_arguments", "settlement_id is required")
		}
		st, filing, err = vat.ReverseSettlement(ctx, cc.DB, a.Period, a.SettlementID, a.Date, a.Reason, &cc.User.ID)
	default:
		return toolError("invalid_arguments", "action must be record or reverse")
	}
	if err != nil {
		return domainError(err)
	}
	verb := "Recorded"
	if a.Action == "reverse" {
		verb = "Reversed"
	}
	return filingResponse(filing, cc.Lang, a.Period, fmt.Sprintf("%s VAT %s of %s for %s", verb, st.Kind, money.FormatEUR(st.AmountCents, cc.Lang), strings.ToUpper(a.Period)),
		map[string]any{"settlement": st})
}

// vatFilingPayload adds the persisted lifecycle and the shared next step.
func vatFilingPayload(out map[string]any, s vat.ReturnSummary, lang string) {
	step := s.NextStep()
	out["filing"] = s.Filing
	out["stage"] = s.Filing.Stage
	out["next_step"] = step
	out["next_step_hint"] = i18n.T(lang, "vat.next_"+step)
	out["outstanding_cents"] = s.Filing.OutstandingCents
	out["outstanding_eur"] = money.FormatEUR(s.Filing.OutstandingCents, lang)
	out["settlement_state"] = s.Filing.SettlementState
	out["submission_api"] = "none: confirming is local; submit in OmaVero (or by file/paper) yourself and record the evidence with vat_return_submit"
}

func vatRevisionCSV(ctx context.Context, cc CallContext, code string, revision int, lang string) ToolResult {
	f, err := vat.LoadFiling(ctx, cc.DB, code)
	if err != nil {
		return domainError(err)
	}
	rev := f.FindRevision(revision)
	if rev == nil {
		return domainError(vat.ErrRevisionNotFound)
	}
	content, err := vat.ExportRevisionCSV(rev, lang)
	if err != nil {
		return domainError(err)
	}
	period := rev.Snapshot().Period
	return ToolResult{Data: map[string]any{"filename": vat.RevisionFilename(period, rev.Revision), "csv_content": string(content),
		"notice": i18n.T(lang, "vat.summary_notice")}, Summary: "Exported VAT return " + period + " " + rev.Label + " summary (not a Vero submission file)"}
}
