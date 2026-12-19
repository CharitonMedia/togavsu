package coretest_test

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestCU304PhoneLookupFromModule: a module with contacts:read looks a number up through
// the kit (REST and MCP). Every matter the contact is a client on comes back by number
// and name.
func TestCU304PhoneLookupFromModule(t *testing.T) {
	c := coretest.New(t)
	const id = "phone-matcher"
	c.Handle(id, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, id, []string{"contacts:read"}, "")
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
		"contact_id": c.ClientContact, "label": "mobile", "e164": "+15555550100", "primary": true})
	other, _ := c.Matter("Estate of Quist", "", nil)
	c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": other, "contact_id": c.ClientContact, "role": "client"})

	got := c.LookupPhone(id, "+15555550100")
	if len(got) != 1 || string(got[0].ContactID) != c.ClientContact || len(got[0].Matters) != 2 {
		t.Fatalf("lookup: %+v", got)
	}
	names := map[string]bool{}
	for _, m := range got[0].Matters {
		if m.Number == "" {
			t.Fatalf("lookup matter without a number: %+v", m)
		}
		names[string(m.ID)+" "+m.Name] = true
	}
	if !names[c.Open+" Estate of Harlow"] || !names[other+" Estate of Quist"] {
		t.Fatalf("lookup matters: %+v", got[0].Matters)
	}
	// Staff see both matters too.
	r := c.Staff.Must(http.StatusOK, "GET", "/api/v1/contacts/lookup-phone?e164=%2B15555550100", nil)
	if n := len(r.JSON["data"].([]any)[0].(map[string]any)["matters"].([]any)); n != 2 {
		t.Fatalf("staff lookup: %s", r.Body)
	}
	// MCP parity: the same operation as a tool.
	out := toolResult2d(t, c.ModuleClient(id), "lookupContactPhone", map[string]any{"query": map[string]string{"e164": "+15555550100"}}, false)
	if data, ok := out["data"].([]any); !ok || len(data) != 1 {
		t.Fatalf("MCP lookup: %v", out)
	}
}
