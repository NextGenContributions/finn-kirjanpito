package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/docproc"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
)

type importRow struct {
	invoicing.ImportField
	// Shown is the value in the input: the submitted value after a failed save.
	Shown     string
	InputType string
	Checked   bool
	Error     bool
}

type purchaseImportView struct {
	baseView
	Import          invoicing.PurchaseImport
	Rows            []importRow
	DuplicateReason string
	FileDuplicate   *invoicing.ImportFileDuplicateError
}

func (s *Server) handlePurchaseImportForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "purchases_import.html", purchaseImportView{baseView: s.newBaseView(r, "purchases.import_title", "purchases")})
}

func (s *Server) handlePurchaseImportUpload(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	view := purchaseImportView{baseView: s.newBaseView(r, "purchases.import_title", "purchases")}
	fail := func(key string) {
		view.ErrorMsg = i18n.T(lang, key)
		s.render(w, r, http.StatusUnprocessableEntity, "purchases_import.html", view)
	}
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		fail("err.upload")
		return
	}
	f, header, err := r.FormFile("invoice")
	if err != nil || header == nil || header.Filename == "" {
		fail("err.upload")
		return
	}
	defer f.Close()
	processor := docproc.Processor{DB: s.db, DataDir: s.cfg.DataDir, HTTP: nil}
	var extractor invoicing.DocumentFieldExtractor
	if processor.Available(r.Context()) {
		extractor = func(ctx context.Context, filename string, data []byte, text files.PDFText) (map[string]string, error) {
			return processor.Propose(ctx, filename, data, text)
		}
	}
	id, err := invoicing.ImportPurchaseInvoice(r.Context(), s.db, s.fileStore, *currentUserID(r), files.Upload{Reader: f, Filename: header.Filename}, extractor)
	if err != nil {
		if errors.As(err, &view.FileDuplicate) {
			fail("purchases.import_file_duplicate")
			return
		}
		fail(purchaseErrorKey(err))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/purchase-imports/%d", id), http.StatusSeeOther)
}

func (s *Server) handlePurchaseImportReview(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	imp, err := invoicing.GetPurchaseImport(r.Context(), s.db, id, *currentUserID(r))
	if err != nil {
		s.importNotFound(w, r, err)
		return
	}
	s.renderImportReview(w, r, http.StatusOK, imp, nil, nil, "")
}

func (s *Server) importNotFound(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, invoicing.ErrPurchaseInvoiceNotFound) || errors.Is(err, invoicing.ErrImportNotFound) {
		http.NotFound(w, r)
		return
	}
	slog.Error("load purchase import", "error", err)
	http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
}

func (s *Server) handlePurchaseImportSave(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	owner := *currentUserID(r)
	imp, err := invoicing.GetPurchaseImport(r.Context(), s.db, id, owner)
	if err != nil {
		s.importNotFound(w, r, err)
		return
	}
	in := invoicing.ImportReviewInput{DraftID: id, Values: map[string]string{}, DuplicateReason: strings.TrimSpace(r.FormValue("duplicate_reason"))}
	in.Revision, _ = strconv.ParseInt(r.FormValue("revision"), 10, 64)
	for _, name := range invoicing.ImportFieldNames {
		in.Values[name] = r.FormValue("field_" + name)
		if r.FormValue("confirm_"+name) != "" {
			in.Confirmed = append(in.Confirmed, name)
		}
	}
	saved, err := invoicing.ReviewPurchaseImport(r.Context(), s.db, owner, in)
	if err == nil {
		http.Redirect(w, r, fmt.Sprintf("/purchases/new?draft_id=%d", saved.DraftID), http.StatusSeeOther)
		return
	}
	if len(saved.Duplicates) > 0 {
		imp.Duplicates = saved.Duplicates
	}
	var fe *invoicing.ImportFieldError
	var bad []string
	if errors.As(err, &fe) {
		bad = fe.Fields
	}
	key := importErrorKey(err)
	if key == "" {
		key = purchaseErrorKey(err)
	}
	s.renderImportReview(w, r, http.StatusUnprocessableEntity, imp, &in, bad, key)
}

func importErrorKey(err error) string {
	switch {
	case errors.Is(err, invoicing.ErrImportReviewRequired):
		return "purchases.import_review_required"
	case errors.Is(err, invoicing.ErrImportInvalidField):
		return "purchases.import_invalid"
	case errors.Is(err, invoicing.ErrImportTotals):
		return "purchases.import_totals"
	case errors.Is(err, invoicing.ErrImportCurrency):
		return "purchases.import_currency"
	case errors.Is(err, invoicing.ErrImportDuplicate):
		return "purchases.import_duplicate"
	case errors.Is(err, invoicing.ErrImportMismatch):
		return "purchases.import_mismatch"
	}
	return ""
}

func (s *Server) renderImportReview(w http.ResponseWriter, r *http.Request, status int, imp invoicing.PurchaseImport, in *invoicing.ImportReviewInput, bad []string, errKey string) {
	view := purchaseImportView{baseView: s.newBaseView(r, "purchases.import_review_title", "purchases"), Import: imp, DuplicateReason: imp.DuplicateReason}
	for _, f := range imp.Fields {
		row := importRow{ImportField: f, Shown: f.Current(), InputType: "text", Checked: f.Confirmed, Error: slices.Contains(bad, f.Field)}
		if f.Field == invoicing.ImportInvoiceDate || f.Field == invoicing.ImportDueDate {
			row.InputType = "date"
		}
		if in != nil {
			row.Shown, row.Checked = in.Values[f.Field], slices.Contains(in.Confirmed, f.Field)
		}
		view.Rows = append(view.Rows, row)
	}
	if in != nil {
		view.DuplicateReason = in.DuplicateReason
	}
	setPageContextSummary(&view.baseView, fmt.Sprintf("invoice import draft #%d, text=%s, review=%s, supplier=%s, gross=%s",
		imp.DraftID, imp.TextStatus, imp.ReviewStatus, imp.Value(invoicing.ImportSupplierName), imp.Value(invoicing.ImportGrossTotal)))
	if errKey != "" {
		view.ErrorMsg = i18n.T(i18n.DetectLang(r), errKey)
	}
	s.render(w, r, status, "purchases_import.html", view)
}

// prefillFromImport copies a reviewed import into the purchase form. The
// person still chooses the account and VAT treatment and verifies the original.
func prefillFromImport(v *purchasesFormView, imp invoicing.PurchaseImport) {
	v.Import = &imp
	if !imp.Reviewed() {
		return
	}
	v.SupplierName = imp.Value(invoicing.ImportSupplierName)
	v.InvoiceRef = imp.Value(invoicing.ImportInvoiceNumber)
	v.Date = imp.Value(invoicing.ImportInvoiceDate)
	v.DueDate = imp.Value(invoicing.ImportDueDate)
	if v.DueDate == "" {
		v.DueDate = v.Date
	}
	for _, c := range v.Suppliers {
		if strings.EqualFold(strings.TrimSpace(c.Name), v.SupplierName) {
			v.ContactID = c.ID
		}
	}
	line := purchaseLineForm{Description: strings.TrimSpace(v.SupplierName + " " + v.InvoiceRef), Qty: "1", VATRateBP: v.Lines[0].VATRateBP}
	if bp, ok := imp.RateBP(); ok {
		line.VATRateBP = bp
	}
	gross, _ := imp.Cents(invoicing.ImportGrossTotal)
	v.ReceiptTotal = imp.Value(invoicing.ImportGrossTotal)
	v.ReceiptVAT = imp.Value(invoicing.ImportVATTotal)
	if net, ok := imp.Cents(invoicing.ImportNetTotal); ok {
		v.PriceBasis = invoicing.PriceBasisNet
		line.UnitPrice = invoicing.FormatImportAmount(net)
	} else {
		v.PriceBasis = invoicing.PriceBasisGross
		line.UnitPrice = invoicing.FormatImportAmount(gross)
	}
	v.Lines = []purchaseLineForm{line}
}
