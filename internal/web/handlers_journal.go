package web

import (
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type journalListView struct {
	baseView
	Entries      []ledger.EntrySummary
	Accounts     []ledger.AccountWithBalance
	TrialBalance ledger.TrialBalanceReport
	PeriodFilter string
	AccountID    int64
	QueryFilter  string
}

type journalLineForm struct {
	AccountID   int64
	Debit       string
	Credit      string
	Description string
	VATClass    string
	VATRateBP   int
	VATBase     string
}

type journalNewView struct {
	baseView
	SupportReference string
	Accounts         []ledger.AccountWithBalance
	Date             string
	Description      string
	Memo             string
	Lines            []journalLineForm
	VATClasses       []string
	Rates            []tax.VATRateOption
}

// RateSelect returns the rate options for one journal line on the entry date.
func (v journalNewView) RateSelect(bp int) rateSelectView {
	return rateSelectView{Lang: v.Lang, Selected: bp, TaxDate: v.Date, Rates: v.Rates}
}

type journalDetailView struct {
	baseView
	Detail      ledger.EntryDetail
	Explanation string
	Vouchers    []files.Voucher
	Today       string
	VATPostings []ledger.VATPosting
	VATClasses  []string
	Rates       []tax.VATRateOption
	// ManagedKey explains which source workflow corrects this entry.
	ManagedKey string
	// ManagedLink opens that workflow's page, when it has one.
	ManagedLink string
	// CanUndoPayment shows the payment undo form on payment and bank entries.
	CanUndoPayment bool
	// ReverseBlockKey names the lock that refuses a generic reversal.
	ReverseBlockKey string
}

// RateSelect returns the rate options valid on the entry date.
func (v journalDetailView) RateSelect(bp int) rateSelectView {
	return rateSelectView{Lang: v.Lang, Selected: bp, TaxDate: v.Detail.Date, Rates: v.Rates}
}

func (s *Server) handleJournalList(w http.ResponseWriter, r *http.Request) {
	period := strings.TrimSpace(r.URL.Query().Get("period"))
	accID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("account")), 10, 64)
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	entries, err := ledger.ListEntries(r.Context(), s.db, ledger.EntryFilter{
		Period:    period,
		AccountID: accID,
		Query:     q,
		Limit:     200,
	})
	if err != nil {
		slog.Error("list journal entries", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	accs, _ := ledger.ListAccounts(r.Context(), s.db, true)
	tb, _ := ledger.TrialBalance(r.Context(), s.db, "", "")

	s.render(w, r, http.StatusOK, "journal_list.html", journalListView{
		baseView:     s.newBaseView(r, "journal.title", "journal"),
		Entries:      entries,
		Accounts:     accs,
		TrialBalance: tb,
		PeriodFilter: period,
		AccountID:    accID,
		QueryFilter:  q,
	})
}

func (s *Server) handleJournalCSV(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	query := r.URL.Query()
	accID, _ := strconv.ParseInt(strings.TrimSpace(query.Get("account")), 10, 64)
	filter := ledger.EntryFilter{Period: query.Get("period"), AccountID: accID, Query: query.Get("q")}

	serveReportDownload(w, r, "text/csv; charset=utf-8", func(dst io.Writer) (string, error) {
		cw := csv.NewWriter(dst)
		cw.UseCRLF = true
		if err := cw.Write([]string{"entry_no", "date", "period", "description", "source_type", "account_code", "account_name", "debit_eur", "credit_eur", "line_description"}); err != nil {
			return "", err
		}
		err := ledger.WalkBookPostings(r.Context(), s.db, filter, false, func(p ledger.BookPosting) error {
			return cw.Write([]string{
				int64Str(p.Number),
				p.Date,
				p.Period,
				csvsafe.Cell(p.EntryDescription),
				csvsafe.Cell(p.SourceType),
				csvsafe.Cell(p.AccountCode),
				csvsafe.Cell(p.AccountName(lang)),
				money.FormatAmount(p.DebitCents, lang),
				money.FormatAmount(p.CreditCents, lang),
				csvsafe.Cell(p.Description),
			})
		})
		if err != nil {
			return "", err
		}
		cw.Flush()
		return "general-journal.csv", cw.Error()
	})
}

func (s *Server) handleJournalNew(w http.ResponseWriter, r *http.Request) {
	accs, _ := ledger.ListAccounts(r.Context(), s.db, false)
	s.render(w, r, http.StatusOK, "journal_new.html", journalNewView{
		baseView: s.newBaseView(r, "journal.new", "journal"),
		Accounts: accs,
		Date:     todayISO(),
		Lines: []journalLineForm{
			{},
			{},
		},
		VATClasses: ledger.VATClasses(),
		Rates:      tax.AllVATRates(),
	})
}

func (s *Server) handleJournalCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.upload"), http.StatusUnprocessableEntity)
		return
	}
	ref := strings.TrimSpace(r.FormValue("support_reference"))
	dateStr := strings.TrimSpace(r.FormValue("date"))
	desc := strings.TrimSpace(r.FormValue("description"))
	memo := strings.TrimSpace(r.FormValue("memo"))

	accs := r.Form["line_account_id"]
	debits := r.Form["line_debit"]
	credits := r.Form["line_credit"]
	lineDescs := r.Form["line_description"]
	vatClasses := r.Form["line_vat_class"]
	vatRates := r.Form["line_vat_rate_bp"]
	vatBases := r.Form["line_vat_base"]

	var lines []ledger.PostingInput
	var formLines []journalLineForm
	var parseErr error

	for i := 0; i < len(accs); i++ {
		accID, _ := strconv.ParseInt(strings.TrimSpace(accs[i]), 10, 64)
		dStr := ""
		if i < len(debits) {
			dStr = strings.TrimSpace(debits[i])
		}
		cStr := ""
		if i < len(credits) {
			cStr = strings.TrimSpace(credits[i])
		}
		lDesc := ""
		if i < len(lineDescs) {
			lDesc = strings.TrimSpace(lineDescs[i])
		}
		if accID == 0 && dStr == "" && cStr == "" {
			continue
		}
		lineVAT, vatForm, vatErr := parseJournalLineVAT(vatClasses, vatRates, vatBases, i)
		if vatErr != nil {
			parseErr = vatErr
		}
		formLines = append(formLines, journalLineForm{
			AccountID:   accID,
			Debit:       dStr,
			Credit:      cStr,
			Description: lDesc,
			VATClass:    vatForm.VATClass,
			VATRateBP:   vatForm.VATRateBP,
			VATBase:     vatForm.VATBase,
		})

		var dCents, cCents int64
		if dStr != "" {
			v, err := money.ParseEUR(dStr)
			if err != nil {
				parseErr = err
			}
			dCents = v
		}
		if cStr != "" {
			v, err := money.ParseEUR(cStr)
			if err != nil {
				parseErr = err
			}
			cCents = v
		}
		lines = append(lines, ledger.PostingInput{
			AccountID:   accID,
			DebitCents:  dCents,
			CreditCents: cCents,
			Description: lDesc,
			VAT:         lineVAT,
		})
	}

	renderErr := func(errKey string) {
		allAccs, _ := ledger.ListAccounts(r.Context(), s.db, false)
		if len(formLines) < 2 {
			for len(formLines) < 2 {
				formLines = append(formLines, journalLineForm{})
			}
		}
		v := journalNewView{
			baseView:         s.newBaseView(r, "journal.new", "journal"),
			Accounts:         allAccs,
			Date:             dateStr,
			Description:      desc,
			Memo:             memo,
			SupportReference: ref,
			Lines:            formLines,
			VATClasses:       ledger.VATClasses(),
			Rates:            tax.AllVATRates(),
		}
		v.ErrorMsg = i18n.T(i18n.DetectLang(r), errKey)
		s.render(w, r, http.StatusUnprocessableEntity, "journal_new.html", v)
	}

	if parseErr != nil {
		if k := taxErrKey(parseErr); k != "" {
			renderErr(k)
		} else {
			renderErr("journal.err_unbalanced")
		}
		return
	}

	receiptFile, receiptHeader, fileErr := r.FormFile("receipt")
	hasReceipt := fileErr == nil && receiptHeader != nil && receiptHeader.Filename != ""
	if fileErr != nil && !errors.Is(fileErr, http.ErrMissingFile) && !errors.Is(fileErr, http.ErrNotMultipart) {
		renderErr("err.upload")
		return
	}
	var upload *files.Upload
	if hasReceipt {
		defer receiptFile.Close()
		upload = &files.Upload{Reader: receiptFile, Filename: receiptHeader.Filename, SharedDocumentReason: r.FormValue("shared_document_reason")}
	}

	userID := currentUserID(r)
	entryID, err := s.writeJournalEntry(r, func(tx *sql.Tx) (int64, error) {
		return tax.PostManualEntry(r.Context(), tx, ledger.EntryInput{
			Date:             dateStr,
			Description:      desc,
			Memo:             memo,
			SourceType:       "manual",
			SupportReference: ref,
			SupportFile:      upload,
			Store:            s.fileStore,
			CreatedBy:        userID,
			Lines:            lines,
		})
	})
	if err != nil {
		if errors.Is(err, ledger.ErrSupportRequired) {
			renderErr("journal.voucher_warn")
			return
		}
		if errors.Is(err, files.ErrDuplicate) {
			renderErr("purchases.duplicate")
			return
		}
		if errors.Is(err, files.ErrUnsupportedType) || errors.Is(err, files.ErrFileTooLarge) || errors.Is(err, files.ErrEmptyFile) {
			renderErr("err.upload")
			return
		}
		if k := taxErrKey(err); k != "" {
			renderErr(k)
			return
		}
		if k := lockErrKey(err); k != "" {
			renderErr(k)
			return
		}
		renderErr("journal.err_unbalanced")
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/journal/%d", entryID), http.StatusSeeOther)
}

func (s *Server) handleJournalDetail(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderJournalDetail(w, r, http.StatusOK, id, "")
}

func (s *Server) handleJournalReverse(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	revDate := strings.TrimSpace(r.FormValue("reverse_date"))
	reason := strings.TrimSpace(r.FormValue("reason"))
	revID, err := s.writeJournalEntry(r, func(tx *sql.Tx) (int64, error) {
		return tax.ReverseEntry(r.Context(), tx, id, revDate, currentUserID(r), reason)
	})
	if err != nil {
		if errors.Is(err, ledger.ErrEntryNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "journal.err_unbalanced"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if k := controlErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrAlreadyReversed) {
			errKey = "sales.err_transition"
		}
		s.renderJournalDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/journal/%d", revID), http.StatusSeeOther)
}

// handleJournalUndoPayment is the source-aware correction for payment and bank
// entries: it reverses the entry, reopens the invoice and unmatches the bank row.
func (s *Server) handleJournalUndoPayment(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	date := strings.TrimSpace(r.FormValue("date"))
	reason := strings.TrimSpace(r.FormValue("reason"))
	revID, err := bank.UndoPayment(r.Context(), s.db, id, date, currentUserID(r), reason)
	if err != nil {
		if errors.Is(err, ledger.ErrEntryNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "journal.err_undo_payment"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if k := controlErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrAlreadyReversed) {
			errKey = "sales.err_transition"
		}
		s.renderJournalDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/journal/%d", revID), http.StatusSeeOther)
}

// managedCorrection fills the workflow hint, link and forms for managed entries.
func (s *Server) managedCorrection(r *http.Request, view *journalDetailView) {
	d := view.Detail
	if d.Workflow == "" || d.ReversedBy != nil {
		if d.ReverseBlock != nil {
			view.ReverseBlockKey = lockErrKey(d.ReverseBlock)
		}
		return
	}
	view.ManagedKey = workflowErrKey(d.Workflow)
	own := d.SourceType == d.OwnerSource
	switch d.Workflow {
	case ledger.WorkflowCreditNote:
		if d.OwnerSourceID != nil {
			view.ManagedLink = fmt.Sprintf("/sales/%d", *d.OwnerSourceID)
		}
	case ledger.WorkflowCreditNoteFinal:
		if d.OwnerSourceID != nil {
			view.ManagedLink = fmt.Sprintf("/credit-notes/%d", *d.OwnerSourceID)
		}
	case ledger.WorkflowPurchaseReversal:
		if d.OwnerSourceID != nil {
			view.ManagedLink = fmt.Sprintf("/purchases/%d", *d.OwnerSourceID)
		}
	case ledger.WorkflowPaymentUndo:
		view.CanUndoPayment = own
	case ledger.WorkflowDepreciationReversal:
		var year int
		if err := s.db.QueryRowContext(r.Context(), `SELECT fy_year FROM asset_depreciations WHERE journal_entry_id = ?`, d.ID).Scan(&year); err == nil {
			view.ManagedLink = fmt.Sprintf("/year-end/%d", year)
		} else {
			view.ManagedLink = "/year-end"
		}
	case ledger.WorkflowAccrualSchedule:
		if d.OwnerSourceID != nil {
			view.ManagedLink = fmt.Sprintf("/accruals#schedule-%d", *d.OwnerSourceID)
		}
	case ledger.WorkflowAssetDisposal:
		if d.OwnerSourceID != nil {
			view.ManagedLink = fmt.Sprintf("/assets?edit=%d", *d.OwnerSourceID)
		}
	case ledger.WorkflowClosingReopen:
		if d.OwnerSourceID != nil {
			view.ManagedLink = fmt.Sprintf("/year-end/%d", *d.OwnerSourceID)
		}
	case ledger.WorkflowIncomeTax:
		var year int
		if d.OwnerSourceID != nil && s.db.QueryRowContext(r.Context(), `SELECT fy_year FROM income_tax_postings WHERE id = ?`, *d.OwnerSourceID).Scan(&year) == nil {
			view.ManagedLink = fmt.Sprintf("/year-end/%d/income-tax", year)
		} else {
			view.ManagedLink = "/year-end"
		}
	case ledger.WorkflowVATReopen:
		var period string
		var revision int
		if d.OwnerSourceID != nil && s.db.QueryRowContext(r.Context(), `SELECT period, revision FROM vat_return_snapshots WHERE id = ?`, *d.OwnerSourceID).Scan(&period, &revision) == nil {
			view.ManagedLink = fmt.Sprintf("/vat/%s?revision=%d", period, revision)
		} else {
			view.ManagedLink = "/vat"
		}
	case ledger.WorkflowOpeningReplace:
		view.ManagedLink = "/opening"
	case ledger.WorkflowVATSettlementReverse:
		var period string
		if d.OwnerSourceID != nil && s.db.QueryRowContext(r.Context(), `SELECT period FROM vat_settlements WHERE id = ?`, *d.OwnerSourceID).Scan(&period) == nil {
			view.ManagedLink = "/vat/" + period + "#vat-settlement"
		} else {
			view.ManagedLink = "/vat"
		}
	}
}

func (s *Server) handleJournalVoucher(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	_ = r.ParseMultipartForm(maxMultipartMemory)
	f, header, fileErr := r.FormFile("receipt")
	if fileErr != nil || header == nil || header.Filename == "" {
		s.renderJournalDetail(w, r, http.StatusUnprocessableEntity, id, "err.upload")
		return
	}
	defer f.Close()

	detail, err := ledger.GetEntry(r.Context(), s.db, id)
	if err != nil {
		if errors.Is(err, ledger.ErrEntryNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	yr := time.Now().UTC().Year()
	if len(detail.Date) >= 4 {
		if py, convErr := strconv.Atoi(detail.Date[:4]); convErr == nil {
			yr = py
		}
	}
	upload := files.Upload{Reader: f, Filename: header.Filename, SharedDocumentReason: r.FormValue("shared_document_reason")}
	if _, err := files.SaveVoucherUpload(r.Context(), s.db, s.fileStore, &id, currentUserID(r), upload, yr); err != nil {
		key := "err.upload"
		if errors.Is(err, files.ErrDuplicate) {
			key = "purchases.duplicate"
		}
		s.renderJournalDetail(w, r, http.StatusUnprocessableEntity, id, key)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/journal/%d", id), http.StatusSeeOther)
}

func (s *Server) renderJournalDetail(w http.ResponseWriter, r *http.Request, status int, id int64, errKey string) {
	lang := i18n.DetectLang(r)
	detail, err := ledger.GetEntry(r.Context(), s.db, id)
	if err != nil {
		if errors.Is(err, ledger.ErrEntryNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("get journal entry", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	vouchers, _ := files.ListVouchersByEntry(r.Context(), s.db, id)
	vatPostings, err := ledger.ListEntryVATPostings(r.Context(), s.db, id)
	if err != nil {
		slog.Error("list entry VAT postings", "error", err)
	}
	view := journalDetailView{
		baseView:    s.newBaseView(r, "journal.detail_title", "journal"),
		Detail:      detail,
		Explanation: ledger.ExplainEntry(detail.Entry, detail.Postings, lang),
		Vouchers:    vouchers,
		Today:       todayISO(),
		VATPostings: vatPostings,
		VATClasses:  ledger.VATClasses(),
		Rates:       tax.AllVATRates(),
	}
	s.managedCorrection(r, &view)
	setPageContextSummary(&view.baseView, fmt.Sprintf("%s, %s", detail.Date, detail.Description))
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "journal_detail.html", view)
}

func (s *Server) writeJournalEntry(r *http.Request, write func(*sql.Tx) (int64, error)) (int64, error) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return 0, fmt.Errorf("begin manual entry: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := write(tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit manual entry: %w", err)
	}
	return id, nil
}

func parseJournalLineVAT(classes, rates, bases []string, i int) (*ledger.PostingVAT, journalLineForm, error) {
	at := func(list []string) string {
		if i < len(list) {
			return strings.TrimSpace(list[i])
		}
		return ""
	}
	form := journalLineForm{VATClass: at(classes), VATBase: at(bases)}
	if raw := at(rates); raw != "" {
		bp, err := strconv.Atoi(raw)
		if err != nil {
			return nil, form, fmt.Errorf("%w: %w", ledger.ErrVATClassification, err)
		}
		form.VATRateBP = bp
	}
	if form.VATClass == "" {
		if form.VATRateBP != 0 || form.VATBase != "" {
			return nil, form, ledger.ErrVATClassification
		}
		return nil, form, nil
	}
	v := &ledger.PostingVAT{Class: form.VATClass, RateBP: form.VATRateBP}
	if form.VATBase != "" {
		base, err := money.ParseEUR(form.VATBase)
		if err != nil {
			return nil, form, fmt.Errorf("%w: %w", ledger.ErrVATClassification, err)
		}
		v.BaseCents = base
	}
	return v, form, nil
}

func (s *Server) handleJournalVATClassify(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	postingID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("posting_id")), 10, 64)
	if err != nil || postingID <= 0 {
		s.renderJournalDetail(w, r, http.StatusUnprocessableEntity, id, "vat.err_classification")
		return
	}
	postings, err := ledger.ListEntryVATPostings(r.Context(), s.db, id)
	if err != nil {
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	found := false
	for _, p := range postings {
		found = found || p.PostingID == postingID
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	v, _, parseErr := parseJournalLineVAT([]string{r.FormValue("vat_class")}, []string{r.FormValue("vat_rate_bp")}, []string{r.FormValue("vat_base")}, 0)
	if parseErr != nil || v == nil {
		s.renderJournalDetail(w, r, http.StatusUnprocessableEntity, id, "vat.err_classification")
		return
	}
	v.Note = strings.TrimSpace(r.FormValue("vat_note"))
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := tax.ClassifyVATPosting(r.Context(), tx, postingID, *v, currentUserID(r)); err != nil {
		// Release the single SQLite connection before rendering reads.
		_ = tx.Rollback()
		errKey := taxErrKey(err)
		if k := lockErrKey(err); k != "" {
			errKey = k
		} else if errKey == "" {
			errKey = "vat.err_classification"
		}
		s.renderJournalDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/journal/%d", id), http.StatusSeeOther)
}
