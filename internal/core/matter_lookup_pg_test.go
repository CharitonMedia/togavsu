package core

import (
	"net/http"
	"strings"
	"testing"
)

// The matter pickers' search on the running core: a matter past the picker's cap is found
// by its name over the staff session, a bearer token with matters:read and the MCP tool;
// walls, roles, scopes and the pickable filter hold; a signed-out caller is refused. The
// picker on a page names the lookup it searches.
func TestMatterLookupOnCore(t *testing.T) {
	f := newFin(t)
	old, _ := f.matter("Estate of Oldfield", "", nil)
	closed, _ := f.matter("Oldfield closed estate", "", nil)
	walled, _ := f.matter("Oldfield sealed trust", "", nil)
	f.matter("Estate of Newer", "", nil)
	f.matter("Estate of Newest", "", nil)
	f.admin.must(http.StatusOK, "POST", "/api/v1/matters/"+closed+"/close", map[string]any{"reason": "done", "acknowledge": true})
	f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+walled+"/wall", map[string]any{"user_ids": []string{f.attyID}})
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 1})

	page := f.staff.must(http.StatusOK, "GET", "/billing/time", nil).body
	if !strings.Contains(page, `<span class="matter-pick" data-matter-lookup="/api/v1/matters/lookup">`) ||
		!strings.Contains(page, `data-matter-lookup="/api/v1/matters/lookup?pickable=true"`) || !strings.Contains(page, `<script src="/ui/static/matter-pick.js" defer></script>`) {
		t.Fatal("the time page's pickers don't name their lookup")
	}
	if strings.Contains(page, old) {
		t.Fatal("the fixture's old matter should be past the cap of 1")
	}
	if js := f.staff.must(http.StatusOK, "GET", "/ui/static/matter-pick.js", nil).body; !strings.Contains(js, "data-matter-lookup") {
		t.Fatal("matter-pick.js isn't served")
	}

	r := f.staff.must(http.StatusOK, "GET", "/api/v1/matters/lookup?q=oldfield&pickable=true", nil)
	if !strings.Contains(r.body, old) || strings.Contains(r.body, closed) || strings.Contains(r.body, walled) {
		t.Fatalf("staff pickable lookup: %s", r.body)
	}
	if r = f.staff.must(http.StatusOK, "GET", "/api/v1/matters/lookup?q=OLDFIELD+CLOSED", nil); !strings.Contains(r.body, closed) {
		t.Fatalf("staff readable lookup lacks the closed matter: %s", r.body)
	}
	if r = f.staff.must(http.StatusOK, "GET", "/api/v1/matters/lookup?q=sealed", nil); strings.Contains(r.body, walled) {
		t.Fatalf("staff off the wall got the walled matter: %s", r.body)
	}
	if r = f.atty.must(http.StatusOK, "GET", "/api/v1/matters/lookup?q=sealed", nil); !strings.Contains(r.body, walled) {
		t.Fatalf("the attorney on the wall can't find the walled matter: %s", r.body)
	}
	if r = f.acct.do("GET", "/api/v1/matters/lookup?q=oldfield", nil); r.code != http.StatusForbidden || strings.Contains(r.body, old) {
		t.Fatalf("accountant: %d %s", r.code, r.body)
	}
	if r = newClient(t, f.srv.URL).do("GET", "/api/v1/matters/lookup?q=oldfield", nil); r.code != http.StatusUnauthorized || strings.Contains(r.body, old) {
		t.Fatalf("signed out: %d %s", r.code, r.body)
	}

	reader := newClient(t, f.srv.URL)
	reader.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "matters", "scopes": []string{"matters:read"}}).json, "secret")
	if r = reader.must(http.StatusOK, "GET", "/api/v1/matters/lookup?q=oldfield&pickable=true", nil); !strings.Contains(r.body, old) || strings.Contains(r.body, walled) {
		t.Fatalf("token lookup: %s", r.body)
	}
	other := newClient(t, f.srv.URL)
	other.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "contacts", "scopes": []string{"contacts:read"}}).json, "secret")
	if r = other.do("GET", "/api/v1/matters/lookup?q=oldfield", nil); r.code != http.StatusForbidden || strings.Contains(r.body, old) {
		t.Fatalf("token without matters:read: %d %s", r.code, r.body)
	}

	r = f.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "lookupMatters", "arguments": map[string]any{"query": map[string]any{"q": "oldfield", "pickable": true}}}})
	result, ok := r.json["result"].(map[string]any)
	if !ok || result["isError"] == true || !strings.Contains(mcpText(result), old) || strings.Contains(mcpText(result), walled) {
		t.Fatalf("lookupMatters tool: %s", r.body)
	}
}
