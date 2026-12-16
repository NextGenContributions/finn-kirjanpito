package web

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type purchasesListView struct {
	baseView
	Invoices     []invoicing.PurchaseInvoice
	StatusFilter string
	Today        string
}

type purchaseLineForm struct {
	Description   string
	AccountID     int64
	Qty           string
	UnitPrice     string
	VATRateBP     int
	VATCode       string
	ExemptGrounds string
}

type purchasesFormView struct {
	baseView
	Suppliers       []invoicing.Contact
	ExpenseAccounts []ledger.AccountWithBalance
	Calendar        tax.Calendar
	ContactID       int64
	SupplierName    string
	InvoiceRef      string
	Date            string
	VATDate         string
	DueDate         string
	VATTreatment    string
	PriceBasis      string
	ExemptGrounds   string
	DeductiblePct   string
	ReceiptTotal    string
	ReceiptVAT      string
	Lines           []purchaseLineForm
	VAT             vatChoices
}

func (v purchasesFormView) taxDate() string {
	if v.VATDate != "" {
		return v.VATDate
	}
	return v.Date
}

// VATFields returns the partial view for the purchase VAT fields.
func (v purchasesFormView) VATFields(prefix string) vatFieldsView {
	return vatFieldsView{Lang: v.Lang, Prefix: prefix, Direction: "purchases", VATTreatment: v.VATTreatment,
		VATDate: v.VATDate, PriceBasis: v.PriceBasis, ExemptGrounds: v.ExemptGrounds, DeductiblePct: v.DeductiblePct,
		ReceiptTotal: v.ReceiptTotal, ReceiptVAT: v.ReceiptVAT, VAT: v.VAT}
}

// RateSelect returns the rate options for one purchase line.
func (v purchasesFormView) RateSelect(bp int) rateSelectView {
	return rateSelectView{Lang: v.Lang, Selected: bp, TaxDate: v.taxDate(), Rates: v.VAT.AllRates}
}

// LineCodeSelect returns the line VAT code options for one purchase line.
func (v purchasesFormView) LineCodeSelect(code, grounds string) lineCodeSelectView {
	return lineCodeSelectView{Lang: v.Lang, Selected: code, Codes: v.VAT.LineCodes, Grounds: grounds, ExemptGrounds: v.VAT.ExemptGrounds}
}

type purchaseDetailView struct {
	baseView
	Invoice invoicing.PurchaseInvoiceDetail
	Voucher *files.Voucher
	Today   string
}

func (s *Server) handlePurchasesList(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	invs, err := invoicing.ListPurchaseInvoices(r.Context(), s.db, statusFilter)
	if err != nil {
		slog.Error("list purchase invoices", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, http.StatusOK, "purchases_list.html", purchasesListView{
		baseView:     s.newBaseView(r, "purchases.title", "purchases"),
		Invoices:     invs,
		StatusFilter: statusFilter,
		Today:        todayISO(),
	})
}

func (s *Server) handlePurchasesCSV(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	invs, err := invoicing.ListPurchaseInvoices(r.Context(), s.db, strings.TrimSpace(r.URL.Query().Get("status")))
	if err != nil {
		slog.Error("export purchases csv", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"id", "date", "due_date", "supplier", "invoice_ref", "vat_treatment", "status", "receipt_attached", "net_eur", "vat_eur", "gross_eur"})
	for _, p := range invs {
		hasRec := "yes"
		if p.MissingReceipt() {
			hasRec = "no"
		}
		_ = cw.Write([]string{
			int64Str(p.ID), p.Date, p.DueDate, csvsafe.Cell(p.SupplierName), csvsafe.Cell(p.InvoiceRef),
			csvsafe.Cell(p.VATTreatment), csvsafe.Cell(p.Status), hasRec,
			money.FormatAmount(p.TotalNetCents, lang),
			money.FormatAmount(p.TotalVATCents, lang),
			money.FormatAmount(p.TotalGrossCents, lang),
		})
	}
	cw.Flush()
	writeCSVDownload(w, "purchase-invoices.csv", buf.Bytes())
}

func (s *Server) handlePurchasesNew(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "purchases_form.html", s.buildPurchasesFormView(r))
}

func (s *Server) handlePurchasesCreate(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseMultipartForm(maxMultipartMemory)
	in, lineForms, parseErr := parsePurchaseForm(r)
	if parseErr != nil {
		view := s.buildPurchasesFormViewFromInput(r, in, lineForms, "purchases.err_invalid")
		s.render(w, r, http.StatusUnprocessableEntity, "purchases_form.html", view)
		return
	}

	// Validate receipt file before creating invoice if one was provided.
	receiptFile, receiptHeader, fileErr := r.FormFile("receipt")
	hasReceipt := fileErr == nil && receiptHeader != nil && receiptHeader.Filename != ""
	if fileErr != nil && !errors.Is(fileErr, http.ErrMissingFile) && !errors.Is(fileErr, http.ErrNotMultipart) {
		view := s.buildPurchasesFormViewFromInput(r, in, lineForms, "err.upload")
		s.render(w, r, http.StatusUnprocessableEntity, "purchases_form.html", view)
		return
	}
	if hasReceipt {
		defer receiptFile.Close()
	}

	userID := currentUserID(r)
	id, err := invoicing.CreatePurchaseInvoice(r.Context(), s.db, in, userID)
	if err != nil {
		errKey := "purchases.err_invalid"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrPeriodLocked) {
			errKey = "journal.err_locked"
		}
		view := s.buildPurchasesFormViewFromInput(r, in, lineForms, errKey)
		s.render(w, r, http.StatusUnprocessableEntity, "purchases_form.html", view)
		return
	}

	if hasReceipt {
		inv, _ := invoicing.GetPurchaseInvoice(r.Context(), s.db, id)
		yr := time.Now().UTC().Year()
		if len(inv.Date) >= 4 {
			if parsedY, convErr := strconv.Atoi(inv.Date[:4]); convErr == nil {
				yr = parsedY
			}
		}
		v, saveErr := files.SaveVoucher(r.Context(), s.db, s.fileStore, inv.JournalEntryID, userID, receiptFile, receiptHeader.Filename, yr)
		if saveErr != nil {
			// Purchase was created; redirect to detail with warning or render detail with error.
			s.renderPurchaseDetail(w, r, http.StatusUnprocessableEntity, id, "err.upload")
			return
		}
		if attachErr := invoicing.AttachPurchaseVoucher(r.Context(), s.db, id, v.ID, userID); attachErr != nil {
			slog.Error("attach purchase voucher", "error", attachErr)
		}
	}

	http.Redirect(w, r, fmt.Sprintf("/purchases/%d", id), http.StatusSeeOther)
}

func (s *Server) handlePurchasesDetail(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderPurchaseDetail(w, r, http.StatusOK, id, "")
}

func (s *Server) handlePurchasesVoucher(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	_ = r.ParseMultipartForm(maxMultipartMemory)
	f, header, fileErr := r.FormFile("receipt")
	if fileErr != nil || header == nil || header.Filename == "" {
		s.renderPurchaseDetail(w, r, http.StatusUnprocessableEntity, id, "err.upload")
		return
	}
	defer f.Close()

	inv, err := invoicing.GetPurchaseInvoice(r.Context(), s.db, id)
	if err != nil {
		if errors.Is(err, invoicing.ErrPurchaseInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}

	yr := time.Now().UTC().Year()
	if len(inv.Date) >= 4 {
		if parsedY, convErr := strconv.Atoi(inv.Date[:4]); convErr == nil {
			yr = parsedY
		}
	}
	userID := currentUserID(r)
	v, err := files.SaveVoucher(r.Context(), s.db, s.fileStore, inv.JournalEntryID, userID, f, header.Filename, yr)
	if err != nil {
		s.renderPurchaseDetail(w, r, http.StatusUnprocessableEntity, id, "err.upload")
		return
	}
	if err := invoicing.AttachPurchaseVoucher(r.Context(), s.db, id, v.ID, userID); err != nil {
		slog.Error("attach purchase voucher", "error", err)
		s.renderPurchaseDetail(w, r, http.StatusInternalServerError, id, "err.internal")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/purchases/%d", id), http.StatusSeeOther)
}

func (s *Server) handlePurchasesPay(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	payDate := strings.TrimSpace(r.FormValue("pay_date"))
	if payDate == "" {
		payDate = todayISO()
	}
	if _, err := invoicing.MarkPurchasePaid(r.Context(), s.db, id, payDate, currentUserID(r)); err != nil {
		if errors.Is(err, invoicing.ErrPurchaseInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_transition"
		if errors.Is(err, ledger.ErrPeriodLocked) {
			errKey = "journal.err_locked"
		} else if errors.Is(err, ledger.ErrInvalidDate) {
			errKey = "purchases.err_invalid"
		}
		s.renderPurchaseDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/purchases/%d", id), http.StatusSeeOther)
}

func (s *Server) handlePurchasesReverse(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	revDate := strings.TrimSpace(r.FormValue("reverse_date"))
	reason := strings.TrimSpace(r.FormValue("reason"))
	if _, err := invoicing.ReversePurchaseInvoice(r.Context(), s.db, id, revDate, currentUserID(r), reason); err != nil {
		if errors.Is(err, invoicing.ErrPurchaseInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_transition"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrPeriodLocked) {
			errKey = "journal.err_locked"
		}
		s.renderPurchaseDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/purchases/%d", id), http.StatusSeeOther)
}

func (s *Server) renderPurchaseDetail(w http.ResponseWriter, r *http.Request, status int, id int64, errKey string) {
	lang := i18n.DetectLang(r)
	inv, err := invoicing.GetPurchaseInvoice(r.Context(), s.db, id)
	if err != nil {
		if errors.Is(err, invoicing.ErrPurchaseInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	var voucher *files.Voucher
	if inv.VoucherID != nil {
		if v, vErr := files.GetVoucher(r.Context(), s.db, *inv.VoucherID); vErr == nil {
			voucher = &v
		}
	}
	view := purchaseDetailView{
		baseView: s.newBaseView(r, "purchases.detail_title", "purchases"),
		Invoice:  inv,
		Voucher:  voucher,
		Today:    todayISO(),
	}
	setPageContextSummary(&view.baseView, fmt.Sprintf("%s, %s, status=%s, gross=%s", inv.InvoiceRef, inv.SupplierName, inv.Status, money.FormatEUR(inv.TotalGrossCents, lang)))
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "purchases_detail.html", view)
}

func (s *Server) buildPurchasesFormView(r *http.Request) purchasesFormView {
	rates := tax.CurrentRates(time.Now().UTC())
	comp, _ := invoicing.LoadCompanyProfile(r.Context(), s.db)
	suppliers, _ := invoicing.ListContacts(r.Context(), s.db, "supplier")
	expAccounts := s.loadExpenseAndAssetAccounts(r)

	var defaultAccID int64
	for _, a := range expAccounts {
		if a.Code == "6100" || a.Code == "6000" {
			defaultAccID = a.ID
			break
		}
	}
	if defaultAccID == 0 && len(expAccounts) > 0 {
		defaultAccID = expAccounts[0].ID
	}

	// Purchases default to the standard rate even when the buyer is not VAT-liable:
	// the supplier's VAT is then recorded as part of the cost, never dropped.
	defaultRate := rates.VATStandardBP

	return purchasesFormView{
		baseView:        s.newBaseView(r, "purchases.new", "purchases"),
		Suppliers:       suppliers,
		ExpenseAccounts: expAccounts,
		Calendar:        comp.Calendar(),
		Date:            todayISO(),
		DueDate:         defaultDueDateISO(),
		VATTreatment:    tax.TreatmentDomestic,
		PriceBasis:      invoicing.PriceBasisNet,
		DeductiblePct:   "100",
		Lines: []purchaseLineForm{
			{AccountID: defaultAccID, Qty: "1", VATRateBP: defaultRate},
		},
		VAT: newVATChoices(true),
	}
}

func (s *Server) buildPurchasesFormViewFromInput(r *http.Request, in invoicing.PurchaseInvoiceInput, lines []purchaseLineForm, errKey string) purchasesFormView {
	v := s.buildPurchasesFormView(r)
	if in.ContactID != nil {
		v.ContactID = *in.ContactID
	}
	v.SupplierName = in.SupplierName
	v.InvoiceRef = in.InvoiceRef
	v.Date = in.Date
	v.VATDate = in.VATDate
	v.DueDate = in.DueDate
	v.VATTreatment = in.VATTreatment
	v.ExemptGrounds = in.ExemptGrounds
	if in.PriceBasis != "" {
		v.PriceBasis = in.PriceBasis
	}
	v.DeductiblePct = strings.TrimSpace(r.FormValue("deductible_pct"))
	v.ReceiptTotal = strings.TrimSpace(r.FormValue("receipt_total"))
	v.ReceiptVAT = strings.TrimSpace(r.FormValue("receipt_vat"))
	if len(lines) > 0 {
		v.Lines = lines
	}
	if errKey != "" {
		v.ErrorMsg = i18n.T(i18n.DetectLang(r), errKey)
	}
	return v
}

func (s *Server) loadExpenseAndAssetAccounts(r *http.Request) []ledger.AccountWithBalance {
	all, err := ledger.ListAccounts(r.Context(), s.db, false)
	if err != nil {
		return nil
	}
	var out []ledger.AccountWithBalance
	for _, a := range all {
		if ledger.CheckCostAccount(a.Account) == nil {
			out = append(out, a)
		}
	}
	return out
}

func parsePurchaseForm(r *http.Request) (invoicing.PurchaseInvoiceInput, []purchaseLineForm, error) {
	var contactID *int64
	if rawCID := strings.TrimSpace(r.FormValue("contact_id")); rawCID != "" {
		if cid, err := strconv.ParseInt(rawCID, 10, 64); err == nil && cid > 0 {
			contactID = &cid
		}
	}
	in := invoicing.PurchaseInvoiceInput{
		ContactID:     contactID,
		SupplierName:  strings.TrimSpace(r.FormValue("supplier_name")),
		InvoiceRef:    strings.TrimSpace(r.FormValue("invoice_ref")),
		Date:          strings.TrimSpace(r.FormValue("date")),
		DueDate:       strings.TrimSpace(r.FormValue("due_date")),
		VATTreatment:  strings.TrimSpace(r.FormValue("vat_treatment")),
		VATDate:       strings.TrimSpace(r.FormValue("vat_date")),
		PriceBasis:    strings.TrimSpace(r.FormValue("price_basis")),
		ExemptGrounds: strings.TrimSpace(r.FormValue("exempt_grounds")),
	}

	descs := r.Form["line_description"]
	accs := r.Form["line_account_id"]
	qtys := r.Form["line_qty"]
	prices := r.Form["line_unit_price"]
	rates := r.Form["line_vat_rate_bp"]
	codes := r.Form["line_vat_code"]
	grounds := r.Form["line_exempt_grounds"]

	var lineForms []purchaseLineForm
	var parseErr error
	var err error
	if in.DeductiblePctBP, err = parsePercentBP(r.FormValue("deductible_pct")); err != nil {
		parseErr = err
	}
	if in.ExpectedGrossCents, err = parseOptionalEUR(r.FormValue("receipt_total")); err != nil {
		parseErr = err
	}
	if in.ExpectedVATCents, err = parseOptionalEUR(r.FormValue("receipt_vat")); err != nil {
		parseErr = err
	}
	for i := 0; i < len(descs); i++ {
		desc := strings.TrimSpace(descs[i])
		var accID int64
		if i < len(accs) {
			accID, _ = strconv.ParseInt(strings.TrimSpace(accs[i]), 10, 64)
		}
		qtyStr := ""
		if i < len(qtys) {
			qtyStr = strings.TrimSpace(qtys[i])
		}
		priceStr := ""
		if i < len(prices) {
			priceStr = strings.TrimSpace(prices[i])
		}
		var bp int
		if i < len(rates) {
			parsedBP, convErr := strconv.Atoi(strings.TrimSpace(rates[i]))
			if convErr != nil {
				parseErr = convErr
			}
			bp = parsedBP
		}
		code := ""
		if i < len(codes) {
			code = strings.TrimSpace(codes[i])
		}
		lineGrounds := ""
		if i < len(grounds) {
			lineGrounds = strings.TrimSpace(grounds[i])
		}
		if desc == "" && priceStr == "" {
			continue
		}
		lineForms = append(lineForms, purchaseLineForm{
			Description:   desc,
			AccountID:     accID,
			Qty:           qtyStr,
			UnitPrice:     priceStr,
			VATRateBP:     bp,
			VATCode:       code,
			ExemptGrounds: lineGrounds,
		})
		qtyMilli, err := invoicing.ParseQtyMilli(qtyStr)
		if err != nil {
			parseErr = err
		}
		unitCents, err := money.ParseEUR(priceStr)
		if err != nil {
			parseErr = err
		}
		in.Lines = append(in.Lines, invoicing.PurchaseLineInput{
			Description:    desc,
			AccountID:      accID,
			QtyMilli:       qtyMilli,
			UnitPriceCents: unitCents,
			VATRateBP:      bp,
			VATCode:        code,
			ExemptGrounds:  lineGrounds,
		})
	}
	if len(in.Lines) == 0 && parseErr == nil {
		parseErr = invoicing.ErrInvalidPurchaseInvoice
	}
	return in, lineForms, parseErr
}
