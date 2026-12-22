package core

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestSignedInCaptureReadsMultipartCSRF(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 13, 16, 0, 0, 0, time.UTC)
	aud, err := audit.New(audit.NewMemory(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(settings.NewMemory(), aud)
	if err != nil {
		t.Fatal(err)
	}
	mem := identity.NewMemory()
	svc, err := identity.New(identity.Deps{
		Users: mem.Users(), Sessions: mem.Sessions(), Passwords: mem.Passwords(),
		TOTP: mem.TOTP(), Recovery: mem.Recovery(), Tokens: mem.Tokens(),
		Audit: aud, Settings: reg, Key: bytes.Repeat([]byte{7}, 32), Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Setup(ctx, identity.SetupInput{
		FirmName: "North Firm", TimeZone: "America/Chicago", AdminName: "Ada Admin",
		AdminEmail: "ada@example.test", Password: "correct-horse-battery", BackupPassphrase: "backup-passphrase",
	}); err != nil {
		t.Fatal(err)
	}
	login, err := svc.Login(ctx, "ada@example.test", "correct-horse-battery")
	if err != nil || login.SessionToken == "" || login.CSRFToken == "" {
		t.Fatal(login, err)
	}
	app := &App{Identity: svc}
	psvc, err := practice.NewWithSettings(practice.NewMemory())
	if err != nil {
		t.Fatal(err)
	}
	h, err := practice.NewHandler(psvc, filepath.Join("..", "..", "web", "templates", "practice"), app.principal)
	if err != nil {
		t.Fatal(err)
	}
	post := func(csrf string) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		if csrf != "" {
			if err := w.WriteField("csrf", csrf); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.WriteField("kind", "person"); err != nil {
			t.Fatal(err)
		}
		if err := w.WriteField("text", "Jane Q. Public\njane.public@acme.example\n(660) 555-0142\n"); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/practice/contacts/capture", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.AddCookie(&http.Cookie{Name: identity.SessionCookie("").Name, Value: login.SessionToken})
		req.AddCookie(&http.Cookie{Name: practice.CSRFCookie, Value: login.CSRFToken})
		res := httptest.NewRecorder()
		h.Routes().ServeHTTP(res, req)
		return res
	}
	ok := post(login.CSRFToken)
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), "jane.public@acme.example") {
		t.Fatalf("signed-in capture %d %s", ok.Code, ok.Body.String())
	}
	missing := post("")
	if missing.Code != http.StatusForbidden || !strings.Contains(missing.Body.String(), "csrf_required") {
		t.Fatalf("missing csrf %d %s", missing.Code, missing.Body.String())
	}
	wrong := post("not-the-session-token")
	if wrong.Code != http.StatusForbidden || !strings.Contains(wrong.Body.String(), "csrf_required") {
		t.Fatalf("wrong csrf %d %s", wrong.Code, wrong.Body.String())
	}
}

func TestCaptureUploadNameAndToolSchema(t *testing.T) {
	name, media := captureUploadName([]byte("%PDF-1.4\n"))
	if name != "upload.pdf" || media != "application/pdf" {
		t.Fatalf("pdf %s %s", name, media)
	}
	name, media = captureUploadName([]byte("BEGIN:VCARD\nFN:Jane\n"))
	if name != "upload.vcf" || media != "text/vcard" {
		t.Fatalf("vcard %s %s", name, media)
	}
	name, media = captureUploadName([]byte("II*\x00tiff"))
	if name != "upload.tiff" || media != "image/tiff" {
		t.Fatalf("tiff %s %s", name, media)
	}
	name, media = captureUploadName([]byte("RIFF....WEBP"))
	if name != "upload.webp" || media != "image/webp" {
		t.Fatalf("webp %s %s", name, media)
	}
	name, media = captureUploadName(zipNamed(t, "content.xml"))
	if name != "upload.odt" || !strings.Contains(media, "opendocument") {
		t.Fatalf("odt %s %s", name, media)
	}
	name, media = captureUploadName(zipNamed(t, "word/document.xml"))
	if name != "upload.docx" || !strings.Contains(media, "wordprocessingml") {
		t.Fatalf("docx %s %s", name, media)
	}
	name, media = captureUploadName([]byte("not a known file"))
	if name == "upload.txt" || media == "text/plain" {
		t.Fatalf("unknown became text %s %s", name, media)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/contacts/capture", func(http.ResponseWriter, *http.Request) {})
	app := &App{mux: mux, tools: []tool{{
		Name: "captureContact", Method: http.MethodPost, Path: "/api/v1/contacts/capture",
		segs: []string{"api", "v1", "contacts", "capture"},
	}}}
	app.tools[0].Transfer.Arguments = []string{"body", "file_base64"}
	listed := app.listTools(domain.Principal{})
	if len(listed) != 1 {
		t.Fatalf("tools %+v", listed)
	}
	raw, _ := json.Marshal(listed[0]["inputSchema"])
	if !strings.Contains(string(raw), "file_base64") || !strings.Contains(string(raw), "file_name") || !strings.Contains(string(raw), "media_type") {
		t.Fatalf("schema %s", raw)
	}
}

func zipNamed(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
