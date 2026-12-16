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

	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

type creditNoteView struct {
	baseView
	Note            invoicing.CreditNoteDetail
	IssuedDoc       *invoicing.IssuedDocument
	Deliveries      []invoicing.Delivery
	DeliveryMethods []string
	Today           string
}

// serveIssuedDocument returns the archived copy byte-for-byte. Its own CSP
// allows only the embedded stylesheet (by hash) and sandboxes the document.
func (s *Server) serveIssuedDocument(w http.ResponseWriter, r *http.Request, docType, prefix string) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	doc, err := invoicing.GetIssuedDocument(r.Context(), s.db, docType, id)
	if err != nil {
		if errors.Is(err, invoicing.ErrNoIssuedDocument) {
			http.NotFound(w, r)
			return
		}
		slog.Error("load issued document", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src "+doc.StyleCSPSource()+"; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; sandbox")
	h.Set("Content-Type", doc.ContentType)
	h.Set("X-Content-SHA256", doc.ContentSHA256)
	h.Set("X-Snapshot-SHA256", doc.SnapshotSHA256)
	if r.URL.Query().Get("download") == "1" {
		h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.html"`, prefix, safeFilePart(doc.Number)))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc.Content)
}

func safeFilePart(v string) string {
	return strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '-' {
			return r
		}
		return '_'
	}, v)
}

func (s *Server) recordDelivery(r *http.Request, docType string, id int64) error {
	in := invoicing.DeliveryInput{
		DeliveredOn: strings.TrimSpace(r.FormValue("delivered_on")),
		Method:      strings.TrimSpace(r.FormValue("method")),
		Recipient:   strings.TrimSpace(r.FormValue("recipient")),
		Note:        strings.TrimSpace(r.FormValue("note")),
	}
	_, err := invoicing.RecordDelivery(r.Context(), s.db, docType, id, in, currentUserID(r))
	return err
}

func deliveryErrKey(err error) string {
	if errors.Is(err, invoicing.ErrInvalidStatusTransition) {
		return "sales.err_transition"
	}
	return "sales.err_delivery"
}

func (s *Server) handleCreditNoteDetail(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderCreditNote(w, r, http.StatusOK, id, "")
}

func (s *Server) renderCreditNote(w http.ResponseWriter, r *http.Request, status int, id int64, errKey string) {
	lang := i18n.DetectLang(r)
	note, err := invoicing.GetCreditNote(r.Context(), s.db, id)
	if errors.Is(err, invoicing.ErrCreditNoteNotFound) {
		http.NotFound(w, r)
		return
	}
	view := creditNoteView{baseView: s.newBaseView(r, "credit.detail_title", "sales"), Note: note, DeliveryMethods: invoicing.DeliveryMethods, Today: todayISO()}
	if err == nil {
		var doc invoicing.IssuedDocument
		if doc, err = invoicing.GetIssuedDocument(r.Context(), s.db, invoicing.DocTypeSalesCreditNote, id); err == nil {
			view.IssuedDoc = &doc
		}
	}
	if err == nil {
		view.Deliveries, err = invoicing.ListDeliveries(r.Context(), s.db, invoicing.DocTypeSalesCreditNote, id)
	}
	if err != nil {
		slog.Error("load credit note", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	setPageContextSummary(&view.baseView, fmt.Sprintf("credit note %s for invoice %s, %s, gross=%s, purpose=%s, delivered=%t",
		note.Number, note.InvoiceNumber, note.CustomerName, money.FormatEUR(note.TotalGrossCents, lang), note.Purpose, note.Delivered()))
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "credit_note_detail.html", view)
}

func (s *Server) handleCreditNotePrint(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	doc, err := invoicing.GetIssuedDocument(r.Context(), s.db, invoicing.DocTypeSalesCreditNote, id)
	if err != nil {
		if errors.Is(err, invoicing.ErrNoIssuedDocument) {
			http.NotFound(w, r)
			return
		}
		slog.Error("load credit note document", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	s.render(w, r, http.StatusOK, "sales_print.html", documentPrintView{
		baseView: s.newBaseView(r, "credit.print_title", "sales"),
		BackLink: fmt.Sprintf("/credit-notes/%d", id), DocumentLink: fmt.Sprintf("/credit-notes/%d/document", id),
		// The stored copy was produced by html/template from the frozen snapshot.
		Sheet: template.HTML(doc.Body()), Doc: &doc,
	})
}

func (s *Server) handleCreditNoteDocument(w http.ResponseWriter, r *http.Request) {
	s.serveIssuedDocument(w, r, invoicing.DocTypeSalesCreditNote, "credit-note")
}

func (s *Server) handleCreditNoteDelivery(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.recordDelivery(r, invoicing.DocTypeSalesCreditNote, id); err != nil {
		if errors.Is(err, invoicing.ErrCreditNoteNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderCreditNote(w, r, http.StatusUnprocessableEntity, id, deliveryErrKey(err))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/credit-notes/%d", id), http.StatusSeeOther)
}

func (s *Server) handleCreditNotesCSV(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	notes, err := invoicing.ListCreditNotes(r.Context(), s.db, 0)
	if err != nil {
		slog.Error("export credit notes csv", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"number", "date", "tax_point", "invoice_number", "invoice_date", "customer", "purpose", "scope", "reason",
		"net_eur", "vat_eur", "gross_eur", "delivered"})
	for _, n := range notes {
		_ = cw.Write([]string{
			csvsafe.Cell(n.Number), n.Date, n.VATDate, csvsafe.Cell(n.InvoiceNumber), n.InvoiceDate, csvsafe.Cell(n.CustomerName),
			n.Purpose, n.Scope, csvsafe.Cell(n.Reason),
			money.FormatAmount(n.TotalNetCents, lang), money.FormatAmount(n.TotalVATCents, lang), money.FormatAmount(n.TotalGrossCents, lang),
			strconv.FormatBool(n.Delivered()),
		})
	}
	cw.Flush()
	writeCSVDownload(w, "sales-credit-notes.csv", buf.Bytes())
}
