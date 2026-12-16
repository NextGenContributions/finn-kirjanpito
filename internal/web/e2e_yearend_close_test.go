package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

// TestYearEndCloseGatesViaWeb walks a dormant non-VAT year through the staged
// close: readiness attestations, a stale-pack refusal, the seal with sign-off,
// the frozen print pack, separate 6B/PRH evidence and an audited reopen.
func TestYearEndCloseGatesViaWeb(t *testing.T) {
	srv, sqlDB := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := newNoRedirectClient(t)
	ctx := context.Background()

	resp, err := client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatal(err)
	}
	csrf := extractCSRFFromHTML(t, readBody(t, resp))
	resp, err = client.PostForm(ts.URL+"/setup", url.Values{
		"csrf_token": {csrf}, "admin_name": {"Aino Virtanen"}, "admin_email": {"aino@esimerkki.fi"},
		"admin_password": {"correct-horse-battery-staple"}, "admin_password_confirm": {"correct-horse-battery-staple"},
		"company_name": {"Lepo Oy"}, "business_id": {"2345678-0"}, "address": {"Esimerkkikatu 1, 00100 Helsinki"},
		"fy_start_month": {"1"}, "bank_name": {"OP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = readBody(t, resp)
	resp, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	csrf = extractCSRFFromHTML(t, readBody(t, resp))
	post := func(path string, form url.Values) (int, string) {
		t.Helper()
		form.Set("csrf_token", csrf)
		resp, err = client.PostForm(ts.URL+path, form)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return resp.StatusCode, readBody(t, resp)
	}
	get := func(path string) string {
		t.Helper()
		resp, err = client.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, resp.StatusCode)
		}
		assertCleanHTML(t, path, body)
		return body
	}
	filedCount := func() int {
		t.Helper()
		var n int
		if err = sqlDB.QueryRow(`SELECT COUNT(*) FROM deadlines WHERE kind IN ('6b', 'prh') AND period = '2025' AND status = 'done'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, stage := range []string{"review", "readiness", "statements", "signoff", "filing"} {
		get("/year-end/2025?stage=" + stage)
	}
	signOff := url.Values{
		"preparer": {"Aino Virtanen"}, "signatories": {"Aino Virtanen, hallituksen pj"}, "board_approved_on": {"2026-03-01"},
		"dormant_attestation": {"No business activity in 2025."},
	}
	withDigest := func(digest string) url.Values {
		form := url.Values{"review_digest": {digest}}
		for k, v := range signOff {
			form[k] = v
		}
		return form
	}
	if code, body := post("/year-end/2025/lock", withDigest(strings.Repeat("0", 64))); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Failing checks") {
		t.Fatalf("seal before readiness: %d", code)
	}

	if code, _ := post("/year-end/2025/notes", url.Values{"accounting_principles": {"PMA micro provisions"}, "employee_avg": {"0"}}); code != http.StatusSeeOther {
		t.Fatalf("notes: %d", code)
	}
	rd, err := reports.GetReadiness(ctx, sqlDB, 2025, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := post("/year-end/2025/attest", url.Values{"gate": {reports.GateTrialBalance}, "reason": {"trust me"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("hard gate attested via web: %d", code)
	}
	for _, g := range rd.Gates {
		if g.Status == reports.GateFail && g.Attestable {
			if code, _ := post("/year-end/2025/attest", url.Values{"gate": {g.Key}, "reason": {"Reviewed with the accountant: " + g.Key}}); code != http.StatusSeeOther {
				t.Fatalf("attest %s: %d", g.Key, code)
			}
		}
	}
	signoffHTML := get("/year-end/2025?stage=signoff")
	_, _, digest, err := reports.BuildStatementPack(ctx, sqlDB, 2025, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(signoffHTML, digest) {
		t.Fatal("sign-off stage does not carry the review digest")
	}
	get("/year-end/2025/pack")
	if filedCount() != 0 {
		t.Fatal("printing the draft pack marked 6B/PRH filed")
	}

	// Editing the notes after the review makes the reviewed pack stale.
	if code, _ := post("/year-end/2025/notes", url.Values{"accounting_principles": {"PMA micro provisions, revised"}, "employee_avg": {"0"}}); code != http.StatusSeeOther {
		t.Fatalf("notes edit: %d", code)
	}
	if code, body := post("/year-end/2025/lock", withDigest(digest)); code != http.StatusUnprocessableEntity || !strings.Contains(body, "changed after you reviewed") {
		t.Fatalf("stale pack seal: %d", code)
	}
	_, _, digest, err = reports.BuildStatementPack(ctx, sqlDB, 2025, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if code, body := post("/year-end/2025/lock", withDigest(digest)); code != http.StatusSeeOther {
		t.Fatalf("seal: %d %s", code, body)
	}
	version, err := reports.GetActiveStatementVersion(ctx, sqlDB, 2025)
	if err != nil || version == nil || !version.Verified || len(version.PackHash) != 64 {
		t.Fatalf("statement version: %+v %v", version, err)
	}
	packHTML := get("/year-end/2025/pack")
	if !strings.Contains(packHTML, "hallituksen pj") || !strings.Contains(packHTML, "PMA micro provisions, revised") || !strings.Contains(packHTML, version.PackHash[:12]) {
		t.Fatal("sealed pack lacks the frozen notes, signatures or hash")
	}
	if filedCount() != 0 {
		t.Fatal("printing the sealed pack marked 6B/PRH filed")
	}
	if code, _ := post("/year-end/2025/notes", url.Values{"accounting_principles": {"Altered"}, "employee_avg": {"0"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("notes edit after seal: %d", code)
	}
	for _, stage := range []string{"statements", "signoff", "filing"} {
		get("/year-end/2025?stage=" + stage)
	}

	if code, _ := post("/year-end/2025/filings/6b", url.Values{"stage_step": {"submitted"}, "channel": {"omavero"}, "date": {"2026-04-15"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("6B submission without reference: %d", code)
	}
	if code, _ := post("/year-end/2025/filings/6b", url.Values{"stage_step": {"submitted"}, "channel": {"omavero"}, "date": {"2026-04-15"}, "reference": {"OMA-123"}}); code != http.StatusSeeOther {
		t.Fatalf("6B submission: %d", code)
	}
	deadlinesHTML := get("/deadlines")
	if !strings.Contains(deadlinesHTML, "/year-end/2026?stage=filing") {
		t.Fatal("deadlines page does not route 6B/PRH filings to the year-end page")
	}
	var prhID int64
	var sixB, prh string
	if err := sqlDB.QueryRow(`SELECT status FROM deadlines WHERE kind = '6b' AND period = '2025'`).Scan(&sixB); err != nil || sixB != "done" {
		t.Fatalf("6B deadline: %q %v", sixB, err)
	}
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM deadlines WHERE kind = 'prh' AND period = '2025' AND status = 'done'`).Scan(&prhID); err != nil || prhID != 0 {
		t.Fatalf("PRH inferred from the 6B filing: %d %v", prhID, err)
	}
	if err := sqlDB.QueryRow(`SELECT id, status FROM deadlines WHERE kind = 'prh' AND period = '2026'`).Scan(&prhID, &prh); err != nil || prh != "open" {
		t.Fatalf("PRH 2026 deadline: %q %v", prh, err)
	}
	if code, _ := post("/deadlines/"+strconv.FormatInt(prhID, 10)+"/toggle", url.Values{}); code != http.StatusConflict {
		t.Fatalf("PRH manual done: %d", code)
	}
	if code, _ := post("/year-end/2025/filings/prh", url.Values{"stage_step": {"submitted"}, "channel": {"ytj"}, "date": {"2026-04-20"}, "reference": {"PRH-1"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("PRH before adoption: %d", code)
	}

	if code, _ := post("/year-end/2025/reopen", url.Values{"reason": {"Auditor found a missing note"}}); code != http.StatusSeeOther {
		t.Fatalf("reopen: %d", code)
	}
	var reason string
	if err := sqlDB.QueryRow(`SELECT supersede_reason FROM statement_versions WHERE id = ?`, version.ID).Scan(&reason); err != nil || reason != "Auditor found a missing note" {
		t.Fatalf("superseded version reason: %q %v", reason, err)
	}
}
