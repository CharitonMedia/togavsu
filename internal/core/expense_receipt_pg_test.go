package core

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestExpenseReceiptBrowserForm(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	matter, _ := f.matter("Synthetic receipt", "receipt@example.test", nil)
	typ := f.admin.must(201, "POST", "/api/v1/expense-types", map[string]any{"name": "Courier"})
	exp := f.staff.must(201, "POST", "/api/v1/expenses", map[string]any{
		"matter_id": matter, "expense_type_id": str(t, typ.json, "id"), "incurred_on": "2026-06-02",
		"description": "Synthetic courier expense", "amount_cents": 1200,
	})
	id := str(t, exp.json, "id")
	path := "/billing/expenses/" + id
	screen := f.staff.must(200, "GET", path, nil)
	if !strings.Contains(screen.body, `action="`+path+`/receipt"`) || !strings.Contains(screen.body, `enctype="multipart/form-data"`) {
		t.Fatal("receipt multipart form missing")
	}
	form := regexp.MustCompile(`(?s)<form[^>]*action="` + path + `/receipt"[^>]*>(.*?)</form>`).FindStringSubmatch(screen.body)
	if len(form) != 2 {
		t.Fatal("receipt form missing")
	}
	field := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(form[1])
	if len(field) != 2 {
		t.Fatal("csrf field missing")
	}
	if strings.Index(form[1], `name="csrf"`) > strings.Index(form[1], `type="file"`) {
		t.Fatal("receipt csrf field must precede the file input")
	}
	upload := func(token, content string) resp {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if token != "" {
			_ = mw.WriteField("csrf", token)
		}
		file, err := mw.CreateFormFile("receipt", "synthetic.pdf")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.Write([]byte(content))
		_ = mw.Close()
		return f.staff.raw("POST", path+"/receipt", buf.Bytes(), "Content-Type", mw.FormDataContentType(), "X-CSRF-Token", "")
	}
	// Larger than the pre-authentication scan, with binary bytes as well as text.
	pdf := "%PDF-1.4\n% Synthetic receipt\n" + strings.Repeat("\x00\xff\r\nreceipt", 16384) + "\n%%EOF\n"
	for _, token := range []string{"", "wrong-token", f.admin.csrf} {
		r := upload(token, pdf)
		if r.code != http.StatusForbidden || !strings.Contains(r.body, "<html") || !strings.Contains(r.body, "role=\"alert\"") || !strings.Contains(r.body, "Reload the page") {
			t.Errorf("rejected form needs readable HTML: %d %s", r.code, r.body)
		}
		if r := f.staff.must(200, "GET", "/api/v1/expenses/"+id, nil); r.json["receipt_file_id"] != nil {
			t.Fatal("rejected upload attached a receipt")
		}
	}
	for _, late := range []string{"after file", "after large field"} {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if late == "after large field" {
			_ = mw.WriteField("padding", strings.Repeat("x", 64<<10))
		} else {
			part, err := mw.CreateFormFile("receipt", "synthetic.pdf")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(part, pdf)
		}
		_ = mw.WriteField("csrf", field[1])
		_ = mw.Close()
		r := f.staff.raw("POST", path+"/receipt", buf.Bytes(), "Content-Type", mw.FormDataContentType(), "X-CSRF-Token", "")
		if r.code != http.StatusForbidden || !strings.Contains(r.body, "Reload the page") {
			t.Errorf("csrf %s: %d %s", late, r.code, r.body)
		}
		if r := f.staff.must(200, "GET", "/api/v1/expenses/"+id, nil); r.json["receipt_file_id"] != nil {
			t.Fatal("late csrf attached a receipt")
		}
	}
	r := upload(field[1], pdf)
	if r.code != http.StatusSeeOther || strings.Contains(r.loc, "error=") {
		t.Fatalf("browser upload: %d %s %s", r.code, r.loc, r.body)
	}
	saved := f.staff.must(200, "GET", "/api/v1/expenses/"+id, nil)
	receipt := str(t, saved.json, "receipt_file_id")
	if receipt == "" {
		t.Fatal("successful upload did not attach receipt")
	}
	file := f.staff.must(200, "GET", "/api/v1/files/"+receipt, nil)
	download := func() {
		t.Helper()
		r := f.staff.raw("GET", "/api/v1/files/"+receipt+"/versions/"+str(t, file.json, "current_version_id")+"/download", nil)
		if r.code != http.StatusOK || r.body != pdf {
			t.Fatalf("stored receipt differs from upload: status %d, got %d bytes, want %d", r.code, len(r.body), len(pdf))
		}
	}
	download()
	// The bounded multipart parser must still refuse files above the configured limit.
	f.admin.must(200, "PATCH", "/api/v1/settings/files.max_upload_bytes", map[string]any{"value": 1024})
	r = upload(field[1], strings.Repeat("x", (1<<20)+1025))
	if r.code != http.StatusBadRequest && (r.code != http.StatusSeeOther || !strings.Contains(r.loc, "error=")) {
		t.Fatalf("oversized upload: %d %s %s", r.code, r.loc, r.body)
	}
	if r := f.staff.must(200, "GET", "/api/v1/expenses/"+id, nil); r.json["receipt_file_id"] != receipt {
		t.Fatal("oversized upload changed the receipt")
	}
	download()
}

type receiptCountingReader struct {
	io.Reader
	n       int
	tempDir string
	spooled bool
	t       *testing.T
}

func (r *receiptCountingReader) Read(p []byte) (int, error) {
	entries, err := os.ReadDir(r.tempDir)
	if err != nil {
		r.t.Fatal(err)
	}
	r.spooled = r.spooled || len(entries) != 0
	n, err := r.Reader.Read(p)
	r.n += n
	return n, err
}

func TestExpenseReceiptPreAuthBodyBound(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	const boundary = "receipt-test-boundary"
	const start = "--" + boundary + "\r\n"
	const file = "Content-Disposition: form-data; name=\"receipt\"; filename=\"synthetic.pdf\"\r\nContent-Type: application/pdf\r\n\r\n"
	const csrf = "Content-Disposition: form-data; name=\"csrf\"\r\n\r\nwrong-token\r\n"
	const end = "\r\n--" + boundary + "--\r\n"
	for _, tc := range []struct {
		name, prefix, suffix string
	}{
		{"csrf first", start + csrf + start + file, end},
		{"file first", start + file, "\r\n" + start + csrf + "--" + boundary + "--\r\n"},
		{"large field", start + "Content-Disposition: form-data; name=\"padding\"\r\n\r\n", "\r\n" + start + csrf + "--" + boundary + "--\r\n"},
		{"large header", start + "Content-Disposition: form-data; name=\"", "\"\r\n\r\n" + end},
		{"large preamble", "", "\r\n" + start + csrf + "--" + boundary + "--\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)
			body := &receiptCountingReader{Reader: io.MultiReader(strings.NewReader(tc.prefix),
				strings.NewReader(strings.Repeat("x", 4<<20)), strings.NewReader(tc.suffix)), tempDir: dir, t: t}
			req := httptest.NewRequest("POST", "/billing/expenses/x/receipt", body)
			req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "junk"})
			w := httptest.NewRecorder()
			f.app.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized {
				t.Errorf("junk session: %d %s", w.Code, w.Body.String())
			}
			// Includes all multipart framing and buffered read-ahead, not just payload.
			if body.n > 64<<10 {
				t.Errorf("read %d bytes before refusing junk session; maximum is 65536", body.n)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if body.spooled || len(entries) != 0 || req.MultipartForm != nil {
				t.Errorf("multipart form parsed or temp file created before authentication: spooled=%v, remaining=%d", body.spooled, len(entries))
			}
			t.Logf("body bytes read: %d; temporary files observed: %v; remaining: %d", body.n, body.spooled, len(entries))
		})
	}
}
