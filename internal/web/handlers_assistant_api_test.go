package web

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

func TestAssistantAPIIsolationAndUploadLimits(t *testing.T) {
	srv, database := newTestServer(t)
	type credentials struct{ token, csrf string }
	var users []credentials
	for _, name := range []string{"one", "two"} {
		id, err := auth.CreateUser(context.Background(), database, name+"@example.test", name, "a sufficiently long password", "admin")
		if err != nil {
			t.Fatal(err)
		}
		token, session, err := auth.CreateSession(context.Background(), database, id)
		if err != nil {
			t.Fatal(err)
		}
		users = append(users, credentials{token, session.CSRFToken})
	}
	request := func(user credentials, method, path, contentType string, body []byte, csrf bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: user.token})
		req.Header.Set("Content-Type", contentType)
		if csrf {
			req.Header.Set("X-CSRF-Token", user.csrf)
		}
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	res := request(users[0], "POST", "/assistant/api/conversations", "application/json", []byte(`{"title":"private"}`), true)
	if res.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Code, res.Body.String())
	}
	var conversation struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &conversation); err != nil {
		t.Fatal(err)
	}
	path := "/assistant/api/conversations/" + conversation.ID
	for _, method := range []string{"GET", "DELETE", "PATCH"} {
		res = request(users[1], method, path, "application/json", []byte(`{"title":"stolen"}`), true)
		if res.Code != http.StatusNotFound {
			t.Errorf("cross-user %s: %d", method, res.Code)
		}
	}
	if res = request(users[0], "DELETE", path, "", nil, false); res.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: %d", res.Code)
	}
	upload := func(filename, data string) *httptest.ResponseRecorder {
		t.Helper()
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		f, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if err = mw.Close(); err != nil {
			t.Fatal(err)
		}
		return request(users[0], "POST", "/assistant/api/attachments", mw.FormDataContentType(), b.Bytes(), true)
	}
	if res = upload("notes.txt", strings.Repeat("x", (1<<20)+1)); res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload: %d %s", res.Code, res.Body.String())
	}
	if res = upload("notes.pdf", "not a pdf"); res.Code != http.StatusBadRequest {
		t.Fatalf("invalid type: %d", res.Code)
	}
	res = upload("notes.txt", "private text")
	if res.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", res.Code, res.Body.String())
	}
	var attachment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &attachment); err != nil {
		t.Fatal(err)
	}
	attachmentPath := "/assistant/api/attachments/" + attachment.ID
	if res = request(users[1], "GET", attachmentPath, "", nil, false); res.Code != http.StatusNotFound {
		t.Fatalf("cross-user attachment: %d", res.Code)
	}
	if res = request(users[0], "GET", attachmentPath, "", nil, false); res.Code != http.StatusOK || res.Body.String() != "private text" {
		t.Fatalf("owner download: %d %s", res.Code, res.Body.String())
	}
}
