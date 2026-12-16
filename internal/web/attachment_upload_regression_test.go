package web

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
)

type spillCheckingReader struct {
	reader io.Reader
	dir    string
	spill  bool
}

func (r *spillCheckingReader) Read(p []byte) (int, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil || len(entries) != 0 {
		r.spill = true
	}
	return r.reader.Read(p)
}

func TestMultipartUploadsNeverSpill(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "uploads@example.test", "Uploads", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := srv.agentStore.CreateConversation(context.Background(), userID, "Uploads")
	if err != nil {
		t.Fatal(err)
	}
	tempDir := filepath.Join(t.TempDir(), "watch")
	if mkdirErr := os.Mkdir(tempDir, 0o700); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	t.Setenv("TMPDIR", tempDir)

	for _, path := range []string{"/assistant/api/attachments", "/assistant/" + conversation.ID + "/attachments"} {
		for _, mode := range []string{"header", "form", "mixed-case", "invalid-csrf", "oversized"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				var body bytes.Buffer
				writer := multipart.NewWriter(&body)
				if mode == "form" || mode == "mixed-case" || mode == "oversized" {
					if writeErr := writer.WriteField("csrf_token", session.CSRFToken); writeErr != nil {
						t.Fatal(writeErr)
					}
				}
				part, err := writer.CreateFormFile("file", "image.png")
				if err != nil {
					t.Fatal(err)
				}
				size := 2 << 20
				if mode == "oversized" {
					size = 14 << 20
				}
				if _, err := part.Write(append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte("x"), size)...)); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				reader := &spillCheckingReader{reader: bytes.NewReader(body.Bytes()), dir: tempDir}
				req := httptest.NewRequest(http.MethodPost, path, reader)
				contentType := writer.FormDataContentType()
				if mode == "mixed-case" {
					contentType = strings.Replace(contentType, "multipart/form-data", "Multipart/Form-Data", 1)
				}
				req.Header.Set("Content-Type", contentType)
				if mode == "header" {
					req.Header.Set("X-CSRF-Token", session.CSRFToken)
				}
				req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
				res := httptest.NewRecorder()
				srv.Handler().ServeHTTP(res, req)
				if reader.spill {
					t.Fatal("multipart request created a temporary file")
				}
				if mode == "header" || mode == "form" || mode == "mixed-case" {
					if res.Code != http.StatusCreated {
						t.Fatalf("upload: %d %s", res.Code, res.Body.String())
					}
				} else if res.Code == http.StatusCreated {
					t.Fatalf("unexpected successful %s request", mode)
				}
				if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
					t.Fatalf("temporary files left behind: %v, %v", entries, err)
				}
			})
		}
	}
}

func TestLibraryAttachControls(t *testing.T) {
	page, err := embeddedFS.ReadFile("templates/assistant.html")
	if err != nil {
		t.Fatal(err)
	}

	script, err := embeddedFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), `data-library-attach="{{.ID}}"`) ||
		!strings.Contains(string(script), "attachPageFile({id:") ||
		!strings.Contains(string(script), "attachWidgetFile(file)") {
		t.Fatal("library attach controls are not wired for both composers")
	}
}

func TestMultipartCSRFParsingDoesNotSpillOtherForms(t *testing.T) {
	srv, database := newTestServer(t)
	userID, err := auth.CreateUser(context.Background(), database, "form@example.test", "Form", "a sufficiently long password", "admin")
	if err != nil {
		t.Fatal(err)
	}
	token, session, err := auth.CreateSession(context.Background(), database, userID)
	if err != nil {
		t.Fatal(err)
	}
	tempDir := filepath.Join(t.TempDir(), "watch")
	if mkdirErr := os.Mkdir(tempDir, 0o700); mkdirErr != nil {
		t.Fatal(mkdirErr)
	}
	t.Setenv("TMPDIR", tempDir)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if writeErr := writer.WriteField("csrf_token", session.CSRFToken); writeErr != nil {
		t.Fatal(writeErr)
	}
	part, err := writer.CreateFormFile("receipt", "receipt.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bytes.Repeat([]byte("x"), 12<<20+128<<10)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader := &spillCheckingReader{reader: bytes.NewReader(body.Bytes()), dir: tempDir}
	req := httptest.NewRequest(http.MethodPost, "/purchases", reader)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	res := httptest.NewRecorder()
	handler := srv.withSessionAndCSRF(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusNoContent || reader.spill {
		t.Fatalf("status = %d, spilled = %v", res.Code, reader.spill)
	}
}
