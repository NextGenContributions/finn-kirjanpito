package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/config"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
)

// Server wires HTTP routes, templates, DB access, and authentication state.
type Server struct {
	cfg       config.Config
	db        *sql.DB
	version   string
	templates *pageTemplates
	limiter   *auth.RateLimiter
	fileStore *files.Store
	handler   http.Handler
}

// NewServer constructs a configured HTTP Server ready to serve requests.
func NewServer(cfg config.Config, db *sql.DB, version string) (*Server, error) {
	tmpls, err := loadTemplates()
	if err != nil {
		return nil, err
	}
	if version == "" {
		version = "dev"
	}

	s := &Server{
		cfg:       cfg,
		db:        db,
		version:   version,
		templates: tmpls,
		limiter:   auth.NewRateLimiter(auth.DefaultMaxLoginAttempts, auth.DefaultLoginWindow),
		fileStore: files.NewStore(cfg.DataDir),
	}

	mux := http.NewServeMux()

	staticSub, err := fs.Sub(embeddedFS, "static")
	if err != nil {
		return nil, err
	}
	staticFS := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		staticFS.ServeHTTP(w, r)
	}))

	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("POST /lang", s.handleLang)

	mux.HandleFunc("GET /setup", s.handleSetupGet)
	mux.HandleFunc("POST /setup", s.handleSetupPost)

	mux.HandleFunc("GET /login", s.requireSetupDone(s.handleLoginGet))
	mux.HandleFunc("POST /login", s.requireSetupDone(s.handleLoginPost))
	mux.HandleFunc("POST /logout", s.handleLogout)

	mux.HandleFunc("GET /{$}", s.requireAuth(s.handleDashboard))

	// Chart of accounts
	mux.HandleFunc("GET /accounts", s.requireAuth(s.handleAccountsList))
	mux.HandleFunc("POST /accounts", s.requireAuth(s.handleAccountsCreate))
	mux.HandleFunc("POST /accounts/{id}/archive", s.requireAuth(s.handleAccountsArchive))

	// Contacts
	mux.HandleFunc("GET /contacts", s.requireAuth(s.handleContactsList))
	mux.HandleFunc("POST /contacts", s.requireAuth(s.handleContactsCreate))
	mux.HandleFunc("POST /contacts/{id}", s.requireAuth(s.handleContactsUpdate))

	// Sales invoices
	mux.HandleFunc("GET /sales", s.requireAuth(s.handleSalesList))
	mux.HandleFunc("GET /sales/csv", s.requireAuth(s.handleSalesCSV))
	mux.HandleFunc("GET /sales/new", s.requireAuth(s.handleSalesNew))
	mux.HandleFunc("POST /sales", s.requireAuth(s.handleSalesCreate))
	mux.HandleFunc("GET /sales/{id}", s.requireAuth(s.handleSalesDetail))
	mux.HandleFunc("POST /sales/{id}", s.requireAuth(s.handleSalesUpdate))
	mux.HandleFunc("POST /sales/{id}/finalise", s.requireAuth(s.handleSalesFinalise))
	mux.HandleFunc("GET /sales/{id}/print", s.requireAuth(s.handleSalesPrint))
	mux.HandleFunc("POST /sales/{id}/pay", s.requireAuth(s.handleSalesPay))
	mux.HandleFunc("POST /sales/{id}/credit", s.requireAuth(s.handleSalesCredit))

	// Purchase invoices
	mux.HandleFunc("GET /purchases", s.requireAuth(s.handlePurchasesList))
	mux.HandleFunc("GET /purchases/csv", s.requireAuth(s.handlePurchasesCSV))
	mux.HandleFunc("GET /purchases/new", s.requireAuth(s.handlePurchasesNew))
	mux.HandleFunc("POST /purchases", s.requireAuth(s.handlePurchasesCreate))
	mux.HandleFunc("GET /purchases/{id}", s.requireAuth(s.handlePurchasesDetail))
	mux.HandleFunc("POST /purchases/{id}/voucher", s.requireAuth(s.handlePurchasesVoucher))
	mux.HandleFunc("POST /purchases/{id}/pay", s.requireAuth(s.handlePurchasesPay))
	mux.HandleFunc("POST /purchases/{id}/reverse", s.requireAuth(s.handlePurchasesReverse))

	// Authenticated receipt/voucher downloads
	mux.HandleFunc("GET /files/{id}", s.requireAuth(s.handleFileGet))
	mux.HandleFunc("GET /vouchers/{id}", s.requireAuth(s.handleFileGet))

	// General journal
	mux.HandleFunc("GET /journal", s.requireAuth(s.handleJournalList))
	mux.HandleFunc("GET /journal/csv", s.requireAuth(s.handleJournalCSV))
	mux.HandleFunc("GET /journal/new", s.requireAuth(s.handleJournalNew))
	mux.HandleFunc("POST /journal", s.requireAuth(s.handleJournalCreate))
	mux.HandleFunc("GET /journal/{id}", s.requireAuth(s.handleJournalDetail))
	mux.HandleFunc("POST /journal/{id}/reverse", s.requireAuth(s.handleJournalReverse))
	mux.HandleFunc("POST /journal/{id}/vouchers", s.requireAuth(s.handleJournalVoucher))

	// VAT returns
	mux.HandleFunc("GET /vat", s.requireAuth(s.handleVATList))
	mux.HandleFunc("GET /vat/{period}", s.requireAuth(s.handleVATDetail))
	mux.HandleFunc("POST /vat/{period}/file", s.requireAuth(s.handleVATFile))
	mux.HandleFunc("GET /vat/{period}/csv", s.requireAuth(s.handleVATCSV))

	// Bank import & reconciliation
	mux.HandleFunc("GET /bank", s.requireAuth(s.handleBankList))
	mux.HandleFunc("POST /bank/preview", s.requireAuth(s.handleBankPreview))
	mux.HandleFunc("POST /bank/import", s.requireAuth(s.handleBankImport))
	mux.HandleFunc("POST /bank/{id}/match-invoice", s.requireAuth(s.handleBankMatchInvoice))
	mux.HandleFunc("POST /bank/{id}/create-entry", s.requireAuth(s.handleBankCreateEntry))
	mux.HandleFunc("POST /bank/{id}/ignore", s.requireAuth(s.handleBankIgnore))

	// Reports
	mux.HandleFunc("GET /reports", s.requireAuth(s.handleReportsIndex))
	mux.HandleFunc("GET /reports/trial-balance", s.requireAuth(s.handleReportTrialBalance))
	mux.HandleFunc("GET /reports/income-statement", s.requireAuth(s.handleReportIncomeStatement))
	mux.HandleFunc("GET /reports/balance-sheet", s.requireAuth(s.handleReportBalanceSheet))
	mux.HandleFunc("GET /reports/monthly-pl", s.requireAuth(s.handleReportMonthlyPL))

	// Year end
	mux.HandleFunc("GET /year-end", s.requireAuth(s.handleYearEndIndex))
	mux.HandleFunc("GET /year-end/{year}", s.requireAuth(s.handleYearEnd))
	mux.HandleFunc("POST /year-end/{year}/assets", s.requireAuth(s.handleYearEndAssetCreate))
	mux.HandleFunc("POST /year-end/{year}/assets/{id}", s.requireAuth(s.handleYearEndAssetUpdate))
	mux.HandleFunc("POST /year-end/{year}/assets/{id}/delete", s.requireAuth(s.handleYearEndAssetDelete))
	mux.HandleFunc("POST /year-end/{year}/depreciate", s.requireAuth(s.handleYearEndDepreciate))
	mux.HandleFunc("POST /year-end/{year}/close", s.requireAuth(s.handleYearEndClose))
	mux.HandleFunc("POST /year-end/{year}/notes", s.requireAuth(s.handleYearEndNotes))
	mux.HandleFunc("POST /year-end/{year}/lock", s.requireAuth(s.handleYearEndLock))
	mux.HandleFunc("GET /year-end/{year}/pack", s.requireAuth(s.handleYearEndPack))

	// Deadlines
	mux.HandleFunc("GET /deadlines", s.requireAuth(s.handleDeadlinesList))
	mux.HandleFunc("POST /deadlines/{id}/toggle", s.requireAuth(s.handleDeadlineToggle))

	// Help centre & glossary
	mux.HandleFunc("GET /help", s.requireAuth(s.handleHelpIndex))
	mux.HandleFunc("GET /help/{slug}", s.requireAuth(s.handleHelpArticle))
	mux.HandleFunc("GET /glossary", s.requireAuth(s.handleGlossary))

	// Settings, period locks, retention, backup & audit log
	mux.HandleFunc("GET /settings", s.requireAuth(s.handleSettingsGet))
	mux.HandleFunc("POST /settings/company", s.requireAuth(s.handleSettingsCompanyPost))
	mux.HandleFunc("POST /settings/language", s.requireAuth(s.handleSettingsLanguagePost))
	mux.HandleFunc("POST /settings/users", s.requireAuth(s.handleSettingsUsersPost))
	mux.HandleFunc("POST /settings/password", s.requireAuth(s.handleSettingsPasswordPost))
	mux.HandleFunc("GET /settings/locks", s.requireAuth(s.handleSettingsLocksGet))
	mux.HandleFunc("POST /settings/locks/{period}/unlock", s.requireAuth(s.handleSettingsLockUnlock))
	mux.HandleFunc("GET /settings/retention", s.requireAuth(s.handleSettingsRetentionGet))
	mux.HandleFunc("GET /settings/backup", s.requireAuth(s.handleSettingsBackupGet))
	mux.HandleFunc("GET /settings/backup/download", s.requireAuth(s.handleSettingsBackupDownload))
	mux.HandleFunc("POST /settings/backup/run", s.requireAuth(s.handleSettingsBackupRun))
	mux.HandleFunc("GET /settings/audit", s.requireAuth(s.handleSettingsAuditGet))

	s.handler = recoverPanic(
		requestLogger(
			securityHeaders(
				s.withSessionAndCSRF(mux),
			),
		),
	)
	return s, nil
}

// Handler returns the root http.Handler with all middleware attached.
func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	err := s.db.PingContext(ctx)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "error",
			"db":     "unavailable",
		})
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status": "ok",
		"db":     "ok",
	})
}
