package web

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tools"
)

func booksTestServer(t *testing.T) (*Server, *sql.DB, string, string) {
	t.Helper()
	s, db := newTestServer(t)
	execBooksFixture(t, db, `INSERT INTO company (id, name, business_id, vat_number, vat_registered, vat_period, fy_start_month, created_at)
		VALUES (1, 'Export Oy', '2345678-0', 'FI23456780', 1, 'monthly', 4, '2025-01-01')`)
	id, err := auth.CreateUser(t.Context(), db, "books@example.com", "Books", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, _, err := auth.CreateSession(t.Context(), db, id)
	if err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateAPIToken(t.Context(), db, id, "books", "read", 0)
	if err != nil {
		t.Fatal(err)
	}
	return s, db, cookie, token
}

func execBooksFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func getBooks(s *Server, cookie, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func readBooksZIP(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("read ZIP: %v", err)
	}
	out := make(map[string][]byte)
	for _, file := range z.File {
		r, openErr := file.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		content, readErr := io.ReadAll(r)
		_ = r.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if _, dup := out[file.Name]; dup {
			t.Fatalf("duplicate ZIP member: %s", file.Name)
		}
		out[file.Name] = content
	}
	return out
}

func readBooksCSV(t *testing.T, data []byte) []map[string]string {
	t.Helper()
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil || len(rows) == 0 {
		t.Fatalf("read CSV with header: %v", err)
	}
	headers := rows[0]
	out := make([]map[string]string, 0, len(rows)-1)
	for _, row := range rows[1:] {
		record := make(map[string]string, len(headers))
		for i, header := range headers {
			record[header] = row[i]
		}
		out = append(out, record)
	}
	return out
}

func verifyBooksManifest(t *testing.T, bundle map[string][]byte) map[string]json.RawMessage {
	t.Helper()
	var manifest struct {
		GeneratedAt time.Time `json:"generated_at"`
		Version     int       `json:"format_version"`
		MoneyUnit   string    `json:"money_unit"`
		Company     struct {
			BusinessID string `json:"business_id"`
			VATNumber  string `json:"vat_number"`
		} `json:"company"`
		Files map[string]struct {
			Hash  string `json:"sha256"`
			Count int    `json:"row_count"`
		} `json:"files"`
	}
	raw := bundle["manifest.json"]
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Version != 1 || manifest.GeneratedAt.IsZero() || manifest.MoneyUnit != "EUR_cent" ||
		manifest.Company.BusinessID != "2345678-0" || manifest.Company.VATNumber != "FI23456780" ||
		len(manifest.Files) != len(bundle)-1 {
		t.Fatalf("invalid manifest: %s", raw)
	}
	for name, info := range manifest.Files {
		data, ok := bundle[name]
		if !ok || fmt.Sprintf("%x", sha256.Sum256(data)) != info.Hash ||
			len(readBooksCSV(t, data)) != info.Count || !bytes.HasSuffix(data, []byte("\r\n")) {
			t.Fatalf("invalid manifest data for %s", name)
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestCompleteBooksExport(t *testing.T) {
	s, db, cookie, token := booksTestServer(t)
	execBooksFixture(t, db, `
		INSERT INTO journal_entries(id, number, date, period, description, created_at) VALUES
			(1,1,'2026-03-31','2026-03','Prior opening','2026-03-31'),
			(5002,5002,'2027-04-01','2027-04','After cutoff','2027-04-01');
		WITH RECURSIVE seq(id) AS (SELECT 2 UNION ALL SELECT id+1 FROM seq WHERE id < 5000)
		INSERT INTO journal_entries(id, number, date, period, description, created_at, support_reference)
		SELECT id, CASE id WHEN 3 THEN 4 WHEN 4 THEN 3 ELSE id END,
			CASE id WHEN 2 THEN '2027-03-31' ELSE '2026-04-15' END,
			CASE id WHEN 2 THEN '2027-03' ELSE '2026-04' END, 'Batch ' || id, '2026-04-15', 'Retained reference'
		FROM seq;
		INSERT INTO postings(entry_id, account_id, debit_cents, credit_cents, description)
		SELECT j.id, a.id, CASE a.code WHEN '1910' THEN CASE j.id WHEN 1 THEN 100 ELSE 10 END ELSE 0 END,
			CASE a.code WHEN '2080' THEN CASE j.id WHEN 1 THEN 100 ELSE 10 END ELSE 0 END, 'Line ' || a.code
		FROM journal_entries j CROSS JOIN accounts a WHERE a.code IN ('1910', '2080') ORDER BY j.id, a.code;
	`)
	reversal, err := ledger.ReverseEntryDB(t.Context(), db, 3, "2026-04-15", nil, "Same-day reversal")
	if err != nil {
		t.Fatal(err)
	}
	bank, err := ledger.GetAccountByCode(t.Context(), db, "1910")
	if err != nil {
		t.Fatal(err)
	}
	vat, err := ledger.GetAccountByCode(t.Context(), db, "2960")
	if err != nil {
		t.Fatal(err)
	}
	vatEntry, err := ledger.CreateEntry(t.Context(), db, ledger.EntryInput{
		Date: "2026-04-16", Description: "VAT, \"classified\"\nÖ", SupportReference: "Original retained",
		Lines: []ledger.PostingInput{
			{AccountID: bank.ID, DebitCents: 2550},
			{AccountID: vat.ID, CreditCents: 2550, VAT: &ledger.PostingVAT{Class: ledger.VATClassOutputDomestic, RateBP: 2550, BaseCents: 10000}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var attachments []files.Voucher
	for _, filename := range []string{"proof-one.pdf", "proof-two.pdf"} {
		v, saveErr := files.SaveVoucher(t.Context(), db, s.fileStore, &vatEntry, nil, strings.NewReader("%PDF-1.4\n"+filename), filename, 2026)
		if saveErr != nil {
			t.Fatal(saveErr)
		}
		attachments = append(attachments, v)
	}

	const download = "/reports/books-export?format=zip&year=2026"
	if got := getBooks(s, "", download); got.Code != http.StatusSeeOther || got.Header().Get("Content-Disposition") != "" {
		t.Fatalf("unauthenticated export: %d %v", got.Code, got.Header())
	}
	if got := getBooks(s, cookie, "/reports/trial-balance?lang=en"); got.Code != http.StatusOK ||
		!strings.Contains(got.Body.String(), "Export complete books") || !strings.Contains(got.Body.String(), `action="/reports/books-export"`) {
		t.Fatal("missing reports export form")
	}
	w := getBooks(s, cookie, download)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/zip" ||
		!strings.Contains(w.Header().Get("Content-Disposition"), "books-2026-04-01-2027-03-31.zip") {
		t.Fatalf("download: %d %v", w.Code, w.Header())
	}
	bundle := readBooksZIP(t, w.Body.Bytes())
	manifest := verifyBooksManifest(t, bundle)
	if !bytes.Contains(manifest["period"], []byte("2026-04-01")) || !bytes.Contains(manifest["period"], []byte("2027-03-31")) {
		t.Fatalf("financial-year bounds: %s", manifest["period"])
	}

	journal := readBooksCSV(t, bundle["journal.csv"])
	const numEntries = 5001
	if len(journal) != 2*numEntries {
		t.Fatalf("journal length = %d, want %d", len(journal), 2*numEntries)
	}
	postings := make(map[int64]map[string]string, len(journal))
	var previousDate string
	var previousEntry, previousPosting int64
	for _, row := range journal {
		id := bookInt(t, row["entry_id"])
		line := bookInt(t, row["posting_id"])
		date := row["date"]
		if date < previousDate || date == previousDate && (id < previousEntry || id == previousEntry && line <= previousPosting) ||
			row["voucher_id"] != row["entry_id"] || row["voucher_series"] != "journal" || id == 1 || id == 5002 || postings[line] != nil {
			t.Fatalf("unordered, duplicated or out-of-period posting: %v", row)
		}
		if id == reversal && (row["reverses_entry_id"] != "3" || row["source_type"] != "reversal") {
			t.Fatalf("reversal link lost: %v", row)
		}
		previousDate, previousEntry, previousPosting = date, id, line
		postings[line] = row
	}
	legacy := getBooks(s, cookie, "/journal/csv")
	legacyRows := readBooksCSV(t, legacy.Body.Bytes())
	if legacy.Code != http.StatusOK || len(legacyRows) != 2*(numEntries+2) || legacyRows[0]["entry_no"] != "1" {
		t.Fatalf("legacy journal omitted postings: status %d, rows %d", legacy.Code, len(legacyRows))
	}
	filtered := getBooks(s, cookie, fmt.Sprintf("/journal/csv?period=2026-04&account=%d&q=Batch", bank.ID))
	if got := readBooksCSV(t, filtered.Body.Bytes()); filtered.Code != http.StatusOK || len(got) != 2*4998 || got[1]["account_code"] != "2080" {
		t.Fatalf("filtered journal: status %d, rows %d; expected both legs of each matching entry", filtered.Code, len(got))
	}

	checkBooksLedger(t, bundle, postings)
	index := readBooksCSV(t, bundle["voucher_index.csv"])
	if len(index) != numEntries+1 || index[0]["voucher_id"] != "3" || index[0]["attachment_id"] != "" {
		t.Fatal("voucher index lost entries without attachments")
	}
	var found []string
	for _, row := range index {
		if row["voucher_id"] == int64Str(vatEntry) {
			found = append(found, row["attachment_sha256"])
		}
	}
	if strings.Join(found, ";") != attachments[0].SHA256+";"+attachments[1].SHA256 {
		t.Fatalf("attachment hashes: %v", found)
	}
	events := readBooksCSV(t, bundle["vat_events.csv"])
	if len(events) != 1 || events[0]["entry_id"] != int64Str(vatEntry) || events[0]["vat_cents"] != "2550" {
		t.Fatalf("VAT events: %v", events)
	}
	var classified bool
	for _, row := range postings {
		if row["entry_id"] == int64Str(vatEntry) && row["account_code"] == "2960" {
			classified = row["vat_classification"] == ledger.VATClassOutputDomestic && row["vat_rate_bp"] == "2550" &&
				row["tax_event_ids"] == events[0]["event_id"] && row["attachment_ids"] == fmt.Sprintf("%d;%d", attachments[0].ID, attachments[1].ID) &&
				row["entry_description"] == "VAT, \"classified\"\nÖ"
		}
	}
	if !classified {
		t.Fatal("journal lost recorded VAT, attachment or multiline text details")
	}

	tool := callBooksTool(t, s, token, `{"fy_year":2026,"format":"zip"}`)
	if tool.Error != nil || tool.Result.Filename != "books-2026-04-01-2027-03-31.zip" {
		t.Fatalf("MCP export failed: %s", tool.Error)
	}
	toolBundle := readBooksZIP(t, tool.Result.Bundle)
	toolManifest := verifyBooksManifest(t, toolBundle)
	delete(manifest, "generated_at")
	delete(toolManifest, "generated_at")
	for name, data := range bundle {
		if name != "manifest.json" && !bytes.Equal(data, toolBundle[name]) {
			t.Errorf("web and tool differ for %s", name)
		}
	}
	for key, value := range manifest {
		if !bytes.Equal(value, toolManifest[key]) {
			t.Errorf("web and tool manifest differ for %s", key)
		}
	}
}

func bookInt(t *testing.T, value string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func checkBooksLedger(t *testing.T, bundle map[string][]byte, postings map[int64]map[string]string) {
	t.Helper()
	closes := make(map[string]int64)
	seen := make(map[int64]bool)
	var account string
	var running, lastID int64
	var lastDate string
	for _, row := range readBooksCSV(t, bundle["general_ledger.csv"]) {
		code := row["account_code"]
		switch row["row_type"] {
		case "opening":
			if account != "" {
				t.Fatalf("account %s did not close", account)
			}
			account, running, lastDate, lastID = code, bookInt(t, row["balance_cents"]), "", 0
			if (account == "1910" || account == "2080") && running != 100 {
				t.Fatalf("missing prior opening for %s: %d", account, running)
			}
		case "posting":
			id := bookInt(t, row["posting_id"])
			p := postings[id]
			if account != code || p["account_code"] != code || p["entry_id"] != row["entry_id"] ||
				p["debit_cents"] != row["debit_cents"] || p["credit_cents"] != row["credit_cents"] ||
				row["date"] < lastDate || row["date"] == lastDate && id <= lastID || seen[id] {
				t.Fatalf("invalid GL posting: %v", row)
			}
			change := bookInt(t, row["debit_cents"]) - bookInt(t, row["credit_cents"])
			if code != "1910" {
				change = -change
			}
			running += change
			lastDate, lastID, seen[id] = row["date"], id, true
		case "closing":
			if account != code {
				t.Fatalf("unexpected GL closing: %v", row)
			}
			closes[code], account = running, ""
		default:
			t.Fatalf("unknown ledger row type: %v", row)
		}
		if got := bookInt(t, row["balance_cents"]); got != running {
			t.Fatalf("wrong running balance on %v: want %d", row, running)
		}
	}
	if len(seen) != len(postings) || account != "" || closes["1910"] != 52630 || closes["2080"] != 50080 || closes["2960"] != 2550 {
		t.Fatalf("GL postings=%d closes=%v", len(seen), closes)
	}
	tb := readBooksCSV(t, bundle["trial_balance.csv"])
	if len(tb) != len(closes) {
		t.Fatalf("GL/TB account count: %v vs %v", closes, tb)
	}
	for _, row := range tb {
		if close, found := closes[row["account_code"]]; !found || close != bookInt(t, row["closing_cents"]) {
			t.Fatalf("GL/TB mismatch: %v", row)
		}
		delete(closes, row["account_code"])
	}
}

type booksToolResponse struct {
	Error  json.RawMessage `json:"error"`
	Result struct {
		Filename string `json:"filename"`
		Bundle   []byte `json:"content_base64"`
	} `json:"-"`
}

func callBooksTool(t *testing.T, s *Server, token, args string) booksToolResponse {
	t.Helper()
	data, rpcError := callMCPReportTool(t, s, token, "reports_books_export", args)
	out := booksToolResponse{Error: rpcError}
	if data != nil {
		if err := json.Unmarshal(data, &out.Result); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestLargeBooksExportStreamsOnWebAndBoundsMCPResponse(t *testing.T) {
	s, db, cookie, token := booksTestServer(t)
	execBooksFixture(t, db, `
		WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<5001)
		INSERT INTO journal_entries(id,number,date,period,description,source_type,created_at,support_reference)
		SELECT n,n,'2026-05-01','2026-05','Register settlement','manual','2026-05-01','Register report' FROM seq;
		INSERT INTO postings (entry_id,account_id,debit_cents,credit_cents)
		SELECT j.id,a.id,CASE WHEN a.code='1910' THEN 100 ELSE 0 END,CASE WHEN a.code='4000' THEN 100 ELSE 0 END
		FROM journal_entries j CROSS JOIN accounts a WHERE a.code IN ('1910','4000')`)
	call := accountingMCPClient(t, s, token)
	batch := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
		`[{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"reports_books_export","arguments":{"fy_year":2026}}}]`))
	batch.Header.Set("Content-Type", "application/json")
	batch.Header.Set("Authorization", "Bearer "+token)
	rejected := httptest.NewRecorder()
	s.Handler().ServeHTTP(rejected, batch)
	if !strings.Contains(rejected.Body.String(), "not in a batch") {
		t.Fatalf("books export batch was not rejected explicitly: %d %s", rejected.Code, rejected.Body)
	}
	data, failure := call("reports_books_export", `{"fy_year":2026}`)
	var small struct {
		ZIP []byte `json:"content_base64"`
	}
	if err := json.Unmarshal(data, &small); err != nil || failure != nil {
		t.Fatalf("large ledger with compact export failed in MCP: %v (%v)", failure, err)
	}
	z, err := zip.NewReader(bytes.NewReader(small.ZIP), int64(len(small.ZIP)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := z.Open("journal.csv")
	if err != nil {
		t.Fatal(err)
	}
	postings, err := csv.NewReader(f).ReadAll()
	_ = f.Close()
	if err != nil || len(postings) != 10003 {
		t.Fatalf("MCP export has %d journal records, want header and 10002 (%v)", len(postings), err)
	}
	execBooksFixture(t, db, `
		WITH RECURSIVE seq(n) AS (VALUES(5002) UNION ALL SELECT n+1 FROM seq WHERE n<10002)
		INSERT INTO journal_entries(id,number,date,period,description,memo,source_type,created_at,support_reference)
		SELECT n,n,'2026-06-01','2026-06','Register settlement',hex(randomblob(1200)),'manual','2026-06-01','Register report' FROM seq;
		INSERT INTO postings (entry_id,account_id,debit_cents,credit_cents)
		SELECT j.id,a.id,CASE WHEN a.code='1910' THEN 100 ELSE 0 END,CASE WHEN a.code='4000' THEN 100 ELSE 0 END
		FROM journal_entries j CROSS JOIN accounts a WHERE j.id > 5001 AND a.code IN ('1910','4000')`)
	data, failure = call("reports_books_export", `{"fy_year":2026}`)
	const download = "/reports/books-export?year=2026"
	if data != nil || failure["error_code"] != "export_too_large" || !strings.Contains(failure["message"], download) {
		t.Fatalf("oversized MCP response = %v", failure)
	}
	w := getBooks(s, cookie, download)
	if w.Code != http.StatusOK || w.Body.Len() <= 4<<20 {
		t.Fatalf("web download: HTTP %d, %d bytes", w.Code, w.Body.Len())
	}
	if _, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len())); err != nil {
		t.Fatalf("web returned an incomplete ZIP: %v", err)
	}
}

func callMCPReportTool(t *testing.T, s *Server, token, name, args string) (json.RawMessage, json.RawMessage) {
	t.Helper()
	request := func(payload, session string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		if session != "" {
			r.Header.Set("Mcp-Session-Id", session)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	init := request(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`, "")
	session := init.Header().Get("Mcp-Session-Id")
	if init.Code != http.StatusOK || session == "" {
		t.Fatalf("MCP initialize: %d %s", init.Code, init.Body.String())
	}
	list := request(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, session)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"name":"`+name+`"`) {
		t.Fatalf("MCP tool %s not listed: %d %s", name, list.Code, list.Body.String())
	}
	result := request(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`, session)
	var response struct {
		Error  json.RawMessage `json:"error"`
		Result struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &response); err != nil || result.Code != http.StatusOK {
		t.Fatalf("MCP response: HTTP %d: %v", result.Code, err)
	}
	return response.Result.StructuredContent, response.Error
}

func TestBooksExportEmptyInvalidAndReadFailure(t *testing.T) {
	s, db, cookie, token := booksTestServer(t)
	for _, query := range []string{"", "?from=2026-01-01", "?from=2026-02-31&to=2026-03-31",
		"?from=2026-02-02&to=2026-02-01", "?year=2026&from=2026-02-01", "?year=2026&format=csv"} {
		if w := getBooks(s, cookie, "/reports/books-export"+query); w.Code != http.StatusBadRequest || w.Header().Get("Content-Disposition") != "" {
			t.Errorf("invalid export %q: %d", query, w.Code)
		}
	}
	if result := s.tools.Execute(t.Context(), tools.CallContext{Scope: "read", Actor: ledger.AuditActor{Source: "agent"}},
		"reports_books_export", json.RawMessage(`{"fy_year":2026}`)); result.ErrorCode != "not_exposed" {
		t.Fatalf("assistant unexpectedly has access to archive bytes: %+v", result)
	}
	const path = "/reports/books-export?from=2026-01-01&to=2026-01-31"
	w := getBooks(s, cookie, path)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	bundle := readBooksZIP(t, w.Body.Bytes())
	verifyBooksManifest(t, bundle)
	for _, name := range []string{"journal.csv", "general_ledger.csv", "trial_balance.csv", "voucher_index.csv", "vat_events.csv"} {
		if rows := readBooksCSV(t, bundle[name]); len(rows) != 0 {
			t.Errorf("%s is not empty: %v", name, rows)
		}
	}
	if len(readBooksCSV(t, bundle["chart_of_accounts.csv"])) == 0 {
		t.Fatal("empty period is missing chart of accounts")
	}

	execBooksFixture(t, db, `
		INSERT INTO journal_entries(id, number, date, period, description, created_at)
		VALUES (1,1,'2026-01-10','2026-01','Good posting ' || printf('%5000s','x'),'2026-01-10');
		INSERT INTO postings(entry_id, account_id, debit_cents, credit_cents)
		SELECT 1, id, 100, 0 FROM accounts WHERE code='1910' UNION ALL
		SELECT 1, id, 0, 100 FROM accounts WHERE code='2080';
		INSERT INTO vouchers(id,journal_entry_id,filename,mime,sha256,size,path,uploaded_at)
		VALUES(1,1,'broken.pdf','application/pdf','hash','bad size','test','2026-01-10');`)
	late := getBooks(s, cookie, path)
	if late.Code != http.StatusInternalServerError || late.Header().Get("Content-Disposition") != "" || bytes.HasPrefix(late.Body.Bytes(), []byte("PK")) {
		t.Fatalf("voucher index failure returned a partial bundle: %d %v", late.Code, late.Header())
	}
	carry := getBooks(s, cookie, "/reports/books-export?from=2026-01-12&to=2026-01-31")
	if carry.Code != http.StatusOK {
		t.Fatal(carry.Code, carry.Body.String())
	}
	bundle = readBooksZIP(t, carry.Body.Bytes())
	carryBalance := readBooksCSV(t, bundle["trial_balance.csv"])
	if len(readBooksCSV(t, bundle["journal.csv"])) != 0 || len(carryBalance) != 2 || carryBalance[0]["opening_cents"] != "100" ||
		carryBalance[0]["period_debit_cents"] != "0" || carryBalance[0]["closing_cents"] != "100" {
		t.Fatalf("no-activity period lost carry-forward balances: %v", carryBalance)
	}
	execBooksFixture(t, db, `
		INSERT INTO journal_entries(id, number, date, period, description, created_at)
		VALUES (2,2,'2026-01-11','2026-01','Broken posting','2026-01-11');
		INSERT INTO postings(entry_id, account_id, debit_cents, credit_cents)
		SELECT 2, id, 'not-an-integer', 0 FROM accounts WHERE code='1910';`)
	for _, target := range []string{"/journal/csv", path} {
		got := getBooks(s, cookie, target)
		if got.Code != http.StatusInternalServerError || got.Header().Get("Content-Disposition") != "" ||
			strings.Contains(got.Body.String(), "Good posting") || bytes.HasPrefix(got.Body.Bytes(), []byte("PK")) {
			t.Fatalf("partial success for %s: %d %v %q", target, got.Code, got.Header(), got.Body.Bytes())
		}
	}
	if got := callBooksTool(t, s, token, `{"from_date":"2026-01-01","to_date":"2026-01-31"}`); got.Error == nil || len(got.Result.Bundle) != 0 {
		t.Fatalf("tool returned a partial bundle: %s", got.Error)
	}
}
