package practice

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestSearchScreenFormsAndResults is F01: the search screen keeps its form for a
// blank or short query (200) instead of a 400 refusal, a real query draws its scope
// panels, a query with no matches still leaves the form, an unknown scope is still
// a refusal, the JSON search keeps its own min-chars rule, and the service's role
// enforcement is untouched.
func TestSearchScreenFormsAndResults(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(2), domain.RoleStaff)
	accountant := person(tid(3), domain.RoleAccountant)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	putUser(t, db, accountant, "Acc Accountant")
	area := makeArea(t, svc, admin, "Probate")
	makeMatter(t, svc, staff, area, "Estate of Hale", staff.UserID)

	h := testHandler(t, svc)
	get := func(p domain.Principal, path string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		h.Routes().ServeHTTP(res, authReq(http.MethodGet, path, nil, p))
		return res
	}

	// A blank query is not a refusal: the screen draws with its form and says how
	// many characters a search needs.
	for _, path := range []string{"/practice/search", "/practice/search?q=", "/practice/search?q=%20", "/practice/search?q=x"} {
		res := get(staff, path)
		if res.Code != http.StatusOK {
			t.Errorf("GET %s: %d %s", path, res.Code, res.Body.String())
			continue
		}
		body := res.Body.String()
		if !strings.Contains(body, `data-panel="form"`) {
			t.Errorf("GET %s: no search form panel", path)
		}
		if !strings.Contains(body, "A search needs at least 2 characters.") {
			t.Errorf("GET %s: no min-characters hint", path)
		}
		if strings.Contains(body, `data-panel="matters"`) {
			t.Errorf("GET %s: drew a scope panel for a query the search never ran", path)
		}
	}

	// A real query draws the form plus the scopes the search read, with the hits.
	res := get(staff, "/practice/search?q=Hale")
	if res.Code != http.StatusOK {
		t.Fatalf("GET populated: %d %s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	if !strings.Contains(body, `data-panel="form"`) || !strings.Contains(body, "Estate of Hale") {
		t.Errorf("populated search: form or hits missing: %s", body)
	}
	if strings.Contains(body, "A search needs at least") {
		t.Errorf("populated search kept the min-characters hint")
	}

	// A query with no matches still leaves the form, and the scope says so.
	res = get(staff, "/practice/search?q=zzz-nomatch")
	if res.Code != http.StatusOK {
		t.Fatalf("GET no-result: %d %s", res.Code, res.Body.String())
	}
	body = res.Body.String()
	if !strings.Contains(body, `data-panel="form"`) || !strings.Contains(body, "No matches for zzz-nomatch") {
		t.Errorf("no-result search: form or empty-scope message missing: %s", body)
	}

	// An unknown scope is still a refusal, before any query length matters.
	if res := get(staff, "/practice/search?q=Hale&scope=bogus"); res.Code != http.StatusBadRequest {
		t.Errorf("unknown scope: %d %s", res.Code, res.Body.String())
	}

	// The service's role enforcement is untouched: an accountant's search keeps the
	// invoices scope and drops the scopes the role may not read.
	res = get(accountant, "/practice/search?q=Hale")
	if res.Code != http.StatusOK {
		t.Fatalf("accountant search: %d %s", res.Code, res.Body.String())
	}
	body = res.Body.String()
	if !strings.Contains(body, `data-panel="invoices"`) {
		t.Errorf("accountant search lost the invoices scope: %s", body)
	}
	if strings.Contains(body, `data-panel="matters"`) {
		t.Errorf("accountant search drew a scope the role may not read")
	}

	// The JSON search API keeps its own min-chars rule: a blank or short query is
	// still a 400 refusal there.
	for _, path := range []string{"/api/v1/search?q=", "/api/v1/search?q=x"} {
		if res := get(staff, path); res.Code != http.StatusBadRequest {
			t.Errorf("JSON %s: %d %s", path, res.Code, res.Body.String())
		}
	}
}

// TestSearchScreenScopeEnforcement is F01: the search screen enforces the viewer's
// allowed scopes before it draws the form or asks for characters. The form offers
// only the scopes the viewer may search; a scope outside them is a refusal, and a
// viewer the policy lets through no scope is refused outright.
func TestSearchScreenScopeEnforcement(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(2), domain.RoleStaff)
	accountant := person(tid(3), domain.RoleAccountant)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	putUser(t, db, accountant, "Acc Accountant")
	area := makeArea(t, svc, admin, "Probate")
	makeMatter(t, svc, staff, area, "Estate of Hale", staff.UserID)

	h := testHandler(t, svc)
	get := func(p domain.Principal, path string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		h.Routes().ServeHTTP(res, authReq(http.MethodGet, path, nil, p))
		return res
	}

	// The form offers every scope to a role that may read them all.
	res := get(staff, "/practice/search")
	if res.Code != http.StatusOK {
		t.Fatalf("staff form: %d %s", res.Code, res.Body.String())
	}
	for _, want := range []string{`value="all"`, `value="matters"`, `value="people"`, `value="invoices"`, `value="files"`} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("staff form lost %s: %s", want, res.Body.String())
		}
	}

	// The accountant's form offers All and Invoices only: the role reads invoices,
	// not matters, not people, and not the files' general class.
	res = get(accountant, "/practice/search")
	if res.Code != http.StatusOK {
		t.Fatalf("accountant form: %d %s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	if !strings.Contains(body, `value="all"`) || !strings.Contains(body, `value="invoices"`) {
		t.Errorf("accountant form lost All or Invoices: %s", body)
	}
	for _, gone := range []string{`value="matters"`, `value="people"`, `value="files"`} {
		if strings.Contains(body, gone) {
			t.Errorf("accountant form offered %s: %s", gone, body)
		}
	}

	// A scope the accountant may not read is refused before the query's length is
	// considered: a blank query does not bring the form back.
	for _, path := range []string{
		"/practice/search?scope=matters", "/practice/search?scope=people", "/practice/search?scope=files",
		"/practice/search?q=Hale&scope=matters", "/practice/search?scope=invoices",
	} {
		want := http.StatusForbidden
		if strings.Contains(path, "scope=invoices") {
			want = http.StatusOK // the accountant's own scope keeps the form
		}
		if res := get(accountant, path); res.Code != want {
			t.Errorf("GET %s (accountant): %d %s", path, res.Code, res.Body.String())
		}
	}

	// An unknown scope is still a 400 before the role check.
	if res := get(accountant, "/practice/search?scope=bogus"); res.Code != http.StatusBadRequest {
		t.Errorf("unknown scope (accountant): %d %s", res.Code, res.Body.String())
	}

	// A client-only viewer is refused the screen outright (A07), form included.
	client := person(tid(4), domain.RoleClient)
	putUser(t, db, client, "Cli Client")
	if res := get(client, "/practice/search"); res.Code != http.StatusNotFound {
		t.Errorf("client search screen: %d %s", res.Code, res.Body.String())
	}
}
