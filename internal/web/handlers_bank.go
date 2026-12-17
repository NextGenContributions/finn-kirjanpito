package web

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

type bankListView struct {
	baseView
	StatusFilter string
	Reconcile    bank.ReconcileStatus
	Transactions []bank.TransactionView
	Accounts     []ledger.AccountWithBalance
	Imports      []bank.BankImport
	Profiles     []bank.ProfileName
}

type bankPreviewView struct {
	baseView
	Preview bank.StatementPreview
	Source  string
	Options string
	Mapping []bankMappingField
	CanMap  bool
}

type bankMappingField struct {
	Name, Label string
	Column      int
}

func (s *Server) handleBankList(w http.ResponseWriter, r *http.Request) {
	filter := strings.TrimSpace(r.URL.Query().Get("status"))
	if filter != "matched" && filter != "all" {
		filter = "unmatched"
	}
	s.renderBankList(w, r, http.StatusOK, filter, "")
}

func (s *Server) renderBankList(w http.ResponseWriter, r *http.Request, status int, filter, errKey string) {
	lang := i18n.DetectLang(r)
	recStatus, err := bank.GetReconcileStatus(r.Context(), s.db)
	if err != nil {
		slog.Error("load bank reconcile status", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	txns, err := bank.ListTransactions(r.Context(), s.db, filter)
	if err != nil {
		slog.Error("list bank transactions", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	accs, _ := ledger.ListAccounts(r.Context(), s.db, false)
	var nonBankAccs []ledger.AccountWithBalance
	for _, a := range accs {
		if a.Code != "1910" && !a.JournalControl() && !a.IsVATAccount {
			nonBankAccs = append(nonBankAccs, a)
		}
	}
	imports, err := bank.ListImports(r.Context(), s.db, 0)
	if err != nil {
		s.bankInternalError(w, r, err)
		return
	}
	profiles, err := bank.ListCSVProfiles(r.Context(), s.db)
	if err != nil {
		s.bankInternalError(w, r, err)
		return
	}

	view := bankListView{
		baseView:     s.newBaseView(r, "bank.title", "bank"),
		StatusFilter: filter,
		Reconcile:    recStatus,
		Transactions: txns,
		Accounts:     nonBankAccs,
		Imports:      imports,
		Profiles:     profiles,
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "bank_list.html", view)
}

func (s *Server) handleBankPreview(w http.ResponseWriter, r *http.Request) {
	raw, in, err := readStatementForm(r)
	if err != nil {
		s.bankStatementError(w, r, err)
		return
	}
	p, err := bank.PreviewStatement(r.Context(), s.db, raw, in)
	if err != nil && !errors.Is(err, bank.ErrInvalidCSVHeader) && !errors.Is(err, bank.ErrCSVFormat) {
		s.bankStatementError(w, r, err)
		return
	}
	s.renderBankPreview(w, r, raw, p, err)
}

func readStatementForm(r *http.Request) ([]byte, bank.StatementInput, error) {
	var in bank.StatementInput
	if isMultipartForm(r) {
		if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
			return nil, in, errBankForm
		}
		f, header, err := r.FormFile("csv_file")
		if err != nil {
			return nil, in, errBankForm
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, bank.MaxStatementSize+1))
		if err != nil {
			return nil, in, err
		}
		in = bank.StatementInput{
			Filename: header.Filename, IBAN: r.FormValue("iban"), PeriodStart: r.FormValue("period_start"),
			PeriodEnd: r.FormValue("period_end"), ProfileName: r.FormValue("profile_name"), SaveProfile: r.FormValue("save_profile"),
		}
		in.Opening = statementAmount(r.FormValue("statement_opening"))
		in.Closing = statementAmount(r.FormValue("statement_closing"))
		return raw, in, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, in, errBankForm
	}
	encoded := r.PostFormValue("source")
	if len(encoded) > base64.RawURLEncoding.EncodedLen(bank.MaxStatementSize) {
		return nil, in, bank.ErrStatementSize
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) == 0 || json.Unmarshal([]byte(r.PostFormValue("statement_options")), &in) != nil {
		return nil, in, errBankForm
	}
	return raw, in, nil
}

func statementAmount(value string) *int64 {
	amount, err := money.ParseEUR(value)
	if err != nil {
		// The importer reports missing or invalid statement metadata.
		return nil
	}
	return &amount
}

func (s *Server) handleBankRemap(w http.ResponseWriter, r *http.Request) {
	raw, in, err := readStatementForm(r)
	if err != nil {
		s.bankStatementError(w, r, err)
		return
	}
	in.SaveProfile = r.PostFormValue("save_profile")
	f := bank.CSVFormat{
		Delimiter: r.PostFormValue("delimiter"), Encoding: r.PostFormValue("encoding"),
		Decimal: r.PostFormValue("decimal"), DateFormat: r.PostFormValue("date_format"), Header: r.PostFormValue("header") == "1",
	}
	if f.Delimiter == "tab" {
		f.Delimiter = "\t"
	}
	for name, dest := range map[string]*int{"date": &f.Date, "amount": &f.Amount, "debit": &f.Debit,
		"credit": &f.Credit, "counterparty": &f.Counterparty, "message": &f.Message,
		"reference": &f.Reference, "archived_reference": &f.ArchivedReference} {
		n, parseErr := strconv.Atoi(r.PostFormValue(name))
		if parseErr != nil {
			s.bankStatementError(w, r, bank.ErrCSVFormat)
			return
		}
		*dest = n
	}
	in.Format = &f
	p, err := bank.PreviewStatement(r.Context(), s.db, raw, in)
	if err != nil && !errors.Is(err, bank.ErrInvalidCSVHeader) && !errors.Is(err, bank.ErrCSVFormat) {
		s.bankStatementError(w, r, err)
		return
	}
	s.renderBankPreview(w, r, raw, p, err)
}

func (s *Server) renderBankPreview(w http.ResponseWriter, r *http.Request, raw []byte, p bank.StatementPreview, previewErr error) {
	options, err := json.Marshal(p.Input)
	if err != nil {
		s.bankInternalError(w, r, err)
		return
	}
	f := p.Parsed.Format
	view := bankPreviewView{
		baseView: s.newBaseView(r, "bank.preview_title", "bank"),
		Preview:  p, Source: base64.RawURLEncoding.EncodeToString(raw), Options: string(options),
		CanMap: f.Encoding != "",
		Mapping: []bankMappingField{
			{"date", "common.date", f.Date}, {"amount", "common.amount", f.Amount},
			{"debit", "bank.debit", f.Debit}, {"credit", "bank.credit", f.Credit},
			{"counterparty", "bank.counterparty", f.Counterparty}, {"message", "bank.message", f.Message},
			{"reference", "bank.reference", f.Reference}, {"archived_reference", "bank.archived_reference", f.ArchivedReference},
		},
	}
	status := http.StatusOK
	if previewErr != nil {
		status = http.StatusUnprocessableEntity
		view.ErrorMsg = i18n.T(view.Lang, bankStatementErrorKey(previewErr))
	}
	s.render(w, r, status, "bank_preview.html", view)
}

func (s *Server) handleBankImport(w http.ResponseWriter, r *http.Request) {
	raw, in, err := readStatementForm(r)
	if err == nil {
		_, err = bank.CommitStatement(r.Context(), s.db, s.fileStore, raw, in,
			r.PostFormValue("preview_digest"), r.PostFormValue("replace_overlaps") == "1", currentUserID(r))
	}
	if err != nil {
		s.bankStatementError(w, r, err)
		return
	}
	http.Redirect(w, r, "/bank#statement-history", http.StatusSeeOther)
}

var errBankForm = errors.New("invalid bank statement form")

func bankStatementErrorKey(err error) string {
	switch {
	case errors.Is(err, errBankForm), errors.Is(err, bank.ErrEmptyCSV):
		return "bank.err_csv"
	case errors.Is(err, bank.ErrInvalidCSVHeader), errors.Is(err, bank.ErrCSVFormat):
		return "bank.err_mapping"
	case errors.Is(err, bank.ErrNoValidRows):
		return "bank.err_no_valid_rows"
	case errors.Is(err, bank.ErrStatementMetadata):
		return "bank.err_metadata"
	case errors.Is(err, bank.ErrDuplicateStatement):
		return "bank.err_duplicate"
	case errors.Is(err, bank.ErrStatementOverlap):
		return "bank.err_overlap"
	case errors.Is(err, bank.ErrStatementReplacement):
		return "bank.err_replace"
	case errors.Is(err, bank.ErrStatementStale):
		return "bank.err_stale"
	case errors.Is(err, bank.ErrStatementSize):
		return "bank.err_size"
	case errors.Is(err, bank.ErrTITOUnsupported):
		return "bank.err_tito"
	case errors.Is(err, bank.ErrCAMTUnsupported):
		return "bank.err_camt"
	case errors.Is(err, bank.ErrBatchPosted):
		return "bank.err_batch_posted"
	case errors.Is(err, bank.ErrStatementReason):
		return "bank.err_reason"
	case errors.Is(err, bank.ErrStatementProfile):
		return "bank.err_profile"
	case errors.Is(err, bank.ErrStatementTotals):
		return "bank.err_totals"
	default:
		return ""
	}
}

func (s *Server) bankStatementError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, bank.ErrStatementNotFound) {
		http.NotFound(w, r)
	} else if key := bankStatementErrorKey(err); key != "" {
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", key)
	} else {
		s.bankInternalError(w, r, err)
	}
}

func (s *Server) bankInternalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("bank statement request", "error", err)
	http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
}

func (s *Server) handleBankStatementDownload(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	i, err := bank.GetImport(r.Context(), s.db, id)
	if err != nil {
		s.bankStatementError(w, r, err)
		return
	}
	if i.FilePath == "" {
		http.NotFound(w, r)
		return
	}
	file, err := s.fileStore.OpenVerified(i.FilePath, i.SHA256, i.SizeBytes)
	if err != nil {
		s.bankInternalError(w, r, err)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": i.Filename}))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, i.Filename, time.Time{}, file)
}

func (s *Server) handleBankBatchDelete(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := bank.DeleteBatch(r.Context(), s.db, id, r.FormValue("reason"), currentUserID(r)); err != nil {
		s.bankStatementError(w, r, err)
		return
	}
	http.Redirect(w, r, "/bank#statement-history", http.StatusSeeOther)
}

func (s *Server) handleBankExplainDifference(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	amount, err := strconv.ParseInt(r.FormValue("reviewed_ledger_cents"), 10, 64)
	if err != nil {
		s.bankStatementError(w, r, bank.ErrStatementStale)
		return
	}
	if err := bank.ExplainDifference(r.Context(), s.db, id, amount, r.FormValue("reason"), currentUserID(r)); err != nil {
		s.bankStatementError(w, r, err)
		return
	}
	http.Redirect(w, r, "/bank#statement-history", http.StatusSeeOther)
}

func (s *Server) handleBankMatchInvoice(w http.ResponseWriter, r *http.Request) {
	txnID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	kind := strings.TrimSpace(r.FormValue("kind"))
	invoiceID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("invoice_id")), 10, 64)

	if _, err := bank.MatchToInvoice(r.Context(), s.db, txnID, kind, invoiceID, currentUserID(r)); err != nil {
		if errors.Is(err, bank.ErrTxnNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "bank.err_match"
		if errors.Is(err, bank.ErrMatchReference) {
			errKey = "bank.err_match_reference"
		} else if k := lockErrKey(err); k != "" {
			errKey = k
		}
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", errKey)
		return
	}
	http.Redirect(w, r, "/bank", http.StatusSeeOther)
}

func (s *Server) handleBankCreateEntry(w http.ResponseWriter, r *http.Request) {
	txnID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	accountID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("account_id")), 10, 64)
	desc := strings.TrimSpace(r.FormValue("description"))

	if _, err := bank.CreateEntryForTxn(r.Context(), s.db, txnID, accountID, desc, currentUserID(r)); err != nil {
		if errors.Is(err, bank.ErrTxnNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "bank.err_create_entry"
		if k := lockErrKey(err); k != "" {
			errKey = k
		}
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", errKey)
		return
	}
	http.Redirect(w, r, "/bank", http.StatusSeeOther)
}

func (s *Server) handleBankIgnore(w http.ResponseWriter, r *http.Request) {
	txnID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))
	if err := bank.IgnoreTxn(r.Context(), s.db, txnID, reason, currentUserID(r)); err != nil {
		if errors.Is(err, bank.ErrTxnNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "bank.err_ignore_reason"
		if !errors.Is(err, bank.ErrIgnoreReasonRequired) {
			errKey = "bank.err_match"
		}
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/bank?status=%s", "unmatched"), http.StatusSeeOther)
}
