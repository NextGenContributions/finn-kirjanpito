package web

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

type accountsView struct {
	baseView
	Accounts   []ledger.AccountWithBalance
	ShowAll    bool
	FormCode   string
	FormNameFI string
	FormNameEN string
	FormType   string
}

func (s *Server) handleAccountsList(w http.ResponseWriter, r *http.Request) {
	showAll := r.URL.Query().Get("all") == "1"
	s.renderAccounts(w, r, http.StatusOK, accountsView{
		baseView: s.newBaseView(r, "accounts.title", "accounts"),
		ShowAll:  showAll,
		FormType: "expense",
	}, "")
}

func (s *Server) renderAccounts(w http.ResponseWriter, r *http.Request, status int, view accountsView, errKey string) {
	lang := i18n.DetectLang(r)
	accs, err := ledger.ListAccounts(r.Context(), s.db, view.ShowAll)
	if err != nil {
		slog.Error("list accounts", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
	} else {
		view.Accounts = accs
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	s.render(w, r, status, "accounts.html", view)
}

func (s *Server) handleAccountsCreate(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimSpace(r.FormValue("code"))
	nameFI := strings.TrimSpace(r.FormValue("name_fi"))
	nameEN := strings.TrimSpace(r.FormValue("name_en"))
	accType := strings.TrimSpace(r.FormValue("type"))

	_, err := ledger.CreateAccount(r.Context(), s.db, ledger.CreateAccountInput{
		Code:   code,
		NameFI: nameFI,
		NameEN: nameEN,
		Type:   accType,
	}, currentUserID(r))
	if err != nil {
		s.renderAccounts(w, r, http.StatusUnprocessableEntity, accountsView{
			baseView:   s.newBaseView(r, "accounts.title", "accounts"),
			FormCode:   code,
			FormNameFI: nameFI,
			FormNameEN: nameEN,
			FormType:   accType,
		}, "accounts.err_create")
		return
	}
	http.Redirect(w, r, "/accounts", http.StatusSeeOther)
}

func (s *Server) handleAccountsArchive(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	archived := r.FormValue("archived") != "0"
	if err := ledger.ArchiveAccount(r.Context(), s.db, id, archived, currentUserID(r)); err != nil {
		if errors.Is(err, ledger.ErrSystemAccount) || errors.Is(err, ledger.ErrAccountNonZeroBalance) {
			s.renderAccounts(w, r, http.StatusUnprocessableEntity, accountsView{
				baseView: s.newBaseView(r, "accounts.title", "accounts"),
				ShowAll:  true,
				FormType: "expense",
			}, "accounts.err_archive")
			return
		}
		if errors.Is(err, ledger.ErrAccountNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("archive account", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/accounts?all=1", http.StatusSeeOther)
}
