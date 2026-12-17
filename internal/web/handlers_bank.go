package web

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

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
}

type bankPreviewView struct {
	baseView
	Filename  string
	CSVData   string
	Result    bank.ParseResult
	Delimiter string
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
	imports, _ := bank.ListImports(r.Context(), s.db, 10)

	view := bankListView{
		baseView:     s.newBaseView(r, "bank.title", "bank"),
		StatusFilter: filter,
		Reconcile:    recStatus,
		Transactions: txns,
		Accounts:     nonBankAccs,
		Imports:      imports,
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "bank_list.html", view)
}

func (s *Server) handleBankPreview(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", "bank.err_csv")
		return
	}
	f, header, err := r.FormFile("csv_file")
	if err != nil || header == nil {
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", "bank.err_csv")
		return
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, 5<<20))
	if err != nil {
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", "bank.err_csv")
		return
	}
	parsed, err := bank.ParseCSV(raw)
	if err != nil {
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", "bank.err_csv_header")
		return
	}
	parsed.Rows, _ = bank.MarkDuplicateWarnings(r.Context(), s.db, parsed.Rows)

	delimStr := ","
	if parsed.Delimiter == ';' {
		delimStr = ";"
	}
	s.render(w, r, http.StatusOK, "bank_preview.html", bankPreviewView{
		baseView:  s.newBaseView(r, "bank.preview_title", "bank"),
		Filename:  header.Filename,
		CSVData:   string(raw),
		Result:    parsed,
		Delimiter: delimStr,
	})
}

func (s *Server) handleBankImport(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	csvData := r.FormValue("csv_data")
	filename := strings.TrimSpace(r.FormValue("filename"))

	if strings.TrimSpace(csvData) == "" && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(maxMultipartMemory); err == nil {
			if f, header, fErr := r.FormFile("csv_file"); fErr == nil && header != nil {
				defer f.Close()
				if raw, rErr := io.ReadAll(io.LimitReader(f, 5<<20)); rErr == nil {
					csvData = string(raw)
					filename = header.Filename
				}
			}
		}
	}

	parsed, err := bank.ParseCSV([]byte(csvData))
	if err != nil {
		s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", "bank.err_csv_header")
		return
	}

	var closingPtr *int64
	if rawClosing := strings.TrimSpace(r.FormValue("statement_closing")); rawClosing != "" {
		c, pErr := money.ParseEUR(rawClosing)
		if pErr != nil {
			view := bankPreviewView{
				baseView: s.newBaseView(r, "bank.preview_title", "bank"),
				Filename: filename,
				CSVData:  csvData,
				Result:   parsed,
			}
			view.ErrorMsg = i18n.T(lang, "bank.err_closing_balance")
			s.render(w, r, http.StatusUnprocessableEntity, "bank_preview.html", view)
			return
		}
		closingPtr = &c
	}

	if _, _, err := bank.ImportRows(r.Context(), s.db, filename, parsed.Rows, closingPtr, currentUserID(r)); err != nil {
		if errors.Is(err, bank.ErrNoValidRows) {
			s.renderBankList(w, r, http.StatusUnprocessableEntity, "unmatched", "bank.err_no_valid_rows")
			return
		}
		slog.Error("import bank rows", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/bank", http.StatusSeeOther)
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
