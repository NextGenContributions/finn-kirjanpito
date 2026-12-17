package web

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

type archiveUser struct{ cookie, csrf string }

func archiveSession(t *testing.T, s *Server, email, role string) archiveUser {
	t.Helper()
	id, err := auth.CreateUser(t.Context(), s.db, email, role, "a sufficiently long password", role)
	if err != nil {
		t.Fatal(err)
	}
	cookie, sess, err := auth.CreateSession(t.Context(), s.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return archiveUser{cookie, sess.CSRFToken}
}

func archiveRequest(s *Server, u archiveUser, method, path, contentType string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if u.cookie != "" {
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: u.cookie})
		r.Header.Set("X-CSRF-Token", u.csrf)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func archivePost(s *Server, u archiveUser, path string, form url.Values) *httptest.ResponseRecorder {
	return archiveRequest(s, u, http.MethodPost, path, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
}

func archiveUpload(t *testing.T, s *Server, u archiveUser, path string, data []byte, csrfInForm bool) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if csrfInForm {
		if err := mw.WriteField("csrf_token", u.csrf); err != nil {
			t.Fatal(err)
		}
		u.csrf = ""
	}
	part, err := mw.CreateFormFile("archive", "restored.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return archiveRequest(s, u, http.MethodPost, path, mw.FormDataContentType(), &body)
}

func TestArchiveVerificationUploadHasDedicatedLimit(t *testing.T) {
	s, db, _, _ := booksTestServer(t)
	user := archiveSession(t, s, "archive-upload@example.com", "member")
	ctx := t.Context()
	bank, err := ledger.GetAccountByCode(ctx, db, "1910")
	if err != nil {
		t.Fatal(err)
	}
	equity, err := ledger.GetAccountByCode(ctx, db, "2080")
	if err != nil {
		t.Fatal(err)
	}
	entry, err := ledger.CreateEntry(ctx, db, ledger.EntryInput{Date: "2026-05-01", Description: "Opening funding", SupportReference: "Board minutes",
		Lines: []ledger.PostingInput{{AccountID: bank.ID, DebitCents: 100}, {AccountID: equity.ID, CreditCents: 100}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"scan-1.pdf", "scan-2.pdf"} {
		data := make([]byte, 7<<20)
		rand.Read(data)
		copy(data, "%PDF-1.4\n")
		if _, saveErr := files.SaveVoucher(ctx, db, s.fileStore, &entry, nil, bytes.NewReader(data), name, 2026); saveErr != nil {
			t.Fatal(saveErr)
		}
	}
	var bundle bytes.Buffer
	export, err := reports.WriteYearArchive(ctx, db, s.fileStore, &bundle, 2026, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Len() <= 13<<20 {
		t.Fatalf("fixture is only %d bytes", bundle.Len())
	}
	const path = "/year-end/2026/archives/verify"
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, csrfInForm := range []bool{true, false} {
		if w := archiveUpload(t, s, user, path, bundle.Bytes(), csrfInForm); w.Code != http.StatusOK ||
			!strings.Contains(w.Body.String(), "data-archive-ok") || !strings.Contains(w.Body.String(), export.Manifest.ArchiveChecksum) {
			t.Fatalf("valid larger upload (CSRF in form: %t): %d %s", csrfInForm, w.Code, w.Body.String())
		}
		if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
			t.Fatalf("multipart temporary files were not removed: %v (%v)", entries, err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.ContentLength = maxArchiveUpload + 1
	req.Header.Set("Content-Type", "multipart/form-data; boundary=archive")
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: user.cookie})
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request: %d, want 413", w.Code)
	}
}

func TestYearArchiveWebFlow(t *testing.T) {
	s, db, _, _ := booksTestServer(t)
	admin := archiveSession(t, s, "archive-admin@example.com", "admin")
	member := archiveSession(t, s, "archive-member@example.com", "member")
	bank, err := ledger.GetAccountByCode(t.Context(), db, "1910")
	if err != nil {
		t.Fatal(err)
	}
	equity, err := ledger.GetAccountByCode(t.Context(), db, "2080")
	if err != nil {
		t.Fatal(err)
	}
	entry, err := ledger.CreateEntry(t.Context(), db, ledger.EntryInput{Date: "2026-05-01", Description: "Share capital", SupportReference: "Board minutes 1",
		Lines: []ledger.PostingInput{{AccountID: bank.ID, DebitCents: 250000}, {AccountID: equity.ID, CreditCents: 250000}}})
	if err != nil {
		t.Fatal(err)
	}
	original := []byte("%PDF-1.4\nbank receipt")
	voucher, err := files.SaveVoucher(t.Context(), db, s.fileStore, &entry, nil, bytes.NewReader(original), "receipt.pdf", 2026)
	if err != nil {
		t.Fatal(err)
	}

	const page = "/year-end/2026/archives"
	if w := archiveRequest(s, archiveUser{}, http.MethodGet, page, "", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("unauthenticated page: %d", w.Code)
	}
	w := archiveRequest(s, member, http.MethodGet, page+"?lang=en", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "KPL 2:10") || !strings.Contains(w.Body.String(), "2033-12-31") ||
		!strings.Contains(w.Body.String(), "2037-03-31") || !strings.Contains(w.Body.String(), "sha256sum -c SHA256SUMS") {
		t.Fatalf("archive page: %d\n%s", w.Code, w.Body.String())
	}
	if w = archiveRequest(s, member, http.MethodGet, "/year-end/2026", "", nil); !strings.Contains(w.Body.String(), `href="/year-end/2026/archives"`) {
		t.Fatal("year-end page lacks archive link")
	}
	if w = archivePost(s, member, page, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	list, err := reports.ListYearArchives(t.Context(), db, 2026)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	rec := list[0]
	w = archiveRequest(s, member, http.MethodGet, page, "", nil)
	if !strings.Contains(w.Body.String(), rec.ArchiveChecksum) || !strings.Contains(w.Body.String(), ">member<") {
		t.Fatal("archive list lacks checksum or creator")
	}

	download := page + "/" + int64Str(rec.ID) + "/download"
	if w = archiveRequest(s, archiveUser{}, http.MethodGet, download, "", nil); w.Code != http.StatusSeeOther || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("unauthenticated download: %d", w.Code)
	}
	if w = archiveRequest(s, member, http.MethodGet, "/year-end/2025/archives/"+int64Str(rec.ID)+"/download", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("download under another year: %d", w.Code)
	}
	w = archiveRequest(s, member, http.MethodGet, download, "", nil)
	data := w.Body.Bytes()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/zip" || !strings.Contains(w.Header().Get("Content-Disposition"), rec.Filename) {
		t.Fatalf("download: %d %v", w.Code, w.Header())
	}
	if report := reports.VerifyYearArchive(bytes.NewReader(data), int64(len(data))); !report.OK() || report.Counts["attachment_files"].Count != 1 {
		t.Fatalf("downloaded archive:\n%s", report)
	}
	if bundle := readBooksZIP(t, data); !bytes.Equal(bundle["attachments/files/"+int64Str(voucher.ID)+"-receipt.pdf"], original) || bundle["README.txt"] == nil {
		t.Fatal("attachment bytes or README missing from download")
	}

	if w = archivePost(s, member, page+"/"+int64Str(rec.ID)+"/verify", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-archive-ok") {
		t.Fatalf("verify stored: %d", w.Code)
	}
	if w = archiveUpload(t, s, member, page+"/verify", data, true); !strings.Contains(w.Body.String(), "data-archive-ok") ||
		!regexp.MustCompile(`archive #`+int64Str(rec.ID)).MatchString(w.Body.String()) {
		t.Fatalf("verify upload:\n%s", w.Body.String())
	}
	bundle := readBooksZIP(t, data)
	tampered := rewriteBundle(t, bundle, "ledger/journal.csv", append(bundle["ledger/journal.csv"], "x\r\n"...))
	if w = archiveUpload(t, s, member, page+"/verify", tampered, true); !strings.Contains(w.Body.String(), "data-archive-failed") ||
		!strings.Contains(w.Body.String(), "ledger/journal.csv") {
		t.Fatalf("tampered upload not reported:\n%s", w.Body.String())
	}

	del := page + "/" + int64Str(rec.ID) + "/delete"
	if w = archivePost(s, member, del, url.Values{"reason": {"cleanup"}}); w.Code != http.StatusForbidden {
		t.Fatalf("member delete: %d", w.Code)
	}
	if w = archivePost(s, admin, del, url.Values{"reason": {" "}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("delete without reason: %d", w.Code)
	}
	if w = archivePost(s, admin, del, url.Values{"reason": {"Duplicate copy"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if w = archiveRequest(s, member, http.MethodGet, download, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("download after delete: %d", w.Code)
	}
	w = archiveRequest(s, member, http.MethodGet, page+"?lang=en", "", nil)
	if !strings.Contains(w.Body.String(), "File deleted") || !strings.Contains(w.Body.String(), "Duplicate copy") || !strings.Contains(w.Body.String(), rec.ArchiveChecksum) {
		t.Fatal("deleted archive record not kept in the list")
	}
	var audits int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity = 'year_archives' AND entity_id = ? AND
		(action = 'year_archive_created' OR action = 'year_archive_deleted' AND detail LIKE '%Duplicate copy%')`, rec.ID).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audit entries: %d %v", audits, err)
	}
}

func rewriteBundle(t *testing.T, bundle map[string][]byte, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for n, c := range bundle {
		if n == name {
			c = content
		}
		w, err := z.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(c)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
