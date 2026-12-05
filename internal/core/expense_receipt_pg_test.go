package core

import (
	"bytes"
	"mime/multipart"
	"net/http"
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
	field := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(screen.body)
	if len(field) != 2 {
		t.Fatal("csrf field missing")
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
	const pdf = "%PDF-1.4\n% Synthetic receipt\n%%EOF\n"
	for _, token := range []string{"", "wrong-token"} {
		r := upload(token, pdf)
		if r.code != http.StatusForbidden || !strings.Contains(r.body, "<html") || !strings.Contains(r.body, "role=\"alert\"") || !strings.Contains(r.body, "Reload the page") {
			t.Errorf("rejected form needs readable HTML: %d %s", r.code, r.body)
		}
		if r := f.staff.must(200, "GET", "/api/v1/expenses/"+id, nil); r.json["receipt_file_id"] != nil {
			t.Fatal("rejected upload attached a receipt")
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
	f.staff.must(200, "GET", "/api/v1/files/"+receipt, nil)
	// The bounded multipart parser must still refuse files above the configured limit.
	f.admin.must(200, "PATCH", "/api/v1/settings/files.max_upload_bytes", map[string]any{"value": 1024})
	r = upload(field[1], strings.Repeat("x", (1<<20)+1025))
	if r.code != http.StatusBadRequest && (r.code != http.StatusSeeOther || !strings.Contains(r.loc, "error=")) {
		t.Fatalf("oversized upload: %d %s %s", r.code, r.loc, r.body)
	}
	if r := f.staff.must(200, "GET", "/api/v1/expenses/"+id, nil); r.json["receipt_file_id"] != receipt {
		t.Fatal("oversized upload changed the receipt")
	}
}
