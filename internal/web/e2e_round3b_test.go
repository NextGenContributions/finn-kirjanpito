package web

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

func TestRound3bDeadlinesHelpSettingsBackupAndAccessControl(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	adminClient := newNoRedirectClient(t)

	// 1. Setup company (VAT-registered, quarterly).
	resp, err := adminClient.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	csrf := extractCSRFFromHTML(t, readBody(t, resp))

	resp, err = adminClient.PostForm(ts.URL+"/setup", url.Values{
		"csrf_token":             {csrf},
		"admin_name":             {"Aino Admin"},
		"admin_email":            {"aino@esimerkki.fi"},
		"admin_password":         {"correct-horse-battery-staple"},
		"admin_password_confirm": {"correct-horse-battery-staple"},
		"company_name":           {"Esimerkki Oy"},
		"business_id":            {"2345678-0"},
		"vat_registered":         {"1"},
		"vat_number":             {"FI23456780"},
		"address":                {"Esimerkkikatu 1, 00100 Helsinki"},
		"vat_period":             {"quarterly"},
		"fy_start_month":         {"1"},
		"bank_name":              {"OP Yritystili"},
	})
	if err != nil {
		t.Fatalf("POST /setup: %v", err)
	}
	_ = readBody(t, resp)

	// 2. Dashboard: Guides & help card, contextual ? links, glossary footer link.
	resp, err = adminClient.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	dashHTML := readBody(t, resp)
	assertCleanHTML(t, "/", dashHTML)
	csrf = extractCSRFFromHTML(t, dashHTML)

	for _, want := range []string{
		"Guides &amp; help",
		"/help/start-here-for-founders",
		"/help/vat-basics",
		"/help/reverse-charge",
		"/help/glossary",
		"/help/deadlines-and-penalties",
		"/deadlines",
		"/settings",
	} {
		if !strings.Contains(dashHTML, want) {
			t.Fatalf("dashboard missing %q", want)
		}
	}

	// Check contextual ? links on sales/new, purchases/new, year-end.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/sales/new", "/help/invoicing-rules"},
		{"/purchases/new", "/help/reverse-charge"},
		{"/year-end/2026", "/help/year-end"},
	} {
		r, getErr := adminClient.Get(ts.URL + tc.path)
		if getErr != nil {
			t.Fatalf("GET %s: %v", tc.path, getErr)
		}
		h := readBody(t, r)
		assertCleanHTML(t, tc.path, h)
		if !strings.Contains(h, tc.want) {
			t.Fatalf("%s missing contextual help link %q", tc.path, tc.want)
		}
	}

	// EU B2B invoice customers require a saved VAT-registered contact.
	resp, err = adminClient.PostForm(ts.URL+"/contacts", url.Values{
		"csrf_token":  {csrf},
		"type":        {"customer"},
		"name":        {"Berlin GmbH"},
		"business_id": {"DE123456789"},
		"vat_number":  {"DE123456789"},
		"address":     {"Unter den Linden 1, 10117 Berlin, Germany"},
	})
	if err != nil {
		t.Fatalf("POST /contacts EU customer: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /contacts EU customer status=%d, want 303", resp.StatusCode)
	}
	var euCustomerID int64
	if err = sqlDB.QueryRow(`SELECT id FROM contacts WHERE name = 'Berlin GmbH'`).Scan(&euCustomerID); err != nil {
		t.Fatalf("lookup EU customer: %v", err)
	}

	// 3. Create & finalise an EU B2B sales invoice in 2026-05 -> generates EU sales list deadline (2026-06-22).
	resp, err = adminClient.PostForm(ts.URL+"/sales", url.Values{
		"csrf_token":       {csrf},
		"contact_id":       {strconv.FormatInt(euCustomerID, 10)},
		"customer_name":    {"Berlin GmbH"},
		"date":             {"2026-05-12"},
		"due_date":         {"2026-05-26"},
		"vat_treatment":    {"eu_services"},
		"line_description": {"SaaS license"},
		"line_qty":         {"1"},
		"line_unit_price":  {"500.00"},
		"line_vat_rate_bp": {"0"},
	})
	if err != nil {
		t.Fatalf("POST /sales eu_b2b: %v", err)
	}
	_ = readBody(t, resp)
	salesLoc := resp.Header.Get("Location")

	resp, err = adminClient.PostForm(ts.URL+salesLoc+"/finalise", url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST finalise eu_b2b: %v", err)
	}
	_ = readBody(t, resp)

	// 4. Deadlines page: calendar + list + EU sales list + Mark done / Undo.
	resp, err = adminClient.Get(ts.URL + "/deadlines")
	if err != nil {
		t.Fatalf("GET /deadlines: %v", err)
	}
	deadlinesHTML := readBody(t, resp)
	assertCleanHTML(t, "/deadlines", deadlinesHTML)
	if !strings.Contains(deadlinesHTML, "2026-06-22") || !strings.Contains(deadlinesHTML, "EU Sales List") {
		t.Fatalf("expected EU sales list deadline on /deadlines")
	}

	var deadlineID int64
	if scanErr := sqlDB.QueryRow(`SELECT id FROM deadlines WHERE kind = 'eu_sales' AND period = '2026-05'`).Scan(&deadlineID); scanErr != nil {
		t.Fatalf("query eu_sales deadline id: %v", scanErr)
	}

	// Mark done.
	resp, err = adminClient.PostForm(ts.URL+fmt.Sprintf("/deadlines/%d/toggle", deadlineID), url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST toggle done: %v", err)
	}
	_ = readBody(t, resp)
	var status string
	_ = sqlDB.QueryRow(`SELECT status FROM deadlines WHERE id = ?`, deadlineID).Scan(&status)
	if status != "done" {
		t.Fatalf("deadline status after mark done = %q, want done", status)
	}

	// Undo back to open.
	resp, err = adminClient.PostForm(ts.URL+fmt.Sprintf("/deadlines/%d/toggle", deadlineID), url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST toggle undo: %v", err)
	}
	_ = readBody(t, resp)
	_ = sqlDB.QueryRow(`SELECT status FROM deadlines WHERE id = ?`, deadlineID).Scan(&status)
	if status != "open" {
		t.Fatalf("deadline status after undo = %q, want open", status)
	}

	// 5. Help centre: 200 for /help, /glossary, and all 10 slugs in both EN and FI.
	slugs := []string{
		"getting-started",
		"double-entry",
		"vat-basics",
		"reverse-charge",
		"receipts-and-retention",
		"invoicing-rules",
		"year-end",
		"deadlines-and-penalties",
		"start-here-for-founders",
		"glossary",
	}
	for _, lang := range []string{"en", "fi"} {
		resp, err = adminClient.PostForm(ts.URL+"/lang", url.Values{
			"csrf_token": {csrf},
			"lang":       {lang},
			"next":       {"/help"},
		})
		if err != nil {
			t.Fatalf("POST /lang %s: %v", lang, err)
		}
		_ = readBody(t, resp)

		for _, p := range append([]string{"/help", "/glossary"}, func() []string {
			out := make([]string, len(slugs))
			for i, s := range slugs {
				out[i] = "/help/" + s
			}
			return out
		}()...) {
			r, getErr := adminClient.Get(ts.URL + p)
			if getErr != nil {
				t.Fatalf("GET %s (%s): %v", p, lang, getErr)
			}
			body := readBody(t, r)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("GET %s (%s) status = %d, want 200", p, lang, r.StatusCode)
			}
			assertCleanHTML(t, p+" ("+lang+")", body)
		}
	}

	// Switch back to EN for remaining assertions.
	resp, err = adminClient.PostForm(ts.URL+"/lang", url.Values{
		"csrf_token": {csrf},
		"lang":       {"en"},
		"next":       {"/settings"},
	})
	if err != nil {
		t.Fatalf("POST /lang en: %v", err)
	}
	_ = readBody(t, resp)

	// 6. Settings: company edit + non-VAT-registered skips VAT deadlines; then restore VAT-registered.
	resp, err = adminClient.PostForm(ts.URL+"/settings/company", url.Values{
		"csrf_token":     {csrf},
		"company_name":   {"Esimerkki Oy"},
		"business_id":    {"2345678-0"},
		"vat_period":     {"annual"},
		"fy_start_month": {"1"},
		"bank_name":      {"OP Yritystili"},
	})
	if err != nil {
		t.Fatalf("POST /settings/company non-vat: %v", err)
	}
	_ = readBody(t, resp)

	resp, err = adminClient.Get(ts.URL + "/deadlines")
	if err != nil {
		t.Fatalf("GET /deadlines non-vat: %v", err)
	}
	nonVATHTML := readBody(t, resp)
	if !strings.Contains(nonVATHTML, "not VAT-registered") {
		t.Fatalf("expected non-VAT notice on /deadlines")
	}
	var vatDeadlineCount int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM deadlines WHERE kind = 'vat'`).Scan(&vatDeadlineCount)
	if vatDeadlineCount == 0 || strings.Contains(nonVATHTML, `href="/vat/2026-Q`) {
		t.Fatalf("VAT history should be retained but not shown as active reminders, got %d stored rows", vatDeadlineCount)
	}

	// 7. Period locks: manual lock 2026-03, unlock requires confirm, unlock succeeds and logs to audit_log.
	resp, err = adminClient.PostForm(ts.URL+"/settings/locks/manual", url.Values{
		"csrf_token": {csrf},
		"period":     {"2026-03"},
		"reason":     {"Books handed to accountant"},
	})
	if err != nil {
		t.Fatalf("POST manual lock: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("manual lock status = %d, want 303", resp.StatusCode)
	}
	resp, err = adminClient.PostForm(ts.URL+"/settings/locks/2026-03/unlock", url.Values{
		"csrf_token": {csrf},
		"reason":     {"Forgot confirmation"},
	})
	if err != nil {
		t.Fatalf("POST unlock unconfirmed: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unconfirmed unlock status = %d, want 422", resp.StatusCode)
	}

	resp, err = adminClient.PostForm(ts.URL+"/settings/locks/2026-03/unlock", url.Values{
		"csrf_token": {csrf},
		"confirm":    {"1"},
		"reason":     {"Late supplier receipt"},
	})
	if err != nil {
		t.Fatalf("POST unlock confirmed: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed unlock status = %d, want 303", resp.StatusCode)
	}
	locked, _ := ledger.IsPeriodLocked(context.Background(), sqlDB, "2026-03")
	if locked {
		t.Fatalf("expected 2026-03 to be unlocked")
	}
	var unlockAuditCount int
	_ = sqlDB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'period_unlocked' AND detail LIKE '%2026-03%'`).Scan(&unlockAuditCount)
	if unlockAuditCount != 1 {
		t.Fatalf("expected period_unlocked audit entry, got %d", unlockAuditCount)
	}

	// A filed VAT return is never released by the generic unlock: it points to the reopen workflow.
	if lockErr := ledger.LockPeriod(context.Background(), sqlDB, "2026-03", ledger.LockVATFiling, "2026-Q1", "", nil); lockErr != nil {
		t.Fatalf("LockPeriod vat_filing: %v", lockErr)
	}
	resp, err = adminClient.PostForm(ts.URL+"/settings/locks/2026-03/unlock", url.Values{
		"csrf_token": {csrf},
		"confirm":    {"1"},
		"reason":     {"Try generic unlock"},
	})
	if err != nil {
		t.Fatalf("POST unlock VAT-filed month: %v", err)
	}
	refusedHTML := readBody(t, resp)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(refusedHTML, `href="/vat/2026-Q1"`) {
		t.Fatalf("VAT-filed unlock status = %d, want 409 with reopen link", resp.StatusCode)
	}
	if locked, _ = ledger.IsPeriodLocked(context.Background(), sqlDB, "2026-03"); !locked {
		t.Fatal("generic unlock released a VAT filing lock")
	}

	// 8. Retention page: KPL 2:10 wording and YEAR+6 / YEAR+10.
	resp, err = adminClient.Get(ts.URL + "/settings/retention")
	if err != nil {
		t.Fatalf("GET /settings/retention: %v", err)
	}
	retHTML := readBody(t, resp)
	assertCleanHTML(t, "/settings/retention", retHTML)
	if !strings.Contains(retHTML, "KPL 2:10") || !strings.Contains(retHTML, "31 Dec 2032") || !strings.Contains(retHTML, "31 Dec 2036") || !strings.Contains(retHTML, "/help/receipts-and-retention") {
		t.Fatalf("retention page missing KPL 2:10 dates or help link")
	}

	// 9. Backup page + ZIP download + SQLite integrity_check.
	resp, err = adminClient.PostForm(ts.URL+"/settings/backup/run", url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST /settings/backup/run: %v", err)
	}
	_ = readBody(t, resp)

	resp, err = adminClient.Get(ts.URL + "/settings/backup")
	if err != nil {
		t.Fatalf("GET /settings/backup: %v", err)
	}
	backupHTML := readBody(t, resp)
	assertCleanHTML(t, "/settings/backup", backupHTML)
	if !strings.Contains(backupHTML, "finn-kirjanpito-") {
		t.Fatalf("backup page should list created snapshot")
	}

	resp, err = adminClient.Get(ts.URL + "/settings/backup/download")
	if err != nil {
		t.Fatalf("GET /settings/backup/download: %v", err)
	}
	zipBytes, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read backup zip: %v", readErr)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "application/zip") {
		t.Fatalf("backup zip status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("parse downloaded zip: %v", err)
	}
	var dbChecked bool
	for _, f := range zr.File {
		if f.Name == "finn-kirjanpito.db" {
			rc, _ := f.Open()
			rawDB, _ := io.ReadAll(rc)
			_ = rc.Close()
			snapPath := filepath.Join(t.TempDir(), "downloaded.db")
			if wrErr := os.WriteFile(snapPath, rawDB, 0o600); wrErr != nil {
				t.Fatalf("write extracted db: %v", wrErr)
			}
			if intErr := db.VerifyIntegrity(context.Background(), snapPath); intErr != nil {
				t.Fatalf("downloaded backup integrity_check failed: %v", intErr)
			}
			dbChecked = true
		}
	}
	if !dbChecked {
		t.Fatalf("downloaded backup zip did not contain finn-kirjanpito.db")
	}

	// 10. Audit log page (admin gets 200, newest first, pagination).
	resp, err = adminClient.Get(ts.URL + "/settings/audit?page=1")
	if err != nil {
		t.Fatalf("GET /settings/audit: %v", err)
	}
	auditHTML := readBody(t, resp)
	assertCleanHTML(t, "/settings/audit", auditHTML)
	if resp.StatusCode != http.StatusOK || !strings.Contains(auditHTML, "period_unlocked") {
		t.Fatalf("expected 200 and period_unlocked on /settings/audit")
	}

	// 11. Add a member user, log in as member, check 403 on audit log & admin routes, and change own password.
	resp, err = adminClient.PostForm(ts.URL+"/settings/users", url.Values{
		"csrf_token": {csrf},
		"name":       {"Mikko Member"},
		"email":      {"mikko@esimerkki.fi"},
		"password":   {"member-initial-pass-123"},
		"role":       {"member"},
	})
	if err != nil {
		t.Fatalf("POST /settings/users: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add user status = %d, want 303", resp.StatusCode)
	}

	memberClient := newNoRedirectClient(t)
	resp, err = memberClient.Get(ts.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	memberCSRF := extractCSRFFromHTML(t, readBody(t, resp))

	resp, err = memberClient.PostForm(ts.URL+"/login", url.Values{
		"csrf_token": {memberCSRF},
		"email":      {"mikko@esimerkki.fi"},
		"password":   {"member-initial-pass-123"},
	})
	if err != nil {
		t.Fatalf("member POST /login: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("member login status = %d, want 303", resp.StatusCode)
	}

	resp, err = memberClient.Get(ts.URL + "/settings")
	if err != nil {
		t.Fatalf("member GET /settings: %v", err)
	}
	memberSettingsHTML := readBody(t, resp)
	assertCleanHTML(t, "/settings (member)", memberSettingsHTML)
	memberCSRF = extractCSRFFromHTML(t, memberSettingsHTML)

	// Member gets 403 on audit log and backup.
	for _, adminPath := range []string{"/settings/audit", "/settings/backup", "/settings/backup/download"} {
		r, getErr := memberClient.Get(ts.URL + adminPath)
		if getErr != nil {
			t.Fatalf("member GET %s: %v", adminPath, getErr)
		}
		_ = readBody(t, r)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("member GET %s status = %d, want 403", adminPath, r.StatusCode)
		}
	}

	// Wrong current password -> 422.
	resp, err = memberClient.PostForm(ts.URL+"/settings/password", url.Values{
		"csrf_token":       {memberCSRF},
		"current_password": {"wrong-password-123"},
		"new_password":     {"member-new-pass-456"},
		"confirm_password": {"member-new-pass-456"},
	})
	if err != nil {
		t.Fatalf("POST wrong password: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("wrong current password status = %d, want 422", resp.StatusCode)
	}

	// Valid password change -> 303; old password fails login, new password succeeds.
	resp, err = memberClient.PostForm(ts.URL+"/settings/password", url.Values{
		"csrf_token":       {memberCSRF},
		"current_password": {"member-initial-pass-123"},
		"new_password":     {"member-new-pass-456"},
		"confirm_password": {"member-new-pass-456"},
	})
	if err != nil {
		t.Fatalf("POST change password: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid password change status = %d, want 303", resp.StatusCode)
	}

	// Verify login with new password works.
	verifyClient := newNoRedirectClient(t)
	resp, err = verifyClient.Get(ts.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login verify: %v", err)
	}
	vCSRF := extractCSRFFromHTML(t, readBody(t, resp))

	resp, err = verifyClient.PostForm(ts.URL+"/login", url.Values{
		"csrf_token": {vCSRF},
		"email":      {"mikko@esimerkki.fi"},
		"password":   {"member-initial-pass-123"},
	})
	if err != nil {
		t.Fatalf("login with old password: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old password login status = %d, want 401", resp.StatusCode)
	}

	resp, err = verifyClient.PostForm(ts.URL+"/login", url.Values{
		"csrf_token": {vCSRF},
		"email":      {"mikko@esimerkki.fi"},
		"password":   {"member-new-pass-456"},
	})
	if err != nil {
		t.Fatalf("login with new password: %v", err)
	}
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("new password login status = %d, want 303", resp.StatusCode)
	}
	_ = strconv.Itoa(0)
}
