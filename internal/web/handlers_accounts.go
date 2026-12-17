package web

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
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
	Fields     accountFieldsView
	ChartOK    bool
	ChartError string
}

type defaultVATFieldsView struct {
	Lang string
	ledger.VATDefault
	Treatments []string
	Families   []string
}

func vatDefaultFields(lang string, d ledger.VATDefault) defaultVATFieldsView {
	return defaultVATFieldsView{lang, d, ledger.DefaultTreatments(), ledger.DefaultRateFamilies()}
}

func vatDefaultFromForm(r *http.Request) ledger.VATDefault {
	return ledger.VATDefault{Treatment: r.FormValue("vat_treatment"), RateFamily: r.FormValue("vat_rate_family")}
}

type accountFieldsView struct {
	Lang      string
	Group     string
	Settings  ledger.AccountSettings
	AllowAuto bool
	Roles     []ledger.RoleMapping
	Groups    []string
	VAT       defaultVATFieldsView
}

func accountFields(lang, accType, group string, settings ledger.AccountSettings, fixed bool) accountFieldsView {
	v := accountFieldsView{Lang: lang, Group: group, Settings: settings, AllowAuto: accType == "",
		VAT: vatDefaultFields(lang, settings.VATDefault)}
	for _, mapping := range ledger.AccountRoleMappings() {
		if accType != "" && mapping.Type != accType || fixed && mapping.Role != settings.Role {
			continue
		}
		v.Roles = append(v.Roles, mapping)
		for _, g := range mapping.Groups {
			if !slices.Contains(v.Groups, g) {
				v.Groups = append(v.Groups, g)
			}
		}
	}
	return v
}

func accountSettingsFromForm(r *http.Request) ledger.AccountSettings {
	return ledger.AccountSettings{Role: ledger.AccountRole(r.FormValue("role")),
		DefaultDescription: r.FormValue("default_description"), VATDefault: vatDefaultFromForm(r)}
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
	if view.Fields.Lang == "" {
		view.Fields = accountFields(lang, "", "", ledger.AccountSettings{}, false)
	}
	if view.ChartError == "" {
		if chartErr := ledger.ValidateChart(r.Context(), s.db); chartErr != nil {
			if errors.Is(chartErr, ledger.ErrChartMapping) {
				view.ChartError = chartErr.Error()
			} else {
				slog.Error("validate chart", "error", chartErr)
				view.ErrorMsg = i18n.T(lang, "err.internal")
				status = http.StatusInternalServerError
			}
		}
	}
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
	group, settings := r.FormValue("pma_group"), accountSettingsFromForm(r)

	_, err := ledger.CreateAccount(r.Context(), s.db, ledger.CreateAccountInput{
		Code:   code,
		NameFI: nameFI,
		NameEN: nameEN,
		Type:   accType, PMAGroup: group, AccountSettings: settings,
	}, currentUserID(r))
	if err != nil {
		view := accountsView{
			baseView: s.newBaseView(r, "accounts.title", "accounts"),
			FormCode: code, FormNameFI: nameFI, FormNameEN: nameEN, FormType: accType,
			Fields: accountFields(i18n.DetectLang(r), "", group, settings, false),
		}
		if errors.Is(err, ledger.ErrChartMapping) {
			view.ChartError = err.Error()
		}
		if errors.Is(err, ledger.ErrVATDefault) {
			s.renderAccounts(w, r, http.StatusUnprocessableEntity, view, "defaults.invalid_vat")
			return
		}
		slog.Warn("create account", "error", err)
		s.renderAccounts(w, r, http.StatusUnprocessableEntity, view, "accounts.err_create")
		return
	}
	http.Redirect(w, r, "/accounts", http.StatusSeeOther)
}

type accountEditView struct {
	baseView
	Account ledger.Account
	Fields  accountFieldsView
	Detail  string
}

func (s *Server) handleAccountEdit(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	lang := i18n.DetectLang(r)
	a, err := ledger.GetAccountByID(r.Context(), s.db, id)
	if errors.Is(err, ledger.ErrAccountNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Error("load account settings", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	group, settings := a.PMAGroup, a.AccountSettings
	view := accountEditView{baseView: s.newBaseView(r, "accounts.edit", "accounts"), Account: a}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		group, settings = r.FormValue("pma_group"), accountSettingsFromForm(r)
		if err := ledger.UpdateAccountSettings(r.Context(), s.db, id, group, settings, currentUserID(r)); err != nil {
			status = http.StatusUnprocessableEntity
			switch {
			case errors.Is(err, ledger.ErrChartMapping):
				view.ErrorMsg, view.Detail = i18n.T(lang, "accounts.chart_invalid"), err.Error()
			case errors.Is(err, ledger.ErrVATDefault):
				view.ErrorMsg = i18n.T(lang, "defaults.invalid_vat")
			case errors.Is(err, ledger.ErrAccountRole):
				view.ErrorMsg = i18n.T(lang, "accounts.role_reserved")
				settings.Role = a.Role
			default:
				slog.Error("save account settings", "error", err)
				status, view.ErrorMsg = http.StatusInternalServerError, i18n.T(lang, "err.internal")
			}
		} else {
			http.Redirect(w, r, "/accounts?all=1", http.StatusSeeOther)
			return
		}
	}
	view.Fields = accountFields(lang, a.Type, group, settings, a.IsSystem)
	s.render(w, r, status, "account_edit.html", view)
}

func (s *Server) handleChartValidation(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	view := accountsView{baseView: s.newBaseView(r, "accounts.title", "accounts"), FormType: "expense"}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		s.renderAccounts(w, r, http.StatusUnprocessableEntity, view, "accounts.chart_file_error")
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	f, header, err := r.FormFile("chart")
	if err != nil {
		s.renderAccounts(w, r, http.StatusUnprocessableEntity, view, "accounts.chart_file_error")
		return
	}
	defer f.Close()
	if header.Size > 1<<20 {
		s.renderAccounts(w, r, http.StatusUnprocessableEntity, view, "accounts.chart_file_error")
		return
	}
	d := json.NewDecoder(f)
	var chart []ledger.ChartMapping
	var extra json.RawMessage
	if err := d.Decode(&chart); err != nil || !errors.Is(d.Decode(&extra), io.EOF) {
		s.renderAccounts(w, r, http.StatusUnprocessableEntity, view, "accounts.chart_file_error")
		return
	}
	if err := ledger.ValidateChartMappings(chart); err != nil {
		view.ChartError = err.Error()
		s.renderAccounts(w, r, http.StatusUnprocessableEntity, view, "accounts.chart_invalid")
		return
	}
	view.ChartOK = true
	s.renderAccounts(w, r, http.StatusOK, view, "")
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
