package web

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"html/template"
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
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type salesListView struct {
	baseView
	Invoices     []invoicing.SalesInvoice
	CreditNotes  []invoicing.CreditNote
	StatusFilter string
	Today        string
}

type salesLineForm struct {
	Description   string
	AccountID     int64
	Unit          string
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
	SalesAccounts []ledger.AccountWithBalance
	Products      []invoicing.Product
	Calendar      tax.Calendar
	ContactID     int64
	CustomerName  string
	Date          string
	VATDate       string
	SupplyDate    string
	DueDate       string
	VATTreatment  string
	PriceBasis    string
	ExemptGrounds string
	ReceiptTotal  string
	ReceiptVAT    string
	Notes         string
	Lines         []salesLineForm
	VAT           vatChoices

	PaymentTermsDays        *int
	DefaultPaymentTermsDays int
	PaymentReference        string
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
	// IssuedDoc is the frozen copy; nil for drafts and invoices issued before snapshots.
	IssuedDoc       *invoicing.IssuedDocument
	Deliveries      []invoicing.Delivery
	DeliveryMethods []string
	CreditNotes     []invoicing.CreditNote
	Creditable      []invoicing.CreditableLine
	RemainingGross  int64
	// Payments lists applied and undone payments, oldest first.
	Payments []invoicing.InvoicePayment
	// IssueErrors lists translated fields that block issuing or crediting.
	IssueErrors []string
}

// CanCredit reports whether the credit form applies.
func (v salesDetailView) CanCredit() bool {
	return v.Invoice.Status == "sent" && v.Invoice.JournalEntryID != nil && v.RemainingGross > 0
}

// documentPrintView renders an issued document (or a marked preview) inside the app shell.
type documentPrintView struct {
	baseView
	BackLink     string
	DocumentLink string
	Sheet        template.HTML
	Doc          *invoicing.IssuedDocument
}

func (s *Server) handleSalesList(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	invs, err := invoicing.ListSalesInvoices(r.Context(), s.db, statusFilter)
	if err != nil {
		slog.Error("list sales invoices", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	notes, err := invoicing.ListCreditNotes(r.Context(), s.db, 0)
	if err != nil {
		slog.Error("list credit notes", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, http.StatusOK, "sales_list.html", salesListView{
		baseView:     s.newBaseView(r, "sales.title", "sales"),
		Invoices:     invs,
		CreditNotes:  notes,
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
	_ = cw.Write([]string{"number", "date", "due_date", "customer", "vat_treatment", "status", "net_eur", "vat_eur", "gross_eur",
		"supply_date", "tax_point", "issued_at", "delivered", "credit_status", "credited_gross_eur", "outstanding_gross_eur"})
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
			inv.SupplyDate, inv.VATDate, inv.IssuedAt, strconv.FormatBool(inv.Delivered()), csvsafe.Cell(inv.CreditStatus),
			money.FormatAmount(inv.CreditedGrossCents, lang), money.FormatAmount(inv.OutstandingGrossCents(), lang),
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
		errKey := "sales.err_invalid"
		if errors.Is(parseErr, invoicing.ErrPaymentTerms) {
			errKey = "sales.err_payment_terms"
		}
		view := s.buildSalesFormViewFromInput(r, 0, false, in, lineForms, errKey)
		s.render(w, r, http.StatusUnprocessableEntity, "sales_form.html", view)
		return
	}
	id, err := invoicing.CreateSalesDraft(r.Context(), s.db, in, currentUserID(r))
	if err != nil {
		errKey := "sales.err_invalid"
		if k := salesPaymentErrKey(err); k != "" {
			errKey = k
		} else if k := taxErrKey(err); k != "" {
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
		errKey := "sales.err_invalid"
		if errors.Is(parseErr, invoicing.ErrPaymentTerms) {
			errKey = "sales.err_payment_terms"
		}
		view := s.buildSalesFormViewFromInput(r, id, true, in, lineForms, errKey)
		s.render(w, r, http.StatusUnprocessableEntity, "sales_form.html", view)
		return
	}
	if err := invoicing.UpdateSalesDraft(r.Context(), s.db, id, in, currentUserID(r)); err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_invalid"
		if k := salesPaymentErrKey(err); k != "" {
			errKey = k
		} else if k := taxErrKey(err); k != "" {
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
		if errors.Is(err, invoicing.ErrIssueValidation) {
			s.renderSalesDetailIssue(w, r, id, "sales.err_issue_validation", err)
			return
		}
		if k := salesPaymentErrKey(err); k != "" {
			errKey = k
		} else if k := taxErrKey(err); k != "" {
			errKey = k
		} else if k := lockErrKey(err); k != "" {
			errKey = k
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

func salesPaymentErrKey(err error) string {
	switch {
	case errors.Is(err, payment.ErrReference):
		return "sales.err_reference"
	case errors.Is(err, invoicing.ErrPaymentReferenceUsed):
		return "sales.err_reference_used"
	case errors.Is(err, invoicing.ErrPaymentTerms):
		return "sales.err_payment_terms"
	case errors.Is(err, payment.ErrIBAN):
		return "settings.err_iban"
	default:
		return ""
	}
}

// handleSalesPrint shows an issued invoice exactly as frozen at issue, from
// the stored copy. Drafts, and invoices issued before snapshots existed, show
// a preview built from current records under a visible banner.
func (s *Server) handleSalesPrint(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	lang := i18n.DetectLang(r)
	view := documentPrintView{baseView: s.newBaseView(r, "sales.print_title", "sales"), BackLink: fmt.Sprintf("/sales/%d", id)}
	doc, err := invoicing.GetIssuedDocument(r.Context(), s.db, invoicing.DocTypeSalesInvoice, id)
	switch {
	case err == nil:
		view.Doc, view.DocumentLink = &doc, fmt.Sprintf("/sales/%d/document", id)
		// The stored copy was produced by html/template from the frozen snapshot.
		view.Sheet = template.HTML(doc.Body())
	case errors.Is(err, invoicing.ErrNoIssuedDocument):
		snap, snapErr := invoicing.PreviewInvoiceSnapshot(r.Context(), s.db, id)
		if errors.Is(snapErr, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		if snapErr == nil {
			view.Sheet, snapErr = invoicing.RenderDocumentBody(snap)
		}
		if snapErr != nil {
			slog.Error("preview sales invoice", "error", snapErr)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
	default:
		slog.Error("load issued invoice", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, http.StatusOK, "sales_print.html", view)
}

// handleSalesDocument serves the archived copy of an issued invoice.
func (s *Server) handleSalesDocument(w http.ResponseWriter, r *http.Request) {
	s.serveIssuedDocument(w, r, invoicing.DocTypeSalesInvoice, "invoice")
}

func (s *Server) handleSalesDelivery(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.recordDelivery(r, invoicing.DocTypeSalesInvoice, id); err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderSalesDetail(w, r, http.StatusUnprocessableEntity, id, deliveryErrKey(err))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/sales/%d", id), http.StatusSeeOther)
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
	amount, partial, err := manualPaymentAmount(r)
	if err == nil {
		if partial {
			_, err = invoicing.RecordManualPayment(r.Context(), s.db, invoicing.AllocationInput{Direction: invoicing.DirectionSales, Date: payDate,
				Invoices: []invoicing.AllocationInvoice{{InvoiceID: id, AmountCents: amount}}}, currentUserID(r))
		} else {
			_, err = invoicing.MarkSalesInvoicePaid(r.Context(), s.db, id, payDate, currentUserID(r))
		}
	}
	if err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "sales.err_transition"
		if k := lockErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, ledger.ErrInvalidDate) {
			errKey = "sales.err_invalid"
		} else if errors.Is(err, invoicing.ErrOverAllocation) || errors.Is(err, invoicing.ErrAllocationInvalid) {
			errKey = allocationErrKey(err)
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
	in, parseErr := parseCreditForm(r)
	if parseErr != nil {
		s.renderSalesDetail(w, r, http.StatusUnprocessableEntity, id, "sales.err_credit_invalid")
		return
	}
	note, err := invoicing.IssueCreditNote(r.Context(), s.db, id, in, currentUserID(r))
	if err != nil {
		if errors.Is(err, invoicing.ErrSalesInvoiceNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, invoicing.ErrIssueValidation) {
			s.renderSalesDetailIssue(w, r, id, "sales.err_credit_issue_validation", err)
			return
		}
		s.renderSalesDetail(w, r, http.StatusUnprocessableEntity, id, creditErrKey(err))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/credit-notes/%d", note.ID), http.StatusSeeOther)
}

// creditErrKey maps credit note refusals to messages that name the right workflow.
func creditErrKey(err error) string {
	switch {
	case errors.Is(err, invoicing.ErrReplacementReturnRequired):
		return "sales.err_replacement_return"
	case errors.Is(err, invoicing.ErrCreditDateLocked):
		return "sales.err_credit_locked"
	case errors.Is(err, invoicing.ErrCreditReasonRequired):
		return "sales.err_credit_reason"
	case errors.Is(err, invoicing.ErrCreditExceedsRemaining):
		return "sales.err_credit_exceeds"
	case errors.Is(err, invoicing.ErrCreditStale):
		return "sales.err_credit_stale"
	case errors.Is(err, invoicing.ErrNothingToCredit):
		return "sales.err_nothing_to_credit"
	case errors.Is(err, invoicing.ErrPartialCreditLegacy):
		return "sales.err_credit_legacy_partial"
	case errors.Is(err, invoicing.ErrInvalidCreditNote), errors.Is(err, ledger.ErrInvalidDate):
		return "sales.err_credit_invalid"
	}
	if k := taxErrKey(err); k != "" {
		return k
	}
	if k := controlErrKey(err); k != "" {
		return k
	}
	return "sales.err_transition"
}

// parseCreditForm reads the credit form: scope, purpose, dates, reason and,
// for a partial credit, a quantity or an amount per original line.
func parseCreditForm(r *http.Request) (invoicing.CreditNoteInput, error) {
	_ = r.ParseForm()
	in := invoicing.CreditNoteInput{
		Date:    strings.TrimSpace(r.FormValue("credit_date")),
		VATDate: strings.TrimSpace(r.FormValue("vat_date")),
		Reason:  strings.TrimSpace(r.FormValue("reason")),
		Scope:   strings.TrimSpace(r.FormValue("scope")),
		Purpose: strings.TrimSpace(r.FormValue("purpose")),
	}
	if raw := strings.TrimSpace(r.FormValue("expected_remaining_gross_cents")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return in, err
		}
		in.ExpectedRemainingGrossCents = &v
	}
	if in.Scope != invoicing.CreditScopePartial {
		return in, nil
	}
	ids, qtys, amounts := r.Form["credit_line_id"], r.Form["credit_line_qty"], r.Form["credit_line_amount"]
	for i, rawID := range ids {
		lineID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil {
			return in, err
		}
		line := invoicing.CreditNoteLineInput{InvoiceLineID: lineID}
		if i < len(qtys) && strings.TrimSpace(qtys[i]) != "" {
			if line.QtyMilli, err = invoicing.ParseQtyMilli(strings.TrimSpace(qtys[i])); err != nil {
				return in, err
			}
		}
		if i < len(amounts) && strings.TrimSpace(amounts[i]) != "" {
			if line.GrossCents, err = money.ParseEUR(strings.TrimSpace(amounts[i])); err != nil {
				return in, err
			}
		}
		if line.QtyMilli != 0 || line.GrossCents != 0 {
			in.Lines = append(in.Lines, line)
		}
	}
	return in, nil
}

// renderSalesDetailIssue shows the fields that block issuing a document.
func (s *Server) renderSalesDetailIssue(w http.ResponseWriter, r *http.Request, id int64, key string, err error) {
	s.renderSalesDetailWith(w, r, http.StatusUnprocessableEntity, id, key, issueFieldMessages(i18n.DetectLang(r), err))
}

// issueFieldMessages translates the blocking fields of an issue validation error.
func issueFieldMessages(lang string, err error) []string {
	ve, ok := invoicing.AsIssueValidationError(err)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(ve.Fields))
	for _, f := range ve.Fields {
		msg := i18n.T(lang, "issue.field."+f.Field) + ": " + i18n.T(lang, "issue.problem."+f.Problem)
		if f.Line > 0 {
			msg = i18n.T(lang, "issue.line", f.Line) + " — " + msg
		}
		out = append(out, msg)
	}
	return out
}

func (s *Server) renderSalesDetail(w http.ResponseWriter, r *http.Request, status int, id int64, errKey string) {
	s.renderSalesDetailWith(w, r, status, id, errKey, nil)
}

func (s *Server) renderSalesDetailWith(w http.ResponseWriter, r *http.Request, status int, id int64, errKey string, issueErrors []string) {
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
		if lineCode == tax.CodeNotVATLiable {
			lineCode = ""
		}
		draftLines = append(draftLines, salesLineForm{
			Description:   l.Description,
			AccountID:     l.AccountID,
			Unit:          l.Unit,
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
			SupplyDate:   inv.SupplyDate,
			DueDate:      inv.DueDate,
			VATTreatment: scenario,
			PriceBasis:   inv.PriceBasis,
			Notes:        inv.Notes,
			Lines:        draftLines,
			VAT:          newVATChoices(false),

			PaymentTermsDays:        inv.PaymentTermsDays,
			DefaultPaymentTermsDays: comp.DefaultPaymentTermsDays,
			PaymentReference:        inv.PaymentReferenceOverride,
		},
	}
	view.IssueErrors = issueErrors
	if inv.PaymentTermsDays != nil {
		view.DraftForm.DueDate = ""
	}
	if !inv.Issued() {
		view.DraftForm.SalesAccounts = s.salesAccounts(r, draftLines)
		view.DraftForm.Products = s.invoiceProducts(r, false)
	}
	view.DeliveryMethods = invoicing.DeliveryMethods
	if inv.Issued() {
		payments, payErr := invoicing.ListInvoicePayments(r.Context(), s.db, invoicing.DirectionSales, inv.ID)
		if payErr != nil {
			slog.Error("list sales payments", "error", payErr)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		view.Payments = payments
		if err := s.loadIssuance(r, &view); err != nil {
			slog.Error("load sales issuance", "error", err)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
	}
	setPageContextSummary(&view.baseView, fmt.Sprintf("%s, %s, status=%s, gross=%s, outstanding=%s, delivered=%t", inv.Number, inv.CustomerName, inv.DisplayStatus(),
		money.FormatEUR(inv.TotalGrossCents, lang), money.FormatEUR(inv.OutstandingGrossCents(), lang), inv.Delivered()))
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "sales_detail.html", view)
}

// loadIssuance adds the frozen copy, deliveries, credit notes and remaining amounts.
func (s *Server) loadIssuance(r *http.Request, view *salesDetailView) error {
	ctx, id := r.Context(), view.Invoice.ID
	doc, err := invoicing.GetIssuedDocument(ctx, s.db, invoicing.DocTypeSalesInvoice, id)
	switch {
	case err == nil:
		view.IssuedDoc = &doc
	case !errors.Is(err, invoicing.ErrNoIssuedDocument):
		return err
	}
	if view.Deliveries, err = invoicing.ListDeliveries(ctx, s.db, invoicing.DocTypeSalesInvoice, id); err != nil {
		return err
	}
	if view.CreditNotes, err = invoicing.ListCreditNotes(ctx, s.db, id); err != nil {
		return err
	}
	if view.Creditable, err = invoicing.CreditableLines(ctx, s.db, id); err != nil {
		return err
	}
	view.RemainingGross = invoicing.RemainingGrossCents(view.Creditable)
	return nil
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
		baseView:      s.newBaseView(r, "sales.new", "sales"),
		InvoiceID:     id,
		IsEdit:        isEdit,
		Customers:     customers,
		SalesAccounts: s.salesAccounts(r, nil),
		Products:      s.invoiceProducts(r, false),
		Calendar:      comp.Calendar(),
		Date:          todayISO(),
		VATTreatment:  tax.TreatmentDomestic,
		PriceBasis:    invoicing.PriceBasisNet,
		Lines: []salesLineForm{
			{Qty: "1", VATRateBP: defaultRate},
		},
		VAT: newVATChoices(false),

		DefaultPaymentTermsDays: comp.DefaultPaymentTermsDays,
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
	v.SupplyDate = in.SupplyDate
	v.DueDate = in.DueDate
	v.PaymentTermsDays, v.PaymentReference = in.PaymentTermsDays, in.PaymentReference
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
		v.SalesAccounts = s.salesAccounts(r, lines)
	}
	if errKey != "" {
		v.ErrorMsg = i18n.T(i18n.DetectLang(r), errKey)
	}
	return v
}

func (s *Server) salesAccounts(r *http.Request, lines []salesLineForm) []ledger.AccountWithBalance {
	all, err := ledger.ListAccounts(r.Context(), s.db, true)
	if err != nil {
		slog.Error("load sales accounts", "error", err)
		return nil
	}
	selected := make(map[int64]bool, len(lines))
	for _, l := range lines {
		selected[l.AccountID] = true
	}
	var out []ledger.AccountWithBalance
	for _, a := range all {
		if selected[a.ID] || ledger.CheckSalesAccount(a.Account) == nil {
			out = append(out, a)
		}
	}
	return out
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
		SupplyDate:    strings.TrimSpace(r.FormValue("supply_date")),
		PriceBasis:    strings.TrimSpace(r.FormValue("price_basis")),
		ExemptGrounds: strings.TrimSpace(r.FormValue("exempt_grounds")),

		PaymentReference: r.FormValue("payment_reference"),
	}

	descs := r.Form["line_description"]
	accounts := r.Form["line_account_id"]
	units := r.Form["line_unit"]
	qtys := r.Form["line_qty"]
	prices := r.Form["line_unit_price"]
	rates := r.Form["line_vat_rate_bp"]
	codes := r.Form["line_vat_code"]
	grounds := r.Form["line_exempt_grounds"]

	n := len(descs)
	var lineForms []salesLineForm
	var parseErr error
	var err error
	if terms := strings.TrimSpace(r.FormValue("payment_terms_days")); terms != "" {
		days, termsErr := strconv.Atoi(terms)
		if termsErr != nil {
			parseErr = invoicing.ErrPaymentTerms
		} else {
			in.PaymentTermsDays = &days
		}
	}
	if in.ExpectedGrossCents, err = parseOptionalEUR(r.FormValue("receipt_total")); err != nil {
		parseErr = err
	}
	if in.ExpectedVATCents, err = parseOptionalEUR(r.FormValue("receipt_vat")); err != nil {
		parseErr = err
	}
	for i := 0; i < n; i++ {
		desc := strings.TrimSpace(descs[i])
		var id int64
		if i < len(accounts) && accounts[i] != "" {
			id, err = strconv.ParseInt(accounts[i], 10, 64)
			if err != nil || id <= 0 {
				parseErr = invoicing.ErrInvalidSalesInvoice
			}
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
			AccountID:     id,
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
		in.Lines = append(in.Lines, invoicing.SalesLineInput{
			Description:    desc,
			AccountID:      id,
			Unit:           unit,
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
