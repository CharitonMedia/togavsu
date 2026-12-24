package practice

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func anyIDs(ids ...domain.ID) []any {
	out := []any{}
	for _, id := range ids {
		out = append(out, string(id))
	}
	return out
}

// TestAssignedStaffList saves, returns and checks the whole assigned staff list.
func TestAssignedStaffList(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t)
	admin, staff, atty := person(tid(1), domain.RoleAdmin), person(tid(2), domain.RoleStaff), person(tid(3), domain.RoleAttorney)
	client := person(tid(4), domain.RoleClient)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	putUser(t, db, atty, "Ada Attorney")
	putUser(t, db, client, "Cora Client")
	setActive := func(p domain.Principal, active bool) {
		t.Helper()
		row, err := db.User(ctx, p.UserID)
		if err != nil {
			t.Fatal(err)
		}
		row.Active = active
		if err := db.PutUser(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	area := makeArea(t, svc, admin, "Probate")
	base := func(ids ...domain.ID) map[string]any {
		return map[string]any{"name": "Estate of Team", "practice_area_id": area, "assigned_staff_user_ids": anyIDs(ids...)}
	}
	want := func(what, body string, ids ...domain.ID) {
		t.Helper()
		if got := decodeJSONMap(t, body)["assigned_staff_user_ids"]; !reflect.DeepEqual(got, anyIDs(ids...)) {
			t.Fatalf("%s: assigned staff = %v, want %v", what, got, ids)
		}
	}

	// Repeats collapse and the order sent is kept.
	code, body := postJSON(t, svc, admin, "/api/v1/matters", base(staff.UserID, atty.UserID, staff.UserID, admin.UserID), "")
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	want("create", body, staff.UserID, atty.UserID, admin.UserID)
	id := domain.ID(decodeJSONMap(t, body)["id"].(string))
	path := "/api/v1/matters/" + string(id)
	for _, p := range []domain.Principal{staff, atty, admin} {
		if widget, err := svc.OpenMattersWidget(ctx, p); err != nil || !widgetHas(widget, id) {
			t.Fatalf("%v doesn't see the matter in My open matters: %v", p.Roles, err)
		}
	}
	patch := func(what string, send map[string]any, ids ...domain.ID) {
		t.Helper()
		code, body := patchJSON(t, svc, admin, path, send)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", what, code, body)
		}
		want(what, body, ids...)
		row, err := svc.db.Matter(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var first domain.ID
		if len(ids) > 0 {
			first = ids[0]
		}
		if row.AssignedStaffID != first {
			t.Fatalf("%s: the first person is %q, want %q", what, row.AssignedStaffID, first)
		}
	}
	patch("omitted", map[string]any{"stage": "Intake"}, staff.UserID, atty.UserID, admin.UserID)
	patch("reordered", map[string]any{"assigned_staff_user_ids": anyIDs(admin.UserID, staff.UserID, atty.UserID)}, admin.UserID, staff.UserID, atty.UserID)
	if code, body = putJSON(t, svc, admin, path, base(atty.UserID, staff.UserID, admin.UserID)); code != http.StatusOK {
		t.Fatalf("put: %d %s", code, body)
	}
	want("put", body, atty.UserID, staff.UserID, admin.UserID)

	// A refused person changes nothing.
	idle := person(tid(5), domain.RoleStaff)
	putUser(t, db, idle, "Ira Inactive")
	setActive(idle, false)
	audits := len(svc.db.Audits())
	for name, bad := range map[string]domain.ID{"unknown": tid(99), "client": client.UserID, "inactive": idle.UserID} {
		code, body := patchJSON(t, svc, admin, path, map[string]any{"name": "Changed", "assigned_staff_user_ids": anyIDs(staff.UserID, bad)})
		if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != "assigned_staff_user_ids" {
			t.Fatalf("%s user: %d %s", name, code, body)
		}
	}
	code, body = getAPI(t, svc, admin, path)
	if code != http.StatusOK || decodeJSONMap(t, body)["name"] != "Estate of Team" || len(svc.db.Audits()) != audits {
		t.Fatalf("a refused edit changed the matter: %s", body)
	}
	want("after refusals", body, atty.UserID, staff.UserID, admin.UserID)

	// Someone already on the matter stays through an unrelated edit after a deactivation.
	setActive(staff, false)
	patch("deactivated", map[string]any{"name": "Estate of Team Two"}, atty.UserID, staff.UserID, admin.UserID)
	setActive(staff, true)

	history, err := svc.History(ctx, admin, "matter", id)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range history {
		found = found || row.Field == "assigned_staff_ids" && strings.Contains(row.Old, string(staff.UserID)) && strings.Contains(row.New, string(atty.UserID))
	}
	if !found {
		t.Fatalf("the history lacks the old and new lists: %+v", history)
	}
	patch("cleared", map[string]any{"assigned_staff_user_ids": []any{}})
}

// TestAssignedStaffBeforeTheList: a matter saved with one assigned person reads as a list of
// one, and an unrelated edit records no staff change.
func TestAssignedStaffBeforeTheList(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t)
	admin, staff := person(tid(1), domain.RoleAdmin), person(tid(2), domain.RoleStaff)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	matter := makeMatter(t, svc, admin, makeArea(t, svc, admin, "Probate"), "Estate of Before", staff.UserID)
	path := "/api/v1/matters/" + string(matter.ID)
	code, body := getAPI(t, svc, admin, path)
	if got := decodeJSONMap(t, body)["assigned_staff_user_ids"]; code != http.StatusOK || !reflect.DeepEqual(got, anyIDs(staff.UserID)) {
		t.Fatalf("read: %d %v", code, got)
	}
	if widget, err := svc.OpenMattersWidget(ctx, staff); err != nil || !widgetHas(widget, matter.ID) {
		t.Fatalf("My open matters lacks the matter: %v", err)
	}
	code, body = patchJSON(t, svc, admin, path, map[string]any{"stage": "Intake"})
	if got := decodeJSONMap(t, body)["assigned_staff_user_ids"]; code != http.StatusOK || !reflect.DeepEqual(got, anyIDs(staff.UserID)) {
		t.Fatalf("patch: %d %s", code, body)
	}
	if auditHas(svc.db.Audits(), "matter", "assigned_staff_ids") {
		t.Fatal("an unrelated edit recorded a staff change")
	}
}

// TestAssignedStaffOnMatterPage picks people with checkboxes, and still takes the older
// one-person field.
func TestAssignedStaffOnMatterPage(t *testing.T) {
	svc, db := newSvc(t)
	admin, staff := person(tid(1), domain.RoleAdmin), person(tid(2), domain.RoleStaff)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	matter := makeMatter(t, svc, admin, makeArea(t, svc, admin, "Probate"), "Estate of Page", "")
	page := "/practice/matters/" + string(matter.ID)
	token, _ := csrf(t, svc, admin, page)
	save := func(field string, values ...string) {
		t.Helper()
		code, body := postForm(t, svc, admin, page+"/field", url.Values{"csrf": {token}, "field": {field}, "value": values}, token)
		if code != http.StatusSeeOther {
			t.Fatalf("save %s: %d %s", field, code, body)
		}
	}
	check := func(ids ...domain.ID) string {
		t.Helper()
		row, err := svc.db.Matter(context.Background(), matter.ID)
		if err != nil || !reflect.DeepEqual(append([]domain.ID{}, row.AssignedStaff()...), append([]domain.ID{}, ids...)) {
			t.Fatalf("assigned staff = %v %v, want %v", row.AssignedStaff(), err, ids)
		}
		return getHTML(t, svc, admin, page)
	}
	save("assigned_staff", string(staff.UserID), string(admin.UserID))
	html := check(staff.UserID, admin.UserID)
	for _, want := range []string{"Assigned staff <b>Sam Staff, Ann Admin</b>",
		`<input type="checkbox" name="value" value="` + string(staff.UserID) + `" checked>`} {
		if !strings.Contains(html, want) {
			t.Fatalf("the matter page lacks %q", want)
		}
	}
	save("paralegal", string(admin.UserID))
	check(admin.UserID)
	save("assigned_staff")
	check()
}

// TestNewMatterCustomFields: the new matter form shows the firm's custom fields, keeps what
// was typed when creation is refused, and ignores another practice area's fields.
func TestNewMatterCustomFields(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Ann Admin")
	probate, family := makeArea(t, svc, admin, "Probate"), makeArea(t, svc, admin, "Family")
	field := func(label string, area domain.ID) string {
		t.Helper()
		def, err := svc.CreateField(ctx, admin, FieldDef{RecordType: RecordMatter, Label: label, FieldType: FieldText, Required: true, PracticeAreaIDs: []domain.ID{area}})
		if err != nil {
			t.Fatal(err)
		}
		return "cf_" + string(def.ID)
	}
	decedent, child := field("Decedent", probate), field("Child", family)

	html := getHTML(t, svc, admin, "/practice/matters/new?practice_area_id="+string(family))
	for _, want := range []string{
		`<fieldset class="plain" data-areas="` + string(probate) + `" hidden disabled>`,
		`<fieldset class="plain" data-areas="` + string(family) + `"><label>Child (required)`,
		`name="` + child + `" form="new-matter-form"`, `/ui/static/new-matter.js`, "Show fields for this area",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("the new matter page lacks %q:\n%s", want, html)
		}
	}

	token, _ := csrf(t, svc, admin, "/practice/matters/new")
	form := url.Values{"csrf": {token}, "name": {"Estate of Typed"}, "practice_area_id": {string(probate)}, "billing_type": {"flat"}, decedent: {""}, child: {"Not saved"}}
	before := len(svc.db.Matters())
	code, body := postForm(t, svc, admin, "/practice/matters", form, token)
	if code != http.StatusUnprocessableEntity || len(svc.db.Matters()) != before {
		t.Fatalf("a blank required field: %d %s", code, body)
	}
	for _, want := range []string{"Decedent is required.", `value="Estate of Typed"`, `<option value="flat" selected>`, `<option value="` + string(probate) + `" selected>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("the refused form lacks %q:\n%s", want, body)
		}
	}
	// Without the script, the button draws the form again and creates nothing.
	form.Set("show_fields", "1")
	if code, body = postForm(t, svc, admin, "/practice/matters", form, token); code != http.StatusOK || !strings.Contains(body, `value="Estate of Typed"`) || len(svc.db.Matters()) != before {
		t.Fatalf("show fields: %d %s", code, body)
	}
	form.Del("show_fields")
	form.Set(decedent, "Pat Example")
	if code, body = postForm(t, svc, admin, "/practice/matters", form, token); code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", code, body)
	}
	var made domain.Matter
	for _, m := range svc.db.Matters() {
		if m.Name == "Estate of Typed" {
			made = m
		}
	}
	values := svc.db.Values(made.ID)
	if len(values) != 1 || values[0].Value != "Pat Example" {
		t.Fatalf("saved custom fields = %+v", values)
	}
}
