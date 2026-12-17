package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"time"

	embeddedDocs "github.com/nextgencontributions/finn-kirjanpito/docs"
	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/config"
	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
	docindex "github.com/nextgencontributions/finn-kirjanpito/internal/docs"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/mcp"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
	"github.com/nextgencontributions/finn-kirjanpito/internal/websearch"
)

// Server wires HTTP routes, templates, DB access, and authentication state.
type Server struct {
	cfg               config.Config
	db                *sql.DB
	version           string
	templates         *pageTemplates
	limiter           *auth.RateLimiter
	fileStore         *files.Store
	docsIndex         *docindex.Index
	tools             *tools.Registry
	memory            *agent.MemoryStore
	agentStore        *agent.Store
	assistantLimiter  *assistantRateLimiter
	assistant         *agent.Agent
	agentAttachments  *agent.AttachmentStore
	webSearchSettings *websearch.SettingsStore
	handler           http.Handler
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

	helpFS, err := HelpFS()
	if err != nil {
		return nil, err
	}
	docsIndex, err := docindex.NewIndex(embeddedDocs.FS, helpFS)
	if err != nil {
		return nil, err
	}
	webSearchSettings := &websearch.SettingsStore{
		DB: db, Box: settingscrypto.SecretBox{DataDir: cfg.DataDir, Key: cfg.SettingsEncryptionKey},
	}
	webSearch := websearch.NewService(webSearchSettings)
	s := &Server{
		cfg:               cfg,
		db:                db,
		version:           version,
		templates:         tmpls,
		limiter:           auth.NewRateLimiter(auth.DefaultMaxLoginAttempts, auth.DefaultLoginWindow),
		fileStore:         files.NewStore(cfg.DataDir),
		docsIndex:         docsIndex,
		tools:             tools.NewRegistry(webSearch),
		memory:            agent.NewMemoryStore(cfg.DataDir, db),
		agentStore:        agent.NewStore(db),
		assistantLimiter:  newAssistantRateLimiter(),
		agentAttachments:  agent.NewAttachmentStore(cfg.DataDir, db),
		webSearchSettings: webSearchSettings,
	}
	s.assistant = agent.New(s.agentStore, &agent.SettingsStore{
		DB: db, Box: settingscrypto.SecretBox{DataDir: cfg.DataDir, Key: cfg.SettingsEncryptionKey},
	}, s.memory, s.tools)
	s.assistant.Tools.DocsIndex = docsIndex
	s.assistant.Tools.FileStore = s.fileStore
	s.assistant.Tools.DataDir = cfg.DataDir
	s.assistant.Tools.WebSearch = webSearch
	s.assistant.Attachments = s.agentAttachments

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.New(db, s.tools, docsIndex, s.fileStore, cfg.DataDir, version, embeddedDocs.FS, helpFS))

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
	mux.HandleFunc("POST /theme", s.handleTheme)

	mux.HandleFunc("GET /setup", s.handleSetupGet)
	mux.HandleFunc("POST /setup", s.handleSetupPost)

	mux.HandleFunc("GET /login", s.requireSetupDone(s.handleLoginGet))
	mux.HandleFunc("POST /login", s.requireSetupDone(s.handleLoginPost))
	mux.HandleFunc("POST /logout", s.handleLogout)

	mux.HandleFunc("GET /{$}", s.requireAuth(s.handleDashboard))

	// Chart of accounts
	mux.HandleFunc("GET /accounts", s.requireAuth(s.handleAccountsList))
	mux.HandleFunc("POST /accounts", s.requireAuth(s.handleAccountsCreate))
	mux.HandleFunc("GET /accounts/{id}/edit", s.requireAuth(s.handleAccountEdit))
	mux.HandleFunc("POST /accounts/{id}/edit", s.requireAdmin(s.handleAccountEdit))
	mux.HandleFunc("POST /accounts/{id}/archive", s.requireAuth(s.handleAccountsArchive))
	mux.HandleFunc("POST /accounts/validate-chart", s.requireAuth(s.handleChartValidation))
	mux.HandleFunc("GET /products", s.requireAuth(s.handleProducts))
	mux.HandleFunc("POST /products", s.requireAuth(s.handleProducts))
	mux.HandleFunc("GET /products/{id}/edit", s.requireAuth(s.handleProducts))
	mux.HandleFunc("POST /products/{id}/edit", s.requireAuth(s.handleProducts))
	mux.HandleFunc("GET /products/{id}/line-defaults", s.requireAuth(s.handleProductLineDefaults))
	mux.HandleFunc("GET /opening", s.requireAuth(s.handleOpening))
	mux.HandleFunc("POST /opening/draft", s.requireAuth(s.handleOpeningDraft))
	mux.HandleFunc("POST /opening/post", s.requireAdmin(s.handleOpeningPost))
	mux.HandleFunc("POST /opening/edit", s.requireAuth(s.handleOpeningEdit))
	mux.HandleFunc("POST /opening/discard", s.requireAuth(s.handleOpeningDiscard))
	mux.HandleFunc("POST /opening/skip", s.requireAdmin(s.handleOpeningSkip))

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
	mux.HandleFunc("GET /sales/{id}/document", s.requireAuth(s.handleSalesDocument))
	mux.HandleFunc("POST /sales/{id}/deliveries", s.requireAuth(s.handleSalesDelivery))

	// Sales credit notes
	mux.HandleFunc("GET /credit-notes/csv", s.requireAuth(s.handleCreditNotesCSV))
	mux.HandleFunc("GET /credit-notes/{id}", s.requireAuth(s.handleCreditNoteDetail))
	mux.HandleFunc("GET /credit-notes/{id}/print", s.requireAuth(s.handleCreditNotePrint))
	mux.HandleFunc("GET /credit-notes/{id}/document", s.requireAuth(s.handleCreditNoteDocument))
	mux.HandleFunc("POST /credit-notes/{id}/deliveries", s.requireAuth(s.handleCreditNoteDelivery))

	// Purchase invoices
	mux.HandleFunc("GET /purchases", s.requireAuth(s.handlePurchasesList))
	mux.HandleFunc("GET /purchases/csv", s.requireAuth(s.handlePurchasesCSV))
	mux.HandleFunc("GET /purchases/new", s.requireAuth(s.handlePurchasesNew))
	mux.HandleFunc("GET /purchases/import", s.requireAuth(s.handlePurchaseImportForm))
	mux.HandleFunc("POST /purchases/import", s.requireAuth(s.handlePurchaseImportUpload))
	mux.HandleFunc("GET /purchase-imports/{id}", s.requireAuth(s.handlePurchaseImportReview))
	mux.HandleFunc("POST /purchase-imports/{id}", s.requireAuth(s.handlePurchaseImportSave))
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
	mux.HandleFunc("POST /journal/{id}/undo-payment", s.requireAuth(s.handleJournalUndoPayment))
	mux.HandleFunc("POST /journal/{id}/vouchers", s.requireAuth(s.handleJournalVoucher))
	mux.HandleFunc("POST /journal/{id}/vat-classify", s.requireAuth(s.handleJournalVATClassify))

	// VAT returns
	mux.HandleFunc("GET /vat", s.requireAuth(s.handleVATList))
	mux.HandleFunc("GET /vat/eu-sales-list", s.requireAuth(s.handleEUSalesList))
	mux.HandleFunc("GET /vat/eu-sales-list/month/{period}", s.requireAuth(s.handleEUSalesDetail))
	mux.HandleFunc("GET /vat/eu-sales-list/month/{period}/{format}", s.requireAuth(s.handleEUSalesExport))
	mux.HandleFunc("POST /vat/eu-sales-list/month/{period}/{action}", s.requireAuth(s.handleEUSalesAction))
	mux.HandleFunc("GET /vat/{period}", s.requireAuth(s.handleVATDetail))
	mux.HandleFunc("POST /vat/{period}/file", s.requireAuth(s.handleVATFile))
	mux.HandleFunc("POST /vat/{period}/reopen", s.requireAuth(s.handleVATReopen))
	mux.HandleFunc("GET /vat/{period}/csv", s.requireAuth(s.handleVATCSV))
	mux.HandleFunc("POST /vat/{period}/submit", s.requireAuth(s.handleVATSubmit))
	mux.HandleFunc("POST /vat/{period}/accept", s.requireAuth(s.handleVATAccept))
	mux.HandleFunc("POST /vat/{period}/correct", s.requireAuth(s.handleVATCorrect))
	mux.HandleFunc("POST /vat/{period}/settlements", s.requireAuth(s.handleVATSettlementCreate))
	mux.HandleFunc("POST /vat/{period}/settlements/{id}/reverse", s.requireAuth(s.handleVATSettlementReverse))
	mux.HandleFunc("GET /vat/{period}/revisions/{rev}/summary", s.requireAuth(s.handleVATRevisionSummary))

	// Bank import & reconciliation
	mux.HandleFunc("GET /bank", s.requireAuth(s.handleBankList))
	mux.HandleFunc("POST /bank/preview", s.requireAuth(s.handleBankPreview))
	mux.HandleFunc("POST /bank/remap", s.requireAuth(s.handleBankRemap))
	mux.HandleFunc("POST /bank/import", s.requireAuth(s.handleBankImport))
	mux.HandleFunc("GET /bank/statements/{id}/file", s.requireAuth(s.handleBankStatementDownload))
	mux.HandleFunc("POST /bank/statements/{id}/delete", s.requireAdmin(s.handleBankBatchDelete))
	mux.HandleFunc("POST /bank/statements/{id}/explain", s.requireAuth(s.handleBankExplainDifference))
	mux.HandleFunc("GET /bank/{id}", s.requireAuth(s.handleBankAllocatePage))
	mux.HandleFunc("POST /bank/{id}/allocate", s.requireAuth(s.handleBankAllocate))
	mux.HandleFunc("POST /bank/{id}/link-payment", s.requireAuth(s.handleBankLinkPayment))
	mux.HandleFunc("POST /payments/allocations/{id}/undo", s.requireAuth(s.handleAllocationUndo))
	mux.HandleFunc("POST /bank/{id}/match-invoice", s.requireAuth(s.handleBankMatchInvoice))
	mux.HandleFunc("POST /bank/{id}/create-entry", s.requireAuth(s.handleBankCreateEntry))
	mux.HandleFunc("POST /bank/{id}/ignore", s.requireAuth(s.handleBankIgnore))

	// Reports
	mux.HandleFunc("GET /reports", s.requireAuth(s.handleReportsIndex))
	mux.HandleFunc("GET /reports/books-export", s.requireAuth(s.handleReportBooksExport))
	mux.HandleFunc("GET /reports/trial-balance", s.requireAuth(s.handleReportTrialBalance))
	mux.HandleFunc("GET /reports/income-statement", s.requireAuth(s.handleReportIncomeStatement))
	mux.HandleFunc("GET /reports/balance-sheet", s.requireAuth(s.handleReportBalanceSheet))
	mux.HandleFunc("GET /reports/monthly-pl", s.requireAuth(s.handleReportMonthlyPL))
	mux.HandleFunc("GET /assets", s.requireAuth(s.handleAssets))
	mux.HandleFunc("POST /assets/{action}", s.requireAuth(s.handleAssetWrite))
	mux.HandleFunc("GET /accruals", s.requireAuth(s.handleAccruals))
	mux.HandleFunc("POST /accruals/{action}", s.requireAuth(s.handleAccrualWrite))

	// Year end
	mux.HandleFunc("GET /year-end", s.requireAuth(s.handleYearEndIndex))
	mux.HandleFunc("GET /year-end/{year}", s.requireAuth(s.handleYearEnd))
	mux.HandleFunc("POST /year-end/{year}/assets", s.requireAuth(s.handleYearEndAssetCreate))
	mux.HandleFunc("POST /year-end/{year}/assets/{id}", s.requireAuth(s.handleYearEndAssetUpdate))
	mux.HandleFunc("POST /year-end/{year}/assets/{id}/delete", s.requireAuth(s.handleYearEndAssetDelete))
	mux.HandleFunc("POST /year-end/{year}/depreciate", s.requireAuth(s.handleYearEndDepreciate))
	mux.HandleFunc("POST /year-end/{year}/close", s.requireAdmin(s.handleYearEndClose))
	mux.HandleFunc("POST /year-end/{year}/notes", s.requireAuth(s.handleYearEndNotes))
	mux.HandleFunc("POST /year-end/{year}/lock", s.requireAdmin(s.handleYearEndLock))
	mux.HandleFunc("POST /year-end/{year}/reopen", s.requireAuth(s.handleYearEndReopen))
	mux.HandleFunc("POST /year-end/{year}/close/reopen", s.requireAuth(s.handleYearEndReopenClosing))
	mux.HandleFunc("POST /year-end/{year}/depreciation/{entry}/reverse", s.requireAuth(s.handleYearEndDepreciationReverse))
	mux.HandleFunc("GET /year-end/{year}/pack", s.requireAuth(s.handleYearEndPack))
	mux.HandleFunc("GET /year-end/{year}/balance-specification", s.requireAuth(s.handleBalanceSpecification))
	mux.HandleFunc("GET /year-end/{year}/balance-specification/print", s.requireAuth(s.handleBalanceSpecification))
	mux.HandleFunc("GET /year-end/{year}/balance-specification/export.csv", s.requireAuth(s.handleBalanceSpecification))
	mux.HandleFunc("GET /year-end/{year}/income-tax", s.requireAuth(s.handleIncomeTax))
	mux.HandleFunc("GET /year-end/{year}/income-tax/print", s.requireAuth(s.handleIncomeTax))
	mux.HandleFunc("GET /year-end/{year}/income-tax/export.csv", s.requireAuth(s.handleIncomeTaxCSV))
	mux.HandleFunc("POST /year-end/{year}/income-tax/{action}", s.requireAuth(s.handleIncomeTaxWrite))
	mux.HandleFunc("POST /year-end/{year}/attest", s.requireAdmin(s.handleYearEndAttest))
	mux.HandleFunc("POST /year-end/{year}/adoption", s.requireAdmin(s.handleYearEndAdoption))
	mux.HandleFunc("POST /year-end/{year}/filings/{kind}", s.requireAdmin(s.handleYearEndFiling))
	mux.HandleFunc("GET /year-end/{year}/archives", s.requireAuth(s.handleYearArchives))
	mux.HandleFunc("POST /year-end/{year}/archives", s.requireAuth(s.handleYearArchiveCreate))
	mux.HandleFunc("POST /year-end/{year}/archives/verify", s.requireAuth(s.handleYearArchiveVerifyUpload))
	mux.HandleFunc("GET /year-end/{year}/archives/{id}/download", s.requireAuth(s.handleYearArchiveDownload))
	mux.HandleFunc("POST /year-end/{year}/archives/{id}/verify", s.requireAuth(s.handleYearArchiveVerify))
	mux.HandleFunc("POST /year-end/{year}/archives/{id}/delete", s.requireAuth(s.handleYearArchiveDelete))

	// Deadlines
	mux.HandleFunc("GET /deadlines", s.requireAuth(s.handleDeadlinesList))
	mux.HandleFunc("POST /deadlines/{id}/toggle", s.requireAuth(s.handleDeadlineToggle))

	// Help centre & glossary
	mux.HandleFunc("GET /help", s.requireAuth(s.handleHelpIndex))
	mux.HandleFunc("GET /help/{slug}", s.requireAuth(s.handleHelpArticle))
	mux.HandleFunc("GET /glossary", s.requireAuth(s.handleGlossary))

	// Settings, period locks, retention, backup & audit log
	mux.HandleFunc("GET /settings", s.requireAuth(s.handleSettingsGet))
	mux.HandleFunc("GET /settings/assistant", s.requireAuth(s.handleAssistantSettingsGet))
	mux.HandleFunc("POST /settings/assistant/memory", s.requireAuth(s.handleAssistantMemoryPost))
	mux.HandleFunc("POST /settings/assistant/config", s.requireAuth(s.handleAssistantSettingsPost))
	mux.HandleFunc("POST /settings/assistant/test-llm", s.requireAuth(s.handleAssistantTestLLM))
	mux.HandleFunc("POST /settings/assistant/test-search", s.requireAuth(s.handleAssistantTestWeb))
	mux.HandleFunc("POST /settings/assistant/test-scrape", s.requireAuth(s.handleAssistantTestWeb))
	mux.HandleFunc("GET /assistant", s.requireAuth(s.handleAssistantIndex))
	mux.HandleFunc("POST /assistant", s.requireAuth(s.handleAssistantCreate))
	mux.HandleFunc("GET /assistant/{id}", s.requireAuth(s.handleAssistantConversationPage))
	mux.HandleFunc("POST /assistant/{id}/message", s.requireAuth(s.handleAssistantMessage))
	mux.HandleFunc("POST /assistant/{id}/confirm", s.requireAuth(s.handleAssistantConfirm))
	mux.HandleFunc("POST /assistant/{id}/cancel-confirm", s.requireAuth(s.handleAssistantCancelConfirm))
	mux.HandleFunc("POST /assistant/{id}/rename", s.requireAuth(s.handleAssistantRename))
	mux.HandleFunc("POST /assistant/{id}/delete", s.requireAuth(s.handleAssistantDelete))
	mux.HandleFunc("POST /assistant/{id}/attachments", s.requireAuth(s.handleAssistantConversationUpload))
	mux.HandleFunc("GET /assistant/library", s.requireAuth(s.handleAssistantLibrary))
	mux.HandleFunc("GET /assistant/library/{id}", s.requireAuth(s.handleAssistantLibraryFile))
	mux.HandleFunc("DELETE /assistant/library/{id}", s.requireAuth(s.handleAssistantLibraryDelete))
	mux.HandleFunc("POST /assistant/library/{id}/delete", s.requireAuth(s.handleAssistantLibraryDelete))
	mux.HandleFunc("GET /assistant/api/conversations", s.requireAuth(s.handleAgentConversations))
	mux.HandleFunc("POST /assistant/api/conversations", s.requireAuth(s.handleAgentCreateConversation))
	mux.HandleFunc("POST /assistant/api/messages", s.requireAuth(s.handleAssistantMessage))
	mux.HandleFunc("GET /assistant/api/conversations/{id}", s.requireAuth(s.handleAgentConversation))
	mux.HandleFunc("PATCH /assistant/api/conversations/{id}", s.requireAuth(s.handleAgentRenameConversation))
	mux.HandleFunc("DELETE /assistant/api/conversations/{id}", s.requireAuth(s.handleAgentDeleteConversation))
	mux.HandleFunc("POST /assistant/api/conversations/{id}/messages", s.requireAuth(s.handleAssistantMessage))
	mux.HandleFunc("POST /assistant/api/conversations/{id}/confirm", s.requireAuth(s.handleAssistantConfirm))
	mux.HandleFunc("POST /assistant/api/conversations/{id}/cancel-confirm", s.requireAuth(s.handleAssistantCancelConfirm))
	mux.HandleFunc("GET /assistant/api/attachments", s.requireAuth(s.handleAgentAttachments))
	mux.HandleFunc("POST /assistant/api/attachments", s.requireAuth(s.handleAgentUpload))
	mux.HandleFunc("GET /assistant/api/attachments/{id}", s.requireAuth(s.handleAgentAttachment))
	mux.HandleFunc("DELETE /assistant/api/attachments/{id}", s.requireAuth(s.handleAgentDeleteAttachment))
	mux.HandleFunc("GET /settings/tokens", s.requireAuth(s.handleTokensGet))
	mux.HandleFunc("POST /settings/tokens", s.requireAuth(s.handleTokensCreate))
	mux.HandleFunc("POST /settings/tokens/revoke-all", s.requireAuth(s.handleTokensRevokeAll))
	mux.HandleFunc("POST /settings/tokens/{id}/revoke", s.requireAuth(s.handleTokensRevoke))
	mux.HandleFunc("POST /settings/company", s.requireAuth(s.handleSettingsCompanyPost))
	mux.HandleFunc("POST /settings/language", s.requireAuth(s.handleSettingsLanguagePost))
	mux.HandleFunc("POST /settings/users", s.requireAuth(s.handleSettingsUsersPost))
	mux.HandleFunc("POST /settings/password", s.requireAuth(s.handleSettingsPasswordPost))
	mux.HandleFunc("GET /settings/locks", s.requireAuth(s.handleSettingsLocksGet))
	mux.HandleFunc("POST /settings/locks/manual", s.requireAuth(s.handleSettingsLockManual))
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
