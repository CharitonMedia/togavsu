package core

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// matterFieldKeys are the matter fields PR 411 stops discarding, apart from custom_fields.
var matterFieldKeys = []string{"state_case_number", "pro_bono", "zero_fee", "evergreen_minimum_cents", "also_asked_about_practice_area_id"}

// wantMatter reads the matter over the API and checks fields, given as JSON decodes them.
func wantMatter(t *testing.T, c *client, id string, fields map[string]any) resp {
	t.Helper()
	got := c.must(http.StatusOK, "GET", "/api/v1/matters/"+id, nil)
	wantFields(t, "GET", got.json, fields)
	return got
}

func wantFields(t *testing.T, what string, got, fields map[string]any) {
	t.Helper()
	for k, v := range fields {
		if have, sent := got[k]; !sent || !reflect.DeepEqual(have, v) {
			t.Fatalf("%s: %s = %#v (present %t), want %#v", what, k, have, sent, v)
		}
	}
}

// customValues is a matter's custom field values by key.
func customValues(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	list, _ := m["custom_fields"].([]any)
	out := map[string]any{}
	for _, v := range list {
		row := v.(map[string]any)
		out[row["key"].(string)] = row["value"]
	}
	return out
}

// detailRow is one row of the matter page's Details panel.
func detailRow(t *testing.T, page, key string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `data-field="`+key+`"`)
	if !ok {
		t.Fatalf("the matter page has no %s row", key)
	}
	row, _, _ := strings.Cut(rest, "<details")
	return row
}

// TestMatterFieldsRoundTrip sends every field the matter API used to accept and discard
// through create, patch and bulk create on the composed core, and reads each back over the
// API, on the matter page and after a restart.
func TestMatterFieldsRoundTrip(t *testing.T) {
	f := newFin(t)
	other := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Guardianship", "stages": []string{"Intake"}}).json, "id")
	third := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Elder Care", "stages": []string{"Intake"}}).json, "id")
	defs := map[string]string{}
	for key, typ := range map[string]string{"venue_note": "text", "claim_count": "number", "demand": "money", "jury": "boolean", "served_on": "date"} {
		defs[key] = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/custom-field-definitions", map[string]any{
			"record_type": "matter", "key": key, "label": "Label " + key, "field_type": typ}).json, "id")
	}
	custom := func(key, kind string, v any) map[string]any {
		return map[string]any{"definition_id": defs[key], "key": key, kind: v}
	}

	created := f.staff.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": "Estate of Round Trip", "practice_area_id": f.area, "billing_type": "hourly", "opened_on": "2024-01-10",
		"state_case_number": "24-SC-00117", "pro_bono": true, "zero_fee": true, "evergreen_minimum_cents": 500_00,
		"also_asked_about_practice_area_id": other,
		"custom_fields": []any{custom("venue_note", "text", "Second floor"), custom("claim_count", "number", 3),
			custom("demand", "money_cents", 1250000), custom("jury", "boolean", true), custom("served_on", "date", "2024-02-03")},
	})
	id := str(t, created.json, "id")
	all := map[string]any{"state_case_number": "24-SC-00117", "pro_bono": true, "zero_fee": true, "evergreen_minimum_cents": float64(500_00),
		"also_asked_about_practice_area_id": other, "billing_type": "hourly"}
	allCustom := map[string]any{"venue_note": "Second floor", "claim_count": "3", "demand": "1250000", "jury": "true", "served_on": "2024-02-03"}
	wantFields(t, "create", created.json, all)
	if got := customValues(t, created.json); !reflect.DeepEqual(got, allCustom) {
		t.Fatalf("create custom fields = %v", got)
	}
	if got := customValues(t, wantMatter(t, f.staff, id, all).json); !reflect.DeepEqual(got, allCustom) {
		t.Fatalf("read custom fields = %v", got)
	}
	// The list shows the same values as the record.
	for _, row := range items(t, f.staff.must(http.StatusOK, "GET", "/api/v1/matters", nil)) {
		if row["id"] == id {
			wantFields(t, "list", row, all)
		}
	}
	// The relational copy and trust hold the values too.
	if n := f.count(`SELECT COUNT(*) FROM core.matters WHERE id = $1 AND state_case_number = '24-SC-00117'`, id); n != 1 {
		t.Fatal("state_case_number is not in core.matters")
	}
	if v, ok, err := f.app.Trust.EvergreenMinimum(t.Context(), domain.Principal{UserID: domain.SystemUserID, Source: domain.SourceSystem}, domain.ID(id)); err != nil || !ok || v != 500_00 {
		t.Fatalf("trust evergreen minimum = %d %t %v", v, ok, err)
	}

	// The matter page shows every field.
	page := f.staff.must(http.StatusOK, "GET", "/practice/matters/"+id, nil).body
	if row := detailRow(t, page, "state_case_number"); !strings.Contains(row, "24-SC-00117") {
		t.Fatalf("state case number row: %s", row)
	}
	if row := detailRow(t, page, "evergreen_minimum"); !strings.Contains(row, "$500.00") {
		t.Fatalf("evergreen row: %s", row)
	}
	for _, text := range []string{`<span class="badge">Pro bono</span>`, `<span class="badge">Zero fee</span>`, "Also asked about: Guardianship",
		"Label venue_note", `value="Second floor"`, `value="1250000"`, `value="2024-02-03"`} {
		if !strings.Contains(page, text) {
			t.Fatalf("the matter page lacks %q", text)
		}
	}

	// A patch of something else keeps every field; so does one custom field's patch.
	f.staff.must(http.StatusOK, "PATCH", "/api/v1/matters/"+id, map[string]any{"stage": "Intake"})
	r := f.staff.must(http.StatusOK, "PATCH", "/api/v1/matters/"+id, map[string]any{"custom_fields": []any{custom("claim_count", "number", 4.5)}})
	allCustom["claim_count"] = "4.5"
	wantFields(t, "patch", r.json, all)
	if got := customValues(t, r.json); !reflect.DeepEqual(got, allCustom) {
		t.Fatalf("patched custom fields = %v", got)
	}

	// Each field patches alone and leaves the others.
	for _, step := range []struct {
		key  string
		sent any
		read any
	}{
		{"state_case_number", "25-SC-9", "25-SC-9"}, {"state_case_number", "", ""}, {"state_case_number", "26-SC-1", "26-SC-1"},
		{"pro_bono", false, false}, {"pro_bono", true, true}, {"pro_bono", true, true}, {"pro_bono", false, false},
		{"zero_fee", false, false}, {"billing_type", "pro_bono", "pro_bono"},
		{"evergreen_minimum_cents", 750_00, float64(750_00)}, {"evergreen_minimum_cents", 0, float64(0)}, {"evergreen_minimum_cents", nil, nil},
		{"also_asked_about_practice_area_id", third, third}, {"also_asked_about_practice_area_id", nil, nil},
		{"also_asked_about_practice_area_id", other, other}, {"evergreen_minimum_cents", 25_00, float64(25_00)},
	} {
		all[step.key] = step.read
		got := f.staff.must(http.StatusOK, "PATCH", "/api/v1/matters/"+id, map[string]any{step.key: step.sent})
		what := fmt.Sprintf("patch %s=%v", step.key, step.sent)
		wantFields(t, what, got.json, all)
		wantMatter(t, f.staff, id, all)
	}

	// A refused value is an error on its own field and changes nothing.
	for key, bad := range map[string]any{"state_case_number": "line one\nline two", "evergreen_minimum_cents": -1, "also_asked_about_practice_area_id": string(mustID(t))} {
		got := f.staff.do("PATCH", "/api/v1/matters/"+id, map[string]any{key: bad, "stage": ""})
		if got.code != http.StatusBadRequest || got.json["field"] != key {
			t.Fatalf("bad %s: %d %s", key, got.code, got.body)
		}
	}
	for _, bad := range []map[string]any{{"key": "venue_note", "text": "a", "date": "2024-01-01"}, {"key": "jury", "text": "maybe"}, {"key": "no_such", "text": "a"}} {
		if got := f.staff.do("PATCH", "/api/v1/matters/"+id, map[string]any{"custom_fields": []any{bad}}); got.code != http.StatusBadRequest || got.json["field"] != "custom_fields" {
			t.Fatalf("bad custom field %v: %d %s", bad, got.code, got.body)
		}
	}
	all["stage"] = "Intake"
	wantMatter(t, f.staff, id, all)

	// The page's own forms save the two new Details rows.
	csrf := csrfFrom(t, f.staff)
	for key, value := range map[string]string{"state_case_number": "27-SC-3", "evergreen_minimum": "1,200.00"} {
		if got := f.staff.do("POST", "/practice/matters/"+id+"/field", url.Values{"csrf": {csrf}, "field": {key}, "value": {value}}, "X-CSRF-Token", ""); got.code != http.StatusSeeOther || strings.Contains(got.loc, "field_error") {
			t.Fatalf("page save of %s: %d %s", key, got.code, got.loc)
		}
	}
	all["state_case_number"], all["evergreen_minimum_cents"] = "27-SC-3", float64(1200_00)
	wantMatter(t, f.staff, id, all)

	// Everything is stored, not only held in memory.
	f.restart()
	if got := customValues(t, wantMatter(t, f.staff, id, all).json); !reflect.DeepEqual(got, allCustom) {
		t.Fatalf("custom fields after restart = %v", got)
	}

	// A bulk create returns the values it is about to commit, and a failing item keeps none.
	item := map[string]any{"name": "Bulk One", "practice_area_id": f.area, "billing_type": "flat", "state_case_number": "B-1", "pro_bono": true,
		"zero_fee": false, "evergreen_minimum_cents": 300_00, "also_asked_about_practice_area_id": third}
	bulk := f.staff.must(http.StatusCreated, "POST", "/api/v1/matters:bulk", map[string]any{"items": []any{item}})
	want := map[string]any{"state_case_number": "B-1", "pro_bono": true, "zero_fee": false, "evergreen_minimum_cents": float64(300_00),
		"also_asked_about_practice_area_id": third, "billing_type": "flat"}
	row := bulk.json["data"].([]any)[0].(map[string]any)
	wantFields(t, "bulk", row, want)
	wantMatter(t, f.staff, row["id"].(string), want)
	before := f.count(`SELECT COUNT(*) FROM trust_evergreen`)
	if got := f.staff.do("POST", "/api/v1/matters:bulk", map[string]any{"items": []any{item, map[string]any{"name": "", "practice_area_id": f.area}}}); got.code != http.StatusBadRequest {
		t.Fatalf("bad bulk: %d %s", got.code, got.body)
	}
	if after := f.count(`SELECT COUNT(*) FROM trust_evergreen`); after != before {
		t.Fatalf("a rolled-back matter left an evergreen minimum: %d rows, was %d", after, before)
	}

	// Leaving the fields out creates a matter with none of them set.
	plain := f.staff.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Plain", "practice_area_id": f.area, "billing_type": "hourly"})
	none := []any{"", false, false, nil, nil}
	for i, key := range matterFieldKeys {
		wantFields(t, "plain", plain.json, map[string]any{key: none[i]})
	}
}

// TestNoteAndFileProvenanceShown checks who and when on every note and the source facts on
// an imported file, apart from the importer, the import time and the file's own summary.
func TestNoteAndFileProvenanceShown(t *testing.T) {
	f := newFin(t)
	matter, _ := f.matter("Estate of Provenance", "", nil)
	for _, note := range []map[string]any{
		{"title": "Ordinary note", "body": "Written here"},
		{"title": "Known import", "body": "b", "imported": true, "original_date": "2019-03-04", "original_author_id": f.attyID},
		{"title": "Named import", "body": "b", "imported": true, "original_date": "2018-07-09", "source_author": "Lee Former"},
		{"title": "Bare import", "body": "b", "imported": true},
	} {
		note["matter_id"] = matter
		f.staff.must(http.StatusCreated, "POST", "/api/v1/notes", note)
	}
	chicago, err := time.LoadLocation("America/Chicago") // the zone firstRun sets
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(chicago).Format("Jan 2, 2006")
	for _, path := range []string{"/practice/matters/" + matter + "?tab=notes", "/practice/notes"} {
		page := f.staff.must(http.StatusOK, "GET", path, nil).body
		line := func(title string) string {
			t.Helper()
			_, rest, ok := strings.Cut(page, title)
			if !ok {
				t.Fatalf("%s lacks the note %q", path, title)
			}
			out, _, _ := strings.Cut(rest, "</li>")
			return out
		}
		for title, wants := range map[string][]string{
			"Ordinary note": {"Author: Sam Staff", "Date: " + today},
			"Known import":  {"Original author: Ada Attorney", "Original date: Mar 4, 2019", "Imported by: Sam Staff", "Imported: " + today},
			"Named import":  {"Original author: Lee Former", "Original date: Jul 9, 2018", "Imported by: Sam Staff"},
			"Bare import":   {"Original author: Unknown", "Original date: Unknown", "Imported by: Sam Staff", "Imported: " + today},
		} {
			got := line(title)
			for _, want := range wants {
				if !strings.Contains(got, want) {
					t.Fatalf("%s: %q lacks %q: %s", path, title, want, got)
				}
			}
			if title == "Ordinary note" && strings.Contains(got, "Imported") {
				t.Fatalf("%s: an ordinary note reads as imported: %s", path, got)
			}
		}
	}

	publish := func(name string, fields map[string]any) string {
		t.Helper()
		data := []byte("%PDF-1.4 " + name)
		up := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{
			"file_name": name, "matter_id": matter, "size_bytes": len(data), "media_type": "application/pdf"}).json, "id")
		if put := f.staff.raw("PUT", "/api/v1/file-uploads/"+up, data, "Content-Type", "application/octet-stream",
			"Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data))); put.code != http.StatusOK {
			t.Fatalf("chunk: %d %s", put.code, put.body)
		}
		f.staff.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+up+"/complete", map[string]any{})
		body := map[string]any{"upload_id": up}
		for k, v := range fields {
			body[k] = v
		}
		id := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/files", body).json, "id")
		return f.staff.must(http.StatusOK, "GET", "/files/"+id, nil).body
	}
	page := publish("full.pdf", map[string]any{"imported": true, "source_date": "2017-11-21", "category_id": "discovery",
		"document_type": "Deposition Transcript", "summary": "Synthetic source summary."})
	source := func(page string) string {
		t.Helper()
		_, rest, ok := strings.Cut(page, `id="file-source"`)
		if !ok {
			t.Fatal("an imported file's page has no source section")
		}
		out, _, _ := strings.Cut(rest, "</dl>")
		return out
	}
	for _, want := range []string{"<dt>Source date</dt><dd>Nov 21, 2017</dd>", "<dt>Source category</dt><dd>discovery</dd>",
		"<dt>Source document type</dt><dd>Deposition Transcript</dd>", "<dt>Source summary</dt><dd>Synthetic source summary.</dd>"} {
		if !strings.Contains(source(page), want) {
			t.Fatalf("source section lacks %q: %s", want, source(page))
		}
	}
	// The Doc Tender summary panel stays its own.
	if !strings.Contains(page, "No summary for this file yet.") {
		t.Fatal("the source summary stands in for the file's own summary")
	}
	if got := source(publish("bare.pdf", map[string]any{"imported": true})); strings.Count(got, "<dd>Unknown</dd>") != 4 {
		t.Fatalf("missing source facts are not Unknown: %s", got)
	}
	if strings.Contains(publish("ordinary.pdf", nil), `id="file-source"`) {
		t.Fatal("an ordinary file shows a source section")
	}
}

// TestCloseDateOnWeb closes from the web form with a date, without one, and with a bad one,
// and shows the close date on the matter page.
func TestCloseDateOnWeb(t *testing.T) {
	f := newFin(t)
	open := func(name string) string {
		id, _ := f.matter(name, "", map[string]any{"opened_on": "2022-01-05"})
		return id
	}
	dated, blank := open("Estate of Dated"), open("Estate of Blank")
	form := f.staff.must(http.StatusOK, "GET", "/practice/matters/"+dated+"/close", nil).body
	if !strings.Contains(form, `<input type="date" name="closed_on"`) {
		t.Fatal("the close form has no date")
	}
	csrf := csrfFrom(t, f.staff)
	post := func(id, date string) resp {
		return f.staff.do("POST", "/practice/matters/"+id+"/close", url.Values{"csrf": {csrf}, "acknowledge": {"1"}, "reason": {"Settled in full"}, "closed_on": {date}}, "X-CSRF-Token", "")
	}
	for _, bad := range []string{"2021-12-31", "2022-02-30"} {
		if r := post(dated, bad); r.code != http.StatusBadRequest || !strings.Contains(r.body, "lose date") || !strings.Contains(r.body, `value="Settled in full"`) {
			t.Fatalf("close on %s: %d %s", bad, r.code, r.body)
		}
	}
	wantMatter(t, f.staff, dated, map[string]any{"status": "open"})
	for id, want := range map[string]string{dated: "2023-06-07", blank: ""} {
		if r := post(id, want); r.code != http.StatusSeeOther {
			t.Fatalf("close on %q: %d %s", want, r.code, r.body)
		}
		if want == "" {
			want = domain.FirmDate(time.Now(), "America/Chicago")
		}
		wantMatter(t, f.staff, id, map[string]any{"status": "closed", "closed_on": want})
		day, _ := time.Parse(time.DateOnly, want)
		if page := f.staff.must(http.StatusOK, "GET", "/practice/matters/"+id, nil).body; !strings.Contains(page, "Closed <b>"+day.Format("Jan 2, 2006")+"</b>") {
			t.Fatalf("the matter page does not show closed on %s", want)
		}
	}
	// Reopening keeps the last close date and says so.
	f.atty.must(http.StatusOK, "POST", "/api/v1/matters/"+dated+"/reopen", map[string]any{"reason": "New asset"})
	if page := f.staff.must(http.StatusOK, "GET", "/practice/matters/"+dated, nil).body; !strings.Contains(page, "Last closed <b>Jun 7, 2023</b>") {
		t.Fatal("a reopened matter does not show its last close date")
	}
}

// TestAssignedStaffPersists keeps every assigned person in core.matters and through a
// restart, and reads a matter stored before the list existed as one person.
func TestAssignedStaffPersists(t *testing.T) {
	f := newFin(t)
	staffID := str(t, f.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	team := []any{staffID, f.attyID, f.adminID}
	id := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": "Estate of Three", "practice_area_id": f.area, "assigned_staff_user_ids": team}).json, "id")
	old := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": "Estate of One", "practice_area_id": f.area, "assigned_staff_user_ids": []any{staffID}}).json, "id")
	list := fmt.Sprintf(`["%s","%s","%s"]`, staffID, f.attyID, f.adminID)
	if n := f.count(`SELECT COUNT(*) FROM core.matters WHERE id = $1 AND assigned_staff_id = $2 AND assigned_staff_ids = $3`, id, staffID, list); n != 1 {
		t.Fatal("the assigned staff list is not in core.matters")
	}
	if _, err := f.app.Pool.ExecContext(t.Context(), `UPDATE practice_records SET body = (body::jsonb - 'AssignedStaffIDs')::text WHERE kind = 'matter' AND id = $1`, old); err != nil {
		t.Fatal(err)
	}
	f.restart()
	wantMatter(t, f.staff, id, map[string]any{"assigned_staff_user_ids": team})
	wantMatter(t, f.staff, old, map[string]any{"assigned_staff_user_ids": []any{staffID}})
	for _, c := range []*client{f.staff, f.atty, f.admin} {
		if body := c.must(http.StatusOK, "GET", "/api/v1/widgets/my-open-matters", nil).body; !strings.Contains(body, id) {
			t.Fatalf("My open matters lacks the matter: %s", body)
		}
	}
}
