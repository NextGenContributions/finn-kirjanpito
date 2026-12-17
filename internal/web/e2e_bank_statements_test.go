package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

func TestBankStatementWebPreviewToolCommitAndHistory(t *testing.T) {
	srv, database := newTestServer(t)
	ctx := t.Context()
	if _, err := database.Exec(`INSERT INTO company (id, name, business_id, vat_period, created_at, onboarded_at)
		VALUES (1,'Test Oy','1234567-1','monthly','2025-01-01','2025-01-01')`); err != nil {
		t.Fatal(err)
	}
	uid, err := auth.CreateUser(ctx, database, "statement@example.com", "Admin", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, sess, err := auth.CreateSession(ctx, database, uid)
	if err != nil {
		t.Fatal(err)
	}
	perform := func(req *http.Request, status int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		req.Header.Set("X-CSRF-Token", sess.CSRFToken)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", req.Method, req.URL, w.Code, status, w.Body)
		}
		for _, want := range contains {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("%s: missing %q in response", req.URL, want)
			}
		}
		return w
	}
	post := func(path string, form url.Values, status int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return perform(req, status, contains...)
	}
	file := []byte("CustomDate;CustomAmount;CustomParty;CustomMessage;CustomRef;CustomArchive\r\n" +
		"24.4.2026;12,50;M\xe4ki;Transfer;RF18539007547034;K1\r\nbad;bad;Firm;Oops;;K2\r\n")
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for k, v := range map[string]string{"iban": "FI2112345600000785", "period_start": "2026-04-01",
		"period_end": "2026-04-30", "statement_opening": "0", "statement_closing": "12.52"} {
		_ = writer.WriteField(k, v)
	}
	part, err := writer.CreateFormFile("csv_file", "original.csv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(file)
	_ = writer.Close()
	req := httptest.NewRequest(http.MethodPost, "/bank/preview", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	initial := perform(req, http.StatusUnprocessableEntity, "CustomAmount").Body.String()
	mapped := post("/bank/remap", url.Values{
		"source": {bankHiddenField(t, initial, "source")}, "statement_options": {bankHiddenField(t, initial, "statement_options")},
		"delimiter": {";"}, "encoding": {"latin-1"}, "decimal": {","}, "date_format": {"dmy"}, "header": {"1"},
		"date": {"1"}, "amount": {"2"}, "debit": {"0"}, "credit": {"0"}, "counterparty": {"3"},
		"message": {"4"}, "reference": {"5"}, "archived_reference": {"6"}, "save_profile": {"My bank"},
	}, http.StatusOK, "Mäki", "Rejected", "RF18539007547034", "K1").Body.String()
	args := make(map[string]any)
	if err := json.Unmarshal([]byte(bankHiddenField(t, mapped, "statement_options")), &args); err != nil {
		t.Fatal(err)
	}
	args["content_base64"] = base64.StdEncoding.EncodeToString(file)
	cc := tools.CallContext{DB: database, FileStore: srv.fileStore, User: auth.User{ID: uid, Role: "admin"}, Scope: "write",
		Confirmed: true, Actor: ledger.AuditActor{Source: "mcp"}}
	tool := func(name string) map[string]any {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		res := srv.tools.Execute(ctx, cc, name, raw)
		if res.IsError {
			t.Fatalf("%s: %+v", name, res)
		}
		return res.Data.(map[string]any)
	}
	toolPreview := tool("bank_import_preview")
	args["preview_digest"] = bankHiddenField(t, mapped, "preview_digest")
	if toolPreview["preview_digest"] != args["preview_digest"] || toolPreview["valid_rows"] != 1 || toolPreview["error_rows"] != 1 {
		t.Fatalf("web/tool preview differs: %+v", toolPreview)
	}
	committed := tool("bank_import_commit")
	i := committed["statement"].(bank.BankImport)
	if len(i.Skipped) != 1 || i.Skipped[0].Line != 3 || !i.SourceMismatch() || *i.SourceDifferenceCents != -2 {
		t.Fatalf("tool commit did not match preview: %+v", i)
	}
	perform(httptest.NewRequest(http.MethodGet, "/bank", nil), http.StatusOK, "My bank", "Bank balance mismatch", "Line 3")
	endpoint := fmt.Sprintf("/bank/statements/%d", i.ID)
	post(endpoint+"/explain", url.Values{"reason": {"Documented bank fee"}, "reviewed_ledger_cents": {"0"}}, http.StatusSeeOther)
	perform(httptest.NewRequest(http.MethodGet, "/bank", nil), http.StatusOK, "Documented bank fee", "Explained")
	post(endpoint+"/delete", url.Values{"reason": {"Wrong file"}}, http.StatusSeeOther)
	history := perform(httptest.NewRequest(http.MethodGet, "/bank", nil), http.StatusOK, "Batch removed", "Wrong file").Body.String()
	if strings.Contains(history, "Mäki") {
		t.Fatal("removed transaction still in queue")
	}
	download := perform(httptest.NewRequest(http.MethodGet, endpoint+"/file", nil), http.StatusOK)
	if !bytes.Equal(download.Body.Bytes(), file) || !strings.Contains(download.Header().Get("Content-Disposition"), "original.csv") {
		t.Fatalf("download did not preserve original bytes and name")
	}
}
