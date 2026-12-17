package web

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/payment"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

type settingsView struct {
	baseView
	Company    invoicing.CompanyProfile
	Users      []auth.User
	Months     []int
	IsAdmin    bool
	SuccessMsg string
}

type settingsLocksView struct {
	baseView
	Locks      []ledger.PeriodLock
	Released   []ledger.PeriodLock
	IsAdmin    bool
	SuccessMsg string
	// ErrorDetail names the reasons and reopen workflows behind a refused unlock.
	ErrorDetail []ledger.ActiveLock
}

type settingsRetentionView struct {
	baseView
	Company    invoicing.CompanyProfile
	Items      []reports.RetentionItem
	IsAdmin    bool
	SuccessMsg string
}

type settingsBackupView struct {
	baseView
	Backups    []db.BackupFile
	BackupsDir string
	IsAdmin    bool
	SuccessMsg string
}

type settingsAuditView struct {
	baseView
	Entries    []ledger.AuditEntry
	Page       int
	TotalPages int
	TotalCount int
	HasPrev    bool
	HasNext    bool
	PrevPage   int
	NextPage   int
}

func requireAdminUser(r *http.Request) (auth.Session, bool) {
	sess, ok := sessionFromContext(r.Context())
	if !ok || sess.User.Role != "admin" {
		return auth.Session{}, false
	}
	return sess, true
}

func (s *Server) renderForbidden(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	http.Error(w, i18n.T(lang, "settings.err_admin_only"), http.StatusForbidden)
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	s.renderSettings(w, r, http.StatusOK, "", savedSuccessKey(r.URL.Query().Get("saved")))
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, status int, errKey, successKey string) {
	lang := i18n.DetectLang(r)
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for settings", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	users, err := auth.ListUsers(r.Context(), s.db)
	if err != nil {
		slog.Error("list users for settings", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	_, isAdmin := requireAdminUser(r)

	view := settingsView{
		baseView: s.newBaseView(r, "settings.title", "settings"),
		Company:  comp,
		Users:    users,
		Months:   defaultMonths(),
		IsAdmin:  isAdmin,
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	if successKey != "" {
		view.SuccessMsg = i18n.T(lang, successKey)
	}
	s.render(w, r, status, "settings.html", view)
}

func (s *Server) handleSettingsCompanyPost(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}

	fyStart, err := strconv.Atoi(strings.TrimSpace(r.FormValue("fy_start_month")))
	if err != nil || fyStart < 1 || fyStart > 12 {
		fyStart = 1
	}
	vatReg := r.FormValue("vat_registered") == "1" ||
		strings.EqualFold(r.FormValue("vat_registered"), "on") ||
		strings.EqualFold(r.FormValue("vat_registered"), "true")

	prof, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for settings update", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	expected := prof
	prof.Name, prof.BusinessID = r.FormValue("company_name"), r.FormValue("business_id")
	prof.VATRegistered, prof.VATNumber, prof.VATPeriod, prof.FYStartMonth = vatReg, r.FormValue("vat_number"), r.FormValue("vat_period"), fyStart
	prof.VATStartDate, prof.VATEndDate, prof.BookStartDate = r.FormValue("vat_start_date"), r.FormValue("vat_end_date"), r.FormValue("book_start_date")
	prof.BankName, prof.IBAN, prof.Email, prof.Address = r.FormValue("bank_name"), r.FormValue("iban"), r.FormValue("company_email"), r.FormValue("address")

	for name, field := range map[string]*string{
		"payment_reference_base": &prof.PaymentReferenceBase, "bic": &prof.BIC,
		"einvoice_address": &prof.EInvoiceAddress, "einvoice_operator": &prof.EInvoiceOperator,
		"vat_payment_beneficiary": &prof.VATPayment.Beneficiary, "vat_payment_iban": &prof.VATPayment.IBAN,
		"vat_payment_reference": &prof.VATPayment.Reference, "vat_payment_source": &prof.VATPayment.Source,
	} {
		if r.PostForm.Has(name) {
			*field = r.PostForm.Get(name)
		}
	}
	for name, field := range map[string]*int{
		"default_payment_terms_days": &prof.DefaultPaymentTermsDays, "late_interest_margin_bp": &prof.LateInterestMarginBP,
	} {
		if r.PostForm.Has(name) {
			if *field, err = strconv.Atoi(strings.TrimSpace(r.PostForm.Get(name))); err != nil {
				s.renderSettings(w, r, http.StatusUnprocessableEntity, "settings.err_payment", "")
				return
			}
		}
	}

	if err = prof.Calendar().ValidateDates(); err != nil {
		s.renderSettings(w, r, http.StatusUnprocessableEntity, "setup.err_calendar", "")
		return
	}
	if err = invoicing.UpdateCompanyProfileIfUnchanged(r.Context(), s.db, prof, expected, currentUserID(r)); err != nil {
		status, key := http.StatusUnprocessableEntity, "settings.err_company"
		switch {
		case errors.Is(err, payment.ErrAuthorityDetails):
			key = "settings.err_vat_payment"
		case errors.Is(err, payment.ErrIBAN):
			key = "settings.err_iban"
		case errors.Is(err, payment.ErrBIC):
			key = "settings.err_bic"
		case errors.Is(err, invoicing.ErrPaymentSettings):
			key = "settings.err_payment"
		case errors.Is(err, invoicing.ErrCompanyChanged):
			status, key = http.StatusConflict, "settings.err_company_changed"
		case errors.Is(err, invoicing.ErrDepreciationCalendar):
			status, key = http.StatusConflict, "schedules.calendar_frozen"
		}
		s.renderSettings(w, r, status, key, "")
		return
	}
	if _, syncErr := tax.SyncDeadlines(r.Context(), s.db, time.Now().UTC()); syncErr != nil {
		slog.Error("sync deadlines after company update", "error", syncErr)
	}
	http.Redirect(w, r, "/settings?saved=company", http.StatusSeeOther)
}

func (s *Server) handleSettingsLanguagePost(w http.ResponseWriter, r *http.Request) {
	lang := i18n.Normalize(r.FormValue("default_lang"))
	if _, isAdmin := requireAdminUser(r); isAdmin {
		if err := invoicing.UpdateDefaultLang(r.Context(), s.db, lang, currentUserID(r)); err != nil {
			slog.Error("update default language", "error", err)
			s.renderSettings(w, r, http.StatusInternalServerError, "err.internal", "")
			return
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     i18n.CookieName,
		Value:    lang,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.CookieSecure,
		MaxAge:   365 * 24 * 3600,
	})
	http.Redirect(w, r, "/settings?saved=language", http.StatusSeeOther)
}

func (s *Server) handleSettingsUsersPost(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	email := auth.NormalizeEmail(r.FormValue("email"))
	password := r.FormValue("password")
	role := strings.TrimSpace(r.FormValue("role"))

	uid, err := auth.CreateUser(r.Context(), s.db, email, name, password, role)
	if err != nil {
		errKey := "settings.err_user_create"
		if errors.Is(err, auth.ErrWeakPassword) {
			errKey = "setup.err_password_len"
		}
		s.renderSettings(w, r, http.StatusUnprocessableEntity, errKey, "")
		return
	}

	if auditErr := ledger.WriteAudit(r.Context(), s.db, currentUserID(r), "user_created", "users", &uid, email+" ("+role+")"); auditErr != nil {
		slog.Error("audit user creation", "error", auditErr)
	}
	http.Redirect(w, r, "/settings?saved=user", http.StatusSeeOther)
}

func (s *Server) handleSettingsPasswordPost(w http.ResponseWriter, r *http.Request) {
	sess, ok := sessionFromContext(r.Context())
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	currentPW := r.FormValue("current_password")
	newPW := r.FormValue("new_password")
	confirmPW := r.FormValue("confirm_password")

	if newPW != confirmPW {
		s.renderSettings(w, r, http.StatusUnprocessableEntity, "setup.err_password_mismatch", "")
		return
	}

	err := auth.ChangeOwnPassword(r.Context(), s.db, sess.UserID, currentPW, newPW, sess.TokenHash)
	if err != nil {
		errKey := "err.internal"
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, auth.ErrInvalidCredentials):
			errKey = "settings.err_current_password"
			status = http.StatusUnprocessableEntity
		case errors.Is(err, auth.ErrWeakPassword):
			errKey = "setup.err_password_len"
			status = http.StatusUnprocessableEntity
		}
		s.renderSettings(w, r, status, errKey, "")
		return
	}

	uid := sess.UserID
	if auditErr := ledger.WriteAudit(r.Context(), s.db, &uid, "password_changed", "users", &uid, sess.User.Email); auditErr != nil {
		slog.Error("audit password change", "error", auditErr)
	}
	http.Redirect(w, r, "/settings?saved=password", http.StatusSeeOther)
}

func (s *Server) handleSettingsLocksGet(w http.ResponseWriter, r *http.Request) {
	s.renderSettingsLocks(w, r, http.StatusOK, "", savedSuccessKey(r.URL.Query().Get("saved")))
}

func (s *Server) renderSettingsLocks(w http.ResponseWriter, r *http.Request, status int, errKey, successKey string) {
	lang := i18n.DetectLang(r)
	locks, err := ledger.ListPeriodLocks(r.Context(), s.db)
	if err != nil {
		slog.Error("list period locks", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	released, err := ledger.ListReleasedLocks(r.Context(), s.db, 50)
	if err != nil {
		slog.Error("list released period locks", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	_, isAdmin := requireAdminUser(r)
	view := settingsLocksView{
		baseView: s.newBaseView(r, "settings.locks_title", "settings"),
		Locks:    locks,
		Released: released,
		IsAdmin:  isAdmin,
	}
	if errKey != "" {
		view.ErrorMsg = i18n.T(lang, errKey)
	}
	if successKey != "" {
		view.SuccessMsg = i18n.T(lang, successKey)
	}
	s.render(w, r, status, "settings_locks.html", view)
}

func (s *Server) handleSettingsLockUnlock(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}

	period := strings.TrimSpace(r.PathValue("period"))
	confirm := r.FormValue("confirm")
	if confirm != "1" && !strings.EqualFold(confirm, "on") && !strings.EqualFold(confirm, "true") {
		s.renderSettingsLocks(w, r, http.StatusUnprocessableEntity, "settings.err_unlock_confirm", "")
		return
	}

	reason := strings.TrimSpace(r.FormValue("reason"))
	if err := ledger.UnlockPeriod(r.Context(), s.db, period, currentUserID(r), reason); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		var cre *ledger.ControlledReopenError
		if errors.As(err, &cre) {
			s.renderSettingsLocksRefused(w, r, cre.Reasons)
			return
		}
		errKey := controlErrKey(err)
		if errors.Is(err, ledger.ErrInvalidPeriod) {
			errKey = "settings.err_lock_period"
		} else if errKey == "" {
			slog.Error("unlock period", "period", period, "error", err)
			errKey = "err.internal"
		}
		s.renderSettingsLocks(w, r, http.StatusUnprocessableEntity, errKey, "")
		return
	}
	http.Redirect(w, r, "/settings/locks?saved=unlocked", http.StatusSeeOther)
}

// renderSettingsLocksRefused explains that a filed VAT return or sealed year
// can only be reopened through its own workflow, with links to it.
func (s *Server) renderSettingsLocksRefused(w http.ResponseWriter, r *http.Request, reasons []ledger.ActiveLock) {
	lang := i18n.DetectLang(r)
	locks, err := ledger.ListPeriodLocks(r.Context(), s.db)
	if err != nil {
		slog.Error("list period locks", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	released, err := ledger.ListReleasedLocks(r.Context(), s.db, 50)
	if err != nil {
		slog.Error("list released period locks", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	view := settingsLocksView{
		baseView:    s.newBaseView(r, "settings.locks_title", "settings"),
		Locks:       locks,
		Released:    released,
		IsAdmin:     true,
		ErrorDetail: reasons,
	}
	view.ErrorMsg = i18n.T(lang, "settings.err_unlock_controlled")
	s.render(w, r, http.StatusConflict, "settings_locks.html", view)
}

// handleSettingsLockManual adds an administrator's manual lock with a reason.
func (s *Server) handleSettingsLockManual(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	period := strings.TrimSpace(r.FormValue("period"))
	note := strings.TrimSpace(r.FormValue("reason"))
	if err := ledger.LockPeriodManual(r.Context(), s.db, period, currentUserID(r), note); err != nil {
		errKey := controlErrKey(err)
		if errors.Is(err, ledger.ErrInvalidPeriod) {
			errKey = "settings.err_lock_period"
		} else if errKey == "" {
			slog.Error("manual lock", "period", period, "error", err)
			errKey = "err.internal"
		}
		s.renderSettingsLocks(w, r, http.StatusUnprocessableEntity, errKey, "")
		return
	}
	http.Redirect(w, r, "/settings/locks?saved=locked", http.StatusSeeOther)
}

func (s *Server) handleSettingsRetentionGet(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	if err != nil {
		slog.Error("load company for retention", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	items, err := reports.ListRetentionSchedule(r.Context(), s.db, time.Now().UTC())
	if err != nil {
		slog.Error("list retention schedule", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	_, isAdmin := requireAdminUser(r)
	s.render(w, r, http.StatusOK, "settings_retention.html", settingsRetentionView{
		baseView: s.newBaseView(r, "settings.retention_title", "settings"),
		Company:  comp,
		Items:    items,
		IsAdmin:  isAdmin,
	})
}

func (s *Server) handleSettingsBackupGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	if r.URL.Query().Get("format") == "zip" {
		s.serveBackupZipDownload(w, r)
		return
	}
	lang := i18n.DetectLang(r)
	backupsDir := filepath.Join(s.cfg.DataDir, "backups")
	backups, err := db.ListBackups(backupsDir)
	if err != nil {
		slog.Error("list backups", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	view := settingsBackupView{
		baseView:   s.newBaseView(r, "settings.backup_title", "settings"),
		Backups:    backups,
		BackupsDir: backupsDir,
		IsAdmin:    true,
	}
	if sk := savedSuccessKey(r.URL.Query().Get("saved")); sk != "" {
		view.SuccessMsg = i18n.T(lang, sk)
	}
	s.render(w, r, http.StatusOK, "settings_backup.html", view)
}

func (s *Server) handleSettingsBackupDownload(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	s.serveBackupZipDownload(w, r)
}

func (s *Server) serveBackupZipDownload(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	filename := fmt.Sprintf("finn-kirjanpito-backup-%s.zip", time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	if err := db.WriteBackupZip(r.Context(), s.db, s.cfg.DataDir, s.version, w); err != nil {
		slog.Error("write backup zip", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	if auditErr := ledger.WriteAudit(r.Context(), s.db, currentUserID(r), "backup_downloaded", "backup", nil, filename); auditErr != nil {
		slog.Error("audit backup download", "error", auditErr)
	}
}

func (s *Server) handleSettingsBackupRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	lang := i18n.DetectLang(r)
	path, err := db.RunBackupNow(r.Context(), s.db, s.cfg.DataDir, db.DefaultBackupKeep, time.Now().UTC())
	if err != nil {
		slog.Error("run manual backup", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	if auditErr := ledger.WriteAudit(r.Context(), s.db, currentUserID(r), "backup_created", "backup", nil, filepath.Base(path)); auditErr != nil {
		slog.Error("audit backup run", "error", auditErr)
	}
	http.Redirect(w, r, "/settings/backup?saved=backup", http.StatusSeeOther)
}

func (s *Server) handleSettingsAuditGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	lang := i18n.DetectLang(r)
	const pageSize = 50
	page, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	if err != nil || page < 1 {
		page = 1
	}

	totalCount, err := ledger.CountAuditLog(r.Context(), s.db)
	if err != nil {
		slog.Error("count audit log", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	totalPages := (totalCount + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
	}
	offset := (page - 1) * pageSize

	entries, err := ledger.ListAuditLogPage(r.Context(), s.db, pageSize, offset)
	if err != nil {
		slog.Error("list audit log page", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}

	s.render(w, r, http.StatusOK, "settings_audit.html", settingsAuditView{
		baseView:   s.newBaseView(r, "settings.audit_title", "settings"),
		Entries:    entries,
		Page:       page,
		TotalPages: totalPages,
		TotalCount: totalCount,
		HasPrev:    page > 1,
		HasNext:    page < totalPages,
		PrevPage:   page - 1,
		NextPage:   page + 1,
	})
}

func savedSuccessKey(code string) string {
	switch code {
	case "company":
		return "settings.saved_company"
	case "language":
		return "settings.saved_language"
	case "user":
		return "settings.saved_user"
	case "password":
		return "settings.saved_password"
	case "unlocked":
		return "settings.saved_unlocked"
	case "locked":
		return "settings.saved_locked"
	case "backup":
		return "settings.saved_backup"
	default:
		return ""
	}
}
