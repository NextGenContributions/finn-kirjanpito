package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

// vatErrKey maps VAT lifecycle errors to messages; "" means unknown.
func vatErrKey(err error) string {
	switch {
	case errors.Is(err, vat.ErrStaleReturn):
		return "vat.err_stale"
	case errors.Is(err, vat.ErrUnclassifiedVAT):
		return "vat.unclassified_notice"
	case errors.Is(err, vat.ErrReturnVariance):
		return "vat.err_variance"
	case errors.Is(err, vat.ErrPeriodNotEnded):
		return "vat.err_not_ended"
	case errors.Is(err, vat.ErrFilingConflict):
		return "vat.filing_conflict"
	case errors.Is(err, vat.ErrReturnLocked):
		return "vat.err_locked"
	case errors.Is(err, vat.ErrReopenRequired):
		return "vat.err_reopen_required"
	case errors.Is(err, vat.ErrCorrectionRequired):
		return "vat.err_correction_required"
	case errors.Is(err, vat.ErrNoCorrection):
		return "vat.err_no_correction"
	case errors.Is(err, vat.ErrNothingToCorrect), errors.Is(err, vat.ErrNotConfirmed):
		return "vat.err_not_confirmed"
	case errors.Is(err, vat.ErrNotFiled):
		return "vat.err_not_filed"
	case errors.Is(err, vat.ErrSilentPeriodMove):
		return "vat.err_silent_move"
	case errors.Is(err, vat.ErrRevisionNotFound):
		return "vat.err_revision_not_found"
	case errors.Is(err, vat.ErrStaleRevision):
		return "vat.err_revision_stale"
	case errors.Is(err, vat.ErrEvidenceRequired):
		return "vat.err_evidence_required"
	case errors.Is(err, vat.ErrInvalidChannel):
		return "vat.err_channel"
	case errors.Is(err, vat.ErrAlreadySubmitted), errors.Is(err, vat.ErrAlreadyAccepted):
		return "vat.err_evidence_immutable"
	case errors.Is(err, vat.ErrNotSubmitted):
		return "vat.err_not_submitted"
	case errors.Is(err, vat.ErrInvalidFilingDate):
		return "vat.err_filing_date"
	case errors.Is(err, vat.ErrNothingOutstanding), errors.Is(err, vat.ErrOverSettlement), errors.Is(err, vat.ErrSettlementKind):
		return "vat.err_settlement_amount"
	case errors.Is(err, vat.ErrSettlementAccount):
		return "vat.err_settlement_account"
	case errors.Is(err, vat.ErrSettlementBankTxn):
		return "vat.err_settlement_bank"
	case errors.Is(err, vat.ErrReturnReopened):
		return "vat.err_reopened"
	case errors.Is(err, vat.ErrTransferPending):
		return "vat.next_review_transfer"
	case errors.Is(err, vat.ErrSettlementNotFound):
		return "vat.err_settlement_not_found"
	case errors.Is(err, vat.ErrSettlementReversed):
		return "vat.err_settlement_reversed"
	case errors.Is(err, files.ErrDuplicate):
		return "vat.err_duplicate_receipt"
	case errors.Is(err, files.ErrEmptyFile), errors.Is(err, files.ErrUnsupportedType), errors.Is(err, files.ErrFileTooLarge):
		return "err.upload"
	}
	return controlErrKey(err)
}

// renderVATError re-renders the return with the mapped message, or a 500.
func (s *Server) renderVATError(w http.ResponseWriter, r *http.Request, action string, err error) {
	key := vatErrKey(err)
	if key == "" {
		slog.Error(action, "period", r.PathValue("period"), "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	s.renderVATDetail(w, r, http.StatusUnprocessableEntity, key)
}

// formReceipt returns the optional uploaded receipt and its closer.
func formReceipt(r *http.Request) (*files.Upload, func(), error) {
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		return nil, func() {}, err
	}
	file, header, err := r.FormFile("receipt")
	if errors.Is(err, http.ErrMissingFile) || errors.Is(err, http.ErrNotMultipart) {
		return nil, func() {}, nil
	}
	if err != nil {
		return nil, func() {}, err
	}
	return &files.Upload{Filename: header.Filename, Reader: file}, func() { _ = file.Close() }, nil
}

func formRevision(r *http.Request) int {
	n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("revision")))
	if err != nil || n < 1 {
		return -1
	}
	return n
}

func (s *Server) vatRevisionRedirect(w http.ResponseWriter, r *http.Request, code string, revision int) {
	target := "/vat/" + strings.ToUpper(code)
	if revision > 0 {
		target += fmt.Sprintf("?revision=%d", revision)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// handleVATSubmit records manual submission evidence for a revision.
func (s *Server) handleVATSubmit(w http.ResponseWriter, r *http.Request) {
	receipt, closeReceipt, err := formReceipt(r)
	if err != nil {
		s.renderVATDetail(w, r, http.StatusBadRequest, "err.upload")
		return
	}
	defer closeReceipt()
	code := r.PathValue("period")
	revision := formRevision(r)
	_, err = vat.SubmitReturn(r.Context(), s.db, s.fileStore, vat.SubmissionInput{
		Period: code, Revision: revision, Channel: r.FormValue("channel"), SubmittedOn: r.FormValue("submitted_on"), SubmittedTime: r.FormValue("submitted_time"),
		VeroReference: r.FormValue("vero_reference"), Receipt: receipt, Note: r.FormValue("note"), UserID: currentUserID(r),
	})
	if err != nil {
		s.renderVATError(w, r, "record vat submission", err)
		return
	}
	s.vatRevisionRedirect(w, r, code, revision)
}

// handleVATAccept records Vero's acceptance as a separate step.
func (s *Server) handleVATAccept(w http.ResponseWriter, r *http.Request) {
	receipt, closeReceipt, err := formReceipt(r)
	if err != nil {
		s.renderVATDetail(w, r, http.StatusBadRequest, "err.upload")
		return
	}
	defer closeReceipt()
	code := r.PathValue("period")
	revision := formRevision(r)
	_, err = vat.AcceptReturn(r.Context(), s.db, s.fileStore, vat.AcceptanceInput{
		Period: code, Revision: revision, AcceptedOn: r.FormValue("accepted_on"),
		Reference: r.FormValue("acceptance_reference"), Receipt: receipt, Note: r.FormValue("note"), UserID: currentUserID(r),
	})
	if err != nil {
		s.renderVATError(w, r, "record vat acceptance", err)
		return
	}
	s.vatRevisionRedirect(w, r, code, revision)
}

// handleVATCorrect confirms a correction revision of a reopened return.
func (s *Server) handleVATCorrect(w http.ResponseWriter, r *http.Request) {
	period, err := vat.ParsePeriod(r.Context(), s.db, r.PathValue("period"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sn, err := vat.CorrectReturn(r.Context(), s.db, period, currentUserID(r), r.PostFormValue("reason"), r.PostFormValue("input_digest"))
	if err != nil {
		s.renderVATError(w, r, "correct vat return", err)
		return
	}
	s.vatRevisionRedirect(w, r, period.Code, sn.Revision)
}

// handleVATSettlementCreate records a payment or refund.
func (s *Server) handleVATSettlementCreate(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("period")
	in := vat.SettlementInput{
		Period: code, Revision: formRevision(r), Kind: r.PostFormValue("kind"), Date: r.PostFormValue("date"),
		BankReference: r.PostFormValue("bank_reference"), AccountCode: r.PostFormValue("account_code"),
		Note: r.PostFormValue("note"), UserID: currentUserID(r),
	}
	if raw := strings.TrimSpace(r.PostFormValue("amount")); raw != "" {
		cents, err := money.ParseEUR(raw)
		if err != nil || cents <= 0 {
			s.renderVATDetail(w, r, http.StatusUnprocessableEntity, "vat.err_settlement_amount")
			return
		}
		in.AmountCents = cents
	}
	if raw := strings.TrimSpace(r.PostFormValue("bank_transaction_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			s.renderVATDetail(w, r, http.StatusUnprocessableEntity, "vat.err_settlement_bank")
			return
		}
		in.BankTransactionID = &id
	}
	if _, _, err := vat.RecordSettlement(r.Context(), s.db, in); err != nil {
		s.renderVATError(w, r, "record vat settlement", err)
		return
	}
	http.Redirect(w, r, "/vat/"+strings.ToUpper(code)+"#vat-settlement", http.StatusSeeOther)
}

// handleVATSettlementReverse reverses one settlement with a reason.
func (s *Server) handleVATSettlementReverse(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	code := r.PathValue("period")
	if _, _, err := vat.ReverseSettlement(r.Context(), s.db, code, id, r.PostFormValue("date"), r.PostFormValue("reason"), currentUserID(r)); err != nil {
		s.renderVATError(w, r, "reverse vat settlement", err)
		return
	}
	http.Redirect(w, r, "/vat/"+strings.ToUpper(code)+"#vat-settlement", http.StatusSeeOther)
}

// handleVATRevisionSummary downloads the frozen summary of one revision.
// It is labelled as not a Vero submission file and changes nothing.
func (s *Server) handleVATRevisionSummary(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	code := r.PathValue("period")
	n, err := strconv.Atoi(r.PathValue("rev"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := vat.LoadFiling(r.Context(), s.db, code)
	if errors.Is(err, vat.ErrNotConfirmed) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Error("load vat filing", "period", code, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	rev := f.FindRevision(n)
	if rev == nil {
		http.NotFound(w, r)
		return
	}
	data, err := vat.ExportRevisionCSV(rev, lang)
	if err != nil {
		slog.Error("export vat revision", "period", code, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	writeCSVDownload(w, vat.RevisionFilename(rev.Snapshot().Period, rev.Revision), data)
}

// bankAccounts lists the active bank accounts a settlement can use.
func (s *Server) bankAccounts(r *http.Request) []ledger.Account {
	list, err := ledger.ListAccounts(r.Context(), s.db, false)
	if err != nil {
		slog.Error("list bank accounts", "error", err)
		return nil
	}
	var out []ledger.Account
	for _, a := range list {
		if a.IsBank && !a.IsVATAccount && a.Type == "asset" {
			out = append(out, a.Account)
		}
	}
	return out
}
