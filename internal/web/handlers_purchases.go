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
	Drafts       []invoicing.PurchaseDraft
	StatusFilter string
	Today        string
}

type purchaseLineForm struct {
	Description   string
	AccountID     int64
	Unit          string
	Qty           string
	UnitPrice     string
	VATRateBP     int
	VATCode       string
	ExemptGrounds string
}

type purchasesFormView struct {
	baseView
	Draft           invoicing.PurchaseDraft
	Suppliers       []invoicing.Contact
	ExpenseAccounts []ledger.AccountWithBalance
	Products        []invoicing.Product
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
	// Import is the invoice import behind the draft, if any.
	Import *invoicing.PurchaseImport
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
	// Payments lists applied and undone payments, oldest first.
	Payments []invoicing.InvoicePayment
	// Import is the reviewed invoice import the purchase was posted from, if any.
	Import *invoicing.PurchaseImport
}

func (s *Server) handlePurchasesList(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	invs, err := invoicing.ListPurchaseInvoices(r.Context(), s.db, statusFilter)
	if err != nil {
		slog.Error("list purchase invoices", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	drafts, err := invoicing.PurchaseDrafts(r.Context(), s.db, *currentUserID(r))
	if err != nil {
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), 500)
		return
	}
	s.render(w, r, http.StatusOK, "purchases_list.html", purchasesListView{
		Drafts:       drafts,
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
		if p.VoucherID == nil {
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
	v := s.buildPurchasesFormView(r)
	if raw := r.URL.Query().Get("draft_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		v.Draft, err = invoicing.GetPurchaseDraft(r.Context(), s.db, id, *currentUserID(r))
		if err != nil || v.Draft.Status == "archived" || v.Draft.InvoiceID != 0 {
			http.NotFound(w, r)
			return
		}
		imp, impErr := invoicing.GetPurchaseImport(r.Context(), s.db, id, *currentUserID(r))
		switch {
		case impErr == nil:
			prefillFromImport(&v, imp)
		case !errors.Is(impErr, invoicing.ErrImportNotFound):
			slog.Error("load purchase import", "error", impErr)
		}
	}
	s.render(w, r, http.StatusOK, "purchases_form.html", v)
}

func (s *Server) handlePurchasesCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.upload"), http.StatusUnprocessableEntity)
		return
	}
	in, lineForms, parseErr := parsePurchaseForm(r)
	userID := currentUserID(r)
	in.Store = s.fileStore
	if raw := r.FormValue("draft_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 0 {
			http.Error(w, i18n.T(i18n.DetectLang(r), "purchases.stale"), http.StatusUnprocessableEntity)
			return
		}
		in.DraftID = id
	}
	if raw := r.FormValue("revision"); raw != "" {
		rev, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || rev < 0 {
			http.Error(w, i18n.T(i18n.DetectLang(r), "purchases.stale"), http.StatusUnprocessableEntity)
			return
		}
		in.Revision = rev
	}
	in.OverrideType = r.FormValue("override_type")
	in.OverrideReference = r.FormValue("override_reference")
	in.OverrideReason = r.FormValue("override_reason")
	render := func(key string) {
		view := s.buildPurchasesFormViewFromInput(r, in, lineForms, key)
		if in.DraftID != 0 {
			var err error
			view.Draft, err = invoicing.GetPurchaseDraft(r.Context(), s.db, in.DraftID, *userID)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			if imp, impErr := invoicing.GetPurchaseImport(r.Context(), s.db, in.DraftID, *userID); impErr == nil {
				view.Import = &imp
			}
		}
		view.Draft.OverrideType = in.OverrideType
		view.Draft.OverrideReference = in.OverrideReference
		view.Draft.OverrideReason = in.OverrideReason
		status := http.StatusOK
		if key != "" {
			status = http.StatusUnprocessableEntity
		}
		s.render(w, r, status, "purchases_form.html", view)
	}
	var uploads []files.Upload
	if r.MultipartForm != nil {
		for _, header := range r.MultipartForm.File["receipt"] {
			f, err := header.Open()
			if err != nil {
				render("err.upload")
				return
			}
			defer f.Close()
			uploads = append(uploads, files.Upload{Reader: f, Filename: header.Filename, SharedDocumentReason: r.FormValue("shared_document_reason")})
		}
	}
	action := r.FormValue("action")
	var err error
	switch {
	case len(uploads) > 0 || action == "start" || action == "upload":
		if len(uploads) == 0 && action != "start" {
			render("err.upload")
			return
		}
		var draftID int64
		draftID, err = invoicing.StagePurchase(r.Context(), s.db, s.fileStore, in.DraftID, *userID, uploads)
		if err == nil {
			in.DraftID = draftID
			render("")
			return
		}
	case action == "archive":
		err = invoicing.ArchivePurchaseDraft(r.Context(), s.db, in.DraftID, *userID)
		if err == nil {
			http.Redirect(w, r, "/purchases", http.StatusSeeOther)
			return
		}
	case r.FormValue("verify") != "" || r.FormValue("remove") != "":
		raw := r.FormValue("verify")
		remove := raw == ""
		if remove {
			raw = r.FormValue("remove")
		}
		voucherID, convErr := strconv.ParseInt(raw, 10, 64)
		if convErr != nil || voucherID <= 0 {
			render("purchases.stale")
			return
		}
		err = invoicing.ReviewPurchaseDocument(r.Context(), s.db, s.fileStore, in.DraftID, voucherID, *userID, remove)
		if err == nil {
			render("")
			return
		}
	case action == "post" || action == "":
		if parseErr != nil {
			render("purchases.err_invalid")
			return
		}
		var id int64
		id, err = invoicing.CreatePurchaseInvoice(r.Context(), s.db, in, userID)
		if err == nil {
			http.Redirect(w, r, fmt.Sprintf("/purchases/%d", id), http.StatusSeeOther)
			return
		}
	default:
		render("purchases.err_invalid")
		return
	}
	render(purchaseErrorKey(err))
}

func purchaseErrorKey(err error) string {
	if k := importErrorKey(err); k != "" {
		return k
	}
	switch {
	case errors.Is(err, files.ErrDuplicate):
		return "purchases.duplicate"
	case errors.Is(err, files.ErrIntegrity):
		return "purchases.integrity"
	case errors.Is(err, invoicing.ErrEvidenceRequired):
		return "purchases.required"
	case errors.Is(err, invoicing.ErrEvidenceOverride):
		return "purchases.exception_hint"
	case errors.Is(err, invoicing.ErrEvidenceStale), errors.Is(err, invoicing.ErrInvalidStatusTransition):
		return "purchases.stale"
	case errors.Is(err, files.ErrEmptyFile), errors.Is(err, files.ErrUnsupportedType), errors.Is(err, files.ErrFileTooLarge):
		return "err.upload"
	}
	if k := taxErrKey(err); k != "" {
		return k
	}
	if k := lockErrKey(err); k != "" {
		return k
	}
	slog.Warn("purchase not saved", "error", err)
	return "purchases.err_invalid"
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

	if err := invoicing.AttachLegacyReceipt(r.Context(), s.db, s.fileStore, id, files.Upload{Reader: f, Filename: header.Filename}, currentUserID(r)); err != nil {
		s.renderPurchaseDetail(w, r, http.StatusUnprocessableEntity, id, purchaseErrorKey(err))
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
	amount, partial, err := manualPaymentAmount(r)
	if err == nil {
		if partial {
			_, err = invoicing.RecordManualPayment(r.Context(), s.db, invoicing.AllocationInput{Direction: invoicing.DirectionPurchase, Date: payDate,
				Invoices: []invoicing.AllocationInvoice{{InvoiceID: id, AmountCents: amount}}}, currentUserID(r))
		} else {
			_, err = invoicing.MarkPurchasePaid(r.Context(), s.db, id, payDate, currentUserID(r))
		}
	}
	if err != nil {
		if errors.Is(err, invoicing.ErrPurchaseInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_transition"
		if k := lockErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrInvalidDate) {
			errKey = "purchases.err_invalid"
		} else if errors.Is(err, invoicing.ErrOverAllocation) || errors.Is(err, invoicing.ErrAllocationInvalid) {
			errKey = allocationErrKey(err)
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
		} else if k := controlErrKey(err); k != "" {
			errKey = k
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
	if inv.VoucherID != nil && inv.DraftID == 0 {
		if v, vErr := files.GetVoucher(r.Context(), s.db, *inv.VoucherID); vErr == nil {
			voucher = &v
		}
	}
	payments, err := invoicing.ListInvoicePayments(r.Context(), s.db, invoicing.DirectionPurchase, inv.ID)
	if err != nil {
		slog.Error("list purchase payments", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	imp, err := invoicing.PurchaseImportForInvoice(r.Context(), s.db, inv.ID)
	if err != nil {
		slog.Error("load purchase import provenance", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	view := purchaseDetailView{
		Import:   imp,
		baseView: s.newBaseView(r, "purchases.detail_title", "purchases"),
		Invoice:  inv,
		Voucher:  voucher,
		Today:    todayISO(),
		Payments: payments,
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

	// Purchases default to the standard rate even when the buyer is not VAT-liable:
	// the supplier's VAT is then recorded as part of the cost, never dropped.
	defaultRate := rates.VATStandardBP

	return purchasesFormView{
		baseView:        s.newBaseView(r, "purchases.new", "purchases"),
		Suppliers:       suppliers,
		ExpenseAccounts: expAccounts,
		Products:        s.invoiceProducts(r, true),
		Calendar:        comp.Calendar(),
		Date:            todayISO(),
		DueDate:         defaultDueDateISO(),
		VATTreatment:    tax.TreatmentDomestic,
		PriceBasis:      invoicing.PriceBasisNet,
		DeductiblePct:   "100",
		Lines: []purchaseLineForm{
			{Qty: "1", VATRateBP: defaultRate},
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
		slog.Error("load purchase accounts", "error", err)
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
	units := r.Form["line_unit"]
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
		var unit string
		if i < len(units) {
			unit = strings.TrimSpace(units[i])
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
			Unit:          unit,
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
			Unit:           unit,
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
