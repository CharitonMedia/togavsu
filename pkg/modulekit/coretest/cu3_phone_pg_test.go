package coretest_test

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestCU304PhoneLookupFromModule: a module with contacts:read looks a number up through
// the kit (REST and MCP). Its own token sits outside every wall, so the walled matter
// is left out, the open one comes back by number and name, and has_hidden_matters says a
// matter was left out without naming it.
func TestCU304PhoneLookupFromModule(t *testing.T) {
	c := coretest.New(t)
	const id = "phone-matcher"
	c.Handle(id, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, id, []string{"contacts:read"}, "")
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
		"contact_id": c.ClientContact, "label": "mobile", "e164": "+15555550100", "primary": true})
	c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": c.Walled, "contact_id": c.ClientContact, "role": "client"})

	got := c.LookupPhone(id, "+15555550100")
	if len(got) != 1 || string(got[0].ContactID) != c.ClientContact || len(got[0].Matters) != 1 ||
		string(got[0].Matters[0].ID) != c.Open || got[0].Matters[0].Name != "Estate of Harlow" || got[0].Matters[0].Number == "" ||
		!got[0].HasHiddenMatters {
		t.Fatalf("lookup: %+v", got)
	}
	// The attorney inside the wall sees both matters.
	r := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/contacts/lookup-phone?e164=%2B15555550100", nil)
	if row := r.JSON["data"].([]any)[0].(map[string]any); len(row["matters"].([]any)) != 2 || row["has_hidden_matters"] != false {
		t.Fatalf("attorney inside the wall: %s", r.Body)
	}
	// MCP parity: the same operation as a tool.
	out := toolResult2d(t, c.ModuleClient(id), "lookupContactPhone", map[string]any{"query": map[string]string{"e164": "+15555550100"}}, false)
	if data, ok := out["data"].([]any); !ok || len(data) != 1 {
		t.Fatalf("MCP lookup: %v", out)
	}
}
