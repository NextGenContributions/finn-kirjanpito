package web

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
)

type contactsView struct {
	baseView
	Contacts   []invoicing.Contact
	TypeFilter string
	Edit       *invoicing.Contact
	Form       invoicing.ContactInput
}

func (s *Server) handleContactsList(w http.ResponseWriter, r *http.Request) {
	filter := strings.TrimSpace(r.URL.Query().Get("type"))
	var editContact *invoicing.Contact
	if editRaw := strings.TrimSpace(r.URL.Query().Get("edit")); editRaw != "" {
		if editID, err := strconv.ParseInt(editRaw, 10, 64); err == nil && editID > 0 {
			if c, cErr := invoicing.GetContact(r.Context(), s.db, editID); cErr == nil {
				editContact = &c
			}
		}
	}

	view := contactsView{
		baseView:   s.newBaseView(r, "contacts.title", "contacts"),
		TypeFilter: filter,
		Edit:       editContact,
		Form:       invoicing.ContactInput{Type: "customer"},
	}
	if editContact != nil {
		view.Form = invoicing.ContactInput{
			Type:       editContact.Type,
			Name:       editContact.Name,
			BusinessID: editContact.BusinessID,
			VATNumber:  editContact.VATNumber,
			Email:      editContact.Email,
			Address:    editContact.Address,
			IBAN:       editContact.IBAN,
		}
	}
	s.renderContacts(w, r, http.StatusOK, view, "")
}

func (s *Server) renderContacts(w http.ResponseWriter, r *http.Request, status int, view contactsView, errKey string) {
	lang := i18n.DetectLang(r)
	list, err := invoicing.ListContacts(r.Context(), s.db, view.TypeFilter)
	if err != nil {
		slog.Error("list contacts", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
	} else {
		view.Contacts = list
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "contacts.html", view)
}

func (s *Server) handleContactsCreate(w http.ResponseWriter, r *http.Request) {
	in := readContactForm(r)
	if _, err := invoicing.CreateContact(r.Context(), s.db, in, currentUserID(r)); err != nil {
		if errors.Is(err, invoicing.ErrInvalidContact) {
			s.renderContacts(w, r, http.StatusUnprocessableEntity, contactsView{
				baseView: s.newBaseView(r, "contacts.title", "contacts"),
				Form:     in,
			}, "contacts.err_invalid")
			return
		}
		slog.Error("create contact", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/contacts", http.StatusSeeOther)
}

func (s *Server) handleContactsUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in := readContactForm(r)
	if err := invoicing.UpdateContact(r.Context(), s.db, id, in, currentUserID(r)); err != nil {
		if errors.Is(err, invoicing.ErrContactNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, invoicing.ErrInvalidContact) {
			s.renderContacts(w, r, http.StatusUnprocessableEntity, contactsView{
				baseView: s.newBaseView(r, "contacts.title", "contacts"),
				Edit:     &invoicing.Contact{ID: id},
				Form:     in,
			}, "contacts.err_invalid")
			return
		}
		slog.Error("update contact", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/contacts", http.StatusSeeOther)
}

func readContactForm(r *http.Request) invoicing.ContactInput {
	return invoicing.ContactInput{
		Type:       strings.TrimSpace(r.FormValue("type")),
		Name:       strings.TrimSpace(r.FormValue("name")),
		BusinessID: strings.TrimSpace(r.FormValue("business_id")),
		VATNumber:  strings.TrimSpace(r.FormValue("vat_number")),
		Email:      strings.TrimSpace(r.FormValue("email")),
		Address:    strings.TrimSpace(r.FormValue("address")),
		IBAN:       strings.TrimSpace(r.FormValue("iban")),
	}
}
