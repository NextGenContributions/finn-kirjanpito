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
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type salesListView struct {
	baseView
	Invoices     []invoicing.SalesInvoice
	StatusFilter string
	Today        string
}

type salesLineForm struct {
	Description   string
	Qty           string
	UnitPrice     string
	VATRateBP     int
	VATCode       string
	ExemptGrounds string
}

type salesFormView struct {
	baseView
	InvoiceID     int64
	IsEdit        bool
	Customers     []invoicing.Contact
	Calendar      tax.Calendar
	ContactID     int64
	CustomerName  string
	Date          string
	VATDate       string
	DueDate       string
	VATTreatment  string
	PriceBasis    string
	ExemptGrounds string
	ReceiptTotal  string
	ReceiptVAT    string
	Notes         string
	Lines         []salesLineForm
	VAT           vatChoices
}

// TaxDate is the date rate options are filtered by: the tax point, else the invoice date.
func (v salesFormView) TaxDate() string {
	if v.VATDate != "" {
		return v.VATDate
	}
	return v.Date
}

type salesDetailView struct {
	baseView
	Invoice   invoicing.SalesInvoiceDetail
	Company   invoicing.CompanyProfile
	Customers []invoicing.Contact
	Today     string
	DraftForm salesFormView
}

func (s *Server) handleSalesList(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	invs, err := invoicing.ListSalesInvoices(r.Context(), s.db, statusFilter)
	if err != nil {
		slog.Error("list sales invoices", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, http.StatusOK, "sales_list.html", salesListView{
		baseView:     s.newBaseView(r, "sales.title", "sales"),
		Invoices:     invs,
		StatusFilter: statusFilter,
		Today:        todayISO(),
	})
}

func (s *Server) handleSalesCSV(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	invs, err := invoicing.ListSalesInvoices(r.Context(), s.db, strings.TrimSpace(r.URL.Query().Get("status")))
	if err != nil {
		slog.Error("export sales csv", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"number", "date", "due_date", "customer", "vat_treatment", "status", "net_eur", "vat_eur", "gross_eur"})
	for _, inv := range invs {
		num := inv.Number
		if num == "" {
			num = "DRAFT-" + int64Str(inv.ID)
		}
		_ = cw.Write([]string{
			csvsafe.Cell(num), inv.Date, inv.DueDate, csvsafe.Cell(inv.CustomerName),
			csvsafe.Cell(inv.VATTreatment), csvsafe.Cell(inv.Status),
			money.FormatAmount(inv.TotalNetCents, lang),
			money.FormatAmount(inv.TotalVATCents, lang),
			money.FormatAmount(inv.TotalGrossCents, lang),
		})
	}
	cw.Flush()
	writeCSVDownload(w, "sales-invoices.csv", buf.Bytes())
}

func (s *Server) handleSalesNew(w http.ResponseWriter, r *http.Request) {
	view := s.buildSalesFormView(r, 0, false)
	s.render(w, r, http.StatusOK, "sales_form.html", view)
}

func (s *Server) handleSalesCreate(w http.ResponseWriter, r *http.Request) {
	in, lineForms, parseErr := parseSalesForm(r)
	if parseErr != nil {
		view := s.buildSalesFormViewFromInput(r, 0, false, in, lineForms, "sales.err_invalid")
		s.render(w, r, http.StatusUnprocessableEntity, "sales_form.html", view)
		return
	}
	id, err := invoicing.CreateSalesDraft(r.Context(), s.db, in, currentUserID(r))
	if err != nil {
		errKey := "sales.err_invalid"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, invoicing.ErrEUCustomerVATNumberRequired) {
			errKey = "sales.err_eu_vat_number"
		}
		view := s.buildSalesFormViewFromInput(r, 0, false, in, lineForms, errKey)
		s.render(w, r, http.StatusUnprocessableEntity, "sales_form.html", view)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sales/%d", id), http.StatusSeeOther)
}

func (s *Server) handleSalesDetail(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderSalesDetail(w, r, http.StatusOK, id, "")
}

func (s *Server) handleSalesUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in, lineForms, parseErr := parseSalesForm(r)
	if parseErr != nil {
		view := s.buildSalesFormViewFromInput(r, id, true, in, lineForms, "sales.err_invalid")
		s.render(w, r, http.StatusUnprocessableEntity, "sales_form.html", view)
		return
	}
	if err := invoicing.UpdateSalesDraft(r.Context(), s.db, id, in, currentUserID(r)); err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_invalid"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, invoicing.ErrEUCustomerVATNumberRequired) {
			errKey = "sales.err_eu_vat_number"
		} else if errors.Is(err, invoicing.ErrInvalidStatusTransition) {
			errKey = "sales.err_transition"
		}
		view := s.buildSalesFormViewFromInput(r, id, true, in, lineForms, errKey)
		s.render(w, r, http.StatusUnprocessableEntity, "sales_form.html", view)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sales/%d", id), http.StatusSeeOther)
}

func (s *Server) handleSalesFinalise(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := invoicing.FinaliseSalesInvoice(r.Context(), s.db, id, currentUserID(r)); err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_transition"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrPeriodLocked) {
			errKey = "journal.err_locked"
		} else if errors.Is(err, invoicing.ErrInvalidSalesInvoice) {
			errKey = "sales.err_invalid"
		} else if errors.Is(err, invoicing.ErrCompanyChanged) {
			errKey = "sales.err_vat_changed"
		} else if errors.Is(err, invoicing.ErrEUCustomerVATNumberRequired) {
			errKey = "sales.err_eu_vat_number"
		}
		s.renderSalesDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sales/%d", id), http.StatusSeeOther)
}

func (s *Server) handleSalesPrint(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	inv, err := invoicing.GetSalesInvoice(r.Context(), s.db, id)
	if err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, http.StatusOK, "sales_print.html", salesDetailView{
		baseView: s.newBaseView(r, "sales.print_title", "sales"),
		Invoice:  inv,
		Company:  comp,
		Today:    todayISO(),
	})
}

func (s *Server) handleSalesPay(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	payDate := strings.TrimSpace(r.FormValue("pay_date"))
	if payDate == "" {
		payDate = todayISO()
	}
	if _, err := invoicing.MarkSalesInvoicePaid(r.Context(), s.db, id, payDate, currentUserID(r)); err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_transition"
		if errors.Is(err, ledger.ErrPeriodLocked) {
			errKey = "journal.err_locked"
		} else if errors.Is(err, ledger.ErrInvalidDate) {
			errKey = "sales.err_invalid"
		}
		s.renderSalesDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sales/%d", id), http.StatusSeeOther)
}

func (s *Server) handleSalesCredit(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))
	creditDate := strings.TrimSpace(r.FormValue("credit_date"))
	if _, err := invoicing.CreditSalesInvoice(r.Context(), s.db, id, creditDate, currentUserID(r), reason); err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_transition"
		if k := taxErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrPeriodLocked) {
			errKey = "journal.err_locked"
		}
		s.renderSalesDetail(w, r, http.StatusUnprocessableEntity, id, errKey)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sales/%d", id), http.StatusSeeOther)
}

func (s *Server) renderSalesDetail(w http.ResponseWriter, r *http.Request, status int, id int64, errKey string) {
	lang := i18n.DetectLang(r)
	inv, err := invoicing.GetSalesInvoice(r.Context(), s.db, id)
	if err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("get sales invoice", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	comp, _ := invoicing.LoadCompanyProfile(r.Context(), s.db)
	customers, _ := invoicing.ListContacts(r.Context(), s.db, "customer")
	rates := tax.CurrentRates(time.Now().UTC())

	draftLines := make([]salesLineForm, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		lineCode := l.VATCode
		if string(lineCode) == inv.VATScenario || lineCode == tax.CodeNotVATLiable ||
			(lineCode.IsDomesticRated() && (inv.VATScenario == tax.TreatmentDomestic || inv.VATScenario == "")) {
			lineCode = ""
		}
		draftLines = append(draftLines, salesLineForm{
			Description:   l.Description,
			Qty:           invoicing.FormatQtyMilli(l.QtyMilli, lang),
			UnitPrice:     money.FormatAmount(l.UnitPriceCents, lang),
			VATRateBP:     l.VATRateBP,
			VATCode:       string(lineCode),
			ExemptGrounds: l.ExemptGrounds,
		})
	}
	scenario := inv.VATScenario
	if scenario == "" {
		scenario = inv.VATTreatment
	}
	if len(draftLines) == 0 {
		draftLines = append(draftLines, salesLineForm{Qty: "1", VATRateBP: rates.VATStandardBP})
	}

	var contactID int64
	if inv.ContactID != nil {
		contactID = *inv.ContactID
	}

	view := salesDetailView{
		baseView:  s.newBaseView(r, "sales.detail_title", "sales"),
		Invoice:   inv,
		Company:   comp,
		Customers: customers,
		Today:     todayISO(),
		DraftForm: salesFormView{
			baseView:     s.newBaseView(r, "sales.detail_title", "sales"),
			InvoiceID:    inv.ID,
			IsEdit:       true,
			Customers:    customers,
			Calendar:     comp.Calendar(),
			ContactID:    contactID,
			CustomerName: inv.CustomerName,
			Date:         inv.Date,
			VATDate:      inv.VATDate,
			DueDate:      inv.DueDate,
			VATTreatment: scenario,
			PriceBasis:   inv.PriceBasis,
			Notes:        inv.Notes,
			Lines:        draftLines,
			VAT:          newVATChoices(false),
		},
	}
	setPageContextSummary(&view.baseView, fmt.Sprintf("%s, %s, status=%s, gross=%s", inv.Number, inv.CustomerName, inv.Status, money.FormatEUR(inv.TotalGrossCents, lang)))
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "sales_detail.html", view)
}

func (s *Server) buildSalesFormView(r *http.Request, id int64, isEdit bool) salesFormView {
	rates := tax.CurrentRates(time.Now().UTC())
	comp, _ := invoicing.LoadCompanyProfile(r.Context(), s.db)
	customers, _ := invoicing.ListContacts(r.Context(), s.db, "customer")
	defaultRate := rates.VATStandardBP
	if !comp.VATRegistered {
		defaultRate = 0
	}
	return salesFormView{
		baseView:     s.newBaseView(r, "sales.new", "sales"),
		InvoiceID:    id,
		IsEdit:       isEdit,
		Customers:    customers,
		Calendar:     comp.Calendar(),
		Date:         todayISO(),
		DueDate:      defaultDueDateISO(),
		VATTreatment: tax.TreatmentDomestic,
		PriceBasis:   invoicing.PriceBasisNet,
		Lines: []salesLineForm{
			{Qty: "1", VATRateBP: defaultRate},
		},
		VAT: newVATChoices(false),
	}
}

func (s *Server) buildSalesFormViewFromInput(r *http.Request, id int64, isEdit bool, in invoicing.SalesInvoiceInput, lines []salesLineForm, errKey string) salesFormView {
	v := s.buildSalesFormView(r, id, isEdit)
	if in.ContactID != nil {
		v.ContactID = *in.ContactID
	}
	v.CustomerName = in.CustomerName
	v.Date = in.Date
	v.VATDate = in.VATDate
	v.DueDate = in.DueDate
	v.VATTreatment = in.VATTreatment
	if in.PriceBasis != "" {
		v.PriceBasis = in.PriceBasis
	}
	v.ExemptGrounds = in.ExemptGrounds
	v.ReceiptTotal = strings.TrimSpace(r.FormValue("receipt_total"))
	v.ReceiptVAT = strings.TrimSpace(r.FormValue("receipt_vat"))
	v.Notes = in.Notes
	if len(lines) > 0 {
		v.Lines = lines
	}
	if errKey != "" {
		v.ErrorMsg = i18n.T(i18n.DetectLang(r), errKey)
	}
	return v
}

func parseSalesForm(r *http.Request) (invoicing.SalesInvoiceInput, []salesLineForm, error) {
	_ = r.ParseForm()
	var contactID *int64
	if rawCID := strings.TrimSpace(r.FormValue("contact_id")); rawCID != "" {
		if cid, err := strconv.ParseInt(rawCID, 10, 64); err == nil && cid > 0 {
			contactID = &cid
		}
	}
	in := invoicing.SalesInvoiceInput{
		ContactID:     contactID,
		CustomerName:  strings.TrimSpace(r.FormValue("customer_name")),
		Date:          strings.TrimSpace(r.FormValue("date")),
		DueDate:       strings.TrimSpace(r.FormValue("due_date")),
		Notes:         strings.TrimSpace(r.FormValue("notes")),
		VATTreatment:  strings.TrimSpace(r.FormValue("vat_treatment")),
		VATDate:       strings.TrimSpace(r.FormValue("vat_date")),
		PriceBasis:    strings.TrimSpace(r.FormValue("price_basis")),
		ExemptGrounds: strings.TrimSpace(r.FormValue("exempt_grounds")),
	}

	descs := r.Form["line_description"]
	qtys := r.Form["line_qty"]
	prices := r.Form["line_unit_price"]
	rates := r.Form["line_vat_rate_bp"]
	codes := r.Form["line_vat_code"]
	grounds := r.Form["line_exempt_grounds"]

	n := len(descs)
	var lineForms []salesLineForm
	var parseErr error
	var err error
	if in.ExpectedGrossCents, err = parseOptionalEUR(r.FormValue("receipt_total")); err != nil {
		parseErr = err
	}
	if in.ExpectedVATCents, err = parseOptionalEUR(r.FormValue("receipt_vat")); err != nil {
		parseErr = err
	}
	for i := 0; i < n; i++ {
		desc := strings.TrimSpace(descs[i])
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
			parsedBP, err := strconv.Atoi(strings.TrimSpace(rates[i]))
			if err != nil {
				parseErr = err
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
		lineForms = append(lineForms, salesLineForm{
			Description:   desc,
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
		in.Lines = append(in.Lines, invoicing.SalesLineInput{
			Description:    desc,
			QtyMilli:       qtyMilli,
			UnitPriceCents: unitCents,
			VATRateBP:      bp,
			VATCode:        code,
			ExemptGrounds:  lineGrounds,
		})
	}
	if len(in.Lines) == 0 && parseErr == nil {
		parseErr = invoicing.ErrInvalidSalesInvoice
	}
	return in, lineForms, parseErr
}
