package core

import (
	"bytes"
	"encoding/base64"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The import form's sample statement: a debit and credit CSV, which comes back as the
// column mapping step.
const bankImportCSV = "Transaction Date,Posting Date,Payee,Debit,Credit,Check #,Ref No.\n" +
	"2026-11-02,2026-11-03,Avery Sample retainer,,\"1,500.00\",,TX1\n" +
	"2026-11-09,2026-11-10,Check 1001,250.00,,1001,TX2\n"

// TestTrustBankImportBrowserForm posts the Bank statements import form (PRD batch 3
// section 7.4, TRC-02 and TRC-03) through the core router the way a browser does: the
// session cookie, the form's own csrf field ahead of the file, and no CSRF header. The
// core reads the token from the multipart body (bankImportFormPath), a wrong or missing
// token is refused, and a file over files.max_upload_bytes is refused with a plain error
// while the body is capped near the limit, not read whole.
func TestTrustBankImportBrowserForm(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	action := "/trust/bank/" + f.account + "/import"
	page := f.staff.must(http.StatusOK, "GET", "/trust/bank", nil)
	var form *htmlForm
	for _, fm := range pageForms(t, page.body) {
		if fm.Action == action {
			form = &fm
			break
		}
	}
	if form == nil || form.Fields.Get("csrf") == "" || form.Fields.Get("idempotency_key") == "" || !form.Fields.Has("file") {
		t.Fatalf("import form missing or incomplete: %+v", form)
	}
	if !strings.Contains(page.body, `enctype="multipart/form-data"`) {
		t.Fatal("import form isn't multipart")
	}
	body := func(fields url.Values, csrf, name string, data []byte) ([]byte, string) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if csrf != "" {
			_ = mw.WriteField("csrf", csrf)
		}
		for k, vs := range fields {
			if k == "csrf" || k == "file" {
				continue
			}
			for _, v := range vs {
				_ = mw.WriteField(k, v)
			}
		}
		fw, err := mw.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(data)
		_ = mw.Close()
		return buf.Bytes(), mw.FormDataContentType()
	}
	post := func(csrf string, data []byte) resp {
		t.Helper()
		b, ct := body(form.Fields, csrf, "nov.csv", data)
		return f.staff.raw("POST", action, b, "Content-Type", ct, "X-CSRF-Token", "")
	}
	imports := func() int { return f.count(`SELECT count(*) FROM bank_statement_imports`) }
	staged := func() int { return f.count(`SELECT count(*) FROM bank_import_uploads`) }

	for _, token := range []string{"", "wrong-token"} {
		r := post(token, []byte(bankImportCSV))
		if r.code != http.StatusForbidden || !strings.Contains(r.body, "Reload the page") {
			t.Errorf("csrf %q: %d %s", token, r.code, r.body)
		}
	}
	if imports() != 0 || staged() != 0 {
		t.Fatal("a refused form stored a statement")
	}

	// The form's own token goes through the core and the CSV comes back as the mapping step.
	r := post(form.Fields.Get("csrf"), []byte(bankImportCSV))
	if r.code != http.StatusOK || !strings.Contains(r.body, "Pick which column holds each value") {
		t.Fatalf("browser import: %d %s %s", r.code, r.loc, r.body)
	}
	if staged() != 1 {
		t.Fatalf("mapping step staged %d uploads, want 1", staged())
	}
	link := regexp.MustCompile(`href="([^"]*upload_id=[^"]*)"`).FindStringSubmatch(r.body)
	if link == nil || !strings.Contains(r.body, "Pick which column holds each value") {
		t.Fatal("the mapping step's layout return lost the staged upload")
	}
	back := html.UnescapeString(link[1])
	kept := f.staff.must(http.StatusOK, "GET", back, nil).body
	if !strings.Contains(kept, "Pick which column holds each value") || !strings.Contains(kept, "upload_id") {
		t.Fatal("Customize dropped the column preview")
	}
	f.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=trust-bank-import", map[string]any{"widgets": []map[string]any{
		{"widget_id": "import-result", "x": 0, "y": 0, "w": 8, "h": 1},
		{"widget_id": "import-next", "x": 0, "y": 1, "w": 8, "h": 1},
		{"widget_id": "import-choose", "x": 0, "y": 2, "w": 8, "h": 1, "hidden": true},
		{"widget_id": "import-sample", "x": 0, "y": 3, "w": 8, "h": 1},
	}})
	hidden := f.staff.must(http.StatusOK, "GET", back, nil).body
	if strings.Contains(hidden, `data-panel="import-choose"`) || !strings.Contains(hidden, "upload_id") {
		t.Fatal("a hidden choice panel dropped the staged upload")
	}
	f.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/import-choose/show?page=trust-bank-import", nil)
	shown := f.staff.must(http.StatusOK, "GET", back, nil).body
	if !strings.Contains(shown, `data-panel="import-choose"`) || !strings.Contains(shown, "Pick which column holds each value") {
		t.Fatal("showing the choice panel did not restore the preview")
	}

	// Sent by the page's script, the mapping step comes back as its own address, which
	// shows it to this session while it is signed in and to no one else.
	session := f.staff.kit().Session()
	serve := func(method, path string, body []byte, ct, cookie string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
			req.Header.Set(saveHeader, "1")
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		f.app.Handler().ServeHTTP(w, req)
		return w
	}
	sb, sct := body(form.Fields, form.Fields.Get("csrf"), "dec.csv", []byte(bankImportCSV))
	saved := serve("POST", action, sb, sct, session)
	kept = saved.Header().Get(saveLocation)
	if saved.Code != http.StatusNoContent || !strings.HasPrefix(kept, action+"?"+saveAnswerParam+"=") {
		t.Fatalf("script import: %d %v %s", saved.Code, saved.Header(), saved.Body.String())
	}
	other := f.admin.kit().Session()
	if g := serve("GET", kept, nil, "", other); g.Code != http.StatusSeeOther || strings.Contains(g.Body.String(), "Pick which column") {
		t.Fatalf("another session: %d %s", g.Code, g.Body.String())
	}
	if g := serve("GET", kept, nil, "", ""); g.Code != http.StatusSeeOther {
		t.Fatalf("signed out: %d %s", g.Code, g.Body.String())
	}
	if g := serve("GET", kept, nil, "", session); g.Code != http.StatusOK || g.Header().Get(saveAnswerHeader) != "1" || g.Header().Get("Content-Security-Policy") == "" || !strings.Contains(g.Body.String(), "Pick which column holds each value") {
		t.Fatalf("kept mapping step: %d %s", g.Code, g.Body.String())
	}
	// Shown once: a reload leaves the page it was, and reads nothing again.
	if g := serve("GET", kept, nil, "", session); g.Code != http.StatusSeeOther || strings.Contains(g.Body.String(), "Pick which column") {
		t.Fatalf("reload: %d %s", g.Code, g.Body.String())
	}
	sb, sct = body(form.Fields, form.Fields.Get("csrf"), "jan.csv", []byte(bankImportCSV))
	unloaded := serve("POST", action, sb, sct, session).Header().Get(saveLocation)
	if unloaded == "" {
		t.Fatal("second script import was not kept")
	}

	// Walled out of a matter staff could read when the page was kept: the page goes,
	// unshown, even though the bank account itself is not a matter's.
	walled, _ := f.matter("Synthetic bank import wall", "", nil)
	sb, sct = body(form.Fields, form.Fields.Get("csrf"), "feb.csv", []byte(bankImportCSV))
	shut := serve("POST", action, sb, sct, session).Header().Get(saveLocation)
	if shut == "" {
		t.Fatal("third script import was not kept")
	}
	f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+walled+"/wall", map[string]any{"user_ids": []string{f.adminID}})
	if g := serve("GET", shut, nil, "", session); g.Code != http.StatusSeeOther || strings.Contains(g.Body.String(), "Pick which column") {
		t.Fatalf("walled out after the save: %d %s", g.Code, g.Body.String())
	}

	// Over the limit: a plain error back on the Bank statements list.
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/files.max_upload_bytes", map[string]any{"value": 1024})
	before := staged()
	r = post(form.Fields.Get("csrf"), bytes.Repeat([]byte("x"), (1<<20)+4096))
	if r.code != http.StatusSeeOther || !strings.Contains(r.loc, "error=") {
		t.Fatalf("oversized import: %d %s %s", r.code, r.loc, r.body)
	}
	if msg, _ := url.QueryUnescape(r.loc); !strings.Contains(msg, "larger than the largest upload allowed") {
		t.Errorf("oversized import message: %s", r.loc)
	}
	if imports() != 0 || staged() != before {
		t.Fatal("an oversized file was stored")
	}

	// A much larger body stops at the limit plus the form's slack and leaves no
	// temporary file behind.
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	b, ct := body(form.Fields, form.Fields.Get("csrf"), "big.csv", nil)
	end := bytes.LastIndex(b, []byte("\r\n--"))
	counted := &receiptCountingReader{Reader: io.MultiReader(bytes.NewReader(b[:end]),
		strings.NewReader(strings.Repeat("x", 8<<20)), bytes.NewReader(b[end:])), tempDir: dir, t: t}
	req := httptest.NewRequest("POST", action, counted)
	req.Header.Set("Content-Type", ct)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.staff.kit().Session()})
	w := httptest.NewRecorder()
	f.app.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatalf("large import body: %d %s %s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if limit := 1024 + 1<<20 + 1; counted.n > limit {
		t.Errorf("read %d bytes of an oversized import; the cap is %d", counted.n, limit)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%d temporary files left after an oversized import", len(entries))
	}
	if imports() != 0 || staged() != before {
		t.Fatal("an oversized body was stored")
	}

	// The JSON import endpoint refuses a body over the limit with a plain error too.
	api := f.staff.do("POST", "/api/v1/trust/accounts/"+f.account+"/statements", map[string]any{
		"file_name": "big.csv", "content_base64": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 128<<10)),
	})
	if api.code != http.StatusBadRequest && api.code != http.StatusUnprocessableEntity || !strings.Contains(api.body, "larger than") {
		t.Fatalf("oversized API import: %d %s", api.code, api.body)
	}
	if imports() != 0 {
		t.Fatal("an oversized API import was stored")
	}
	// Once the session has ended, a page it never loaded is gone too.
	f.staff.must(http.StatusNoContent, "POST", "/api/v1/auth/logout", map[string]any{})
	if g := serve("GET", unloaded, nil, "", session); g.Code != http.StatusSeeOther || strings.Contains(g.Body.String(), "Pick which column") {
		t.Fatalf("after the session ended: %d %s", g.Code, g.Body.String())
	}
}
