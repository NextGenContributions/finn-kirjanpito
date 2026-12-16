package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/websearch"
)

func TestAssistantWidgetAndFragmentContract(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "widget@example.test", "Widget User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT OR IGNORE INTO company
		(id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Widget Oy', '1234567-8', 0, 'monthly', 1, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	request := func(path string, fragment bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		if fragment {
			req.Header.Set("X-FK-Fragment", "main")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	for _, path := range []string{"/", "/sales", "/purchases", "/journal", "/vat", "/bank", "/accounts", "/contacts", "/reports/trial-balance", "/year-end/2026", "/deadlines", "/help", "/settings"} {
		rec := request(path, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		main := regexp.MustCompile(`<main id="main-content"[^>]*>`).FindString(rec.Body.String())
		if main == "" || !strings.Contains(main, `data-page-context="`) || !strings.Contains(main, `data-page-resource="`) {
			t.Errorf("%s missing page context payload: %s", path, main)
		}
		if !regexp.MustCompile(`(?s)<button[^>]*data-chat-launcher[^>]*>.*?data-chat-busy.*?</button>`).MatchString(rec.Body.String()) ||
			!strings.Contains(rec.Body.String(), "data-chat-composer") || !strings.Contains(rec.Body.String(), "data-chat-stop") {
			t.Errorf("%s missing busy-state elements", path)
		}
	}
	sales := request("/sales", false)
	if !strings.Contains(sales.Body.String(), `id="fk-chat-widget"`) || !strings.Contains(sales.Body.String(), "data-chat-launcher") {
		t.Fatal("enabled assistant widget was not rendered on a regular page")
	}
	for _, hook := range []string{
		`data-chat-composer`, `data-chat-input`, `data-chat-send`, `data-chat-stop`,
		`data-chat-minimize`, `data-chat-tab="library"`, `data-chat-library`,
		`data-chat-refresh`, `data-chat-resize`,
	} {
		if !strings.Contains(sales.Body.String(), hook) {
			t.Errorf("rendered widget missing %s", hook)
		}
	}
	updatesIndex := strings.Index(sales.Body.String(), `data-chat-updates`)
	composerIndex := strings.Index(sales.Body.String(), `data-chat-composer`)
	if updatesIndex < 0 || composerIndex < 0 || updatesIndex > composerIndex {
		t.Error("page update control must render before the composer")
	}
	if !strings.Contains(sales.Body.String(), `<script src="/static/chat-core.js" defer></script>`) {
		t.Fatal("shared chat core was not loaded on a widget page")
	}
	assistant := request("/assistant", false)
	if strings.Contains(assistant.Body.String(), `id="fk-chat-widget"`) || strings.Contains(assistant.Body.String(), "data-chat-launcher") {
		t.Fatal("widget markup rendered on the full-page assistant")
	}
	if !strings.Contains(assistant.Body.String(), `<script src="/static/chat-core.js" defer></script>`) {
		t.Fatal("shared chat core was not loaded on the assistant page")
	}
	for _, hook := range []string{
		`data-assistant-page`, `data-chat-i18n=`, `data-assistant-sidebar-list`,
		`data-chat-new`, `data-chat-messages`, `data-chat-composer`, `data-chat-stop`,
		`data-chat-jump-latest`, `data-chat-tab="library"`, `data-chat-library`,
		`data-chat-rename-form`, `data-chat-delete-form`,
	} {
		if !strings.Contains(assistant.Body.String(), hook) {
			t.Errorf("full-page assistant missing shared chat contract %s", hook)
		}
	}
	if strings.Contains(assistant.Body.String(), `data-assistant-composer`) ||
		strings.Contains(assistant.Body.String(), `data-assistant-transcript`) {
		t.Fatal("full-page assistant retained the legacy rendering contract")
	}
	printRequest := httptest.NewRequest(http.MethodGet, "/sales/1/print", nil).
		WithContext(context.WithValue(context.Background(), ctxKeySession, session))
	printView := documentPrintView{baseView: srv.newBaseView(printRequest, "sales.print_title", "sales"), BackLink: "/sales/1"}
	printResponse := httptest.NewRecorder()
	srv.render(printResponse, printRequest, http.StatusOK, "sales_print.html", printView)
	if printResponse.Code != http.StatusOK || strings.Contains(printResponse.Body.String(), `id="fk-chat-widget"`) {
		t.Fatalf("print view included widget markup: %d %s", printResponse.Code, printResponse.Body.String())
	}
	if session.CSRFToken == "" {
		t.Fatal("expected session CSRF token")
	}

	fragment := request("/contacts", true)
	if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<html") ||
		strings.Contains(fragment.Body.String(), "site-header") || strings.Contains(fragment.Body.String(), "site-footer") {
		t.Fatalf("fragment response included layout: %d %s", fragment.Code, fragment.Body.String())
	}
	if fragment.Header().Get("X-FK-Page-Resource") != "contacts" ||
		!pageContextHeaderContains(fragment.Header().Get("X-FK-Page-Context"), `"resource":"contacts"`) {
		t.Fatalf("fragment page context headers: %v", fragment.Header())
	}
}

func TestAssistantWidgetAndPageUseIdenticalTranscriptProjection(t *testing.T) {
	const answer = "## Result\n\n| Account | Amount |\n|:---|---:|\n| Sales | 125.50 |"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\n", answer)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer provider.Close()
	srv, database := newTestServer(t)
	if _, err := database.Exec(`INSERT INTO company
		(id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Parity Oy', '1234567-8', 0, 'monthly', 1, '2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1, provider_preset = 'custom',
		base_url = ?, api_style = 'chat_completions', model = 'fake'`, provider.URL); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Settings.HTTP = provider.Client()
	userID, err := auth.CreateUser(context.Background(), database, "parity@example.test", "Parity User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", session.CSRFToken)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	send := func(route string) string {
		t.Helper()
		payload, marshalErr := json.Marshal(map[string]any{
			"conversation_id": "", "message": "Summarize sales", "attachment_ids": []string{},
			"page_context": map[string]string{"route": route, "title": "Assistant", "resource": "assistant"},
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		rec := request(http.MethodPost, "/assistant/api/messages", string(payload))
		if rec.Code != http.StatusOK {
			t.Fatalf("send from %s: %d %s", route, rec.Code, rec.Body.String())
		}
		var conversationID string
		var eventName string
		var liveTurn *agent.TranscriptTurn
		var userCreatedAt string
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			if strings.HasPrefix(line, "event: ") {
				eventName = strings.TrimPrefix(line, "event: ")
			} else if eventName == "conversation_created" && strings.HasPrefix(line, "data: ") {
				var event struct {
					ConversationID string `json:"conversation_id"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
					t.Fatal(err)
				}
				conversationID = event.ConversationID
			} else if eventName == "turn_start" && strings.HasPrefix(line, "data: ") {
				var event agent.Event
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
					t.Fatal(err)
				}
				userCreatedAt = event.CreatedAt
			} else if eventName == "message_done" && strings.HasPrefix(line, "data: ") {
				var event agent.Event
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
					t.Fatal(err)
				}
				liveTurn = event.Turn
			}
		}
		if conversationID == "" || !strings.Contains(rec.Body.String(), "event: done") {
			t.Fatalf("send from %s did not create and complete a conversation: %s", route, rec.Body.String())
		}
		history := request(http.MethodGet, "/assistant/api/conversations/"+conversationID, "")
		var result struct {
			Turns []agent.TranscriptTurn `json:"turns"`
		}
		if err := json.Unmarshal(history.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if history.Code != http.StatusOK || len(result.Turns) != 2 || liveTurn == nil ||
			!reflect.DeepEqual(*liveTurn, result.Turns[1]) || userCreatedAt != result.Turns[0].CreatedAt {
			t.Fatalf("live and history projections differ: live=%+v history=%+v", liveTurn, result.Turns)
		}
		return conversationID
	}

	widgetConversation := send("/sales")
	pageConversation := send("/assistant")
	loadTurns := func(id string) []agent.TranscriptTurn {
		t.Helper()
		rec := request(http.MethodGet, "/assistant/api/conversations/"+id, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("load turns %s: %d %s", id, rec.Code, rec.Body.String())
		}
		var result struct {
			Turns []agent.TranscriptTurn `json:"turns"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		for i := range result.Turns {
			result.Turns[i].ID = ""
			result.Turns[i].MessageID = 0
			result.Turns[i].CreatedAt = ""
		}
		return result.Turns
	}
	widgetTurns := loadTurns(widgetConversation)
	pageTurns := loadTurns(pageConversation)
	if !reflect.DeepEqual(widgetTurns, pageTurns) || len(widgetTurns) != 2 || widgetTurns[1].Content != answer {
		t.Fatalf("widget/page rendering projections differ:\nwidget: %+v\npage: %+v", widgetTurns, pageTurns)
	}
	page := request(http.MethodGet, "/assistant/"+pageConversation, "")
	hydratedTurns := pageTranscript(t, page.Body.String())
	if page.Code != http.StatusOK || len(hydratedTurns) != 2 || !strings.Contains(hydratedTurns[1].ContentHTML, `class="md-table-wrap"`) {
		t.Fatalf("full-page SSR did not render the shared transcript projection: %d %s", page.Code, page.Body.String())
	}
}

func pageContextHeaderContains(header, want string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(header)
	return err == nil && strings.Contains(string(decoded), want)
}

func TestAssistantSettingsNeverRenderSavedKeys(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "settings-assistant@example.test", "Settings Admin", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{"llm-secret-value", "brave-secret-value", "firecrawl-secret-value"}
	if err := srv.assistant.Settings.Save(context.Background(), agent.SettingsInput{
		Provider: "custom", BaseURL: "https://api.example.test/v1", APIStyle: "chat_completions",
		Model: "test-model", APIKey: secrets[0], MaxOutputTokens: 4096,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.webSearchSettings.Save(context.Background(), websearch.SettingsInput{
		Provider: websearch.ProviderBrave, BraveAPIKey: secrets[1], FirecrawlAPIKey: secrets[2],
	}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/settings/assistant", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("settings page: %d %s", rec.Code, body)
	}
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Fatalf("saved API key was rendered")
		}
	}
	if strings.Count(body, `type="password"`) != 3 || strings.Count(body, `value=""`) < 3 {
		t.Fatalf("write-only key fields missing or populated: %s", body)
	}
	if strings.Count(body, "••••alue") != 3 || !strings.Contains(body, "Brave Search API key") {
		t.Fatalf("settings state/control missing: %s", body)
	}
}

func TestAssistantMutationRefreshAndPageContextToolSmoke(t *testing.T) {
	var calls atomic.Int32
	var secondRequest string
	fakeLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected fake provider request %s %s", r.Method, r.URL.Path)
		}
		call := calls.Add(1)
		var requestBody map[string]any
		if err := json.NewDecoder(r.Body).Decode(&requestBody); err == nil && call == 2 {
			encoded, _ := json.Marshal(requestBody)
			secondRequest = string(encoded)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch call {
		case 1:
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_contact\",\"function\":{\"name\":\"contact_create\",\"arguments\":\"{\\\"type\\\":\\\"customer\\\",\\\"name\\\":\\\"Smoke Contact\\\"}\"}}]}}]}\n\n")
		case 2:
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_refresh\",\"function\":{\"name\":\"page_context_refresh\",\"arguments\":\"{}\"}}]}}]}\n\n")
		default:
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Contact refreshed.\"}}]}\n\n")
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer fakeLLM.Close()
	srv, database := newTestServer(t)
	if _, err := database.Exec(`INSERT OR IGNORE INTO company
		(id, name, business_id, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Smoke Oy', '1234567-8', 0, 'monthly', 1, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE agent_settings SET enabled = 1, provider_preset = 'custom',
		base_url = ?, api_style = 'chat_completions', model = 'fake'`, fakeLLM.URL); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Settings.HTTP = fakeLLM.Client()
	userID, err := auth.CreateUser(context.Background(), database, "widget-smoke@example.test", "Smoke User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "Smoke test")
	if err != nil {
		t.Fatal(err)
	}
	item, err := srv.agentAttachments.Save(context.Background(), userID, conversation.ID, nil, strings.NewReader("%PDF-1.4\nreceipt"), "receipt.pdf")
	if err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"message":"Create a customer and refresh this page","attachment_ids":[%q],"page_context":{"route":"/contacts","title":"Contacts","resource":"contacts","summary":"Contacts list"}}`, item.ID)
	app := httptest.NewServer(srv.Handler())
	defer app.Close()
	req, err := http.NewRequest(http.MethodPost, app.URL+"/assistant/"+conversation.ID+"/message", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	response, err := app.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := readBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("assistant smoke HTTP %d: %s", response.StatusCode, body)
	}
	for _, event := range []string{"event: tool_start", "contact_create", "event: page_dirty", `"contacts"`, "page_context_refresh", "event: done"} {
		if !strings.Contains(body, event) {
			t.Errorf("assistant smoke response missing %q: %s", event, body)
		}
	}
	if calls.Load() != 3 || !strings.Contains(secondRequest, "Smoke Contact") ||
		!strings.Contains(secondRequest, "data:application/pdf;base64,") || !strings.Contains(secondRequest, item.ID) {
		t.Fatalf("page refresh tool did not see fresh mutation (calls=%d, request=%s)", calls.Load(), secondRequest)
	}
	var linked int64
	if err := database.QueryRow(`SELECT message_id FROM agent_attachments WHERE id=?`, item.ID).Scan(&linked); err != nil || linked == 0 {
		t.Fatalf("attachment not linked: %d %v", linked, err)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM contacts WHERE name = 'Smoke Contact'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("tool mutation did not persist: count=%d err=%v", count, err)
	}

	fragmentReq := httptest.NewRequest(http.MethodGet, "/contacts", nil)
	fragmentReq.Header.Set("X-FK-Fragment", "main")
	fragmentReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	fragmentRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(fragmentRec, fragmentReq)
	if fragmentRec.Code != http.StatusOK || !strings.Contains(fragmentRec.Body.String(), "Smoke Contact") ||
		fragmentRec.Header().Get("X-FK-Page-Resource") != "contacts" || strings.Contains(fragmentRec.Body.String(), "site-header") {
		t.Fatalf("post-mutation fragment: %d headers=%v body=%s", fragmentRec.Code, fragmentRec.Header(), fragmentRec.Body.String())
	}
}

func TestAssistantStreamSurvivesWriteTimeout(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(15200 * time.Millisecond)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"delayed answer\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer provider.Close()
	srv, database := newTestServer(t)
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
			VALUES (1,'Stream Oy','1234567-8',0,'monthly',1,'2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE agent_settings SET enabled=1, provider_preset='custom', base_url=?, api_style='chat_completions', model='fake'`, provider.URL); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Settings.HTTP = provider.Client()
	userID, err := auth.CreateUser(context.Background(), database, "stream@example.test", "Stream", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(srv.Handler())
	server.Config.WriteTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()
	req, err := http.NewRequest(http.MethodPost, server.URL+"/assistant/"+conversation.ID+"/message", strings.NewReader(`{"message":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(body), ": ping\n\n") || !strings.Contains(string(body), "delayed answer") || !strings.Contains(string(body), "event: done") {
		t.Fatalf("stream interrupted: %q %v", body, err)
	}
}

func TestAssistantRegistryHasDocsAndVoucherDependencies(t *testing.T) {
	srv, database := newTestServer(t)
	ctx := context.Background()
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
			VALUES (1,'Tools Oy','1234567-8',1,'quarterly',1,'2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	userID, err := auth.CreateUser(ctx, database, "tools@example.test", "Tools", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cc := srv.assistant.Tools
	cc.DB, cc.User, cc.Actor = database, auth.User{ID: userID, Role: "admin"}, ledger.AuditActor{Source: "agent"}
	call := func(name, args string) map[string]any {
		t.Helper()
		result := srv.assistant.Registry.Execute(ctx, cc, name, json.RawMessage(args))
		if result.IsError || result.ConfirmRequired != nil {
			t.Fatalf("%s: %+v", name, result)
		}
		data, _ := result.Data.(map[string]any)
		return data
	}
	call("docs_search", `{"query":"VAT"}`)
	call("docs_read", `{"path":"docs/maintenance-compliance.md"}`)
	call("glossary_get", `{"lang":"en"}`)
	entry := call("journal_entry_create", `{"date":"2026-01-01","description":"Capital","lines":[{"account_code":"1910","debit_cents":10000,"credit_cents":0},{"account_code":"2080","debit_cents":0,"credit_cents":10000}]}`)
	purchase := call("purchase_invoice_create", `{"supplier_name":"Supplier","date":"2026-01-01","due_date":"2026-01-15","vat_treatment":"domestic","lines":[{"description":"Expense","account_code":"5000","unit_price_cents":10000,"vat_rate_bp":2550}]}`)
	item, err := srv.agentAttachments.Save(ctx, userID, "", nil, strings.NewReader("%PDF-1.4\nreceipt"), "receipt.pdf")
	if err != nil {
		t.Fatal(err)
	}
	call("journal_entry_attach_voucher", fmt.Sprintf(`{"entry_id":%d,"attachment_id":%q}`, entry["id"].(int64), item.ID))
	call("purchase_invoice_attach_voucher", fmt.Sprintf(`{"invoice_id":%d,"attachment_id":%q}`, purchase["id"].(int64), item.ID))
}

func TestAssistantMediaErrorReachesClient(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		_, _ = fmt.Fprint(w, `{"error":{"message":"unsupported PDF file"}}`)
	}))
	defer provider.Close()
	srv, database := newTestServer(t)
	ctx := context.Background()
	if _, err := database.Exec(`INSERT INTO company (id,name,business_id,vat_registered,vat_period,fy_start_month,created_at)
		VALUES (1,'Media Oy','1234567-8',0,'monthly',1,'2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE agent_settings SET enabled=1, provider_preset='custom', base_url=?, api_style='chat_completions', model='fake'`, provider.URL); err != nil {
		t.Fatal(err)
	}
	srv.assistant.Settings.HTTP = provider.Client()
	userID, err := auth.CreateUser(ctx, database, "media@example.test", "Media", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, session, err := auth.CreateSession(ctx, database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(ctx, userID, "")
	if err != nil {
		t.Fatal(err)
	}
	item, err := srv.agentAttachments.Save(ctx, userID, conversation.ID, nil, strings.NewReader("%PDF-1.4\nreceipt"), "receipt.pdf")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/assistant/"+conversation.ID+"/message",
		strings.NewReader(fmt.Sprintf(`{"message":"read","attachment_ids":[%q]}`, item.ID)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"code":"unsupported_media"`) || !strings.Contains(rec.Body.String(), "multimodal model") {
		t.Fatalf("media error not surfaced: %s", rec.Body.String())
	}
}

func TestAssistantPageContextAttributeIsValidJSON(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "context@example.test", "Context User", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/sales", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	match := regexp.MustCompile(`data-page-context="([^"]*)"`).FindStringSubmatch(rec.Body.String())
	if len(match) != 2 {
		t.Fatalf("page context attribute missing")
	}
	var context agent.PageContext
	if err := json.Unmarshal([]byte(html.UnescapeString(match[1])), &context); err != nil {
		t.Fatalf("page context isn't JSON: %v; %q", err, match[1])
	}
	if context.Route != "/sales" || context.Resource != "sales" || context.Summary == "" {
		t.Fatalf("unexpected page context: %+v", context)
	}
}
