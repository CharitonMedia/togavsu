package practice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// lookupFixture is a firm past the picker cap: an old matter the capped list leaves out,
// with a client, plus a walled, a closed, an archived and a no-go matter that match the
// same search.
type lookupFixture struct {
	svc                                  *Service
	admin, attorney, staff, acct, client domain.Principal
	old, walled, closed, archived, noGo  domain.Matter
	newer                                []domain.Matter
}

func newLookupFixture(t *testing.T) lookupFixture {
	t.Helper()
	svc, db := newSvc(t)
	ctx := context.Background()
	f := lookupFixture{svc: svc,
		admin: person(tid(1), domain.RoleAdmin), attorney: person(tid(2), domain.RoleAttorney), staff: person(tid(3), domain.RoleStaff),
		acct: person(tid(4), domain.RoleAccountant), client: person(tid(5), domain.RoleClient)}
	putUser(t, db, f.attorney, "Ada Attorney")
	putUser(t, db, f.staff, "Sam Staff")
	putUser(t, db, f.acct, "Cy Counter")
	putUser(t, db, f.client, "Cal Client")
	area := makeArea(t, svc, f.admin, "Probate")
	f.old = makeMatter(t, svc, f.staff, area, "Hartwell estate", f.staff.UserID)
	avery, err := svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Avery", FamilyName: "Sample"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddParty(ctx, f.staff, f.old.ID, PartyInput{ContactID: avery.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	set := func(name string, change func(*domain.Matter)) domain.Matter {
		m := makeMatter(t, svc, f.staff, area, name, f.staff.UserID)
		change(&m)
		if err := svc.db.UpdateMatter(ctx, m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	f.closed = set("Hartwell closed", func(m *domain.Matter) { m.Status = StatusClosed })
	f.archived = set("Hartwell archived", func(m *domain.Matter) { m.Archived = true })
	f.noGo = set("Hartwell no-go", func(m *domain.Matter) { m.Status = StatusConflictNoGo })
	f.walled = makeMatter(t, svc, f.staff, area, "Hartwell trust", f.staff.UserID)
	if err := svc.SetWall(ctx, f.admin, f.walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Newer estate", "Newest estate"} {
		f.newer = append(f.newer, makeMatter(t, svc, f.staff, area, name, f.staff.UserID))
	}
	// Two open matters fill the cap, so the old one is past it.
	if _, err := svc.settings.Set(ctx, "api.max_page_size", "2", f.admin); err != nil {
		t.Fatal(err)
	}
	return f
}

func hitIDs(l MatterLookup) map[domain.ID]bool {
	out := map[domain.ID]bool{}
	for _, h := range l.Hits {
		out[h.ID] = true
	}
	return out
}

// A matter past the picker's cap is found by its name, number or client's name, case
// aside; walls, roles and the pickable filter apply just as they do to the list.
func TestLookupMattersFindsPastCapWithPickerChecks(t *testing.T) {
	f := newLookupFixture(t)
	ctx := context.Background()
	lists, err := f.svc.PickerMatters(ctx, f.staff)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range lists.Pickable.Choices {
		if c.ID == f.old.ID {
			t.Fatal("the fixture's old matter should be past the cap")
		}
	}
	if !lists.Pickable.Full || lists.Pickable.Lookup != LookupPickable || lists.Readable.Lookup != LookupReadable {
		t.Fatalf("lists: %+v", lists)
	}
	for _, q := range []string{"hartwell est", "HARTWELL ESTATE", f.old.Number, strings.ToLower(f.old.Number), "avery", "Sample"} {
		got, err := f.svc.LookupMatters(ctx, f.staff, q, true)
		if err != nil {
			t.Fatal(q, err)
		}
		if len(got.Hits) != 1 || got.Hits[0].ID != f.old.ID || got.More {
			t.Fatalf("%q: %+v", q, got)
		}
		h := got.Hits[0]
		if h.Client != "Avery Sample" || h.Number != f.old.Number || h.Name != "Hartwell estate" || h.Label != MatterLabel(f.old) || h.Status != f.old.Status {
			t.Fatalf("%q hit: %+v", q, h)
		}
	}
	// Pickable leaves out closed, archived, no-go and the walled matter for staff off the wall.
	got, err := f.svc.LookupMatters(ctx, f.staff, "hartwell", true)
	if err != nil {
		t.Fatal(err)
	}
	if ids := hitIDs(got); len(ids) != 1 || !ids[f.old.ID] {
		t.Fatalf("pickable hartwell for staff: %+v", got)
	}
	// Readable keeps closed, archived and no-go, as the readable list does; pickable doesn't.
	for _, m := range []domain.Matter{f.closed, f.archived, f.noGo} {
		if got, err = f.svc.LookupMatters(ctx, f.staff, m.Name, false); err != nil || !hitIDs(got)[m.ID] {
			t.Fatalf("readable lookup lacks %s: %+v %v", m.Name, got, err)
		}
		if got, err = f.svc.LookupMatters(ctx, f.staff, m.Name, true); err != nil || hitIDs(got)[m.ID] {
			t.Fatalf("pickable lookup has %s: %+v %v", m.Name, got, err)
		}
	}
	// The cap holds for hits too, and says so; the walled matter is never among them.
	if got, err = f.svc.LookupMatters(ctx, f.staff, "hartwell", false); err != nil {
		t.Fatal(err)
	}
	if len(got.Hits) != 2 || !got.More || hitIDs(got)[f.walled.ID] {
		t.Fatalf("readable hits should stop at the cap of 2: %+v", got)
	}
	if got, err = f.svc.LookupMatters(ctx, f.staff, "trust", false); err != nil || len(got.Hits) != 0 {
		t.Fatalf("the walled matter reached staff off the wall: %+v %v", got, err)
	}
	// Its id finds it for those on the wall and administrators, but not other staff.
	if got, err = f.svc.LookupMatters(ctx, f.staff, string(f.walled.ID), false); err != nil || len(got.Hits) != 0 {
		t.Fatalf("the walled matter's id reached staff off the wall: %+v %v", got, err)
	}
	if got, err = f.svc.LookupMatters(ctx, f.attorney, string(f.walled.ID), false); err != nil || len(got.Hits) != 1 || got.Hits[0].ID != f.walled.ID {
		t.Fatalf("the attorney on the wall can't find the walled matter by id: %+v %v", got, err)
	}
	if got, err = f.svc.LookupMatters(ctx, f.attorney, "trust", true); err != nil || !hitIDs(got)[f.walled.ID] {
		t.Fatalf("the attorney on the wall can't find the walled matter: %+v %v", got, err)
	}
	// Administrators bypass matter walls, as established by PR 218.
	if got, err = f.svc.LookupMatters(ctx, f.admin, "hartwell trust", false); err != nil || !hitIDs(got)[f.walled.ID] {
		t.Fatalf("admin off the wall: %+v %v", got, err)
	}
	if got, err = f.svc.LookupMatters(ctx, f.staff, "no such matter", false); err != nil || got.Hits == nil || len(got.Hits) != 0 || got.More {
		t.Fatalf("no match: %+v %v", got, err)
	}
}

// Empty text gives the picker's own starting list, in the same order and with the same
// cap; a role that can't list matters and a client get nothing.
func TestLookupMattersEmptyQueryAndRoles(t *testing.T) {
	f := newLookupFixture(t)
	ctx := context.Background()
	lists, err := f.svc.PickerMatters(ctx, f.staff)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		pickable bool
		list     MatterList
	}{{true, lists.Pickable}, {false, lists.Readable}} {
		got, err := f.svc.LookupMatters(ctx, f.staff, "   ", tc.pickable)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Hits) != len(tc.list.Choices) || got.More != tc.list.Full {
			t.Fatalf("empty lookup (pickable %v): %+v vs %+v", tc.pickable, got, tc.list)
		}
		for i, c := range tc.list.Choices {
			if got.Hits[i].ID != c.ID {
				t.Fatalf("empty lookup row %d: %s, want %s", i, got.Hits[i].ID, c.ID)
			}
		}
	}
	for _, p := range []domain.Principal{f.acct, f.client, {}} {
		got, err := f.svc.LookupMatters(ctx, p, "hartwell", false)
		var api *domain.APIError
		if !errors.As(err, &api) || len(got.Hits) != 0 {
			t.Fatalf("%v got a lookup: %+v %v", p.Roles, got, err)
		}
	}
}

// GET /api/v1/matters/lookup answers a signed-in caller as the service decides and
// refuses a caller with no session, a role that can't list matters and a bad flag.
func TestMatterLookupJSON(t *testing.T) {
	f := newLookupFixture(t)
	code, body := getAPI(t, f.svc, f.staff, "/api/v1/matters/lookup?q=Avery&pickable=true")
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var got struct {
		Data []map[string]any `json:"data"`
		More *bool            `json:"more"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Data) != 1 || got.Data[0]["matter_id"] != string(f.old.ID) || got.Data[0]["client"] != "Avery Sample" ||
		got.Data[0]["number"] != f.old.Number || got.Data[0]["name"] != "Hartwell estate" || got.More == nil || *got.More {
		t.Fatalf("lookup body: %s", body)
	}
	if code, body = getAPI(t, f.svc, f.staff, "/api/v1/matters/lookup?q=trust"); code != http.StatusOK || strings.Contains(body, string(f.walled.ID)) {
		t.Fatalf("walled matter over the API: %d %s", code, body)
	}
	if code, body = getAPI(t, f.svc, f.staff, "/api/v1/matters/lookup?q=closed&pickable=true"); code != http.StatusOK || strings.Contains(body, string(f.closed.ID)) {
		t.Fatalf("closed matter in a pickable lookup: %d %s", code, body)
	}
	if code, body = getAPI(t, f.svc, f.staff, "/api/v1/matters/lookup?q=closed"); code != http.StatusOK || !strings.Contains(body, string(f.closed.ID)) {
		t.Fatalf("closed matter missing from a readable lookup: %d %s", code, body)
	}
	if code, body = getAPI(t, f.svc, f.staff, "/api/v1/matters/lookup?pickable=maybe"); code != http.StatusBadRequest {
		t.Fatalf("bad pickable: %d %s", code, body)
	}
	if code, body = getAPI(t, f.svc, f.acct, "/api/v1/matters/lookup?q=hartwell"); code != http.StatusForbidden || strings.Contains(body, "Hartwell") {
		t.Fatalf("accountant: %d %s", code, body)
	}
	if code, body = getAPI(t, f.svc, f.client, "/api/v1/matters/lookup?q=hartwell"); code != http.StatusForbidden || strings.Contains(body, "Hartwell") {
		t.Fatalf("client: %d %s", code, body)
	}
	res := httptest.NewRecorder()
	testHandler(t, f.svc).Routes().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1/matters/lookup?q=hartwell", nil))
	if res.Code != http.StatusUnauthorized || strings.Contains(res.Body.String(), "Hartwell") {
		t.Fatalf("signed out: %d %s", res.Code, res.Body.String())
	}
	// The matter route still answers a matter id.
	if code, body = getAPI(t, f.svc, f.staff, "/api/v1/matters/"+string(f.old.ID)); code != http.StatusOK || !strings.Contains(body, "Hartwell estate") {
		t.Fatalf("matter by id: %d %s", code, body)
	}
}

// With a lookup, the field sits in a span that names it, for matter-pick.js; the field
// inside is drawn exactly as before.
func TestMatterListFieldNamesLookup(t *testing.T) {
	l := MatterList{Cap: 2, Lookup: LookupPickable, Choices: []MatterChoice{{ID: "m-1", Label: "2026-0001 · A"}}}
	plain := l
	plain.Lookup = ""
	want := `<span class="matter-pick" data-matter-lookup="/api/v1/matters/lookup?pickable=true">` + string(plain.Field("matter_id", "pick", "Select matter", true, "")) + `</span>`
	if got := string(l.Field("matter_id", "pick", "Select matter", true, "")); got != want {
		t.Fatalf("select:\n%s\nwant\n%s", got, want)
	}
	l.Full, plain.Full = true, true
	got := string(l.Field("matter", "", "All matters", false, ""))
	if !strings.HasPrefix(got, `<span class="matter-pick" data-matter-lookup="/api/v1/matters/lookup?pickable=true"><input name="matter" list=`) ||
		!strings.HasSuffix(got, `</span></span>`) || !strings.Contains(got, string(plain.Field("matter", "", "All matters", false, ""))) {
		t.Fatalf("id box: %s", got)
	}
	if got := string(MatterList{Lookup: LookupReadable}.Field("matter_id", "x", "Select matter", false, "")); !strings.Contains(got, `data-matter-lookup="/api/v1/matters/lookup"`) {
		t.Fatalf("readable: %s", got)
	}
}

// A matter with several clients and none primary shows the client added first, the same
// one on every search, though the store gives its parties in no set order.
func TestLookupMattersClientWithNoPrimaryIsStable(t *testing.T) {
	f := newLookupFixture(t)
	ctx := context.Background()
	m := f.newer[0]
	for _, name := range [][2]string{{"Zed", "Zeller"}, {"Abe", "Able"}, {"Mo", "Middle"}, {"Bea", "Baker"}, {"Cy", "Cole"}} {
		c, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: name[0], FamilyName: name[1]})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.AddParty(ctx, f.staff, m.ID, PartyInput{ContactID: c.ID, Role: "client"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 50; i++ {
		got, err := f.svc.LookupMatters(ctx, f.staff, m.Number, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Hits) != 1 || got.Hits[0].ID != m.ID {
			t.Fatalf("lookup %d: %+v", i, got)
		}
		if got.Hits[0].Client != "Zed Zeller" {
			t.Fatalf("lookup %d shows client %q, want the client added first, Zed Zeller", i, got.Hits[0].Client)
		}
	}
}

// With the cap at 1, a newer matter whose name holds an older matter's number comes first
// in list order; the older matter's number, or its id, still finds the older matter,
// because a matter whose number or id is the whole text comes ahead of text matches.
func TestLookupMattersExactNumberBeatsNewerTextMatch(t *testing.T) {
	svc, _ := newSvc(t)
	ctx := context.Background()
	admin, staff := person(tid(1), domain.RoleAdmin), person(tid(3), domain.RoleStaff)
	area := makeArea(t, svc, admin, "Probate")
	older := makeMatter(t, svc, staff, area, "Hartwell estate", staff.UserID)
	newer := makeMatter(t, svc, staff, area, "Follow-up to "+older.Number, staff.UserID)
	if _, err := svc.settings.Set(ctx, "api.max_page_size", "1", admin); err != nil {
		t.Fatal(err)
	}
	// The newer matter leads the list, so without the exact match first it would take the
	// only place.
	start, err := svc.LookupMatters(ctx, staff, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(start.Hits) != 1 || start.Hits[0].ID != newer.ID {
		t.Fatalf("the newer matter should lead the list: %+v", start)
	}
	for _, q := range []string{older.Number, strings.ToLower(older.Number), " " + older.Number + " ", string(older.ID)} {
		got, err := svc.LookupMatters(ctx, staff, q, true)
		if err != nil {
			t.Fatal(q, err)
		}
		if len(got.Hits) != 1 || got.Hits[0].ID != older.ID {
			t.Fatalf("%q found %+v, want the older matter %s", q, got, older.ID)
		}
	}
	// The newer matter's number is in no other matter, so it finds the newer one.
	if got, err := svc.LookupMatters(ctx, staff, newer.Number, true); err != nil || len(got.Hits) != 1 || got.Hits[0].ID != newer.ID {
		t.Fatalf("newer number: %+v %v", got, err)
	}
}
