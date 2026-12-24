package practice

import (
	"context"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestContactCustomFieldsFullUpdate covers PUT and a required field: create without it is
// refused, a sent value is saved, and an omitted one is kept.
func TestContactCustomFieldsFullUpdate(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Ann Admin")
	if _, err := svc.CreateField(context.Background(), admin, FieldDef{RecordType: RecordContact, Key: "language", Label: "Language", FieldType: FieldText, Required: true}); err != nil {
		t.Fatal(err)
	}
	body := func(language string) map[string]any {
		out := map[string]any{"kind": KindPerson, "given_name": "Pat", "family_name": "Sample"}
		if language != "" {
			out["custom_fields"] = []any{map[string]any{"key": "language", "text": language}}
		}
		return out
	}
	if code, raw := postJSON(t, svc, admin, "/api/v1/contacts", body(""), ""); code != http.StatusBadRequest || decodeJSONMap(t, raw)["field"] != "custom_fields" {
		t.Fatalf("create without a required field: %d %s", code, raw)
	}
	code, raw := postJSON(t, svc, admin, "/api/v1/contacts", body("Spanish"), "")
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, raw)
	}
	path := "/api/v1/contacts/" + decodeJSONMap(t, raw)["id"].(string)
	for _, step := range []struct{ send, want string }{{"", "Spanish"}, {"French", "French"}, {"", "French"}} {
		if code, raw = putJSON(t, svc, admin, path, body(step.send)); code != http.StatusOK {
			t.Fatalf("put %q: %d %s", step.send, code, raw)
		}
		if got := decodeJSONMap(t, raw)["custom_fields"].([]any)[0].(map[string]any)["value"]; got != step.want {
			t.Fatalf("after putting %q: language = %v, want %s", step.send, got, step.want)
		}
	}
}
