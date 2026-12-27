package core

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestF09AbsentConfigurationIsNotProviderRejection(t *testing.T) {
	prov := NewProvider()
	defer prov.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"openai": prov.URL(), "anthropic": prov.URL()}
		c.NoBackground = true
	})
	missing := d.admin.must(http.StatusOK, "POST", "/api/v1/ai/providers/anthropic/check", nil)
	if missing.json["ok"] != false || missing.json["detail"] == nil {
		t.Fatalf("missing Anthropic key: %s", missing.body)
	}
	detail := missing.json["detail"].(string)
	if !strings.Contains(detail, "not configured") || strings.Contains(detail, "rejected") {
		t.Fatalf("missing key looked like remote rejection: %s", missing.body)
	}
}

func TestF09ProviderRejectionIsNotAbsentConfiguration(t *testing.T) {
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer refuse.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"anthropic": refuse.URL}
		c.NoBackground = true
	})
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/providers/anthropic/key", map[string]any{"api_key": "synthetic-anthropic-key-WXYZ"})
	rejected := d.admin.must(http.StatusOK, "POST", "/api/v1/ai/providers/anthropic/check", nil)
	if rejected.json["ok"] != false || !strings.Contains(rejected.body, "rejected") || strings.Contains(rejected.body, "not configured") {
		t.Fatalf("provider rejection: %s", rejected.body)
	}
}

func TestF09SuccessfulLocalProviderCheck(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer okSrv.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"anthropic": okSrv.URL}
		c.NoBackground = true
	})
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/providers/anthropic/key", map[string]any{"api_key": "synthetic-anthropic-key-WXYZ"})
	passed := d.admin.must(http.StatusOK, "POST", "/api/v1/ai/providers/anthropic/check", nil)
	if passed.json["ok"] != true {
		t.Fatalf("successful local response: %s", passed.body)
	}
}

func TestF09ProcessingStatusAndConversionLimits(t *testing.T) {
	prov := NewProvider()
	defer prov.Close()
	d := newDocs(t, func(c *Config) {
		c.ProviderURLs = map[string]string{"openai": prov.URL(), "anthropic": prov.URL()}
		c.NoBackground = true
	})
	d.useProvider()

	matter, _ := d.matter("F09 Matter", "", nil)
	file := str(t, d.upload(d.staff, matter, "letter.txt", "text/plain", []byte("Letter about the hearing on 2026-10-15.\n"), nil), "id")
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/files/"+file, map[string]any{"category_id": "correspondence"})
	d.drain()

	page := d.staff.must(http.StatusOK, "GET", "/files/"+file, nil).body
	if !strings.Contains(page, `id="dt-stages"`) || !strings.Contains(page, "categorize: skipped") {
		t.Fatalf("file page hid skipped category:\n%s", page)
	}
	if strings.Contains(page, "categorize: completed") || strings.Contains(page, "categorize: passed") {
		t.Fatalf("file page marked skipped category completed:\n%s", page)
	}
	reload := d.staff.must(http.StatusOK, "GET", "/files/"+file, nil).body
	if !strings.Contains(reload, "categorize: skipped") {
		t.Fatalf("stage history did not persist on reload:\n%s", reload)
	}

	var status string
	if err := d.app.Pool.QueryRow(`SELECT u.status FROM doc_tender_units u JOIN doc_tender_jobs j ON j.id = u.job_id WHERE j.file_id = $1 AND u.unit = 'categorize' ORDER BY j.created_at DESC LIMIT 1`, file).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "skipped" {
		t.Fatalf("persisted categorize status %q, want skipped", status)
	}

	xlsx := f09CurrencyXLSX(t, true)
	sheet := str(t, d.upload(d.staff, matter, "fees.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", xlsx, nil), "id")
	d.drain()
	_, md := d.markdown(d.staff, sheet)
	if !strings.Contains(md, "$230") || !strings.Contains(md, "$45") || !strings.Contains(md, "Office") {
		t.Fatalf("currency or Office text:\n%s", md)
	}
	code, body := d.download(d.staff, sheet, str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+sheet, nil).json, "current_version_id"))
	if code != http.StatusOK || !bytes.Equal(body, xlsx) {
		t.Fatal("original currency workbook was rewritten")
	}

	plain := f09CurrencyXLSX(t, false)
	stored := str(t, d.upload(d.staff, matter, "stored.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", plain, nil), "id")
	d.drain()
	plainPage := d.staff.must(http.StatusOK, "GET", "/files/"+stored, nil).body
	if !strings.Contains(plainPage, "conversion limit:") {
		t.Fatalf("file page hid the stored-number conversion limit:\n%s", plainPage)
	}
	_, pmd := d.markdown(d.staff, stored)
	if strings.Contains(pmd, "$230") {
		t.Fatalf("unstyled workbook invented a currency symbol:\n%s", pmd)
	}
	code, body = d.download(d.staff, stored, str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+stored, nil).json, "current_version_id"))
	if code != http.StatusOK || !bytes.Equal(body, plain) {
		t.Fatal("original unstyled workbook was rewritten")
	}
}

func f09CurrencyXLSX(t *testing.T, styled bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	add("xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Fees" sheetId="1" r:id="rId1"/></sheets></workbook>`)
	add("xl/_rels/workbook.xml.rels", `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`)
	add("xl/sharedStrings.xml", `<sst><si><t>Item</t></si><si><t>Amount</t></si><si><r><t>Off</t></r><r><t>ice</t></r></si><si><t>Filing</t></si></sst>`)
	style := ""
	if styled {
		style = ` s="1"`
		add("xl/styles.xml", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`)
	}
	add("xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"`+style+`><v>230</v></c></row><row r="3"><c r="A3" t="s"><v>3</v></c><c r="B3"`+style+`><v>45</v></c></row></sheetData></worksheet>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
