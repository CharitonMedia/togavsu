package core

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// TestContactCustomFieldsRoundTrip sends custom_fields through contact create, patch and
// bulk create on the composed core, and reads the values back over the API, on
// the contact page and after a restart.
func TestContactCustomFieldsRoundTrip(t *testing.T) {
	f := newFin(t)
	defs := map[string]string{}
	for key, typ := range map[string]string{"nickname": "text", "children": "number", "income": "money", "veteran": "boolean", "met_on": "date"} {
		defs[key] = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/custom-field-definitions", map[string]any{
			"record_type": "contact", "key": key, "label": "Label " + key, "field_type": typ}).json, "id")
	}
	custom := func(key, kind string, v any) map[string]any {
		return map[string]any{"definition_id": defs[key], "key": key, kind: v}
	}
	check := func(what string, got, want map[string]any) {
		t.Helper()
		if have := customValues(t, got); !reflect.DeepEqual(have, want) {
			t.Fatalf("%s: custom fields = %v, want %v", what, have, want)
		}
	}
	created := f.staff.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Rosa", "family_name": "Fields",
		"custom_fields": []any{custom("nickname", "text", "Rosie of Boone"), custom("children", "number", 2), custom("income", "money_cents", 4200000),
			custom("veteran", "boolean", false), custom("met_on", "date", "2023-04-05")},
	})
	path := "/api/v1/contacts/" + str(t, created.json, "id")
	want := map[string]any{"nickname": "Rosie of Boone", "children": "2", "income": "4200000", "veteran": "false", "met_on": "2023-04-05"}
	read := func(what string) {
		t.Helper()
		check(what, f.staff.must(http.StatusOK, "GET", path, nil).json, want)
	}
	check("create", created.json, want)
	read("read after create")
	if page := f.staff.must(http.StatusOK, "GET", "/practice/contacts/"+str(t, created.json, "id"), nil).body; !strings.Contains(page, "Label nickname") || !strings.Contains(page, "Rosie of Boone") {
		t.Fatal("the contact page does not show the custom field")
	}

	// Leaving custom_fields out keeps them; sending one changes only that one.
	f.staff.must(http.StatusOK, "PATCH", path, map[string]any{"preferred_name": "Ro"})
	read("read after another field's patch")
	want["children"], want["nickname"] = "3", ""
	patched := f.staff.must(http.StatusOK, "PATCH", path, map[string]any{"custom_fields": []any{custom("children", "number", 3), custom("nickname", "text", "")}})
	check("patch", patched.json, want)
	read("read after patch")

	// A bad value is refused on custom_fields, and the rest of that write is not saved.
	for _, bad := range []map[string]any{{"key": "nickname", "text": "a", "date": "2024-01-01"}, {"key": "veteran", "text": "maybe"}, {"key": "no_such", "text": "a"}, {"key": "nickname"}} {
		got := f.staff.do("PATCH", path, map[string]any{"preferred_name": "Changed", "custom_fields": []any{bad}})
		if got.code != http.StatusBadRequest || got.json["field"] != "custom_fields" {
			t.Fatalf("bad custom field %v: %d %s", bad, got.code, got.body)
		}
	}
	f.restart()
	read("read after restart")
	if got := str(t, f.staff.must(http.StatusOK, "GET", path, nil).json, "preferred_name"); got != "Ro" {
		t.Fatalf("a refused write changed preferred_name to %q", got)
	}

	bulk := f.staff.must(http.StatusCreated, "POST", "/api/v1/contacts:bulk", map[string]any{"items": []any{map[string]any{
		"kind": "person", "given_name": "Bulk", "family_name": "Fields", "custom_fields": []any{custom("nickname", "text", "Bee")}}}})
	row := bulk.json["data"].([]any)[0].(map[string]any)
	if got := customValues(t, f.staff.must(http.StatusOK, "GET", "/api/v1/contacts/"+row["id"].(string), nil).json)["nickname"]; got != "Bee" {
		t.Fatalf("bulk nickname = %v", got)
	}
}
