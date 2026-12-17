package web

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type setupView struct {
	baseView
	AdminName     string
	AdminEmail    string
	CompanyName   string
	BusinessID    string
	VATRegistered bool
	VATNumber     string
	VATPeriod     string
	FYStartMonth  int
	VATStartDate  string
	VATEndDate    string
	BookStartDate string
	BankName      string
	IBAN          string
	Address       string
	CompanyEmail  string
	Months        []int
}

func defaultMonths() []int {
	return []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
}

func defaultBookStart(now time.Time, month int) string {
	start, _ := tax.FinancialYearBounds(tax.CurrentFinancialYear(now, month), month)
	return start.Format(time.DateOnly)
}

func (s *Server) handleSetupGet(w http.ResponseWriter, r *http.Request) {
	count, err := auth.UserCount(r.Context(), s.db)
	if err != nil {
		slog.Error("count users on setup get", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	if count > 0 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	now := time.Now()
	s.render(w, r, http.StatusOK, "setup.html", setupView{
		baseView:      s.newBaseView(r, "setup.title", ""),
		VATRegistered: true,
		VATPeriod:     "monthly",
		FYStartMonth:  1,
		VATStartDate:  now.Format(time.DateOnly),
		BookStartDate: defaultBookStart(now, 1),
		Months:        defaultMonths(),
	})
}

func (s *Server) handleSetupPost(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	count, err := auth.UserCount(r.Context(), s.db)
	if err != nil {
		slog.Error("count users on setup post", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	if count > 0 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	adminName := strings.TrimSpace(r.FormValue("admin_name"))
	adminEmail := auth.NormalizeEmail(r.FormValue("admin_email"))
	adminPassword := r.FormValue("admin_password")
	adminPasswordConfirm := r.FormValue("admin_password_confirm")

	companyName := strings.TrimSpace(r.FormValue("company_name"))
	businessID := strings.TrimSpace(r.FormValue("business_id"))
	vatRegistered := r.FormValue("vat_registered") == "1" || strings.EqualFold(r.FormValue("vat_registered"), "on") || strings.EqualFold(r.FormValue("vat_registered"), "true")
	vatNumber := strings.TrimSpace(r.FormValue("vat_number"))
	vatPeriod := strings.TrimSpace(r.FormValue("vat_period"))
	if vatPeriod != "monthly" && vatPeriod != "quarterly" && vatPeriod != "annual" {
		vatPeriod = "monthly"
	}
	fyStartMonth, err := strconv.Atoi(strings.TrimSpace(r.FormValue("fy_start_month")))
	if err != nil || fyStartMonth < 1 || fyStartMonth > 12 {
		fyStartMonth = 1
	}
	vatStartDate := strings.TrimSpace(r.FormValue("vat_start_date"))
	vatEndDate := strings.TrimSpace(r.FormValue("vat_end_date"))
	bookStartDate := strings.TrimSpace(r.FormValue("book_start_date"))
	if bookStartDate == "" {
		bookStartDate = defaultBookStart(time.Now(), fyStartMonth)
	}
	bankName := strings.TrimSpace(r.FormValue("bank_name"))
	iban := strings.TrimSpace(r.FormValue("iban"))
	address := strings.TrimSpace(r.FormValue("address"))
	companyEmail := strings.TrimSpace(r.FormValue("company_email"))

	view := setupView{
		baseView:      s.newBaseView(r, "setup.title", ""),
		AdminName:     adminName,
		AdminEmail:    adminEmail,
		CompanyName:   companyName,
		BusinessID:    businessID,
		VATRegistered: vatRegistered,
		VATNumber:     vatNumber,
		VATPeriod:     vatPeriod,
		FYStartMonth:  fyStartMonth,
		VATStartDate:  vatStartDate,
		VATEndDate:    vatEndDate,
		BookStartDate: bookStartDate,
		BankName:      bankName,
		IBAN:          iban,
		Address:       address,
		CompanyEmail:  companyEmail,
		Months:        defaultMonths(),
	}

	if errKey := validateSetupInput(adminName, adminEmail, adminPassword, adminPasswordConfirm, companyName, businessID); errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
		s.render(w, r, http.StatusUnprocessableEntity, "setup.html", view)
		return
	}
	if iban != "" {
		if iban, err = payment.NormalizeIBAN(iban); err != nil {
			view.ErrorMsg = i18n.T(lang, "settings.err_iban")
			s.render(w, r, http.StatusUnprocessableEntity, "setup.html", view)
			return
		}
	}

	cal := tax.Calendar{BookStartDate: bookStartDate, VATStartDate: vatStartDate, VATEndDate: vatEndDate}
	if dateErr := cal.ValidateDates(); dateErr != nil {
		view.ErrorMsg = i18n.T(lang, "setup.err_calendar")
		s.render(w, r, http.StatusUnprocessableEntity, "setup.html", view)
		return
	}

	pwHash, err := auth.HashPassword(adminPassword)
	if err != nil {
		if errors.Is(err, auth.ErrWeakPassword) {
			view.ErrorMsg = i18n.T(lang, "setup.err_password_len")
			s.render(w, r, http.StatusUnprocessableEntity, "setup.html", view)
			return
		}
		slog.Error("hash setup password", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}

	now := time.Now().UTC().Format(time.RFC3339)
	vatRegInt := 0
	if vatRegistered {
		vatRegInt = 1
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		slog.Error("begin setup tx", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var existing int
	if scanErr := tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM users`).Scan(&existing); scanErr != nil {
		slog.Error("recheck users in setup tx", "error", scanErr)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}
	if existing > 0 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	res, err := tx.ExecContext(
		r.Context(),
		`INSERT INTO users (email, name, password_hash, role, created_at) VALUES (?, ?, ?, 'admin', ?)`,
		adminEmail, adminName, pwHash, now,
	)
	if err != nil {
		slog.Error("insert setup admin", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}
	userID, err := res.LastInsertId()
	if err != nil {
		slog.Error("setup admin id", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}

	if _, execErr := tx.ExecContext(
		r.Context(),
		`INSERT INTO company (
			id, name, business_id, vat_number, vat_registered, vat_period,
			fy_start_month, book_start_date, vat_start_date, vat_end_date, address, email, iban, bank_name, created_at, onboarded_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		companyName, businessID, vatNumber, vatRegInt, vatPeriod,
		fyStartMonth, bookStartDate, vatStartDate, vatEndDate, address, companyEmail, iban, bankName, now, now,
	); execErr != nil {
		slog.Error("insert company", "error", execErr)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}

	if bankName != "" {
		if _, execErr := tx.ExecContext(
			r.Context(),
			`UPDATE accounts SET name_fi = ?, name_en = ? WHERE code = '1910'`,
			bankName, bankName,
		); execErr != nil {
			slog.Error("rename bank account 1910", "error", execErr)
			view.ErrorMsg = i18n.T(lang, "err.internal")
			s.render(w, r, http.StatusInternalServerError, "setup.html", view)
			return
		}
	}

	if _, execErr := tx.ExecContext(
		r.Context(),
		`INSERT INTO audit_log (at, user_id, action, entity, entity_id, detail) VALUES (?, ?, 'setup_completed', 'company', 1, ?)`,
		now, userID, companyName,
	); execErr != nil {
		slog.Error("write setup audit log", "error", execErr)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}

	if commitErr := tx.Commit(); commitErr != nil {
		slog.Error("commit setup tx", "error", commitErr)
		view.ErrorMsg = i18n.T(lang, "err.internal")
		s.render(w, r, http.StatusInternalServerError, "setup.html", view)
		return
	}

	rawToken, _, err := auth.CreateSession(r.Context(), s.db, userID)
	if err != nil {
		slog.Error("create session after setup", "error", err)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	s.setSessionCookie(w, rawToken)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func validateSetupInput(adminName, adminEmail, password, confirm, companyName, businessID string) string {
	if adminName == "" || adminEmail == "" || password == "" || confirm == "" {
		return "setup.err_required"
	}
	if !strings.Contains(adminEmail, "@") {
		return "setup.err_email"
	}
	if len(password) < auth.MinPasswordLength {
		return "setup.err_password_len"
	}
	if password != confirm {
		return "setup.err_password_mismatch"
	}
	if companyName == "" {
		return "setup.err_company_name"
	}
	if businessID == "" {
		return "setup.err_business_id"
	}
	return ""
}
