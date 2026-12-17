// Package mcp implements the authenticated MCP Streamable HTTP endpoint.
package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/docs"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

const latestVersion = "2025-03-26"

type session struct {
	tokenID int64
	last    time.Time
}
type bucket struct {
	tokens float64
	last   time.Time
}
type confirmation struct {
	tokenID       int64
	session, name string
	args          [32]byte
	expires       time.Time
}

// Handler serves MCP without browser sessions or cookies.
type Handler struct {
	db               *sql.DB
	registry         *tools.Registry
	docs             *docs.Index
	fileStore        *files.Store
	dataDir, version string
	docFS, helpFS    fs.FS
	failures         *auth.RateLimiter
	mu               sync.Mutex
	sessions         map[string]session
	buckets          map[int64]bucket
	confirmations    map[[32]byte]confirmation
}

// New constructs the MCP handler.
func New(db *sql.DB, registry *tools.Registry, index *docs.Index, store *files.Store, dataDir, version string, docFS, helpFS fs.FS) *Handler {
	return &Handler{db: db, registry: registry, docs: index, fileStore: store, dataDir: dataDir, version: version, docFS: docFS, helpFS: helpFS, failures: auth.NewRateLimiter(10, 15*time.Minute), sessions: make(map[string]session), buckets: make(map[int64]bucket), confirmations: make(map[[32]byte]confirmation)}
}

func (h *Handler) issueConfirmation(tokenID int64, sessionID, name string, args []byte) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for key, pending := range h.confirmations {
		if !now.Before(pending.expires) {
			delete(h.confirmations, key)
		}
	}
	if len(h.confirmations) >= 1024 {
		return "", errors.New("too many pending confirmations")
	}
	h.confirmations[sha256.Sum256([]byte(token))] = confirmation{tokenID: tokenID, session: sessionID, name: name, args: sha256.Sum256(args), expires: now.Add(15 * time.Minute)}
	return token, nil
}

func (h *Handler) consumeConfirmation(token string, tokenID int64, sessionID, name string, args []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := sha256.Sum256([]byte(token))
	pending, ok := h.confirmations[key]
	if !ok || !time.Now().Before(pending.expires) || pending.tokenID != tokenID ||
		pending.session != sessionID || pending.name != name || pending.args != sha256.Sum256(args) {
		return false
	}
	delete(h.confirmations, key)
	return true
}

func supported(v string) bool { return v == latestVersion || v == "2024-11-05" }

func (h *Handler) allow(id int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for key, b := range h.buckets {
		if now.Sub(b.last) > time.Hour {
			delete(h.buckets, key)
		}
	}
	b, ok := h.buckets[id]
	if !ok {
		b = bucket{tokens: 20, last: now}
	}
	b.tokens += now.Sub(b.last).Seconds()
	if b.tokens > 20 {
		b.tokens = 20
	}
	b.last = now
	if b.tokens < 1 {
		h.buckets[id] = b
		return false
	}
	b.tokens--
	h.buckets[id] = b
	return true
}

func (h *Handler) newSession(tokenID int64) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	var oldestID string
	var oldest time.Time
	for key, s := range h.sessions {
		if now.Sub(s.last) >= 30*time.Minute {
			delete(h.sessions, key)
			continue
		}
		if oldestID == "" || s.last.Before(oldest) {
			oldestID, oldest = key, s.last
		}
	}
	if len(h.sessions) >= 128 {
		delete(h.sessions, oldestID)
	}
	h.sessions[id] = session{tokenID: tokenID, last: now}
	return id, nil
}

func (h *Handler) sessionVersion(id string, tokenID int64, remove bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[id]
	if !ok || s.tokenID != tokenID {
		return false
	}
	if time.Since(s.last) >= 30*time.Minute {
		delete(h.sessions, id)
		return false
	}
	if remove {
		delete(h.sessions, id)
		return true
	}
	s.last = time.Now()
	h.sessions[id] = s
	return true
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ip := remoteIP(r)
	authorization := strings.Fields(r.Header.Get("Authorization"))
	if len(authorization) != 2 || !strings.EqualFold(authorization[0], "Bearer") {
		if !h.recordAuthFailure(w, ip) {
			return
		}
		unauthorized(w)
		return
	}
	token, err := auth.VerifyAPIToken(r.Context(), h.db, authorization[1])
	if err != nil {
		if !errors.Is(err, auth.ErrInvalidToken) {
			slog.Error("verify MCP token", "error", err)
			http.Error(w, "internal server error", 500)
			return
		}
		if !h.recordAuthFailure(w, ip) {
			return
		}
		unauthorized(w)
		return
	}
	if !h.allow(token.ID) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	if r.Method == http.MethodDelete {
		version := r.Header.Get("MCP-Protocol-Version")
		if version != "" && !supported(version) {
			http.Error(w, "unsupported protocol version", http.StatusBadRequest)
			return
		}
		id := r.Header.Get("Mcp-Session-Id")
		if id == "" {
			http.NotFound(w, r)
			return
		}
		if !h.sessionVersion(id, token.ID, true) {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "failed to read request", 400)
		}
		return
	}
	h.serveRPC(w, r, token, body)
}

func (h *Handler) recordAuthFailure(w http.ResponseWriter, ip string) bool {
	if !h.failures.Allow(ip, "") {
		w.Header().Set("Retry-After", "900")
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return false
	}
	h.failures.RecordFailure(ip, "")
	return true
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="finn-kirjanpito"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func reply(w http.ResponseWriter, id json.RawMessage, result any, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	out := response{JSONRPC: "2.0", ID: id, Result: result}
	if code != 0 {
		out.Error = &rpcError{Code: code, Message: message}
		out.Result = nil
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		slog.Error("write MCP response", "error", err)
	}
}

func (h *Handler) serveRPC(w http.ResponseWriter, r *http.Request, t auth.APIToken, body []byte) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			reply(w, nil, nil, -32700, "Parse error")
			return
		}
		if len(batch) == 0 {
			reply(w, nil, nil, -32600, "Invalid Request")
			return
		}
		initializations := 0
		for _, item := range batch {
			var req request
			if json.Unmarshal(item, &req) != nil || req.JSONRPC != "2.0" || len(req.ID) == 0 || !validID(req.ID) {
				continue
			}
			if req.Method == "initialize" {
				initializations++
			}
			if toolCallName(req) == "reports_books_export" {
				// Batch replies retain all items in memory; the inline cap is per export.
				reply(w, nil, nil, -32600, "Call reports_books_export in a separate request, not in a batch")
				return
			}
		}
		// A single HTTP response cannot identify multiple newly created sessions.
		if initializations > 1 {
			http.Error(w, "multiple initialize requests in batch", http.StatusBadRequest)
			return
		}
		if len(body) > 1<<20 {
			for _, item := range batch {
				if !largeCall(item) {
					http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
					return
				}
			}
		}
		responses := make([]json.RawMessage, 0, len(batch))
		var newSessionID string
		for _, item := range batch {
			recorder := httptest.NewRecorder()
			h.serveRPCRequest(recorder, r, t, item)
			if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
				if newSessionID != "" {
					h.sessionVersion(newSessionID, t.ID, true)
				}
				w.WriteHeader(recorder.Code)
				_, _ = w.Write(recorder.Body.Bytes())
				return
			}
			if id := recorder.Header().Get("Mcp-Session-Id"); id != "" {
				newSessionID = id
			}
			if recorder.Body.Len() > 0 {
				responses = append(responses, bytes.TrimSpace(recorder.Body.Bytes()))
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if newSessionID != "" {
			w.Header().Set("Mcp-Session-Id", newSessionID)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err := json.NewEncoder(w).Encode(responses); err != nil {
			slog.Error("write MCP batch response", "error", err)
		}
		return
	}
	h.serveRPCRequest(w, r, t, body)
}

func largeCall(body []byte) bool {
	var req request
	if json.Unmarshal(body, &req) != nil {
		return false
	}
	name := toolCallName(req)
	return strings.HasSuffix(name, "_attach_voucher") || strings.HasPrefix(name, "bank_import_")
}

func toolCallName(req request) string {
	if req.Method != "tools/call" {
		return ""
	}
	var call struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(req.Params, &call) != nil {
		return ""
	}
	return call.Name
}

func (h *Handler) serveRPCRequest(w http.ResponseWriter, r *http.Request, t auth.APIToken, body []byte) {
	var req request
	if !json.Valid(body) {
		reply(w, nil, nil, -32700, "Parse error")
		return
	}
	if err := json.Unmarshal(body, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" || (len(req.ID) > 0 && !validID(req.ID)) {
		reply(w, nil, nil, -32600, "Invalid Request")
		return
	}
	if len(body) > 1<<20 && !largeCall(body) {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if req.Method == "tools/call" {
		_ = json.Unmarshal(req.Params, &call)
	}
	if req.Method != "initialize" {
		version := r.Header.Get("MCP-Protocol-Version")
		if version != "" && !supported(version) {
			http.Error(w, "unsupported protocol version", 400)
			return
		}
		id := r.Header.Get("Mcp-Session-Id")
		if id == "" {
			http.Error(w, "session required", 400)
			return
		}
		if !h.sessionVersion(id, t.ID, false) {
			http.NotFound(w, r)
			return
		}
	}
	if len(req.ID) == 0 {
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	cc := tools.CallContext{DB: h.db, FileStore: h.fileStore, DocsIndex: h.docs, DataDir: h.dataDir, User: t.User, Scope: t.Scope, Lang: "en", Actor: ledger.AuditActor{Source: "mcp", TokenID: &t.ID, TokenName: t.Name}}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			reply(w, req.ID, nil, -32602, "Invalid params")
			return
		}
		v := p.ProtocolVersion
		if !supported(v) {
			v = latestVersion
		}
		id, err := h.newSession(t.ID)
		if err != nil {
			reply(w, req.ID, nil, -32603, "Internal error")
			return
		}
		w.Header().Set("Mcp-Session-Id", id)
		reply(w, req.ID, map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}, "resources": map[string]any{"listChanged": false}}, "serverInfo": map[string]string{"name": "finn-kirjanpito", "version": h.version}, "instructions": "Finnish Oy double-entry bookkeeping. Money is integer euro cents, quantities are milli-units, VAT rates are basis points. Posted entries are immutable; use reversals. For confirmation-required actions, obtain explicit human approval and repeat the same call with the server-issued confirmation_token."}, 0, "")
	case "ping":
		reply(w, req.ID, map[string]any{}, 0, "")
	case "tools/list":
		var params map[string]json.RawMessage
		if len(req.Params) > 0 && string(req.Params) != "null" {
			if err := json.Unmarshal(req.Params, &params); err != nil || params == nil {
				reply(w, req.ID, nil, -32602, "Invalid params")
				return
			}
		}
		if rawCursor, ok := params["cursor"]; ok {
			var cursor string
			if err := json.Unmarshal(rawCursor, &cursor); err != nil || cursor == "" {
				reply(w, req.ID, nil, -32602, "Invalid params: unknown cursor")
				return
			}
			reply(w, req.ID, nil, -32602, "Invalid params: unknown cursor")
			return
		}
		list := make([]map[string]any, 0)
		for _, tool := range h.registry.List(cc) {
			schema := tool.InputSchema
			if tool.Mode != tools.ModeRead {
				var obj map[string]any
				if err := json.Unmarshal(schema, &obj); err != nil {
					reply(w, req.ID, nil, -32603, "Internal error")
					return
				}
				if props, ok := obj["properties"].(map[string]any); ok {
					props["confirmation_token"] = map[string]string{"type": "string", "description": "Server-issued token; provide only after explicit human approval of the unchanged action."}
				}
				var marshalErr error
				schema, marshalErr = json.Marshal(obj)
				if marshalErr != nil {
					reply(w, req.ID, nil, -32603, "Internal error")
					return
				}
			}
			list = append(list, map[string]any{"name": tool.Name, "description": tool.Description, "inputSchema": schema})
		}
		reply(w, req.ID, map[string]any{"tools": list}, 0, "")
	case "tools/call":
		h.call(r.Context(), w, req, cc, r.Header.Get("Mcp-Session-Id"), call.Name, call.Arguments)
	case "resources/list":
		reply(w, req.ID, map[string]any{"resources": []map[string]string{{"uri": "finn://company", "name": "Company", "mimeType": "application/json"}, {"uri": "finn://accounts", "name": "Accounts", "mimeType": "application/json"}}}, 0, "")
	case "resources/templates/list":
		reply(w, req.ID, map[string]any{"resourceTemplates": []map[string]string{{"uriTemplate": "finn://help/{slug}", "name": "Help article", "mimeType": "text/markdown"}, {"uriTemplate": "finn://docs/{path}", "name": "Documentation", "mimeType": "text/markdown"}}}, 0, "")
	case "resources/read":
		h.readResource(r.Context(), w, req, cc)
	default:
		reply(w, req.ID, nil, -32601, "Method not found")
	}
}

func validID(id json.RawMessage) bool {
	var v any
	if json.Unmarshal(id, &v) != nil {
		return false
	}
	switch v.(type) {
	case string, float64:
		return true
	default:
		return false
	}
}

func (h *Handler) call(ctx context.Context, w http.ResponseWriter, req request, cc tools.CallContext, sessionID, name string, args json.RawMessage) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("MCP tool panic", "tool", name, "panic", recovered)
			reply(w, req.ID, nil, -32603, "Internal error")
		}
	}()
	tool, exists := h.registry.Lookup(name)
	if !exists || tool.Exposure == tools.ExposureAgentOnly {
		reply(w, req.ID, nil, -32602, "Invalid params: unknown tool")
		return
	}
	if name == "reports_books_export" {
		// Allow the tool's full generation budget and a short response-writing window.
		deadline := time.Now().Add(tools.BooksExportTimeout + 5*time.Second)
		if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			slog.Error("set books export write deadline", "error", err)
			reply(w, req.ID, nil, -32603, "Internal error")
			return
		}
	}
	if len(args) == 0 || bytes.Equal(bytes.TrimSpace(args), []byte("null")) {
		args = json.RawMessage(`{}`)
	}
	var confirmationToken string
	if tool.Mode != tools.ModeRead {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(args, &obj); err == nil && obj != nil {
			if raw, ok := obj["confirmation_token"]; ok {
				if err = json.Unmarshal(raw, &confirmationToken); err != nil || confirmationToken == "" {
					h.result(w, req.ID, tools.ToolResult{IsError: true, ErrorCode: "invalid_confirmation", Summary: "Invalid confirmation token"})
					return
				}
				delete(obj, "confirmation_token")
			}
			// A legacy boolean is never proof of confirmation.
			delete(obj, "confirm")
			args, err = json.Marshal(obj)
			if err != nil {
				reply(w, req.ID, nil, -32603, "Internal error")
				return
			}
		}
	}
	if confirmationToken != "" {
		if cc.Actor.TokenID == nil || !h.consumeConfirmation(confirmationToken, *cc.Actor.TokenID, sessionID, name, args) {
			h.result(w, req.ID, tools.ToolResult{IsError: true, ErrorCode: "invalid_confirmation", Summary: "Confirmation token is invalid, expired, consumed, or does not match"})
			return
		}
		cc.Confirmed = true
		h.result(w, req.ID, h.registry.Execute(ctx, cc, name, args))
		return
	}
	result := h.registry.Execute(ctx, cc, name, args)
	if result.ConfirmRequired != nil {
		result.ConfirmRequired.Summary += ": " + string(args)
		if name == "vat_return_confirm" || name == "vat_period_mark_filed" {
			var fields struct {
				Period string `json:"period"`
			}
			if err := json.Unmarshal(args, &fields); err != nil {
				reply(w, req.ID, nil, -32602, "Invalid params")
				return
			}
			period, err := vat.ParsePeriod(ctx, cc.DB, fields.Period)
			if err != nil {
				h.result(w, req.ID, tools.ToolResult{IsError: true, ErrorCode: "invalid_arguments", Summary: err.Error()})
				return
			}
			result.ConfirmRequired.Summary += "; locks months " + strings.Join(period.Months, ", ") + "; transfers deductible VAT to 2960; confirms locally only, nothing is sent to Vero"
		}
		if extra := vatFilingConfirmSummary(name, args); extra != "" {
			result.ConfirmRequired.Summary += "; " + extra
		}
		token, err := h.issueConfirmation(*cc.Actor.TokenID, sessionID, name, args)
		if err != nil {
			slog.Error("issue MCP confirmation", "error", err)
			reply(w, req.ID, nil, -32603, "Internal error")
			return
		}
		if result.ConfirmRequired.Details == nil {
			result.ConfirmRequired.Details = make(map[string]any)
		}
		result.ConfirmRequired.Details["confirmation_token"] = token
	}
	h.result(w, req.ID, result)
}

func (h *Handler) result(w http.ResponseWriter, id json.RawMessage, result tools.ToolResult) {
	if result.ErrorCode == "internal_error" {
		reply(w, id, nil, -32603, "Internal error")
		return
	}
	if result.ConfirmRequired != nil {
		result.IsError = true
		result.ErrorCode = "confirmation_required"
		result.Summary = result.ConfirmRequired.Summary
		result.ErrorHint = "Obtain explicit human approval and re-call with the same arguments and confirmation_token."
	}
	data := result.Data
	if result.IsError {
		fields := map[string]any{"error_code": result.ErrorCode, "message": result.Summary, "hint": result.ErrorHint}
		if result.ConfirmRequired != nil {
			fields["confirmation_token"] = result.ConfirmRequired.Details["confirmation_token"]
		}
		data = fields
	}
	if data == nil {
		data = map[string]any{"summary": result.Summary}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		reply(w, id, nil, -32603, "Internal error")
		return
	}
	out := map[string]any{"content": []map[string]string{{"type": "text", "text": string(raw)}}, "isError": result.IsError}
	if !result.IsError {
		out["structuredContent"] = data
	}
	reply(w, id, out, 0, "")
}

func (h *Handler) readResource(ctx context.Context, w http.ResponseWriter, req request, cc tools.CallContext) {
	var p struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		reply(w, req.ID, nil, -32602, "Invalid params")
		return
	}
	var content string
	mimeType := "application/json"
	if p.URI == "finn://company" || p.URI == "finn://accounts" {
		name := "company_get"
		if p.URI == "finn://accounts" {
			name = "accounts_list"
		}
		result := h.registry.Execute(ctx, cc, name, json.RawMessage(`{}`))
		if result.IsError {
			reply(w, req.ID, nil, -32603, "Resource unavailable")
			return
		}
		raw, err := json.Marshal(result.Data)
		if err != nil {
			reply(w, req.ID, nil, -32603, "Internal error")
			return
		}
		content = string(raw)
	} else {
		u, err := url.Parse(p.URI)
		if err != nil || u.Scheme != "finn" || u.User != nil || u.Fragment != "" {
			reply(w, req.ID, nil, -32602, "Invalid resource URI")
			return
		}
		name := strings.TrimPrefix(u.Path, "/")
		if name == "" || !fs.ValidPath(name) || path.Clean(name) != name {
			reply(w, req.ID, nil, -32602, "Invalid resource URI")
			return
		}
		var source fs.FS
		switch u.Host {
		case "help":
			if strings.Contains(name, "/") {
				reply(w, req.ID, nil, -32602, "Invalid resource URI")
				return
			}
			lang := u.Query().Get("lang")
			if lang == "" {
				lang = "en"
			}
			if lang != "en" && lang != "fi" {
				reply(w, req.ID, nil, -32602, "Invalid language")
				return
			}
			name = lang + "/" + name + ".md"
			source = h.helpFS
		case "docs":
			source = h.docFS
		default:
			reply(w, req.ID, nil, -32602, "Unknown resource")
			return
		}
		if path.Ext(name) != ".md" {
			reply(w, req.ID, nil, -32602, "Invalid resource")
			return
		}
		raw, err := fs.ReadFile(source, name)
		if err != nil {
			reply(w, req.ID, nil, -32602, "Unknown resource")
			return
		}
		mimeType = "text/markdown"
		content = string(raw)
	}
	reply(w, req.ID, map[string]any{"contents": []map[string]string{{"uri": p.URI, "mimeType": mimeType, "text": content}}}, 0, "")
}

// vatFilingConfirmSummary states what an irreversible VAT filing tool does.
func vatFilingConfirmSummary(name string, args json.RawMessage) string {
	var a struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(args, &a)
	switch name + "/" + a.Action {
	case "eu_sales_list_confirm/":
		return "freezes the reviewed EU sales list; nothing is sent to Vero"
	case "eu_sales_list_correct/":
		return "freezes a replacement and its buyer deltas without changing the prior revision or sending anything to Vero"
	case "eu_sales_list_submit/submit":
		return "records immutable EU sales list submission evidence; nothing is sent to Vero"
	case "eu_sales_list_submit/accept":
		return "records Vero's acceptance of the EU sales list as separate immutable evidence"
	case "vat_return_submit/submit":
		return "records immutable submission evidence; nothing is sent to Vero"
	case "vat_return_submit/accept":
		return "records Vero's acceptance as immutable evidence"
	case "vat_return_correct/reopen":
		return "releases this return's VAT locks (admin, reason)"
	case "vat_return_correct/confirm":
		return "stores the full replacement, posts only the VAT transfer delta and locks the period months again"
	case "vat_settlement/record":
		return "posts a journal entry between 2960 and the bank account"
	case "vat_settlement/reverse":
		return "posts a reversal entry and returns any matched bank row to the queue"
	case "yearend_lock_year/":
		return "seals the year and freezes an immutable, hashed statement version; changes then need an admin reopen with a reason"
	case "yearend_attest/", "yearend_attest/attest":
		return "records your reasoned attestation for this readiness gate (actor, reason, time)"
	case "yearend_attest/withdraw":
		return "withdraws the readiness attestation; the gate blocks the seal again"
	case "yearend_adoption_record/":
		return "records the immutable general meeting adoption date of the sealed statements"
	case "opening_balance_create/", "opening_balance_create/post":
		return "posts one opening journal entry dated the cutover and creates the itemised open receivables, payables and fixed assets; it is corrected only by an explicit replacement"
	case "opening_balance_create/replace":
		return "reverses the posted opening entry, voids its unsettled open items and posts the corrected opening balances"
	case "opening_balance_create/skip":
		return "records your attestation that the company has no opening balances to bring in"
	case "yearend_filing_record/":
		return "records immutable 6B/PRH filing evidence only; nothing is sent to Vero or PRH"
	}
	return ""
}
