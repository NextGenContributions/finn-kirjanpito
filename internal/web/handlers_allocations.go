package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

// allocationResidualRows is how many difference classifiers the page offers.
const allocationResidualRows = 2

type residualForm struct {
	Index     int
	Kind      string
	AccountID int64
	Amount    string
	Reason    string
}

type bankAllocateView struct {
	baseView
	Data          bank.TxnAllocations
	Accounts      []ledger.AccountWithBalance
	ResidualKinds []string
	Amounts       map[int64]string
	Residuals     []residualForm
	Memo          string
	Preview       *bank.AllocationPreview
	Today         string
}

// Amount returns the entered amount for an open invoice.
func (v bankAllocateView) Amount(id int64) string { return v.Amounts[id] }

func (s *Server) handleBankAllocatePage(w http.ResponseWriter, r *http.Request) {
	txnID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	view := bankAllocateView{Amounts: map[int64]string{}}
	for i := range allocationResidualRows {
		view.Residuals = append(view.Residuals, residualForm{Index: i})
	}
	s.renderBankAllocate(w, r, http.StatusOK, txnID, view, "")
}

func (s *Server) renderBankAllocate(w http.ResponseWriter, r *http.Request, status int, txnID int64, view bankAllocateView, errKey string) {
	lang := i18n.DetectLang(r)
	data, err := bank.GetTxnAllocations(r.Context(), s.db, txnID)
	if errors.Is(err, bank.ErrTxnNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Error("load bank allocations", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	accs, err := ledger.ListAccounts(r.Context(), s.db, false)
	if err != nil {
		slog.Error("list accounts", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	for _, a := range accs {
		if !a.IsBank && !a.JournalControl() && !a.IsVATAccount {
			view.Accounts = append(view.Accounts, a)
		}
	}
	view.baseView = s.newBaseView(r, "alloc.title", "bank")
	view.Data = data
	view.ResidualKinds = invoicing.ResidualKinds
	view.Today = todayISO()
	if view.Amounts == nil {
		view.Amounts = map[int64]string{}
	}
	if len(view.Amounts) == 0 && view.Preview == nil && errKey == "" {
		// Prefill the ranked suggestions so a verified reference needs one click.
		for _, sug := range data.Suggestions {
			view.Amounts[sug.ID] = money.FormatAmount(sug.AmountCents, lang)
			break
		}
	}
	setPageContextSummary(&view.baseView, fmt.Sprintf("bank transaction %d, %s, amount=%s, unapplied=%s", data.Txn.ID, data.Txn.Date,
		money.FormatEUR(data.Txn.AmountCents, lang), money.FormatEUR(data.Txn.RemainingCents(), lang)))
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "bank_allocate.html", view)
}

func parseAllocationForm(r *http.Request, open []invoicing.OpenInvoice) (bank.AllocationRequest, bankAllocateView, error) {
	view := bankAllocateView{Amounts: map[int64]string{}, Memo: strings.TrimSpace(r.FormValue("memo"))}
	req := bank.AllocationRequest{Memo: view.Memo}
	var firstErr error
	for _, o := range open {
		raw := strings.TrimSpace(r.FormValue(fmt.Sprintf("amount_%d", o.ID)))
		if raw == "" {
			continue
		}
		view.Amounts[o.ID] = raw
		cents, err := money.ParseEUR(raw)
		if err != nil || cents <= 0 {
			if firstErr == nil {
				firstErr = invoicing.ErrAllocationInvalid
			}
			continue
		}
		req.Invoices = append(req.Invoices, invoicing.AllocationInvoice{InvoiceID: o.ID, AmountCents: cents})
	}
	for i := range allocationResidualRows {
		rf := residualForm{Index: i, Kind: strings.TrimSpace(r.FormValue(fmt.Sprintf("res_kind_%d", i))),
			Amount: strings.TrimSpace(r.FormValue(fmt.Sprintf("res_amount_%d", i))), Reason: strings.TrimSpace(r.FormValue(fmt.Sprintf("res_reason_%d", i)))}
		rf.AccountID, _ = strconv.ParseInt(strings.TrimSpace(r.FormValue(fmt.Sprintf("res_account_%d", i))), 10, 64)
		view.Residuals = append(view.Residuals, rf)
		if rf.Kind == "" || rf.Amount == "" {
			continue
		}
		cents, err := money.ParseEUR(rf.Amount)
		if err != nil {
			if firstErr == nil {
				firstErr = invoicing.ErrAllocationInvalid
			}
			continue
		}
		req.Residuals = append(req.Residuals, invoicing.AllocationResidual{Kind: rf.Kind, AmountCents: cents, AccountID: rf.AccountID, Reason: rf.Reason})
	}
	return req, view, firstErr
}

func allocationErrKey(err error) string {
	switch {
	case errors.Is(err, invoicing.ErrOverAllocation):
		return "alloc.err_over"
	case errors.Is(err, ledger.ErrAccountRole), errors.Is(err, bank.ErrInvalidAccountChoice):
		return "alloc.err_account"
	case errors.Is(err, invoicing.ErrAllocationInvalid), errors.Is(err, ledger.ErrInvalidDate):
		return "alloc.err_invalid"
	case errors.Is(err, bank.ErrMatchReference):
		return "bank.err_match_reference"
	case errors.Is(err, bank.ErrTxnAlreadyMatched), errors.Is(err, bank.ErrTxnAllocated):
		return "alloc.err_matched"
	case errors.Is(err, invoicing.ErrInvalidStatusTransition):
		return "alloc.err_status"
	case errors.Is(err, ledger.ErrReasonRequired):
		return "alloc.err_reason"
	case errors.Is(err, invoicing.ErrAllocationUndone), errors.Is(err, ledger.ErrAlreadyReversed):
		return "alloc.err_undone"
	case errors.Is(err, bank.ErrNotLinkable):
		return "alloc.err_link"
	}
	if k := lockErrKey(err); k != "" {
		return k
	}
	return "bank.err_match"
}

func (s *Server) handleBankAllocate(w http.ResponseWriter, r *http.Request) {
	txnID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data, err := bank.GetTxnAllocations(r.Context(), s.db, txnID)
	if errors.Is(err, bank.ErrTxnNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.bankInternalError(w, r, err)
		return
	}
	req, view, err := parseAllocationForm(r, data.OpenInvoices)
	if err == nil && r.FormValue("action") == "preview" {
		var p bank.AllocationPreview
		if p, err = bank.PreviewAllocation(r.Context(), s.db, txnID, req, currentUserID(r)); err == nil {
			view.Preview = &p
			s.renderBankAllocate(w, r, http.StatusOK, txnID, view, "")
			return
		}
	}
	if err == nil {
		if _, err = bank.AllocateTxn(r.Context(), s.db, txnID, req, currentUserID(r)); err == nil {
			http.Redirect(w, r, fmt.Sprintf("/bank/%d", txnID), http.StatusSeeOther)
			return
		}
	}
	s.renderBankAllocate(w, r, http.StatusUnprocessableEntity, txnID, view, allocationErrKey(err))
}

func (s *Server) handleBankLinkPayment(w http.ResponseWriter, r *http.Request) {
	txnID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	entryID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("entry_id")), 10, 64)
	if err = bank.LinkPrepostedPayment(r.Context(), s.db, txnID, entryID, currentUserID(r)); err != nil {
		if errors.Is(err, bank.ErrTxnNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderBankAllocate(w, r, http.StatusUnprocessableEntity, txnID, bankAllocateView{}, allocationErrKey(err))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/bank/%d", txnID), http.StatusSeeOther)
}

// safeReturn accepts only local invoice and bank pages as redirect targets.
func safeReturn(raw, fallback string) string {
	for _, prefix := range []string{"/bank/", "/sales/", "/purchases/"} {
		if rest, ok := strings.CutPrefix(raw, prefix); ok {
			if _, err := strconv.ParseInt(rest, 10, 64); err == nil {
				return raw
			}
		}
	}
	return fallback
}

func (s *Server) handleAllocationUndo(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	lang := i18n.DetectLang(r)
	a, err := invoicing.GetAllocation(r.Context(), s.db, id)
	if errors.Is(err, invoicing.ErrAllocationNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.bankInternalError(w, r, err)
		return
	}
	fallback := "/bank"
	if a.BankTxnID != nil {
		fallback = fmt.Sprintf("/bank/%d", *a.BankTxnID)
	}
	back := safeReturn(strings.TrimSpace(r.FormValue("return")), fallback)
	_, err = bank.UndoAllocation(r.Context(), s.db, id, strings.TrimSpace(r.FormValue("date")), currentUserID(r), r.FormValue("reason"))
	if err != nil {
		key := allocationErrKey(err)
		switch {
		case a.BankTxnID != nil && strings.HasPrefix(back, "/bank/"):
			s.renderBankAllocate(w, r, http.StatusUnprocessableEntity, *a.BankTxnID, bankAllocateView{}, key)
		case strings.HasPrefix(back, "/sales/"):
			s.renderSalesDetail(w, r, http.StatusUnprocessableEntity, firstInvoice(a), key)
		case strings.HasPrefix(back, "/purchases/"):
			s.renderPurchaseDetail(w, r, http.StatusUnprocessableEntity, firstInvoice(a), key)
		default:
			http.Error(w, i18n.T(lang, key), http.StatusUnprocessableEntity)
		}
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func firstInvoice(a invoicing.Allocation) int64 {
	for _, l := range a.Lines {
		if l.InvoiceID != nil {
			return *l.InvoiceID
		}
	}
	return 0
}

// manualPaymentAmount parses an optional partial amount: ok=false means pay in full.
func manualPaymentAmount(r *http.Request) (int64, bool, error) {
	raw := strings.TrimSpace(r.FormValue("amount"))
	if raw == "" {
		return 0, false, nil
	}
	cents, err := money.ParseEUR(raw)
	if err != nil || cents <= 0 {
		return 0, true, invoicing.ErrAllocationInvalid
	}
	return cents, true, nil
}
